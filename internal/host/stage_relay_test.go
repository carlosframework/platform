package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The relay exists because the agent's adopt loops run inside
// carlos-edge.service (ProtectSystem=strict, no /opt write): they resolve a
// promotion in seconds and can stage none of it, while the only process that
// can runs hourly. These tests pin the two halves that make the relay safe —
// it fires, and it does not fire too often.

func TestStageRequesterWritesMarker(t *testing.T) {
	dd := t.TempDir()
	req := stageRequester(dd)
	req("echo.example.com", "abc1234", syscall.EROFS)

	b, err := os.ReadFile(filepath.Join(dd, stageRequestMarker))
	if err != nil {
		t.Fatalf("marker not written: %v", err)
	}
	// A timestamp, like requestRootSync's: systemd watches the path, not the
	// bytes, but an operator reading /data should see when the last request
	// went out.
	if _, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b))); err != nil {
		t.Errorf("marker content %q is not an RFC3339 timestamp: %v", b, err)
	}
}

// The throttle is the whole reason this is safe to wire into a loop that ticks
// every 2-3 seconds. Without it a blocked stage — which repeats every tick,
// unlike a config etag moving — would ask systemd to start a root pass ~30
// times a minute, each one re-blocking behind the last.
func TestStageRequesterThrottles(t *testing.T) {
	dd := t.TempDir()
	req := stageRequester(dd)
	marker := filepath.Join(dd, stageRequestMarker)

	req("echo.example.com", "abc1234", syscall.EROFS)
	first, err := os.Stat(marker)
	if err != nil {
		t.Fatalf("first request wrote nothing: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	// Every subsequent request inside the window must be dropped — proven by
	// the marker not coming back after we removed it.
	for i := 0; i < 20; i++ {
		req("echo.example.com", "abc1234", syscall.EROFS)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("throttle let a second request through inside %v (marker recreated)", stageRequestEvery)
	}
	_ = first
}

// Each loop gets its own budget: the fast converge loop asking must not
// silence the hourly one. stageRequester returns a fresh closure per call, so this is a
// property of the API shape rather than of the clock.
func TestStageRequesterBudgetIsPerRequester(t *testing.T) {
	dd := t.TempDir()
	marker := filepath.Join(dd, stageRequestMarker)

	stageRequester(dd)("a.example.com", "v1", syscall.EROFS)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	stageRequester(dd)("b.example.com", "v1", syscall.EROFS)
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("a second requester was throttled by the first's clock: %v", err)
	}
}
