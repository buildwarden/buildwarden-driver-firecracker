//go:build linux

package firecracker

import (
	"errors"
	"syscall"
)

// hostProcesses is Linux's process table, read from /proc.
var hostProcesses = processes{matches: processMatches, kill: killPID}

// processMatches reports whether the process p records is still there
// (present): running its executable, or killed and not done exiting.
func processMatches(p process) (bool, string, error) {
	return present(realHost{}, p)
}

func killPID(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil &&
		!errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
