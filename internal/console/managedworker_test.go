package console

import (
	"context"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/release"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func managedWorkerFixture(t *testing.T) (*Server, *compute.Fake, managedBox, time.Time) {
	t.Helper()
	s, _ := managedPreparationFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	r := managedReq("shop", "abc")
	r.Boxes = 1
	op, bs, _, err := s.reserveManagedFleet(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.prepareManagedFleet(context.Background(), op, bs); err != nil {
		t.Fatal(err)
	}
	b := workerBox(t, s)
	return s, s.cfg.ManagedCompute.(*compute.Fake), b, b.CreatedAt.Add(time.Second)
}
func workerBox(t *testing.T, s *Server) managedBox {
	t.Helper()
	_, bs, err := s.store.ManagedFleet(context.Background(), "abc", "shop")
	if err != nil || len(bs) == 0 {
		t.Fatalf("boxes: %v %v", bs, err)
	}
	return bs[0]
}
func workerAdvance(t *testing.T, s *Server, b managedBox, edit func(*managedBox)) managedBox {
	t.Helper()
	next := b
	edit(&next)
	if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
		t.Fatalf("advance: %v %v", ok, err)
	}
	return workerBox(t, s)
}
func workerStep(t *testing.T, s *Server, now time.Time) managedBox {
	t.Helper()
	if err := s.stepManagedBox(context.Background(), workerBox(t, s), now); err != nil {
		t.Fatal(err)
	}
	return workerBox(t, s)
}
func TestManagedRestartAfterLaunchBeforeCloudID(t *testing.T) {
	s, p, b, now := managedWorkerFixture(t)
	p.LoseLaunchResponse = true
	b = workerStep(t, s, now)
	if b.State != "launching" || b.CloudID != "" {
		t.Fatalf("lost response: %+v", b)
	}
	s = restartManagedWorker(t, s)
	b = workerStep(t, s, now.Add(10*time.Second))
	if b.CloudID == "" || p.Calls()["Launch"] != 1 || p.Calls()["Find"] != 1 {
		t.Fatalf("recovery: %+v %v", b, p.Calls())
	}
}
func TestManagedRestartBeforeDispatch(t *testing.T) {
	s, p, b, now := managedWorkerFixture(t)
	b = workerAdvance(t, s, b, func(b *managedBox) {
		b.State = "launching"
		b.LaunchStartedAt = now
		b.EnrolExpires = now.Add(30 * time.Minute)
		b.Boot = managedExpectedBoot(s, "v0.34.0", managedTestSeed)
	})
	want, err := s.managedLaunchRequest(b)
	if err != nil {
		t.Fatal(err)
	}
	s = restartManagedWorker(t, s)
	got, err := s.managedLaunchRequest(workerBox(t, s))
	if err != nil || !reflect.DeepEqual(want, got) {
		t.Fatal("request changed", err)
	}
	b = workerStep(t, s, now.Add(time.Second))
	if b.CloudID == "" || p.Calls()["Launch"] != 1 || p.Calls()["Find"] != 1 {
		t.Fatalf("restart: %+v %v", b, p.Calls())
	}
}
func TestManagedAmbiguousLaunch(t *testing.T) {
	s, p, _, now := managedWorkerFixture(t)
	p.FailLaunch = errors.New("secret network detail")
	workerStep(t, s, now)
	p.FailLaunch = nil
	b := workerStep(t, s, now.Add(10*time.Second))
	if b.CloudID == "" || p.Calls()["Find"] != 1 || p.Calls()["Launch"] != 2 || b.LastError == "secret network detail" {
		t.Fatalf("retry: %+v %v", b, p.Calls())
	}
}
func TestManagedFrozenLaunchRetryAcrossConfigChange(t *testing.T) {
	s, p, _, now := managedWorkerFixture(t)
	p.FailLaunch = errors.New("network")
	b := workerStep(t, s, now)
	want, err := s.managedLaunchRequest(b)
	if err != nil {
		t.Fatal(err)
	}
	s.managed.snapshot.Config = managedConfig{}
	got, err := s.managedLaunchRequest(b)
	if err != nil || !reflect.DeepEqual(want, got) {
		t.Fatal("frozen request changed", err)
	}
	p.FailLaunch = nil
	workerStep(t, s, now.Add(time.Second))
	if p.Calls()["Launch"] != 2 {
		t.Fatal(p.Calls())
	}
}
func TestManagedEnrolKeyChanged(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(map[bool]string{false: "first", true: "retry"}[retry], func(t *testing.T) {
			s, p, _, now := managedWorkerFixture(t)
			if retry {
				p.FailLaunch = errors.New("network")
				workerStep(t, s, now)
			}
			before := p.Calls()["Launch"]
			if err := os.WriteFile(s.cfg.AlertSealKeyPath, make([]byte, 32), 0600); err != nil {
				t.Fatal(err)
			}
			b := workerStep(t, s, now.Add(time.Second))
			if b.LastError != "enrolment key changed" || p.Calls()["Launch"] != before {
				t.Fatalf("key change: %+v %v", b, p.Calls())
			}
		})
	}
}
func TestManagedDeadline(t *testing.T) {
	for _, state := range []string{"launching", "booting", "enrolled"} {
		t.Run(state, func(t *testing.T) {
			s, p, _, now := managedWorkerFixture(t)
			b := workerStep(t, s, now)
			workerAdvance(t, s, b, func(b *managedBox) { b.State = state })
			workerStep(t, s, now.Add(20*time.Minute-time.Second))
			if got := workerBox(t, s); got.State == "failed" || got.State == "terminating" {
				t.Fatal("early failure")
			}
			b = workerStep(t, s, now.Add(20*time.Minute))
			if b.State != "failed" || !b.EnrolExpires.Equal(now.Add(30*time.Minute)) {
				t.Fatalf("deadline: %+v", b)
			}
			b = workerStep(t, s, now.Add(20*time.Minute))
			if p.Calls()["Terminate"] != 1 || b.State != "terminating" {
				t.Fatalf("cleanup: %+v %v", b, p.Calls())
			}
		})
	}
}
func TestManagedIdentityCleanup(t *testing.T) {
	s, p, _, now := managedWorkerFixture(t)
	workerStep(t, s, now)
	b := workerStep(t, s, now.Add(20*time.Minute))
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	b = workerAdvance(t, s, b, func(b *managedBox) { b.EnrolDrainStart = 123 })
	if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, b.EnrolDrainStart); err != nil {
		t.Fatal(err)
	}
	p.TerminateIdentityMismatch = true
	b = workerStep(t, s, now.Add(20*time.Minute))
	if b.State == "terminated" || b.NextCleanupAt.IsZero() || b.RecoveryReason == "" {
		t.Fatalf("mismatch: %+v", b)
	}
	s = restartManagedWorker(t, s)
	workerStep(t, s, now.Add(21*time.Minute))
	if p.Calls()["Terminate"] != 1 {
		t.Fatal("fast retry")
	}
	workerStep(t, s, b.NextCleanupAt)
	if p.Calls()["Terminate"] != 2 {
		t.Fatal("missing hourly retry")
	}
	p.SetIdentity(b.CloudID, compute.Identity{Deployment: "foreign"})
	b = workerStep(t, s, b.NextCleanupAt.Add(time.Hour))
	if b.State == "terminated" || b.TerminationConfirmed || b.RecoveryReason != "managed_identity_mismatch" {
		t.Fatal("empty identity lookup released a live instance")
	}
	if b.NextCleanupAt.IsZero() {
		t.Fatal("mismatch lost hourly schedule")
	}
	boxes, err := reg.ListFleetBoxes(b.Fleet)
	if err != nil || len(boxes) != 1 || boxes[0].Status != "active" {
		t.Fatal("mismatch detached registry row", err)
	}
	var held int
	if err = s.store.db.QueryRow(`SELECT count(*) FROM managed_boxes WHERE state!='terminated'`).Scan(&held); err != nil || held != 1 {
		t.Fatal("mismatch released quota", held, err)
	}
	if p.Calls()["Lookup"] != 1 || p.Calls()["Terminate"] != 2 {
		t.Fatal("unsafe exact-ID recovery", p.Calls())
	}
}
func TestManagedFailedEnrolledCleanup(t *testing.T) {
	s, p, b, now := managedWorkerFixture(t)
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	b = workerAdvance(t, s, b, func(b *managedBox) { b.EnrolDrainStart = 123 })
	if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, b.EnrolDrainStart); err != nil {
		t.Fatal(err)
	}
	b = workerStep(t, s, now)
	b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "enrolled" })
	workerStep(t, s, now.Add(20*time.Minute))
	b = workerStep(t, s, now.Add(20*time.Minute))
	boxes, err := reg.ListFleetBoxes(b.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 1 || boxes[0].TokenHash == b.EnrolHash || !managedHashRE.MatchString(boxes[0].TokenHash) || boxes[0].Status != "active" {
		t.Fatalf("revocation: %+v", boxes)
	}
	if _, _, err = s.cfg.Releases.Get(context.Background(), managedReadyKey(b)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failure published ready", err)
	}
	b = workerStep(t, s, b.NextCleanupAt)
	if b.State != "terminated" || p.Calls()["Terminate"] != 1 {
		t.Fatalf("confirmation: %+v", b)
	}
	boxes, _ = reg.ListFleetBoxes(b.Fleet)
	if boxes[0].Status != "detached" {
		t.Fatal("not detached")
	}
}

type managedComputeScript struct {
	*compute.Fake
	launch    func(context.Context, compute.LaunchSpec) (compute.Instance, error)
	find      func(context.Context, string, compute.Identity) ([]compute.Instance, error)
	lookup    func(context.Context, string, string) (compute.Instance, error)
	terminate func(context.Context, string, string, compute.Identity) error
}

func (p *managedComputeScript) Launch(ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
	if p.launch != nil {
		return p.launch(ctx, spec)
	}
	return p.Fake.Launch(ctx, spec)
}

func (p *managedComputeScript) Find(ctx context.Context, region string, id compute.Identity) ([]compute.Instance, error) {
	if p.find != nil {
		return p.find(ctx, region, id)
	}
	return p.Fake.Find(ctx, region, id)
}
func (p *managedComputeScript) Lookup(ctx context.Context, region, id string) (compute.Instance, error) {
	if p.lookup != nil {
		return p.lookup(ctx, region, id)
	}
	return p.Fake.Lookup(ctx, region, id)
}
func (p *managedComputeScript) Terminate(ctx context.Context, region, id string, want compute.Identity) error {
	if p.terminate != nil {
		return p.terminate(ctx, region, id, want)
	}
	return p.Fake.Terminate(ctx, region, id, want)
}
func TestManagedAcceptedTerminateAbsent(t *testing.T) {
	for _, kind := range []string{"lost-response", "notfound", "crash-before-dispatch", "no-attempt", "different-id", "identity-empty", "stopped", "shutting-down"} {
		t.Run(kind, func(t *testing.T) {
			s, p, _, now := managedWorkerFixture(t)
			workerStep(t, s, now)
			b := workerStep(t, s, now.Add(20*time.Minute))
			spy := &managedComputeScript{Fake: p}
			s.cfg.ManagedCompute = spy
			switch kind {
			case "lost-response":
				spy.terminate = func(ctx context.Context, region, id string, want compute.Identity) error {
					// The provider completed the operation but its acknowledgement was lost.
					if err := p.Terminate(ctx, region, id, want); err != nil {
						return err
					}
					return errors.New("lost response")
				}
				b = workerStep(t, s, now.Add(20*time.Minute))
			case "crash-before-dispatch", "notfound", "different-id", "identity-empty":
				b = workerAdvance(t, s, b, func(b *managedBox) {
					b.State = "terminating"
					b.TerminateAttemptedAt = now
					b.TerminateAttemptCloudID = b.CloudID
					if kind == "different-id" {
						b.TerminateAttemptCloudID = "another"
					}
				})
			case "stopped":
				p.SetState(b.CloudID, compute.StateStopped)
			case "shutting-down":
				p.SetState(b.CloudID, compute.StateShuttingDown)
			}
			if kind != "stopped" && kind != "shutting-down" {
				spy.find = func(context.Context, string, compute.Identity) ([]compute.Instance, error) {
					if kind == "notfound" {
						return nil, os.ErrNotExist
					}
					return nil, nil
				}
			}
			if kind != "identity-empty" && kind != "stopped" && kind != "shutting-down" {
				spy.lookup = func(_ context.Context, region, id string) (compute.Instance, error) {
					if region != b.Region || id != b.CloudID {
						t.Fatal("lookup did not address exact instance")
					}
					return compute.Instance{}, os.ErrNotExist
				}
			}
			s = restartManagedWorker(t, s)
			b = workerStep(t, s, now.Add(2*time.Hour))
			wantTerminated := kind == "lost-response" || kind == "notfound" || kind == "crash-before-dispatch"
			if (b.State == "terminated") != wantTerminated {
				t.Fatalf("absence decision: %+v", b)
			}
			if kind == "lost-response" && !b.TerminateSentAt.IsZero() {
				t.Fatal("lost response recorded acceptance")
			}
		})
	}
}
func TestManagedPartialFailure(t *testing.T) {
	s, _, b, now := managedWorkerFixture(t)
	// A ready sibling must have finished the conditional clear to settle.
	b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "ready"; b.ReadyAt = now })
	if err := s.store.FinishManagedOp(context.Background(), b.OpID, now); err != nil {
		t.Fatal(err)
	}
	ops, _, _ := s.store.ManagedFleet(context.Background(), b.Account, b.Fleet)
	if ops[0].State != "open" {
		t.Fatal("closed before drain clear")
	}
	b = workerAdvance(t, s, b, func(b *managedBox) { b.DrainClearCompleted = true })
	if err := s.store.FinishManagedOp(context.Background(), b.OpID, now); err != nil {
		t.Fatal(err)
	}
	ops, _, _ = s.store.ManagedFleet(context.Background(), b.Account, b.Fleet)
	if ops[0].State != "done" {
		t.Fatal("not done")
	}
	// Zero-box preparation is durable work and never an empty success.
	r := managedReq("another", "abc")
	r.Kind = "add"
	r.RequestID = "bbbbbbbbbbbbbbbbbbbbbb"
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reg.CreateFleet(registry.Fleet{Name: r.Fleet, Account: r.Account, Managed: true}); err != nil {
		t.Fatal(err)
	}
	op, bs, _, err := s.reserveManagedFleet(context.Background(), r)
	if err != nil || len(bs) != 0 {
		t.Fatal(err, bs)
	}
	if err = s.store.FinishManagedOp(context.Background(), op.ID, now); err != nil {
		t.Fatal(err)
	}
	ops, _, err = s.store.ManagedFleet(context.Background(), r.Account, r.Fleet)
	if err != nil || ops[0].State != "open" {
		t.Fatal("preparation closed", err)
	}
}
func TestManagedWorkerWakeAndStop(t *testing.T) {
	s, _, _, now := managedWorkerFixture(t)
	// First pass discovers work. Once settled, even a closed database is not
	// touched by an idle pass; a wake must make it read durable state again.
	b := workerBox(t, s)
	workerAdvance(t, s, b, func(b *managedBox) { b.State = "terminated" })
	if err := s.RunManagedFleetsPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.RunManagedFleetsPass(context.Background(), now.Add(time.Hour)); err != nil {
		t.Fatal("idle touched SQL", err)
	}
	s.wakeManagedFleets()
	if err := s.RunManagedFleetsPass(context.Background(), now.Add(time.Hour)); err == nil {
		t.Fatal("wake did not reload")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.StartManagedFleets(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
}

type managedWorkerStore struct {
	release.Store
	getErr, deleteErr error
	block, entered    chan struct{}
}

func (st *managedWorkerStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, "/ready.json") {
		if st.entered != nil {
			select {
			case st.entered <- struct{}{}:
			default:
			}
		}
		if st.block != nil {
			select {
			case <-st.block:
			case <-ctx.Done():
				return nil, "", ctx.Err()
			}
		}
		if st.getErr != nil {
			return nil, "", st.getErr
		}
	}
	return st.Store.Get(ctx, key)
}
func (st *managedWorkerStore) Delete(ctx context.Context, key string) error {
	if st.deleteErr != nil {
		return st.deleteErr
	}
	return st.Store.Delete(ctx, key)
}
func TestManagedPartialFailurePublication(t *testing.T) {
	for _, kind := range []string{"uncertain", "mismatch", "absent", "published"} {
		t.Run(kind, func(t *testing.T) {
			s, p, b, now := managedWorkerFixture(t)
			reg, err := openRegistry(s.cfg.Registry)
			if err != nil {
				t.Fatal(err)
			}
			b = workerAdvance(t, s, b, func(b *managedBox) { b.EnrolDrainStart = 123 })
			if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, b.EnrolDrainStart); err != nil {
				t.Fatal(err)
			}
			if _, err = reg.SetFleetBoxDraining(b.Fleet, b.Label, 123); err != nil {
				t.Fatal(err)
			}
			b = workerStep(t, s, now)
			b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "publishing"; b.ReadyAt = now.Add(time.Minute); b.EnrolDrainStart = 123 })
			raw, err := s.managedReadyWire(b)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "mismatch" {
				raw = []byte(`{"fleet":"foreign"}`)
			}
			if kind != "absent" {
				if _, err = s.cfg.Releases.Put(context.Background(), managedReadyKey(b), raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			st := &managedWorkerStore{Store: s.cfg.Releases}
			s.cfg.Releases = st
			if kind == "absent" {
				countReadiness(s).failPut = true
			}
			if kind == "uncertain" {
				st.getErr = errors.New("secret unavailable")
			}
			b = workerStep(t, s, now.Add(20*time.Minute))
			if kind == "published" {
				if b.State != "ready" || !b.DrainClearCompleted {
					t.Fatalf("late publication: %+v", b)
				}
			} else if kind == "absent" {
				if b.State != "failed" {
					t.Fatalf("absence: %+v", b)
				}
			} else {
				if b.State != "publishing" || b.RecoveryReason != "uncertain" || !b.NextCleanupAt.Equal(now.Add(80*time.Minute)) {
					t.Fatalf("uncertainty: %+v", b)
				}
			}
			if p.Calls()["Terminate"] != 0 {
				t.Fatal("publication terminated")
			}
			if err = s.store.FinishManagedOp(context.Background(), b.OpID, now.Add(20*time.Minute)); err != nil {
				t.Fatal(err)
			}
			ops, _, err := s.store.ManagedFleet(context.Background(), b.Account, b.Fleet)
			if err != nil || ops[0].State == "open" {
				t.Fatal("operation still open", err)
			}
			if kind == "uncertain" {
				s = restartManagedWorker(t, s)
				st.getErr = nil
				b = workerStep(t, s, now.Add(21*time.Minute))
				if b.State != "publishing" {
					t.Fatal("retried early after restart")
				}
				b = workerStep(t, s, b.NextCleanupAt)
				if b.State != "ready" || !b.DrainClearCompleted {
					t.Fatal("late verification not recovered")
				}
			}
		})
	}
}
func TestManagedFailedEnrolledDeletionRetry(t *testing.T) {
	s, p, b, now := managedWorkerFixture(t)
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	b = workerAdvance(t, s, b, func(b *managedBox) { b.EnrolDrainStart = 123 })
	if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, b.EnrolDrainStart); err != nil {
		t.Fatal(err)
	}
	b = workerStep(t, s, now)
	p.SetState(b.CloudID, compute.StateTerminated)
	b = workerStep(t, s, now.Add(20*time.Minute))
	st := &managedWorkerStore{Store: s.cfg.Releases, deleteErr: errors.New("delete failed")}
	s.cfg.Releases = st
	b = workerStep(t, s, now.Add(20*time.Minute))
	if b.State == "terminated" || !b.TerminationConfirmed {
		t.Fatalf("delete failure: %+v", b)
	}
	boxes, _ := reg.ListFleetBoxes(b.Fleet)
	if boxes[0].Status != "active" {
		t.Fatal("detached before delete")
	}
	st.deleteErr = nil
	s = restartManagedWorker(t, s)
	b = workerStep(t, s, b.NextCleanupAt)
	if b.State != "terminated" {
		t.Fatal("delete not retried")
	}
	if p.Calls()["Terminate"] != 0 {
		t.Fatal("terminated an already terminated instance")
	}
}
func TestManagedWorkerCommitRacingSleep(t *testing.T) {
	s, _, b, now := managedWorkerFixture(t)
	b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "publishing"; b.LaunchStartedAt = now; b.ReadyAt = now })
	// Keep publication unresolved across both passes; task 8 now publishes an
	// absent object automatically before the deadline.
	if _, err := s.cfg.Releases.Put(context.Background(), managedReadyKey(b), []byte(`{"fleet":"foreign"}`), ""); err != nil {
		t.Fatal(err)
	}
	// Hold the final box observation while a durable commit arrives. The
	// resulting pass may finish, but must not acknowledge the newer wake.
	st := &managedWorkerStore{Store: s.cfg.Releases, block: make(chan struct{}), entered: make(chan struct{}, 1)}
	s.cfg.Releases = st
	done := make(chan error, 1)
	go func() { done <- s.RunManagedFleetsPass(context.Background(), now) }()
	select {
	case <-st.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("pass did not reach observation")
	}
	s.wakeManagedFleets()
	close(st.block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.managedWorker.mu.Lock()
	dirty := s.managedWorker.seen != s.managedWorker.generation
	s.managedWorker.mu.Unlock()
	if !dirty {
		t.Fatal("commit wake was lost")
	}
	// Cancellation must reach an outstanding store call.
	st.block = make(chan struct{})
	st.entered = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- s.RunManagedFleetsPass(ctx, now) }()
	select {
	case <-st.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("wake did not run")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("outstanding call not canceled")
	}
}
func TestManagedIdentityRejectsForeignAndMultiple(t *testing.T) {
	for _, kind := range []string{"region", "identity", "multiple"} {
		t.Run(kind, func(t *testing.T) {
			s, p, b, now := managedWorkerFixture(t)
			b = workerStep(t, s, now)
			a := compute.Instance{CloudID: b.CloudID, Region: b.Region, Identity: b.Launch.Identity, State: compute.StateRunning}
			if kind == "region" {
				a.Region = "foreign"
			}
			if kind == "identity" {
				a.Identity.Operation = "foreign"
			}
			spy := &managedComputeScript{Fake: p, find: func(context.Context, string, compute.Identity) ([]compute.Instance, error) {
				if kind == "multiple" {
					return []compute.Instance{a, a}, nil
				}
				return []compute.Instance{a}, nil
			}}
			s.cfg.ManagedCompute = spy
			b = workerStep(t, s, now.Add(time.Second))
			if b.State == "booting" || b.NextCleanupAt.IsZero() || p.Calls()["Launch"] != 1 {
				t.Fatal("unsafe adoption or relaunch")
			}
			b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "failed"; b.NextCleanupAt = time.Time{} })
			b = workerStep(t, s, now.Add(time.Second))
			if p.Calls()["Terminate"] != 0 || b.State == "terminated" {
				t.Fatal("unsafe cleanup")
			}
		})
	}
}

func restartManagedWorker(t *testing.T, s *Server) *Server {
	t.Helper()
	var seq int
	var name, path string
	if err := s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.managedRegistry = managedRegistryPath(s.cfg.Registry)
	return &Server{store: db, cfg: s.cfg, managedClock: s.managedClock}
}

func TestManagedPartialFailureSiblings(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	op, _, _, err := s.reserveManagedFleet(context.Background(), managedReq("shop", "abc"))
	if err != nil {
		t.Fatal(err)
	}
	p := s.cfg.ManagedCompute.(*compute.Fake)
	p.FailLaunchNumber = 2
	p.FailLaunch = errors.New("lost request")
	now := time.Now().UTC()
	if err = s.RunManagedFleetsPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	_, bs, err := s.store.ManagedFleet(context.Background(), "abc", "shop")
	if err != nil || len(bs) != 2 {
		t.Fatal(err, bs)
	}
	ready := bs[0]
	next := ready
	next.State = "ready"
	next.ReadyAt = now
	next.DrainClearCompleted = true
	if ok, err := s.store.AdvanceManagedBox(context.Background(), ready, next); err != nil || !ok {
		t.Fatal(err, ok)
	}
	if err = s.RunManagedFleetsPass(context.Background(), now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	ops, bs, err := s.store.ManagedFleet(context.Background(), "abc", "shop")
	if err != nil || ops[0].State != "done" || ops[0].Error != "managed_partial_failure" || bs[0].State != "ready" || bs[1].State != "failed" {
		t.Fatalf("partial: %+v %+v %v", ops, bs, err)
	}
	if err = s.RunManagedFleetsPass(context.Background(), now.Add(20*time.Minute+10*time.Second)); err != nil {
		t.Fatal(err)
	}
	_, bs, _ = s.store.ManagedFleet(context.Background(), "abc", "shop")
	if bs[1].NextCleanupAt.IsZero() {
		t.Fatal("cleanup not scheduled")
	}
	if p.Calls()["Terminate"] != 0 {
		t.Fatal("ready sibling was terminated")
	}
	// The closed operation no longer blocks admission, but both the ready
	// sibling and unresolved launch consume quota.
	s.managed.mu.Lock()
	s.managed.snapshot.Config.Ceiling = 2
	s.managed.mu.Unlock()
	r := managedReq("shop", "abc")
	r.Kind = "add"
	r.Boxes = 1
	r.RequestID = strings.Repeat("b", 22)
	if _, _, _, err = s.reserveManagedFleet(context.Background(), r); err == nil {
		t.Fatal("held quota released")
	}
	s.managed.mu.Lock()
	s.managed.snapshot.Config.Ceiling = 3
	s.managed.mu.Unlock()
	added, _, _, err := s.reserveManagedFleet(context.Background(), r)
	if err != nil || added.ID == op.ID {
		t.Fatal("closed op blocked add", err)
	}
	// Restart still discovers cleanup belonging to the closed operation.
	s = restartManagedWorker(t, s)
	_, work, err := s.store.ManagedWork(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range work {
		if b.OpID == op.ID && b.Label == bs[1].Label {
			found = true
		}
	}
	if !found {
		t.Fatal("closed cleanup lost on restart")
	}
}

func TestManagedWorkerZeroBoxPreparation(t *testing.T) {
	s, reg := managedPreparationFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	if _, err := reg.CreateFleet(registry.Fleet{Name: "shop", Account: "abc", Managed: true}); err != nil {
		t.Fatal(err)
	}
	r := managedReq("shop", "abc")
	r.Kind = "add"
	r.Boxes = 1
	op, bs, _, err := s.reserveManagedFleet(context.Background(), r)
	if err != nil || len(bs) != 0 {
		t.Fatal(err, bs)
	}
	if err = s.RunManagedFleetsPass(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	_, bs, err = s.store.ManagedFleet(context.Background(), "abc", "shop")
	if err != nil || len(bs) != 1 || bs[0].CloudID == "" || bs[0].OpID != op.ID {
		t.Fatal("preparation did not allocate then launch", err, bs)
	}
}

func TestManagedAmbiguousLaunchPhysicalDeduplication(t *testing.T) {
	s, p, _, now := managedWorkerFixture(t)
	p.LoseLaunchResponse = true
	b := workerStep(t, s, now)
	// A complete empty retry lookup exercises the provider's idempotency
	// contract even if its index temporarily lags the accepted launch.
	s.cfg.ManagedCompute = &managedComputeScript{Fake: p, find: func(context.Context, string, compute.Identity) ([]compute.Instance, error) { return nil, nil }}
	p.LoseLaunchResponse = false
	original, err := s.managedLaunchRequest(b)
	if err != nil {
		t.Fatal(err)
	}
	s.managed.snapshot.Config = managedConfig{}
	b = workerStep(t, s, now.Add(10*time.Second))
	retry, err := s.managedLaunchRequest(b)
	if err != nil || !reflect.DeepEqual(original, retry) {
		t.Fatal("request bytes changed", err)
	}
	found, err := p.Find(context.Background(), b.Region, b.Launch.Identity)
	if err != nil || len(found) != 1 || b.CloudID != found[0].CloudID || p.Calls()["Launch"] != 2 {
		t.Fatal("duplicate or lost physical instance", err, found)
	}
}
func TestManagedWorkerAdmission(t *testing.T) {
	s, p, b, now := managedWorkerFixture(t)
	s.cfg.HostClaim = true
	if !errors.Is(s.RunManagedFleetsPass(context.Background(), now), errManagedHostClaim) {
		t.Fatal("host claim pass admitted")
	}
	if !errors.Is(s.stepManagedBox(context.Background(), b, now), errManagedHostClaim) {
		t.Fatal("host claim step admitted")
	}
	if p.Calls()["Launch"] != 0 {
		t.Fatal("host claim launched")
	}
	s.cfg.HostClaim = false
	s.cutover = newCutoverGate(func() time.Time { return now })
	s.cutover.observe(&cutoverMarker{At: now}, nil, now)
	if err := s.RunManagedFleetsPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if p.Calls()["Launch"] != 0 {
		t.Fatal("cutover draining launched")
	}
}

func TestManagedWorkerClaimCoverage(t *testing.T) {
	cx := newClaimCase(t)
	found := false
	for _, e := range cx.srv.claimEntries.snapshot() {
		if e.Kind == "worker" && e.Pattern == "ManagedFleets" {
			found = true
		}
	}
	if !found {
		t.Fatal("managed worker not registered")
	}
	if claimFixtures["worker ManagedFleets"].read == "" {
		t.Fatal("managed worker has no refusal explanation")
	}
	for _, problem := range runClaimProbe(t, cx, "worker ManagedFleets", claimProbes["worker ManagedFleets"]) {
		t.Error(problem)
	}
}

func TestManagedFailedEnrolledBeforeTerminate(t *testing.T) {
	s, p, b, now := managedWorkerFixture(t)
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	b = workerAdvance(t, s, b, func(b *managedBox) { b.EnrolDrainStart = 123 })
	if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, b.EnrolDrainStart); err != nil {
		t.Fatal(err)
	}
	workerStep(t, s, now)
	workerAdvance(t, s, workerBox(t, s), func(b *managedBox) { b.State = "enrolled" })
	workerStep(t, s, now.Add(20*time.Minute))
	called := false
	s.cfg.ManagedCompute = &managedComputeScript{Fake: p, terminate: func(ctx context.Context, region, id string, want compute.Identity) error {
		called = true
		persisted := workerBox(t, s)
		if persisted.State != "terminating" || persisted.LastError != "managed_readiness_timeout" || persisted.TerminateAttemptCloudID != id || persisted.TerminateAttemptedAt.IsZero() {
			t.Fatal("terminate before durable failure and exact attempt")
		}
		boxes, err := reg.ListFleetBoxes(b.Fleet)
		if err != nil || boxes[0].TokenHash == b.EnrolHash || boxes[0].Status != "active" {
			t.Fatal("terminate before revoke, or premature detach", err)
		}
		return p.Terminate(ctx, region, id, want)
	}}
	workerStep(t, s, now.Add(20*time.Minute))
	if !called {
		t.Fatal("no termination")
	}
}

func TestManagedWorkerClearsRetrySchedule(t *testing.T) {
	s, _, _, now := managedWorkerFixture(t)
	b := workerStep(t, s, now)
	workerAdvance(t, s, b, func(b *managedBox) { b.NextCleanupAt = now.Add(time.Second) })
	b = workerStep(t, s, now.Add(time.Second))
	if !b.NextCleanupAt.IsZero() {
		t.Fatal("successful observation retained an expired retry time")
	}
}

func TestManagedProviderMissingKeepsReservation(t *testing.T) {
	s, p, b, now := managedWorkerFixture(t)
	s.cfg.ManagedCompute = nil
	got := workerStep(t, s, now)
	if got.storedLaunch != b.storedLaunch {
		t.Fatal("missing provider changed reservation")
	}
	s = restartManagedWorker(t, s)
	got = workerStep(t, s, b.CreatedAt.Add(30*time.Minute))
	if got.State != "terminated" || !got.LaunchStartedAt.IsZero() || got.CloudID != "" || p.Calls()["Launch"] != 0 || p.Calls()["Terminate"] != 0 {
		t.Fatal("never-launched reservation did not expire safely")
	}
	var held int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM managed_boxes WHERE state!='terminated'`).Scan(&held); err != nil || held != 0 {
		t.Fatal("quota not released", held, err)
	}
}
func TestManagedPublicationUncertaintyResolves(t *testing.T) {
	for _, published := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "ready"}[published], func(t *testing.T) {
			s, _, b, now := managedWorkerFixture(t)
			reg, err := openRegistry(s.cfg.Registry)
			if err != nil {
				t.Fatal(err)
			}
			b = workerAdvance(t, s, b, func(b *managedBox) { b.EnrolDrainStart = 123 })
			if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, b.EnrolDrainStart); err != nil {
				t.Fatal(err)
			}
			b = workerStep(t, s, now)
			b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "publishing"; b.ReadyAt = now })
			st := &managedWorkerStore{Store: s.cfg.Releases, getErr: errors.New("unavailable")}
			s.cfg.Releases = st
			if !published {
				countReadiness(s).failPut = true
			}
			b = workerStep(t, s, now.Add(20*time.Minute))
			if b.LastError != "uncertain" {
				t.Fatal("fixture did not become uncertain")
			}
			st.getErr = nil
			if published {
				raw, _ := s.managedReadyWire(b)
				if _, err = st.Put(context.Background(), managedReadyKey(b), raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			s = restartManagedWorker(t, s)
			b = workerStep(t, s, b.NextCleanupAt)
			if b.RecoveryReason == "uncertain" || b.LastError == "uncertain" || b.Checks["recovery"].Reason == "uncertain" {
				t.Fatal("resolved publication retained uncertainty")
			}
			if published {
				if b.State != "ready" || b.LastError != "" {
					t.Fatal("wrong ready evidence")
				}
			} else if b.State != "failed" || b.LastError != "managed_publication_absent" {
				t.Fatal("wrong failure evidence")
			}
		})
	}
}

// managedDrainedRig is a removal rig whose box drained at t0: the next
// step is its cleanup.
func managedDrainedRig(t *testing.T) *removalRig {
	t.Helper()
	g := newRemovalRig(t)
	g.beat(g.hid(), 0, 0, 0, 0)
	if b := g.step(g.t0); b.State != "terminating" {
		t.Fatal("not drained", b.State)
	}
	return g
}

// TestManagedRemovalConfirmSchedule: after a removal's Terminate the box is
// checked at T+1, +3, +8, +18 minutes, then hourly; a machine already
// shutting down is never sent a second Terminate; once terminated the
// ready object goes, the row detaches and the quota is released.
func TestManagedRemovalConfirmSchedule(t *testing.T) {
	g := managedDrainedRig(t)
	T := g.t0
	b := g.step(T)
	if c := g.p.Calls(); c["Terminate"] != 1 || !b.NextCleanupAt.Equal(T.Add(time.Minute)) {
		t.Fatalf("terminate: %v next %v", c, b.NextCleanupAt)
	}
	g.p.SetState(b.CloudID, compute.StateShuttingDown)
	checks := []time.Duration{1, 3, 8, 18, 78, 138}
	for i, m := range checks[:len(checks)-1] {
		at := T.Add(m * time.Minute)
		finds := g.p.Calls()["Find"]
		g.step(at.Add(-time.Second))
		if g.p.Calls()["Find"] != finds {
			t.Fatalf("checked before %v", m)
		}
		b = g.step(at)
		if c := g.p.Calls(); c["Find"] != finds+1 || c["Terminate"] != 1 || !b.NextCleanupAt.Equal(T.Add(checks[i+1]*time.Minute)) || b.State != "terminating" {
			t.Fatalf("check at +%v: %v next %v (%s)", m, c, b.NextCleanupAt.Sub(T), b.State)
		}
	}

	g = managedDrainedRig(t)
	g.s.managed.snapshot.Config.Ceiling = 1
	more := func(id string) error {
		r := managedReq("blog", "abc")
		r.Boxes, r.RequestID = 1, strings.Repeat(id, 22)
		_, _, _, err := g.s.reserveManagedFleet(context.Background(), r)
		return err
	}
	if err := more("b"); err == nil {
		t.Fatal("reserved past the ceiling")
	}
	b = g.step(T)
	g.p.SetState(b.CloudID, compute.StateShuttingDown)
	g.step(T.Add(time.Minute))
	g.p.SetState(b.CloudID, compute.StateTerminated)
	b = g.step(T.Add(3 * time.Minute))
	if b.State != "terminated" || g.p.Calls()["Terminate"] != 1 {
		t.Fatalf("%s %v", b.State, g.p.Calls())
	}
	if _, _, err := g.st.Store.Get(context.Background(), managedReadyKey(b)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ready object kept", err)
	}
	if row := g.row(); row.Status != "detached" {
		t.Fatal("not detached", row)
	}
	if err := more("c"); err != nil {
		t.Fatal("quota not released", err)
	}
}

// TestManagedLaunchReasonPersisted: a first dispatch the provider rejected
// records the fixed reason beside managed_launch_rejected and releases the
// quota; a rejection after a possible earlier dispatch keeps the existing
// uncertain path and records no reason.
func TestManagedLaunchReasonPersisted(t *testing.T) {
	for _, reason := range []compute.LaunchReason{compute.LaunchReasonCapacity, compute.LaunchReasonInstanceLimit, compute.LaunchReasonSettings, compute.LaunchReasonOther} {
		t.Run(string(reason), func(t *testing.T) {
			s, p, _, now := managedWorkerFixture(t)
			p.FailLaunch = fmt.Errorf("adapter: %w", compute.LaunchRejection{Reason: reason})
			b := workerStep(t, s, now)
			if b.State != "terminated" || b.LastError != "managed_launch_rejected" || b.LaunchReason != reason || managedHeld(t, s) != 0 {
				t.Fatalf("first rejection: %+v", b)
			}
			var raw string
			if err := s.store.db.QueryRow(`SELECT json_extract(launch,'$.launch_reason') FROM managed_boxes WHERE label=?`, b.Label).Scan(&raw); err != nil || raw != string(reason) {
				t.Fatalf("persisted reason %q %v", raw, err)
			}
		})
	}
	t.Run("plain-rejection", func(t *testing.T) {
		s, p, _, now := managedWorkerFixture(t)
		p.FailLaunch = compute.ErrLaunchRejected
		b := workerStep(t, s, now)
		if b.State != "terminated" || b.LaunchReason != compute.LaunchReasonOther {
			t.Fatalf("reasonless rejection: %+v", b)
		}
	})
	t.Run("after-earlier-dispatch", func(t *testing.T) {
		s, p, b, now := managedWorkerFixture(t)
		workerAdvance(t, s, b, func(b *managedBox) {
			b.State = "launching"
			b.LaunchStartedAt = now
			b.EnrolExpires = now.Add(30 * time.Minute)
			b.Boot = managedExpectedBoot(s, "v0.34.0", managedTestSeed)
		})
		s = restartManagedWorker(t, s)
		p.FailLaunch = compute.LaunchRejection{Reason: compute.LaunchReasonCapacity}
		b = workerStep(t, s, now.Add(time.Second))
		if p.Calls()["Launch"] != 1 || b.State == "terminated" || b.LastError != "managed_launch_uncertain" || b.LaunchReason != "" || managedHeld(t, s) != 1 {
			t.Fatalf("recovery rejection: %+v %v", b, p.Calls())
		}
	})
}
