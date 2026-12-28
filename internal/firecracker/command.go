package firecracker

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// devVersion is the version of a driver that no release made.
const devVersion = "dev"

// Version is the driver's version: dev unless set at link time, as make build
// does with its VERSION. describe reports it, and cmd/warden-driver-firecracker
// gives it to the kit for the layer stamp (driver.PreparedBy).
var Version = devVersion

// BugURL is where the driver's defects are reported.
const BugURL = "https://github.com/buildwarden/buildwarden-driver-firecracker/issues/new"

// instructions is the page describe gives for what the driver needs on the
// host: this repository's installation page, at the tag of a released version,
// so that it says what that driver needs whatever later ones do, and on main
// for a dev build.
func instructions(version string) string {
	ref := "main"
	if version != devVersion {
		ref = "v" + version
	}
	return "https://github.com/buildwarden/buildwarden-driver-firecracker/blob/" + ref +
		"/docs/installation.md"
}

// imageOS is the system of the one guest the driver runs, and prepares an
// image for.
const imageOS = "linux"

// guest is the one guest describe states. Its architecture is written out and
// is not this build's: the driver's kernel, relay and guest binary are x86-64
// alone.
const guest = "vm:" + imageOS + "/amd64"

// Command is the firecracker driver as the kit runs it
// (specs/driver-contract/v1.md): cmd/warden-driver-firecracker's main is
// drivercmd.Main(firecracker.Command()).
func Command() *drivercmd.Driver {
	return &drivercmd.Driver{
		Describe: drivercmd.Describe{Name: "firecracker", Version: Version,
			Vendor: "buildwarden", BugURL: BugURL, Guests: []string{guest},
			External: &drivercmd.External{Executables: []string{"firecracker"},
				Instructions: instructions(Version)},
			Capabilities: drivercmd.Capabilities{Keep: "running", Exited: true,
				Containerfile: "translate", ImageOS: []string{imageOS},
				DefaultImageOS: imageOS, RelayShapes: []string{relayEntry}},
			Settings: Settings},
		Preflight: preflightCommand,
		Run:       runCommand,
		Reap:      reap,
		Doctor:    doctorCommand,
		Setup:     setupCommand,
		Prepare:   prepare,
		List:      list,
		Verify:    verify,
		Clean:     clean,
	}
}

// preflightCommand is the probe of run (Driver.Preflight).
func preflightCommand(_ context.Context, start *driver.Start) error {
	d, req, err := driverOf(start)
	if err != nil {
		return err
	}
	return d.Preflight(req)
}

// runCommand is the build (Driver.Run).
func runCommand(ctx context.Context, start *driver.Start, host driver.Host) ([]string, error) {
	d, req, err := driverOf(start)
	if err != nil {
		return nil, err
	}
	return d.Run(ctx, req, start, host)
}

// driverOf is the driver and the request of a start message: start.verbose
// shows both VMs' serial consoles, start.settings names the relay and its
// VM's size, and the request is requestOf's.
func driverOf(start *driver.Start) (*Driver, *driver.BuildRequest, error) {
	req, err := requestOf(start)
	if err != nil {
		return nil, nil, err
	}
	d := New()
	if d.relay, err = relaySettings(start.Settings); err != nil {
		return nil, nil, err
	}
	d.Verbose = start.Verbose
	return d, req, nil
}

// requestOf is what the driver's code reads of a start message: the image
// and the Containerfile's base image, the guest, the staged script, where
// work directories are made, whether to keep, and the shared VM settings of
// start.vm, which are warden's.
func requestOf(start *driver.Start) (*driver.BuildRequest, error) {
	req := &driver.BuildRequest{Image: start.Image, BaseImage: start.BaseImage,
		GuestOS: start.GuestOS, BuildScript: start.BuildScript,
		ContextDir: start.ContextDir, TempDir: start.TempDir, KeepVMs: start.Keep}
	vm, err := vmSettings(start.VM)
	if err != nil {
		return nil, err
	}
	req.CPUs, req.MemoryMB, req.BuildLink, req.DNS = vm.cpus, vm.memoryMB, vm.link, vm.dns
	return req, nil
}

// sharedVM is a request's vm object, parsed.
type sharedVM struct {
	cpus, memoryMB int
	// link is the zero value for the default link, and linkSource where it
	// was set.
	link       buildlink.Link
	linkSource string
	dns        []netip.Addr
}

// vmSettings parses a request's vm object, which may be absent. A build link
// or resolver that is not one is an invalid request: warden checked them.
func vmSettings(vm *driver.StartVM) (sharedVM, error) {
	out := sharedVM{linkSource: "default"}
	if vm == nil {
		return out, nil
	}
	out.cpus, out.memoryMB = vm.CPUs, vm.MemoryMB
	if vm.BuildLinkSource != "" {
		out.linkSource = vm.BuildLinkSource
	}
	if vm.BuildLink != "" {
		link, err := buildlink.Parse(vm.BuildLink)
		if err != nil {
			return out, &drivercmd.Error{Code: drivercmd.CodeInvalidRequest,
				Msg: fmt.Sprintf("vm.build_link %q: %v", vm.BuildLink, err)}
		}
		out.link = link
	}
	for _, s := range vm.DNS {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return out, &drivercmd.Error{Code: drivercmd.CodeInvalidRequest,
				Msg: fmt.Sprintf("vm.dns entry %q: %v", s, err)}
		}
		out.dns = append(out.dns, a)
	}
	return out, nil
}

// doctorCommand is doctor: the build link, its source and the launcher
// stamp, then the driver's own checks (Doctor), then the relay's keys, with
// nothing downloaded: a relay VM's size that cannot be had is the command's
// error. warden prints ok after it when nothing blocks.
func doctorCommand(_ context.Context, req *drivercmd.DoctorRequest) (bool, error) {
	return doctorWith(realHost{}, hostLocal, req)
}

// doctorWith is doctorCommand on host h, whose local addresses local tells.
func doctorWith(h host, local func(net.IP) bool, req *drivercmd.DoctorRequest) (bool,
	error) {
	vm, err := vmSettings(req.VM)
	if err != nil {
		return false, err
	}
	relay, err := relaySettings(req.Settings)
	if err != nil {
		return false, err
	}
	out := stdoutOf(req.Streams)
	link := vm.link.OrDefault()
	blocked := driver.ReportBuildLink(out, link, vm.linkSource, LauncherStamps())
	if doctor(h, out, local, link, vm.dns) {
		blocked = true
	}
	if hostCheck() != nil {
		return blocked, nil // refused above, and its memory is not read
	}
	_, err = relay.size(nil)
	return blocked, err
}

// setupCommand is setup: --slots network slots (RunSetup).
func setupCommand(_ context.Context, req *drivercmd.SetupRequest) error {
	return setupWith(realHost{}, req)
}

// setupWith is setupCommand on host h.
func setupWith(h host, req *drivercmd.SetupRequest) error {
	slots, _ := req.Settings.Int("slots")
	return runSetup(h, stdoutOf(req.Streams), SetupOptions{Slots: slots})
}

// prepare is image-prepare: the raw image builds copy, converted from a
// cloud image or a local one (PrepareImage).
func prepare(_ context.Context, req *drivercmd.PrepareRequest) (string, error) {
	if req.OS != imageOS {
		return "", driver.Fixable("ask for the os "+imageOS,
			"the firecracker driver prepares no %s image", req.OS)
	}
	return PrepareImage(req.Source)
}

// list is image-list: one line per prepared image.
func list(_ context.Context, req *drivercmd.ListRequest) (int, error) {
	images := ListImages()
	for _, p := range images {
		fmt.Fprintf(stdoutOf(req.Streams), "firecracker linux %s\n", p)
	}
	return len(images), nil
}

// verify is image-verify: it re-hashes the layer cache of the images.
func verify(_ context.Context, req *drivercmd.VerifyRequest) (int, int, error) {
	return LayerCache().Report(stdoutOf(req.Streams), "firecracker")
}

// clean is clean: the leftovers of every build no longer running, leaving
// those in keep_ids (Clean). warden clean --cache removes the whole cache
// directory, the driver's included, itself.
func clean(_ context.Context, req *drivercmd.CleanRequest) (int, error) {
	return Clean(stderrOf(req.Streams), req.TempDir, req.KeepIDs), nil
}

// The streams of a command that inherits the terminal; nil is the
// process's own.
func stdoutOf(s drivercmd.Streams) io.Writer {
	if s.Stdout == nil {
		return os.Stdout
	}
	return s.Stdout
}

func stderrOf(s drivercmd.Streams) io.Writer {
	if s.Stderr == nil {
		return os.Stderr
	}
	return s.Stderr
}
