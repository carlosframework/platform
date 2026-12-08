package authority

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/release"
)

// The request budget (§10, Paul's rule of 2026-10-25): a gateway's bucket
// calls on a day are 1,440 authority GETs, one per tick whatever the
// answer, 144 to 1,440 heartbeat PUTs, and nothing else. budgetBucket
// counts every underlying request, the store's own change-index calls
// included, so the counts are what the real bucket would bill.

// budgetTicks is one day of ticks at ReadInterval.
const budgetTicks = 1440

// The budget fixture's second shopacct app, and the app the enable test
// adds to otheracct.
var (
	budgetBlog   = inference.Parent{Account: "shopacct", App: "blog", Incarnation: "2222222222222222"}
	budgetNewApp = inference.Parent{Account: "otheracct", App: "blog", Incarnation: "3333333333333333"}
	genE, genF   = "eeeeeeeeeeeeeeee", "ffffffffffffffff"
)

// budgetObject is three enabled apps in two accounts (shopacct's shop and
// blog, otheracct's shop), each account with a currency and one credit,
// for testBox.
func budgetObject(t *testing.T) Object {
	t.Helper()
	o := fixture()
	o.GatewayBox = testBox
	app := func(p inference.Parent, gen string) App {
		return App{Account: p.Account, App: p.App, Incarnation: p.Incarnation,
			Credentials: []Credential{{Generation: gen, Hash: strings.Repeat(gen[:1], 64)}}}
	}
	o.Apps = []App{app(shopParent, genA), app(budgetBlog, genE), app(otherParent, genD)}
	o.Accounts = map[string]AccountState{"shopacct": {Currency: "eur"}, "otheracct": {Currency: "usd"}}
	o.Credits = []Credit{
		credit(fixID1, "shopacct", "eur", 10_000_000, t0.Add(-48*time.Hour)),
		credit(fixID2, "otheracct", "usd", 5_000_000, t0.Add(-24*time.Hour)),
	}
	mustValid(t, o)
	return o
}

// newBudgetHarness is a harness on a budgetBucket: the Reader's Bucket is
// b.wrap, the publisher writes through b.pub, and one flight is live on
// each of the fixture's three parents.
func newBudgetHarness(t *testing.T) (*harness, *budgetBucket) {
	t.Helper()
	b := newBudgetBucket(t)
	_, priv := testKey(1)
	h := &harness{
		t:      t,
		clock:  newFakeClock(at(0)),
		bucket: b.wrap,
		state:  newFakeState(),
		cut:    newFakeCutter(shopParent, budgetBlog, otherParent),
		pub:    newTestPublisher(t, priv, newDirWriter(b.pub)),
		obj:    budgetObject(t),
	}
	h.r = h.newReader()
	return h, b
}

// budgetDay is one day of Run, as runBudgetDay saw it.
type budgetDay struct {
	writes []int // the minutes whose tick wrote the heartbeat
}

// runBudgetDay runs Run in a goroutine for one day: tick m at minute m,
// for m = 1 to 1,440, on the injected tick channel (Run's first tick is
// at once), each acknowledged through afterTick. There is no sleep.
//
// before(m) runs before the clock moves to at(m); after(m) runs once tick
// m is acknowledged, with the clock at at(m) and Run waiting for its next
// tick, so a publish there is "at minute m" and the tick at m+1 reads it.
// Either may be nil.
//
// Every tick must attempt exactly one GET at Key (forwarded or failed),
// at most one heartbeat PUT, and leave b.diff() empty.
func runBudgetDay(t *testing.T, h *harness, b *budgetBucket, before, after func(m int)) budgetDay {
	t.Helper()
	ticks := make(chan time.Time)
	acks := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.r.ticks = ticks
	h.r.afterTick = func() {
		select {
		case acks <- struct{}{}:
		case <-ctx.Done():
		}
	}
	done := make(chan struct{})
	var day budgetDay
	for m := 1; m <= budgetTicks; m++ {
		if before != nil {
			before(m)
		}
		now := at(minutes(m))
		h.clock.Set(now)
		gets, puts, wrote := b.wrap.attempts("get", Key), b.wrap.attempts("put", hbKey), b.wrap.count("put", hbKey)
		if m == 1 {
			go func() {
				defer close(done)
				h.r.Run(ctx, h.cut)
			}()
		} else {
			ticks <- now
		}
		recv(t, acks)
		if n := b.wrap.attempts("get", Key) - gets; n != 1 {
			t.Fatalf("tick %d attempted %d GETs at %s, want 1", m, n, Key)
		}
		if n := b.wrap.attempts("put", hbKey) - puts; n > 1 {
			t.Fatalf("tick %d attempted %d heartbeat PUTs, want at most 1", m, n)
		}
		if b.wrap.count("put", hbKey) > wrote {
			day.writes = append(day.writes, m)
		}
		if d := b.diff(); len(d) != 0 {
			t.Fatalf("tick %d: the store's requests differ from the Reader's: %v", m, d)
		}
		if after != nil {
			after(m)
		}
	}
	cancel()
	recv(t, done)
	return day
}

// wantOnlyBudgetKeys requires that the Reader's forwarded calls are GETs
// at Key, at most one GET at its heartbeat key, and PUTs at its heartbeat
// key; that the store made no LIST or Delete in any class; and that no
// change index exists, nor could: neither key is in a change scope.
func wantOnlyBudgetKeys(t *testing.T, b *budgetBucket) {
	t.Helper()
	for k, n := range b.wrap.forwarded() {
		switch k {
		case countKey{"get", Key}, countKey{"put", hbKey}:
		case countKey{"get", hbKey}:
			if n > 1 {
				t.Fatalf("%d GETs at %s, want at most 1", n, hbKey)
			}
		default:
			t.Fatalf("the Reader made %d %s calls at %s, outside the budget", n, k.op, k.key)
		}
	}
	for _, op := range []string{"ListObjectsV2", "DeleteObject", "DeleteObjects"} {
		for _, c := range budgetClasses {
			if n := b.gw.Requests.Get(op, c); n != 0 {
				t.Fatalf("the store made %d %s in class %s", n, op, c)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(b.root, filepath.FromSlash(release.ChangeIndexKey))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s exists (or stat failed: %v)", release.ChangeIndexKey, err)
	}
	for _, k := range []string{Key, hbKey} {
		if scope, ok := release.ChangeScope(k); ok {
			t.Fatalf("%s is in change scope %s", k, scope)
		}
	}
}

// wantPutsInBudget requires §10's heartbeat PUT row: 144 to 1,440 a day.
func wantPutsInBudget(t *testing.T, b *budgetBucket) int {
	t.Helper()
	n := b.wrap.count("put", hbKey)
	if n < budgetTicks/10 || n > budgetTicks {
		t.Fatalf("%d heartbeat PUTs in a day, want 144 to 1,440", n)
	}
	return n
}

// wantWriteGaps requires the heartbeat gap rule over the day: consecutive
// writes HeartbeatMinGap to HeartbeatMaxGap apart, and the last write no
// more than HeartbeatMaxGap before the day's last tick.
func wantWriteGaps(t *testing.T, writes []int) {
	t.Helper()
	if len(writes) == 0 || writes[0] != 1 {
		t.Fatalf("heartbeat writes %v: the first tick did not write", writes)
	}
	for i, w := range writes {
		next, last := budgetTicks, i+1 == len(writes)
		if !last {
			next = writes[i+1]
		}
		gap := minutes(next - w)
		if gap > HeartbeatMaxGap || !last && gap < HeartbeatMinGap {
			t.Fatalf("heartbeat writes at minutes %d and %d are %v apart", w, next, gap)
		}
	}
}

// foldCount is the fold's State calls so far.
func foldCount(s *fakeState) int { return s.count("EnsureAccountCurrency") + s.count("ApplyCredit") }

// resign publishes h.obj at minute m on the quiet day's 15-minute
// schedule: minute 0 before the day and every 15 minutes up to 1,425, 96
// publishes in all. A re-sign changes nothing but the revision and times.
func resign(h *harness, m int) {
	if m%15 == 0 && m < budgetTicks {
		h.pub.publish(h.obj, at(minutes(m)))
	}
}

// TestBudgetFixtureSeesInternalRequests is the fixture's own witness: a
// Put inside a change scope makes the store's index GET and CAS PUT,
// which the wrapper never sees, so diff reports them; a Put at the
// heartbeat key makes none.
func TestBudgetFixtureSeesInternalRequests(t *testing.T) {
	ctx := context.Background()
	t.Run("change scope", func(t *testing.T) {
		b := newBudgetBucket(t)
		const k = "control/certs/x.json"
		if _, ok := release.ChangeScope(k); !ok {
			t.Fatalf("%s is in no change scope; the witness needs one", k)
		}
		if _, err := b.wrap.Put(ctx, k, []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
		d := b.diff()
		if len(d) == 0 {
			t.Fatal("diff is empty after a Put the change index bumped for")
		}
		for _, want := range []string{"GetObject control: store 1, wrapper 0", "PutObject control: store 2, wrapper 1"} {
			if !slices.Contains(d, want) {
				t.Fatalf("diff %q lacks %q", d, want)
			}
		}
	})
	t.Run("heartbeat key", func(t *testing.T) {
		b := newBudgetBucket(t)
		if _, err := b.wrap.Put(ctx, HeartbeatKey("box-1"), []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
		if d := b.diff(); len(d) != 0 {
			t.Fatalf("diff %q after a Put in no change scope, want empty", d)
		}
		if n := b.gw.Requests.Get("PutObject", "control"); n != 1 {
			t.Fatalf("store PUTs %d, want 1", n)
		}
	})
}

// TestRequestBudgetQuietDay (§10): a day of re-signs and nothing else
// costs exactly 1,440 GETs at Key and 144 to 1,440 heartbeat PUTs, and
// no other request, the store's own included.
func TestRequestBudgetQuietDay(t *testing.T) {
	h, b := newBudgetHarness(t)
	resign(h, 0)
	var refolds []int // the fold's State calls on each tick that saw a new revision
	var folds int
	day := runBudgetDay(t, h, b, func(int) { folds = foldCount(h.state) }, func(m int) {
		h.wantServing(nil)
		n := foldCount(h.state) - folds
		switch {
		case m%15 == 1: // the tick after a re-sign: a new revision, folded again (F20)
			refolds = append(refolds, n)
		case n != 0:
			t.Fatalf("tick %d made %d fold calls with no new revision", m, n)
		}
		resign(h, m)
	})

	if n := b.wrap.count("get", Key); n != budgetTicks {
		t.Fatalf("%d GETs at %s, want %d", n, Key, budgetTicks)
	}
	if n := b.wrap.count("get", hbKey); n > 1 {
		t.Fatalf("%d GETs at %s, want at most 1", n, hbKey)
	}
	puts := wantPutsInBudget(t, b)
	wantOnlyBudgetKeys(t, b)
	wantWriteGaps(t, day.writes)
	if d := b.diff(); len(d) != 0 {
		t.Fatalf("the store's requests differ from the Reader's: %v", d)
	}
	if h.pub.rev != 96 {
		t.Fatalf("%d publishes, want 96", h.pub.rev)
	}
	for _, op := range budgetOps {
		for _, c := range budgetClasses {
			want := 0
			if op == "PutObject" && c == "control" {
				want = 96
			}
			if n := b.pub.Requests.Get(op, c); n != want {
				t.Fatalf("publisher: %d %s in class %s, want %d", n, op, c, want)
			}
		}
	}
	if len(refolds) != 96 || slices.Min(refolds) != slices.Max(refolds) {
		t.Fatalf("fold calls per refold %v, want 96 equal counts", refolds)
	}
	t.Logf("quiet day: %d GETs at %s, %d heartbeat PUTs, %d heartbeat GETs, %d fold State calls per refold",
		b.wrap.count("get", Key), Key, puts, b.wrap.count("get", hbKey), refolds[0])
}

// TestRequestBudgetCreditAndEnable: the quiet day, plus a credit at
// minute 300 and a new app at minute 600, each in that minute's publish.
// The GETs stay at 1,440, the credit applies once, the app resolves at
// the next tick, and the heartbeat writes that carry them keep the gaps.
func TestRequestBudgetCreditAndEnable(t *testing.T) {
	h, b := newBudgetHarness(t)
	rs := recordFold(h)
	idNew := strings.Repeat("4", 32)
	resign(h, 0)
	day := runBudgetDay(t, h, b, nil, func(m int) {
		h.wantServing(nil)
		if got, want := rs.timesApplied(idNew), min(max(m-300, 0), 1); got != want {
			t.Fatalf("after tick %d the new credit was applied %d times, want %d", m, got, want)
		}
		if _, ok := h.r.AppCredential(budgetNewApp.Account, budgetNewApp.App, genF); ok != (m >= 601) {
			t.Fatalf("after tick %d the new app's key resolves: %v", m, ok)
		}
		if m == 301 || m == 601 {
			hb, err := DecodeHeartbeat(hbKey, b.peek(t, hbKey))
			if err != nil {
				t.Fatal(err)
			}
			if !hb.WrittenAt.Equal(at(minutes(m))) || hb.AuthorityRevision != h.pub.rev {
				t.Fatalf("tick %d did not write its heartbeat: written %v, revision %d of %d",
					m, hb.WrittenAt, hb.AuthorityRevision, h.pub.rev)
			}
			if m == 301 && !slices.Contains(hb.CreditsApplied["shopacct"], idNew) {
				t.Fatalf("the tick-301 heartbeat lacks the credit: %v", hb.CreditsApplied)
			}
		}
		switch m {
		case 300:
			h.obj.Credits = append(slices.Clone(h.obj.Credits), credit(idNew, "shopacct", "eur", 3_000_000, at(minutes(m))))
			mustValid(t, h.obj)
		case 600:
			h.obj.Apps = append(slices.Clone(h.obj.Apps), App{
				Account: budgetNewApp.Account, App: budgetNewApp.App, Incarnation: budgetNewApp.Incarnation,
				Credentials: []Credential{{Generation: genF, Hash: strings.Repeat("f", 64)}},
			})
			mustValid(t, h.obj)
		}
		resign(h, m) // 300 and 600 are re-sign minutes: their publish carries the change
	})

	if n := b.wrap.count("get", Key); n != budgetTicks {
		t.Fatalf("%d GETs at %s, want %d", n, Key, budgetTicks)
	}
	if rs.timesApplied(idNew) != 1 {
		t.Fatalf("the new credit was applied %d times, want 1", rs.timesApplied(idNew))
	}
	h.wantBalance("shopacct", 13_000_000)
	for _, m := range []int{301, 601} {
		if !slices.Contains(day.writes, m) {
			t.Fatalf("tick %d wrote no heartbeat; writes %v", m, day.writes)
		}
	}
	wantWriteGaps(t, day.writes)
	puts := wantPutsInBudget(t, b)
	wantOnlyBudgetKeys(t, b)
	if d := b.diff(); len(d) != 0 {
		t.Fatalf("the store's requests differ from the Reader's: %v", d)
	}
	t.Logf("credit and enable: %d heartbeat PUTs", puts)
}

// TestRequestBudgetBucketDown: the bucket fails from minute 100 to
// minute 130, reads and writes alike, so the last good read is at minute
// 99. Each tick still attempts one GET (and at most one heartbeat PUT):
// no retry storm. Serving holds through minute 114, exactly 15 minutes,
// fails just after it, everything is cut at minute 115, and service
// resumes at the first good read, at minute 131.
func TestRequestBudgetBucketDown(t *testing.T) {
	h, b := newBudgetHarness(t)
	// Every cut but the no-op "authority" walk each install makes, with
	// the clock at its walk.
	var cutAt []time.Time
	h.cut.setHook(func(reason string) {
		if reason != "authority" {
			cutAt = append(cutAt, h.clock.Now())
		}
	})
	resign(h, 0)
	day := runBudgetDay(t, h, b, func(m int) {
		switch {
		case m >= 100 && m <= 130:
			b.wrap.failNextN("get", 1)
			b.wrap.failNextN("put", 1)
		case m == 131:
			b.wrap.failNextN("get", 0)
			b.wrap.failNextN("put", 0)
		}
	}, func(m int) {
		lease := h.cut.calls("lease")
		switch {
		case m < 115:
			h.wantServing(nil)
			if len(lease) != 0 || len(h.cut.live()) != 3 {
				t.Fatalf("after tick %d: lease cuts %v, live %v", m, lease, h.cut.live())
			}
		case m <= 130:
			h.wantServing(ErrLeaseLapsed)
		default:
			h.wantServing(nil)
		}
		switch m {
		case 99:
			if !h.lastOK().Equal(at(minutes(99))) {
				t.Fatalf("last good read at %v, want minute 99", h.lastOK())
			}
		case 114: // exactly 15 minutes: still serving; one nanosecond later, not
			if err := h.r.servingOf(h.r.snap.Load(), at(minutes(114)).Add(time.Nanosecond)); !errors.Is(err, ErrLeaseLapsed) {
				t.Fatalf("Serving at minute 114 + 1ns = %v, want ErrLeaseLapsed", err)
			}
		case 115:
			if len(lease) != 1 || len(lease[0].parents) != 3 || len(h.cut.live()) != 0 {
				t.Fatalf("at minute 115: lease cuts %v, live %v; want one cut of all three", lease, h.cut.live())
			}
			if len(cutAt) != 1 || !cutAt[0].Equal(at(minutes(115))) {
				t.Fatalf("cuts at %v, want one at minute 115", cutAt)
			}
		case 131:
			if !h.lastOK().Equal(at(minutes(131))) || h.held() != h.pub.rev {
				t.Fatalf("at minute 131: last good read %v, revision %d of %d", h.lastOK(), h.held(), h.pub.rev)
			}
		}
		if m > 115 && len(lease) != 1 {
			t.Fatalf("after tick %d: %d lease cuts, want 1", m, len(lease))
		}
		resign(h, m)
	})

	if n, f := b.wrap.count("get", Key), b.wrap.failedCount("get", Key); n+f != budgetTicks || f != 31 {
		t.Fatalf("GETs at %s: %d forwarded and %d failed, want %d and 31", Key, n, f, budgetTicks-31)
	}
	if f := b.wrap.failedCount("put", hbKey); f == 0 || f > 31 {
		t.Fatalf("%d heartbeat PUTs failed in the outage, want 1 to 31", f)
	}
	if len(cutAt) != 1 {
		t.Fatalf("%d cuts in the day, want the one lease cut", len(cutAt))
	}
	for _, c := range h.cut.calls("authority") {
		if len(c.parents) != 0 {
			t.Fatalf("an authority cut took %v", c.parents)
		}
	}
	puts := wantPutsInBudget(t, b)
	wantOnlyBudgetKeys(t, b)
	if d := b.diff(); len(d) != 0 {
		t.Fatalf("the store's requests differ from the Reader's: %v", d)
	}
	t.Logf("bucket down: %d heartbeat PUTs landed, %d failed; %d writes", puts, b.wrap.failedCount("put", hbKey), len(day.writes))
}
