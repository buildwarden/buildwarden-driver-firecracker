//go:build !guestfiles

package guestfiles

import (
	"errors"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
)

// A build without the tag has none of the files, and says so with the fix.
func TestStubRefuses(t *testing.T) {
	files, err := Get()
	var fe *driver.FixableError
	if files != nil || !errors.As(err, &fe) || fe.Msg != Missing || fe.Fix != MissingFix {
		t.Errorf("Get() = %v, %#v", files, err)
	}
}
