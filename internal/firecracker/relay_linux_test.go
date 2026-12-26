package firecracker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/relaysource"
)

// The release's figure is the floor once the release is here: a size below it
// is refused before anything is staged or boots, and the relay's files go to
// the build's own directory.
func TestRunRelayBelowTheFloor(t *testing.T) {
	useHostMemory(t, 2048)
	useRelay(t, func(q relaysource.Request) (*relaysource.Relay, error) {
		if q.Dir != "/w" {
			t.Errorf("the relay's files go to %q", q.Dir)
		}
		return &relaysource.Relay{Entry: relayEntry, MemoryMiB: 512}, nil
	})
	d := New()
	d.relay.memory = relaysource.VMSetting{Set: true, Value: 256, Where: "f"}
	if _, _, err := d.getRelay(context.Background(), "/w"); !strings.Contains(problemOf(err),
		"256 MiB is below the floor of 512 MiB") {
		t.Errorf("%v", err)
	}
	d.relay.memory = relaysource.VMSetting{}
	if _, size, err := d.getRelay(context.Background(), "/w"); err != nil ||
		size.MemoryMiB != 512 {
		t.Errorf("unset: %+v, %v", size, err)
	}
}

// claimHost is a warden whose claim of the relay ends as claim says; it
// records what the driver reports as exited.
type claimHost struct {
	driver.Host
	claim  func(h *claimHost) error
	got    driver.RelayStarted
	exited chan string
}

func (h *claimHost) ClaimRelay(_ context.Context, r driver.RelayStarted) error {
	h.got = r
	return h.claim(h)
}

func (h *claimHost) Exited(which driver.ExitedPart, detail string) {
	h.exited <- string(which) + ": " + detail
}

// startFakeRelay boots a relay whose VMM is script, a program named
// firecracker on PATH, with the token "tok", and returns the run and what
// startRelay did.
func startFakeRelay(t *testing.T, script string, keep bool, h *claimHost) (*run, error) {
	t.Helper()
	isolateCache(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "firecracker"), []byte("#!/bin/sh\n"+script),
		0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	r := &run{d: New(), req: &driver.BuildRequest{KeepVMs: keep}, slot: 0,
		work: t.TempDir(), relayLog: filepath.Join(t.TempDir(), relayLogName)}
	cfg := relayConfig(0, "k", "i", relayArgs(0, "tok"),
		relaysource.VMSize{MemoryMiB: 512, CPUs: 1})
	return r, r.startRelay(context.Background(), h, cfg, nil, "tok")
}

func readFileOf(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A relay VM that ends before its claim is reported once, with how it ended,
// the last its console said and where the whole of it is, the token replaced
// in both; Firecracker's own errors are part of it. The private console file
// keeps the token, as the configuration beside it does, and is as private.
func TestRelayStopsBeforeItsClaim(t *testing.T) {
	// The pause lets the driver record the process, as a real VMM's boot does.
	const said = "echo cmdline tok; sleep 0.3; echo init: stopped: no gateway >&2; "
	for _, tc := range []struct{ name, script, how string }{
		{"a reset", said + "exit 0", "it ended by itself"},
		{"a VMM that fails", said + "exit 1", "firecracker exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			h := &claimHost{exited: make(chan string, 2)}
			h.claim = func(h *claimHost) error { // warden cancels the claim
				select {
				case got = <-h.exited:
				case <-time.After(20 * time.Second):
				}
				return errors.New("the relay exited before it was claimed")
			}
			r, err := startFakeRelay(t, tc.script, false, h)
			if err == nil {
				t.Error("no error from a relay that was not claimed")
			}
			r.teardown()
			want := "relay: the relay VM stopped (" + tc.how + "): cmdline <claim token> / " +
				"init: stopped: no gateway; its console is in " + r.relayLog
			if got != want {
				t.Errorf("exited %q, want %q", got, want)
			}
			if log := readFileOf(t, r.relayLog); log !=
				"cmdline <claim token>\ninit: stopped: no gateway\n" {
				t.Errorf("relay.log is %q", log)
			}
			if len(h.exited) != 0 {
				t.Errorf("exited again: %q", <-h.exited)
			}
			if h.got.OldRelayFix != oldRelayFix || h.got.Claim.Address != "100.64.88.2:8301" {
				t.Errorf("reported %+v", h.got)
			}
			private := filepath.Join(r.work, "relay.console")
			if fi, err := os.Stat(private); err != nil || fi.Mode().Perm() != 0o600 ||
				!strings.Contains(readFileOf(t, private), "cmdline tok\n") {
				t.Errorf("the private console: %v, %v", fi, err)
			}
		})
	}
}

// The teardown stops the relay VM and leaves relay.log with all it said, and
// reports no exit; one that is kept goes on, writing its private file after
// relay.log has ended with the driver.
func TestRelayLogAtTheEnd(t *testing.T) {
	for _, keep := range []bool{false, true} {
		h := &claimHost{exited: make(chan string, 2),
			claim: func(*claimHost) error { return nil }}
		r, err := startFakeRelay(t, "echo one; while [ ! -e \"$3.go\" ]; do sleep 0.05; "+
			"done; echo two; exec sleep 60", keep, h)
		if err != nil {
			t.Fatal(err)
		}
		private := filepath.Join(r.work, "relay.console")
		wait := func(text string) {
			for i := 0; !strings.Contains(readFileOf(t, private), text); i++ {
				if i > 400 {
					t.Fatalf("the VMM did not write %q", text)
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		wait("one\n")
		if kept := r.teardown(); (len(kept) == 1) != keep || r.relay.exited() == keep {
			t.Errorf("keep %v: kept %v, exited %v", keep, kept, r.relay.exited())
		}
		if keep {
			if err := os.WriteFile(filepath.Join(r.work, "relay.json.go"), nil,
				0o600); err != nil {
				t.Fatal(err)
			}
			wait("two\n")
			r.relay.stop()
		}
		if log := readFileOf(t, r.relayLog); log != "one\n" {
			t.Errorf("keep %v: relay.log is %q", keep, log)
		}
		if len(h.exited) != 0 {
			t.Errorf("keep %v: exited %q", keep, <-h.exited)
		}
	}
}

// The claim token is in the relay VM's configuration file, which no other user
// reads, and not on its VMM's command line, which any can.
func TestRelayVMConfigIsPrivate(t *testing.T) {
	h := &claimHost{exited: make(chan string, 2), claim: func(*claimHost) error { return nil }}
	r, err := startFakeRelay(t, "exec sleep 60", false, h)
	if err != nil {
		t.Fatal(err)
	}
	defer r.teardown()
	path := filepath.Join(r.work, "relay.json")
	var c vmConfig
	if err := json.Unmarshal([]byte(readFileOf(t, path)), &c); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(c.BootSource.BootArgs, " warden.claim_token=tok") {
		t.Errorf("the VM boots with %q", c.BootSource.BootArgs)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("relay.json: %v, %v", fi, err)
	}
	if strings.Contains(strings.Join(r.relay.cmd.Args, " "), "tok") {
		t.Errorf("the token is on the host's command line: %q", r.relay.cmd.Args)
	}
}
