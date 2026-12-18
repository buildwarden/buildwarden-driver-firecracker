package firecracker

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
)

// The build link's parts (DRV-79 to DRV-82). Both configurations, the
// disk-image and the direct-boot build, are by configuration: the build VM's
// only NIC is on a slot that setup makes as root, that outlives builds, and
// whose upstream TAP holds a host address. The guide, the errors and doctor
// name the parts alike. Every expectation is read from setup's own command
// list (slotSteps, setupSteps), so setup and the checks cannot drift apart.
const (
	partInterfaces = "slot interfaces"
	partSysctls    = "slot sysctls"
	partAddresses  = "slot addresses"
	partFirewalld  = "firewalld"
	partRules      = "slot rules"
)

// netDir is where the kernel lists a host's interfaces.
const netDir = "/sys/class/net/"

// problem is an unsound part: what is wrong and the fix.
type problem struct{ what, fix string }

func setupProblem(format string, args ...any) *problem {
	return &problem{what: fmt.Sprintf(format, args...), fix: setupFix}
}

// linkError is the fixable refusal of an unsound part of slot s:
// "build link: <part>: slot <i>: <what is wrong>".
func linkError(part string, s Slot, p *problem) error {
	return driver.Fixable(p.fix, "build link: %s: slot %d: %s", part, s, p.what)
}

// sysctlSetting is one sysctl as setup sets it, its key dotted.
type sysctlSetting struct{ key, value string }

func parseSysctls(kvs []string) []sysctlSetting {
	var out []sysctlSetting
	for _, kv := range kvs {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out = append(out, sysctlSetting{k, v})
		}
	}
	return out
}

// slotWant is what setup makes of a slot: its bridge's ports, its upstream
// TAP's address and its sysctls, in setup's order.
type slotWant struct {
	ports   []string
	addr    string
	sysctls []sysctlSetting
}

// wantOf reads slot s's expectations from slotSteps.
func wantOf(s Slot) slotWant {
	var w slotWant
	for _, st := range slotSteps(s, setupParams{}, "") {
		a := st.args
		switch {
		case a[0] == "sysctl":
			w.sysctls = append(w.sysctls, parseSysctls(a[2:])...)
		case len(a) == 6 && a[0] == "ip" && a[1] == "link" && a[4] == "master":
			w.ports = append(w.ports, a[3])
		case len(a) == 6 && a[0] == "ip" && a[1] == "addr" && a[2] == "add":
			w.addr = a[3]
		}
	}
	return w
}

// hostSysctls are the sysctls setup sets that are no slot's
// (net.ipv4.ip_forward), read from setupSteps with no slot.
func hostSysctls() []sysctlSetting {
	var out []sysctlSetting
	for _, st := range setupSteps(setupParams{}) {
		if st.args[0] == "sysctl" {
			out = append(out, parseSysctls(st.args[2:])...)
		}
	}
	return out
}

// checkInterfaces is part slot interfaces of s for the user uid. At a
// build's start (atStart) a TAP attached to a process is unsound too: the
// build has killed the VMMs its user's builds recorded on the slot, so the
// holder is something else, a second endpoint on the build's segment. A TAP
// whose carrier cannot be read is unsound then as well, since whether it is
// held is unknown: the kernel refuses the read while the TAP is down, and
// setup sets every slot link up.
func checkInterfaces(h host, s Slot, uid int, atStart bool) *problem {
	if p := checkBridge(h, s); p != nil {
		return p
	}
	taps := []string{s.RelayTap(), s.GuestTap(), s.UpstreamTap()}
	for _, tap := range taps {
		owner, err := h.readFile(netDir + tap + "/owner")
		got := strings.TrimSpace(string(owner))
		if err != nil {
			got = "none"
		}
		if got != strconv.Itoa(uid) {
			return setupProblem("%s belongs to uid %s, not %d", tap, got, uid)
		}
	}
	for _, tap := range taps {
		if !atStart {
			break
		}
		carrier, err := h.readFile(netDir + tap + "/carrier")
		switch {
		case err != nil && !linkUp(h, tap):
			return setupProblem("%s is down", tap)
		case err != nil:
			return setupProblem("%s's carrier cannot be read: %v", tap, err)
		case strings.TrimSpace(string(carrier)) == "1":
			return &problem{
				what: tap + " is held by a process no build of this user records",
				fix: "stop the process that has " + tap + " open; warden clean " +
					"--driver firecracker stops VMMs a build left"}
		}
	}
	return nil
}

// iffUp is IFF_UP, the flag `ip link set <l> up` sets.
const iffUp = 0x1

// linkUp is whether l is set up, from its flags in sysfs.
func linkUp(h host, l string) bool {
	b, err := h.readFile(netDir + l + "/flags")
	if err != nil {
		return false
	}
	flags, err := strconv.ParseUint(strings.TrimSpace(string(b)), 0, 32)
	return err == nil && flags&iffUp != 0
}

// checkBridge is the shape of slot s: its four interfaces exist, the bridge
// is one whose ports are exactly setup's, and the upstream TAP is no port.
func checkBridge(h host, s Slot) *problem {
	b, u := s.Bridge(), s.UpstreamTap()
	for _, l := range []string{b, s.RelayTap(), s.GuestTap(), u} {
		if !h.exists(netDir + l) {
			return setupProblem("%s is missing", l)
		}
	}
	if !h.exists(netDir + b + "/bridge") {
		return setupProblem("%s is not a bridge", b)
	}
	ports, err := h.readDir(netDir + b + "/brif")
	if err != nil {
		return setupProblem("%s's ports cannot be read: %v", b, err)
	}
	want := wantOf(s).ports
	slices.Sort(ports)
	for _, p := range ports {
		if !slices.Contains(want, p) {
			return setupProblem("%s has port %s", b, p)
		}
	}
	for _, p := range want {
		if !slices.Contains(ports, p) {
			return setupProblem("%s is not a port of %s", p, b)
		}
	}
	if m, err := h.readlink(netDir + u + "/master"); err == nil {
		return setupProblem("%s is a port of %s", u, path.Base(m))
	}
	return nil
}

// checkSysctls is part slot sysctls for the settings want: the first that is
// not as setup sets it, and how many more.
func checkSysctls(h host, want []sysctlSetting) *problem {
	var bad []string
	for _, w := range want {
		b, err := h.readFile("/proc/sys/" + strings.ReplaceAll(w.key, ".", "/"))
		got := strings.TrimSpace(string(b))
		if err != nil {
			got = "unreadable"
		}
		if err != nil || got != w.value {
			bad = append(bad, fmt.Sprintf("%s is %s, setup sets %s", w.key, got,
				w.value))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	p := setupProblem("%s", bad[0])
	if len(bad) > 1 {
		p.what += fmt.Sprintf(" and %d more", len(bad)-1)
	}
	return p
}

// slotSysctls are the sysctls of part slot sysctls for s: the slot's own,
// then the host's.
func slotSysctls(s Slot) []sysctlSetting {
	return append(wantOf(s).sysctls, hostSysctls()...)
}

// interfaceAddrs lists every interface's addresses, IPv4 and IPv6, from
// `ip -o addr show`, which any user may run.
func interfaceAddrs(h host) (map[string][]string, error) {
	out, err := h.output([]string{"ip", "-o", "addr", "show"})
	if err != nil {
		return nil, fmt.Errorf("listing the host's addresses: %w", err)
	}
	addrs := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		name, _, _ := strings.Cut(f[1], "@")
		for i := 2; i+1 < len(f); i++ {
			if f[i] == "inet" || f[i] == "inet6" {
				addrs[name] = append(addrs[name], f[i+1])
				break
			}
		}
	}
	return addrs, nil
}

// checkAddresses is part slot addresses of s: the bridge and its two TAPs
// have none, and the upstream TAP has exactly its host address.
func checkAddresses(s Slot, addrs map[string][]string) *problem {
	for _, l := range []string{s.Bridge(), s.RelayTap(), s.GuestTap()} {
		if a := addrs[l]; len(a) > 0 {
			return setupProblem("%s has address %s", l, a[0])
		}
	}
	u, want := s.UpstreamTap(), wantOf(s).addr
	if got := addrs[u]; len(got) != 1 || got[0] != want {
		has := "no address"
		if len(got) > 0 {
			has = strings.Join(got, ", ")
		}
		return setupProblem("%s has %s, setup gives it %s", u, has, want)
	}
	return nil
}

// firewalldRunning is `systemctl is-active firewalld`; no systemctl is not
// running.
func firewalldRunning(h host) bool {
	return h.run([]string{"systemctl", "is-active", "-q", "firewalld"}) == nil
}

// firewalldFix puts the upstream TAPs of n slots in firewalld's trusted zone
// one by one, since firewalld has no wildcard that matches them, and re-runs
// setup, since the reload can remove the slot rules.
func firewalldFix(n int) string {
	return fmt.Sprintf("put the slots' upstream TAPs in firewalld's trusted zone: "+
		"for i in $(seq 0 %d); do firewall-cmd --permanent --zone=trusted "+
		"--add-interface=wfc${i}u; done && firewall-cmd --reload, then re-run "+
		"sudo warden setup --driver firecracker", n-1)
}

// errFirewalldRefused is firewalld refusing this user's query of its zones,
// the one firewall-cmd failure that says nothing of the part (DRV-82).
var errFirewalldRefused = errors.New("firewalld does not let this user read its zones")

// firewalldNotAuthorized is firewall-cmd's exit code when polkit refuses the
// query (firewalld's errors.NOT_AUTHORIZED), and its message.
const (
	firewalldNotAuthorized = "exit status 253"
	firewalldAuthFailed    = "Authorization failed"
)

// checkFirewalld is part firewalld of s, with firewalld running, for a host
// of n slots: firewalld itself is asked which zone the upstream TAP is in.
// It returns errFirewalldRefused when firewalld refuses this user the query,
// which says nothing of the part; any other failure of firewall-cmd leaves
// the zone unknown, an unsound part that names the failure.
func checkFirewalld(h host, s Slot, n int) (*problem, error) {
	u := s.UpstreamTap()
	query := "firewall-cmd --get-zone-of-interface=" + u
	out, err := h.output(strings.Fields(query))
	zone := strings.TrimSpace(out)
	switch {
	case err == nil && zone == "trusted":
		return nil, nil
	case err == nil:
		return &problem{what: fmt.Sprintf("firewalld puts %s in zone %s, not trusted", u,
			zone), fix: firewalldFix(n)}, nil
	case strings.Contains(out, "no zone") || strings.Contains(err.Error(), "no zone"):
		return &problem{what: fmt.Sprintf("firewalld puts %s in no zone, not trusted", u),
			fix: firewalldFix(n)}, nil
	case strings.Contains(err.Error(), firewalldNotAuthorized) ||
		strings.Contains(out+err.Error(), firewalldAuthFailed):
		return nil, errFirewalldRefused
	}
	return &problem{
		what: fmt.Sprintf("firewalld did not tell the zone of %s: %s",
			u, strings.TrimSpace(err.Error())),
		fix: "make " + query + " answer (firewalld running, firewall-cmd on " +
			"PATH), then retry"}, nil
}

// checkBuildLink is the per-build check (DRV-82) of slot s, which the build
// holds, for the user uid, whose slots number n: each part the build's
// privileges can see, in the parts' order, the first unsound one refusing
// the build. It says nothing of slot rules, which only root reads, nor of
// firewalld when firewalld refuses this user its zones.
func checkBuildLink(h host, s Slot, uid, n int) error {
	if p := checkInterfaces(h, s, uid, true); p != nil {
		return linkError(partInterfaces, s, p)
	}
	if p := checkSysctls(h, slotSysctls(s)); p != nil {
		return linkError(partSysctls, s, p)
	}
	addrs, err := interfaceAddrs(h)
	if err != nil {
		return err
	}
	if p := checkAddresses(s, addrs); p != nil {
		return linkError(partAddresses, s, p)
	}
	if firewalldRunning(h) {
		if p, _ := checkFirewalld(h, s, n); p != nil {
			return linkError(partFirewalld, s, p)
		}
	}
	return nil
}

// checkForwarding is the probe's check of what is no slot's:
// net.ipv4.ip_forward, as part slot sysctls.
func checkForwarding(h host) error {
	if p := checkSysctls(h, hostSysctls()); p != nil {
		return driver.Fixable(p.fix, "build link: %s: %s", partSysctls, p.what)
	}
	return nil
}

// slotRepairs finds what setup makes right on the first n slots for the user
// uid (decision 6): a bridge that is not one and a TAP another user owns are
// made again, and a bridge port that is not the slot's is taken off it.
func slotRepairs(h host, n, uid int) map[Slot]slotRepair {
	out := map[Slot]slotRepair{}
	for i := 0; i < n; i++ {
		s := Slot(i)
		var r slotRepair
		b := s.Bridge()
		if h.exists(netDir+b) && !h.exists(netDir+b+"/bridge") {
			r.remake = append(r.remake, b)
		} else if ports, err := h.readDir(netDir + b + "/brif"); err == nil {
			want := wantOf(s).ports
			for _, p := range ports {
				if !slices.Contains(want, p) {
					r.strays = append(r.strays, p)
				}
			}
			slices.Sort(r.strays)
		}
		for _, tap := range []string{s.RelayTap(), s.GuestTap(), s.UpstreamTap()} {
			if !h.exists(netDir + tap) {
				continue
			}
			owner, err := h.readFile(netDir + tap + "/owner")
			if err != nil || strings.TrimSpace(string(owner)) != strconv.Itoa(uid) {
				r.remake = append(r.remake, tap)
			}
		}
		if r.remake != nil || r.strays != nil {
			out[s] = r
		}
	}
	return out
}

// checkSetupFirewalld refuses setup, with firewalld running, on the first of
// the n slots it makes whose upstream TAP firewalld does not trust.
func checkSetupFirewalld(h host, n int) error {
	if !firewalldRunning(h) {
		return nil
	}
	for i := 0; i < n; i++ {
		p, err := checkFirewalld(h, Slot(i), n)
		if err != nil {
			return fmt.Errorf("asking firewalld the zone of %s: %w",
				Slot(i).UpstreamTap(), err)
		}
		if p != nil {
			return linkError(partFirewalld, Slot(i), p)
		}
	}
	return nil
}
