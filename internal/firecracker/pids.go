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

// parsePidFile reads a pid file, skipping lines it cannot parse (a torn write
// leaves nothing to kill).
func parsePidFile(s string) []vmmRecord {
	var recs []vmmRecord
	for _, line := range strings.Split(s, "\n") {
		f := strings.SplitN(line, " ", 4)
		if len(f) < 4 || f[3] == "" || (f[2] != "keep" && f[2] != "-") {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		start, err2 := strconv.ParseUint(f[1], 10, 64)
		if err1 != nil || err2 != nil || pid <= 1 {
			continue
		}
		recs = append(recs, vmmRecord{pid: pid, start: start, exe: f[3],
			keep: f[2] == "keep"})
	}
	return recs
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

// liveVMMs returns the recorded VMMs still there (present).
func liveVMMs(recs []vmmRecord, proc procFS) []vmmRecord {
	var live []vmmRecord
	for _, r := range recs {
		p := process{PID: r.pid, Started: r.start, Executable: r.exe}
		if ok, _ := present(proc, p); ok {
			live = append(live, r)
		}
	}
	return live
}

// present reports whether the process p records is still there: its pid
// exists with the recorded start time, and either runs the recorded
// executable or is exiting with a thread left. A process killed is not gone
// when its executable can no longer be read: the kernel drops a thread's
// memory, and with it /proc/<pid>/exe, before it closes the files the
// threads share, so a VMM in that state still holds its TAPs (a large
// guest's memory takes seconds to free). It is gone once it is a zombie
// with no other thread, which holds nothing. An error is a process present
// cannot look at.
func present(pfs procFS, p process) (bool, error) {
	proc := "/proc/" + strconv.Itoa(p.PID)
	stat, err := pfs.readFile(proc + "/stat")
	if gone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	start, err := procStartTime(string(stat))
	if err != nil {
		return false, fmt.Errorf("%s/stat: %w", proc, err)
	}
	if start != p.Started {
		return false, nil
	}
	exe, err := pfs.readlink(proc + "/exe")
	if err == nil {
		return strings.TrimSuffix(exe, " (deleted)") == p.Executable, nil
	}
	if !gone(err) {
		return false, err
	}
	tasks, err := pfs.readDir(proc + "/task")
	if gone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, t := range tasks {
		if t != strconv.Itoa(p.PID) {
			return true, nil
		}
	}
	return procState(string(stat)) != "Z", nil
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
