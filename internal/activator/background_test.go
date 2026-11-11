package activator

import (
	"testing"
	"time"
)

// waitBackground waits until a has no background work in flight
// (Service.background): no wake goroutine, failed-wake reaper or command
// settle attempt. Each can write the generations file after its caller
// has its answer: a wake records its outcome after it closes e.ready, a
// failed wake's reaper writes after Shutdown saw its obligation gone, and
// a release whose stop was not proven settles later, its proof writing
// the file (releaseProven) after the stop returned. A rig calls this from
// a cleanup registered after its t.TempDir calls, so it runs before they
// are removed; without it RemoveAll raced the write (#897: "TempDir
// RemoveAll cleanup: directory not empty").
func waitBackground(t *testing.T, a *Service) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for a.background.Load() > 0 {
		if time.Now().After(deadline) {
			t.Errorf("%d background tasks still in flight after 10s", a.background.Load())
			return
		}
		time.Sleep(time.Millisecond)
	}
}
