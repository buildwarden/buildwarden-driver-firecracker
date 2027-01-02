//go:build !guestfiles

package guestfiles

// embedded is nil in a build without the guestfiles tag: go vet, lint and the
// tests need no guest file, and such a driver refuses every build.
var embedded *Files
