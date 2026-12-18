//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/buildwarden/buildwarden-driver-firecracker/tools/build-link/report"
)

// breakage is one part of slot 0 broken: the commands that break it, those
// that undo what setup would not (setup remakes the rest), and what is
// expected: a build refused with want, or, for a part only root sees,
// doctor reporting it.
type breakage struct {
	what     string
	brk      [][]string
	undo     [][]string
	want     string
	doctored bool
}

func sh(args ...string) []string { return args }

var breakages = []breakage{
	{what: "a dummy port on wfc0b",
		brk: [][]string{sh("ip", "link", "add", "bl-dummy", "type", "dummy"),
			sh("ip", "link", "set", "bl-dummy", "master", "wfc0b")},
		undo: [][]string{sh("ip", "link", "del", "bl-dummy")},
		want: "build link: slot interfaces: slot 0: wfc0b has port bl-dummy"},
	{what: "wfc0r off the bridge",
		brk:  [][]string{sh("ip", "link", "set", "wfc0r", "nomaster")},
		want: "build link: slot interfaces: slot 0: wfc0r is not a port of wfc0b"},
	{what: "an address on wfc0b",
		brk:  [][]string{sh("ip", "addr", "add", "10.254.254.1/30", "dev", "wfc0b")},
		undo: [][]string{sh("ip", "addr", "del", "10.254.254.1/30", "dev", "wfc0b")},
		want: "build link: slot addresses: slot 0: wfc0b has address 10.254.254.1/30"},
	{what: "a second address on wfc0u",
		brk:  [][]string{sh("ip", "addr", "add", "10.254.254.5/30", "dev", "wfc0u")},
		undo: [][]string{sh("ip", "addr", "del", "10.254.254.5/30", "dev", "wfc0u")},
		want: "build link: slot addresses: slot 0: wfc0u has "},
	{what: "disable_ipv6 on wfc0b changed",
		brk:  [][]string{sh("sysctl", "-qw", "net.ipv6.conf.wfc0b.disable_ipv6=0")},
		undo: [][]string{sh("sysctl", "-qw", "net.ipv6.conf.wfc0b.disable_ipv6=1")},
		want: "build link: slot sysctls: slot 0: net.ipv6.conf.wfc0b.disable_ipv6 is 0, " +
			"setup sets 1"},
	{what: "rp_filter on wfc0u changed",
		brk:  [][]string{sh("sysctl", "-qw", "net.ipv4.conf.wfc0u.rp_filter=0")},
		undo: [][]string{sh("sysctl", "-qw", "net.ipv4.conf.wfc0u.rp_filter=1")},
		want: "net.ipv4.conf.wfc0u.rp_filter is 0, setup sets 1"},
	{what: "arp_ignore on wfc0b changed",
		brk:  [][]string{sh("sysctl", "-qw", "net.ipv4.conf.wfc0b.arp_ignore=0")},
		undo: [][]string{sh("sysctl", "-qw", "net.ipv4.conf.wfc0b.arp_ignore=8")},
		want: "net.ipv4.conf.wfc0b.arp_ignore is 0, setup sets 8"},
	{what: "ip_forward off (the probe of run refuses it)",
		brk:  [][]string{sh("sysctl", "-qw", "net.ipv4.ip_forward=0")},
		undo: [][]string{sh("sysctl", "-qw", "net.ipv4.ip_forward=1")},
		want: "build link: slot sysctls: net.ipv4.ip_forward is 0, setup sets 1"},
	{what: "an extra rule in WARDEN-FC-FWD", doctored: true,
		brk: [][]string{sh("iptables", "-w", "-A", "WARDEN-FC-FWD", "-i", "bl-none", "-j",
			"ACCEPT")},
		undo: [][]string{sh("iptables", "-w", "-D", "WARDEN-FC-FWD", "-i", "bl-none", "-j",
			"ACCEPT")}},
	{what: "a rule inserted before INPUT's jump", doctored: true,
		brk: [][]string{sh("iptables", "-w", "-I", "INPUT", "1", "-i", "bl-none", "-j",
			"ACCEPT")},
		undo: [][]string{sh("iptables", "-w", "-D", "INPUT", "-i", "bl-none", "-j",
			"ACCEPT")}},
	{what: "an extra rule in warden_fc", doctored: true,
		brk: [][]string{sh("nft", "add", "rule", "bridge", "warden_fc", "forward",
			"iifname", "bl-none", "accept")}},
}

// caseBroken is case 4 for each part but firewalld (caseFirewalld).
func (p *prog) caseBroken() {
	for i, br := range breakages {
		id := fmt.Sprintf("4.%d", i+1)
		p.undo = append(p.undo, func() { p.undoAll(br.undo) })
		var ok bool
		var why string
		if err := p.breakIt(br.brk); err != nil {
			ok, why = false, "breaking it failed: "+err.Error()
		} else if br.doctored {
			ok, why = p.expectDoctor("slot rules")
		} else {
			ok, why = p.expectRefused(id, br.want)
		}
		p.undo = p.undo[:len(p.undo)-1]
		p.undoAll(br.undo)
		ok, why = p.restored(id, ok, why)
		p.result(id, br.what, ok, why)
	}
	p.heldTap()
}

func (p *prog) breakIt(cmds [][]string) error {
	for _, c := range cmds {
		if err := p.root("break", c...); err != nil {
			return err
		}
	}
	return nil
}

func (p *prog) undoAll(cmds [][]string) {
	for _, c := range cmds {
		_ = p.root("undo", c...)
	}
}

// expectRefused: a build of each way is refused with want, exit 1, no VM
// started and nothing left.
func (p *prog) expectRefused(id, want string) (bool, string) {
	var bad []string
	for _, way := range []string{wayDisk, wayDirect} {
		b := p.build("refused-"+id+"-"+way, way, report.Spec{Mode: report.ModeLook})
		switch {
		case b.code != 1:
			bad = append(bad, fmt.Sprintf("%s: exit %d, not 1", way, b.code))
		case !strings.Contains(b.output, want):
			bad = append(bad, fmt.Sprintf("%s: the refusal lacks %q", way, want))
		}
		if n := vmms(); n != 0 {
			bad = append(bad, fmt.Sprintf("%s: %d VMM(s) running", way, n))
		}
		if left := p.workLeft(b.tmp); len(left) > 0 {
			bad = append(bad, fmt.Sprintf("%s: left %v", way, left))
		}
	}
	return len(bad) == 0, strings.Join(bad, "; ")
}

// expectDoctor: sudo warden doctor reports part unsound and is blocked;
// warden doctor without root reports it skip.
func (p *prog) expectDoctor(part string) (bool, string) {
	var bad []string
	code, out := p.doctor("doctor-root", true)
	if code == 0 || !strings.Contains(out, "FAIL  build link: "+part) {
		bad = append(bad, fmt.Sprintf("sudo warden doctor exited %d without FAIL %s",
			code, part))
	}
	if _, out := p.doctor("doctor-user", false); !strings.Contains(out,
		"skip  build link: "+part) {
		bad = append(bad, "warden doctor without root does not report "+part+" skip")
	}
	return len(bad) == 0, strings.Join(bad, "; ")
}

// restored: setup restores the slots and a build passes after the case.
func (p *prog) restored(id string, ok bool, why string) (bool, string) {
	if code, _ := p.setup("setup-" + id); code != 0 {
		return false, joinWhy(why, fmt.Sprintf("setup after it exited %d", code))
	}
	if b := p.build("after-"+id, wayDirect, report.Spec{Mode: report.ModeLook}); b.code !=
		0 {
		return false, joinWhy(why, fmt.Sprintf("a build after setup exited %d", b.code))
	}
	return ok, why
}

// heldTap is case 4's process holding wfc0g, which the build cannot share.
func (p *prog) heldTap() {
	id := fmt.Sprintf("4.%d", len(breakages)+1)
	what := "a process holding wfc0g"
	self, err := os.Executable()
	if err != nil {
		p.result(id, what, false, err.Error())
		return
	}
	hold := exec.Command(self, "hold-tap", "wfc0g")
	if err := hold.Start(); err != nil {
		p.result(id, what, false, err.Error())
		return
	}
	stop := func() { _ = hold.Process.Kill(); _ = hold.Wait() }
	p.undo = append(p.undo, stop)
	time.Sleep(time.Second)
	ok, why := p.expectRefused(id, "build link: slot interfaces: slot 0: wfc0g is held "+
		"by a process no build of this user records")
	p.undo = p.undo[:len(p.undo)-1]
	stop()
	ok, why = p.restored(id, ok, why)
	p.result(id, what, ok, why)
}

// holdTap attaches to the TAP name and holds it until killed.
func holdTap(name string) error {
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR, 0)
	if err != nil {
		return err
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		return err
	}
	ifr.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		return fmt.Errorf("attaching %s: %w", name, err)
	}
	for {
		time.Sleep(time.Hour)
	}
}
