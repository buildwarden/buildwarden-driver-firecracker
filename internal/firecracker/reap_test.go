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
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

const reapID = "k3v9x2ab"

// deadBuild is what a killed build left: its rootfs directory, its work
// directory under a fresh root, and a state file naming run and slot.
func deadBuild(t *testing.T, run process, slot *Slot) (stateFile string, dirs []string) {
	t.Helper()
	root := t.TempDir()
	dirs = []string{filepath.Join(WorkRoot(), reapID),
		filepath.Join(root, "warden-firecracker-"+reapID+"-a1b2")}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stateFile = filepath.Join(t.TempDir(), "driver.state")
	if err := drivercmd.SaveState(stateFile,
		state{Run: run, TmpRoot: root, Slot: slot}); err != nil {
		t.Fatal(err)
	}
	return stateFile, dirs
}

func assertGone(t *testing.T, dirs []string) {
	t.Helper()
	for _, d := range dirs {
		if _, err := os.Lstat(d); !os.IsNotExist(err) {
			t.Errorf("%s is still there", d)
		}
	}
}

// fakeProcesses is a process table whose processes live until killed: a
// kill fails for a process in killFails, and one in survives outlives it.
type fakeProcesses struct {
	live      map[int]process
	failOn    map[int]bool
	killFails map[int]bool
	survives  map[int]bool
}

func (f *fakeProcesses) table() processes {
	return processes{
		matches: func(p process) (bool, string, error) {
			if f.failOn[p.PID] {
				return false, "", errors.New("permission denied")
			}
			l, ok := f.live[p.PID]
			return ok && l == p, "no such process", nil
		},
		kill: func(pid int) error {
			if f.killFails[pid] {
				return errors.New("operation not permitted")
			}
			if !f.survives[pid] {
				delete(f.live, pid)
			}
			return nil
		},
	}
}

// TestReapFake runs reap's order over a fake process table: the run process
// on a three-way match, then the work directories; a process it cannot look
// at is exit 1 and removes nothing after it.
func TestReapFake(t *testing.T) {
	isolateCache(t)
	run := process{PID: 4242, Started: 99, Executable: "/usr/local/bin/warden-driver-firecracker"}
	ps := &fakeProcesses{live: map[int]process{4242: run}}
	stateFile, dirs := deadBuild(t, run, nil)
	var w bytes.Buffer
	n, err := reapBuild(ps.table(), &w, reapID, stateFile)
	if err != nil || n != 3 {
		t.Fatalf("reap = %d, %v:\n%s", n, err, w.String())
	}
	if _, ok := ps.live[4242]; ok {
		t.Error("the run process was not killed")
	}
	assertGone(t, dirs)
	if !strings.Contains(w.String(),
		"Killed the firecracker driver of build "+reapID+" (pid 4242)\n") ||
		!strings.Contains(w.String(), "Removed firecracker work dir: "+dirs[1]+"\n") {
		t.Errorf("reap printed:\n%s", w.String())
	}
	if n, err := reapBuild(ps.table(), &w, reapID, stateFile); err != nil || n != 0 {
		t.Errorf("a second reap = %d, %v; want 0", n, err)
	}

	ps = &fakeProcesses{live: map[int]process{4242: run}, failOn: map[int]bool{4242: true}}
	stateFile, dirs = deadBuild(t, run, nil)
	if _, err := reapBuild(ps.table(), &w, reapID, stateFile); err == nil {
		t.Error("a process reap could not look at was reported reaped")
	}
	if _, err := os.Stat(dirs[0]); err != nil {
		t.Error("reap removed the work directory of a build it could not stop")
	}
}

// TestReapProcessLeft pins decision 8: a run process reap cannot kill, or
// that is not gone reapWait after its kill, is exit 1 with a fix, and the
// build's work directories stay (DRV-24: exit 0 means nothing is left).
func TestReapProcessLeft(t *testing.T) {
	isolateCache(t)
	wait := reapWait
	reapWait = 100 * time.Millisecond
	t.Cleanup(func() { reapWait = wait })
	run := process{PID: 4242, Started: 99, Executable: "/usr/local/bin/warden-driver-firecracker"}
	for _, c := range []struct {
		name string
		ps   *fakeProcesses
		msg  string
	}{
		{"kill fails", &fakeProcesses{killFails: map[int]bool{4242: true}},
			"killing process 4242 (" + run.Executable + "): operation not permitted"},
		{"outlives the wait", &fakeProcesses{survives: map[int]bool{4242: true}},
			"process 4242 (" + run.Executable + ") was killed and is not gone after " +
				reapWait.String()},
	} {
		c.ps.live = map[int]process{4242: run}
		stateFile, dirs := deadBuild(t, run, nil)
		var w bytes.Buffer
		n, err := reapBuild(c.ps.table(), &w, reapID, stateFile)
		var fe *driver.FixableError
		if !errors.As(err, &fe) || fe.Msg != c.msg || fe.Fix == "" || n != 0 {
			t.Errorf("%s: reap = %d, %v; want 0 and the fixable error %q", c.name, n,
				err, c.msg)
		}
		for _, d := range dirs {
			if _, err := os.Stat(d); err != nil {
				t.Errorf("%s: reap removed %s with the run process left", c.name, d)
			}
		}
		if w.Len() != 0 {
			t.Errorf("%s: reap printed:\n%s", c.name, w.String())
		}
	}
}

// TestReapWithoutState checks that a build with no state file left nothing
// for reap, and that a state file naming no root is refused.
func TestReapWithoutState(t *testing.T) {
	isolateCache(t)
	if n, err := reapBuild(hostProcesses, &bytes.Buffer{}, reapID,
		filepath.Join(t.TempDir(), "driver.state")); err != nil || n != 0 {
		t.Errorf("reap with no state file = %d, %v; want 0", n, err)
	}
	stateFile := filepath.Join(t.TempDir(), "driver.state")
	if err := drivercmd.SaveState(stateFile, state{}); err != nil {
		t.Fatal(err)
	}
	if _, err := reapBuild(hostProcesses, &bytes.Buffer{}, reapID, stateFile); err == nil {
		t.Error("a state file with no tmp_root was accepted")
	}
}

// TestReapBuildLockHeld checks that reap removes no directory of a build
// whose lock a process it did not stop still holds, and exits 1.
func TestReapBuildLockHeld(t *testing.T) {
	isolateCache(t)
	stateFile, dirs := deadBuild(t, process{}, nil)
	unlock, err := driver.HostLock(buildLockName(reapID))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := reapBuild(hostProcesses, &bytes.Buffer{}, reapID, stateFile); err == nil {
		t.Fatal("reap succeeded while the build's lock is held")
	}
	for _, d := range dirs {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("%s was removed under a held lock", d)
		}
	}
}
