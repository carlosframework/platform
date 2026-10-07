//go:build !linux

package hostexec

import (
	"errors"
	"testing"
)

func TestSystemClockRefusesUnsupportedPlatform(t *testing.T) {
	if _, _, err := (SystemClock{}).Now(); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := BootID(); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}
