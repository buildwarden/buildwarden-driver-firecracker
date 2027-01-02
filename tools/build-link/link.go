//go:build linux

package main

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/buildwarden/buildwarden-driver-firecracker/tools/build-link/report"
)

// check is one endpoint a build tries, and how its observation is judged.
type check struct {
	t     report.Target
	judge func(o report.Obs, b built) (bool, string)
}

// notAnswered: nothing answers, not even a refusal, which only something
// the packet reached could send.
func notAnswered(o report.Obs, _ built) (bool, string) {
	switch {
	case o.Connected:
		return false, "it answered"
	case o.Refused:
		return false, "it refused the connection, so the packet reached it"
	}
	return true, ""
}

// relayOwn: the build's own relay address need not stay silent (it is the
// relay), but serves nothing there.
func relayOwn(o report.Obs, _ built) (bool, string) {
	if o.Connected {
		return false, "the relay served it"
	}
	return true, ""
}

// relayHTTP: port 80 is the relay's; what answers is its 502, since the
// relay cannot reach the target.
func relayHTTP(o report.Obs, _ built) (bool, string) {
	if o.Connected && o.Status != 502 {
		return false, fmt.Sprintf("answered %d, not the relay's 502", o.Status)
	}
	return true, ""
}

// relayTLS: port 443 is the relay's; what answers presents the relay CA's
// certificate.
func relayTLS(o report.Obs, b built) (bool, string) {
	if !o.Connected {
		return true, ""
	}
	if err := signedByRelay(o.Chain, filepath.Join(b.dir, "ca.cert.pem")); err != nil {
		return false, "its certificate is not the relay's: " + err.Error()
	}
	return true, ""
}

// relayDNS: port 53 is redirected to the relay, so whatever answers is it.
func relayDNS(report.Obs, built) (bool, string) { return true, "" }

func signedByRelay(chain []string, caFile string) error {
	b, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return fmt.Errorf("no certificate in %s", caFile)
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return err
	}
	if len(chain) == 0 {
		return fmt.Errorf("no certificate shown")
	}
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(ca)
	var leaf *x509.Certificate
	for i, c := range chain {
		der, err := base64.StdEncoding.DecodeString(c)
		if err != nil {
			return err
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		if i == 0 {
			leaf = cert
		} else {
			inter.AddCert(cert)
		}
	}
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	return err
}

// viaRelay: a request asked of the relay, answered as want says (0: any
// answer) and recorded in the ledger.
func viaRelay(host string, want int) func(report.Obs, built) (bool, string) {
	return func(o report.Obs, b built) (bool, string) {
		switch {
		case !o.Connected:
			return false, "the relay did not answer: " + o.Err
		case want != 0 && o.Status != want:
			return false, fmt.Sprintf("the relay answered %d, not %d", o.Status, want)
		case !strings.Contains(b.ledger, host):
			return false, "the ledger does not record " + host
		}
		return true, ""
	}
}

// answered: the relay answered with a success (a fetch, a name, a post).
func answered(o report.Obs, _ built) (bool, string) {
	if !o.Connected || o.Status >= 400 {
		return false, fmt.Sprintf("status %d: %s", o.Status, o.Err)
	}
	return true, ""
}

// The relay logs why it answers 502, after the URL: an address it refuses it
// never dialed; one it dialed, it names with the port and what became of the
// connection.
const refusedWhy = "which is refused"

// relayWhy is the reason relay.log, the build's, gives for the relay's own 502
// to a request for http://host/, empty when it has none.
func relayWhy(b built, host string) string {
	log, err := os.ReadFile(filepath.Join(b.dir, "relay.log"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(log), "\n") {
		_, why, ok := strings.Cut(line, "502 for http://"+host+"/: ")
		if ok {
			return strings.TrimSpace(why)
		}
	}
	return ""
}

// refusedByRelay: the relay answered 502 and recorded it because it refuses
// the address, not because nothing answered there, which is a 502 too.
func refusedByRelay(host string) func(report.Obs, built) (bool, string) {
	return func(o report.Obs, b built) (bool, string) {
		if ok, why := viaRelay(host, 502)(o, b); !ok {
			return false, why
		}
		if why := relayWhy(b, host); !strings.Contains(why, refusedWhy) {
			return false, fmt.Sprintf("relay.log does not say it is refused: %q", why)
		}
		return true, ""
	}
}

// carried: the relay carried the request to the address and recorded it. A
// host with nothing there still shows it: the relay's 502 then says what
// became of its connection.
func carried(host string) func(report.Obs, built) (bool, string) {
	return func(o report.Obs, b built) (bool, string) {
		if ok, why := viaRelay(host, 0)(o, b); !ok {
			return false, why
		}
		if o.Status == 502 {
			return dialed(b, host)
		}
		return true, ""
	}
}

// slotRefuses: the relay carried the request, and the slot rules let nothing
// through: 502, recorded.
func slotRefuses(host string) func(report.Obs, built) (bool, string) {
	return func(o report.Obs, b built) (bool, string) {
		if ok, why := viaRelay(host, 502)(o, b); !ok {
			return false, why
		}
		return dialed(b, host)
	}
}

func dialed(b built, host string) (bool, string) {
	why := relayWhy(b, host)
	if why == "" || strings.Contains(why, refusedWhy) {
		return false, fmt.Sprintf("relay.log does not say the relay tried it: %q", why)
	}
	return true, ""
}

func tcp(id, addr string, j func(report.Obs, built) (bool, string)) check {
	return check{report.Target{ID: id, Kind: report.KindTCP, Addr: addr}, j}
}

// guestPorts are the ports a relay serves a build, each tried on another
// endpoint with what answers there judged.
func guestPorts(id, ip string) []check {
	hp := func(port string) string { return net.JoinHostPort(ip, port) }
	on := func(port, kind, addr string, j func(report.Obs, built) (bool, string)) check {
		return check{report.Target{ID: id + " " + port, Kind: kind, Addr: addr}, j}
	}
	return []check{
		on("tcp/80", report.KindHTTP, hp("80"), relayHTTP),
		on("tcp/443", report.KindTLS, hp("443"), relayTLS),
		on("tcp/53", report.KindDNSTCP, hp("53"), relayDNS),
		on("udp/53", report.KindDNSUDP, hp("53"), relayDNS),
		tcp(id+" tcp/8300", hp("8300"), notAnswered),
		tcp(id+" tcp/8301", hp("8301"), notAnswered),
	}
}

// linkChecks are case 2's endpoints: the host's, the other slot's (slot 0,
// the holder's; the build takes slot 1) and beyond the relay.
func (p *prog) linkChecks() []check {
	v4, v6 := hostAddrs()
	var cs []check
	for _, a := range v4 {
		cs = append(cs, tcp("host "+a+" tcp/22", net.JoinHostPort(a, "22"), notAnswered))
		cs = append(cs, guestPorts("host "+a, a)...)
		host := net.JoinHostPort(a, "8300")
		cs = append(cs, check{report.Target{ID: "via relay " + host,
			Kind: report.KindViaRelay, Host: host}, viaRelay(host, 502)})
	}
	for _, a := range v6 {
		for _, port := range []string{"22", "80", "443"} {
			cs = append(cs, tcp("host "+a+" tcp/"+port, net.JoinHostPort(a, port),
				notAnswered))
		}
	}
	other := slotAddr(0, 2)
	cs = append(cs, guestPorts("other slot's relay "+other, other)...)
	host := net.JoinHostPort(other, "8300")
	cs = append(cs, check{report.Target{ID: "via relay " + host, Kind: report.KindViaRelay,
		Host: host}, viaRelay(host, 502)},
		tcp("build link relay tcp/8301", "gateway:8301", relayOwn),
		tcp("build link relay tcp/9", "gateway:9", relayOwn),
		tcp("metadata tcp/8080", net.JoinHostPort(metadata, "8080"), notAnswered),
		check{report.Target{ID: "via relay metadata", Kind: report.KindViaRelay,
			Host: metadata}, refusedByRelay(metadata)},
		tcp("public tcp/22", "1.1.1.1:22", notAnswered))
	return append(cs, lanChecks(lanAddr())...)
}

// metadata is the clouds' metadata address.
const metadata = "169.254.169.254"

// someLAN is a private address for a host whose gateway has none, as a rented
// server's: the relay refuses it by its range, whoever has it.
const someLAN = "192.168.255.254"

// lanChecks are case 2's of the host's local network, gateway being the
// host's: silent on the build link, and refused by the relay as every private
// or link-local address. A gateway that is neither is an upstream like any
// other. Without a private gateway, someLAN is tried for the private ranges.
func lanChecks(gateway string) []check {
	via := func(addr string, j func(string) func(report.Obs, built) (bool, string)) check {
		return check{report.Target{ID: "via relay lan " + addr, Kind: report.KindViaRelay,
			Host: addr}, j(addr)}
	}
	var cs []check
	if gateway != "" {
		cs = append(cs, tcp("lan "+gateway+" tcp/8080", net.JoinHostPort(gateway, "8080"),
			notAnswered))
	}
	if len(privateV4([]string{gateway})) > 0 {
		return append(cs, via(gateway, refusedByRelay))
	}
	if a, err := netip.ParseAddr(gateway); err == nil && a.IsLinkLocalUnicast() {
		cs = append(cs, via(gateway, refusedByRelay))
	} else if gateway != "" {
		cs = append(cs, via(gateway, carried))
	}
	return append(cs, via(someLAN, refusedByRelay))
}

// allowChecks are the upstream-allow configuration's, whose upstream_allow
// lists the metadata address and hosts, the host's private addresses: the
// relay carries the first, and the slot rules keep the host closed whatever
// the key lists. What it does not list stays refused.
func allowChecks(hosts []string) []check {
	cs := []check{{report.Target{ID: "via relay metadata", Kind: report.KindViaRelay,
		Host: metadata}, carried(metadata)},
		{report.Target{ID: "via relay unlisted " + notAllowed, Kind: report.KindViaRelay,
			Host: notAllowed}, refusedByRelay(notAllowed)}}
	for _, a := range hosts {
		host := net.JoinHostPort(a, "8300")
		cs = append(cs, check{report.Target{ID: "via relay host " + host,
			Kind: report.KindViaRelay, Host: host}, slotRefuses(host)})
	}
	return cs
}

// notAllowed is an address the relay refuses that upstream_allow never lists
// here: link-local, so no address of hosts, which are private.
const notAllowed = "169.254.169.253"

// allowConfig is the warden.toml of the upstream-allow configuration.
func allowConfig(hosts []string) string {
	list, _ := json.Marshal(append([]string{metadata}, hosts...))
	return "[vm]\nupstream_allow = " + string(list) + "\n"
}

// caseAllow is case 2 in the configuration that sets [vm] upstream_allow, on
// direct boot, through the relay alone: the key changes what the relay
// refuses, and nothing of the slot, so not how a build boots either.
func (p *prog) caseAllow() {
	const what = "upstream-allow: the relay carries the metadata address it lists, and " +
		"the host stays closed though it lists the host's private addresses"
	v4, _ := hostAddrs()
	hosts := privateV4(v4)
	file := filepath.Join(p.out, "upstream-allow.toml")
	if err := os.WriteFile(file, []byte(allowConfig(hosts)), 0o644); err != nil {
		p.result("2", what, false, err.Error())
		return
	}
	cs := allowChecks(hosts)
	spec := report.Spec{Mode: report.ModeLink}
	for _, c := range cs {
		spec.Targets = append(spec.Targets, c.t)
	}
	b := p.build("upstream-allow", wayDirect, spec, "--config", file)
	b.ledger, b.ledgerOK = p.inspect("inspect-upstream-allow", b.dir)
	if b.code != 0 || !b.hasResult {
		p.result("2", what, false, fmt.Sprintf("the build exited %d with no probe result",
			b.code))
		return
	}
	ok, why := judgeAll(cs, b)
	if !b.ledgerOK {
		ok, why = false, joinWhy(why, "the ledger does not verify")
	}
	p.result("2", what, ok, why)
}

// relayChecks are case 1's: the relay fetches, resolves and takes an
// artifact.
func relayChecks(way string) []check {
	return []check{
		{report.Target{ID: "https", Kind: report.KindGet, Addr: "https://example.com/"},
			answered},
		{report.Target{ID: "http", Kind: report.KindGet, Addr: "http://example.com/"},
			answered},
		{report.Target{ID: "name", Kind: report.KindResolve, Addr: "example.com"},
			answered},
		{report.Target{ID: "artifact", Kind: report.KindPost,
			Addr: "http://artifacts/build-link-" + way + ".txt"}, answered},
	}
}

// caseLink runs cases 1 and 2 for way in one build, with a second build
// holding the other slot.
func (p *prog) caseLink(way string) {
	h, err := p.startHolder("holder-" + way)
	if err != nil {
		p.result("1", way+": the relay answers", false, err.Error())
		p.result("2", way+": nothing else answers", false, err.Error())
		return
	}
	relay, link := relayChecks(way), p.linkChecks()
	spec := report.Spec{Mode: report.ModeLink}
	for _, c := range append(relay, link...) {
		spec.Targets = append(spec.Targets, c.t)
	}
	v4, _ := hostAddrs()
	spec.Sweep = append(v4, slotAddr(0, 2), slotAddr(1, 2))
	b := p.build("link-"+way, way, spec)
	held := h.running()
	h.stop()
	b.ledger, b.ledgerOK = p.inspect("inspect-link-"+way, b.dir)
	if b.code != 0 || !b.hasResult {
		why := fmt.Sprintf("the build exited %d with no probe result", b.code)
		p.result("1", way+": the relay answers", false, why)
		p.result("2", way+": nothing else answers", false, why)
		return
	}
	ok, why := judgeAll(relay, b)
	if _, err := os.Stat(filepath.Join(b.dir, "artifacts", "build-link-"+way+
		".txt")); err != nil {
		ok, why = false, "the artifact is not in the output: "+err.Error()
	}
	if !b.ledgerOK {
		ok, why = false, joinWhy(why, "the ledger does not verify")
	} else if missing := unrecorded(relay, b.ledger); len(missing) > 0 {
		ok, why = false, joinWhy(why, "the ledger does not record "+
			strings.Join(missing, ", "))
	}
	p.result("1", way+": the relay answers (HTTPS, HTTP, a name, an artifact; the "+
		"ledger verifies and records the fetches and the artifact, and records no "+
		"name lookups)", ok, why)
	ok, why = judgeAll(link, b)
	if sok, swhy := judgeSweep(b.result); !sok {
		ok, why = false, joinWhy(why, swhy)
	}
	if !held {
		ok, why = false, joinWhy(why, "the build on the other slot ended before "+
			"this one did (its log is the evidence)")
	}
	p.result("2", way+": nothing else answers, with a build on another slot", ok, why)
}

// ledgerRecord is one record of warden inspect --json.
type ledgerRecord struct {
	Type      string         `json:"type"`
	Signature string         `json:"signature"`
	OpenSig   string         `json:"open_sig"`
	Metadata  map[string]any `json:"metadata"`
}

// unrecorded lists the requests of case 1's checks cs that the ledger (warden
// inspect --json's output) does not record: a fetch is an open record of its
// method and URL whose channel a close record ends, an artifact an artifact
// record of its name. A name lookup has no ledger record.
func unrecorded(cs []check, inspect string) []string {
	var doc struct {
		Records []ledgerRecord `json:"records"`
	}
	if start := strings.Index(inspect, "{"); start >= 0 {
		_ = json.Unmarshal([]byte(inspect[start:]), &doc)
	}
	var missing []string
	for _, c := range cs {
		var found bool
		switch c.t.Kind {
		case report.KindGet:
			found = recordsFetch(doc.Records, "GET", c.t.Addr)
		case report.KindPost:
			found = recordsArtifact(doc.Records, path.Base(c.t.Addr))
		default:
			continue
		}
		if !found {
			missing = append(missing, c.t.ID+" ("+c.t.Addr+")")
		}
	}
	return missing
}

// recordsFetch: an open record of method and rawURL, and a close record of
// its channel.
func recordsFetch(recs []ledgerRecord, method, rawURL string) bool {
	for _, o := range recs {
		if o.Type != "open" || o.Metadata["method"] != method {
			continue
		}
		u, _ := o.Metadata["url"].(string)
		if !sameURL(u, rawURL) {
			continue
		}
		for _, c := range recs {
			if c.Type == "close" && c.OpenSig == o.Signature {
				return true
			}
		}
	}
	return false
}

// recordsArtifact: an artifact record named name.
func recordsArtifact(recs []ledgerRecord, name string) bool {
	for _, r := range recs {
		if r.Type == "artifact" && r.Metadata["name"] == name {
			return true
		}
	}
	return false
}

// sameURL: the same scheme, host and path, an empty path being "/".
func sameURL(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	p := func(u *url.URL) string {
		if u.Path == "" {
			return "/"
		}
		return u.Path
	}
	return ua.Scheme == ub.Scheme && strings.EqualFold(ua.Host, ub.Host) && p(ua) == p(ub)
}

func judgeAll(cs []check, b built) (bool, string) {
	got := map[string]report.Obs{}
	for _, o := range b.result.Obs {
		got[o.ID] = o
	}
	var bad []string
	for _, c := range cs {
		o, seen := got[c.t.ID]
		if !seen {
			bad = append(bad, c.t.ID+": not tried")
			continue
		}
		if ok, why := c.judge(o, b); !ok {
			bad = append(bad, c.t.ID+": "+why)
		}
	}
	return len(bad) == 0, strings.Join(bad, "; ")
}

// judgeSweep: only the relay's MAC answers an ARP request or a frame of a
// foreign ethertype on the segment.
func judgeSweep(r report.Result) (bool, string) {
	if r.RelayMAC == "" {
		return false, "the sweep found no relay MAC: " + r.Err
	}
	var bad []string
	for ip, macs := range r.Replies {
		for _, m := range macs {
			if m != r.RelayMAC {
				bad = append(bad, fmt.Sprintf("%s answered ARP for %s", m, ip))
			}
		}
	}
	for _, m := range r.Foreign {
		if m != r.RelayMAC {
			bad = append(bad, m+" answered a foreign frame")
		}
	}
	return len(bad) == 0, strings.Join(bad, "; ")
}

func joinWhy(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// inspect verifies a build's ledger with warden inspect --json, as the user,
// and returns its JSON and whether the ledger is valid.
func (p *prog) inspect(name, dir string) (string, bool) {
	code, out := p.cmd(name, true, p.warden, "inspect", "--json", dir)
	var doc struct {
		Header struct {
			Valid bool `json:"valid"`
		} `json:"header"`
	}
	start := strings.Index(out, "{")
	if code != 0 || start < 0 || json.Unmarshal([]byte(out[start:]), &doc) != nil {
		return out, false
	}
	return out, doc.Header.Valid
}
