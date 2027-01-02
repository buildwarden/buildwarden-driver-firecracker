package firecracker

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/resolvers"
)

// TestBuildLinkCheck is the per-build check of slot 1 on a host of two
// slots: sound as setup makes it, and each broken form of each part refused
// with its exact message and fix, in the parts' order.
func TestBuildLinkCheck(t *testing.T) {
	if err := checkBuildLink(newFakeHost().withSoundSlots(2, 1000), 1, 1000, 2); err != nil {
		t.Fatalf("sound slot refused: %v", err)
	}
	const attachFix = "stop the process that has wfc1g open; warden clean --driver " +
		"firecracker stops VMMs a build left"
	firewalld := func(zone string) func(*fakeHost) {
		return func(h *fakeHost) {
			delete(h.fail, "systemctl is-active -q firewalld")
			h.outputs["firewall-cmd --get-zone-of-interface=wfc1u"] = zone + "\n"
		}
	}
	for name, tt := range map[string]struct {
		mut       func(*fakeHost)
		want, fix string
	}{
		"bridge missing": {func(h *fakeHost) { delete(h.files, netDir+"wfc1b") },
			"slot interfaces: slot 1: wfc1b is missing", setupFix},
		"tap missing": {func(h *fakeHost) { delete(h.files, netDir+"wfc1g") },
			"slot interfaces: slot 1: wfc1g is missing", setupFix},
		"not a bridge": {func(h *fakeHost) { delete(h.files, netDir+"wfc1b/bridge") },
			"slot interfaces: slot 1: wfc1b is not a bridge", setupFix},
		"stray port": {func(h *fakeHost) {
			h.dirs[netDir+"wfc1b/brif"] = []string{"wfc1r", "wfc1g", "dummy0"}
		}, "slot interfaces: slot 1: wfc1b has port dummy0", setupFix},
		"relay off the bridge": {func(h *fakeHost) {
			h.dirs[netDir+"wfc1b/brif"] = []string{"wfc1g"}
		}, "slot interfaces: slot 1: wfc1r is not a port of wfc1b", setupFix},
		"upstream on a bridge": {func(h *fakeHost) {
			h.links[netDir+"wfc1u/master"] = "../../br0"
		}, "slot interfaces: slot 1: wfc1u is a port of br0", setupFix},
		"tap of another user": {func(h *fakeHost) {
			h.files[netDir+"wfc1r/owner"] = "1001\n"
		}, "slot interfaces: slot 1: wfc1r belongs to uid 1001, not 1000", setupFix},
		"tap held": {func(h *fakeHost) { h.files[netDir+"wfc1g/carrier"] = "1\n" },
			"slot interfaces: slot 1: wfc1g is held by a process no build of this " +
				"user records", attachFix},
		// The kernel refuses a down TAP's carrier: whether it is held is
		// unknown, so the build is refused rather than passed.
		"tap down": {func(h *fakeHost) {
			delete(h.files, netDir+"wfc1g/carrier")
			h.files[netDir+"wfc1g/flags"] = "0x1002\n"
		}, "slot interfaces: slot 1: wfc1g is down", setupFix},
		"tap carrier unreadable": {func(h *fakeHost) {
			delete(h.files, netDir+"wfc1g/carrier")
		}, "slot interfaces: slot 1: wfc1g's carrier cannot be read: file does not exist",
			setupFix},
		"disable_ipv6": {func(h *fakeHost) {
			h.files["/proc/sys/net/ipv6/conf/wfc1b/disable_ipv6"] = "0\n"
		}, "slot sysctls: slot 1: net.ipv6.conf.wfc1b.disable_ipv6 is 0, setup sets 1",
			setupFix},
		"two sysctls": {func(h *fakeHost) {
			h.files["/proc/sys/net/ipv4/conf/wfc1u/rp_filter"] = "2\n"
			h.files["/proc/sys/net/ipv4/conf/wfc1b/arp_ignore"] = "0\n"
		}, "slot sysctls: slot 1: net.ipv4.conf.wfc1u.rp_filter is 2, setup sets 1 and " +
			"1 more", setupFix},
		"ip_forward": {func(h *fakeHost) {
			h.files["/proc/sys/net/ipv4/ip_forward"] = "0\n"
		}, "slot sysctls: slot 1: net.ipv4.ip_forward is 0, setup sets 1", setupFix},
		"bridge address": {func(h *fakeHost) {
			h.outputs["ip -o addr show"] += "20: wfc1b    inet 10.9.9.1/24 scope global " +
				"wfc1b\n"
		}, "slot addresses: slot 1: wfc1b has address 10.9.9.1/24", setupFix},
		"second upstream address": {func(h *fakeHost) {
			h.outputs["ip -o addr show"] += "11: wfc1u    inet 10.9.9.1/24 scope global " +
				"secondary wfc1u\n"
		}, "slot addresses: slot 1: wfc1u has 100.64.88.5/30, 10.9.9.1/24, setup gives " +
			"it 100.64.88.5/30", setupFix},
		"upstream ipv6": {func(h *fakeHost) {
			h.outputs["ip -o addr show"] += "11: wfc1u    inet6 fe80::1/64 scope link \n"
		}, "slot addresses: slot 1: wfc1u has 100.64.88.5/30, fe80::1/64, setup gives " +
			"it 100.64.88.5/30", setupFix},
		"firewalld zone": {firewalld("public"),
			"firewalld: slot 1: firewalld puts wfc1u in zone public, not trusted",
			firewalldFix(2)},
		"firewalld no zone": {func(h *fakeHost) {
			firewalld("")(h)
			h.fail["firewall-cmd --get-zone-of-interface=wfc1u"] = true
			h.outputs["firewall-cmd --get-zone-of-interface=wfc1u"] = "no zone\n"
		}, "firewalld: slot 1: firewalld puts wfc1u in no zone, not trusted",
			firewalldFix(2)},
		// Only firewalld's refusal of the query says nothing of the part: any
		// other failure leaves the zone unknown, and refuses the build.
		"firewalld not running": {func(h *fakeHost) {
			firewalld("")(h)
			h.fail["firewall-cmd --get-zone-of-interface=wfc1u"] = true
			h.errText["firewall-cmd --get-zone-of-interface=wfc1u"] =
				"exit status 252: FirewallD is not running"
		}, "firewalld: slot 1: firewalld did not tell the zone of wfc1u: exit status 252: " +
			"FirewallD is not running", zoneQueryFix},
		"firewall-cmd not on PATH": {func(h *fakeHost) {
			firewalld("")(h)
			h.fail["firewall-cmd --get-zone-of-interface=wfc1u"] = true
			h.errText["firewall-cmd --get-zone-of-interface=wfc1u"] =
				`exec: "firewall-cmd": executable file not found in $PATH`
		}, `firewalld: slot 1: firewalld did not tell the zone of wfc1u: exec: ` +
			`"firewall-cmd": executable file not found in $PATH`, zoneQueryFix},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost().withSoundSlots(2, 1000)
			tt.mut(h)
			err := checkBuildLink(h, 1, 1000, 2)
			var fe *driver.FixableError
			if !errors.As(err, &fe) || fe.Fix != tt.fix ||
				!strings.Contains(err.Error(), "build link: "+tt.want) {
				t.Fatalf("check = %v (fix %q), want %q with fix %q", err, fixOr(fe),
					tt.want, tt.fix)
			}
		})
	}
	// firewalld trusting the TAP, or refusing this user its zones, passes.
	for name, mut := range map[string]func(*fakeHost){
		"trusted": firewalld("trusted"),
		"refused": func(h *fakeHost) { refuseZones(h, "wfc1u") },
	} {
		h := newFakeHost().withSoundSlots(2, 1000)
		mut(h)
		if err := checkBuildLink(h, 1, 1000, 2); err != nil {
			t.Errorf("firewalld %s: %v", name, err)
		}
	}
}

// zoneQueryFix is the fix when firewall-cmd fails to tell wfc1u's zone.
const zoneQueryFix = "make firewall-cmd --get-zone-of-interface=wfc1u answer " +
	"(firewalld running, firewall-cmd on PATH), then retry"

// refuseZones makes firewalld run and refuse this user tap's zone, as
// firewall-cmd does when polkit refuses the query.
func refuseZones(h *fakeHost, tap string) {
	delete(h.fail, "systemctl is-active -q firewalld")
	line := "firewall-cmd --get-zone-of-interface=" + tap
	h.fail[line] = true
	h.errText[line] = "exit status 253: Authorization failed.\n    Make sure polkit " +
		"agent is running or run the application as superuser."
}

func fixOr(fe *driver.FixableError) string {
	if fe == nil {
		return ""
	}
	return fe.Fix
}

// TestFirewalldFix: the fix names each upstream TAP in a loop, since no
// firewalld wildcard matches wfc<i>u, and re-runs setup after the reload.
func TestFirewalldFix(t *testing.T) {
	want := "put the slots' upstream TAPs in firewalld's trusted zone: for i in $(seq 0 " +
		"15); do firewall-cmd --permanent --zone=trusted --add-interface=wfc${i}u; done " +
		"&& firewall-cmd --reload, then re-run sudo warden setup --driver firecracker"
	if got := firewalldFix(16); got != want {
		t.Fatalf("fix = %q", got)
	}
}

// TestBuildLinkExpectationsComeFromSetup: every sysctl setup sets on a slot,
// and ip_forward, is checked, each bridge port setup makes is expected, and
// the upstream address is the one setup gives.
func TestBuildLinkExpectationsComeFromSetup(t *testing.T) {
	s := Slot(3)
	var sysctls []string
	var ports []string
	for _, st := range setupSteps(setupParams{slots: 4, user: "jeff", uid: 1000,
		uplink: "eth0", uplinkMTU: 1500}) {
		a := st.args
		if a[0] == "sysctl" {
			for _, kv := range a[2:] {
				if strings.Contains(kv, "wfc3") || strings.Contains(kv, "ip_forward") {
					sysctls = append(sysctls, kv)
				}
			}
		}
		if len(a) == 6 && a[1] == "link" && a[4] == "master" && a[5] == s.Bridge() {
			ports = append(ports, a[3])
		}
	}
	if len(sysctls) != 8 || len(ports) != 2 {
		t.Fatalf("setup sets %v, ports %v", sysctls, ports)
	}
	for _, kv := range sysctls {
		k, _, _ := strings.Cut(kv, "=")
		h := newFakeHost().withSoundSlots(4, 1000)
		h.files["/proc/sys/"+strings.ReplaceAll(k, ".", "/")] = "7\n"
		if err := checkBuildLink(h, s, 1000, 4); err == nil ||
			!strings.Contains(err.Error(), k+" is 7") {
			t.Errorf("%s changed: %v", k, err)
		}
	}
	for i, p := range ports {
		h := newFakeHost().withSoundSlots(4, 1000)
		h.dirs[netDir+s.Bridge()+"/brif"] = []string{ports[1-i]}
		if err := checkBuildLink(h, s, 1000, 4); err == nil ||
			!strings.Contains(err.Error(), p+" is not a port") {
			t.Errorf("%s off the bridge: %v", p, err)
		}
	}
	if w := wantOf(s); w.addr != s.HostAddr()+"/30" {
		t.Errorf("upstream address %q", w.addr)
	}
}

// TestProbeForwarding: the probe checks ip_forward alone, as part slot
// sysctls, with no slot.
func TestProbeForwarding(t *testing.T) {
	h := newFakeHost().withSoundSlots(1, 1000)
	if err := checkForwarding(h); err != nil {
		t.Fatal(err)
	}
	h.files["/proc/sys/net/ipv4/ip_forward"] = "0\n"
	err := checkForwarding(h)
	if err == nil || err.Error() != "build link: slot sysctls: net.ipv4.ip_forward is 0, "+
		"setup sets 1" || fixOf(t, err) != setupFix {
		t.Fatalf("ip_forward off: %v", err)
	}
}

// rulesHost is a root host whose rules are those testdata/rules records:
// setup's for two slots of uid 1000 on uplink eth0 (MTU 1280), listed by
// iptables v1.8.10, whose nf_tables and legacy backends listed the IPv4
// chains alike (legacy ip6tables could not be recorded), and nft 1.0.9.
func rulesHost(t *testing.T) *fakeHost {
	t.Helper()
	h := newFakeHost().withSoundSlots(2, 1000)
	h.uid = 0
	h.outputs["ip route show default"] = "default via 172.20.0.1 dev eth0\n"
	h.files["/sys/class/net/eth0/mtu"] = "1280\n"
	files, err := os.ReadDir(filepath.Join("testdata", "rules"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join("testdata", "rules", f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if f.Name() == "nft" {
			h.outputs["nft -j list table bridge warden_fc"] = string(b)
			continue
		}
		p := strings.SplitN(f.Name(), "-", 3)
		h.outputs[p[0]+" -w -t "+p[1]+" -S "+p[2]] = string(b)
	}
	return h
}

// TestCheckRules: setup's own rules, as iptables -S and nft -j list them,
// pass; a missing rule, an extra rule, a jump not first, another uplink, an
// extra bridge-table rule and a missing table each fail with the place.
func TestCheckRules(t *testing.T) {
	if err := checkRules(rulesHost(t)); err != nil {
		t.Fatalf("setup's rules: %v", err)
	}
	const fwd = "iptables -w -t filter -S WARDEN-FC-FWD"
	for name, tt := range map[string]struct {
		mut  func(*fakeHost)
		want string
	}{
		"missing rule": {func(h *fakeHost) {
			h.outputs[fwd] = strings.Replace(h.outputs[fwd],
				"-A WARDEN-FC-FWD -i wfc1u -j DROP\n", "", 1)
		}, "iptables filter WARDEN-FC-FWD: missing rule -A WARDEN-FC-FWD -i wfc1u -j DROP"},
		"extra rule": {func(h *fakeHost) {
			h.outputs[fwd] += "-A WARDEN-FC-FWD -i wfc0b -j ACCEPT\n"
		}, "iptables filter WARDEN-FC-FWD: rule -A WARDEN-FC-FWD -i wfc0b -j ACCEPT " +
			"setup does not make"},
		"out of order": {func(h *fakeHost) {
			h.outputs[fwd] = strings.Replace(h.outputs[fwd],
				"-A WARDEN-FC-FWD -i wfc+ -j DROP\n-A WARDEN-FC-FWD -o wfc+ -j DROP\n",
				"-A WARDEN-FC-FWD -o wfc+ -j DROP\n-A WARDEN-FC-FWD -i wfc+ -j DROP\n", 1)
		}, "iptables filter WARDEN-FC-FWD: rules not in setup's order"},
		"jump not first": {func(h *fakeHost) {
			h.outputs["iptables -w -t filter -S FORWARD"] = "-P FORWARD DROP\n" +
				"-A FORWARD -j DOCKER-USER\n-A FORWARD -j WARDEN-FC-FWD\n"
		}, "iptables filter FORWARD: WARDEN-FC-FWD's jump is not the first rule of " +
			"filter FORWARD"},
		"missing chain": {func(h *fakeHost) {
			h.fail["ip6tables -w -t filter -S WARDEN-FC6"] = true
		}, "ip6tables filter WARDEN-FC6: missing chain"},
		"another uplink": {func(h *fakeHost) {
			h.outputs["ip route show default"] = "default via 10.0.0.1 dev wlan0\n"
			h.files["/sys/class/net/wlan0/mtu"] = "1280\n"
		}, "missing rule -A WARDEN-FC-FWD -i wfc0u -s 100.64.88.2 -o wlan0"},
		"extra bridge rule": {func(h *fakeHost) {
			k := "nft -j list table bridge warden_fc"
			i := strings.LastIndex(h.outputs[k], "]}")
			h.outputs[k] = h.outputs[k][:i] + `, {"rule": {"family": "bridge", ` +
				`"table": "warden_fc", "chain": "forward", "handle": 99, "expr": ` +
				`[{"accept": null}]}}]}`
		}, "nft bridge warden_fc forward: rule accept setup does not make"},
		"missing table": {func(h *fakeHost) {
			h.fail["nft -j list table bridge warden_fc"] = true
		}, "nft bridge warden_fc: missing table"},
	} {
		t.Run(name, func(t *testing.T) {
			h := rulesHost(t)
			tt.mut(h)
			err := checkRules(h)
			if err == nil || !strings.Contains(err.Error(), tt.want) ||
				fixOf(t, err) != setupFix {
				t.Fatalf("checkRules = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestCanonRule(t *testing.T) {
	setup := "-i eth0 -o wfc0u -d 100.64.88.2 -m conntrack --ctstate ESTABLISHED,RELATED " +
		"-j ACCEPT"
	listed := "-d 100.64.88.2/32 -i eth0 -o wfc0u -m conntrack --ctstate " +
		"RELATED,ESTABLISHED -j ACCEPT"
	if canonRule(setup) != canonRule(listed) {
		t.Fatalf("%q != %q", canonRule(setup), canonRule(listed))
	}
	if canonRule("-i wfc0u -j DROP") == canonRule("! -i wfc0u -j DROP") {
		t.Fatal("a negation was lost")
	}
}

// doctorBuildLinkHost is a host doctor finds sound; a test build of the
// driver has no guest files.
func doctorBuildLinkHost() *fakeHost {
	h := newFakeHost().withSoundSlots(2, 1000)
	h.files["/dev/kvm"] = ""
	h.outputs["firecracker --version"] = "Firecracker v1.17.0\n"
	h.files[resolvers.ResolvConf] = "nameserver 8.8.8.8\n"
	return h
}

func runDoctor(h *fakeHost) (string, bool) {
	var out bytes.Buffer
	blocked := doctor(h, &out, func(net.IP) bool { return false }, buildlink.Default(), nil)
	return out.String(), blocked
}

// TestDoctorBuildLink: doctor's lines for each part, with and without root,
// a failure naming the first unsound slot and how many, and firewalld
// refusing the user's query.
func TestDoctorBuildLink(t *testing.T) {
	supportedHost(t)
	out, _ := runDoctor(doctorBuildLinkHost())
	want := "ok    network slots owned by this user: 2 (wfc0 to wfc1)\n" +
		"ok    build link: slot interfaces\n" +
		"ok    build link: slot sysctls\n" +
		"ok    build link: slot addresses\n" +
		"ok    build link: firewalld\n" +
		"skip  build link: slot rules (reading them needs root: sudo warden doctor " +
		"--driver firecracker)\n" +
		"skip  host firewall posture (reading it needs root: sudo warden doctor " +
		"--driver firecracker)\n"
	if !strings.Contains(out, want) {
		t.Fatalf("user doctor:\n%s\nwant:\n%s", out, want)
	}

	h := doctorBuildLinkHost()
	h.dirs[netDir+"wfc0b/brif"] = append(h.dirs[netDir+"wfc0b/brif"], "dummy0")
	h.dirs[netDir+"wfc1b/brif"] = append(h.dirs[netDir+"wfc1b/brif"], "dummy1")
	// A running build's held TAP is no fault of the slot.
	h.files[netDir+"wfc1g/carrier"] = "1\n"
	out, blocked := runDoctor(h)
	if !blocked || !strings.Contains(out, "FAIL  build link: slot interfaces\n"+
		"      slot 0: wfc0b has port dummy0 (and 1 more slot(s))\n"+
		"      to fix: "+setupFix+"\n") {
		t.Fatalf("stray ports:\n%s", out)
	}

	h = doctorBuildLinkHost()
	refuseZones(h, "wfc0u")
	out, _ = runDoctor(h)
	if !strings.Contains(out, "skip  build link: firewalld (firewalld does not let this "+
		"user read its zones: sudo warden doctor --driver firecracker)\n") {
		t.Fatalf("firewalld refusing:\n%s", out)
	}

	// Any other failure of firewall-cmd is no refusal: the slot is unsound.
	h = doctorBuildLinkHost()
	delete(h.fail, "systemctl is-active -q firewalld")
	h.fail["firewall-cmd --get-zone-of-interface=wfc0u"] = true
	h.errText["firewall-cmd --get-zone-of-interface=wfc0u"] =
		"exit status 252: FirewallD is not running"
	h.outputs["firewall-cmd --get-zone-of-interface=wfc1u"] = "trusted\n"
	out, blocked = runDoctor(h)
	if !blocked || !strings.Contains(out, "FAIL  build link: firewalld\n      slot 0: "+
		"firewalld did not tell the zone of wfc0u: exit status 252: FirewallD is not "+
		"running\n      to fix: make firewall-cmd --get-zone-of-interface=wfc0u answer") {
		t.Fatalf("firewall-cmd failing:\n%s", out)
	}

	h = rulesHost(t)
	h.env["SUDO_USER"] = "jeff"
	h.files["/dev/kvm"] = ""
	h.outputs["firecracker --version"] = "Firecracker v1.17.0\n"
	h.files[resolvers.ResolvConf] = "nameserver 8.8.8.8\n"
	h.outputs["iptables -w -S FORWARD"] = "-P FORWARD DROP\n"
	h.outputs["nft -j list chains"] = `{"nftables":[]}`
	delete(h.fail, "systemctl is-active -q firewalld")
	h.outputs["firewall-cmd --get-zone-of-interface=wfc0u"] = "trusted\n"
	h.outputs["firewall-cmd --get-zone-of-interface=wfc1u"] = "public\n"
	out, blocked = runDoctor(h)
	for _, w := range []string{"ok    build link: slot rules\n",
		"ok    host firewall posture\n",
		"FAIL  build link: firewalld\n      slot 1: firewalld puts wfc1u in zone public, " +
			"not trusted\n      to fix: " + firewalldFix(2) + "\n"} {
		if !blocked || !strings.Contains(out, w) {
			t.Errorf("root doctor lacks %q:\n%s", w, out)
		}
	}
	h.fail["firewall-cmd --get-zone-of-interface=wfc0u"] = true
	if out, blocked = runDoctor(h); !blocked ||
		!strings.Contains(out, "FAIL  build link: firewalld\n      slot 0: firewalld did "+
			"not tell the zone of wfc0u: exit status 1") {
		t.Errorf("root doctor, firewalld not answering:\n%s", out)
	}
	refuseZones(h, "wfc0u")
	if out, blocked = runDoctor(h); !blocked ||
		!strings.Contains(out, "FAIL  build link: firewalld\n      firewalld does not let "+
			"this user read its zones\n") {
		t.Errorf("root doctor, firewalld refusing:\n%s", out)
	}
}

// TestSetupFirewalld: setup refuses a running firewalld only for an upstream
// TAP it does not trust, naming the first, and fails when it does not answer.
func TestSetupFirewalld(t *testing.T) {
	h := postureHost()
	delete(h.fail, "systemctl is-active -q firewalld")
	h.outputs["firewall-cmd --get-zone-of-interface=wfc0u"] = "trusted\n"
	h.outputs["firewall-cmd --get-zone-of-interface=wfc1u"] = "trusted\n"
	if err := setup(h, &bytes.Buffer{}, SetupOptions{Slots: 2}); err != nil {
		t.Fatalf("trusted: %v", err)
	}
	h = postureHost()
	delete(h.fail, "systemctl is-active -q firewalld")
	h.outputs["firewall-cmd --get-zone-of-interface=wfc0u"] = "trusted\n"
	h.outputs["firewall-cmd --get-zone-of-interface=wfc1u"] = "public\n"
	err := setup(h, &bytes.Buffer{}, SetupOptions{Slots: 2})
	if err == nil || err.Error() != "build link: firewalld: slot 1: firewalld puts wfc1u "+
		"in zone public, not trusted" || fixOf(t, err) != firewalldFix(2) ||
		ranContains(h, "ip_forward") {
		t.Fatalf("public: %v", err)
	}
	h.fail["firewall-cmd --get-zone-of-interface=wfc0u"] = true
	if err := setup(h, &bytes.Buffer{}, SetupOptions{Slots: 2}); err == nil ||
		!strings.Contains(err.Error(), "did not tell the zone of wfc0u") {
		t.Fatalf("not answering: %v", err)
	}
}

// TestSetupRepairsSlots: setup makes a slot it finds exactly as the parts
// state: a stray port off the bridge, a bridge that is not one and a TAP of
// another user made again, and the bridge's addresses flushed.
func TestSetupRepairsSlots(t *testing.T) {
	h := postureHost().withSoundSlots(2, 1000)
	h.dirs[netDir+"wfc0b/brif"] = []string{"wfc0r", "dummy0", "wfc0g"}
	h.files[netDir+"wfc1r/owner"] = "1001\n"
	delete(h.files, netDir+"wfc1b/bridge")
	if err := setup(h, &bytes.Buffer{}, SetupOptions{Slots: 2}); err != nil {
		t.Fatal(err)
	}
	ran := strings.Join(h.ran, "\n")
	for _, want := range []string{
		"ip link set wfc0g master wfc0b\nip link set dummy0 nomaster\n",
		"ip link del wfc1b\nip link show wfc1b\nip link add wfc1b type bridge\n",
		"ip link del wfc1r\nip link show wfc1r\nip tuntap add dev wfc1r mode tap user jeff\n",
		"ip addr flush dev wfc0b\nip addr flush dev wfc0r\nip addr flush dev wfc0g\n" +
			"ip link set wfc0u nomaster\n",
	} {
		if !strings.Contains(ran, want) {
			t.Errorf("setup lacks %q:\n%s", want, ran)
		}
	}
	if strings.Contains(ran, "ip link del wfc0") || strings.Contains(ran, "del wfc1g") {
		t.Errorf("setup remade a sound interface:\n%s", ran)
	}
}
