package activator

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/release"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

type replicaReleaseStore struct {
	mu        sync.Mutex
	d         *replicas.Deploy
	held      *ownedLease
	acquires  int
	lostReply bool
	beginHook func() error
	// assigned: the record has a replica assignment, for the writer's
	// per-box baseline (replicas.CarryBaselines).
	assigned bool
}

func (s *replicaReleaseStore) Acquire(context.Context, replicas.Identity) (replicas.Authority, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acquires++
	return s.held, nil
}
func (s *replicaReleaseStore) ReleaseState(_ context.Context, id replicas.Identity, c replicas.ReleaseChange) (replicas.Deploy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held.Err() != nil {
		return replicas.Deploy{}, replicas.ErrFenced
	}
	if c.Term == "" {
		c.Term = "term"
	}
	if s.d != nil && s.d.Phase == "released" && c.Op == "released" && s.d.ID == c.ID {
		return *s.d, nil
	}
	rev := uint64(0)
	if s.d != nil {
		rev = s.d.Revision
	}
	if s.d != nil && s.d.Phase == "pending" && c.Op == "begin" && s.d.ID == c.ID && s.d.Term == c.Term && s.d.Target == c.Target {
		return *s.d, nil
	}
	if c.Revision != rev {
		return replicas.Deploy{}, replicas.ErrFenced
	}
	phase := c.Op
	if phase == "begin" {
		phase = "pending"
	}
	d := replicas.Deploy{ID: c.ID, Target: c.Target, Incarnation: id.Incarnation, Term: c.Term, Phase: phase, Revision: rev + 1}
	// LastGood and Previous as the real writer keeps them
	// (provision.SetRecordReplicaRelease).
	if s.d != nil && s.d.ID == c.ID {
		d.LastGood, d.Previous, d.Baselines, d.BaselineSet = s.d.LastGood, s.d.Previous, s.d.Clone().Baselines, s.d.BaselineSet
	} else {
		d.LastGood = replicas.CarryLastGood(s.d, id.Incarnation)
		d.Previous, d.Baselines = replicas.CarryBaselines(s.d, id.Incarnation, s.assigned)
		d.BaselineSet = true
	}
	if phase == "released" {
		d.LastGood = d.Target
	}
	s.d = &d
	if c.Op == "begin" && s.beginHook != nil {
		hook := s.beginHook
		s.beginHook = nil
		if err := hook(); err != nil {
			return replicas.Deploy{}, err
		}
	}
	if c.Op == "released" && s.lostReply {
		s.lostReply = false
		return replicas.Deploy{}, context.DeadlineExceeded
	}
	return d, nil
}
func (s *replicaReleaseStore) snapshot() *replicas.Deploy {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.d == nil {
		return nil
	}
	d := *s.d
	return &d
}
func replicaReleaseRig(t *testing.T) (*releaseRig, *replicaReleaseStore) {
	t.Helper()
	r := newReleaseRig(t)
	s := &replicaReleaseStore{held: newOwnedLease(time.Now().Add(time.Hour), false)}
	r.a.Coordinator = s
	r.a.ObserveReplicaRelease = func(context.Context, registry.Route) (replicas.Identity, replicas.Build, *replicas.Deploy, error) {
		return replicas.Identity{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, Incarnation: "life"}, replicas.Build{Version: r.id.Version, Digest: "canonical-manifest"}, s.snapshot(), nil
	}
	return r, s
}
func prepareReplica(r *releaseRig, id string) <-chan error {
	ch := make(chan error, 1)
	goTracked(func() { ch <- r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, id) })
	return ch
}
func replicaResult(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("release did not stop")
		return nil
	}
}
func TestReplicaReleaseUnknownStopsDeploy(t *testing.T) {
	r, s := replicaReleaseRig(t)
	r.b.onStart = func() {
		if d := s.snapshot(); d == nil || d.Phase != "releasing" {
			t.Error("releasing was not persisted before exec")
		}
	}
	done := prepareReplica(r, "deploy-1")
	r.waitStarted(t)
	s.held.lose(replicas.ErrFenced)
	if err := replicaResult(t, done); !errors.Is(err, ErrReplicaReleaseUnknown) {
		t.Fatalf("loss: %v", err)
	}
	if len(r.b.unit.stopTimes()) == 0 {
		t.Fatal("lost command was not stopped")
	}
	if r.e.route.Version != "v1" {
		t.Fatal("unknown authorized target")
	}
	s.held = newOwnedLease(time.Now().Add(time.Hour), false)
	for i := 0; i < 3; i++ {
		if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy-1"); !errors.Is(err, ErrReplicaReleaseUnknown) {
			t.Fatalf("retry: %v", err)
		}
	}
	restarted := newReleaseRig(t)
	restarted.a.Coordinator = s
	restarted.a.ObserveReplicaRelease = r.a.ObserveReplicaRelease
	if err := restarted.a.PrepareStatelessRelease(context.Background(), restarted.rt, restarted.id, "deploy-1"); !errors.Is(err, ErrReplicaReleaseUnknown) || restarted.b.startCount() != 0 {
		t.Fatal("restart reran unknown deploy")
	}
	if s.snapshot().Phase != "unknown" || r.b.startCount() != 1 {
		t.Fatal("dead term reran")
	}
	r.b.unit = newReleaseUnit()
	r.b.started = make(chan struct{})
	r.b.unit.done("1", "0", "success")
	// R9: a fresh ID alone never replaces the durable attempt; the explicit
	// retry is the console's durable RetryOf on the record.
	if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy-2"); !errors.Is(err, ErrReplicaReleaseUnknown) || r.b.startCount() != 1 {
		t.Fatalf("fresh ID without a retry request: %v", err)
	}
	s.mu.Lock()
	s.d.RetryOf = s.d.ID
	s.mu.Unlock()
	if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy-2"); err != nil {
		t.Fatal(err)
	}
	if r.b.startCount() != 2 || s.snapshot().Phase != "released" {
		t.Fatal("explicit deploy did not run")
	}
}
func frozenReplicaContext(r *releaseRig, s *replicaReleaseStore) context.Context {
	return WithReplicaReleaseObservation(context.Background(), RecordFacts{
		LifetimeEntry: provision.LifetimeEntry{ID: "life"},
		Identity:      replicas.Identity{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, Incarnation: "life"},
		ReplicaDeploy: s.snapshot(),
	}, replicas.Build{Version: r.id.Version, Digest: "canonical-manifest"}, true)
}

func TestReplicaReleaseLostSuccessReply(t *testing.T) {
	r, s := replicaReleaseRig(t)
	r.a.ObserveReplicaRelease = ObservedReplicaRelease
	ctx := frozenReplicaContext(r, s)
	s.lostReply = true
	r.b.unit.done("1", "0", "success")
	if err := r.a.PrepareStatelessRelease(ctx, r.rt, r.id, "deploy"); err != nil {
		t.Fatal(err)
	}
	acquired := s.acquires
	r.a.Coordinator = nil
	if err := r.a.PrepareStatelessRelease(frozenReplicaContext(r, s), r.rt, r.id, "deploy"); err != nil {
		t.Fatal(err)
	}
	if r.b.startCount() != 1 || s.acquires != acquired {
		t.Fatal("durable success reacquired or reran")
	}
}

func TestReplicaReleaseBeginRetry(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "lost-reply", true: "cancel-before-exec"}[cancelled], func(t *testing.T) {
			r, s := replicaReleaseRig(t)
			r.a.ObserveReplicaRelease = ObservedReplicaRelease
			ctx, cancel := context.WithCancel(frozenReplicaContext(r, s))
			defer cancel()
			s.beginHook = func() error {
				if cancelled {
					cancel()
					return nil
				}
				return context.DeadlineExceeded
			}
			if err := r.a.PrepareStatelessRelease(ctx, r.rt, r.id, "deploy"); err == nil || r.b.startCount() != 0 || s.snapshot().Phase != "pending" {
				t.Fatalf("begin interruption: %v, %+v", err, s.snapshot())
			}
			r.b.unit.done("1", "0", "success")
			// Even the original frozen observation (revision zero) can replay begin.
			retry := frozenReplicaContext(r, s)
			if !cancelled {
				retry = frozenReplicaContext(r, &replicaReleaseStore{})
			}
			if err := r.a.PrepareStatelessRelease(retry, r.rt, r.id, "deploy"); err != nil || r.b.startCount() != 1 || s.snapshot().Phase != "released" {
				t.Fatalf("retry: %v, %+v", err, s.snapshot())
			}
		})
	}
}

func TestReplicaReleaseProofBeforeSuccess(t *testing.T) {
	r, s := replicaReleaseRig(t)
	r.b.unit.settle = func(int) error { return ErrStillRunning }
	r.b.unit.done("1", "0", "success")
	if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); !errors.Is(err, ErrReplicaReleaseUnknown) {
		t.Fatalf("unproven: %v", err)
	}
	if s.snapshot().Phase == "released" || !r.a.releaseOpen(r.rt.Host) {
		t.Fatal("unproven command authorized target or dropped obligation")
	}
	if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "next"); err == nil || r.b.startCount() != 1 {
		t.Fatal("fresh deploy crossed obligation")
	}
	r.b.unit.settle = nil
	if err := r.a.settleRelease(r.record()); err != nil {
		t.Fatal(err)
	}
}

func replicaTermExecution(t *testing.T) (int, int) {
	t.Helper()
	r, _ := replicaReleaseRig(t)
	web, worker := &fakeProc{}, &fakeProc{}
	r.e.proc = web
	r.e.rootfsWorkers = map[string]*rootfsWorker{"jobs": {name: "jobs", proc: worker}}
	var clockMu sync.Mutex
	now := time.Now()
	clock := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	var leaseMu sync.Mutex
	var lease *replicas.Coordinator
	exchange := func(_ context.Context, _ replicas.Identity, c replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		leaseMu.Lock()
		defer leaseMu.Unlock()
		next, err := replicas.ChangeCoordinator(lease, c, clock())
		if err != nil {
			return replicas.CoordinatorReply{}, err
		}
		lease = &next
		return replicas.CoordinatorReply{Lease: next, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}
	var d *replicas.Deploy
	identity := replicas.Identity{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, Incarnation: "life"}
	target := replicas.Build{Version: r.id.Version, Digest: "canonical"}
	publish := func(_ context.Context, _ replicas.Identity, c replicas.ReleaseChange) (replicas.Deploy, error) {
		leaseMu.Lock()
		defer leaseMu.Unlock()
		if err := replicas.CheckAuthority(lease, c.Term, "box", "boot", clock()); err != nil {
			return replicas.Deploy{}, err
		}
		phase := c.Op
		if phase == "begin" {
			phase = "pending"
		}
		next := replicas.Deploy{ID: c.ID, Target: c.Target, Incarnation: identity.Incarnation, Term: c.Term, Phase: phase, Revision: c.Revision + 1}
		d = &next
		return next, nil
	}
	a := NewCoordinatorClient("box", "boot", exchange, publish)
	a.now = clock
	b := NewCoordinatorClient("box", "boot", exchange, publish)
	b.now = clock
	r.a.Coordinator = a
	r.a.ObserveReplicaRelease = func(context.Context, registry.Route) (replicas.Identity, replicas.Build, *replicas.Deploy, error) {
		return identity, target, d, nil
	}
	r.b.unit.done("1", "0", "success")
	r.b.unit.settle = func(int) error {
		oldTerm := d.Term
		clockMu.Lock()
		now = now.Add(replicas.CoordinatorTTL + time.Second)
		clockMu.Unlock()
		if _, err := b.Acquire(context.Background(), identity); err != nil {
			t.Fatal(err)
		}
		_, lateSuccessErr := a.ReleaseState(context.Background(), identity, replicas.ReleaseChange{Op: "released", Term: oldTerm, ID: "deploy", Target: target})
		_, lateRenewErr := exchange(context.Background(), identity, replicas.CoordinatorChange{Op: "renew", Term: oldTerm, Box: "box", BootID: "boot"})
		if lateSuccessErr == nil || lateRenewErr == nil {
			t.Error("expired term remained authoritative during execution")
		}
		return nil
	}
	if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); !errors.Is(err, ErrReplicaReleaseUnknown) {
		t.Fatalf("late execution success: %v", err)
	}
	if d.Phase == "released" || len(r.b.unit.stopTimes()) == 0 {
		t.Fatal("late success published or release not stopped")
	}
	web.mu.Lock()
	webStops := web.stopAttempts
	web.mu.Unlock()
	worker.mu.Lock()
	workerStops := worker.stopAttempts
	worker.mu.Unlock()
	return webStops, workerStops
}

func TestReplicaReleaseCommandlessAndGoodBuild(t *testing.T) {
	for _, commandless := range []bool{true, false} {
		t.Run(map[bool]string{true: "commandless", false: "good-build-is-not-evidence"}[commandless], func(t *testing.T) {
			r, s := replicaReleaseRig(t)
			r.rt.GoodVersion, r.rt.GoodDigest = r.id.Version, r.id.Digest
			if commandless {
				delete(r.b.procs, "release")
			} else {
				r.b.unit.done("1", "0", "success")
			}
			if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); err != nil {
				t.Fatal(err)
			}
			want := 1
			if commandless {
				want = 0
			}
			if r.b.startCount() != want || s.snapshot().Phase != "released" {
				t.Fatal("incorrect command admission")
			}
		})
	}
}

func TestReplicaReleaseBinaryCommandless(t *testing.T) {
	r, s := replicaReleaseRig(t)
	r.rt.Runtime = ""
	r.id = stagedID(t, t.TempDir(), "v2")
	r.b.procsErr = errors.New("binary must not read rootfs processes")
	if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); err != nil {
		t.Fatal(err)
	}
	if r.b.startCount() != 0 || s.snapshot().Phase != "released" {
		t.Fatal("binary release was not commandless")
	}
}

func TestReplicaReleaseFailureAndObservation(t *testing.T) {
	t.Run("failed", func(t *testing.T) {
		r, s := replicaReleaseRig(t)
		r.b.unit.done("1", "7", "exit-code")
		var failed *ReleaseError
		if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); !errors.As(err, &failed) {
			t.Fatalf("failed exit: %v", err)
		}
		if s.snapshot().Phase != "failed" {
			t.Fatal("failed exit did not persist")
		}
		if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); err == nil || r.b.startCount() != 1 {
			t.Fatal("failed ID reran")
		}
	})
	t.Run("missing", func(t *testing.T) {
		r, s := replicaReleaseRig(t)
		r.a.ObserveReplicaRelease = nil
		if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); err == nil || s.acquires != 0 || r.b.startCount() != 0 {
			t.Fatal("missing observation ran")
		}
	})
	t.Run("deadline-during-proof", func(t *testing.T) {
		r, s := replicaReleaseRig(t)
		r.b.unit.done("1", "0", "success")
		r.b.unit.settle = func(int) error { s.held.setUntil(time.Now().Add(-time.Second)); return nil }
		if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); !errors.Is(err, ErrReplicaReleaseUnknown) {
			t.Fatalf("late proof: %v", err)
		}
		if s.snapshot().Phase == "released" {
			t.Fatal("expired proof published")
		}
	})
}

func TestReplicaReleaseRenewalExtendsCommand(t *testing.T) {
	shrinkRelease(t, 10*time.Millisecond, 5*time.Millisecond)
	r, s := replicaReleaseRig(t)
	first := time.Now().Add(time.Second)
	s.held.setUntil(first)
	done := prepareReplica(r, "deploy")
	r.waitStarted(t)
	s.held.setUntil(time.Now().Add(time.Hour))
	// Keep the command running past the initial safety deadline.
	timer := time.NewTimer(time.Until(first) + 40*time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-done:
		t.Fatalf("renewed command ended at initial bound: %v", err)
	case <-timer.C:
	}
	if len(r.b.unit.stopTimes()) != 0 {
		t.Fatal("renewal stopped command")
	}
	s.held.lose(replicas.ErrFenced)
	if err := replicaResult(t, done); !errors.Is(err, ErrReplicaReleaseUnknown) {
		t.Fatalf("loss: %v", err)
	}
	if len(r.b.unit.stopTimes()) == 0 {
		t.Fatal("loss did not stop command")
	}
}

func TestReplicaReleasePendingRetake(t *testing.T) {
	r, s := replicaReleaseRig(t)
	s.d = &replicas.Deploy{ID: "deploy", Incarnation: "life", Target: replicas.Build{Version: r.id.Version, Digest: "canonical-manifest"}, Phase: "pending", Term: "dead-term", Revision: 1}
	r.b.unit.done("1", "0", "success")
	if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); err != nil {
		t.Fatal(err)
	}
	if s.snapshot().Phase != "released" || r.b.startCount() != 1 {
		t.Fatal("pending not resumed")
	}
}

func TestReplicaReleasePreExecRefusalRemainsPendingAcrossRestart(t *testing.T) {
	for _, refusal := range []string{"shutdown", "fence"} {
		t.Run(refusal, func(t *testing.T) {
			r, s := replicaReleaseRig(t)
			s.beginHook = func() error {
				r.a.mu.Lock()
				defer r.a.mu.Unlock()
				switch refusal {
				case "shutdown":
					r.a.shuttingDown = true
				case "fence":
					r.a.fences = map[string]uint64{r.rt.Host: 1}
				}
				return nil
			}
			if err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); err == nil || r.b.startCount() != 0 || s.snapshot().Phase != "pending" {
				t.Fatalf("pre-exec refusal: %v, starts=%d deploy=%+v", err, r.b.startCount(), s.snapshot())
			}
			restarted := newReleaseRig(t)
			restarted.a.Coordinator = s
			restarted.a.ObserveReplicaRelease = r.a.ObserveReplicaRelease
			restarted.b.unit.done("1", "0", "success")
			for range 2 {
				if err := restarted.a.PrepareStatelessRelease(context.Background(), restarted.rt, restarted.id, "deploy"); err != nil {
					t.Fatal(err)
				}
			}
			if restarted.b.startCount() != 1 || s.snapshot().ID != "deploy" || s.snapshot().Phase != "released" {
				t.Fatalf("retry: starts=%d deploy=%+v", restarted.b.startCount(), s.snapshot())
			}
		})
	}
}

func TestReplicaReleaseMissingBinaryRemainsPending(t *testing.T) {
	r, s := replicaReleaseRig(t)
	r.rt.Runtime = ""
	r.id = stagedID(t, t.TempDir(), "v2")
	body, err := os.ReadFile(r.id.StagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(r.id.StagedPath); err != nil {
		t.Fatal(err)
	}
	err = r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy")
	if err == nil || s.snapshot().Phase != "pending" {
		t.Fatalf("missing: %v %+v", err, s.snapshot())
	}
	if err := os.WriteFile(r.id.StagedPath, body, 0755); err != nil {
		t.Fatal(err)
	}
	restarted := newReleaseRig(t)
	restarted.a.Coordinator = s
	restarted.a.ObserveReplicaRelease = r.a.ObserveReplicaRelease
	if err := restarted.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy"); err != nil || s.snapshot().Phase != "released" {
		t.Fatalf("restaged retry: %v %+v", err, s.snapshot())
	}
}

func TestReplicaReleaseDigestMismatchIsTerminal(t *testing.T) {
	r, s := replicaReleaseRig(t)
	r.rt.Runtime = ""
	r.id = stagedID(t, t.TempDir(), "v2")
	if err := os.WriteFile(r.id.StagedPath, []byte("changed"), 0755); err != nil {
		t.Fatal(err)
	}
	err := r.a.PrepareStatelessRelease(context.Background(), r.rt, r.id, "deploy")
	if !errors.Is(err, release.ErrStagedCopyChanged) || !errors.Is(err, release.ErrStagedDigestMismatch) || s.snapshot().Phase != "failed" {
		t.Fatalf("digest mismatch: %v %+v", err, s.snapshot())
	}
}
