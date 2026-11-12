package host

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/rollout"
)

// e2eAct is one box's activator as the scheduler and the swap worker see
// it. Its replica half models the real gates: a plain Swap onto the target
// runs only where the observed deploy allows it, and ReplicaSwap answers
// for the permit it was handed. step decides a permitted step; the default
// switches and proves it. It notes the record each step saw.
type e2eAct struct {
	label string
	w     *deployStoreWorld
	mu    sync.Mutex
	gen   activator.Gen
	n     uint64
	plain []string
	steps []provision.Record
	pol   replicas.Deploy
	step  func() activator.SwapResult
	// releases counts the release commands ReplicaRelease ran; drives
	// every call of it.
	releases, drives int
}

func (a *e2eAct) ReplicaReleaseBusy(string) bool { return false }

// ReplicaRelease is the activator's release-only drive
// (activator.Service.ReplicaRelease) over the world's real writer, as
// prepareStatelessRelease takes it: a pending attempt is replayed and run,
// a releasing one closed as unknown, a requested retry consumed by a new
// attempt whose release runs once. It never touches the generation.
func (a *e2eAct) ReplicaRelease(ctx context.Context, at activator.Attempt) error {
	a.mu.Lock()
	a.drives++
	a.mu.Unlock()
	w := a.w
	d := w.record().ReplicaDeploy
	if d == nil || at.Build != d.Target.Version {
		return replicas.ErrFenced
	}
	write := func(next replicas.Deploy) error {
		next.Incarnation, next.Term, next.Target = w.id.Incarnation, w.term, d.Target
		got, err := provision.SetRecordReplicaRelease(ctx, w.s, w.id, d.Revision, next)
		if err == nil {
			d = got.ReplicaDeploy
		}
		return err
	}
	run := func(id string) error {
		if err := write(replicas.Deploy{ID: id, Phase: "releasing"}); err != nil {
			return err
		}
		a.mu.Lock()
		a.releases++
		a.mu.Unlock()
		return write(replicas.Deploy{ID: id, Phase: "released"})
	}
	switch {
	case d.Phase == "releasing":
		if err := write(replicas.Deploy{ID: d.ID, Phase: "unknown"}); err != nil {
			return err
		}
		return activator.ErrReplicaReleaseUnknown
	case d.Phase == "pending":
		return run(d.ID)
	case replicas.RetryRequested(d) && replicas.Retryable(d):
		id := d.ID + "-retry"
		if err := write(replicas.Deploy{ID: id, Phase: "pending", RetryOf: d.ID}); err != nil {
			return err
		}
		return run(id)
	}
	return nil
}

func (a *e2eAct) Current(string) (activator.Gen, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gen, a.gen.Build != ""
}
func (a *e2eAct) Owns(host string) bool                                           { _, ok := a.Current(host); return ok }
func (a *e2eAct) RootfsWorkers(string) []activator.WorkerReport                   { return nil }
func (a *e2eAct) PublishHeldServing(string)                                       {}
func (a *e2eAct) EffectiveMode(_ string, m activator.SwapMode) activator.SwapMode { return m }
func (a *e2eAct) ReplaceWorker(context.Context, activator.Attempt, *release.StagedIdentity, func(string) uint64) activator.SwapResult {
	return activator.SwapResult{Outcome: activator.SwapAbandoned}
}

func (a *e2eAct) serveLocked(build string) activator.Gen {
	a.n++
	a.gen = activator.Gen{N: a.n, Build: build, StagedPath: "/opt/" + build, Digest: "sha-" + build}
	return a.gen
}

func (a *e2eAct) Swap(_ context.Context, at activator.Attempt, _ func(string) uint64) activator.SwapResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plain = append(a.plain, at.Build)
	if at.Build == a.pol.Target.Version && !a.pol.TargetAllowed(a.label) {
		return activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "waiting for its turn"}
	}
	return activator.SwapResult{Outcome: activator.SwapDone, Gen: a.serveLocked(at.Build), Executed: true}
}

func (a *e2eAct) SetReplicaDeploy(_ string, d replicas.Deploy, _ string) {
	a.mu.Lock()
	a.pol = d
	a.mu.Unlock()
}

func (a *e2eAct) ReplicaSwap(_ context.Context, at activator.Attempt, d replicas.Deploy, box string, _ func(string) uint64) activator.SwapResult {
	rec := a.w.record()
	a.mu.Lock()
	a.steps = append(a.steps, rec)
	step := a.step
	a.mu.Unlock()
	if box != a.label || d.Swap.ActiveBox != box {
		return activator.SwapResult{Outcome: activator.SwapAbandoned}
	}
	res := activator.SwapResult{Outcome: activator.SwapDone, Proven: true}
	if step != nil {
		res = step()
	}
	if res.Outcome == activator.SwapDone {
		a.mu.Lock()
		if a.gen.Build != at.Build {
			a.serveLocked(at.Build)
		}
		res.Gen = a.gen
		a.mu.Unlock()
	}
	return res
}

func (a *e2eAct) serving() string { g, _ := a.Current(""); return g.Build }

func (a *e2eAct) counts() (plain []string, steps []provision.Record) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.plain), slices.Clone(a.steps)
}

// e2eBox is one fleet box: its registry row, scheduler, swap worker and
// the agent's record fan-out (replicaObserved), wired as runAgent wires them.
type e2eBox struct {
	label  string
	act    *e2eAct
	reg    *registry.Registry
	mgr    *rollout.Manager
	worker *replicaDeployWorker
	notify func(provision.Record)
}

// e2eClient is the console's /deploy over the world's store: it orders the
// fresh boxes it is told of, drops the next reply of a box when asked to
// (lose: the write commits; fail: nothing is written).
type e2eClient struct {
	w     *deployStoreWorld
	mu    sync.Mutex
	fresh []string
	lose  map[string]bool
	fail  map[string]bool
	ops   []string
}

func (c *e2eClient) Transition(ctx context.Context, id replicas.Identity, change replicas.DeployChange) (replicas.Deploy, error) {
	c.mu.Lock()
	c.ops = append(c.ops, change.Op+":"+change.Box)
	fail, lose := c.fail[change.Box], c.lose[change.Box]
	delete(c.fail, change.Box)
	delete(c.lose, change.Box)
	if change.Op == "order" {
		change.Order = slices.Clone(c.fresh)
	}
	c.mu.Unlock()
	if fail {
		return replicas.Deploy{}, replicas.ErrConsoleUnreachable
	}
	rec, err := provision.SetRecordReplicaDeploy(ctx, c.w.s, id, change.Revision, change, time.Now())
	if err != nil {
		return replicas.Deploy{}, err
	}
	if lose {
		return replicas.Deploy{}, replicas.ErrConsoleUnreachable
	}
	return *rec.ReplicaDeploy, nil
}

func newE2EBox(t *testing.T, w *deployStoreWorld, client replicaDeployClient, label string, coordinator bool) *e2eBox {
	t.Helper()
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	rec := w.record()
	boxes, err := registry.ReplicaBoxes(*rec.ReplicaAssignment)
	if err != nil {
		t.Fatal(err)
	}
	rt := registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: "instance", Status: "ready", Channel: rec.Channel, Region: rec.Region,
		Runtime: registry.RuntimeRootfsV1, Stateless: true, Version: "v2", GoodVersion: "v1", GoodDigest: "sha-v1", CreatedAt: rec.CreatedAt.Unix(),
		FleetBoxes: boxes, Copies: rec.ReplicaAssignment.Desired, ReplicaRevision: rec.ReplicaAssignment.Revision, ReplicaIncarnation: w.id.Incarnation}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	opt := filepath.Join(dir, "opt")
	for _, v := range []string{"v1", "v2"} {
		if err := release.StageArtifact(opt, rec.Account, v, rec.App, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	act := &e2eAct{label: label, w: w}
	act.serveLocked("v1")
	book, err := rollout.OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mgr := rollout.NewManager(ctx, rollout.Deps{Act: act, Routes: reg, Book: book, OptDir: opt, DataDir: dir, Box: label,
		Demand: func(_ context.Context, _, _, ver, _ string) (string, string, error) { return "", "sha-" + ver, nil },
		Policy: func(context.Context, string, string) (*appconfig.Manifest, error) {
			return &appconfig.Manifest{Schema: 1, App: rec.App}, nil
		},
		Logf: t.Logf})
	worker := newReplicaDeployWorker(client, label, nil)
	worker.terms = fixedTerm("")
	if coordinator {
		worker.terms = fixedTerm(w.term)
	}
	worker.step = replicaStepOf(mgr)
	worker.drive = mgr.DriveReplicaRelease
	t.Cleanup(worker.close)
	return &e2eBox{label: label, act: act, reg: reg, mgr: mgr, worker: worker, notify: replicaObserved(nil, worker, mgr)}
}

// round is one reconcile observation and fast tick on every live box.
func round(t *testing.T, w *deployStoreWorld, boxes ...*e2eBox) {
	t.Helper()
	rec := w.record()
	for _, b := range boxes {
		b.notify(rec)
		routes, err := b.reg.List()
		if err != nil {
			t.Fatal(err)
		}
		b.mgr.Pass(routes)
	}
	time.Sleep(20 * time.Millisecond)
	for _, b := range boxes {
		b.worker.Pass(context.Background())
	}
}

func runUntil(t *testing.T, w *deployStoreWorld, what string, done func(provision.Record) bool, boxes ...*e2eBox) {
	t.Helper()
	for i := 0; i < 200; i++ {
		round(t, w, boxes...)
		if done(w.record()) {
			return
		}
	}
	t.Fatalf("never reached %s: %+v", what, w.record().ReplicaDeploy)
}

func deployDone(rec provision.Record) bool { return rec.ReplicaDeploy.Phase == "done" }

// TestReplicaOrderedOverlap (Task 2): after one passed release, a switches
// through its permitted step, acknowledges only once that step is proven,
// and only then does b begin; neither box moves onto the target outside its
// step, and no second release attempt starts.
func TestReplicaOrderedOverlap(t *testing.T) {
	w := newDeployStoreWorld(t)
	client := &e2eClient{w: w, fresh: []string{"a", "b"}}
	a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
	runUntil(t, w, "done", deployDone, a, b)
	_, stepsA := a.act.counts()
	plainB, stepsB := b.act.counts()
	plainA, _ := a.act.counts()
	if len(stepsA) == 0 || len(stepsB) == 0 {
		t.Fatalf("steps: a %d, b %d", len(stepsA), len(stepsB))
	}
	for _, rec := range stepsB {
		if !slices.Contains(rec.ReplicaDeploy.Swap.Completed, "a") {
			t.Fatalf("b began before a's switch was acknowledged: %+v", rec.ReplicaDeploy.Swap)
		}
	}
	for _, rec := range stepsA {
		if rec.ReplicaDeploy.Swap.ActiveBox != "a" {
			t.Fatalf("a stepped without its permit: %+v", rec.ReplicaDeploy.Swap)
		}
	}
	if slices.Contains(plainA, "v2") || slices.Contains(plainB, "v2") {
		t.Fatalf("a box moved onto v2 outside its step: a %v, b %v", plainA, plainB)
	}
	if a.act.serving() != "v2" || b.act.serving() != "v2" {
		t.Fatalf("serving: a %s, b %s", a.act.serving(), b.act.serving())
	}
	d := w.record().ReplicaDeploy
	if d.ID != "deploy-2" || !slices.Equal(d.Swap.Completed, []string{"a", "b"}) {
		t.Fatalf("deploy: %+v", d)
	}
	want := []string{"order:a", "permit:a", "ack:a", "permit:a", "ack:b", "done:a"}
	if !slices.Equal(client.ops, want) {
		t.Fatalf("transitions %v, want %v", client.ops, want)
	}
}

// TestReplicaSwapUnknownHalts (Task 2): an ACK that never reached the
// console leaves the step open, so no box gets the next permit until the
// same answer lands; one whose reply was lost is recovered from the record.
// A box lost during its step never answers: nothing proceeds, placement's
// halt keeps the permit, and the other copy keeps serving its build.
func TestReplicaSwapUnknownHalts(t *testing.T) {
	t.Run("ack not delivered", func(t *testing.T) {
		w := newDeployStoreWorld(t)
		client := &e2eClient{w: w, fresh: []string{"a", "b"}, fail: map[string]bool{}, lose: map[string]bool{}}
		a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
		runUntil(t, w, "a's permit", func(rec provision.Record) bool { return rec.ReplicaDeploy.Swap.ActiveBox == "a" }, a, b)
		client.mu.Lock()
		client.fail["a"] = true
		client.mu.Unlock()
		runUntil(t, w, "a's ack after its first was not delivered", func(rec provision.Record) bool {
			return slices.Contains(rec.ReplicaDeploy.Swap.Completed, "a")
		}, a, b)
		client.mu.Lock()
		client.lose["b"] = true
		client.mu.Unlock()
		runUntil(t, w, "done after b's ack reply was lost", deployDone, a, b)
		_, stepsB := b.act.counts()
		for _, rec := range stepsB {
			if !slices.Contains(rec.ReplicaDeploy.Swap.Completed, "a") {
				t.Fatal("b's permit came before a's answer landed")
			}
		}
		if acks := slices.DeleteFunc(slices.Clone(client.ops), func(op string) bool { return op != "ack:a" }); len(acks) != 2 {
			t.Fatalf("a's acks: %v", client.ops)
		}
	})
	t.Run("box lost during its step", func(t *testing.T) {
		w := newDeployStoreWorld(t)
		client := &e2eClient{w: w, fresh: []string{"a", "b"}}
		a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
		a.act.step = func() activator.SwapResult {
			return activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "box lost", Err: errors.New("box lost")}
		}
		for i := 0; i < 40; i++ {
			round(t, w, a, b)
		}
		d := w.record().ReplicaDeploy
		if d.Swap.ActiveBox != "a" || len(d.Swap.Completed) != 0 {
			t.Fatalf("the step resolved without an answer: %+v", d.Swap)
		}
		rec := w.record()
		if _, err := provision.HaltRecordReplicaDeploy(context.Background(), w.s, w.id, replicas.Expect{Incarnation: w.id.Incarnation, Region: rec.Region, RecordSeq: rec.RecordSeq, Revision: rec.ReplicaAssignment.Revision}, d.Revision); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 20; i++ {
			round(t, w, a, b)
		}
		d = w.record().ReplicaDeploy
		if !d.Swap.Halted || d.Swap.ActiveBox != "a" {
			t.Fatalf("halt: %+v", d.Swap)
		}
		if _, steps := b.act.counts(); len(steps) != 0 || b.act.serving() != "v1" {
			t.Fatalf("b moved: %d steps, serving %s", len(steps), b.act.serving())
		}
	})
}

// TestReplicaOneSurvivorDeploy (Task 2): with b down, the order holds a
// alone and a switches by itself. When b returns the deploy is done, so b
// joins the committed target as an ordinary move: no step, no new attempt.
func TestReplicaOneSurvivorDeploy(t *testing.T) {
	w := newDeployStoreWorld(t)
	client := &e2eClient{w: w, fresh: []string{"a"}}
	a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
	runUntil(t, w, "done with a alone", deployDone, a)
	if d := w.record().ReplicaDeploy; !slices.Equal(d.Swap.Order, []string{"a"}) || !slices.Equal(d.Swap.Completed, []string{"a"}) {
		t.Fatalf("survivor deploy: %+v", d.Swap)
	}
	before := w.record().ReplicaDeploy.Revision
	for i := 0; i < 50 && b.act.serving() != "v2"; i++ {
		round(t, w, a, b)
	}
	if b.act.serving() != "v2" {
		t.Fatal("the returning copy did not join the committed target")
	}
	if _, steps := b.act.counts(); len(steps) != 0 {
		t.Fatalf("the returning copy took a step: %d", len(steps))
	}
	if d := w.record().ReplicaDeploy; d.Revision != before || d.ID != "deploy-2" {
		t.Fatalf("the return changed the deploy: %+v", d)
	}
}

// TestReplicaSwapSchedulerUsesFleetLabel (fix round 1, Fable 6): on a fleet
// box the scheduler's box label is the fleet identity's label, the one the
// activator's replica gates hold, so a permit and the gates name one box.
func TestReplicaSwapSchedulerUsesFleetLabel(t *testing.T) {
	svc := &activator.Service{Fleet: activator.FleetWake{Mode: activator.FleetWakeCheck, Fleet: "pi", Label: "b"}}
	if got := rolloutBox(svc); got != "b" {
		t.Fatalf("scheduler box %q, gates %q", got, svc.Fleet.Label)
	}
	if got := rolloutBox(&activator.Service{}); got != BoxLabel() {
		t.Fatalf("off a fleet: %q", got)
	}
}

// TestReplicaSwapWorkersFailedHalts (fix round 2): box a switches but its
// new workers crash. Its step answers switched with WorkersFailed, so the
// permit resolves (a completed, no open step), the deploy halts with a
// named and b never gets a permit, and a new attempt may begin at once: a
// worker failure never leaves a permit open.
func TestReplicaSwapWorkersFailedHalts(t *testing.T) {
	w := newDeployStoreWorld(t)
	client := &e2eClient{w: w, fresh: []string{"a", "b"}}
	a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
	a.act.step = func() activator.SwapResult {
		return activator.SwapResult{Outcome: activator.SwapDone, Proven: true, WorkersFailed: true}
	}
	runUntil(t, w, "the worker-failure halt", func(rec provision.Record) bool { return rec.ReplicaDeploy.Swap.Halted }, a, b)
	for i := 0; i < 20; i++ {
		round(t, w, a, b)
	}
	d := w.record().ReplicaDeploy
	if d.PermitOutstanding() || !slices.Equal(d.Swap.Completed, []string{"a"}) || d.Swap.WorkersFailed != "a" || !replicas.Retryable(d) {
		t.Fatalf("worker failure did not resolve and halt: %+v", d.Swap)
	}
	if _, steps := b.act.counts(); len(steps) != 0 || b.act.serving() != "v1" {
		t.Fatalf("b moved after a's workers failed: %d steps, serving %s", len(steps), b.act.serving())
	}
	// One permit (a's), its ack, and nothing after: no permit for b.
	if want := []string{"order:a", "permit:a", "ack:a"}; !slices.Equal(client.ops, want) {
		t.Fatalf("transitions %v, want %v", client.ops, want)
	}
	rec := w.record()
	next := replicas.Deploy{ID: "deploy-3", Incarnation: w.id.Incarnation, Term: w.term, Target: replicas.Build{Version: "v3", Digest: "canonical-3"}, Phase: "pending"}
	if _, err := provision.SetRecordReplicaRelease(context.Background(), w.s, w.id, rec.ReplicaDeploy.Revision, next); err != nil {
		t.Fatalf("a fix build could not begin after the halt: %v", err)
	}
}

// acquiringTerms is a coordination client whose term was lost: HeldTerm
// answers "" until Acquire takes it back.
type acquiringTerms struct {
	mu       sync.Mutex
	term     string
	want     string
	acquires int
}

func (f *acquiringTerms) HeldTerm(replicas.Identity) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.term
}

func (f *acquiringTerms) Acquire(context.Context, replicas.Identity) (replicas.Authority, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acquires++
	f.term = f.want
	return nil, nil
}

// waitDrives lets a background drive the worker started finish.
func waitDrives(b *e2eBox) {
	for i := 0; i < 100; i++ {
		b.worker.mu.Lock()
		n := len(b.worker.driving)
		b.worker.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// roundDriven is round, then waits for the drives it started, then
// clears the worker backoff so the next round looks again.
func roundDriven(t *testing.T, w *deployStoreWorld, boxes ...*e2eBox) {
	t.Helper()
	round(t, w, boxes...)
	for _, b := range boxes {
		waitDrives(b)
		b.worker.mu.Lock()
		for host, p := range b.worker.pending {
			p.retry, p.delay = time.Time{}, 0
			b.worker.pending[host] = p
		}
		b.worker.mu.Unlock()
	}
}

// TestReplicaCoordinatorTickDrivesRelease (#511 final wave, item 2; Astra
// I2, Fable's minor on a lost term): the coordinator's existing fast tick
// (the swap worker's Pass, fed by the reconcile observation) drives
// durable release intent whether or not a process swap is needed, through
// the production wiring: worker, then rollout.Manager.DriveReplicaRelease,
// then the activator's release path.
//
//   - A retry after a's workers failed: a already serves the target, so
//     no plain attempt runs, yet the retry is consumed once and the new
//     attempt swaps through to done. b never drives.
//   - A pending attempt whose driver is gone is run once; a releasing one
//     is closed as unknown with no release.
//   - A released attempt with swaps remaining whose term the coordinator
//     lost takes it back on the tick and goes on to done.
func TestReplicaCoordinatorTickDrivesRelease(t *testing.T) {
	t.Run("retry while serving the target", func(t *testing.T) {
		w := newDeployStoreWorld(t)
		client := &e2eClient{w: w, fresh: []string{"a", "b"}}
		a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
		a.act.step = func() activator.SwapResult {
			return activator.SwapResult{Outcome: activator.SwapDone, Proven: true, WorkersFailed: true}
		}
		runUntil(t, w, "the worker-failure halt", func(rec provision.Record) bool { return rec.ReplicaDeploy.Swap.Halted }, a, b)
		if a.act.serving() != "v2" {
			t.Fatalf("a serves %s", a.act.serving())
		}
		a.act.mu.Lock()
		a.act.step = nil
		a.act.mu.Unlock()
		if _, err := provision.RequestRecordReplicaRetry(context.Background(), w.s, w.id, "deploy-2", "req-1"); err != nil {
			t.Fatal(err)
		}
		// The coordinator's tick consumes the retry with no swap. (b's
		// scheduler meeting the requested retry first only defers its own
		// attempt, abandonDeferral, which this test does not wait out.)
		for i := 0; i < 50 && w.record().ReplicaDeploy.ID == "deploy-2"; i++ {
			roundDriven(t, w, a)
		}
		if plain, _ := a.act.counts(); slices.Contains(plain, "v2") {
			t.Fatalf("the coordinator ran a plain swap onto the build it serves: %v", plain)
		}
		for i := 0; i < 200 && !deployDone(w.record()); i++ {
			roundDriven(t, w, a, b)
		}
		d := w.record().ReplicaDeploy
		if d.ID != "deploy-2-retry" || d.RetryOf != "deploy-2" || d.Phase != "done" {
			t.Fatalf("the retry was not consumed and swapped through: %+v", d)
		}
		if a.act.releases != 1 || b.act.drives != 0 || b.act.releases != 0 {
			t.Fatalf("releases a=%d b=%d, b drives %d", a.act.releases, b.act.releases, b.act.drives)
		}
	})
	t.Run("pending whose driver is gone", func(t *testing.T) {
		w := newDeployStoreWorldAt(t, "pending")
		client := &e2eClient{w: w, fresh: []string{"a", "b"}}
		a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
		for i := 0; i < 200 && !deployDone(w.record()); i++ {
			roundDriven(t, w, a, b)
		}
		if d := w.record().ReplicaDeploy; d.ID != "deploy-2" || d.Phase != "done" || a.act.releases != 1 || b.act.drives != 0 {
			t.Fatalf("pending not driven once: %+v (a releases %d, b drives %d)", d, a.act.releases, b.act.drives)
		}
	})
	t.Run("releasing whose driver is gone", func(t *testing.T) {
		w := newDeployStoreWorldAt(t, "pending", "releasing")
		client := &e2eClient{w: w, fresh: []string{"a", "b"}}
		a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
		for i := 0; i < 20; i++ {
			roundDriven(t, w, a, b)
		}
		if d := w.record().ReplicaDeploy; d.Phase != "unknown" || a.act.releases != 0 || b.act.drives != 0 {
			t.Fatalf("releasing not closed as unknown: %+v (a releases %d, b drives %d)", d, a.act.releases, b.act.drives)
		}
	})
	t.Run("lost term", func(t *testing.T) {
		w := newDeployStoreWorld(t)
		client := &e2eClient{w: w, fresh: []string{"a", "b"}}
		a, b := newE2EBox(t, w, client, "a", true), newE2EBox(t, w, client, "b", false)
		terms := &acquiringTerms{want: w.term}
		a.worker.terms, a.worker.acquire = terms, terms
		for i := 0; i < 200 && !deployDone(w.record()); i++ {
			roundDriven(t, w, a, b)
		}
		if !deployDone(w.record()) || terms.acquires != 1 {
			t.Fatalf("the lost term was not taken back: %+v (acquires %d)", w.record().ReplicaDeploy, terms.acquires)
		}
	})
}

// TestReplicaRecoveryDuty (#511 final wave, item 2): the coordinator's
// tick duty is decided from the record and the held term, on the record's
// coordinator box only.
func TestReplicaRecoveryDuty(t *testing.T) {
	now := time.Now()
	rec := func(phase string, swap replicas.Swap, coordinator string, expires time.Duration, retry bool) provision.Record {
		d := &replicas.Deploy{ID: "deploy-2", Target: replicas.Build{Version: "v2", Digest: "c2"}, Phase: phase, Term: "t1", Swap: swap}
		if retry {
			d.RetryOf = d.ID
		}
		return provision.Record{FleetBox: "a", ReplicaAssignment: &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}},
			Coordinator: &replicas.Coordinator{Box: coordinator, Term: "t1", ExpiresAt: now.Add(expires)}, ReplicaDeploy: d}
	}
	halted := replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true}
	cases := []struct {
		name string
		rec  provision.Record
		box  string
		term string
		want string
	}{
		{"pending on the coordinator", rec("pending", replicas.Swap{}, "a", time.Minute, false), "a", "t1", "drive"},
		{"releasing on the coordinator", rec("releasing", replicas.Swap{}, "a", time.Minute, false), "a", "", "drive"},
		{"pending, another box's live term", rec("pending", replicas.Swap{}, "a", time.Minute, false), "b", "", ""},
		{"pending, expired term, successor", rec("pending", replicas.Swap{}, "b", -time.Minute, false), "a", "", "drive"},
		{"retry while serving", rec("released", halted, "a", time.Minute, true), "a", "t1", "drive"},
		{"retry, not coordinator", rec("released", halted, "a", time.Minute, true), "b", "", ""},
		{"halted, no retry", rec("released", halted, "a", time.Minute, false), "a", "t1", ""},
		{"released, term lost", rec("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}}, "a", time.Minute, false), "a", "", "acquire"},
		{"released, term held", rec("released", replicas.Swap{Order: []string{"a", "b"}, Completed: []string{"a"}}, "a", time.Minute, false), "a", "t1", ""},
		{"released, permit out", rec("released", replicas.Swap{Order: []string{"a", "b"}, ActiveBox: "b", Permit: 3}, "a", time.Minute, false), "a", "", ""},
		{"failed", rec("failed", replicas.Swap{}, "a", time.Minute, false), "a", "t1", ""},
		{"done", rec("done", replicas.Swap{}, "a", time.Minute, false), "a", "", ""},
	}
	for _, c := range cases {
		if got := replicaRecovery(c.rec, c.box, c.term, now); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
