// Package guestfiles holds the files the driver puts into its build VMs:
// warden-io, the kernel every build VM boots, and the direct-boot initramfs
// with its link-channel stamp, all for x86-64 Linux, the one guest. make
// assets writes them into this directory, untracked, and make build embeds
// them in the driver (build tag guestfiles). Nothing else in the driver finds
// them: no other place is looked in and nothing is built at run time.
package guestfiles

import "github.com/buildwarden/buildwarden/driver"

// Files are the guest files of one driver.
type Files struct {
	// WardenIO is warden-io, built from the kit pin.
	WardenIO []byte
	// Kernel is the pinned guest kernel, uncompressed as Firecracker boots it.
	Kernel []byte
	// Initramfs is the direct-boot base initramfs (launcher only), and Stamp
	// its link-channel stamp (driver.LauncherStamp).
	Initramfs, Stamp []byte
}

// What a driver built without its guest files says, in a build's refusal and
// in doctor's line.
const (
	Missing    = "this warden-driver-firecracker was built without its guest files"
	MissingFix = "build it with 'make build' in buildwarden-driver-firecracker, which " +
		"embeds them"
)

// Get returns the driver's guest files, or a fixable error from a driver
// built without them: it has all four or none.
func Get() (*Files, error) {
	if embedded == nil {
		return nil, driver.Fixable(MissingFix, "%s", Missing)
	}
	return embedded, nil
}
