package firecracker

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/buildwarden/buildwarden/driver"
)

// A slot's pid file records the VMMs a build started on it, so a VMM that
// outlives its warden (SIGKILL, OOM) is found and killed before the slot is
// reused, and doctor and clean can report and reap it (Decision 8).

// vmmRecord is one VMM in a slot's pid file. start is its start time in clock
// ticks since boot (/proc/<pid>/stat field 22), which with exe tells the
// recorded process from a later one that reused its pid. keep marks a VMM
// left running by --keep-vms, which holds the slot until it exits.
type vmmRecord struct {
	pid   int
	start uint64
	exe   string
	keep  bool
}

// pidFilePath is slot s's pid file, beside the host locks.
func pidFilePath(s Slot) string {
	return filepath.Join(driver.LockDir(), s.LockName()+".pids")
}

// formatPidFile writes one "<pid> <start> keep|- <exe>" line per record. The
// exe is last and runs to the end of the line, so a path with spaces round
// trips; processRecord refuses one with a newline.
func formatPidFile(recs []vmmRecord) string {
	var b strings.Builder
	for _, r := range recs {
		flag := "-"
		if r.keep {
			flag = "keep"
		}
		fmt.Fprintf(&b, "%d %d %s %s\n", r.pid, r.start, flag, r.exe)
	}
	return b.String()
}

// parsePidFile reads a pid file. bad are the lines that record no VMM (a torn
// write leaves nothing to look at or kill); an empty file, which no build
// writes whole, is one such line.
func parsePidFile(s string) (recs []vmmRecord, bad []string) {
	for _, line := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		f := strings.SplitN(line, " ", 4)
		if len(f) < 4 || f[3] == "" || (f[2] != "keep" && f[2] != "-") {
			bad = append(bad, line)
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		start, err2 := strconv.ParseUint(f[1], 10, 64)
		if err1 != nil || err2 != nil || pid <= 1 {
			bad = append(bad, line)
			continue
		}
		recs = append(recs, vmmRecord{pid: pid, start: start, exe: f[3],
			keep: f[2] == "keep"})
	}
	return recs, bad
}

// procStartTime returns field 22 (starttime) of a /proc/<pid>/stat line. The
// command name (field 2) may hold spaces and parentheses, so fields are
// counted from the last ')'.
func procStartTime(stat string) (uint64, error) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, fmt.Errorf("malformed stat line")
	}
	f := strings.Fields(stat[i+1:])
	// f[0] is field 3 (state), so field 22 is f[19].
	if len(f) < 20 {
		return 0, fmt.Errorf("stat line has %d fields after the name", len(f))
	}
	return strconv.ParseUint(f[19], 10, 64)
}

// procFS is what is read of /proc to tell whether a recorded process is
// still there: realHost, or a test's fake.
type procFS interface {
	readFile(path string) ([]byte, error)
	readlink(path string) (string, error)
	readDir(path string) ([]string, error)
}

// deletedSuffix is what the kernel adds to /proc/<pid>/exe once the file is
// deleted, as an upgrade of firecracker does while a VMM runs.
const deletedSuffix = " (deleted)"

// process is the process r records.
func (r vmmRecord) process() process {
	return process{PID: r.pid, Started: r.start, Executable: r.exe}
}

// dropped says that r's entry goes from its slot's pid file, and why: what
// was recorded and what present found in its place. An entry dropped wrongly
// loses a VMM that still runs, and this line is then all that tells.
func (r vmmRecord) dropped(found string) string {
	return fmt.Sprintf("dropping the record of pid %d (recorded: started at tick %d, "+
		"runs %s; found: %s)", r.pid, r.start, r.exe, found)
}

// droppedLine is dropped for a line parsePidFile could not read.
func droppedLine(line string) string {
	return fmt.Sprintf("dropping a line of its pid file that records no VMM: %q", line)
}

// slotLook is what is found of the VMMs a slot's pid file records.
type slotLook struct {
	live []vmmRecord // still there (present)
	// unseen says what could not be looked at, a VMM or the pid file itself.
	// The pid file is then to be kept, and the user told unseenFix.
	unseen []string
	// dropped says which entries go when the pid file is removed.
	dropped []string
}

// lookAtSlot looks at each VMM the pid file at path records. A build records
// its VMMs, and everyone looks, with the slot's lock held, and a VMM is
// recorded only once it runs its own executable (startedRecord), so none is
// seen before that.
func lookAtSlot(readFile func(string) ([]byte, error),
	matches func(process) (bool, string, error), path string) slotLook {
	var l slotLook
	b, err := readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return l
	}
	if err != nil {
		l.unseen = append(l.unseen, fmt.Sprintf("its pid file cannot be read: %v", err))
		return l
	}
	recs, bad := parsePidFile(string(b))
	for _, line := range bad {
		l.dropped = append(l.dropped, droppedLine(line))
	}
	for _, r := range recs {
		ok, found, err := matches(r.process())
		switch {
		case err != nil:
			l.unseen = append(l.unseen, fmt.Sprintf(
				"the VMM recorded as pid %d (%s) cannot be looked at: %v",
				r.pid, r.exe, err))
		case ok:
			l.live = append(l.live, r)
		default:
			l.dropped = append(l.dropped, r.dropped(found))
		}
	}
	return l
}

// unseenFix is how a user frees a slot whose pid file, at path, is kept
// because the driver cannot look at what it records, which may never change.
func unseenFix(path string) string {
	return "stop the firecracker it left, if one runs (pgrep -a firecracker), then " +
		"remove " + path
}

// notUsed is the error of slot s, whose record at path has something, unseen,
// that cannot be looked at: no build takes the slot until the user frees it.
func notUsed(s Slot, unseen, path string) error {
	return driver.Fixable(unseenFix(path), "slot %d is not used: %s", s, unseen)
}

// present reports whether the process p records is still there: its pid
// exists with the recorded start time, and either runs the recorded
// executable or is exiting with a thread left. A process killed is not gone
// when its executable can no longer be read: the kernel drops a thread's
// memory, and with it /proc/<pid>/exe, before it closes the files the
// threads share, so a VMM in that state still holds its TAPs (a large
// guest's memory takes seconds to free). It is gone once it is a zombie
// with no other thread, which holds nothing. found says what is there when p
// is not. An error is a process present cannot look at.
func present(pfs procFS, p process) (ok bool, found string, err error) {
	const none = "no process with that pid"
	proc := "/proc/" + strconv.Itoa(p.PID)
	stat, err := pfs.readFile(proc + "/stat")
	if gone(err) {
		return false, none, nil
	}
	if err != nil {
		return false, "", err
	}
	start, err := procStartTime(string(stat))
	if err != nil {
		return false, "", fmt.Errorf("%s/stat: %w", proc, err)
	}
	if start != p.Started {
		return false, fmt.Sprintf("another process, started at tick %d", start), nil
	}
	exe, err := pfs.readlink(proc + "/exe")
	if err == nil {
		if strings.TrimSuffix(exe, deletedSuffix) != p.Executable {
			return false, "a process started then that runs " + exe, nil
		}
		return true, "", nil
	}
	if !gone(err) {
		return false, "", err
	}
	tasks, err := pfs.readDir(proc + "/task")
	if gone(err) {
		return false, none, nil
	}
	if err != nil {
		return false, "", err
	}
	for _, t := range tasks {
		if t != strconv.Itoa(p.PID) {
			return true, "", nil
		}
	}
	if procState(string(stat)) == "Z" {
		return false, "it has exited", nil
	}
	return true, "", nil
}

// procState is field 3 (state) of a /proc/<pid>/stat line, counted from the
// last ')' as procStartTime counts.
func procState(stat string) string {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return ""
	}
	f := strings.Fields(stat[i+1:])
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// gone is whether a /proc read failed because the process is gone.
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}
