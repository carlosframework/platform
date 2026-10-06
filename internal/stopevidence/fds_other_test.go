//go:build !linux

package stopevidence

import (
	"errors"
	"testing"
)

func TestFDHoldersUnsupported(t *testing.T) {
	if got, err := FDHolders("/proc", []string{"/data/a.db"}); got != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatal(got, err)
	}
}
