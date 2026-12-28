package firecracker

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/resolvers"
)

// RunSetup is `warden setup --driver firecracker`: as root, once per boot,
// it makes opts.Slots network slots owned by the user who ran sudo, with the
// bridge table and WARDEN-FC rules that isolate them (Decision 4), and
// deletes the slots numbered opts.Slots and up, so the host has exactly those
// slots. It is idempotent: existing interfaces are verified, warden's own
// rules reloaded. It refuses to run while any slot is in use, since the reload would leave
// that slot's VMs unfiltered.
func RunSetup(out io.Writer, opts SetupOptions) error {
	return runSetup(realHost{}, out, opts)
}

// runSetup is RunSetup on host h.
func runSetup(h host, out io.Writer, opts SetupOptions) error {
	// A bad flag is refused the same on every host, before the host check.
	if opts.Slots != 0 {
		if err := ValidateSlotCount(opts.Slots); err != nil {
			return err
		}
	}
	if err := hostSupported(); err != nil {
		return err
	}
	return setup(h, out, opts)
}

// Doctor is `warden doctor --driver firecracker`: every preflight item plus
// the slots' sysctls and rules, host posture, reflink support and orphaned
// VMMs, one line each, and the relay's resolvers with their source (vmDNS,
// [vm] dns, when set). It changes nothing and returns true when a build
// cannot run.
func Doctor(out io.Writer, link buildlink.Link, vmDNS []netip.Addr) (blocked bool) {
	return doctor(realHost{}, out, hostLocal, link, vmDNS)
}

// report prints doctor's lines and tracks whether anything blocks a build.
type report struct {
	w       io.Writer
	blocked bool
}

func (r *report) line(status, what string, err error) {
	fmt.Fprintf(r.w, "%-5s %s\n", status, what)
	if err == nil {
		return
	}
	fmt.Fprintf(r.w, "      %v\n", err)
	var fe *driver.FixableError
	if errors.As(err, &fe) && fe.Fix != "" {
		fmt.Fprintf(r.w, "      to fix: %s\n", fe.Fix)
	}
}

// check reports err as a failure that blocks builds.
func (r *report) check(what string, err error) {
	if err != nil {
		r.blocked = true
		r.line("FAIL", what, err)
		return
	}
	r.line("ok", what, nil)
}

// warn reports err without blocking builds.
func (r *report) warn(what string, err error) {
	if err != nil {
		r.line("warn", what, err)
		return
	}
	r.line("ok", what, nil)
}

func doctor(h host, out io.Writer, local func(net.IP) bool, link buildlink.Link,
	vmDNS []netip.Addr) bool {
	r := &report{w: out}
	if err := hostCheck(); err != nil {
		r.check("host", err)
		return true
	}
	r.check("/dev/kvm", checkBuildKVM(h))
	r.check("firecracker", checkFirecracker(h))
	_, err := guestFiles()
	r.check("guest files", err)
	r.warn("disk-image builds (qemu-img, genisoimage)", checkDiskTools(h))
	slots, err := checkSlots(h)
	r.check("network slots owned by this user: "+fmtSlots(slots), err)
	root := h.euid() == 0
	r.buildLink(h, slots, slotUID(h), root)
	if root {
		r.check("host firewall posture", checkPosture(h))
	} else {
		r.skip("host firewall posture", "reading it needs root: "+rootDoctor)
	}
	dns, source, err := relayResolvers(h.readFile, local, link, vmDNS)
	what := "upstream DNS for the relay (from " + source + ")"
	if err == nil {
		what += ": " + resolvers.Join(dns)
	}
	r.check(what, err)
	if name, ok := sudoUser(h); ok {
		// The probe would write as root into the user's cache.
		fmt.Fprintf(out, "skip  reflink copies on the cache filesystem (probing them "+
			"as root would write into %s's cache: run doctor without sudo)\n", name)
	} else {
		r.warn("reflink copies on the cache filesystem", checkReflink(h))
	}
	r.warn("orphaned VMMs", checkOrphans(h, slots))
	return r.blocked
}

// rootDoctor is the privilege doctor needs to check every part (DRV-82).
const rootDoctor = "sudo warden doctor --driver firecracker"

// skip reports a check doctor could not make, never as sound.
func (r *report) skip(what, why string) {
	fmt.Fprintf(r.w, "skip  %s (%s)\n", what, why)
}

// part reports one part of the build link over slots: sound, or the first
// unsound slot's problem and how many more slots are unsound.
func (r *report) part(name string, slots []Slot, check func(Slot) *problem) {
	var first *problem
	var at Slot
	n := 0
	for _, s := range slots {
		if p := check(s); p != nil {
			if first == nil {
				first, at = p, s
			}
			n++
		}
	}
	if first == nil {
		r.check("build link: "+name, nil)
		return
	}
	what := fmt.Sprintf("slot %d: %s", at, first.what)
	if n > 1 {
		what += fmt.Sprintf(" (and %d more slot(s))", n-1)
	}
	r.check("build link: "+name, driver.Fixable(first.fix, "%s", what))
}

// buildLink reports each part of the build link over the slots owned by
// uid, the user builds run as (DRV-82); as root also slot rules. A TAP held
// by a process is no part here: it is unsound only at a build's start, and a
// running build holds its own.
func (r *report) buildLink(h host, slots []Slot, uid int, root bool) {
	parts := []string{partInterfaces, partSysctls, partAddresses, partFirewalld,
		partRules}
	if len(slots) == 0 {
		for _, p := range parts {
			r.skip("build link: "+p, "no slots to check")
		}
		return
	}
	r.part(partInterfaces, slots, func(s Slot) *problem {
		return checkInterfaces(h, s, uid, false)
	})
	r.part(partSysctls, slots, func(s Slot) *problem {
		return checkSysctls(h, slotSysctls(s))
	})
	if addrs, err := interfaceAddrs(h); err != nil {
		r.check("build link: "+partAddresses, err)
	} else {
		r.part(partAddresses, slots, func(s Slot) *problem {
			return checkAddresses(s, addrs)
		})
	}
	r.firewalld(h, slots, root)
	if root {
		r.check("build link: "+partRules, checkRules(h))
	} else {
		r.skip("build link: "+partRules, "reading them needs root: "+rootDoctor)
	}
}

// firewalld reports part firewalld: sound when firewalld is not running;
// skipped when it refuses a user its zones; as root, unsound then. Any other
// failure to tell a TAP's zone is that slot unsound (checkFirewalld).
func (r *report) firewalld(h host, slots []Slot, root bool) {
	what := "build link: " + partFirewalld
	if !firewalldRunning(h) {
		r.check(what, nil)
		return
	}
	probs := map[Slot]*problem{}
	for _, s := range slots {
		p, err := checkFirewalld(h, s, len(slots))
		if err != nil && root {
			r.check(what, err)
			return
		}
		if err != nil {
			r.skip(what, "firewalld does not let this user read its zones: "+
				rootDoctor)
			return
		}
		probs[s] = p
	}
	r.part(partFirewalld, slots, func(s Slot) *problem { return probs[s] })
}

func checkReflink(h host) error {
	if err := h.reflink(WorkRoot()); err != nil {
		return fmt.Errorf("each disk-image build copies its whole rootfs (%v); "+
			"a cache on btrfs or XFS (reflink=1) makes it instant", err)
	}
	return nil
}

// sudoUser is the user who ran sudo when warden runs as root under it: the
// user builds run as, whose slots, locks and cache doctor checks.
func sudoUser(h host) (string, bool) {
	name := h.getenv("SUDO_USER")
	return name, h.euid() == 0 && name != "" && name != "root"
}

// checkBuildKVM is checkKVM for the user builds run as. Root opens /dev/kvm
// whatever its group, so under sudo the user's kvm membership is checked.
func checkBuildKVM(h host) error {
	name, ok := sudoUser(h)
	if !ok {
		return checkKVM(h)
	}
	if !h.exists("/dev/kvm") {
		return driver.Fixable(kvmFix, "/dev/kvm is not present")
	}
	_, inKVM, err := h.lookupOwner(name)
	if err != nil {
		return err
	}
	if !inKVM {
		return driver.Fixable(fmt.Sprintf("sudo usermod -aG kvm %s, then log in again",
			name), "%s is not in the kvm group, so builds cannot open /dev/kvm", name)
	}
	return nil
}

// buildLockDir is the lock dir of the user builds run as (driver.LockDir, or
// under sudo the user's own).
func buildLockDir(h host) (string, error) {
	if name, ok := sudoUser(h); ok {
		return ownerLockDir(h, name)
	}
	return driver.LockDir(), nil
}

// checkOrphans reports VMMs recorded on a slot no build holds, and what of a
// slot's record it cannot look at, each with its own fix: warden clean and the
// next build kill the first and leave the second as they are. It reads the
// build user's pid files and creates no lock file, so under sudo it leaves
// nothing root-owned in the user's lock dir.
func checkOrphans(h host, slots []Slot) error {
	dir, err := buildLockDir(h)
	if err != nil {
		return err
	}
	var found []string
	var unseen []error
	for _, s := range slots {
		unlock, held, err := h.tryLock(filepath.Join(dir, s.LockName()+".lock"))
		if err != nil || held {
			continue
		}
		path := filepath.Join(dir, s.LockName()+".pids")
		look := lookAtSlot(h.readFile, func(p process) (bool, string, error) {
			return present(h, p)
		}, path)
		unlock()
		for _, u := range look.unseen {
			unseen = append(unseen, notUsed(s, u, path))
		}
		for _, v := range look.live {
			what := fmt.Sprintf("slot %d pid %d", s, v.pid)
			if v.keep {
				what += " (--keep-vms)"
			}
			found = append(found, what)
		}
	}
	var errs []error
	if len(found) > 0 {
		errs = append(errs, driver.Fixable("warden clean --driver firecracker (the next "+
			"build on the slot also kills them, unless --keep-vms left them)",
			"VMMs with no warden: %s", strings.Join(found, ", ")))
	}
	return joinFixable(append(errs, unseen...))
}
