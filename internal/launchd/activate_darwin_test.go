//go:build darwin

package launchd

import (
	"errors"
	"testing"
	"time"
)

// go test is not a launchd job, so there is no socket to take: Listeners
// says so at once, and does not wait on launchd.
func TestLaunchdListenersOutsideLaunchd(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		lns, err := Listeners("Listeners")
		for _, ln := range lns {
			ln.Close()
		}
		if err == nil {
			err = errors.New("no error")
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotManaged) && !errors.Is(err, ErrNoSocket) {
			t.Fatalf("Listeners outside launchd = %v, want ErrNotManaged (or ErrNoSocket)", err)
		}
		t.Logf("Listeners outside launchd: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Listeners outside launchd did not return")
	}
}
