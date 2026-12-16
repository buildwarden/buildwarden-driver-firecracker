//go:build !linux

package firecracker

import (
	"bytes"
	"testing"
)

// TestReapNamesProcessOffLinux checks that off Linux a state file that names
// a process is exit 1, never a success reap could not check.
func TestReapNamesProcessOffLinux(t *testing.T) {
	isolateCache(t)
	stateFile, _ := deadBuild(t, process{PID: 4242, Started: 1, Executable: "/x"}, nil)
	if _, err := reapBuild(hostProcesses, &bytes.Buffer{}, reapID, stateFile); err == nil {
		t.Fatal("a state file naming a process was reaped off Linux")
	}
}
