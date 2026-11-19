package activator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
)

// A drain stop is the ordinary stop with the drain's reason: the marker
// goes out through finishStop, clean, and the release says so.
func TestDrainStopWritesTheMarker(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	hosts := s.a.DrainHosts()
	if len(hosts) != 1 || !hosts[0].Movable || hosts[0].Worker || hosts[0].Lifetime == "" || hosts[0].Gen <= 0 {
		t.Fatalf("drain hosts: %+v", hosts)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rel, err := s.a.DrainStop(ctx, s.rt.Host)
	if err != nil || !rel.HA || !rel.Marker || !rel.Clean {
		t.Fatalf("drain stop: %+v %v", rel, err)
	}
	if e.stopWhy != StopDrain {
		t.Fatalf("stop reason %q", e.stopWhy)
	}
	v := s.lockView(t)
	if v.Lock.Release == nil || !v.Lock.Release.Clean || v.Lock.Release.Lifetime != hosts[0].Lifetime || v.Lock.Generation != hosts[0].Gen {
		t.Fatalf("lock after a drain stop: %+v, want a clean marker at %d", v, hosts[0].Gen)
	}
	if held := s.a.DrainHeld(); len(held) != 0 {
		t.Fatalf("held after the stop: %v", held)
	}
	if q := s.a.DrainQuietNow(); !q.Zero() {
		t.Fatalf("not quiet: %+v", q)
	}
	if _, err := s.a.DrainStop(ctx, s.rt.Host); !errors.Is(err, ErrDrainStopGone) {
		t.Fatalf("a second stop: %v", err)
	}
}

// Finish fails while the marker succeeds: the marker is unclean, and the
// release reports it (the drain fails on it, R2.11).
func TestDrainStopFinishFailsMarkerUnclean(t *testing.T) {
	s, e, _, _, _ := shutdownFixture(t)
	r := e.rep.(*shutdownRep)
	inner := r.finish
	r.finish = func(ctx context.Context) (uint64, error) {
		txid, _ := inner(ctx)
		return txid, errors.New("final sync: the store refused")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rel, err := s.a.DrainStop(ctx, s.rt.Host)
	if err != nil || !rel.Marker || rel.Clean {
		t.Fatalf("drain stop: %+v %v, want an unclean marker", rel, err)
	}
	if v := s.lockView(t); v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("lock: %+v, want an unclean marker", v.Lock.Release)
	}
}

// A stop that is unproven stays pending, with the lease held and
// renewing: DrainStop answers ctx's error, writes nothing, and the box is
// not quiet. The activator keeps the stop.
func TestDrainStopUnprovenKeepsTheLease(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	// The stop this test leaves pending ends with the test: the unit goes,
	// and the stop's goroutine is finished before the rig is taken down.
	t.Cleanup(func() {
		s.unit.set(func(u *haUnit) { u.stuck = false; u.active, u.unitPop, u.slicePop = "inactive", false, false })
		select {
		case <-e.stopped:
		case <-time.After(knobJoinBound):
			t.Errorf("the pending stop did not finish within %s of the unit going", knobJoinBound)
		}
	})
	s.unit.set(func(u *haUnit) { u.stuck, u.slicePop = true, false })
	before := len(s.lockWriteLog())
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	rel, err := s.a.DrainStop(ctx, s.rt.Host)
	if !errors.Is(err, context.DeadlineExceeded) || rel.Marker {
		t.Fatalf("drain stop: %+v %v", rel, err)
	}
	if q := s.a.DrainQuietNow(); q.Stopping != 1 {
		t.Fatalf("quiet: %+v, want the pending stop counted", q)
	}
	for _, w := range s.lockWriteLog()[before:] {
		if isMarker(w) {
			t.Fatal("a marker over an unproven stop")
		}
	}
	if v := s.lockView(t); v.Lock.Release != nil || !v.HAOn() || e.rep.Err() != nil {
		t.Fatalf("the lease is not held: %+v %v", v, e.rep.Err())
	}
	if held := s.a.DrainHeld(); len(held) != 1 {
		t.Fatalf("held: %v", held)
	}
}

// A wake still restoring when the drain starts, here its acquire paused
// before the lock PUT: the box is not quiet until it resolves, and then
// the host is awake and movable.
func TestDrainQuietWaitsForAnAcquireBeforeItsPUT(t *testing.T) {
	s := haService(t, "shop.example.com")
	key := s.lockKey()
	paused, release := make(chan struct{}), make(chan struct{})
	var once bool
	s.fx.BeforeWrite(func(method, k string) {
		if k == key && method == "PUT" && !once {
			once = true
			close(paused)
			<-release
		}
	})
	woke := make(chan error, 1)
	goTracked(func() {
		_, err := s.wakeForTest(context.Background())
		woke <- err
	})
	<-paused
	if q := s.a.DrainQuietNow(); q.Waking != 1 || q.Zero() {
		t.Fatalf("quiet with an acquire on its PUT: %+v", q)
	}
	if h := s.a.DrainHosts(); len(h) != 0 {
		t.Fatalf("a waking host listed to move: %+v", h)
	}
	close(release)
	if err := <-woke; err != nil {
		t.Fatal(err)
	}
	waitFor(t, "quiet", func() bool { return s.a.DrainQuietNow().Zero() })
	if h := s.a.DrainHosts(); len(h) != 1 || !h[0].Movable {
		t.Fatalf("after the wake: %+v", h)
	}
}

// The take timeout's lock re-read names another box's unexpired lease, and
// nothing else.
func TestDrainTakeOwner(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	ctx := context.Background()
	if ref, _, ok := s.a.DrainTakeOwner(ctx, s.rt); ok {
		t.Fatalf("this box's own lease named %q", ref)
	}
	if _, err := s.a.DrainStop(ctx, s.rt.Host); err != nil {
		t.Fatal(err)
	}
	if ref, _, ok := s.a.DrainTakeOwner(ctx, s.rt); ok {
		t.Fatalf("a marker named %q", ref)
	}
	self := lease.CurrentSelf()
	p := s.peer(t)
	lease.SetSelf(hafresh.Self{Ref: "b", IID: "i-b", Account: self.Account, Region: self.Region})
	_, err := p.wakeForTest(ctx)
	lease.SetSelf(self)
	if err != nil {
		t.Fatal(err)
	}
	ref, gen, ok := s.a.DrainTakeOwner(ctx, s.rt)
	if !ok || ref != "b" || gen != s.lockView(t).Lock.Generation {
		t.Fatalf("owner %q %d %v, want b", ref, gen, ok)
	}
}

// The holds' statistics: the longest hold, holds that got today's answer,
// and requests refused at once.
func TestDrainHoldStats(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	s.a.ResetDrainHoldStats()
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	d := s.a.MoveState(s.rt, edge.MoveAsk{Forwardable: true})
	if d.Phase != edge.MoveHolding {
		t.Fatalf("decision %+v", d)
	}
	if r := s.a.MoveState(s.rt, edge.MoveAsk{Hop: true}); r.Phase != edge.MoveRefused {
		t.Fatalf("a non-replayable hop: %+v", r)
	}
	goTracked(func() {
		time.Sleep(50 * time.Millisecond)
		s.a.SetMoveLeft(s.rt.Host, "test")
	})
	if got := d.Wait(context.Background()); got.Phase != edge.MoveRefused {
		t.Fatalf("held: %+v", got)
	}
	st := s.a.DrainHoldStatsNow()
	if st.Todays != 1 || st.RefusedAtOnce != 1 || st.Longest < 40*time.Millisecond {
		t.Fatalf("stats %+v", st)
	}
	s.a.ResetDrainHoldStats()
	if st := s.a.DrainHoldStatsNow(); st != (DrainHoldStats{}) {
		t.Fatalf("after reset %+v", st)
	}
}

// The drain's release log (R2.11): a stop that was already running when
// the drain began (here an idle stop paused in Finish) finishes unclean
// while quiescence waits. The entry is gone, the box is quiet, and the
// log still holds the unclean outcome. Nothing is logged before Begin or
// after End.
func TestDrainReleaseLogKeepsAPausedStopsUncleanOutcome(t *testing.T) {
	s, e, _, _, _ := shutdownFixture(t)
	r := e.rep.(*shutdownRep)
	inner := r.finish
	entered, release := make(chan struct{}), make(chan struct{})
	r.finish = func(ctx context.Context) (uint64, error) {
		close(entered)
		<-release
		txid, _ := inner(ctx)
		return txid, errors.New("final sync: the store refused")
	}
	s.a.mu.Lock()
	s.a.beginStopLocked(e, StopIdle)
	s.a.mu.Unlock()
	<-entered
	s.a.BeginDrainReleases()
	if q := s.a.DrainQuietNow(); q.Stopping != 1 {
		t.Fatalf("quiet %+v, want the paused stop counted", q)
	}
	close(release)
	waitFor(t, "quiet", func() bool { return s.a.DrainQuietNow().Zero() && len(s.a.DrainHeld()) == 0 })
	got := s.a.DrainReleases()
	if len(got) != 1 || got[0].Host != s.rt.Host || !got[0].HA || !got[0].Marker || got[0].Clean {
		t.Fatalf("release log %+v, want one unclean marker", got)
	}
	s.a.EndDrainReleases()
	if got := s.a.DrainReleases(); len(got) != 0 {
		t.Fatalf("log after End: %+v", got)
	}
}

// snapshotSpyRep records which final sync the release asked for: Finish
// (any release) or FinishSnapshot (the drain's, F2).
type snapshotSpyRep struct {
	Rep
	haRep
	real    *lease.Replicator
	snapErr error
	calls   chan string
}

func (r *snapshotSpyRep) Finish(ctx context.Context) (uint64, error) {
	r.calls <- "finish"
	return r.haRep.Finish(ctx)
}

func (r *snapshotSpyRep) FinishSnapshot(ctx context.Context) (uint64, error, error) {
	r.calls <- "snapshot"
	txid, snapErr, err := r.real.FinishSnapshot(ctx)
	if r.snapErr != nil {
		snapErr = r.snapErr
	}
	return txid, snapErr, err
}

func spyOnRelease(t *testing.T, s *haSvc, e *actEntry, snapErr error) chan string {
	t.Helper()
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	real, ok := e.rep.(*lease.Replicator)
	if !ok {
		t.Fatalf("the entry's replica is a %T", e.rep)
	}
	calls := make(chan string, 4)
	e.rep = &snapshotSpyRep{Rep: real, haRep: real, real: real, snapErr: snapErr, calls: calls}
	return calls
}

func onlyCall(t *testing.T, calls chan string) string {
	t.Helper()
	var got []string
	for {
		select {
		case c := <-calls:
			got = append(got, c)
		default:
			if len(got) != 1 {
				t.Fatalf("the release's final syncs: %v, want one", got)
			}
			return got[0]
		}
	}
}

// The drain's release asks for the snapshot at the final position; an
// idle sleep's does not (region HA §25.4 step 3.3, §25.10).
func TestDrainStopReleasesWithASnapshot(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	calls := spyOnRelease(t, s, e, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rel, err := s.a.DrainStop(ctx, s.rt.Host)
	if err != nil || !rel.Marker || !rel.Clean {
		t.Fatalf("drain stop: %+v %v", rel, err)
	}
	if c := onlyCall(t, calls); c != "snapshot" {
		t.Fatalf("the drain's release called %s, want the snapshot", c)
	}
}

func TestIdleStopReleasesWithoutASnapshot(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	calls := spyOnRelease(t, s, e, nil)
	s.stopForTest(e)
	if c := onlyCall(t, calls); c != "finish" {
		t.Fatalf("an idle sleep's release called %s, want the plain final sync", c)
	}
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("lock after the sleep: %+v", v.Lock.Release)
	}
}

// A snapshot that fails is logged; the release is clean as before.
func TestDrainStopSnapshotFailureStaysClean(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	calls := spyOnRelease(t, s, e, errors.New("the store refused the snapshot"))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rel, err := s.a.DrainStop(ctx, s.rt.Host)
	if err != nil || !rel.Marker || !rel.Clean {
		t.Fatalf("drain stop: %+v %v, want a clean release", rel, err)
	}
	if c := onlyCall(t, calls); c != "snapshot" {
		t.Fatalf("the drain's release called %s", c)
	}
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("lock: %+v, want a clean marker", v.Lock.Release)
	}
}
