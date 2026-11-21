package activator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// TestStatelessHoldWakeRebasesPreparation is #511 F11 at the activator: a
// hold's pinned wake carries the preparation its swap made on the row it
// read before the incumbent stopped. The wake's own re-read differs from it
// by the columns the release and the stop write (the build state, the next
// due time), and the wake goes on, on the row it read. A launch field that
// differs refuses it as before.
func TestStatelessHoldWakeRebasesPreparation(t *testing.T) {
	began := testRoute("shop.example.com")
	began.Account, began.App, began.Runtime, began.Channel, began.Version = "bab", "shop", registry.RuntimeRootfsV1, "edge", "v2"
	facts, err := RecordFactsOf(provision.Record{Account: began.Account, App: began.App, Host: began.Host, CreatedAt: time.Unix(1, 0)})
	if err != nil {
		t.Fatal(err)
	}
	id := release.StagedIdentity{Version: "v2"}
	prepare := func(now registry.Route) (*Service, *statelessPreparation) {
		t.Helper()
		a := &Service{Routes: startupRoutes{began.Host: began}}
		t.Cleanup(func() { waitBackground(t, a) })
		a.cfg.ReplicaRecord = func(context.Context, registry.Route) (RecordFacts, error) { return facts, nil }
		observed, err := a.statelessObservation(context.Background(), began, id, "canonical")
		if err != nil {
			t.Fatal(err)
		}
		observation, _ := observed.Value(replicaObservationKey{}).(replicaObservation)
		// The incumbent stops and the row moves on before the pinned wake.
		a.Routes = startupRoutes{now.Host: now}
		return a, &statelessPreparation{route: began, id: id, digest: "canonical", deployID: "deploy-v2", observation: observation}
	}

	t.Run("bookkeeping columns", func(t *testing.T) {
		now := began
		now.BuildState = `{"known":true,"state":{"last_executed":"v2"}}`
		now.NextDue = 1
		a, prepared := prepare(now)
		ctx, err := a.prepareStateless(carryStatelessPreparation(context.Background(), prepared), now, id, "canonical")
		if err != nil {
			t.Fatalf("pinned wake refused: %v", err)
		}
		if got, _ := ctx.Value(statelessRecordKey{}).(registry.Route); got != now {
			t.Fatalf("observed row %+v, want the wake's", got)
		}
		rebased, _ := ctx.Value(statelessPreparedKey{}).(*statelessPreparation)
		if rebased == nil || rebased.route != now || rebased.deployID != prepared.deployID || rebased.observation != prepared.observation {
			t.Fatalf("preparation %+v", rebased)
		}
		if prepared.route != began {
			t.Fatal("the swap's own preparation was changed")
		}
		// The wake's gate and the exec's row checks read the same row.
		if err := a.statelessCurrent(ctx, now); err != nil {
			t.Fatalf("gate: %v", err)
		}
	})

	// Refused: a launch field, or the row's lifetime, hold operation or
	// pointer build, differs between the swap's row and the wake's.
	for _, tc := range []struct {
		name string
		edit func(registry, wake *registry.Route)
	}{
		{"registry caps", func(r, w *registry.Route) { r.Caps, w.Caps = "net", "net" }},
		{"registry channel", func(r, w *registry.Route) { r.Channel, w.Channel = "stable", "stable" }},
		{"wake row caps", func(_, w *registry.Route) { w.Caps = "net" }},
		{"incarnation", func(r, w *registry.Route) { r.Incarnation, w.Incarnation = 2, 2 }},
		{"serving seq", func(r, w *registry.Route) { r.ServingSeq, w.ServingSeq = 7, 7 }},
		{"hold op", func(r, w *registry.Route) { r.HoldOp, w.HoldOp = "moving", "moving" }},
		{"pointer build", func(r, w *registry.Route) { r.Version, w.Version = "v3", "v3" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, wake := began, began
			now.BuildState, wake.BuildState = "moved", "moved"
			tc.edit(&now, &wake)
			a, prepared := prepare(now)
			_, err := a.prepareStateless(carryStatelessPreparation(context.Background(), prepared), wake, id, "canonical")
			if !errors.Is(err, errStatelessRowChanged) || !errors.Is(err, ErrFenced) {
				t.Fatalf("change admitted or misread: %v", err)
			}
			if strings.Contains(err.Error(), "fence") {
				t.Fatalf("a row change names a fence: %v", err)
			}
		})
	}
}

// refusingRecord is replicaReleaseStore whose revision refusals carry the
// record's attempt, as both adapters return it (host replicaCoordinatorStore
// and the console's /release 409).
type refusingRecord struct{ *replicaReleaseStore }

func (r refusingRecord) ReleaseState(ctx context.Context, id replicas.Identity, c replicas.ReleaseChange) (replicas.Deploy, error) {
	d, err := r.replicaReleaseStore.ReleaseState(ctx, id, c)
	if errors.Is(err, replicas.ErrFenced) && r.held.Err() == nil {
		return d, &replicas.ReleaseRefused{Err: err, Current: r.snapshot()}
	}
	return d, err
}

// TestReplicaReleaseStaleObservationAdopts is #511 F11's log and its gap: a
// box whose observation predates the record asks the writer for a step,
// and the writer refuses with the record's attempt. The box adopts it once,
// with no read of its own, and starts no release. A refusal it cannot
// adopt, a lost answer and a lost term each say that nothing started, and
// none is an unknown result.
func TestReplicaReleaseStaleObservationAdopts(t *testing.T) {
	stale := func(r *releaseRig, old *replicas.Deploy) {
		r.a.ObserveReplicaRelease = func(context.Context, registry.Route) (replicas.Identity, replicas.Build, *replicas.Deploy, error) {
			return replicas.Identity{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, Incarnation: "life"}, replicas.Build{Version: r.id.Version, Digest: "canonical-manifest"}, old, nil
		}
	}
	target := func(r *releaseRig) replicas.Build {
		return replicas.Build{Version: r.id.Version, Digest: "canonical-manifest"}
	}
	for _, tc := range []struct {
		name     string
		observed func(*releaseRig) *replicas.Deploy
	}{
		{"nil observation", func(*releaseRig) *replicas.Deploy { return nil }},
		{"pending observation", func(r *releaseRig) *replicas.Deploy {
			return &replicas.Deploy{ID: "deploy", Incarnation: "life", Term: "other", Target: target(r), Phase: "pending", Revision: 1}
		}},
		{"releasing observation", func(r *releaseRig) *replicas.Deploy {
			return &replicas.Deploy{ID: "deploy", Incarnation: "life", Term: "other", Target: target(r), Phase: "releasing", Revision: 2}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := replicaReleaseRig(t)
			r.a.Coordinator = refusingRecord{s}
			s.d = &replicas.Deploy{ID: "deploy", Incarnation: "life", Term: "term", Target: target(r), Phase: "released", Revision: 3}
			stale(r, tc.observed(r))
			if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); err != nil {
				t.Fatalf("stale observation of a passed release: %v", err)
			}
			if r.b.startCount() != 0 || s.snapshot().Phase != "released" || s.snapshot().Revision != 3 {
				t.Fatalf("starts=%d record=%+v", r.b.startCount(), s.snapshot())
			}
		})
	}
	t.Run("refused, nothing to adopt", func(t *testing.T) {
		r, s := replicaReleaseRig(t)
		r.a.Coordinator = refusingRecord{s}
		s.d = &replicas.Deploy{ID: "other", Incarnation: "life", Term: "term", Target: replicas.Build{Version: "v0", Digest: "d0"}, Phase: "released", Revision: 3}
		stale(r, nil)
		err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy")
		if !errors.Is(err, errReplicaRecordRefused) || errors.Is(err, ErrReplicaReleaseUnknown) || r.b.startCount() != 0 {
			t.Fatalf("refused begin: %v, starts=%d", err, r.b.startCount())
		}
	})
	t.Run("old console refusal", func(t *testing.T) {
		// A refusal with no record (a console before F11) stays unconfirmed.
		r, s := replicaReleaseRig(t)
		s.d = &replicas.Deploy{ID: "deploy", Incarnation: "life", Term: "term", Target: target(r), Phase: "released", Revision: 3}
		stale(r, nil)
		err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy")
		if !errors.Is(err, errReplicaStepUnconfirmed) || errors.Is(err, ErrReplicaReleaseUnknown) || r.b.startCount() != 0 {
			t.Fatalf("refusal without a record: %v", err)
		}
	})
	t.Run("lost begin reply", func(t *testing.T) {
		r, s := replicaReleaseRig(t)
		s.beginHook = func() error { return context.DeadlineExceeded }
		err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy")
		if !errors.Is(err, errReplicaStepUnconfirmed) || errors.Is(err, ErrReplicaReleaseUnknown) || r.b.startCount() != 0 {
			t.Fatalf("lost begin: %v", err)
		}
	})
	t.Run("term not held", func(t *testing.T) {
		c := NewCoordinatorClient("box", "boot", nil, nil)
		_, err := c.ReleaseState(context.Background(), replicas.Identity{Account: "bab", App: "shop", Host: "shop.example.com", Incarnation: "life"}, replicas.ReleaseChange{Op: "begin", ID: "deploy"})
		if !errors.Is(err, errReleaseTermNotHeld) || !errors.Is(err, replicas.ErrFenced) {
			t.Fatalf("precheck: %v", err)
		}
		r, _ := replicaReleaseRig(t)
		if _, got := r.a.refusedStep(context.Background(), r.rt, replicas.Identity{}, replicas.Build{}, "deploy", err); !errors.Is(got, errReplicaTermLost) {
			t.Fatalf("term lost reads as %v", got)
		}
	})
}

// TestReplicaStepRefusalNoBackoff is #511 F11's backoff: a release step
// that did not go through ran nothing, so it is no failure of the build,
// and an always-on instance's retry stays immediate.
func TestReplicaStepRefusalNoBackoff(t *testing.T) {
	rt := testRoute("shop.example.com")
	rt.Hibernate, rt.Runtime = false, registry.RuntimeRootfsV1
	now := time.Unix(1000, 0)
	for _, err := range []error{errReplicaRecordRefused, errReplicaTermLost, errReplicaStepUnconfirmed, errStatelessRowChanged} {
		if residentFailure(err) {
			t.Fatalf("%v counts as a resident failure", err)
		}
		a := &Service{now: func() time.Time { return now }}
		t.Cleanup(func() { waitBackground(t, a) })
		e := &actEntry{host: rt.Host, route: rt}
		a.mu.Lock()
		for i := 0; i < 3; i++ {
			a.noteResidentWakeLocked(e, err)
		}
		st := a.residents[rt.Host]
		a.mu.Unlock()
		if st == nil || st.failures != 0 || !st.retryAt.Equal(now) {
			t.Fatalf("%v: backoff %+v", err, st)
		}
	}
}

// failingStep is replicaReleaseStore whose answer to one release op is err,
// sent before the store sees the step (a lost term, a lost reply, an older
// console's bare refusal, an unreachable console).
type failingStep struct {
	*replicaReleaseStore
	op  string
	err error
}

func (f failingStep) ReleaseState(ctx context.Context, id replicas.Identity, c replicas.ReleaseChange) (replicas.Deploy, error) {
	if c.Op == f.op {
		return replicas.Deploy{}, f.err
	}
	return f.replicaReleaseStore.ReleaseState(ctx, id, c)
}

// TestReplicaReleaseStepFailuresSayWhatIsKnown is #511 F11 fix round 2:
// the close of a stale releasing observation, and the releasing write
// before the exec, say only what is known when they do not go through.
// None claims an unknown result, a stopped deploy, a serving build or a
// needed redeploy, and none grows a resident's backoff. An unreachable
// console is paced by the backoff as before.
func TestReplicaReleaseStepFailuresSayWhatIsKnown(t *testing.T) {
	rt := testRoute("shop.example.com")
	rt.Hibernate, rt.Runtime = false, registry.RuntimeRootfsV1
	now := time.Unix(1000, 0)
	failures := func(err error) int {
		a := &Service{now: func() time.Time { return now }}
		t.Cleanup(func() { waitBackground(t, a) })
		e := &actEntry{host: rt.Host, route: rt}
		a.mu.Lock()
		defer a.mu.Unlock()
		for i := 0; i < 3; i++ {
			a.noteResidentWakeLocked(e, err)
		}
		return a.residents[rt.Host].failures
	}
	releasing := func(r *releaseRig) *replicas.Deploy {
		return &replicas.Deploy{ID: "deploy", Incarnation: "life", Term: "other", Target: replicas.Build{Version: r.id.Version, Digest: "canonical-manifest"}, Phase: "releasing", Revision: 2}
	}
	for _, tc := range []struct {
		name     string
		op       string
		err      error
		observed func(*releaseRig) *replicas.Deploy
		want     error
		backoff  bool
	}{
		{"term lost on the close", "unknown", errReleaseTermNotHeld, releasing, errReplicaTermLost, false},
		{"lost close reply", "unknown", context.DeadlineExceeded, releasing, errReplicaStepUnconfirmed, false},
		{"older console refuses the close", "unknown", replicas.ErrFenced, releasing, errReplicaStepUnconfirmed, false},
		{"lost releasing reply", "releasing", context.DeadlineExceeded, nil, errReplicaStepUnconfirmed, false},
		{"console unreachable on the begin", "begin", replicas.ErrConsoleUnreachable, nil, replicas.ErrConsoleUnreachable, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := replicaReleaseRig(t)
			r.a.Coordinator = failingStep{s, tc.op, tc.err}
			if tc.observed != nil {
				old := tc.observed(r)
				s.d = old
				r.a.ObserveReplicaRelease = func(context.Context, registry.Route) (replicas.Identity, replicas.Build, *replicas.Deploy, error) {
					return replicas.Identity{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, Incarnation: "life"}, old.Target, old, nil
				}
			}
			err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy")
			if !errors.Is(err, tc.want) || errors.Is(err, ErrReplicaReleaseUnknown) || r.b.startCount() != 0 {
				t.Fatalf("%v, starts=%d", err, r.b.startCount())
			}
			for _, claim := range []string{"unknown", "deploy stopped", "keeps serving", "deploy again"} {
				if strings.Contains(err.Error(), claim) {
					t.Fatalf("%q claims %q", err, claim)
				}
			}
			if got := failures(err); (got != 0) != tc.backoff {
				t.Fatalf("%v: resident failures %d, backoff %v", err, got, tc.backoff)
			}
		})
	}
}

// lostReleasingReply is replicaReleaseStore whose releasing write commits
// and whose reply is then lost, once.
type lostReleasingReply struct {
	*replicaReleaseStore
	lost *bool
}

func (l lostReleasingReply) ReleaseState(ctx context.Context, id replicas.Identity, c replicas.ReleaseChange) (replicas.Deploy, error) {
	d, err := l.replicaReleaseStore.ReleaseState(ctx, id, c)
	if err == nil && c.Op == "releasing" && !*l.lost {
		*l.lost = true
		return replicas.Deploy{}, context.DeadlineExceeded
	}
	return d, err
}

// memoryMarks is the failure book's release marks, in memory.
func memoryMarks(a *Service) {
	var mu sync.Mutex
	marks := map[replicas.Identity]replicas.ReleaseMark{}
	a.MarkReplicaRelease = func(id replicas.Identity, m replicas.ReleaseMark) error {
		mu.Lock()
		defer mu.Unlock()
		marks[id] = m
		return nil
	}
	a.ReplicaReleaseMark = func(id replicas.Identity) (replicas.ReleaseMark, bool) {
		mu.Lock()
		defer mu.Unlock()
		m, ok := marks[id]
		return m, ok
	}
}

// TestReplicaReleaseNotStartedSaysSo is #511 F11 fix round 3, the
// reviewer's sequence: the releasing write commits, its reply is lost, the
// exec is refused, and the next wake closes the attempt. This box knows the
// command never started, so neither that close nor a later adoption of the
// closed attempt says the result is unknown, and neither grows a
// resident's backoff. The record still closes as unknown. When the command
// did start, the result stays unknown.
func TestReplicaReleaseNotStartedSaysSo(t *testing.T) {
	rt := testRoute("shop.example.com")
	rt.Hibernate, rt.Runtime = false, registry.RuntimeRootfsV1
	now := time.Unix(1000, 0)
	failures := func(err error) int {
		a := &Service{now: func() time.Time { return now }}
		t.Cleanup(func() { waitBackground(t, a) })
		e := &actEntry{host: rt.Host, route: rt}
		a.mu.Lock()
		defer a.mu.Unlock()
		for i := 0; i < 3; i++ {
			a.noteResidentWakeLocked(e, err)
		}
		return a.residents[rt.Host].failures
	}
	t.Run("releasing reply lost, never started", func(t *testing.T) {
		r, s := replicaReleaseRig(t)
		memoryMarks(r.a)
		lost := false
		r.a.Coordinator = lostReleasingReply{s, &lost}
		if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); !errors.Is(err, errReplicaStepUnconfirmed) {
			t.Fatalf("lost releasing reply: %v", err)
		}
		if r.b.startCount() != 0 || s.snapshot().Phase != "releasing" {
			t.Fatalf("starts=%d record=%+v", r.b.startCount(), s.snapshot())
		}
		// The next wake closes the attempt, then a later one adopts it.
		for _, want := range []error{errReplicaReleaseNotStarted, errReplicaReleaseNotStartedHeld} {
			err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy")
			if !errors.Is(err, want) || errors.Is(err, ErrReplicaReleaseUnknown) {
				t.Fatalf("got %v, want %v", err, want)
			}
			if strings.Contains(err.Error(), "unknown") || !strings.Contains(err.Error(), "did not start") {
				t.Fatalf("wording: %q", err)
			}
			if got := failures(err); got != 0 {
				t.Fatalf("%v: resident failures %d", err, got)
			}
			if r.b.startCount() != 0 || s.snapshot().Phase != "unknown" {
				t.Fatalf("starts=%d record=%+v", r.b.startCount(), s.snapshot())
			}
		}
	})
	t.Run("command started", func(t *testing.T) {
		r, s := replicaReleaseRig(t)
		memoryMarks(r.a)
		done := prepareReplica(r, "deploy")
		r.waitStarted(t)
		s.held.lose(replicas.ErrFenced)
		if err := replicaResult(t, done); !errors.Is(err, ErrReplicaReleaseUnknown) {
			t.Fatalf("lost lease after start: %v", err)
		}
		s.held = newOwnedLease(time.Now().Add(time.Hour), false)
		for i := 0; i < 2; i++ {
			err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy")
			if !errors.Is(err, ErrReplicaReleaseUnknown) || errors.Is(err, errReplicaReleaseNotStarted) {
				t.Fatalf("started command, wake %d: %v", i, err)
			}
		}
		if r.b.startCount() != 1 || s.snapshot().Phase != "unknown" {
			t.Fatalf("starts=%d record=%+v", r.b.startCount(), s.snapshot())
		}
	})
}
