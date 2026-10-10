//go:build linux

package instanceexec

import (
	"os"
	"testing"
)

func TestPlan11Rev3InitObserveHelper(t *testing.T) {
	if os.Getenv("CARLOS_REV3_OBSERVE_HELPER") != "1" {
		return
	}
	if err := runInit("/bin/sleep", []string{"sleep", "30"}, os.Environ(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}
