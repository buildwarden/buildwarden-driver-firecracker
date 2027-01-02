//go:build linux

package firecracker

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestVMMCommand pins the VMM's process attributes (Decision 8).
func TestVMMCommand(t *testing.T) {
	c := vmmCommand("/usr/bin/firecracker", "/w/relay.json", false)
	if got := strings.Join(c.Args,
		" "); got != "/usr/bin/firecracker --no-api --config-file /w/relay.json" {
		t.Fatalf("args = %q", got)
	}
	if c.Stdin != nil {
		t.Fatal("stdin is not /dev/null")
	}
	a := c.SysProcAttr
	if a == nil || !a.Setpgid || a.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("attrs = %+v", a)
	}
	if k := vmmCommand("fc", "x", true).SysProcAttr; k.Pdeathsig != 0 || !k.Setpgid {
		t.Fatalf("--keep-vms attrs = %+v (kept VMs must outlive warden)", k)
	}
}

// TestProcessRecord checks that a running process's record matches it in
// present, and that a pid /proc cannot describe fails instead of writing an
// entry nothing would ever match.
func TestProcessRecord(t *testing.T) {
	rec, err := processRecord(realHost{}, os.Getpid(), true)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, err := processMatches(rec.process()); !ok || err != nil || !rec.keep {
		t.Fatalf("this process's record %+v is not live", rec)
	}
	if _, err := processRecord(realHost{}, 1<<30, false); err == nil {
		t.Fatal("a pid with no /proc entry was recorded")
	}
}

// execingHost is a /proc where process 4242 shows the driver's executable for
// the first looks and then what next names, or nothing with no next.
type execingHost struct {
	*fakeHost
	looks int
	next  string
}

func (h *execingHost) readlink(path string) (string, error) {
	if path != "/proc/4242/exe" {
		return h.fakeHost.readlink(path)
	}
	if h.looks--; h.looks >= 0 {
		return h.fakeHost.readlink("/proc/self/exe")
	}
	if h.next == "" {
		return "", fs.ErrNotExist
	}
	return h.next, nil
}

// TestStartedRecord checks that the record of a VMM just started names what it
// runs, not the driver whose child it was before its exec, and is what present
// matches later, its executable deleted by then or before; and that a VMM that
// ends, or never execs, is an error and no record.
func TestStartedRecord(t *testing.T) {
	const own = "/usr/local/bin/warden-driver-firecracker"
	old := execWait
	t.Cleanup(func() { execWait = old })
	for name, tc := range map[string]struct {
		own, next string
		looks     int
		wait      time.Duration
		wantErr   string // none: the record names fcPath
	}{
		"its own at once":       {own: own, next: fcPath, wait: time.Minute},
		"the driver's at first": {own: own, looks: 3, next: fcPath, wait: time.Minute},
		"a deleted driver's at first": {own: own + deletedSuffix, looks: 3, next: fcPath,
			wait: time.Minute},
		"deleted since": {own: own, looks: 1, next: fcPath + deletedSuffix,
			wait: time.Minute},
		"it ends": {own: own, looks: 3, wait: time.Minute,
			wantErr: fs.ErrNotExist.Error()},
		"it never execs": {own: own, looks: 1 << 30, next: fcPath,
			wantErr: "still runs the driver's own executable"},
	} {
		t.Run(name, func(t *testing.T) {
			execWait = tc.wait
			h := &execingHost{fakeHost: newFakeHost(), looks: tc.looks, next: tc.next}
			h.files["/proc/4242/stat"] = statLine
			h.links["/proc/self/exe"] = tc.own
			rec, err := startedRecord(h, 4242, true)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("startedRecord = %+v, %v; want %q", rec, err, tc.wantErr)
				}
				return
			}
			if err != nil || rec.exe != fcPath || !rec.keep {
				t.Fatalf("startedRecord = %+v, %v; want %s", rec, err, fcPath)
			}
			for _, later := range []string{fcPath, fcPath + deletedSuffix} {
				h.next = later
				if ok, found, err := present(h, rec.process()); !ok || err != nil {
					t.Errorf("later, running %s: present = %v, %q, %v", later, ok,
						found, err)
				}
			}
		})
	}
}

// execsLaterEnv makes the test binary, at its start, a process that shows this
// binary as its executable until the file the variable names exists, and then
// execs sleep: a VMM caught before its exec for as long as a test wants.
const execsLaterEnv = "FIRECRACKER_TEST_EXECS_LATER"

func init() {
	gate := os.Getenv(execsLaterEnv)
	if gate == "" {
		return
	}
	for {
		if _, err := os.Stat(gate); err == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if bin, err := exec.LookPath("sleep"); err == nil {
		_ = syscall.Exec(bin, []string{"sleep", "600"}, os.Environ())
	}
	os.Exit(1)
}

// TestStartVMMRecordsWhatItRuns checks, on a live process whose /proc still
// shows the driver's executable after its start, that startVMM does not return
// before the process runs its own, and that its record matches it then.
func TestStartVMMRecordsWhatItRuns(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(self, filepath.Join(bin, "firecracker")); err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(t.TempDir(), "exec")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv(execsLaterEnv, gate)
	type result struct {
		v   *vmm
		err error
	}
	work := t.TempDir()
	got := make(chan result, 1)
	go func() {
		v, err := startVMM(work, vmSpec{name: "relay", out: newConsole("relay", ""),
			ended: func(*vmm) string { return "it ended" }})
		got <- result{v, err}
	}()
	var r result
	select {
	case r = <-got:
		t.Error("startVMM returned while the VMM still ran the driver's executable")
	case <-time.After(300 * time.Millisecond):
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r == (result{}) {
		r = <-got
	}
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.v.stop()
	if r.v.rec.exe == self {
		t.Fatalf("the VMM is recorded as running the driver: %+v", r.v.rec)
	}
	if ok, found, err := processMatches(r.v.rec.process()); !ok || err != nil {
		t.Fatalf("the VMM's record %+v does not match it: %q, %v", r.v.rec, found, err)
	}
}
