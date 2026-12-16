// Command warden-driver-firecracker is the firecracker driver
// (specs/driver-contract/v1.md in buildwarden/buildwarden): warden runs it to
// build in Firecracker microVMs on a Linux KVM host. warden finds it on PATH
// or beside itself, and it finds its boot assets and guest binaries beside
// itself.
package main

import (
	"github.com/buildwarden/buildwarden-driver-firecracker/internal/firecracker"
	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

func main() {
	// The layer stamp of a prepared image carries the driver's version.
	driver.WardenVersion = firecracker.Version
	drivercmd.Main(firecracker.Command())
}
