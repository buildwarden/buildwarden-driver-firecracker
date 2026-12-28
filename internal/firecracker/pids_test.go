package firecracker

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// statLine is a /proc/<pid>/stat line whose command name holds spaces and a
// parenthesis, with starttime (field 22) 987654.
const statLine = "4242 (fire cracker)) S 1 4242 4242 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 3 0 " +
	"987654 1000 10\n"

func TestProcStartTime(t *testing.T) {
	got, err := procStartTime(statLine)
	if err != nil || got != 987654 {
		t.Fatalf("procStartTime = %d, %v", got, err)
	}
	if _, err := procStartTime("4242 (x) S 1"); err == nil {
		t.Fatal("short stat line accepted")
	}
}

func TestPidFileRoundTrip(t *testing.T) {
	recs := []vmmRecord{
		{pid: 4242, start: 987654, exe: "/usr/local/bin/firecracker"},
		{pid: 4243, start: 987700, exe: "/usr/local/bin/firecracker", keep: true},
	}
	got, bad := parsePidFile(formatPidFile(recs) + "garbage\n1 2\n")
	if len(got) != 2 || got[0] != recs[0] || got[1] != recs[1] {
		t.Fatalf("round trip = %+v", got)
	}
	if !slices.Equal(bad, []string{"garbage", "1 2"}) {
		t.Fatalf("bad lines = %q", bad)
	}
	// A write cut off before its first byte is told too, not taken as no VMMs.
	if got, bad := parsePidFile(""); len(got) != 0 || !slices.Equal(bad, []string{""}) {
		t.Fatalf("an empty file = %+v, bad %q", got, bad)
	}
}

// TestPidFileSpacedPath checks that a firecracker path holding spaces (or
// ending in " keep") round trips, so its VMMs are still found and reaped.
func TestPidFileSpacedPath(t *testing.T) {
	recs := []vmmRecord{
		{pid: 4242, start: 987654, exe: "/opt/my tools/firecracker"},
		{pid: 4243, start: 987700, exe: "/opt/odd/fc keep", keep: true},
		{pid: 4244, start: 987800, exe: "/opt/odd/fc keep"},
	}
	text := formatPidFile(recs)
	got, bad := parsePidFile(text)
	if len(bad) != 0 || len(got) != 3 || got[0] != recs[0] || got[1] != recs[1] || got[2] != recs[2] {
		t.Fatalf("round trip of %q = %+v", text, got)
	}
	// A line in another layout is told as bad, not misread.
	if got, bad := parsePidFile("4242 987654 /usr/local/bin/firecracker keep\n"); len(got) != 0 ||
		len(bad) != 1 {
		t.Fatalf("misread an old-layout line as %+v", got)
	}
}

// TestLookAtSlot is stale-VMM detection: only a pid that still runs the
// recorded executable from the recorded start time counts, or one that has
// lost its executable while exiting and still has a thread, which may hold
// the slot's TAPs. Each other entry is told with what was recorded and found.
func TestLookAtSlot(t *testing.T) {
	zombie := strings.Replace(statLine, ") S ", ") Z ", 1)
	h := newFakeHost()
	h.files = map[string]string{
		"/proc/4242/stat": statLine,
		"/proc/5000/stat": statLine, // pid reused: same stat, other exe
		"/proc/6000/stat": statLine, // started at another time than recorded
		"/proc/7100/stat": statLine, // exiting: its memory, and exe, gone
		"/proc/7200/stat": zombie,   // its leader exited, a thread left
		"/proc/7300/stat": zombie,   // exited, not yet collected
	}
	h.links = map[string]string{
		"/proc/4242/exe": "/usr/local/bin/firecracker (deleted)",
		"/proc/5000/exe": "/usr/bin/bash",
		"/proc/6000/exe": "/usr/local/bin/firecracker",
	}
	h.dirs = map[string][]string{
		"/proc/7100/task": {"7100"},
		"/proc/7200/task": {"7200", "7201"},
		"/proc/7300/task": {"7300"},
	}
	fc := "/usr/local/bin/firecracker"
	var recs []vmmRecord
	for _, pid := range []int{4242, 5000, 6000, 7000, 7100, 7200, 7300} {
		start := uint64(987654)
		if pid == 6000 {
			start = 1
		}
		recs = append(recs, vmmRecord{pid: pid, start: start, exe: fc})
	}
	h.files["/slot.pids"] = formatPidFile(recs) + "torn\n"
	look := lookAtSlot(h.readFile, matchesOver(h), "/slot.pids")
	var got []int
	for _, r := range look.live {
		got = append(got, r.pid)
	}
	if want := []int{4242, 7100, 7200}; !slices.Equal(got, want) {
		t.Fatalf("live = %v, want %v", got, want)
	}
	entry := "dropping the record of pid %d (recorded: started at tick %d, runs " + fc +
		"; found: %s)"
	if want := []string{
		`dropping a line of its pid file that records no VMM: "torn"`,
		fmt.Sprintf(entry, 5000, 987654, "a process started then that runs /usr/bin/bash"),
		fmt.Sprintf(entry, 6000, 1, "another process, started at tick 987654"),
		fmt.Sprintf(entry, 7000, 987654, "no process with that pid"),
		fmt.Sprintf(entry, 7300, 987654, "it has exited"),
	}; !slices.Equal(look.dropped, want) || len(look.unseen) != 0 {
		t.Fatalf("dropped %q, unseen %q; want dropped %q", look.dropped, look.unseen, want)
	}

	// What present cannot look at is an error, never a process gone.
	h.files["/proc/8000/stat"] = statLine
	denied := &deniedExe{fakeHost: h}
	if ok, _, err := present(denied, process{PID: 8000, Started: 987654,
		Executable: fc}); ok || err == nil {
		t.Fatalf("present over an unreadable exe = %v, %v; want an error", ok, err)
	}
	h.files["/slot.pids"] = formatPidFile([]vmmRecord{{pid: 8000, start: 987654, exe: fc}})
	look = lookAtSlot(h.readFile, matchesOver(denied), "/slot.pids")
	if len(look.live) != 0 || len(look.dropped) != 0 || len(look.unseen) != 1 ||
		!strings.Contains(look.unseen[0], "pid 8000") {
		t.Fatalf("look at an unreadable process = %+v; want it unseen", look)
	}
}

func matchesOver(h procFS) func(process) (bool, string, error) {
	return func(p process) (bool, string, error) { return present(h, p) }
}

// deniedExe is a fake host whose exe links cannot be read for permission.
type deniedExe struct{ *fakeHost }

func (deniedExe) readlink(string) (string, error) { return "", os.ErrPermission }
