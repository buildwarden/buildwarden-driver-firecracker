package firecracker

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/buildwarden/buildwarden-driver-firecracker/internal/firecracker/guestfiles"
	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/ledger"
)

// junkBesideTheDriver puts files of the names the driver once looked for
// beside itself there, beside the running test binary.
func junkBesideTheDriver(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"firecracker-vmlinux", "firecracker-build-initramfs.cpio.gz",
		"firecracker-build-initramfs.cpio.gz.link-channel", "warden-io-linux-amd64"} {
		p := filepath.Join(filepath.Dir(exe), name)
		if err := os.WriteFile(p, []byte("junk"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(p) })
	}
}

// A driver built without its guest files, as this test binary is, refuses the
// probe and the run of every build, whatever lies beside it, before it makes a
// work directory or saves its state.
func TestNoGuestFiles(t *testing.T) {
	supportedHost(t)
	isolateCache(t)
	junkBesideTheDriver(t)
	for name, start := range map[string]*driver.Start{
		"direct boot": {GuestOS: "linux"},
		"disk image":  {GuestOS: "linux", Image: "/disk.qcow2"},
	} {
		start.BuildID, start.TempDir = "b1", filepath.Join(t.TempDir(), "tmp")
		start.StateFile = filepath.Join(t.TempDir(), "state")
		_, run := runCommand(context.Background(), start, nil)
		for what, err := range map[string]error{"run": run,
			"probe": preflightCommand(context.Background(), start)} {
			if problemOf(err) != guestfiles.Missing || fixOrNone(err) != guestfiles.MissingFix {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
		for _, p := range []string{start.TempDir, start.StateFile} {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: run made %s (%v) before it refused", name, p, err)
			}
		}
	}
}

// Direct boot writes the embedded files, and not those beside the driver, into
// the work directory for the user alone, boots them with warden-io appended to
// the launcher, and describes them without an entry in the layer cache.
func TestDirectBootFromTheDriver(t *testing.T) {
	isolateCache(t)
	junkBesideTheDriver(t)
	files := haveGuestFiles(t)
	workDir := t.TempDir()
	st, err := New().stage(&driver.BuildRequest{}, &preflighted{files: files}, workDir, "b1")
	if err != nil {
		t.Fatal(err)
	}
	kernel, base := filepath.Join(workDir, "firecracker-vmlinux"),
		filepath.Join(workDir, "firecracker-build-initramfs.cpio.gz")
	for p, want := range map[string][]byte{kernel: files.Kernel, base: files.Initramfs} {
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s = %q, %v; want %q", p, got, err, want)
		}
		if fi, err := os.Stat(p); err == nil && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", p, fi.Mode())
		}
	}
	if st.dlv.boot.Kernel != kernel {
		t.Errorf("the VM boots the kernel %s", st.dlv.boot.Kernel)
	}
	initrd, err := os.ReadFile(st.dlv.boot.Initrd)
	if err != nil {
		t.Fatal(err)
	}
	appended, ok := bytes.CutPrefix(initrd, files.Initramfs)
	if !ok {
		t.Fatal("the initrd does not start with the embedded launcher")
	}
	zr, err := gzip.NewReader(bytes.NewReader(appended))
	if err != nil {
		t.Fatal(err)
	}
	if cpio, err := io.ReadAll(zr); err != nil || !bytes.Contains(cpio, files.WardenIO) ||
		!bytes.Contains(cpio, []byte("bin/warden-io\x00")) {
		t.Errorf("the initrd lacks the embedded warden-io (%v)", err)
	}

	d, err := ledger.DecodeVMDiskChain(st.env.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Layers) != 2 || d.Layers[0].Path != kernel || d.Layers[1].Path != base {
		t.Errorf("layers = %+v", d.Layers)
	}
	if _, err := os.Stat(LayerCache().Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the layer cache was written: %v", err)
	}
}

// A build that names no image boots directly. base_image, which held a
// Containerfile's FROM, names none, whether a catalog image or a file.
func TestNoImageIsDirectBoot(t *testing.T) {
	isolateCache(t)
	t.Setenv("PATH", t.TempDir()) // nothing to download or convert an image with
	files := haveGuestFiles(t)
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{"ubuntu:24.04", disk} {
		_, req, err := driverOf(&driver.Start{GuestOS: "linux", BaseImage: base})
		if err != nil {
			t.Fatal(err)
		}
		st, err := New().stage(req, &preflighted{files: files}, t.TempDir(), "b1")
		if err != nil {
			t.Errorf("base_image %s: %v", base, err)
		} else if st.dlv.boot.Initrd == "" || st.dlv.boot.Rootfs != "" {
			t.Errorf("base_image %s: boots %+v, want a direct boot", base, st.dlv.boot)
		}
	}
}

// A stale launcher refuses a direct-boot build with nothing written.
func TestStaleLauncherWritesNothing(t *testing.T) {
	isolateCache(t)
	files := haveGuestFiles(t)
	files.Stamp = nil
	workDir := t.TempDir()
	_, err := New().stage(&driver.BuildRequest{}, &preflighted{files: files}, workDir, "b1")
	if fixOrNone(err) != rebuildLauncher {
		t.Errorf("%v", err)
	}
	if left, _ := os.ReadDir(workDir); len(left) != 0 {
		t.Errorf("the refusal left %v", left)
	}
}

// The disk path's seed, and the volume made of it, hold the embedded
// warden-io, not the file beside the driver.
func TestSeedHoldsTheEmbeddedWardenIO(t *testing.T) {
	junkBesideTheDriver(t)
	t.Setenv("PATH", t.TempDir()) // the kit's own ISO writer
	files := haveGuestFiles(t)
	var d delivery
	if err := d.seed(files.WardenIO, t.TempDir(), buildlink.Default()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(d.record.SeedDir, "warden-io"), d.boot.Seed} {
		if b, err := os.ReadFile(p); err != nil || !bytes.Contains(b, files.WardenIO) {
			t.Errorf("%s lacks the embedded warden-io (%v)", p, err)
		}
	}
}
