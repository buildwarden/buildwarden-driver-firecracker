//go:build linux

package firecracker

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden-driver-firecracker/internal/firecracker/guestfiles"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/linuxguest"
	"github.com/buildwarden/buildwarden/driver/relayvm"
)

// The embedded files a build writes into its work directory: the kernel, and
// on direct boot the base initramfs and the warden-io the initrd is composed
// of. They go with the work directory: no cache keeps them, as a copy that
// outlived the build would be one more to check.
const (
	buildKernel = "firecracker-vmlinux"
	buildInitrd = "firecracker-build-initramfs.cpio.gz"
	buildAgent  = "warden-io"
)

// delivery is a build VM ready to boot: how it boots, what its record names,
// and the per-build rootfs directory teardown removes.
type delivery struct {
	boot      buildBoot
	record    buildRecord
	rootfsDir string
}

// deliver puts warden-io and its launcher in front of the build VM, per build
// (BOOT-02, BOOT-03): on the disk path, a reflink copy of the raw image and
// the qemu Linux-guest CIDATA seed ending in `reboot -f`; on direct boot,
// warden-io appended to the launcher-only initramfs. The kernel, the launcher
// and warden-io are the driver's own, files. Nothing else crosses; trust, the
// script and the context come from the relay.
func deliver(files *guestfiles.Files, image, workDir, buildID, script string,
	link buildlink.Link) (*delivery, error) {
	kernel := filepath.Join(workDir, buildKernel)
	if err := os.WriteFile(kernel, files.Kernel, 0o600); err != nil {
		return nil, fmt.Errorf("writing the guest kernel: %w", err)
	}
	d := &delivery{
		boot:   buildBoot{Kernel: kernel},
		record: buildRecord{Kernel: kernel, Script: script},
	}
	if image != "" {
		if err := d.diskPath(files.WardenIO, image, workDir, buildID, link); err != nil {
			d.remove()
			return nil, err
		}
	} else if err := d.directBoot(files, workDir); err != nil {
		return nil, err
	} else {
		d.boot.LinkArgs = link.BootArgs()
	}
	cmdline := filepath.Join(workDir, seedKernelCmdline)
	args := buildConfig(0, d.boot, 1, 1).effectiveArgs()
	if err := os.WriteFile(cmdline, []byte(args+"\n"), 0o600); err != nil {
		d.remove()
		return nil, err
	}
	d.record.Cmdline = cmdline
	return d, nil
}

func (d *delivery) diskPath(wardenIO []byte, image, workDir, buildID string,
	link buildlink.Link) error {
	raw, err := EnsureRaw(image)
	if err != nil {
		return err
	}
	partUUID, err := rootPartUUID(raw)
	if err != nil {
		return err
	}
	d.rootfsDir = filepath.Join(WorkRoot(), buildID)
	if err := os.MkdirAll(d.rootfsDir, 0o700); err != nil {
		return err
	}
	rootfs := filepath.Join(d.rootfsDir, "rootfs.raw")
	if out, err := exec.Command("cp", "--reflink=auto", raw,
		rootfs).CombinedOutput(); err != nil {
		return fmt.Errorf("copying the build rootfs: %s: %w",
			strings.TrimSpace(string(out)), err)
	}
	d.boot.Rootfs, d.boot.PartUUID, d.record.Raw = rootfs, partUUID, raw
	return d.seed(wardenIO, workDir, link)
}

// seed writes the disk path's CIDATA seed, with wardenIO in it, and its ISO.
func (d *delivery) seed(wardenIO []byte, workDir string, link buildlink.Link) error {
	dir, err := linuxguest.SeedFrom(workDir, wardenIO, linuxguest.Reboot, link)
	if err != nil {
		return fmt.Errorf("generating cloud-init: %w", err)
	}
	iso := filepath.Join(workDir, "seed.iso")
	if err := linuxguest.GenerateSeedISO(dir, iso, "CIDATA"); err != nil {
		return fmt.Errorf("generating seed ISO: %w", err)
	}
	d.boot.Seed, d.record.SeedDir = iso, dir
	return nil
}

func (d *delivery) directBoot(files *guestfiles.Files, workDir string) error {
	base, agent := filepath.Join(workDir, buildInitrd), filepath.Join(workDir, buildAgent)
	if err := os.WriteFile(base, files.Initramfs, 0o600); err != nil {
		return fmt.Errorf("writing the launcher initramfs: %w", err)
	}
	if err := os.WriteFile(agent, files.WardenIO, 0o600); err != nil {
		return fmt.Errorf("writing warden-io: %w", err)
	}
	initrd := filepath.Join(workDir, "build-initrd")
	if err := relayvm.AppendFileCPIO(base, initrd, agent, "bin/warden-io"); err != nil {
		return fmt.Errorf("composing the build initrd: %w", err)
	}
	d.boot.Initrd = initrd
	d.record.Initrd, d.record.Agent = base, agent
	return nil
}

// remove deletes the per-build rootfs copy (ORCH-04).
func (d *delivery) remove() {
	if d.rootfsDir != "" {
		_ = os.RemoveAll(d.rootfsDir)
	}
}
