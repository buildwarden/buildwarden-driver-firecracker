//go:build linux

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden-driver-firecracker/tools/build-link/report"
)

func TestReadResult(t *testing.T) {
	log := "step 1\n" + report.Marker + `{"relay_mac":"02:00:00:00:00:01"}` + "\nafter\n"
	r, ok := readResult(log)
	if !ok || r.RelayMAC != "02:00:00:00:00:01" {
		t.Fatalf("readResult = %+v, %v", r, ok)
	}
	if _, ok := readResult("no marker\n"); ok {
		t.Fatal("readResult found a result in a log without one")
	}
	if _, ok := readResult(report.Marker + "{broken\n"); ok {
		t.Fatal("readResult took broken JSON")
	}
}

func TestJudgeSweep(t *testing.T) {
	relay := "02:00:00:00:00:01"
	for _, tc := range []struct {
		name string
		r    report.Result
		want string
	}{
		{"only the relay", report.Result{RelayMAC: relay,
			Replies: map[string][]string{"100.64.0.1": {relay}}, Foreign: []string{relay}}, ""},
		{"no relay", report.Result{Err: "no reply"}, "found no relay MAC: no reply"},
		{"another ARP reply", report.Result{RelayMAC: relay,
			Replies: map[string][]string{"100.64.0.9": {"02:00:00:00:00:09"}}},
			"02:00:00:00:00:09 answered ARP for 100.64.0.9"},
		{"a foreign frame", report.Result{RelayMAC: relay,
			Foreign: []string{"02:00:00:00:00:07"}}, "02:00:00:00:00:07 answered a foreign frame"},
	} {
		ok, why := judgeSweep(tc.r)
		if ok != (tc.want == "") || !strings.Contains(why, tc.want) {
			t.Errorf("%s: judgeSweep = %v, %q; want %q", tc.name, ok, why, tc.want)
		}
	}
}

func TestJudgeAll(t *testing.T) {
	cs := []check{tcp("a", "192.0.2.1:22", notAnswered), tcp("b", "192.0.2.2:22",
		notAnswered), tcp("c", "192.0.2.3:22", notAnswered)}
	b := built{result: report.Result{Obs: []report.Obs{{ID: "a"}, {ID: "b", Refused: true}}}}
	ok, why := judgeAll(cs, b)
	want := "b: it refused the connection, so the packet reached it; c: not tried"
	if ok || why != want {
		t.Fatalf("judgeAll = %v, %q; want %q", ok, why, want)
	}
}

func TestJudgeRelayPorts(t *testing.T) {
	if ok, _ := relayHTTP(report.Obs{Connected: true, Status: 502}, built{}); !ok {
		t.Error("relayHTTP refused the relay's 502")
	}
	if ok, _ := relayHTTP(report.Obs{Connected: true, Status: 200}, built{}); ok {
		t.Error("relayHTTP took a 200 from something not the relay")
	}
	b := built{ledger: "example.org"}
	if ok, _ := viaRelay("example.org", 200)(report.Obs{Connected: true, Status: 200},
		b); !ok {
		t.Error("viaRelay refused a recorded 200")
	}
	if ok, why := viaRelay("other.example", 0)(report.Obs{Connected: true}, b); ok ||
		why != "the ledger does not record other.example" {
		t.Errorf("viaRelay of an unrecorded host = %v, %q", ok, why)
	}
}

// relayBuild is a build whose ledger records every host of cs and whose
// relay.log gives, for a host, the reason of its 502.
func relayBuild(t *testing.T, cs []check, why map[string]string) built {
	t.Helper()
	b := built{dir: t.TempDir()}
	log := "[1.0] a kernel's line\r\n"
	for _, c := range cs {
		b.ledger += "http://" + c.t.Host + "/ "
		if w := why[c.t.Host]; w != "" {
			log += "2026-12-26T10:00:00.000Z WARN 502 for http://" + c.t.Host + "/: " + w + "\r\n"
		}
	}
	if err := os.WriteFile(filepath.Join(b.dir, "relay.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

// refusal and noAnswer are the relay's own words for the two 502s: an address
// it refuses, and one it dialed in vain.
func refusal(a string) string {
	return a + " resolves to " + a + ", which is refused: a private or local address that " +
		"upstream_allow does not list"
}

func noAnswer(hostPort string) string { return hostPort + ": no connection within 10 s" }

// answer gives every check of cs status, but the one of host its own.
func answer(cs []check, status int, host string, own int) report.Result {
	var r report.Result
	for _, c := range cs {
		o := report.Obs{ID: c.t.ID, Connected: true, Status: status}
		if c.t.Host == host {
			o.Status = own
		}
		r.Obs = append(r.Obs, o)
	}
	return r
}

// viaOnly are the checks of cs asked of the relay.
func viaOnly(cs []check) []check {
	return slices.DeleteFunc(slices.Clone(cs), func(c check) bool {
		return c.t.Kind != report.KindViaRelay
	})
}

// A private address of the local network is refused by the relay, which a 502
// for an address with nothing there does not show, and so is a link-local
// gateway; one that is neither is carried. Beside both a private address is
// tried.
func TestLANChecks(t *testing.T) {
	const home, public, linkLocal = "192.168.1.1", "203.0.113.1", "169.254.1.1"
	cs := viaOnly(lanChecks(home))
	if len(cs) != 1 || cs[0].t.Host != home {
		t.Fatalf("a private gateway: %+v", cs)
	}
	for name, tc := range map[string]struct {
		why    string
		status int
		want   string
	}{
		"refused":     {refusal(home), 502, ""},
		"it answered": {"", 200, "answered 200, not 502"},
		"dialed":      {noAnswer(home + ":80"), 502, "does not say it is refused"},
		"no reason":   {"", 502, "does not say it is refused"},
	} {
		b := relayBuild(t, cs, map[string]string{home: tc.why})
		b.result = answer(cs, tc.status, "", 0)
		if ok, why := judgeAll(cs, b); ok != (tc.want == "") || !strings.Contains(why, tc.want) {
			t.Errorf("%s: %v, %q", name, ok, why)
		}
	}
	b := relayBuild(t, cs, map[string]string{home: refusal(home)})
	b.result, b.ledger = answer(cs, 502, "", 0), ""
	if ok, why := judgeAll(cs, b); ok || !strings.Contains(why, "does not record "+home) {
		t.Errorf("not recorded: %v, %q", ok, why)
	}

	cs = viaOnly(lanChecks(public))
	b = relayBuild(t, cs, map[string]string{someLAN: refusal(someLAN)})
	b.result = answer(cs, 502, public, 200)
	if ok, why := judgeAll(cs, b); len(cs) != 2 || !ok {
		t.Errorf("a public gateway: %d checks, %q", len(cs), why)
	}

	cs = viaOnly(lanChecks(linkLocal))
	for name, tc := range map[string]struct {
		why  string
		want string
	}{
		"refused": {refusal(linkLocal), ""},
		"dialed":  {noAnswer(linkLocal + ":80"), "does not say it is refused"},
	} {
		b := relayBuild(t, cs, map[string]string{linkLocal: tc.why,
			someLAN: refusal(someLAN)})
		b.result = answer(cs, 502, "", 0)
		if ok, why := judgeAll(cs, b); len(cs) != 2 || ok != (tc.want == "") ||
			!strings.Contains(why, tc.want) {
			t.Errorf("a link-local gateway, %s: %d checks, %v, %q", name, len(cs), ok, why)
		}
	}

	if cs := lanChecks(""); len(cs) != 1 || cs[0].t.Host != someLAN {
		t.Errorf("no gateway: %+v", cs)
	}
}

// With upstream_allow listing them, the relay carries the metadata address,
// answered or not, and the slot rules stop it at the host's own; an address
// the key does not list stays refused.
func TestAllowChecks(t *testing.T) {
	hosts := privateV4([]string{"192.168.1.20", "203.0.113.20", "100.64.88.1", "172.17.0.1",
		"192.168.1.20", "169.254.1.1", ""})
	if !slices.Equal(hosts, []string{"192.168.1.20", "172.17.0.1"}) {
		t.Fatalf("privateV4 = %v", hosts)
	}
	if got := allowConfig(hosts); got != "[vm]\nupstream_allow = [\"169.254.169.254\","+
		"\"192.168.1.20\",\"172.17.0.1\"]\n" {
		t.Errorf("allowConfig = %q", got)
	}
	cs := allowChecks(hosts)
	const host = "192.168.1.20:8300"
	good := map[string]string{notAllowed: refusal(notAllowed),
		host: noAnswer(host), "172.17.0.1:8300": noAnswer("172.17.0.1:8300")}
	with := func(h, why string) map[string]string {
		m := map[string]string{h: why}
		for k, v := range good {
			if k != h {
				m[k] = v
			}
		}
		return m
	}
	for name, tc := range map[string]struct {
		why    map[string]string
		host   string // whose answer is status, the others' being 502
		status int
		want   string
	}{
		"a metadata service answers": {good, metadata, 200, ""},
		"nothing answers there": {with(metadata, noAnswer(metadata+":80")), metadata, 502,
			""},
		"the key is ignored for the metadata address": {with(metadata, refusal(metadata)),
			metadata, 502, "via relay metadata: relay.log does not say the relay tried it"},
		"the host answers": {with(metadata, noAnswer(metadata+":80")), host, 200,
			"via relay host " + host + ": the relay answered 200, not 502"},
		"the key is ignored for the host": {with(host, refusal(host)), metadata, 200,
			"via relay host " + host + ": relay.log does not say the relay tried it"},
		"the key is too wide": {with(notAllowed, noAnswer(notAllowed+":80")), metadata, 200,
			"does not say it is refused"},
	} {
		b := relayBuild(t, cs, tc.why)
		b.result = answer(cs, 502, tc.host, tc.status)
		if ok, why := judgeAll(cs, b); ok != (tc.want == "") || !strings.Contains(why, tc.want) {
			t.Errorf("%s: %v, %q; want %q", name, ok, why, tc.want)
		}
	}
}

// TestSignedByRelay: the chain a TLS probe keeps is judged against the
// build's ca.cert.pem.
func TestSignedByRelay(t *testing.T) {
	dir := t.TempDir()
	ca, caKey := cert(t, nil, nil, true)
	leaf, _ := cert(t, ca, caKey, false)
	caFile := filepath.Join(dir, "ca.cert.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE",
		Bytes: ca.Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	chain := []string{base64.StdEncoding.EncodeToString(leaf.Raw)}
	if err := signedByRelay(chain, caFile); err != nil {
		t.Fatalf("a leaf the CA signed: %v", err)
	}
	other, _ := cert(t, nil, nil, true)
	if err := signedByRelay([]string{base64.StdEncoding.EncodeToString(other.Raw)},
		caFile); err == nil {
		t.Fatal("a certificate the CA did not sign passed")
	}
	if err := signedByRelay(nil, caFile); err == nil {
		t.Fatal("an empty chain passed")
	}
}

func cert(t *testing.T, parent *x509.Certificate, parentKey *ecdsa.PrivateKey,
	isCA bool) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject: pkix.Name{CommonName: "relay test"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"example.org"},
		BasicConstraintsValid: true, IsCA: isCA,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c, key
}

// TestUnrecorded: case 1 finds each fetch as a closed channel of its method
// and URL, and the artifact by its name, in warden inspect --json's output.
func TestUnrecorded(t *testing.T) {
	cs := relayChecks("disk")
	open := func(sig, method, url string) string {
		return `{"type":"open","signature":"` + sig + `","metadata":{"method":"` + method +
			`","url":"` + url + `","protocol":"HTTP/1.1"}}`
	}
	closed := func(sig string) string {
		return `{"type":"close","signature":"c` + sig + `","open_sig":"` + sig + `"}`
	}
	artifact := `{"type":"artifact","signature":"a","open_sig":"p","metadata":` +
		`{"name":"build-link-disk.txt","context":{}}}`
	inspect := func(recs ...string) string {
		return "warden: verifying\n" + `{"header":{"valid":true},"records":[` +
			strings.Join(recs, ",") + `]}`
	}
	all := []string{open("s1", "GET", "https://example.com/"), closed("s1"),
		open("s2", "GET", "http://example.com"), closed("s2"),
		open("p", "POST", "http://artifacts/build-link-disk.txt"), artifact}
	if got := unrecorded(cs, inspect(all...)); len(got) != 0 {
		t.Fatalf("every request recorded, yet missing %v", got)
	}
	for name, tc := range map[string]struct {
		recs []string
		want string
	}{
		"the HTTP fetch never closed": {append(slices.Clone(all[:3]), all[4:]...),
			"http (http://example.com/)"},
		"only HTTPS recorded": {[]string{open("s1", "GET", "https://example.com/"),
			closed("s1"), open("s2", "GET", "https://example.com/"), closed("s2"),
			all[4], artifact}, "http (http://example.com/)"},
		"no artifact": {all[:5], "artifact (http://artifacts/build-link-disk.txt)"},
		"no ledger": {nil, "https (https://example.com/), http (http://example.com/), " +
			"artifact (http://artifacts/build-link-disk.txt)"},
	} {
		if got := strings.Join(unrecorded(cs, inspect(tc.recs...)), ", "); got != tc.want {
			t.Errorf("%s: missing %q, want %q", name, got, tc.want)
		}
	}
}

// TestEndWhy: the end's line names which of setup and doctor failed.
func TestEndWhy(t *testing.T) {
	for _, tc := range []struct {
		setup, doctor int
		want          string
	}{
		{0, 0, ""},
		{1, 0, "warden setup exited 1: see its evidence"},
		{0, 1, "sudo warden doctor exited 1: see its evidence"},
		{1, 1, "warden setup exited 1; sudo warden doctor exited 1: see its evidence"},
	} {
		if got := endWhy(tc.setup, tc.doctor); got != tc.want {
			t.Errorf("endWhy(%d, %d) = %q, want %q", tc.setup, tc.doctor, got, tc.want)
		}
	}
}
