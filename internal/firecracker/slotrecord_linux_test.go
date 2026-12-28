//go:build linux

package firecracker

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
)

const fcPath = "/usr/local/bin/firecracker"

// recordOn writes slot s's pid file with recs.
func recordOn(t *testing.T, s Slot, recs ...vmmRecord) {
	t.Helper()
	if err := os.MkdirAll(driver.LockDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFilePath(s), []byte(formatPidFile(recs)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func recordKept(s Slot) bool {
	_, err := os.Lstat(pidFilePath(s))
	return err == nil
}

// stderrOfRun returns what f writes to stderr, where a build's slot lines go.
func stderrOfRun(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	old := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = old }()
	f()
	b, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantIn(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("output lacks %q:\n%s", w, got)
		}
	}
}

// TestAcquireSlotKeepsUnseenRecord checks that a build does not take a slot
// whose recorded VMM, or whose pid file, it cannot look at: the VMM may still
// hold the slot's TAPs. The record stays, the next slot is taken, and the
// build says how the user frees the slot.
func TestAcquireSlotKeepsUnseenRecord(t *testing.T) {
	ps := &fakeProcesses{failOn: map[int]bool{4242: true}}
	for name, record := range map[string]func(t *testing.T){
		"process": func(t *testing.T) {
			recordOn(t, 0, vmmRecord{pid: 4242, start: 7, exe: fcPath, keep: true})
		},
		// A directory is unreadable as a file to root too.
		"pid file": func(t *testing.T) {
			if err := os.MkdirAll(pidFilePath(0), 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolateCache(t)
			record(t)
			out := stderrOfRun(t, func() {
				s, release, err := acquireSlot(ps.table(), []Slot{0, 1})
				if err != nil || s != 1 {
					t.Fatalf("acquireSlot = %d, %v; want slot 1", s, err)
				}
				release()
			})
			wantIn(t, out, "slot 0 is not used: ", "then remove "+pidFilePath(0))
			if !recordKept(0) {
				t.Error("the record of a VMM nobody could look at was removed")
			}
			_ = stderrOfRun(t, func() {
				var fe *driver.FixableError
				if _, _, err := acquireSlot(ps.table(), []Slot{0}); !errors.As(err, &fe) {
					t.Errorf("acquireSlot with only that slot = %v; want a fixable error", err)
				}
			})
		})
	}
}

// TestDroppedRecordIsTold checks that a build, clean and reap each say which
// VMM's record they drop, what it recorded and what they found.
func TestDroppedRecordIsTold(t *testing.T) {
	ps := (&fakeProcesses{}).table()
	for name, drop := range map[string]func(t *testing.T) string{
		"build": func(t *testing.T) string {
			return stderrOfRun(t, func() {
				s, release, err := acquireSlot(ps, []Slot{0})
				if err != nil || s != 0 {
					t.Fatalf("acquireSlot = %d, %v; want slot 0", s, err)
				}
				release()
			})
		},
		"clean": func(t *testing.T) string {
			var w bytes.Buffer
			if n := reapVMMs(ps, &w); n != 0 {
				t.Errorf("reapVMMs = %d; want 0", n)
			}
			return w.String()
		},
		"reap": func(t *testing.T) string {
			var w bytes.Buffer
			if n, err := reapSlot(ps, &w, 0); n != 0 || err != nil {
				t.Errorf("reapSlot = %d, %v; want 0", n, err)
			}
			return w.String()
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolateCache(t)
			recordOn(t, 0, vmmRecord{pid: 4242, start: 7, exe: fcPath, keep: true})
			wantIn(t, drop(t), "lot 0: dropping the record of pid 4242 (recorded: started at "+
				"tick 7, runs "+fcPath+"; found: no such process)\n")
			if recordKept(0) {
				t.Error("the record of a VMM that is gone was kept")
			}
		})
	}
}

// TestCleanKeepsUnseenRecord checks that clean and reap kill the recorded
// VMM they can look at, and keep and report the record of the one they
// cannot, which reap returns as an error (DRV-24).
func TestCleanKeepsUnseenRecord(t *testing.T) {
	seen := vmmRecord{pid: 4243, start: 8, exe: fcPath, keep: true}
	for name, run := range map[string]func(ps processes) (int, string){
		"clean": func(ps processes) (int, string) {
			var w bytes.Buffer
			n := reapVMMs(ps, &w)
			return n, w.String()
		},
		"reap": func(ps processes) (int, string) {
			n, err := reapSlot(ps, &bytes.Buffer{}, 0)
			var fe *driver.FixableError
			if !errors.As(err, &fe) {
				t.Fatalf("reapSlot = %v; want a fixable error", err)
			}
			return n, fe.Msg + "\n" + fe.Fix
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolateCache(t)
			recordOn(t, 0, vmmRecord{pid: 4242, start: 7, exe: fcPath, keep: true}, seen)
			ps := &fakeProcesses{failOn: map[int]bool{4242: true},
				live: map[int]process{4243: seen.process()}}
			n, out := run(ps.table())
			if n != 1 || len(ps.live) != 0 {
				t.Errorf("killed %d, left %v; want the one that can be looked at killed", n,
					ps.live)
			}
			wantIn(t, out, "lot 0's record is kept: the VMM recorded as pid 4242",
				"then remove "+pidFilePath(0))
			if !recordKept(0) {
				t.Error("the record of a VMM nobody could look at was removed")
			}
		})
	}
}

// TestKillVMMsUnseen checks that a VMM killed that can then not be looked at
// is not taken as gone.
func TestKillVMMsUnseen(t *testing.T) {
	wait := reapWait
	reapWait = 100 * time.Millisecond
	t.Cleanup(func() { reapWait = wait })
	ps := &fakeProcesses{failOn: map[int]bool{4242: true}}
	if err := killVMMs(ps.table(), []vmmRecord{{pid: 4242, start: 7, exe: fcPath}}); err == nil ||
		!strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("killVMMs = %v; want what it could not look at", err)
	}
}
