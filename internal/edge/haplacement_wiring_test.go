package edge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

type placementAcquire struct {
	*activator.Service
	mu             sync.Mutex
	bucket, prefix string
	held           *lease.Held
	acquires       int
	notes          []edge.ForwardResult
	noteHosts      []string
}

func (a *placementAcquire) NoteForward(host string, res edge.ForwardResult) {
	a.Service.NoteForward(host, res)
	a.mu.Lock()
	a.notes = append(a.notes, res)
	a.noteHosts = append(a.noteHosts, host)
	a.mu.Unlock()
}

// Keep process launch at the fixture's existing HTTP app. A local dispatch
// must first take the real HA lease against the conditional-write fixture.
func (a *placementAcquire) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, next http.Handler) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held == nil {
		a.acquires++
		h, err := lease.AcquireHA(r.Context(), a.bucket, a.prefix, "eu-west-1", hafresh.Marker{}, hafresh.Proofs{LocalEligible: func() bool { return true }})
		if err != nil {
			http.Error(w, err.Error(), 503)
			return true
		}
		a.held = h
	}
	return false
}

func TestFrontPlacementPausedPeerUsesSurvivor(t *testing.T) {
	testFrontPlacementPausedPeer(t, false, false)
}

func TestFrontPlacementCachedHolderKeepsBackoff(t *testing.T) {
	testFrontPlacementPausedPeer(t, true, false)
}

func TestFrontPlacementCachedHolderStillHeld(t *testing.T) {
	testFrontPlacementPausedPeer(t, true, true)
}

func testFrontPlacementPausedPeer(t *testing.T, previousHolder, stillHeld bool) {
	fx := locktest.NewLockFixture(t)
	self := hafresh.Self{Ref: "annie", IID: "i-a", Account: "111122223333", Region: "eu-west-1"}
	previous := lease.CurrentSelf()
	lease.SetSelf(self)
	t.Cleanup(func() { lease.SetSelf(previous) })
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	prefix := activator.HibernatePrefix("", edge.HAForwardHost)
	lockGets := func() int {
		n := 0
		for _, request := range fx.Requests() {
			if request == "GET "+prefix+"/lock.json" {
				n++
			}
		}
		return n
	}
	body, err := hafresh.MarkerBody(145, hafresh.Marker{V: 1, Box: "betty", IID: "i-b", Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock(prefix, body)
	cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour, Self: func() hafresh.Self { return self }}
	a := &placementAcquire{Service: activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil), bucket: fx.Bucket, prefix: prefix}
	t.Cleanup(func() {
		a.Service.Shutdown(context.Background())
		if a.held != nil {
			if err := a.held.Release(context.Background()); err != nil {
				t.Error(err)
			}
		}
	})
	x := edge.NewHAForwardScene(t, a)
	x.EnablePlacement(t)
	if previousHolder {
		held, err := json.Marshal(hafresh.Lock{Generation: 145, ExpiresAt: time.Now().Add(time.Minute), Owner: hafresh.OwnerFor(hafresh.Self{Ref: "betty", IID: "i-b"}, 7, true)})
		if err != nil {
			t.Fatal(err)
		}
		fx.PutLock(prefix, held)
		if status, _, _, err := x.Get("/"); err != nil || status != 200 {
			t.Fatalf("previous holder: %d %v", status, err)
		}
		if !stillHeld {
			fx.PutLock(prefix, body)
		}
		x.HolderDown(false)
		a.notes = nil
		a.noteHosts = nil
	}
	x.PausePeer(t)
	type answer struct {
		status      int
		retry, body string
		err         error
	}
	answers := make([]answer, 4)
	var wg sync.WaitGroup
	start := time.Now()
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i].status, answers[i].retry, answers[i].body, answers[i].err = x.Get("/")
		}()
	}
	wg.Wait()
	for i, got := range answers {
		if got.err != nil || got.status != 503 || got.retry != "10" {
			t.Fatalf("initial request %d: %+v", i, got)
		}
	}
	if elapsed := time.Since(start); elapsed < 1900*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("failure bound: %v", elapsed)
	}
	if a.acquires != 0 {
		t.Fatalf("first requests acquired locally: %d", a.acquires)
	}
	t.Logf("forward outcomes: %+v", a.notes)
	if len(a.notes) != len(answers) || lockGets() != 1 {
		t.Fatalf("initial burst: %d outcomes, %d lock reads", len(a.notes), lockGets())
	}
	wantKind := edge.Placement
	if previousHolder {
		wantKind = edge.Holder
	}
	for _, note := range a.notes {
		if note.Kind != wantKind || note.Outcome != edge.ForwardUnreachable || note.Ref != edge.HAForwardHolder || note.PeerGen == 0 {
			t.Fatalf("forward result: %+v, want unreachable kind %d", note, wantKind)
		}
	}
	dials := x.Dials()
	failed := time.Now()
	for i := range 4 {
		status, retry, body, err := x.Get("/")
		if stillHeld {
			if err != nil || status != 503 || retry != "10" || body != unreachableBody {
				t.Fatalf("cached holder request %d: %d %q %q %v", i, status, retry, body, err)
			}
			continue
		}
		if err != nil || status != 200 || body != "annie|"+edge.HAForwardHost+"|/" {
			t.Fatalf("survivor request %d: %d Retry-After=%q body=%q err=%v; dials=%d (was %d), acquires=%d", i, status, retry, body, err, x.Dials(), dials, a.acquires)
		}
	}
	wantAcquires := 1
	if stillHeld {
		wantAcquires = 0
	}
	if time.Since(failed) >= 10*time.Second || x.Dials() != dials || a.acquires != wantAcquires {
		t.Fatalf("survivor took %v, dials %d -> %d, acquires %d", time.Since(failed), dials, x.Dials(), a.acquires)
	}
	wantReads := 1 + wantAcquires
	if previousHolder {
		wantReads++ // N-HA15: one shared re-read in the suspect window.
	}
	if lockGets() != wantReads {
		t.Fatalf("lock reads: %d, want %d including %d acquires", lockGets(), wantReads, wantAcquires)
	}
	if stillHeld {
		return
	}
	view, err := lease.ReadLock(t.Context(), fx.Bucket, prefix, "eu-west-1")
	owner, ok := hafresh.ParseOwner(view.Lock.Owner)
	if err != nil || !ok || !owner.HA || owner.Ref != self.Ref || view.Lock.Generation != 146 {
		t.Fatalf("survivor lock: %+v %v", view, err)
	}
}

func TestPlacementCanceledDialRealWiring(t *testing.T) {
	for _, mode := range []string{"connect", "tls", "healthy", "queued"} {
		t.Run(mode, func(t *testing.T) {
			t.Cleanup(lease.ProcessStateForTest())
			fx := locktest.NewLockFixture(t)
			self := hafresh.Self{Ref: "annie", IID: "i-a", Account: "111122223333", Region: "eu-west-1"}
			lease.SetSelf(self)
			if err := lease.SetObligationDir(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			prefix := activator.HibernatePrefix("", edge.HAForwardHost)
			body, err := hafresh.MarkerBody(145, hafresh.Marker{V: 1, Box: "betty", IID: "i-b", Clean: true})
			if err != nil {
				t.Fatal(err)
			}
			fx.PutLock(prefix, body)
			cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour, Self: func() hafresh.Self { return self }}
			a := &placementAcquire{Service: activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil), bucket: fx.Bucket, prefix: prefix}
			t.Cleanup(func() {
				a.Service.Shutdown(context.Background())
				if a.held != nil {
					_ = a.held.Release(context.Background())
				}
			})
			x := edge.NewHAForwardScene(t, a)
			x.EnablePlacement(t)
			var queuedDone, firstDialDone <-chan struct{}
			if mode == "queued" {
				queuedDone, firstDialDone = x.ShortenSecondDialWait(t)
			}
			started, resume := x.HoldDial(t, mode)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); x.GetContext(ctx, "/") }()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("dial never started")
			}
			if mode == "queued" {
				status, retry, _, err := x.Get("/queued")
				if err != nil || status != 503 || retry != "10" {
					t.Fatalf("queued response: %d %q %v", status, retry, err)
				}
				select {
				case <-queuedDone:
				case <-time.After(time.Second):
					t.Fatal("queued dial did not finish")
				}
				if x.Dials() != 1 {
					t.Fatalf("waiter dialled: %d connects", x.Dials())
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("visitor did not return")
			}
			waitNote := func(outcome edge.ForwardOutcome) bool {
				deadline := time.Now().Add(time.Second)
				for time.Now().Before(deadline) {
					a.mu.Lock()
					found := false
					for _, note := range a.notes {
						if note.Outcome == outcome {
							found = true
						}
					}
					a.mu.Unlock()
					if found {
						return true
					}
					time.Sleep(time.Millisecond)
				}
				return false
			}
			if !waitNote(edge.ForwardCanceled) {
				t.Fatal("missing canceled request outcome")
			}
			resume()
			if mode == "queued" {
				select {
				case <-firstDialDone:
				case <-time.After(3 * time.Second):
					t.Fatal("detached first dial did not finish")
				}
			}
			failed := mode == "connect" || mode == "tls"
			if failed && !waitNote(edge.ForwardUnreachable) {
				t.Fatal("detached dial failure never reached NoteForward")
			}
			if !failed && waitNote(edge.ForwardUnreachable) {
				t.Fatal("cancel or queue timeout marked peer unreachable")
			}
			if mode == "queued" {
				if next := x.PlacementDecision(t); next.Ref != edge.HAForwardHolder {
					t.Fatal("queue timeout excluded peer", next)
				}
				return
			}
			status, _, got, err := x.Get("/")
			want := "betty|" + edge.HAForwardHost + "|/"
			if failed {
				want = "annie|" + edge.HAForwardHost + "|/"
			}
			if err != nil || status != 200 || got != want {
				t.Fatalf("next request: %d %q %v, want %q", status, got, err, want)
			}
			if failed && (x.Dials() != 1 || a.acquires != 1) {
				t.Fatalf("dead peer redialled: dials=%d acquires=%d", x.Dials(), a.acquires)
			}
			if !failed && a.acquires != 0 {
				t.Fatal("healthy peer excluded")
			}
		})
	}
}

func TestForwardTLSFailureIsHostLocalRealWiring(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour, Self: func() hafresh.Self { return hafresh.Self{Ref: "annie", IID: "i-a"} }}
	a := &placementAcquire{Service: activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil)}
	t.Cleanup(func() { a.Service.Shutdown(context.Background()) })
	// A is a true holder; its own failure must not change B's placement peer.
	held, err := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(time.Minute), Owner: hafresh.OwnerFor(hafresh.Self{Ref: "betty", IID: "i-b"}, 7, true)})
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock(activator.HibernatePrefix("", edge.HAForwardOtherHost), held)
	marker, err := hafresh.MarkerBody(145, hafresh.Marker{V: 1, Box: "betty", IID: "i-b", Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock(activator.HibernatePrefix("", edge.HAForwardHost), marker)
	x := edge.NewHAForwardScene(t, a)
	x.EnablePlacement(t, edge.HAForwardOtherHost)
	started, resume := x.HoldBadHostHandshake(t)
	type answer struct {
		status int
		body   string
		err    error
	}
	get := func(host, path string) <-chan answer {
		done := make(chan answer, 1)
		go func() {
			status, _, body, err := x.GetHostContext(t.Context(), host, path)
			done <- answer{status, body, err}
		}()
		return done
	}
	first := get(edge.HAForwardOtherHost, "/a")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("A handshake did not start")
	}
	start := time.Now()
	concurrent := get(edge.HAForwardHost, "/b-concurrent")
	var b answer
	select {
	case b = <-concurrent:
	case <-time.After(time.Second):
		t.Error("B waited behind A's TLS handshake")
		resume()
		b = <-concurrent
	}
	resume()
	if bad := <-first; bad.err != nil || bad.status != 503 {
		t.Fatalf("A: %+v, want bad certificate failure", bad)
	}
	if b.err != nil || b.status != 200 || b.body != "betty|"+edge.HAForwardHost+"|/b-concurrent" {
		t.Errorf("concurrent B: %+v", b)
	}
	if next := x.PlacementDecision(t); next.Ref != edge.HAForwardHolder || next.Kind != edge.Placement {
		t.Fatalf("B's peer marked suspect: %+v", next)
	}
	x.CloseIdleForwards()
	before := x.Dials()
	following := <-get(edge.HAForwardHost, "/b-following")
	if following.err != nil || following.status != 200 || following.body != "betty|"+edge.HAForwardHost+"|/b-following" {
		t.Errorf("following B: %+v", following)
	}
	if time.Since(start) >= 2*time.Second || x.Dials() != before+1 {
		t.Fatalf("following B did not make a new connection inside 2s: elapsed=%v dials=%d -> %d", time.Since(start), before, x.Dials())
	}
	if next := x.PlacementDecision(t); next.Ref != edge.HAForwardHolder {
		t.Fatalf("following B's peer marked suspect: %+v", next)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for i, note := range a.notes {
		if a.noteHosts[i] != edge.HAForwardHost {
			continue
		}
		n++
		if note.Kind != edge.Placement || note.Outcome != edge.ForwardDone || note.Status != 200 {
			t.Errorf("B note: %+v", note)
		}
	}
	if n != 2 {
		t.Fatalf("B notes = %d, want 2", n)
	}
}

// TestForwardNameRefusalLeavesSiblingServingRealWiring: the holder refuses
// one host's name in the TLS handshake. That request gets its 503; a request
// that follows for another host on the same holder is forwarded to it, and
// the holder stays a placement peer. Only the refused host is suspect.
func TestForwardNameRefusalLeavesSiblingServingRealWiring(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour, Self: func() hafresh.Self { return hafresh.Self{Ref: "annie", IID: "i-a"} }}
	a := &placementAcquire{Service: activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil)}
	t.Cleanup(func() { a.Service.Shutdown(context.Background()) })
	held, err := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(time.Minute), Owner: hafresh.OwnerFor(hafresh.Self{Ref: "betty", IID: "i-b"}, 7, true)})
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock(activator.HibernatePrefix("", edge.HAForwardOtherHost), held)
	marker, err := hafresh.MarkerBody(145, hafresh.Marker{V: 1, Box: "betty", IID: "i-b", Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock(activator.HibernatePrefix("", edge.HAForwardHost), marker)
	x := edge.NewHAForwardScene(t, a)
	x.EnablePlacement(t, edge.HAForwardOtherHost)
	x.RefuseOtherHostHandshake(t)

	status, retry, _, err := x.GetHostContext(t.Context(), edge.HAForwardOtherHost, "/refused")
	if err != nil || status != 503 || retry != "10" {
		t.Fatalf("refused name: %d Retry-After %q %v, want 503 + 10", status, retry, err)
	}
	if next := x.PlacementDecision(t); next.Ref != edge.HAForwardHolder || next.Kind != edge.Placement {
		t.Fatalf("the holder is no longer a placement peer: %+v", next)
	}
	status, _, body, err := x.GetHostContext(t.Context(), edge.HAForwardHost, "/sibling")
	if err != nil || status != 200 || body != "betty|"+edge.HAForwardHost+"|/sibling" {
		t.Fatalf("sibling after a refused name: %d %q %v, want betty's 200", status, body, err)
	}
	// The refused host alone is suspect: its lock, read again, still names
	// the holder, so its next request is answered here without a dial.
	before := x.Dials()
	status, _, _, err = x.GetHostContext(t.Context(), edge.HAForwardOtherHost, "/again")
	if err != nil || status != 503 || x.Dials() != before {
		t.Fatalf("refused name again: %d %v dials %d -> %d, want 503 with no dial", status, err, before, x.Dials())
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.acquires != 0 {
		t.Fatalf("annie acquired %d leases, want 0", a.acquires)
	}
}
