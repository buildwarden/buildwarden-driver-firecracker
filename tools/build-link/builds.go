//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/buildwarden/buildwarden-driver-firecracker/tools/build-link/report"
)

// The two ways a build boots, each a configuration whose class the guide
// states.
const (
	wayDisk   = "disk"
	wayDirect = "direct"
)

// diskImage is the image the disk-image builds run in, prepared before the
// cases.
const diskImage = "ubuntu:24.04"

// probeScript is the build of either way: it fetches the probe and its spec
// from the context and runs it.
const probeScript = `#!/bin/sh
set -e
warden-io fetch build-link-probe -o /tmp/build-link-probe
warden-io fetch spec.json -o /tmp/spec.json
chmod 0755 /tmp/build-link-probe
/tmp/build-link-probe /tmp/spec.json
`

// built is one build's outcome.
type built struct {
	code      int
	output    string
	dir, tmp  string // the build's output directory and its tmpdir
	result    report.Result
	hasResult bool
	// ledger is warden inspect --json's output, ledgerOK whether it verified.
	ledger   string
	ledgerOK bool
}

// buildCtx writes a build's context under dir: the probe, its spec, and
// script as build.sh.
func (p *prog) buildCtx(dir, script string, spec report.Spec) error {
	ctx := filepath.Join(dir, "ctx")
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(ctx, 0o755); err != nil {
		return err
	}
	b, err := os.ReadFile(p.probe)
	if err != nil {
		return err
	}
	spec2, _ := json.Marshal(spec)
	files := map[string]string{"build-link-probe": string(b), "spec.json": string(spec2),
		"build.sh": script}
	for name, content := range files {
		err := os.WriteFile(filepath.Join(ctx, name), []byte(content), 0o755)
		if err != nil {
			return err
		}
	}
	return chownTree(dir, p.uid, p.gid)
}

func chownTree(dir string, uid, gid int) error {
	return filepath.Walk(dir, func(path string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, gid)
	})
}

// prepareDisk prepares diskImage, as the build user, and keeps the file that
// warden prints for a build to name.
func (p *prog) prepareDisk() error {
	code, out := p.cmd("image-prepare", true, p.warden, "image", "prepare", "--driver",
		"firecracker", diskImage)
	if p.disk = preparedFile(out); code != 0 || p.disk == "" {
		return fmt.Errorf("warden image prepare %s exited %d and named the file %q: see "+
			"its evidence", diskImage, code, p.disk)
	}
	return nil
}

// preparedFile is the file warden image prepare says it made, "" for none.
func preparedFile(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if file, ok := strings.CutPrefix(line, "Base image ready: "); ok {
			return strings.TrimSpace(file)
		}
	}
	return ""
}

// buildArgs is the warden build command of a build under dir.
func (p *prog) buildArgs(dir, way string, extra []string) []string {
	ctx := filepath.Join(dir, "ctx")
	args := []string{p.warden, "build", "--driver", "firecracker", "--no-compress",
		"-o", filepath.Join(dir, "out"), "--tmpdir", filepath.Join(dir, "tmp"),
		"--script", filepath.Join(ctx, "build.sh")}
	args = append(args, extra...)
	if way == wayDisk {
		args = append(args, "--image", p.disk)
	}
	return append(args, ctx)
}

// build runs one build as the user and reads the probe's result from its
// output.
func (p *prog) build(name, way string, spec report.Spec, extra ...string) built {
	dir := filepath.Join(p.out, fmt.Sprintf("%03d-%s", p.seq+1, name))
	b := built{dir: filepath.Join(dir, "out"), tmp: filepath.Join(dir, "tmp"), code: -1}
	if err := p.buildCtx(dir, probeScript, spec); err != nil {
		b.output = err.Error()
		return b
	}
	b.code, b.output = p.cmd(name, true, p.buildArgs(dir, way, extra)...)
	b.result, b.hasResult = readResult(b.output)
	if !b.hasResult {
		if log, err := os.ReadFile(filepath.Join(b.dir, "build-output.log")); err == nil {
			b.result, b.hasResult = readResult(string(log))
		}
	}
	return b
}

func readResult(out string) (report.Result, bool) {
	var r report.Result
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		if _, js, ok := strings.Cut(sc.Text(), report.Marker); ok {
			return r, json.Unmarshal([]byte(js), &r) == nil
		}
	}
	return r, false
}

// holder is a direct-boot build that holds a slot until stopped: the
// "another build running" of case 2. Its process is warden itself, run as
// the user, so that stop's signal reaches warden: runuser, which runs the
// other builds, passes no SIGINT on, and warden would outlive the case.
type holder struct {
	c    *exec.Cmd
	log  *os.File
	done chan struct{}
}

// holderStop is how long stop waits for the holder to end after SIGINT,
// and then after SIGKILL for its VMMs to be gone.
const holderStop = 2 * time.Minute

// startHolder starts the holder and waits until its VMs run.
func (p *prog) startHolder(name string) (*holder, error) {
	p.seq++
	dir := filepath.Join(p.out, fmt.Sprintf("%03d-%s", p.seq, name))
	if err := p.buildCtx(dir, "#!/bin/sh\nsleep 900\n",
		report.Spec{Mode: report.ModeLook}); err != nil {
		return nil, err
	}
	log, err := os.Create(filepath.Join(p.out, fmt.Sprintf("%03d-%s.log", p.seq, name)))
	if err != nil {
		return nil, err
	}
	args := p.buildArgs(dir, wayDirect, nil)
	c := exec.Command(args[0], args[1:]...)
	c.Dir, c.Env = p.out, p.userEnv()
	c.Stdout, c.Stderr = log, log
	// Its own process group, so that a holder that ignores SIGINT is killed
	// with its driver.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{
		Uid: uint32(p.uid), Gid: uint32(p.gid), Groups: p.groups}}
	fmt.Fprintf(log, "$ %s (as %s)\n", strings.Join(args, " "), p.user)
	if err := c.Start(); err != nil {
		log.Close()
		return nil, err
	}
	h := &holder{c: c, log: log, done: make(chan struct{})}
	go func() { _ = c.Wait(); close(h.done) }()
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); {
		if vmms() >= 2 {
			return h, nil
		}
		select {
		case <-h.done:
			h.stop()
			return nil, fmt.Errorf("the second build exited before its VMs ran " +
				"(its log is the evidence)")
		case <-time.After(time.Second):
		}
	}
	h.stop()
	return nil, fmt.Errorf("the second build's VMs did not start within 3 minutes " +
		"(its log is the evidence)")
}

// running is whether the holder's build is still running.
func (h *holder) running() bool {
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

// stop ends the holder as Ctrl-C would, SIGINT to warden, and waits for it
// to exit; past holderStop it kills warden's process group and waits for
// the VMMs to be gone, as the driver ends them once warden is gone. What it
// saw ends the holder's log.
func (h *holder) stop() {
	_ = h.c.Process.Signal(syscall.SIGINT)
	select {
	case <-h.done:
		fmt.Fprintf(h.log, "build-link: stopped with SIGINT: %v\n", h.c.ProcessState)
	case <-time.After(holderStop):
		_ = syscall.Kill(-h.c.Process.Pid, syscall.SIGKILL)
		<-h.done
		left := 0
		for deadline := time.Now().Add(holderStop); time.Now().Before(deadline); {
			if left = vmms(); left == 0 {
				break
			}
			time.Sleep(time.Second)
		}
		fmt.Fprintf(h.log, "build-link: not ended %s after SIGINT, so killed; %d "+
			"VMM(s) left after\n", holderStop, left)
	}
	h.log.Close()
}
