package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	// No request inside the window writes at once — proven by the marker not
	// coming back after we removed it. (They are deferred, not dropped:
	// TestStageThrottleDefersToTheWindowEnd.)
	for i := 0; i < 20; i++ {
		req("echo.example.com", "abc1234", syscall.EROFS)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("throttle let a second request through inside %v (marker recreated)", stageRequestEvery)
	}
	_ = first
}

// Each loop gets its own budget: the fast converge loop asking must not
// silence the hourly one. stageRequester returns a fresh closure per call,
// so this is a property of the API shape rather than of the clock.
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

// fakeClock drives stageThrottle without sleeping: after only records the
// deferred write, and the test fires it when it chooses.
type fakeClock struct {
	t     time.Time
	fires []func()
	waits []time.Duration
}

func (c *fakeClock) throttle(writes *[]string) *stageThrottle {
	return &stageThrottle{every: 10 * time.Second, now: func() time.Time { return c.t },
		after: func(d time.Duration, f func()) { c.waits = append(c.waits, d); c.fires = append(c.fires, f) },
		write: func(host, ver string) { *writes = append(*writes, host+" "+ver) }}
}

// A request inside the window is deferred to the end of it, never dropped.
// Dropped, it waited for whatever happened to bump the serial next: on the
// flagship on 2026-10-06 a deploy 41 seconds after the previous one sat
// unstaged for 98 seconds (#231). The rest of the window's requests ride the
// one deferred write.
func TestStageThrottleDefersToTheWindowEnd(t *testing.T) {
	c := &fakeClock{t: time.Unix(1754640000, 0)}
	var writes []string
	th := c.throttle(&writes)

	th.request("a", "v1")
	c.t = c.t.Add(3 * time.Second)
	for i := 0; i < 5; i++ {
		th.request("b", "v2")
	}
	if len(writes) != 1 || len(c.fires) != 1 {
		t.Fatalf("writes %v, deferred %d, want one write now and one deferred", writes, len(c.fires))
	}
	if c.waits[0] != 7*time.Second {
		t.Errorf("deferred by %v, want the 7s left in the window", c.waits[0])
	}
	c.t = c.t.Add(7 * time.Second)
	c.fires[0]()
	if len(writes) != 2 || writes[1] != "b v2" {
		t.Fatalf("writes %v, want the deferred request written at the window end", writes)
	}
}

// A deferred write whose timer fires late still owns the window: a request
// arriving after the deadline but before the timer rides it rather than
// writing at once, so two writes are never closer than the window.
func TestStageThrottleLateTimerStillCoalesces(t *testing.T) {
	c := &fakeClock{t: time.Unix(1754640000, 0)}
	var writes []string
	th := c.throttle(&writes)

	th.request("a", "v1")
	c.t = c.t.Add(time.Second)
	th.request("b", "v2") // deferred to t+10s
	c.t = c.t.Add(30 * time.Second)
	th.request("c", "v3") // the timer is overdue and has not run
	if len(writes) != 1 || len(c.fires) != 1 {
		t.Fatalf("writes %v, deferred %d: a request beside an overdue timer wrote or scheduled again", writes, len(c.fires))
	}
	c.fires[0]()
	th.request("d", "v4") // just after the deferred write: deferred again
	if len(writes) != 2 || len(c.fires) != 2 {
		t.Fatalf("writes %v, deferred %d, want the late write then a new deferral", writes, len(c.fires))
	}
}

// A write in progress holds the throttle: the window is measured from when it
// finished, so a slow write to /data cannot let the next one land right
// beside it. A request made while it is under way may concern a pointer root
// has already read, so it is not folded into that write: it waits for it and
// gets the next window's.
func TestStageThrottleRequestDuringAWriteGetsTheNextWindow(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	now := time.Unix(1754640000, 0)
	var writes []string
	var waits []time.Duration
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	th := &stageThrottle{every: 10 * time.Second,
		now:   func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		after: func(d time.Duration, f func()) { mu.Lock(); waits = append(waits, d); mu.Unlock() },
		write: func(host, ver string) {
			mu.Lock()
			writes = append(writes, host+" "+ver) // the marker has changed
			mu.Unlock()
			started <- struct{}{}
			<-release
		}}

	done := make(chan struct{})
	go func() { th.request("a", "v1"); close(done) }()
	<-started
	mu.Lock()
	now = now.Add(20 * time.Second) // the write stalls past a whole window
	mu.Unlock()
	bDone := make(chan struct{})
	go func() { th.request("b", "v2"); close(bDone) }()
	select {
	case <-bDone:
		t.Fatal("a request during a write returned before the write finished; it rode a write that cannot answer it")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done
	<-bDone
	mu.Lock()
	defer mu.Unlock()
	if len(writes) != 1 || len(waits) != 1 || waits[0] != 10*time.Second {
		t.Fatalf("writes %v, deferred %v: want one write and b deferred a full window from its end", writes, waits)
	}
}
