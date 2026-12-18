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
