//go:build !linux

package firecracker

import (
	"fmt"
	"runtime"
)

// physicalMemoryMiB is for the hosts the driver runs builds on, which are
// Linux (hostSupported).
func physicalMemoryMiB() (int, error) {
	return 0, fmt.Errorf("the firecracker driver does not read it on %s", runtime.GOOS)
}
