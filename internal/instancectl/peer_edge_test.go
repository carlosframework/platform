package instancectl

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeSystemd answers MainPID from a value the test moves, and counts the
// reads.
type fakeSystemd struct {
	pid   int
	err   error
	reads int
}

func (f *fakeSystemd) mainPID() (int, error) {
	f.reads++
	return f.pid, f.err
}

func newTestEdgePeer(sd *fakeSystemd, clock *time.Time) *edgePeer {
	return &edgePeer{carlosUID: 990, mainPID: sd.mainPID, now: func() time.Time { return *clock }}
}

// #433: root's cached main pid lags an agent restart. The new agent's
// first call is checked against a fresh read before it is refused, and
// accepted only when systemd names it; a fresh read that still names
// another pid refuses.
func TestEdgePeerRereadsAStaleMainPID(t *testing.T) {
	clock := time.Unix(1_700_000_000, 0)
	sd := &fakeSystemd{pid: 100}
	p := newTestEdgePeer(sd, &clock)
	if err := p.check(990, 100); err != nil {
		t.Fatalf("the edge's main pid refused: %v", err)
	}
	// The agent restarts inside the cache window: systemd now says 200.
	sd.pid = 200
	clock = clock.Add(300 * time.Millisecond)
	if err := p.check(990, 200); err != nil {
		t.Fatalf("the new main pid refused against a stale cache: %v", err)
	}
	// The refreshed answer is cached: the old pid is refused now.
	if err := p.check(990, 100); err == nil || !strings.Contains(err.Error(), "is not the edge's main pid 200") {
		t.Fatalf("the old main pid after the restart: %v", err)
	}

	// A peer systemd does not name is refused after the fresh read too.
	clock = clock.Add(2 * time.Second)
	sd.pid = 300
	if err := p.check(990, 300); err != nil {
		t.Fatalf("main pid 300: %v", err)
	}
	clock = clock.Add(300 * time.Millisecond)
	before := sd.reads
	if err := p.check(990, 301); err == nil || !strings.Contains(err.Error(), "peer pid 301 is not the edge's main pid 300") {
		t.Fatalf("a child of the edge: %v", err)
	}
	if sd.reads != before+1 {
		t.Fatalf("the mismatch made %d systemd reads, want one fresh read", sd.reads-before)
	}
}

// A cached failure (the edge had no MainPID during its restart) does not
// refuse the new main process either: systemd is asked again.
func TestEdgePeerRereadsACachedFailure(t *testing.T) {
	clock := time.Unix(1_700_000_000, 0)
	sd := &fakeSystemd{pid: 0}
	p := newTestEdgePeer(sd, &clock)
	if err := p.check(990, 200); err == nil {
		t.Fatal("a peer accepted while the edge has no MainPID")
	}
	sd.pid = 200
	clock = clock.Add(200 * time.Millisecond)
	if err := p.check(990, 200); err != nil {
		t.Fatalf("the new main pid refused against a cached failure: %v", err)
	}
	sd.err = errors.New("systemctl: timeout")
	clock = clock.Add(2 * time.Second)
	if err := p.check(990, 200); err == nil {
		t.Fatal("a peer accepted when systemd could not be read")
	}
}

// Forced reads are rate-limited: a peer that keeps connecting with a pid
// that is not the edge's does not exec systemctl on every connect.
func TestEdgePeerForcedReadsAreRateLimited(t *testing.T) {
	clock := time.Unix(1_700_000_000, 0)
	sd := &fakeSystemd{pid: 100}
	p := newTestEdgePeer(sd, &clock)
	if err := p.check(990, 100); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		clock = clock.Add(time.Millisecond)
		if err := p.check(990, 666); err == nil {
			t.Fatal("a stranger accepted")
		}
	}
	// 50 ms of a refused peer: the first mismatch forces a read, the rest
	// fall inside edgePIDForceEvery.
	if sd.reads != 2 {
		t.Fatalf("systemd reads = %d, want 2 (the first check and one forced read)", sd.reads)
	}
}

// The uid is checked first and never widened: a non-carlos peer is refused
// without asking systemd, even when its pid is the main pid.
func TestEdgePeerRefusesAnotherUID(t *testing.T) {
	clock := time.Unix(1_700_000_000, 0)
	sd := &fakeSystemd{pid: 100}
	p := newTestEdgePeer(sd, &clock)
	if err := p.check(0, 100); err == nil || !strings.Contains(err.Error(), "peer uid 0 is not carlos") {
		t.Fatalf("uid 0: %v", err)
	}
	if sd.reads != 0 {
		t.Fatalf("systemd asked %d times for a wrong uid", sd.reads)
	}
}
