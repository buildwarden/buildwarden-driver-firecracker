package firecracker

import "golang.org/x/sys/unix"

// physicalMemoryMiB is this host's memory, in mebibytes.
func physicalMemoryMiB() (int, error) {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0, err
	}
	return int(uint64(info.Totalram) * uint64(info.Unit) >> 20), nil
}
