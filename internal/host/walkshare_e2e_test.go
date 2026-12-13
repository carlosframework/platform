//go:build linux

package host

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The shared record walk (fleet first reconcile, Task 5; "Fresh-read rules"
// in docs/superpowers/plans/2026-11-15-fleet-first-reconcile.md), witnessed
// on the two-box harness over a fake of the fleet store door: the store
// calls a first pass and a steady-state pass make, before and after, and
// that every leg the rules mark "no" still reads the bucket itself. The door
// has no latency: every count comes from its op log, never from a clock.

// walkWorld is one fleet box (pi-1) over a door-shaped store, armed as the
// agent arms a fleet box, with n-1 instances on each box and one more
// created while pi-1 is "stopped" (last), as in the startup measurement.
type walkWorld struct {
	w     *fleetWorld
	b     *fleetBox
	door  *slowDoor
	legs  *passLegs
	judge *provision.LifetimeJudge
	pub   ed25519.PublicKey
	last  string
	d     *fastDeps // the loop's, from boot
	now   time.Time // the loop's clock, for its ticks
}

func newWalkWorld(t *testing.T, n int) *walkWorld {
	t.Helper()
	ctx := context.Background()
	t.Setenv("CARLOS_DATA_DIR", t.TempDir()) // the plans pass writes its plan-copies file there
	w := newFleetWorld(t, fleetOpts{})
	b := w.pi1
	relPub, relPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfgKey, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"CARLOS_RELEASE_PUBKEY": base64.StdEncoding.EncodeToString(relPub),
		"CARLOS_SECRETS_KEY":    cfgKey,
	}
	getenv := func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return b.getenv(k)
	}
	if err := apppolicy.PutIfMatch(ctx, w.store, relPriv, apppolicy.Policy{V: 1, Account: w.acct, App: "shop", Revision: 1,
		SignedAt: time.Now().UTC()}, ""); err != nil {
		t.Fatal(err)
	}
	host := func(i int) string { return fmt.Sprintf("m%02d.example.com", i) }
	for i := 0; i < 2*(n-1); i++ {
		w.create(host(i))
	}
	b.mustReconcile()
	last := host(2 * (n - 1))
	w.create(last)
	if rec := w.record(last); rec.FleetBox != b.label {
		t.Fatalf("fixture: %s landed on %q, want %s", last, rec.FleetBox, b.label)
	}

	judge := newBoxJudge(getenv)
	if judge == nil {
		t.Fatal("fixture: no lifetime judge, as a claims-off fleet box has")
	}
	armMeasuredBox(t, b, getenv, judge)
	door := &slowDoor{inner: w.store, acct: w.acct}
	if storeExts(door) != doorShape {
		t.Fatal("fixture: the fake door is not the fleet door's shape")
	}
	pub, err := release.ParsePublicKey(getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(getenv("CARLOS_SECRETS_KEY"), "CARLOS_SECRETS_KEY")
	if err != nil {
		t.Fatal(err)
	}
	legs := &passLegs{store: door, reg: b.reg, pub: pub, optDir: t.TempDir(), keys: appconfigtest.Keys(t, priv, nil), dd: b.dd,
		cfg: func() provision.ReconcileConfig {
			c := BoxProvisionConfig(b.reg, getenv, judge, nil)
			c.Lifetimes = &provision.LifetimeIndex{}
			c.Layout = flatLayout
			return c
		}}
	// The runs worker, armed so the runs boot pass reads the records as it
	// does on a fleet box (no record carries a run here, so it acts on none).
	prevRuns := armedRuns.Load()
	t.Cleanup(func() { armedRuns.Store(prevRuns) })
	rw := newRunsWorker(door, b.reg.Get, nil, b.dd, b.label, "boot-walk-test")
	rw.judge = judge
	armedRuns.Store(rw)
	return &walkWorld{w: w, b: b, door: door, legs: legs, judge: judge, pub: pub, last: last, now: time.Unix(1762382167, 0)}
}

// boot runs fastBoot's start as the agent does (the views, the seeds
// beside the first tick, the boot full pass on the first tick) with the
// production offline view and runs boot pass, the rest of the seeds' steps
// swapped out. afterOffline, when set, runs right after the offline view's
// walk, before the first tick. It returns the door ops from the start to
// ready, and the index in them where afterOffline returned.
func (ww *walkWorld) boot(t *testing.T, afterOffline func()) (ops []doorOp, afterMark int) {
	t.Helper()
	offline, runs := bootOfflineView, bootRunsPass
	swapBootSteps(t)
	bootRunsPass = runs
	bootOfflineView = func(ctx context.Context, s release.Store) {
		offline(ctx, s)
		if afterOffline != nil {
			afterOffline()
		}
		afterMark = ww.door.mark()
	}
	mem := newRestartMemory()
	mem.pub = ww.pub
	due := &atomic.Bool{}
	requestBootFullPass(nil, due) // a fleet box: no record view
	ww.d = &fastDeps{reg: ww.b.reg, store: ww.door, pub: ww.pub, optDir: ww.legs.optDir, fullPass: ww.legs.full, fullDue: due}
	fb := &fastBoot{reg: ww.b.reg, viewStore: ww.door, seedStore: ww.door, dd: ww.b.dd,
		restartMem: mem, wakeMem: newSidecarWakeMemory(false),
		restartGain: func(context.Context, time.Time) {}, restartLeg: func(context.Context) {}, wakeLeg: func(context.Context) {}}
	from := ww.door.mark()
	ctx := provision.WithLifetimes(context.Background(), ww.judge)
	ready := fb.start(ctx, ww.d, func(ctx context.Context) {
		<-ww.d.serialAfter // an unheld first tick: the request baselines have read
		fastTick(ctx, ww.d, ww.now)
	})
	ready() // waits for the seeds, the runs boot pass among them
	return ww.door.between(from, ww.door.mark()), afterMark - from
}

// tick is the loop's next tick, 2 s after the last.
func (ww *walkWorld) tick() []doorOp {
	ww.now = ww.now.Add(2 * time.Second)
	from := ww.door.mark()
	fastTick(provision.WithLifetimes(context.Background(), ww.judge), ww.d, ww.now)
	return ww.door.between(from, ww.door.mark())
}

// pass is one steady-state full pass; it returns its door ops.
func (ww *walkWorld) pass() []doorOp {
	from := ww.door.mark()
	ww.legs.full(provision.WithLifetimes(context.Background(), ww.judge))
	return ww.door.between(from, ww.door.mark())
}

// walkCalls is what a record walk costs at the door: whole apps/ listings
// (each the account's whole subtree), accounts/ listings, record GETs and
// incarnation slot GETs.
type walkCalls struct{ trees, accounts, records, slots int }

func (ww *walkWorld) calls(ops []doorOp) walkCalls {
	var c walkCalls
	for _, o := range ops {
		switch {
		// A walk for instance records. Over the door that is its own walk
		// (listDoorApps, #1682), which lists every app's instances/ and so
		// shop's, the app every world has; listed whole, it is List("apps/").
		// The sidecar scan's walk is its own over the door (one sub per
		// listing) and is not counted here: these tests are about who
		// shares the instance listing.
		case o.op == opList && (o.key == "apps/" || o.key == "apps/"+ww.w.acct+"/shop/instances/"):
			c.trees++
		case o.op == opList && o.key == "accounts/":
			c.accounts++
		case o.op == opGet && strings.HasPrefix(o.key, "apps/"+ww.w.acct+"/") && strings.Contains(o.key, "/instances/"):
			c.records++
		case o.op == opGet && strings.HasPrefix(o.key, "control/host-incarnations/"):
			c.slots++
		}
	}
	return c
}

func gotKey(ops []doorOp, op storeOp, key string) bool {
	for _, o := range ops {
		if o.op == op && o.key == key {
			return true
		}
	}
	return false
}

// putRecord writes a record of app for host straight to the bucket,
// labelled for pi-1 and with no serial bump: a writer that skips the bump
// (a direct-bucket write), or one more app's record in a sized fixture.
func (ww *walkWorld) putRecord(t *testing.T, app, host string) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.TrimSuffix(host, ".example.com"), App: app,
		Account: ww.w.acct, Region: "fleet/" + fleetName, Channel: "edge", CreatedAt: time.Now().UTC(), CreatedBy: fleetAddr,
		FleetBox: ww.b.label, FleetBoxAt: time.Now().UTC().Format(time.RFC3339)}
	if err := provision.EnsureAssetGen(&rec); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateRecord(context.Background(), ww.w.store, rec); err != nil {
		t.Fatal(err)
	}
}

// grow adds apps more apps of perApp records each, and junk objects that
// are not records (release artifacts, log chunks) under each, as a big
// account's apps/ subtree holds.
func (ww *walkWorld) grow(t *testing.T, apps, perApp, junk int) {
	t.Helper()
	ctx := context.Background()
	for a := 0; a < apps; a++ {
		app := fmt.Sprintf("app%02d", a)
		for r := 0; r < perApp; r++ {
			ww.putRecord(t, app, fmt.Sprintf("%s-r%d.example.com", app, r))
		}
		for j := 0; j < junk; j++ {
			key := fmt.Sprintf("apps/%s/%s/releases/v%d/artifact.tar", ww.w.acct, app, j)
			if _, err := ww.w.store.Put(ctx, key, []byte("x"), ""); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestSharedWalkStoreCallsPerPass counts the store calls of a fleet box's
// first pass (arming, the runs boot pass and the boot full pass on a real
// unheld first tick) and of a steady-state full pass, before (sharing off)
// and after, for a small account (one app), a mid one (~20 apps) and a big
// one (many apps, many non-record objects): whole-tree and accounts
// listings, record GETs across every app, slot GETs. Nothing goes up for
// any size, and the instance walks go from 4 to 2 (first) and stay at 2
// (steady state). Before the door had its own walk (#1682) the sidecar
// scan shared the whole apps/ listing too, and the counts were 5 to 2 and
// 3 to 2; over the door it walks sidecars/ per app, which is not counted.
func TestSharedWalkStoreCallsPerPass(t *testing.T) {
	sizes := []struct {
		name               string
		apps, perApp, junk int
	}{
		{"small", 0, 0, 0}, // shop alone
		{"mid", 19, 1, 2},  // shop and 19 more apps
		{"big", 39, 2, 30}, // shop and 39 more, 1,170 non-record objects
	}
	for _, size := range sizes {
		t.Run(size.name, func(t *testing.T) {
			type run struct{ first, steady walkCalls }
			measure := func(shared bool) run {
				withWalkSharing(t, shared)
				ww := newWalkWorld(t, 3)
				ww.grow(t, size.apps, size.perApp, size.junk)
				first, _ := ww.boot(t, nil)
				if ww.b.row(ww.last) == nil {
					t.Fatalf("shared=%v: the boot pass did not mint %s", shared, ww.last)
				}
				return run{first: ww.calls(first), steady: ww.calls(ww.pass())}
			}
			before, after := measure(false), measure(true)
			t.Logf("first pass:  before %+v, after %+v", before.first, after.first)
			t.Logf("steady pass: before %+v, after %+v", before.steady, after.steady)
			if min := 4 + size.apps*size.perApp; after.steady.records < min {
				t.Fatalf("the steady pass read %d records, want every app's (at least %d)", after.steady.records, min)
			}
			for _, c := range []struct {
				name          string
				before, after walkCalls
				trees         [2]int
			}{
				{"first", before.first, after.first, [2]int{4, 2}},
				{"steady", before.steady, after.steady, [2]int{2, 2}},
			} {
				if c.before.trees != c.trees[0] || c.after.trees != c.trees[1] {
					t.Errorf("%s pass: whole apps/ listings before %d after %d, want %d and %d", c.name, c.before.trees, c.after.trees, c.trees[0], c.trees[1])
				}
				if c.after.accounts > c.before.accounts || c.after.records > c.before.records || c.after.slots > c.before.slots || c.after.trees > c.before.trees {
					t.Errorf("%s pass: a store call went up: before %+v, after %+v", c.name, c.before, c.after)
				}
				if c.after.accounts != c.after.trees {
					t.Errorf("%s pass: %d accounts/ listings for %d walks", c.name, c.after.accounts, c.after.trees)
				}
			}
		})
	}
}

// TestSharedWalkBumpDuringBootWalkListsAgain is the serial check's witness
// (Fable round 1, P2-1): a record created and its bump made after the boot
// walk began, before an unheld first tick, is not in the boot listing, and
// the first tick seeds that bump. The boot walk is burned, so the first
// tick's pass lists for itself and mints the record, rather than leaving it
// to the instances floor.
func TestSharedWalkBumpDuringBootWalkListsAgain(t *testing.T) {
	withWalkSharing(t, true)
	ww := newWalkWorld(t, 2)
	late := "bumped.example.com"
	ops, mark := ww.boot(t, func() {
		ww.putRecord(t, "shop", late)
		if err := release.BumpSerial(context.Background(), ww.w.store, time.Now()); err != nil {
			t.Fatal(err)
		}
	})
	if got := ww.calls(ops[mark:]).trees; got != 2 {
		t.Errorf("after the offline view the boot listed the whole tree %d times, want 2 (its own reconcile, moves)", got)
	}
	if ww.b.row(late) == nil {
		ww.tick() // the second tick, at most
		if ww.b.row(late) == nil {
			t.Fatalf("%s, created and bumped during the boot walk, was not minted by the first or second tick", late)
		}
		t.Errorf("%s was minted by the second tick, want the first", late)
	}
}

// TestSharedWalkMovesPassListsItself is the moves pass's witness (rule:
// it acts only on its own walk, S3 change-index §4.3): a record created
// after the pass's shared walk, before the moves pass, is listed and read by
// the moves pass. The pass lists the whole tree once for reconcile and the
// sidecar scan, and once more for the moves pass. The record is minted by
// the next pass: nothing carries over.
func TestSharedWalkMovesPassListsItself(t *testing.T) {
	withWalkSharing(t, true)
	ww := newWalkWorld(t, 2)
	ww.boot(t, nil)

	prevHook := passAfterReconcileHook
	t.Cleanup(func() { passAfterReconcileHook = prevHook })
	var mark int
	var created string
	passAfterReconcileHook = func() {
		created = ww.createOnBox(t, "late2")
		mark = ww.door.mark()
	}
	from := ww.door.mark()
	ww.legs.full(provision.WithLifetimes(context.Background(), ww.judge))
	passAfterReconcileHook = prevHook
	end := ww.door.mark()
	beforeMoves, moves := ww.door.between(from, mark), ww.door.between(mark, end)

	if got := ww.calls(beforeMoves).trees; got != 1 {
		t.Errorf("reconcile and the sidecar scan listed the whole tree %d times, want 1", got)
	}
	if got := ww.calls(moves).trees; got != 1 {
		t.Errorf("the moves pass listed the whole tree %d times, want 1 (its own walk)", got)
	}
	key := provision.RecordKey(ww.w.acct, "shop", created)
	if !gotKey(moves, opGet, key) {
		t.Errorf("the moves pass did not read %s, created after the shared walk", key)
	}
	if ww.b.row(created) != nil {
		t.Fatalf("%s was minted by the pass whose reconcile ran before it existed", created)
	}
	ww.pass()
	if ww.b.row(created) == nil {
		t.Errorf("the next pass did not mint %s", created)
	}
}

// createOnBox creates instances until one lands on pi-1 and returns its
// host; the ones that land on pi-2 stay.
func (ww *walkWorld) createOnBox(t *testing.T, prefix string) string {
	t.Helper()
	for i := 0; i < 4; i++ {
		h := fmt.Sprintf("%s%d.example.com", prefix, i)
		if rec := ww.w.create(h); rec.FleetBox == ww.b.label {
			return h
		}
	}
	t.Fatalf("no instance landed on %s", ww.b.label)
	return ""
}

// TestSharedWalkOfflineViewListsItself is the offline keep view's witness
// (rule: the keep view is always read from the bucket): handed a share that
// already holds a listing, it lists the bucket again and reads a record
// created after that listing. A leg that may reuse the share (the boot
// reader) does not see that record: the share is what the view must not
// take.
func TestSharedWalkOfflineViewListsItself(t *testing.T) {
	withWalkSharing(t, true)
	ww := newWalkWorld(t, 2)
	ctx := provision.WithLifetimes(context.Background(), ww.judge)
	share := provision.NewWalkShare()
	if _, _, err := provision.ListAllRecordsStrictJudgedShared(ctx, ww.door, ww.judge, share); err != nil {
		t.Fatal(err)
	}
	created := ww.createOnBox(t, "after")
	key := provision.RecordKey(ww.w.acct, "shop", created)

	from := ww.door.mark()
	refreshOfflineView(ctx, ww.door, armedOfflineView(), share)
	view := ww.door.between(from, ww.door.mark())
	if got := ww.calls(view).trees; got != 1 {
		t.Errorf("the offline view listed the whole tree %d times with a filled share, want 1", got)
	}
	if !gotKey(view, opGet, key) {
		t.Errorf("the offline view did not read %s, created after the share's listing", key)
	}

	from = ww.door.mark()
	if _, _, err := provision.ListAllRecordsStrictJudgedShared(ctx, ww.door, ww.judge, share); err != nil {
		t.Fatal(err)
	}
	reuse := ww.door.between(from, ww.door.mark())
	if ww.calls(reuse).trees != 0 || gotKey(reuse, opGet, key) {
		t.Errorf("control: a reader that takes the share listed %d times and read the late record: %v", ww.calls(reuse).trees, gotKey(reuse, opGet, key))
	}
}

// TestSharedWalkBootPassReadsEveryRecordItself is a reusing leg's witness:
// the boot pass takes the offline view's listing (no whole-tree listing for
// reconcile), but a record whose body changed after that listing (moved to
// another region) is read afresh and not minted, and a record created after
// it is left to the next pass, which lists for itself and mints it.
func TestSharedWalkBootPassReadsEveryRecordItself(t *testing.T) {
	withWalkSharing(t, true)
	ww := newWalkWorld(t, 2)
	var created string
	ops, mark := ww.boot(t, func() {
		ctx := provision.WithLifetimes(context.Background(), ww.judge)
		if err := provision.SetRecordRegion(ctx, ww.w.store, ww.w.acct, "shop", ww.last, "eu"); err != nil {
			t.Fatal(err)
		}
		created = "late.example.com" // written with no bump: the serial check keeps the boot walk
		ww.putRecord(t, "shop", created)
	})
	firstTick := ops[mark:]
	if got := ww.calls(firstTick).trees; got != 1 {
		t.Errorf("after the offline view the boot lists the whole tree %d times, want 1 (the moves pass)", got)
	}
	if !gotKey(firstTick, opGet, provision.RecordKey(ww.w.acct, "shop", ww.last)) {
		t.Errorf("the boot pass did not read %s itself", ww.last)
	}
	if ww.b.row(ww.last) != nil {
		t.Errorf("the boot pass minted %s from a body older than its own read", ww.last)
	}
	if ww.b.row(created) != nil {
		t.Errorf("the boot pass minted %s, which its shared listing does not hold", created)
	}
	if got := ww.calls(ww.pass()).trees; got != 2 {
		t.Errorf("the next pass listed the whole tree %d times, want 2 (reconcile, moves)", got)
	}
	if ww.b.row(created) == nil {
		t.Errorf("the next pass did not mint %s", created)
	}
}

// TestSharedWalkBootWalkNotTakenAfterAnotherReconcile is the epoch guard's
// witness (S3 change-index §4.3: a pass's listing is never older than the
// previous pass's): a reconcile that runs between the boot walk and the
// first tick makes the boot pass list for itself.
func TestSharedWalkBootWalkNotTakenAfterAnotherReconcile(t *testing.T) {
	withWalkSharing(t, true)
	ww := newWalkWorld(t, 2)
	ops, mark := ww.boot(t, func() {
		cfg := ww.legs.cfg()
		if err := reconcileSerializedWith(context.Background(), ww.door, ww.b.reg, cfg, nil); err != nil {
			t.Fatal(err)
		}
	})
	firstTick := ops[mark:]
	if got := ww.calls(firstTick).trees; got != 2 {
		t.Errorf("the boot pass listed the whole tree %d times after another reconcile, want 2 (its reconcile, moves)", got)
	}
	if ww.b.row(ww.last) == nil {
		t.Errorf("%s not minted", ww.last)
	}
}
