package firecracker

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden-driver-firecracker/internal/firecracker/guestfiles"
	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// haveGuestFiles gives the driver small stand-ins for its guest files, with a
// current stamp: a test build embeds none.
func haveGuestFiles(t *testing.T) *guestfiles.Files {
	t.Helper()
	files := &guestfiles.Files{WardenIO: []byte("the warden-io"), Kernel: []byte("kernel"),
		Initramfs: []byte("initramfs"), Stamp: []byte("WARDEN_LINK_CHANNEL=1\n")}
	old := guestFiles
	guestFiles = func() (*guestfiles.Files, error) { return files, nil }
	t.Cleanup(func() { guestFiles = old })
	return files
}

// doctorOutput is what doctor prints on a sound host, and whether it blocks.
func doctorOutput(t *testing.T) (string, bool) {
	t.Helper()
	var out bytes.Buffer
	blocked, err := doctorWith(doctorHost(), func(net.IP) bool { return false },
		&drivercmd.DoctorRequest{Streams: drivercmd.Streams{Stdout: &out}})
	if err != nil {
		t.Fatal(err)
	}
	return out.String(), blocked
}

// doctor fails on a driver built without its guest files, as this test binary
// is, with the fix, and on a sound host for that alone.
func TestDoctorGuestFiles(t *testing.T) {
	supportedHost(t)
	out, blocked := doctorOutput(t)
	want := "FAIL  guest files\n" +
		"      this warden-driver-firecracker was built without its guest files\n" +
		"      to fix: build it with 'make build' in buildwarden-driver-firecracker, " +
		"which embeds them\n"
	if !blocked || !strings.Contains(out, want) ||
		!strings.Contains(out, "\nfirecracker direct-boot launcher initramfs: not found\n") {
		t.Errorf("without guest files (blocked %v):\n%s", blocked, out)
	}
	haveGuestFiles(t)
	if out, blocked = doctorOutput(t); blocked || !strings.Contains(out, "ok    guest files\n") ||
		!strings.Contains(out, "initramfs: link-channel stamp current\n") {
		t.Errorf("with guest files (blocked %v):\n%s", blocked, out)
	}
}

// An embedded launcher whose stamp is not this kit's channel is refused, and
// doctor's line says so with the same fix.
func TestStaleLauncher(t *testing.T) {
	files := haveGuestFiles(t)
	files.Stamp = []byte("WARDEN_LINK_CHANNEL=0\n")
	err := launcherStamp(files).Check()
	if !strings.Contains(problemOf(err), "firecracker direct-boot launcher initramfs "+
		"predates the configurable build link and must be rebuilt once (the embedded stamp "+
		"holds link channel 0;") ||
		fixOrNone(err) != "make build in buildwarden-driver-firecracker" {
		t.Errorf("%q (%s)", problemOf(err), fixOrNone(err))
	}
	if got := LauncherStamps()[0].Report(); !strings.HasSuffix(got, "link-channel stamp "+
		"stale; rebuild it once: make build in buildwarden-driver-firecracker") {
		t.Errorf("doctor's line: %q", got)
	}
}

// A driver without its guest files refuses before it looks at KVM, Firecracker
// or a slot: nothing on the host makes it one to use.
func TestNoGuestFilesIsTheFirstRefusal(t *testing.T) {
	supportedHost(t)
	h := newFakeHost()
	_, err := New().requestPreflight(h, func(net.IP) bool { return false },
		&driver.BuildRequest{})
	if problemOf(err) != guestfiles.Missing || fixOrNone(err) != guestfiles.MissingFix ||
		len(h.ran) != 0 {
		t.Errorf("%v, after %q", err, h.ran)
	}
}
