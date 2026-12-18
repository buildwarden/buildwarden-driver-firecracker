//go:build linux

package firecracker

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// hostProcesses is Linux's process table, read from /proc.
var hostProcesses = processes{matches: processMatches, kill: killPID}

// processMatches reports whether a live process has p's ID, start time and
// executable. A process that is gone, or exited and not yet collected (a
// zombie, which runs nothing), does not match.
func processMatches(p process) (bool, error) {
	proc := "/proc/" + strconv.Itoa(p.PID)
	stat, err := os.ReadFile(proc + "/stat")
	if gone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	start, err := procStartTime(string(stat))
	if err != nil {
		return false, err
	}
	if start != p.Started || procState(string(stat)) == "Z" {
		return false, nil
	}
	exe, err := os.Readlink(proc + "/exe")
	if gone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return strings.TrimSuffix(exe, " (deleted)") == p.Executable, nil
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

func killPID(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil &&
		!errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
