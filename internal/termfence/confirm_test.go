package termfence

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/carlosframework/platform/internal/boxid"
)

var confirmSelf = boxid.Cloud{Provider: "aws", Account: "111122223333", Region: "eu-west-1", InstanceID: "i-a"}

type confirmRig struct {
	f    *fakeEC2
	c    *Confirmer
	mu   sync.Mutex
	logs []string
	at   time.Time
	apis int
}

func newConfirmRig(f *fakeEC2) *confirmRig {
	r := &confirmRig{f: f, at: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)}
	r.c = &Confirmer{
		API:  func(context.Context, string) (EC2, error) { r.apis++; return r.f, nil },
		Self: func() boxid.Cloud { return confirmSelf },
		Now:  func() time.Time { return r.at },
		Logf: func(format string, a ...any) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.logs = append(r.logs, strings.TrimSpace(fmt.Sprintf(format, a...)))
		},
	}
	return r
}

func (r *confirmRig) count(prefix string) int {
	n := 0
	for _, l := range r.logs {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func TestConfirmTerminatedOwner(t *testing.T) {
	r := newConfirmRig(&fakeEC2{out: withRequestID(describe("111122223333", "i-b", types.InstanceStateNameTerminated), "req-1")})
	ok, err := r.c.Terminated(context.Background(), "i-b")
	if err != nil || !ok {
		t.Fatalf("got %v, %v", ok, err)
	}
	if len(r.f.regions) != 1 || r.f.regions[0] != "eu-west-1" || len(r.f.ids[0]) != 1 || r.f.ids[0][0] != "i-b" {
		t.Fatalf("called in %v for %v", r.f.regions, r.f.ids)
	}
	if r.count("termfence: describe i-b: terminated") != 1 {
		t.Fatalf("logs %q", r.logs)
	}
	if r.count("termfence: i-b confirmed terminated (first evidence, request req-1)") != 1 || len(r.logs) != 2 {
		t.Fatalf("logs %q", r.logs)
	}
}

func TestConfirmStatesOtherThanTerminated(t *testing.T) {
	for _, st := range []types.InstanceStateName{
		types.InstanceStateNameRunning, types.InstanceStateNameStopped, types.InstanceStateNameStopping,
		types.InstanceStateNameShuttingDown, types.InstanceStateNamePending,
	} {
		r := newConfirmRig(&fakeEC2{out: describe("111122223333", "i-b", st)})
		ok, err := r.c.Terminated(context.Background(), "i-b")
		if ok || err != nil {
			t.Fatalf("%s: got %v, %v", st, ok, err)
		}
		if r.count("termfence: describe i-b: "+string(st)) != 1 || r.count("termfence: i-b confirmed") != 0 {
			t.Fatalf("%s: logs %q", st, r.logs)
		}
	}
	r := newConfirmRig(&fakeEC2{out: &ec2.DescribeInstancesOutput{}})
	ok, err := r.c.Terminated(context.Background(), "i-b")
	if ok || err != nil {
		t.Fatalf("empty reply: got %v, %v", ok, err)
	}
	if r.count("termfence: describe i-b: not found") != 1 {
		t.Fatalf("logs %q", r.logs)
	}
}

func TestConfirmRefusesOtherAccountOrRegion(t *testing.T) {
	r := newConfirmRig(&fakeEC2{out: describe("999999999999", "i-b", types.InstanceStateNameTerminated)})
	ok, err := r.c.Terminated(context.Background(), "i-b")
	if ok || err != nil {
		t.Fatalf("other account: got %v, %v", ok, err)
	}
	if len(r.f.regions) != 1 || r.f.regions[0] != "eu-west-1" {
		t.Fatalf("called in %v", r.f.regions)
	}
	if r.count("termfence: i-b confirmed") != 0 {
		t.Fatalf("logs %q", r.logs)
	}
	// The identity check itself, without a describe.
	good := FromDescribe(describe("111122223333", "i-b", types.InstanceStateNameTerminated), "i-b", "eu-west-1")
	if err := SameAccountTerminated(confirmSelf, "i-b", good); err != nil {
		t.Fatal(err)
	}
	bad := map[string]Observation{}
	o := good
	o.Region = "us-east-1"
	bad["region"] = o
	o = good
	o.Via = ViaEvent
	bad["event"] = o
	o = good
	o.InstanceID = "i-c"
	bad["instance"] = o
	o = good
	o.Found = false
	bad["notfound"] = o
	for name, o := range bad {
		if err := SameAccountTerminated(confirmSelf, "i-b", o); !errors.Is(err, ErrNotEvidence) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := SameAccountTerminated(confirmSelf, "i-a", good); !errors.Is(err, ErrNotEvidence) {
		t.Fatalf("self: %v", err)
	}
}

func TestConfirmRefusesSelfAndIncompleteIdentity(t *testing.T) {
	r := newConfirmRig(&fakeEC2{out: describe("111122223333", "i-a", types.InstanceStateNameTerminated)})
	ok, err := r.c.Terminated(context.Background(), "i-a")
	if ok || err != nil || len(r.f.regions) != 0 {
		t.Fatalf("self: got %v, %v, %d describes", ok, err, len(r.f.regions))
	}
	r.c.Self = func() boxid.Cloud { c := confirmSelf; c.Account = ""; return c }
	ok, err = r.c.Terminated(context.Background(), "i-b")
	if ok || err == nil || len(r.f.regions) != 0 {
		t.Fatalf("incomplete: got %v, %v, %d describes", ok, err, len(r.f.regions))
	}
}

func TestConfirmCachesPositiveForADay(t *testing.T) {
	r := newConfirmRig(&fakeEC2{out: describe("111122223333", "i-b", types.InstanceStateNameTerminated)})
	t0 := r.at
	for _, at := range []time.Duration{0, 23 * time.Hour} {
		r.at = t0.Add(at)
		if ok, err := r.c.Terminated(context.Background(), "i-b"); !ok || err != nil {
			t.Fatalf("at %v: %v, %v", at, ok, err)
		}
	}
	if len(r.f.regions) != 1 || r.count("termfence: i-b confirmed") != 1 {
		t.Fatalf("describes %d, logs %q", len(r.f.regions), r.logs)
	}
	r.at = t0.Add(24*time.Hour + time.Second)
	if ok, err := r.c.Terminated(context.Background(), "i-b"); !ok || err != nil {
		t.Fatalf("after a day: %v, %v", ok, err)
	}
	if len(r.f.regions) != 2 || r.count("termfence: i-b confirmed") != 1 || r.count("termfence: describe i-b") != 2 {
		t.Fatalf("describes %d, logs %q", len(r.f.regions), r.logs)
	}
	if r.apis != 1 {
		t.Fatalf("API built %d times", r.apis)
	}
}

func TestConfirmErrorIsCachedBriefly(t *testing.T) {
	boom := errors.New("throttled")
	r := newConfirmRig(&fakeEC2{err: boom})
	t0 := r.at
	if ok, err := r.c.Terminated(context.Background(), "i-b"); ok || !errors.Is(err, boom) {
		t.Fatalf("got %v, %v", ok, err)
	}
	if r.count("termfence: describe i-b: throttled") != 1 {
		t.Fatalf("logs %q", r.logs)
	}
	r.at = t0.Add(5 * time.Second)
	if ok, err := r.c.Terminated(context.Background(), "i-b"); ok || !errors.Is(err, boom) {
		t.Fatalf("cached: got %v, %v", ok, err)
	}
	if len(r.f.regions) != 1 {
		t.Fatalf("describes %d", len(r.f.regions))
	}
	r.at = t0.Add(11 * time.Second)
	if ok, err := r.c.Terminated(context.Background(), "i-b"); ok || !errors.Is(err, boom) {
		t.Fatalf("after ttl: got %v, %v", ok, err)
	}
	if len(r.f.regions) != 2 {
		t.Fatalf("describes %d", len(r.f.regions))
	}
}

func TestConfirmNegativeCachedTenSeconds(t *testing.T) {
	r := newConfirmRig(&fakeEC2{out: describe("111122223333", "i-b", types.InstanceStateNameRunning)})
	t0 := r.at
	if ok, err := r.c.Terminated(context.Background(), "i-b"); ok || err != nil {
		t.Fatalf("got %v, %v", ok, err)
	}
	r.at = t0.Add(9 * time.Second)
	if ok, err := r.c.Terminated(context.Background(), "i-b"); ok || err != nil || len(r.f.regions) != 1 {
		t.Fatalf("cached: got %v, %v, %d describes", ok, err, len(r.f.regions))
	}
	r.f.out = describe("111122223333", "i-b", types.InstanceStateNameTerminated)
	r.at = t0.Add(11 * time.Second)
	if ok, err := r.c.Terminated(context.Background(), "i-b"); !ok || err != nil || len(r.f.regions) != 2 {
		t.Fatalf("after ttl: got %v, %v, %d describes", ok, err, len(r.f.regions))
	}
}

// gatedEC2 answers every describe with out once release is closed, and
// counts the calls. entered gets a value each time a describe starts.
type gatedEC2 struct {
	out     *ec2.DescribeInstancesOutput
	calls   atomic.Int32
	entered chan string
	release chan struct{}
}

func (g *gatedEC2) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	g.calls.Add(1)
	g.entered <- in.InstanceIds[0]
	<-g.release
	out := *g.out
	out.Reservations = []types.Reservation{{OwnerId: g.out.Reservations[0].OwnerId,
		Instances: []types.Instance{{InstanceId: aws.String(in.InstanceIds[0]), State: g.out.Reservations[0].Instances[0].State}}}}
	return &out, nil
}

func (c *Confirmer) waitersFor(iid string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.inflight[iid]; ok {
		return f.waiters
	}
	return -1
}

func TestConfirmConcurrentCallersShareOneDescribe(t *testing.T) {
	const n = 8
	g := &gatedEC2{out: describe("111122223333", "i-b", types.InstanceStateNameTerminated),
		entered: make(chan string, n), release: make(chan struct{})}
	r := newConfirmRig(&fakeEC2{})
	r.c.API = func(context.Context, string) (EC2, error) { return g, nil }
	var wg sync.WaitGroup
	got := make([]bool, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = r.c.Terminated(context.Background(), "i-b")
		}()
	}
	<-g.entered // the one describe is in flight; the rest must queue behind it
	for r.c.waitersFor("i-b") != n-1 {
		time.Sleep(time.Millisecond)
	}
	close(g.release)
	wg.Wait()
	for i := range got {
		if !got[i] || errs[i] != nil {
			t.Fatalf("caller %d: %v, %v", i, got[i], errs[i])
		}
	}
	if g.calls.Load() != 1 || r.count("termfence: describe i-b") != 1 || r.count("termfence: i-b confirmed") != 1 {
		t.Fatalf("describes %d, logs %q", g.calls.Load(), r.logs)
	}
	// The answer was cached before the waiters left.
	if ok, err := r.c.Terminated(context.Background(), "i-b"); !ok || err != nil || g.calls.Load() != 1 {
		t.Fatalf("after: %v, %v, %d describes", ok, err, g.calls.Load())
	}
}

func TestConfirmWaiterLeavesWhenItsContextEnds(t *testing.T) {
	g := &gatedEC2{out: describe("111122223333", "i-b", types.InstanceStateNameTerminated),
		entered: make(chan string, 2), release: make(chan struct{})}
	r := newConfirmRig(&fakeEC2{})
	r.c.API = func(context.Context, string) (EC2, error) { return g, nil }
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.c.Terminated(context.Background(), "i-b")
	}()
	<-g.entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ok, err := r.c.Terminated(ctx, "i-b"); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, %v", ok, err)
	}
	close(g.release)
	<-done
}

// ctxEC2 blocks its first describe until that describe's own context ends and
// fails with the context's error; later describes answer out.
type ctxEC2 struct {
	out     *ec2.DescribeInstancesOutput
	calls   atomic.Int32
	entered chan struct{}
}

func (g *ctxEC2) DescribeInstances(ctx context.Context, _ *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	if g.calls.Add(1) == 1 {
		g.entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return g.out, nil
}

// The caller performing the describe is the leader. When its context ends,
// the waiters already joined get the leader's error, the error is cached
// for the negative TTL like any other, and the next describe is a fresh one
// made after it expires.
func TestConfirmLeaderCancellation(t *testing.T) {
	g := &ctxEC2{out: describe("111122223333", "i-b", types.InstanceStateNameTerminated), entered: make(chan struct{}, 1)}
	r := newConfirmRig(&fakeEC2{})
	r.c.API = func(context.Context, string) (EC2, error) { return g, nil }
	t0 := r.at
	const waiters = 3
	type answer struct {
		yes bool
		err error
	}
	lctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leader := make(chan answer, 1)
	go func() {
		yes, err := r.c.Terminated(lctx, "i-b")
		leader <- answer{yes, err}
	}()
	<-g.entered // the leader's describe is in flight
	joined := make(chan answer, waiters)
	for i := 0; i < waiters; i++ {
		go func() {
			yes, err := r.c.Terminated(context.Background(), "i-b")
			joined <- answer{yes, err}
		}()
	}
	for r.c.waitersFor("i-b") != waiters {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if a := <-leader; a.yes || !errors.Is(a.err, context.Canceled) {
		t.Fatalf("leader: %+v", a)
	}
	for i := 0; i < waiters; i++ {
		if a := <-joined; a.yes || !errors.Is(a.err, context.Canceled) {
			t.Fatalf("waiter: %+v", a)
		}
	}
	// Cancellation belongs to the caller; the next caller gets a fresh Describe.
	r.at = t0.Add(ConfirmNegativeTTL - time.Second)
	if yes, err := r.c.Terminated(context.Background(), "i-b"); !yes || err != nil || g.calls.Load() != 2 {
		t.Fatalf("within the TTL: %v, %v, %d describes", yes, err, g.calls.Load())
	}
	// The resulting positive answer still shares the normal cache.
	r.at = t0.Add(ConfirmNegativeTTL + time.Second)
	if yes, err := r.c.Terminated(context.Background(), "i-b"); !yes || err != nil || g.calls.Load() != 2 {
		t.Fatalf("after the TTL: %v, %v, %d describes", yes, err, g.calls.Load())
	}
}

func TestConfirmPositiveIsNeverOverwrittenByANegative(t *testing.T) {
	r := newConfirmRig(&fakeEC2{out: describe("111122223333", "i-b", types.InstanceStateNameTerminated)})
	t0 := r.at
	if ok, err := r.c.Terminated(context.Background(), "i-b"); !ok || err != nil {
		t.Fatalf("got %v, %v", ok, err)
	}
	// A later reply that says running, or fails, is not even asked for.
	r.f.out = describe("111122223333", "i-b", types.InstanceStateNameRunning)
	for _, d := range []time.Duration{11 * time.Second, time.Hour, 23 * time.Hour} {
		r.at = t0.Add(d)
		if ok, err := r.c.Terminated(context.Background(), "i-b"); !ok || err != nil {
			t.Fatalf("at %v: %v, %v", d, ok, err)
		}
	}
	if len(r.f.regions) != 1 {
		t.Fatalf("describes %d", len(r.f.regions))
	}
	// And a negative that finishes late, publishing over an unexpired
	// positive, leaves the positive in place and answers with it.
	late := &flight{done: make(chan struct{}), res: confirmed{}}
	r.c.mu.Lock()
	r.c.inflight["i-b"] = late
	r.c.mu.Unlock()
	r.c.publish(context.Background(), "i-b", late)
	if !late.res.yes {
		t.Fatalf("late negative answered %+v", late.res)
	}
	r.at = t0.Add(23*time.Hour + 30*time.Minute)
	if ok, err := r.c.Terminated(context.Background(), "i-b"); !ok || err != nil || len(r.f.regions) != 1 {
		t.Fatalf("after late negative: %v, %v, %d describes", ok, err, len(r.f.regions))
	}
}

func TestConfirmConcurrentFirstCallsBuildOneClient(t *testing.T) {
	const n = 6
	f := &fakeEC2{}
	r := newConfirmRig(f)
	var built atomic.Int32
	r.c.API = func(context.Context, string) (EC2, error) {
		built.Add(1)
		time.Sleep(20 * time.Millisecond) // long enough for every caller to arrive
		return &safeEC2{out: describe("111122223333", "i-x", types.InstanceStateNameRunning)}, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.c.Terminated(context.Background(), "i-"+string(rune('b'+i))); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if built.Load() != 1 {
		t.Fatalf("API called %d times", built.Load())
	}
}

// safeEC2 answers any instance id with out's state, safe for concurrent use.
type safeEC2 struct{ out *ec2.DescribeInstancesOutput }

func (s *safeEC2) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	return describe(aws.ToString(s.out.Reservations[0].OwnerId), in.InstanceIds[0], s.out.Reservations[0].Instances[0].State.Name), nil
}

func TestConfirmClientConstructionFailureIsRetried(t *testing.T) {
	r := newConfirmRig(&fakeEC2{})
	boom := errors.New("no credentials")
	calls := 0
	r.c.API = func(context.Context, string) (EC2, error) {
		calls++
		if calls == 1 {
			return nil, boom
		}
		return &safeEC2{out: describe("111122223333", "i-x", types.InstanceStateNameTerminated)}, nil
	}
	t0 := r.at
	if ok, err := r.c.Terminated(context.Background(), "i-b"); ok || !errors.Is(err, boom) {
		t.Fatalf("first: %v, %v", ok, err)
	}
	// A different instance is not held back by the failure.
	if ok, err := r.c.Terminated(context.Background(), "i-c"); !ok || err != nil {
		t.Fatalf("i-c: %v, %v", ok, err)
	}
	r.at = t0.Add(11 * time.Second)
	if ok, err := r.c.Terminated(context.Background(), "i-b"); !ok || err != nil {
		t.Fatalf("retry: %v, %v", ok, err)
	}
	if calls != 2 {
		t.Fatalf("API called %d times", calls)
	}
}

func TestDepartureConfirmInternalTimeoutCached(t *testing.T) {
	r := newConfirmRig(&fakeEC2{err: context.DeadlineExceeded})
	for range 20 {
		_, _ = r.c.Terminated(context.Background(), "i-b")
	}
	if len(r.f.ids) != 1 {
		t.Fatalf("describe calls = %d, want 1", len(r.f.ids))
	}
}

// Cached and Refresh are the forward path's questions (#1765): a cached
// answer with no describe, no wait and no OnConfirmed, and one describe
// started in the background when nothing is cached or in flight.
func TestConfirmCachedAndRefresh(t *testing.T) {
	r := newConfirmRig(&fakeEC2{out: describe("111122223333", "i-b", types.InstanceStateNameTerminated)})
	done := make(chan struct{}, 4)
	r.c.afterRefresh = func() { done <- struct{}{} }
	var enrolled atomic.Int32
	r.c.OnConfirmed = func(context.Context, string) error { enrolled.Add(1); return nil }
	if yes, known := r.c.Cached("i-b"); yes || known {
		t.Fatalf("Cached before any describe = %v, %v", yes, known)
	}
	if len(r.f.ids) != 0 {
		t.Fatal("Cached made a describe")
	}
	r.c.Refresh("i-b")
	<-done
	if yes, known := r.c.Cached("i-b"); !yes || !known {
		t.Fatalf("Cached after Refresh = %v, %v, want terminated", yes, known)
	}
	r.c.Refresh("i-b") // cached: no describe, no goroutine
	r.c.Refresh("i-a") // this box: never asked
	r.c.Refresh("")
	if len(done) != 0 || len(r.f.ids) != 1 || enrolled.Load() != 0 {
		t.Fatalf("refreshes %d, describes %d, OnConfirmed %d; want 0, 1 and 0", len(done), len(r.f.ids), enrolled.Load())
	}
	r.at = r.at.Add(ConfirmPositiveTTL)
	if _, known := r.c.Cached("i-b"); known {
		t.Fatal("Cached answered past the answer's TTL")
	}
}

// A burst of Refresh calls, and one made while a describe is in flight,
// start one describe and one background worker.
func TestConfirmRefreshJoinsTheFlight(t *testing.T) {
	g := &gatedEC2{out: describe("111122223333", "i-b", types.InstanceStateNameRunning),
		entered: make(chan string, 4), release: make(chan struct{})}
	r := newConfirmRig(&fakeEC2{})
	r.c.API = func(context.Context, string) (EC2, error) { return g, nil }
	done := make(chan struct{}, 8)
	r.c.afterRefresh = func() { done <- struct{}{} }
	for range 6 {
		r.c.Refresh("i-b")
	}
	<-g.entered
	close(g.release)
	<-done
	if yes, known := r.c.Cached("i-b"); yes || !known || g.calls.Load() != 1 || len(done) != 0 {
		t.Fatalf("cached %v/%v after %d describes and %d more workers; want a running instance, 1 describe, 1 worker", yes, known, g.calls.Load(), len(done))
	}
}
