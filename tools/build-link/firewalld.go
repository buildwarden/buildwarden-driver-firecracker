//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/buildwarden/buildwarden-driver-firecracker/tools/build-link/report"
)

// firewalldState is firewalld as the case found it: running or not, and
// the trusted zone's interfaces, runtime and permanent.
type firewalldState struct {
	active             bool
	runtime, permanent []string
}

func (p *prog) trusted(name string, permanent bool) []string {
	args := []string{"firewall-cmd", "--zone=trusted", "--list-interfaces"}
	if permanent {
		args = append(args, "--permanent")
	}
	_, out := p.cmd(name, false, args...)
	return strings.Fields(out)
}

// caseFirewalld is case 4's firewalld part: with firewalld running (started
// for the case if it was stopped), wfc0u out of the trusted zone makes setup
// refuse, sudo doctor report firewalld unsound and the build refuse; or,
// where firewalld does not answer the build's user, the build is not refused
// by its check and doctor reports firewalld skip. The fix, run as the guide
// prints it, makes setup, sudo doctor and a build pass. firewalld and the
// trusted zone are then put back as found.
func (p *prog) caseFirewalld() {
	id, what := fmt.Sprintf("4.%d", len(breakages)+2), "wfc0u out of firewalld's "+
		"trusted zone"
	if _, err := exec.LookPath("firewall-cmd"); err != nil {
		p.skipped(id, what, "firewalld is not installed on this host")
		return
	}
	var was firewalldState
	was.active = p.root("firewalld-active", "systemctl", "is-active", "-q",
		"firewalld") == nil
	p.undo = append(p.undo, func() { p.firewalldBack(was) })
	ok, why := p.firewalldCase(&was)
	p.undo = p.undo[:len(p.undo)-1]
	p.firewalldBack(was)
	ok, why = p.restored(id, ok, why)
	p.result(id, what, ok, why)
}

func (p *prog) firewalldCase(was *firewalldState) (bool, string) {
	if !was.active {
		err := p.root("firewalld-start", "systemctl", "start", "firewalld")
		if err != nil {
			return false, "starting firewalld failed: " + err.Error()
		}
	}
	was.runtime = p.trusted("trusted-runtime", false)
	was.permanent = p.trusted("trusted-permanent", true)
	if slices.Contains(was.runtime, "wfc0u") {
		if err := p.root("trusted-remove", "firewall-cmd", "--zone=trusted",
			"--remove-interface=wfc0u"); err != nil {
			return false, err.Error()
		}
	}
	code, out := p.cmd("zone-as-user", true, "firewall-cmd",
		"--get-zone-of-interface=wfc0u")
	answers := code == 0 || strings.Contains(out, "no zone")
	_ = os.WriteFile(filepath.Join(p.out, "firewalld-found.txt"), []byte(fmt.Sprintf(
		"running: %v\ntrusted (runtime): %v\ntrusted (permanent): %v\n"+
			"answers the build user: %v\n", was.active, was.runtime, was.permanent,
		answers)), 0o644)

	const row = "build link: firewalld: slot 0: firewalld puts wfc0u in"
	var bad []string
	code, out = p.setup("setup-untrusted")
	if code == 0 || !strings.Contains(out, row) {
		bad = append(bad, fmt.Sprintf("setup exited %d without the firewalld row",
			code))
	}
	if code, out := p.doctor("doctor-root-untrusted", true); code == 0 ||
		!strings.Contains(out, "FAIL  build link: firewalld") {
		bad = append(bad, fmt.Sprintf("sudo warden doctor exited %d without FAIL "+
			"firewalld", code))
	}
	if answers {
		if ok, why := p.expectRefused("firewalld", row); !ok {
			bad = append(bad, why)
		}
	} else {
		bad = append(bad, p.firewalldUnanswered()...)
	}
	return p.firewalldFixed(bad)
}

// firewalldUnanswered: where firewalld does not tell the build's user a
// zone, the build is not refused by it, and doctor without root reports
// firewalld skip.
func (p *prog) firewalldUnanswered() []string {
	var bad []string
	look := report.Spec{Mode: report.ModeLook}
	if b := p.build("unanswered-firewalld", wayDirect, look); strings.Contains(b.output,
		"build link: firewalld") {
		bad = append(bad, "the build was refused on a zone firewalld does not tell it")
	}
	_, out := p.doctor("doctor-user-untrusted", false)
	if !strings.Contains(out, "skip  build link: firewalld") {
		bad = append(bad, "warden doctor without root does not report firewalld skip")
	}
	return bad
}

// firewalldFixed runs the fix as the guide prints it, then expects setup,
// sudo doctor and a build to pass.
func (p *prog) firewalldFixed(bad []string) (bool, string) {
	fix := fmt.Sprintf("for i in $(seq 0 %d); do firewall-cmd --permanent --zone=trusted "+
		"--add-interface=wfc${i}u; done && firewall-cmd --reload", p.slots-1)
	if err := p.root("firewalld-fix", "sh", "-c", fix); err != nil {
		bad = append(bad, "the fix failed: "+err.Error())
	}
	if code, _ := p.setup("setup-trusted"); code != 0 {
		bad = append(bad, fmt.Sprintf("setup after the fix exited %d", code))
	}
	_, out := p.doctor("doctor-root-trusted", true)
	if !strings.Contains(out, "ok    build link: firewalld") ||
		!strings.Contains(out, "ok    build link: slot rules") {
		bad = append(bad, "sudo warden doctor after the fix does not report firewalld "+
			"and slot rules ok")
	}
	if b := p.build("trusted", wayDirect, report.Spec{Mode: report.ModeLook}); b.code != 0 {
		bad = append(bad, fmt.Sprintf("a build after the fix exited %d", b.code))
	}
	return len(bad) == 0, strings.Join(bad, "; ")
}

// firewalldBack puts the trusted zone's interfaces, permanent and runtime,
// and firewalld's running state back as found.
func (p *prog) firewalldBack(was firewalldState) {
	if p.root("firewalld-running", "systemctl", "is-active", "-q", "firewalld") != nil {
		return
	}
	p.syncTrusted(was.permanent, true)
	_ = p.root("firewalld-reload", "firewall-cmd", "--reload")
	p.syncTrusted(was.runtime, false)
	if !was.active {
		_ = p.root("firewalld-stop", "systemctl", "stop", "firewalld")
	}
}

// syncTrusted makes the trusted zone's interfaces, permanent or runtime,
// those of want.
func (p *prog) syncTrusted(want []string, permanent bool) {
	now := p.trusted("trusted-now", permanent)
	for _, i := range now {
		if !slices.Contains(want, i) {
			p.editTrusted("remove", i, permanent)
		}
	}
	for _, i := range want {
		if !slices.Contains(now, i) {
			p.editTrusted("add", i, permanent)
		}
	}
}

func (p *prog) editTrusted(op, iface string, permanent bool) {
	args := []string{"firewall-cmd", "--zone=trusted", "--" + op + "-interface=" + iface}
	if permanent {
		args = append(args, "--permanent")
	}
	_ = p.root(op+"-trusted", args...)
}
