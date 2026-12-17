package edge

import (
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestNudgeMissCoalescesAndIsNilSafe(t *testing.T) {
	var none *homeMap
	none.nudgeMiss() // no map: nothing to do, no panic
	m := newHomeMap(release.NewDirStore(t.TempDir()), "box-a")
	m.nudgeMiss()
	m.nudgeMiss() // coalesced, never blocks
	select {
	case <-m.miss:
	default:
		t.Fatal("no wake after a miss")
	}
	select {
	case <-m.miss:
		t.Fatal("two wakes queued for a burst")
	default:
	}
}

func TestMissPollDue(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	if !missPollDue(time.Time{}, t0) {
		t.Fatal("no poll yet: a miss must poll")
	}
	if missPollDue(t0, t0.Add(homeMapMissEvery-time.Millisecond)) {
		t.Fatal("a miss polled again inside homeMapMissEvery")
	}
	if !missPollDue(t0, t0.Add(homeMapMissEvery)) {
		t.Fatal("a miss did not poll at homeMapMissEvery")
	}
}

// A miss's early look learns a host a box just published, reading only the
// change index and control/edges, never the mesh keys (#1582).
func TestMissPollLearnsANewHost(t *testing.T) {
	t.Parallel()
	s := newChangeIndexStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m, _ := armedHomeMap(t, s, "annie")
	homePoll(t, m)

	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"},"new.test":{"role":"home"}}}`)
	s.reset()
	m.missPoll()
	if _, _, ok := m.Home("new.test"); !ok {
		t.Fatal("the early look did not learn the new host")
	}
	if n := s.count("Get", meshKeyKey); n != 0 {
		t.Fatalf("the early look read the mesh key %d time(s); that is the 30s poll's", n)
	}
	// The snapshot it published carries the reader's stamp, as a refresh's
	// does, so a group reader does not read it as stale.
	m.mu.RLock()
	checked := m.snap.readerCheckedAt
	m.mu.RUnlock()
	if checked.IsZero() {
		t.Fatal("the early look published a snapshot without the reader's stamp")
	}
}

// When control/edges has not moved, the early look reads nothing under it:
// a miss for a host that does not exist costs one index read.
func TestMissPollUnchangedReadsNoEdges(t *testing.T) {
	t.Parallel()
	s := newChangeIndexStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m, _ := armedHomeMap(t, s, "annie")
	homePoll(t, m)
	s.reset()
	m.missPoll()
	if n := edgesReads(s); n != 0 {
		t.Fatalf("control/edges did not move, yet the early look made %d read(s) under it", n)
	}
}

// Without an armed change watch every look would be a full walk, so a miss
// reads nothing at all.
func TestMissPollUnarmedReadsNothing(t *testing.T) {
	t.Parallel()
	s := newChangeIndexStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m := newHomeMap(s, "annie")
	m.watch = func() *release.ChangeWatch { return nil }
	s.reset()
	m.missPoll()
	if n := edgesReads(s); n != 0 {
		t.Fatalf("an unarmed early look made %d read(s) under control/edges", n)
	}
}

// The run loop takes the wake: a miss leads to the early look, long before
// the 30s tick.
func TestHomeMapRunLooksOnAMiss(t *testing.T) {
	t.Parallel()
	s := newChangeIndexStore(t)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"}}}`)
	m, _ := armedHomeMap(t, s, "annie")
	homePoll(t, m)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"b.test":{"role":"home"},"new.test":{"role":"home"}}}`)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { m.run(stop); close(done) }()
	defer func() { close(stop); <-done }()
	m.nudgeMiss()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, ok := m.Home("new.test"); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a miss did not lead to an early look")
		}
		runtime.Gosched()
	}
}

// The pending page is what wakes it.
func TestPendingHostNudgesTheHomeMap(t *testing.T) {
	m := newHomeMap(release.NewDirStore(t.TempDir()), "box-a")
	e := &Edge{}
	e.homes.Store(m)
	e.pendingHost(httptest.NewRecorder(), httptest.NewRequest("GET", "https://new.patrix.site/", nil), "new.patrix.site")
	select {
	case <-m.miss:
	default:
		t.Fatal("the pending page did not wake the home map")
	}
}
