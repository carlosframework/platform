//go:build !darwin

package launchd

import (
	"errors"
	"testing"
)

func TestLaunchdListenersUnsupported(t *testing.T) {
	lns, err := Listeners("Listeners")
	if !errors.Is(err, errors.ErrUnsupported) || lns != nil {
		t.Fatalf("Listeners = %v, %v, want nil, ErrUnsupported", lns, err)
	}
}
