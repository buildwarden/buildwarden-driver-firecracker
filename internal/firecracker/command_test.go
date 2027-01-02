package firecracker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/resolvers"
	"github.com/buildwarden/buildwarden/ledger"
)

// TestDescribe pins what describe reports: the platform this build is for, the
// one guest, which is x86-64 whatever the build is, the one program it needs
// on the host, the capabilities, the commands, setup's --slots, and the driver
// repository's issue URL. The relay's keys are TestDescribeRelayKeys'.
func TestDescribe(t *testing.T) {
	d, err := Command().Description()
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "firecracker" || d.Version != Version || d.Vendor != "buildwarden" ||
		d.BugURL != "https://github.com/buildwarden/buildwarden-driver-firecracker/"+
			"issues/new" {
		t.Errorf("describe = %s %s %s %s", d.Name, d.Version, d.Vendor, d.BugURL)
	}
	if want := []string{"run", "reap", "doctor", "setup", "image-prepare", "image-list",
		"image-verify", "clean"}; !slices.Equal(d.Commands, want) {
		t.Errorf("commands = %v, want %v", d.Commands, want)
	}
	if d.Host != runtime.GOOS+"/"+runtime.GOARCH ||
		!slices.Equal(d.Guests, []string{"vm:linux/amd64"}) {
		t.Errorf("describe states host %s, guests %v", d.Host, d.Guests)
	}
	wantExternal := &drivercmd.External{Executables: []string{"firecracker"},
		Instructions: "https://github.com/buildwarden/buildwarden-driver-firecracker/" +
			"blob/main/docs/installation.md"}
	if !reflect.DeepEqual(d.External, wantExternal) {
		t.Errorf("external = %+v, want %+v", d.External, wantExternal)
	}
	c := d.Capabilities
	if c.Shell || c.Keep != "running" || !c.Exited ||
		c.Containerfile != "" ||
		!slices.Equal(c.ImageOS, []string{"linux"}) || c.DefaultImageOS != "linux" ||
		!slices.Equal(c.RelayShapes, []string{"linux-vm/v1"}) {
		t.Errorf("capabilities = %+v", c)
	}
	if len(d.Flags) != 1 || d.Flags[0].Name != "slots" ||
		!slices.Equal(d.Flags[0].Commands, []string{"setup"}) {
		t.Errorf("flags = %+v, want setup's --slots alone", d.Flags)
	}
	if len(d.Ext) != 0 {
		t.Errorf("ext = %+v; want none", d.Ext)
	}
}

// TestDriverOf pins decision 6: run and its probe read every field of the
// start message the driver uses, start.vm's cpus, memory, build link and
// resolvers included, and start.verbose; a build link or resolver that is
// not one is an invalid request, refused before any work.
func TestDriverOf(t *testing.T) {
	start := &driver.Start{Image: "/i/disk.img", BaseImage: "ubuntu:24.04",
		GuestOS: "linux", BuildScript: "/s/build.sh", ContextDir: "/c", TempDir: "/t",
		Keep: true, Verbose: true, VM: &driver.StartVM{CPUs: 8, MemoryMB: 4096,
			BuildLink: "10.9.0.4/30", BuildLinkSource: "--build-link",
			DNS: []string{"10.20.0.53", "10.20.0.54"}}}
	d, req, err := driverOf(start)
	if err != nil {
		t.Fatal(err)
	}
	link, err := buildlink.Parse("10.9.0.4/30")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Verbose {
		t.Error("start.verbose did not reach the driver")
	}
	// base_image is a container guest's: the driver takes no image from it.
	if req.Image != "/i/disk.img" || req.BaseImage != "" ||
		req.GuestOS != "linux" || req.BuildScript != "/s/build.sh" ||
		req.ContextDir != "/c" || req.TempDir != "/t" || !req.KeepVMs ||
		req.CPUs != 8 || req.MemoryMB != 4096 || req.BuildLink != link ||
		len(req.DNS) != 2 || req.DNS[0].String() != "10.20.0.53" ||
		req.DNS[1].String() != "10.20.0.54" {
		t.Errorf("request = %+v", req)
	}
	if d, req, err := driverOf(&driver.Start{Image: "/i/disk.img"}); err != nil ||
		d.Verbose || req.KeepVMs || req.CPUs != 0 || req.MemoryMB != 0 ||
		!req.BuildLink.IsZero() || len(req.DNS) != 0 {
		t.Errorf("a start with no vm = %+v, %+v, %v", d, req, err)
	}

	vm, err := vmSettings(start.VM)
	if err != nil || vm.linkSource != "--build-link" {
		t.Errorf("vmSettings = %+v, %v; want the link's source kept", vm, err)
	}
	for _, vm := range []*driver.StartVM{nil, {DNS: []string{}}} {
		got, err := vmSettings(vm)
		if err != nil || !got.link.IsZero() || got.linkSource != "default" ||
			len(got.dns) != 0 {
			t.Errorf("vmSettings(%+v) = %+v, %v", vm, got, err)
		}
	}

	ctx := context.Background()
	for _, bad := range []*driver.StartVM{{BuildLink: "10.9.0.4/24"},
		{DNS: []string{"10.20.0.53", "not-an-address"}}} {
		start := &driver.Start{VM: bad}
		for name, err := range map[string]error{
			"vmSettings": func() error { _, err := vmSettings(bad); return err }(),
			"preflight":  preflightCommand(ctx, start),
			"run":        func() error { _, err := runCommand(ctx, start, nil); return err }(),
		} {
			var e *drivercmd.Error
			if !errors.As(err, &e) || e.Code != drivercmd.CodeInvalidRequest {
				t.Errorf("%s of %+v = %v, want an invalid request", name, bad, err)
			}
		}
	}
}

// doctorHost is a host doctor finds ready; a test build of the driver has no
// guest files.
func doctorHost() *fakeHost {
	h := newFakeHost().withSoundSlots(1, 1000)
	h.files["/dev/kvm"] = ""
	h.outputs["firecracker --version"] = "Firecracker v1.17.0\n"
	h.files[resolvers.ResolvConf] = "nameserver 8.8.8.8\n"
	return h
}

// TestDoctorCommand checks that doctor prints the lines warden printed for
// the linked driver, in the same order: the build link, its source and the
// launcher stamp, then the driver's checks with vm.dns.
func TestDoctorCommand(t *testing.T) {
	supportedHost(t)
	local := func(net.IP) bool { return false }
	link, err := buildlink.Parse("10.99.0.0/30")
	if err != nil {
		t.Fatal(err)
	}
	var linked bytes.Buffer
	wantBlocked := driver.ReportBuildLink(&linked, link, "--build-link", LauncherStamps())
	wantBlocked = doctor(doctorHost(), &linked, local, link, addrs("10.20.0.53")) ||
		wantBlocked
	var out bytes.Buffer
	blocked, err := doctorWith(doctorHost(), local, &drivercmd.DoctorRequest{
		Streams: drivercmd.Streams{Stdout: &out},
		VM: &driver.StartVM{BuildLink: "10.99.0.0/30", BuildLinkSource: "--build-link",
			DNS: []string{"10.20.0.53"}}})
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != linked.String() || blocked != wantBlocked {
		t.Errorf("doctor printed (blocked %v):\n%s\nwant (blocked %v):\n%s", blocked,
			out.String(), wantBlocked, linked.String())
	}
	for _, want := range []string{"10.99.0.0/30", "(--build-link)",
		"ok    /dev/kvm", "FAIL  guest files", "(from [vm] dns): 10.20.0.53"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out.String())
		}
	}
	if !blocked {
		t.Error("doctor with no guest files is not blocked")
	}
	if _, err := doctorWith(doctorHost(), local, &drivercmd.DoctorRequest{
		VM: &driver.StartVM{BuildLink: "nope"}}); drivercmd.ErrorObject(err).Code !=
		drivercmd.CodeInvalidRequest {
		t.Errorf("a build link that is not one gave %v", err)
	}
}

// TestSetupCommand checks that setup takes --slots and prints what the
// linked setup printed.
func TestSetupCommand(t *testing.T) {
	set, err := drivercmd.Resolve("firecracker", Settings, drivercmd.CmdSetup,
		[]string{"--slots=2"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := postureHost()
	h.fail["ip link show wfc1b"] = true
	var linked bytes.Buffer
	if err := setup(h, &linked, SetupOptions{Slots: 2}); err != nil {
		t.Fatal(err)
	}
	h = postureHost()
	h.fail["ip link show wfc1b"] = true
	var out bytes.Buffer
	err = setupWith(h, &drivercmd.SetupRequest{Streams: drivercmd.Streams{Stdout: &out},
		Settings: set})
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != linked.String() ||
		!strings.Contains(out.String(), "2 slot(s) for jeff") {
		t.Errorf("setup printed:\n%s\nwant:\n%s", out.String(), linked.String())
	}
	set, err = drivercmd.Resolve("firecracker", Settings, drivercmd.CmdSetup,
		[]string{"--slots=999"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	h = postureHost()
	if err := setupWith(h, &drivercmd.SetupRequest{Settings: set}); err == nil ||
		len(h.ran) != 0 {
		t.Errorf("--slots=999 gave %v and ran %v", err, h.ran)
	}
}

// isolateCache points the user cache, and so warden's cache and host locks,
// at a directory of the test's own.
func isolateCache(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir()) // Linux
	t.Setenv("HOME", t.TempDir())           // macOS UserCacheDir
	t.Setenv("LocalAppData", t.TempDir())   // Windows
}

func TestImageCommands(t *testing.T) {
	isolateCache(t)
	ctx := context.Background()
	if _, err := prepare(ctx, &drivercmd.PrepareRequest{OS: "windows"}); fixOf(t, err) !=
		"ask for the os linux" {
		t.Errorf("image-prepare of windows gave %v", err)
	}
	if err := os.MkdirAll(ImageDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	raws := []string{filepath.Join(ImageDir(), "jammy-0123456789ab.raw"),
		filepath.Join(ImageDir(), "noble-0123456789ab.raw")}
	for _, p := range append(raws, filepath.Join(ImageDir(), "noble.raw.tmp")) {
		if err := os.WriteFile(p, []byte("raw"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	n, err := list(ctx, &drivercmd.ListRequest{Streams: drivercmd.Streams{Stdout: &out}})
	want := "firecracker linux " + raws[0] + "\nfirecracker linux " + raws[1] + "\n"
	if err != nil || n != 2 || out.String() != want {
		t.Errorf("image-list = %d, %v:\n%s\nwant:\n%s", n, err, out.String(), want)
	}

	sum := sha256.Sum256([]byte("raw"))
	rawSHA := hex.EncodeToString(sum[:])
	if err := LayerCache().Record(raws[1], rawSHA, "",
		ledger.LayerSource{Kind: ledger.SourceURL, URL: "https://example.invalid/i"}); err != nil {
		t.Fatal(err)
	}
	var linked bytes.Buffer
	wantChecked, wantDrift, _ := LayerCache().Report(&linked, "firecracker")
	out.Reset()
	checked, drift, err := verify(ctx,
		&drivercmd.VerifyRequest{Streams: drivercmd.Streams{Stdout: &out}})
	if err != nil || checked != 1 || checked != wantChecked || drift != wantDrift ||
		drift != 0 || out.String() != linked.String() {
		t.Errorf("image-verify = %d, %d, %v:\n%s\nwant %d, %d:\n%s", checked, drift, err,
			out.String(), wantChecked, wantDrift, linked.String())
	}
}

// TestCleanKeepsIDs checks that clean leaves the work directories of a
// build in keep_ids and removes a dead one's.
func TestCleanKeepsIDs(t *testing.T) {
	isolateCache(t)
	tmp := t.TempDir()
	const kept, dead = "keep1234", "dead5678"
	var keptDirs, deadDirs []string
	for _, id := range []string{kept, dead} {
		dirs := []string{filepath.Join(WorkRoot(), id),
			filepath.Join(tmp, "warden-firecracker-"+id+"-x1y2")}
		for _, d := range dirs {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if id == kept {
			keptDirs = dirs
		} else {
			deadDirs = dirs
		}
	}
	var stderr bytes.Buffer
	n, err := clean(context.Background(), &drivercmd.CleanRequest{
		Streams: drivercmd.Streams{Stderr: &stderr}, KeepIDs: []string{kept},
		TempDir: tmp})
	if err != nil || n != 2 {
		t.Fatalf("clean = %d, %v:\n%s", n, err, stderr.String())
	}
	for _, d := range keptDirs {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("the kept build's %s was removed", d)
		}
	}
	for _, d := range deadDirs {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("the dead build's %s is still there", d)
		}
		if !strings.Contains(stderr.String(), "Removed firecracker work dir: "+d+"\n") {
			t.Errorf("clean printed no line for %s:\n%s", d, stderr.String())
		}
	}
}
