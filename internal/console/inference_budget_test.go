package console

// Plan 4 Task 10: the console half of spec §10's request budget (§17
// "Request budget"; plan 2's internal/inference/authority/budget_test.go
// is the gateway half and the model). The real publisher worker runs a day
// of one-minute ticks on a fake clock over a counting DirStore, then a
// credit, an alias change, an enable and two bundle writes, and every
// window's store calls are pinned by operation and key (preflight F14: a
// per-key recorder beside release.RequestCounter, which sees only op and
// key class) and reconciled against the store's own request count, so a
// request the store makes for itself (a change-index bump) is seen too.

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3meter"
)

// inferenceBudgetTicks is one day of publisher ticks, one a minute.
const inferenceBudgetTicks = 1440

// The S3 operations and key classes release.RequestCounter counts under.
var (
	inferenceBudgetOps     = []string{"GetObject", "PutObject", "ListObjectsV2", "DeleteObject", "DeleteObjects"}
	inferenceBudgetClasses = []s3meter.Class{s3meter.ClassSlots, s3meter.ClassApps, s3meter.ClassAccounts,
		s3meter.ClassMetrics, s3meter.ClassControl, s3meter.ClassOther}
)

// inferenceBudgetCall is one store call: its S3 operation and its key (the
// prefix, for a listing).
type inferenceBudgetCall struct{ op, key string }

func (c inferenceBudgetCall) String() string { return c.op + " " + c.key }

// inferenceBudgetCalls is a window's calls, counted.
type inferenceBudgetCalls map[inferenceBudgetCall]int

func (c inferenceBudgetCalls) String() string {
	var out []string
	for k, n := range c {
		out = append(out, fmt.Sprintf("%s x%d", k, n))
	}
	sort.Strings(out)
	return "{" + strings.Join(out, ", ") + "}"
}

// inferenceBudgetStore is the per-key recorder: every call the console
// makes on its deployment store, by S3 operation and key.
type inferenceBudgetStore struct {
	release.Store
	mu    sync.Mutex
	calls inferenceBudgetCalls
}

func (s *inferenceBudgetStore) note(op, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = inferenceBudgetCalls{}
	}
	s.calls[inferenceBudgetCall{op, key}]++
}

func (s *inferenceBudgetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.note("GetObject", key)
	return s.Store.Get(ctx, key)
}

func (s *inferenceBudgetStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.note("PutObject", key)
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *inferenceBudgetStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.note("ListObjectsV2", prefix)
	return s.Store.List(ctx, prefix)
}

func (s *inferenceBudgetStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.note("ListObjectsV2", prefix)
	return s.Store.ListDirs(ctx, prefix)
}

func (s *inferenceBudgetStore) Delete(ctx context.Context, key string) error {
	s.note("DeleteObject", key)
	return s.Store.Delete(ctx, key)
}

// inferenceBudgetFx is a console that publishes over a counting bucket:
// the fixture's DirStore with the change index on and its requests
// counted, the recorder in front of it, a member's store on the same root
// (indexed, uncounted: a member's writes are not the console's), and a
// stub change watch the test alone polls, through a third, uncounted store
// (the watch's owners pay for its polls, spec §6.2).
type inferenceBudgetFx struct {
	*inferenceOpsFx
	rec     *inferenceBudgetStore
	counter *release.RequestCounter
	member  *release.DirStore
	watch   *release.ChangeWatch
	look    *release.DirStore // uncounted: what the test reads to check content
}

func newInferenceBudgetFx(t *testing.T) *inferenceBudgetFx {
	t.Helper()
	b := &inferenceBucket{}
	rec := &inferenceBudgetStore{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true,
		WrapReleases: func(r release.Store) release.Store { b.Store = r; rec.Store = b; return rec },
		Tweak: func(c *Config) {
			c.InferenceURL = "https://inference.example.com"
			c.InferenceBox = inferenceTestBox
		}})
	f := &inferenceFx{consoleFixture: fx, bucket: b, clock: &inferenceClock{t: inferenceT0}}
	f.leaser = f.wire(fx.srv, true)
	o := &inferenceOpsFx{inferenceFx: f, priv: inferenceArmSealing(t, f), acct: inferenceAccount(t, f.st, "opsco")}
	del, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T, want *deletableStore", fx.rel)
	}
	ds, ok := del.Store.(*release.DirStore)
	if !ok {
		t.Fatalf("fixture store wraps %T, want *release.DirStore", del.Store)
	}
	// The fixture's record-write witness (#407) reads each key before its
	// Put, a GET the deployment store never sends; this test counts what
	// the store is sent, and writes no records.
	del.putWitness.Store(nil)
	ds.EnableChangeIndex()
	ds.Requests = &release.RequestCounter{}
	member := release.NewDirStore(del.root)
	member.EnableChangeIndex()
	return &inferenceBudgetFx{inferenceOpsFx: o, rec: rec, counter: ds.Requests, member: member,
		watch: release.NewChangeWatch(release.NewDirStore(del.root)), look: release.NewDirStore(del.root)}
}

// published is the bucket's authority object, opened under the console's
// key, read without spending the budget being counted.
func (f *inferenceBudgetFx) published(t *testing.T) authority.Object {
	t.Helper()
	wire, _, err := f.look.Get(context.Background(), authority.Key)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := f.srv.cfg.Key.Public().(ed25519.PublicKey)
	o, err := authority.Open(pub, wire)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// take is the console's calls since the last take, and the requests the
// store made beyond them (release.RequestCounter less the calls, by op and
// class: its own change-index reads and writes); both start again.
func (f *inferenceBudgetFx) take() (inferenceBudgetCalls, map[string]int) {
	f.rec.mu.Lock()
	calls := f.rec.calls
	f.rec.calls = nil
	f.rec.mu.Unlock()
	if calls == nil {
		calls = inferenceBudgetCalls{}
	}
	made := map[string]int{}
	for k, n := range calls {
		made[k.op+" "+string(s3meter.ClassOf(k.key))] += n
	}
	internal := map[string]int{}
	for _, op := range inferenceBudgetOps {
		for _, c := range inferenceBudgetClasses {
			k := op + " " + string(c)
			if d := f.counter.Get(op, c) - made[k]; d != 0 {
				internal[k] = d
			}
		}
	}
	f.counter.Reset()
	return calls, internal
}

// poll is the watch's owners polling it: an uncounted conditional read.
func (f *inferenceBudgetFx) poll(t *testing.T) {
	t.Helper()
	if _, err := f.watch.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// memberWrite is a member's own write to sqid/app's bundle (another var),
// through the member's store, which moves the app's change scope; the
// watch then sees it.
func (f *inferenceBudgetFx) memberWrite(t *testing.T, sqid, app string) {
	t.Helper()
	if _, err := appconfig.Apply(context.Background(), f.member, sqid, app,
		map[string]appconfig.Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}, nil); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
}

// inferenceBudgetWait bounds each wait on the worker: a hang detector for a
// loop of some 1,450 runs on a shared machine, not a pace.
const inferenceBudgetWait = 30 * time.Second

// inferenceBudgetWorker drives the real publisher worker (RunClaimWorker)
// one run at a time, as inferenceWorker does: run n is at minute n of its
// clock, and each run stops at the detection seam until the test lets it
// go, so the calls between two stops are exactly one run's. Unlike
// inferenceWorker it also takes a run the worker's own one-minute ticker
// started (a long -race run outlasts a minute) as the next run: that run is
// the next minute all the same, since the clock counts runs.
type inferenceBudgetWorker struct {
	t       *testing.T
	s       *Server
	entered chan struct{}
	release chan struct{}
	cancel  context.CancelFunc
	done    chan struct{}
}

func startInferenceBudgetWorker(t *testing.T, s *Server, base time.Time) *inferenceBudgetWorker {
	t.Helper()
	w := &inferenceBudgetWorker{t: t, s: s, entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	s.inferenceNow = func() time.Time {
		st, _ := jobStatusOf(s, "StartInferencePublisher")
		return base.Add(time.Duration(st.Runs) * time.Minute)
	}
	s.inferenceAfterDetect = func() {
		w.entered <- struct{}{}
		<-w.release
	}
	s.inferenceTick = make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	go func() { defer close(w.done); s.RunClaimWorker(ctx, "StartInferencePublisher") }()
	t.Cleanup(w.stop)
	w.wait()
	return w
}

func (w *inferenceBudgetWorker) wait() {
	w.t.Helper()
	select {
	case <-w.entered:
	case <-time.After(inferenceBudgetWait):
		w.t.Fatalf("the worker did not reach its next run within %v", inferenceBudgetWait)
	}
}

// next lets the stopped run finish, ticks once (or takes the run the
// worker's own ticker started) and stops the next run at its seam.
func (w *inferenceBudgetWorker) next() {
	w.t.Helper()
	w.release <- struct{}{}
	select {
	case w.s.inferenceTick <- time.Time{}:
		w.wait()
	case <-w.entered:
	case <-time.After(inferenceBudgetWait):
		w.t.Fatalf("the worker did not take a tick within %v", inferenceBudgetWait)
	}
}

func (w *inferenceBudgetWorker) stop() {
	if w.cancel == nil {
		return
	}
	w.cancel()
	w.cancel = nil
	for {
		select {
		case <-w.done:
			return
		case <-w.entered:
		case w.release <- struct{}{}:
		case <-time.After(inferenceBudgetWait):
			w.t.Errorf("the worker did not stop within %v", inferenceBudgetWait)
			return
		}
	}
}

// dayServer is the console process the day runs on: a fresh Server on f's
// store and bucket (no holding yet, nothing compared yet) with the stub
// watch, and a fake writer leaser whose leases stay safe for the test.
func (f *inferenceBudgetFx) dayServer(t *testing.T) (*Server, *fakePolicyLeaser) {
	t.Helper()
	s, err := NewServer(f.srv.cfg, f.st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.replicaKicks.Wait)
	l := &fakePolicyLeaser{}
	s.cfg.PolicyLease = func(ctx context.Context, bucket, prefix string, ttl time.Duration) (PolicyLease, error) {
		pl, err := l.leaser(ctx, bucket, prefix, ttl)
		if fl, ok := pl.(*fakePolicyLease); ok {
			fl.set(nil, time.Now().Add(24*time.Hour), nil)
		}
		return pl, err
	}
	s.SetChangeWatch(f.watch)
	return s, l
}

func inferenceBudgetWant(t *testing.T, step string, got inferenceBudgetCalls, internal map[string]int,
	want inferenceBudgetCalls, wantInternal map[string]int) {
	t.Helper()
	if want == nil {
		want = inferenceBudgetCalls{}
	}
	if wantInternal == nil {
		wantInternal = map[string]int{}
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s: the console's store calls %v, want %v", step, got, want)
	}
	if !maps.Equal(internal, wantInternal) {
		t.Errorf("%s: the store's own requests beyond the console's calls %v, want %v", step, internal, wantInternal)
	}
}

// One publication: a GET of the current object and a conditional PUT
// (spec §6.3). authority.Key is in no change scope, so the store adds
// nothing of its own.
var inferenceBudgetPublish = inferenceBudgetCalls{
	{"GetObject", authority.Key}: 1,
	{"PutObject", authority.Key}: 1,
}

// inferenceBudgetEnable is an enable door's calls, measured (on demand, not
// steady state), for an app with no routes:
//
//   - the route check (inferenceDeliverable): one listing of the app's
//     instance records; an app with routes adds its record reads;
//   - the bundle Apply (appconfig.Apply): a GET and a conditional PUT of
//     the default bundle and of its generation object;
//   - the inline publication: the one more GET and PUT of authority.Key.
//
// The next quiet tick then compares the new app's bundle once (one more
// GET), since this process has not compared it yet.
func inferenceBudgetEnable(sqid, app string) inferenceBudgetCalls {
	prefix := release.AppPrefix(sqid, app)
	return inferenceBudgetCalls{
		{"ListObjectsV2", prefix + "instances/"}:  1,
		{"GetObject", prefix + "config-gen.json"}: 1,
		{"PutObject", prefix + "config-gen.json"}: 1,
		{"GetObject", appconfig.Key(sqid, app)}:   1,
		{"PutObject", appconfig.Key(sqid, app)}:   1,
		{"GetObject", authority.Key}:              1,
		{"PutObject", authority.Key}:              1,
	}
}

// inferenceBudgetEnableIndex is the store's own requests on an enable: each
// of the two bundle PUTs is inside the app's change scope, so the store
// bumps control/changes.json after it, a GET and a conditional PUT each.
var inferenceBudgetEnableIndex = map[string]int{"GetObject control": 2, "PutObject control": 2}

// TestInferenceConsoleRequestBudget (spec §10): five enabled apps in two
// accounts and the real publisher worker, ticked through s.inferenceTick on
// a fake clock (minute n is the worker's n-th run). A quiet day of 1,440
// ticks costs exactly 96 re-sign GETs and 96 conditional PUTs of
// authority.Key and nothing else, under one lease acquisition; a credit
// and an alias change each cost one more GET and PUT at the next tick; an
// enable costs one more GET and PUT plus its measured, on-demand bundle and
// route work; a bundle write to an enabled app costs one bundle GET at the
// next drift pass, and to an app without inference nothing.
func TestInferenceConsoleRequestBudget(t *testing.T) {
	ctx := context.Background()
	f := newInferenceBudgetFx(t)
	acme := inferenceAccount(t, f.st, "acmeco")
	beta := inferenceAccount(t, f.st, "betaco")
	inferenceAliasRow(t, f.st, "fast", 8000)
	inferenceCreditRow(t, f.st, "acmeco", "eur", 10_000_000, inferenceT0.Add(-48*time.Hour))
	inferenceCreditRow(t, f.st, "betaco", "usd", 5_000_000, inferenceT0.Add(-24*time.Hour))
	enabled := map[*Account][]string{acme: {"shop", "blog", "store"}, beta: {"shop", "docs"}}
	for _, acct := range []*Account{acme, beta} {
		for _, app := range enabled[acct] {
			if ok, err := f.st.CreateAppIn(acct.ID, app, inferenceOpsBy, inferenceT0); err != nil || !ok {
				t.Fatalf("CreateAppIn(%s/%s) = %v, %v", acct.Sqid, app, ok, err)
			}
			f.enable(t, acct, app)
		}
	}
	for _, app := range []string{"plain", "news"} { // plain never has inference; news is enabled later
		if ok, err := f.st.CreateAppIn(acme.ID, app, inferenceOpsBy, inferenceT0); err != nil || !ok {
			t.Fatalf("CreateAppIn(acmeco/%s) = %v, %v", app, ok, err)
		}
	}
	if got := inferenceAppNames(inferenceObject(t, f.inferenceFx)); len(got) != 5 {
		t.Fatalf("the published object names %q, want the five enabled apps", got)
	}
	f.poll(t)

	s, leaser := f.dayServer(t)
	w := startInferenceBudgetWorker(t, s, inferenceT0) // run 0, at minute 0, stopped after its detection
	f.take()                                           // the setup's calls

	// Run 0 is the process's first quiet tick: it compares each enabled
	// app's bundle once (inferenceDriftGens is in memory only, Task 5), a
	// cost per console start, not per day, so the day starts after it.
	w.next()
	calls, internal := f.take()
	startup := inferenceBudgetCalls{}
	for _, acct := range []*Account{acme, beta} {
		for _, app := range enabled[acct] {
			startup[inferenceBudgetCall{"GetObject", appconfig.Key(acct.Sqid, app)}] = 1
		}
	}
	inferenceBudgetWant(t, "the console's first quiet tick", calls, internal, startup, nil)

	// A quiet day: runs 1 to 1,440. The setup published at minute 0, so
	// the re-sign falls due at every 15th minute.
	var publishes []int
	day := inferenceBudgetCalls{}
	for m := 1; m <= inferenceBudgetTicks; m++ {
		w.next()
		calls, internal := f.take()
		if !maps.Equal(calls, inferenceBudgetCalls{}) {
			publishes = append(publishes, m)
		}
		for k, n := range calls {
			day[k] += n
		}
		var want inferenceBudgetCalls
		if m%15 == 0 {
			want = inferenceBudgetPublish
		}
		inferenceBudgetWant(t, fmt.Sprintf("quiet day, minute %d", m), calls, internal, want, nil)
		if t.Failed() {
			t.FailNow()
		}
	}
	if want := (inferenceBudgetCalls{{"GetObject", authority.Key}: 96, {"PutObject", authority.Key}: 96}); !maps.Equal(day, want) {
		t.Fatalf("the quiet day's calls %v, want %v", day, want)
	}
	if len(publishes) != 96 {
		t.Fatalf("%d publishing ticks, want 96", len(publishes))
	}
	// One lease acquisition, at the first re-sign. Its renewals are the
	// lease's own, every TTL/3 (internal/lease), outside release.Store:
	// 288 a day while held.
	leaser.mu.Lock()
	leaseCalls := slices.Clone(leaser.calls)
	leaser.mu.Unlock()
	if len(leaseCalls) != 1 || leaseCalls[0].bucket != "deploy" || leaseCalls[0].prefix != appPolicyLeasePrefix ||
		leaseCalls[0].ttl != lease.LeaseTTL {
		t.Fatalf("lease acquisitions %+v, want one of %s/%s for %v", leaseCalls, "deploy", appPolicyLeasePrefix, lease.LeaseTTL)
	}
	if n := int(24 * time.Hour / (leaseCalls[0].ttl / 3)); n != 288 {
		t.Fatalf("%d lease renewals a day, want 288", n)
	}
	t.Logf("quiet day: %d GETs and %d PUTs of %s, at minutes %d to %d; one lease acquisition",
		day[inferenceBudgetCall{"GetObject", authority.Key}], day[inferenceBudgetCall{"PutObject", authority.Key}],
		authority.Key, publishes[0], publishes[len(publishes)-1])

	// Each change lands while a quiet tick is stopped after its detection,
	// so that tick costs nothing and the next one publishes it.
	quietThenPublish := func(step string) {
		t.Helper()
		w.next()
		calls, internal := f.take()
		inferenceBudgetWant(t, step+": the tick it landed in", calls, internal, nil, nil)
		w.next()
		calls, internal = f.take()
		inferenceBudgetWant(t, step+": the next tick", calls, internal, inferenceBudgetPublish, nil)
	}

	// A credit (the operator door's commit; the worker publishes it).
	if _, err := s.inferenceCreditCommit(ctx, inferenceCreditIn{AccountSqid: acme.Sqid, Amount: 2_000_000,
		Currency: "eur", Operator: "ops@example.com"}, ""); err != nil {
		t.Fatal(err)
	}
	quietThenPublish("a credit")
	if o := f.published(t); len(o.Credits) != 3 {
		t.Fatalf("the published object carries %d credits, want 3", len(o.Credits))
	}

	// An alias change (the operator door's commit).
	if _, err := s.inferenceAliasCommit(ctx, "fast", inferenceAliasReq{Vendor: "openai", Model: "gpt-test",
		InputCap: 9000, MaxTokensDefault: 1000, MaxTokensCap: 4000}, "ops@example.com"); err != nil {
		t.Fatal(err)
	}
	quietThenPublish("an alias change")
	if o := f.published(t); o.Aliases["fast"].InputCap != 9000 {
		t.Fatalf("the published alias is %+v, want input cap 9000", o.Aliases["fast"])
	}

	// An enable: the door publishes inline, so its own calls carry the one
	// more GET and PUT; the rest is measured (on demand, not steady state).
	if _, err := s.inferenceEnable(ctx, acme, "news", inferenceOpsBy); err != nil {
		t.Fatal(err)
	}
	calls, internal = f.take()
	inferenceBudgetWant(t, "an enable: the door", calls, internal,
		inferenceBudgetEnable(acme.Sqid, "news"), inferenceBudgetEnableIndex)
	if got := inferenceAppNames(f.published(t)); !slices.Contains(got, "acmeco/news") || len(got) != 6 {
		t.Fatalf("the published object names %q, want the six enabled apps", got)
	}
	f.poll(t) // the watch's owners poll; the enable's bundle write moved news's scope
	w.next()
	calls, internal = f.take()
	inferenceBudgetWant(t, "an enable: the tick it landed in", calls, internal,
		inferenceBudgetCalls{{"GetObject", appconfig.Key(acme.Sqid, "news")}: 1}, nil)
	w.next()
	calls, internal = f.take()
	inferenceBudgetWant(t, "an enable: the next tick", calls, internal, nil, nil)

	// A member's bundle write to an enabled app moves its scope: the next
	// drift pass reads that bundle once, and writes nothing.
	f.memberWrite(t, acme.Sqid, "shop")
	w.next()
	calls, internal = f.take()
	inferenceBudgetWant(t, "a bundle write to an enabled app", calls, internal,
		inferenceBudgetCalls{{"GetObject", appconfig.Key(acme.Sqid, "shop")}: 1}, nil)
	w.next()
	calls, internal = f.take()
	inferenceBudgetWant(t, "a bundle write to an enabled app: the tick after", calls, internal, nil, nil)

	// The same write to an app without inference costs nothing.
	f.memberWrite(t, acme.Sqid, "plain")
	w.next()
	calls, internal = f.take()
	inferenceBudgetWant(t, "a bundle write to an app without inference", calls, internal, nil, nil)
}
