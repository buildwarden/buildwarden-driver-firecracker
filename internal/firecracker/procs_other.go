//go:build !linux

package firecracker

import (
	"fmt"
	"runtime"
)

// hostProcesses is the process table of a system no firecracker build runs
// on: every lookup is an error, so a state file that names a process is
// never reported as reaped here.
var hostProcesses = processes{
	matches: func(process) (bool, string, error) { return false, "", errNoProcesses() },
	kill:    func(int) error { return errNoProcesses() },
}

func errNoProcesses() error {
	return fmt.Errorf("the firecracker driver looks up processes on Linux only, not on %s",
		runtime.GOOS)
}
