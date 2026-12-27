//go:build linux

package firecracker

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/linuxguest"
	"github.com/buildwarden/buildwarden/driver/relaysource"
	"github.com/buildwarden/buildwarden/relaycfg"
)

func hostSupported() error {
	if runtime.GOARCH != "amd64" {
		return unsupportedHost(runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

// Preflight is the firecracker driver's probe: the checks it makes before it
// creates anything, which Run makes again, and of the build link what is no
// slot's (net.ipv4.ip_forward), since a probe takes no slot (DRV-82).
func (d *Driver) Preflight(req *driver.BuildRequest) error {
	if _, err := d.buildPreflight(req); err != nil {
		return err
	}
	return checkForwarding(realHost{})
}

// Run is the firecracker driver's run of one build
// (specs/driver-contract/v1.md, The build): it takes a network slot, checks
// its build link, boots
// the relay VM and reports it through host, and once warden has claimed it
// boots the build VM whose only NIC is on the slot's bridge. It reports
// either VM's exit as exited, and stops both when host.Wait returns, unless
// they are kept; it returns what it kept.
func (d *Driver) Run(ctx context.Context, req *driver.BuildRequest, start *driver.Start,
	host driver.Host) (kept []string, err error) {
	pre, err := d.buildPreflight(req)
	if err != nil {
		return nil, err
	}
	buildID := start.BuildID
	slot, workDir, end, err := begin(req, buildID, pre.slots, stateSaver(start.StateFile))
	if err != nil {
		return nil, err
	}
	defer end()
	// The build link of the slot taken, before anything is staged or boots
	// (DRV-82); a refusal releases the slot and the work directory.
	if err := checkBuildLink(realHost{}, slot, os.Geteuid(), len(pre.slots)); err != nil {
		return nil, err
	}

	rel, size, err := d.getRelay(ctx, workDir)
	if err != nil {
		return nil, err
	}
	st, err := d.stage(req, pre, workDir, buildID)
	if err != nil {
		return nil, err
	}
	if !req.KeepVMs {
		defer st.dlv.remove()
	}

	r := &run{d: d, req: req, slot: slot, work: workDir,
		relayLog: filepath.Join(start.DiagnosticsDir, relayLogName)}
	defer func() { kept = r.teardown() }()

	if err := bootInOrder(
		func() error {
			cfg := relayConfig(slot, rel.Files[relaysource.RelayKernel].Path,
				rel.Files[relaysource.RelayInitramfs].Path,
				relayArgs(slot, start.ClaimToken), size)
			return r.startRelay(ctx, host, cfg, st.env, start.ClaimToken)
		},
		func() error { return r.startBuild(st.dlv.boot) },
	); err != nil {
		return nil, err
	}
	r.watch(host, driver.ExitedBuild, r.build)
	if err := host.Started(); err != nil {
		return nil, err
	}
	d.status("running...")
	host.Wait(ctx)
	return nil, nil
}

// getRelay gets the relay's files into workDir and decides its VM's size,
// before anything is staged or boots.
func (d *Driver) getRelay(ctx context.Context, workDir string) (*relaysource.Relay,
	relaysource.VMSize, error) {
	rel, err := d.relay.get(ctx, workDir, d.status)
	if err != nil {
		return nil, relaysource.VMSize{}, err
	}
	size, err := d.relay.size(rel)
	return rel, size, err
}

// begin takes what a build holds before it stages anything: the build's
// lock, a slot of slots and the work directory. It saves the state file
// with save before it creates anything, and again once it holds the slot,
// so that reap finds the slot's VMMs (DRV-61). end releases them, the work
// directory first.
func begin(req *driver.BuildRequest, buildID string, slots []Slot,
	save func(state) error) (slot Slot, workDir string, end func(), err error) {
	self, err := processRecord(os.Getpid(), false)
	if err != nil {
		return 0, "", nil, fmt.Errorf("looking up the driver's own process: %w", err)
	}
	root, err := tmpRoot(req.TempDir)
	if err != nil {
		return 0, "", nil, err
	}
	st := state{Run: process{PID: self.pid, Started: self.start, Executable: self.exe},
		TmpRoot: root}
	if err := save(st); err != nil {
		return 0, "", nil, err
	}
	unlockBuild, err := driver.HostLock(buildLockName(buildID))
	if err != nil {
		return 0, "", nil, err
	}
	// The slot comes first so a busy host fails before the image conversion
	// and rootfs copy, which can take minutes (UX-04).
	slot, release, err := acquireSlot(slots)
	if err != nil {
		unlockBuild()
		return 0, "", nil, err
	}
	st.Slot = &slot
	if err := save(st); err != nil {
		release()
		unlockBuild()
		return 0, "", nil, err
	}
	workDir, err = driver.NewWorkDir(req, "firecracker-"+buildID)
	if err != nil {
		release()
		unlockBuild()
		return 0, "", nil, err
	}
	return slot, workDir, func() {
		driver.RemoveWorkDir(req, workDir)
		release()
		unlockBuild()
	}, nil
}

// stateSaver saves the state file stateFile; with none, as in a test, it
// saves nothing.
func stateSaver(stateFile string) func(state) error {
	return func(st state) error {
		if stateFile == "" {
			return nil
		}
		return drivercmd.SaveState(stateFile, st)
	}
}

// buildPreflight is requestPreflight on this host, after the refusal of a
// guest other than Linux, plus the refusal of a link a host interface uses.
func (d *Driver) buildPreflight(req *driver.BuildRequest) (*preflighted, error) {
	if req.GuestOS != "" && req.GuestOS != "linux" {
		return nil, driver.Fixable("drop --guest-os, or use --driver qemu or hyperv for "+
			"Windows",
			"--driver firecracker runs Linux guests only")
	}
	pre, err := d.requestPreflight(realHost{}, hostLocal, req)
	if err != nil {
		return nil, err
	}
	return pre, driver.CheckHostLink(req.Link())
}

// staged is a build's inputs and boot files, ready before any VM starts.
type staged struct {
	dlv *delivery
	env *relaycfg.Environment
}

// stage readies the build VM's boot files and the environment record, so a
// missing image or a stale launcher fails before a VM boots.
func (d *Driver) stage(req *driver.BuildRequest, pre *preflighted,
	workDir, buildID string) (*staged, error) {
	d.status("preparing build environment...")
	image := linuxguest.RequestImage(req)
	if image != "" {
		if err := checkDiskTools(realHost{}); err != nil {
			return nil, err
		}
	} else if err := launcherStamp(pre.files).Check(); err != nil {
		return nil, err
	}
	dlv, err := deliver(pre.files, image, workDir, buildID, req.BuildScript,
		req.Link())
	if err != nil {
		return nil, err
	}
	env, err := describeBuild(LayerCache(), dlv.record)
	if err != nil {
		dlv.remove()
		return nil, fmt.Errorf("describing build environment: %w", err)
	}
	return &staged{dlv: dlv, env: env}, nil
}

// run is one build's VMs on its slot, for teardown.
type run struct {
	d            *Driver
	req          *driver.BuildRequest
	slot         Slot
	work         string
	relay, build *vmm
	// relayLog is the path of relay.log, and log the file once it is open.
	relayLog string
	log      *os.File
	// stops stop the watches of the VMs' exits.
	stops []func()
}

// startRelay boots the relay VM as cfg says, its console kept in relay.log
// (LINUXVM-21) with the claim token replaced, and reports it at the slot's
// relay address (Decision 5), watching for its exit, which warden takes as
// the claim's end when the claim is in progress.
func (r *run) startRelay(ctx context.Context, host driver.Host, cfg vmConfig,
	env *relaycfg.Environment, token string) error {
	r.d.status(fmt.Sprintf("starting relay on slot %d...", r.slot))
	var err error
	if r.log, err = os.Create(r.relayLog); err != nil {
		return fmt.Errorf("creating the relay VM's log: %w", err)
	}
	if r.relay, err = startVMM(r.work, vmSpec{name: "relay", cfg: cfg, keep: r.req.KeepVMs,
		out: newConsole("relay", token, r.d.vmOutputs("relay", r.log)...),
		ended: func(v *vmm) string {
			return relayStopped(v.cmd.ProcessState, v.out, r.relayLog)
		}}); err != nil {
		return err
	}
	if err := writePidFile(r.slot, r.relay); err != nil {
		return fmt.Errorf("recording VMM pids: %w", err)
	}
	r.watch(host, driver.ExitedRelay, r.relay)
	return host.ClaimRelay(ctx, driver.RelayStarted{
		Claim: driver.ClaimEndpoint{Network: driver.ClaimTCP,
			Address: r.slot.ClaimAddr()},
		ClaimValues: driver.ClaimValues{Environment: env,
			BuildLink:   r.req.Link().Claim(),
			UpstreamDNS: driver.UpstreamDNS(r.req.DNS)},
		GuestOS:     "linux",
		OldRelayFix: oldRelayFix,
	})
}

// vmOutputs are where the console of the VM name goes: outs and, verbose,
// stderr, each line with the VM's name.
func (d *Driver) vmOutputs(name string, outs ...io.Writer) []io.Writer {
	if d.Verbose {
		outs = append(outs, &prefixWriter{prefix: "[" + name + "] ", w: os.Stderr})
	}
	return outs
}

// watch reports v's exit through host as which's, with what it says of it;
// teardown stops the watch first.
func (r *run) watch(host driver.Host, which driver.ExitedPart, v *vmm) {
	r.stops = append(r.stops, driver.WatchExit(host, which, v.done, func() string {
		return v.ended(v)
	}))
}

// startBuild boots the build VM on the slot's bridge and records both VMMs.
func (r *run) startBuild(boot buildBoot) error {
	r.d.status("starting build...")
	cpus := driver.OrDefault(r.req.CPUs, buildVCPUs)
	mem := driver.OrDefault(r.req.MemoryMB, buildMemoryMB)
	var err error
	if r.build, err = startVMM(r.work, vmSpec{name: "build",
		cfg: buildConfig(r.slot, boot, cpus, mem), keep: r.req.KeepVMs,
		out: newConsole("build", "", r.d.vmOutputs("build")...), ended: buildStopped,
	}); err != nil {
		return err
	}
	if err := writePidFile(r.slot, r.relay, r.build); err != nil {
		return fmt.Errorf("recording VMM pids: %w", err)
	}
	return nil
}

// buildStopped says that v, the build VM, stopped, with its last console lines.
func buildStopped(v *vmm) string {
	what := fmt.Sprintf("the %s VM stopped", v.name)
	tail := consoleTail(v.console, 20)
	if tail == "" {
		return what
	}
	return fmt.Sprintf("%s; last %s console lines:\n%s", what, v.name, indent(tail))
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}

// teardown stops the exit watches, then stops both VMs and clears the slot's
// pid file (ORCH-04), or with --keep-vms leaves them running, the slot held
// by their pid file, says how to stop them, and returns what it left. Either
// way relay.log has all the relay VM's console holds by then.
func (r *run) teardown() (kept []string) {
	for _, stop := range r.stops {
		stop()
	}
	defer func() {
		if r.log != nil {
			_ = r.log.Close()
		}
	}()
	if r.req.KeepVMs {
		var ids []string
		for _, v := range []*vmm{r.relay, r.build} {
			if v == nil {
				continue
			}
			v.detach()
			ids = append(ids, fmt.Sprintf("%s %d", v.name, v.rec.pid))
			kept = append(kept, fmt.Sprintf("the %s VM running on slot %d (pid %d)",
				v.name, r.slot, v.rec.pid))
		}
		if len(kept) == 0 {
			return nil
		}
		fmt.Fprintf(os.Stderr, "[warden] --keep-vms: left VMs running on slot %d (%s); "+
			"consoles in %s; stop them with kill, or warden clean --driver "+
			"firecracker\n",
			r.slot, strings.Join(ids, ", "), r.work)
		return kept
	}
	for _, v := range []*vmm{r.build, r.relay} {
		if v != nil {
			v.stop()
		}
	}
	_ = os.Remove(pidFilePath(r.slot))
	return nil
}
