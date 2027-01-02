//go:build guestfiles

package guestfiles

import _ "embed"

// The files make assets wrote here. With the tag and one of them absent, the
// build stops.
var (
	//go:embed warden-io
	wardenIO []byte
	//go:embed vmlinux
	kernel []byte
	//go:embed initramfs.cpio.gz
	initramfs []byte
	//go:embed link-channel
	stamp []byte
)

var embedded = &Files{WardenIO: wardenIO, Kernel: kernel, Initramfs: initramfs, Stamp: stamp}
