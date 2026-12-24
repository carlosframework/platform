//go:build linux

package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Which copy of the database an instance starts from after an offline move
// (movesoffline_place.go), over the landing world: the real sealer, real
// registries, real litestream replicas and leasetest's S3 server. The source
// has twenty rows at the seal.

// ownLoc and stagedLoc are the two places a copy can be in data-uk: the
// host's own location and the move's staging prefix.
func ownLoc() string    { return activator.HibernatePrefix(sealPrefix, offHost) + "/" }
func stagedLoc() string { return moves.OfflineReplicaPrefix(offHost, offID) }

// archiveKeys is keysOf m without the staged replica's: the objects of the
// move's sealed archive.
func archiveKeys[V any](m map[string]V) []string {
	return slices.DeleteFunc(keysOf(m), func(k string) bool { return strings.Contains(k, "/replica/") })
}

// s3Log records every operation the fake S3 serves from now on, and fails
// the ones fail picks.
type s3Log struct {
	mu   sync.Mutex
	ops  []string
	fail func(op, key string) error
}

func (lw *landWorld) watchS3(fail func(op, key string) error) *s3Log {
	l := &s3Log{fail: fail}
	lw.sw.fake.FailOn = func(op, key string) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.ops = append(l.ops, op+" "+key)
		if l.fail != nil {
			return l.fail(op, key)
		}
		return nil
	}
	lw.t.Cleanup(func() { lw.sw.fake.FailOn = nil })
	return l
}

func (l *s3Log) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.ops
	l.ops = nil
	return out
}

// restoresIn is how many times ops read the replica through: a restore opens
// each LTX file of its plan once, from whichever copy it reads.
func restoresIn(ops []string) int {
	opened, most := map[string]int{}, 0
	for _, op := range ops {
		key, ok := strings.CutPrefix(op, "get ")
		if !ok || !strings.HasSuffix(key, ".ltx") {
			continue
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(key, stagedLoc()), ownLoc())
		opened[rel]++
		most = max(most, opened[rel])
	}
	return most
}

// rebuildTarget is the target box lost and built again under the same label:
// the same name, placement and environment, with an empty registry, data
// directory and opt directory. What the old box published stays.
func (lw *landWorld) rebuildTarget() {
	lw.t.Helper()
	old := lw.uk
	lw.uk = lw.wd.box(old.name, old.region, old.env)
	lw.sw.uk = lw.uk
	if lw.uk.dd == old.dd || lw.uk.row(offHost) != nil {
		lw.t.Fatal("fixture: the rebuilt box is not empty")
	}
	lw.ukEB.DataDir, lw.ukEB.OptDir = lw.uk.dd, lw.uk.opt
	lw.arm(lw.uk)
}

// olderStay leaves what an earlier residence of the host left in data-uk: a
// replica of five rows, and its build state.
func (lw *landWorld) olderStay() {
	t := lw.t
	t.Helper()
	db := filepath.Join(t.TempDir(), offHost+".db")
	lw.sw.writeRows(lw.uk, db, 0, 5, false)
	lw.replicate(db)
	lw.s3.f.Put(sealUK, ownLoc()+"build-state.json", []byte(`{"schema":1,"host":"`+offHost+`","last_executed":"v0"}`))
	lw.stay = lw.s3.current(t, sealUK, ownLoc())
	if len(lw.stay) < 2 {
		t.Fatalf("fixture: the older stay is %v", keysOf(lw.stay))
	}
}

// replicate syncs the database at db to the host's own location in data-uk,
// under its lease, as a serving instance's stop does.
func (lw *landWorld) replicate(db string) { lw.replicateTo(db, ownLoc()) }

func (lw *landWorld) replicateTo(db, loc string) {
	t, ctx := lw.t, context.Background()
	t.Helper()
	rep, err := lease.ReplicateWithLease(ctx, db, sealUK, strings.TrimSuffix(loc, "/"), sealUKRegion)
	if err != nil {
		t.Fatal(err)
	}
	if err := rep.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rep.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

// wake is one wake's lease and restore on the target, through the real exec
// backend, and the rows the instance then has.
func (lw *landWorld) wake() int {
	lw.t.Helper()
	rows, fresh := lw.wakeAny()
	if fresh {
		lw.t.Fatal("the wake found no database, so the app would start with an empty one")
	}
	return rows
}

// wakeAny is wake where the instance may have no database anywhere: fresh
// says that the app would start with an empty one. It looks in the bucket and
// prefix the target's worker has now, as the box's own wake does.
func (lw *landWorld) wakeAny() (rows int, fresh bool) {
	t, ctx := lw.t, context.Background()
	t.Helper()
	rt := lw.uk.row(offHost)
	if rt == nil || registry.IsHold(rt.Status) {
		t.Fatalf("not open on the target: %+v (%+v)", rt, lw.report().Items)
	}
	cfg := lw.uk.w.cfg
	m, err := lease.NewS3Mirror(ctx, cfg.OwnBucketRegion, cfg.OwnBucketRegion)
	if err != nil {
		t.Fatal(err)
	}
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: activator.Config{Bucket: cfg.OwnBucket, Region: cfg.OwnBucketRegion, Prefix: cfg.OwnPrefix}, DataDir: lw.uk.dd, OptDir: lw.uk.opt, Mirror: m}
	l, err := eb.Acquire(ctx, *rt)
	if err != nil {
		t.Fatalf("the wake's lease: %v", err)
	}
	defer l.Release(ctx)
	if fresh, err = eb.Restore(ctx, *rt); err != nil {
		t.Fatalf("the wake's restore: %v", err)
	}
	if fresh {
		return 0, true
	}
	if err := lease.CheckDB(rt.DBPath); err != nil {
		t.Fatal(err)
	}
	return countRows(t, rt.DBPath), false
}

// serve wakes the opened instance and writes ten more rows there, all of
// them acknowledged by data-uk.
func (lw *landWorld) serve() {
	lw.t.Helper()
	if n := lw.wake(); n != 20 {
		lw.t.Fatalf("the first wake has %d rows, want the 20 the source had", n)
	}
	db := lw.uk.row(offHost).DBPath
	lw.sw.writeRows(lw.uk, db, 20, 30, false)
	lw.replicate(db)
}

// landAndOpen takes a sealed move to offline-open, without the target's own
// open pass.
func (lw *landWorld) landAndOpen() {
	lw.t.Helper()
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.wd.open()
}

// requireOpened: the row is ready and this box reports it opened, with every
// item OK and the source's files in place.
func (lw *landWorld) requireOpened() {
	t := lw.t
	t.Helper()
	if rt := lw.uk.row(offHost); rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("not opened: %+v (%+v)", rt, lw.report().Items)
	}
	r := lw.report()
	if ok, bad := r.ItemsOK(moves.OfflineOwnerLanding); r.Phase != moves.OfflinePhaseOpened || !ok {
		t.Fatalf("phase %s, not OK: %v", r.Phase, bad)
	}
	lw.requireSourceBytes()
}

// tickHeld is one tick in which the row may be held or open, but never open
// on a box without the files the move carried.
func (lw *landWorld) tickHeld() {
	t := lw.t
	t.Helper()
	lw.uk.reconcile()
	for _, step := range []func(){func() {}, lw.uk.pass} {
		step()
		rt := lw.uk.row(offHost)
		if rt != nil && !registry.IsHold(rt.Status) && !isDir(filepath.Join(lw.uk.dd, offHost)) {
			t.Fatalf("the row is %q on a box without the app's files", rt.Status)
		}
	}
	lw.uk.edges()
}

func (lw *landWorld) promoted() (moves.OfflinePromoted, bool) {
	lw.t.Helper()
	raw, _, err := lw.wd.s.Get(context.Background(), moves.OfflinePromotedKey(offHost, offID))
	if errors.Is(err, os.ErrNotExist) {
		return moves.OfflinePromoted{}, false
	}
	var p moves.OfflinePromoted
	if err != nil || json.Unmarshal(raw, &p) != nil {
		lw.t.Fatalf("the promoted record: %s %v", raw, err)
	}
	return p, true
}

// requirePromoted: the host's own location in data-uk is exactly what the
// seal staged, and its lease is free.
func (lw *landWorld) requirePromoted() {
	t := lw.t
	t.Helper()
	own := lw.sw.list(sealUK, ownLoc())
	if _, ok := own[ownLoc()+"lock.json"]; ok {
		t.Fatal("the location's lease was not released")
	}
	if err := sameListing(own, ownLoc(), lw.seal.Staged); err != nil {
		t.Fatalf("the location is not what the seal staged: %v", err)
	}
}

func (lw *landWorld) verifyDir() string {
	return moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkVerify)
}

// --- one restore, before open ----------------------------------------------

func TestLandingRestoresOnce(t *testing.T) {
	lw := newLandWorld(t)
	log := lw.watchS3(nil)
	lw.landAndOpen()
	lw.uk.tick()
	lw.requireOpened()
	if n := restoresIn(log.take()); n != 1 {
		t.Fatalf("the landing and the open restored the database %d times, want once", n)
	}
	if n := lw.wake(); n != 20 {
		t.Fatalf("the first wake has %d rows, want 20", n)
	}
	// The wake found the database in place: it read no replica, and looked
	// for no staged copy.
	for _, op := range log.take() {
		if strings.HasSuffix(op, ".ltx") || strings.Contains(op, " moves/") {
			t.Fatalf("the first wake made the request %q", op)
		}
	}
}

// The last report's db OK stands only while the file it vouches for is here.
func TestLandingRestoresAgainWhenTheFileIsGone(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	if err := os.RemoveAll(lw.verifyDir()); err != nil {
		t.Fatal(err)
	}
	lw.uk.tick()
	lw.requireLanded()
	if n := countRows(t, filepath.Join(lw.verifyDir(), "restored.db")); n != 20 {
		t.Fatalf("the restored file has %d rows, want 20", n)
	}
}

func TestLandingWritesNothingToTheHostsOwnLocation(t *testing.T) {
	for _, state := range []string{provision.OfflineLanding, provision.OfflineLanded} {
		t.Run(state, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.olderStay()
			if state == provision.OfflineLanding {
				lw.promote("v2") // the release item fails, so the move stays landing
			}
			lw.flipAndLand(2)
			if got := lw.state(); got != state {
				t.Fatalf("fixture: state %s (%+v)", got, lw.report().Items)
			}
			if !lw.report().Items["db"].OK {
				t.Fatalf("fixture: db %+v", lw.report().Items["db"])
			}
			unchanged := func(when string) {
				t.Helper()
				if got := lw.s3.current(t, sealUK, ownLoc()); !reflect.DeepEqual(got, lw.stay) {
					t.Fatalf("%s the location holds %v, want the older stay's %v", when, keysOf(got), keysOf(lw.stay))
				}
			}
			unchanged("after the landing")
			lw.wd.abort()
			lw.uk.tick()
			if err := lw.sourcePass(); err != nil {
				t.Fatal(err)
			}
			if r := lw.report(); r.Phase != moves.OfflinePhaseReverted {
				t.Fatalf("not reverted: %+v", r)
			}
			unchanged("after the abort")
			if lexists(lw.verifyDir()) {
				t.Fatal("the abort left the restored database on the box")
			}
		})
	}
}

func TestOpenPlacesTheRestoredDatabase(t *testing.T) {
	lw := newLandWorld(t)
	lw.olderStay()
	lw.landAndOpen()
	if _, ok := lw.promoted(); ok {
		t.Fatal("promoted before the open pass")
	}
	lw.uk.tick()
	lw.requireOpened()
	if n := countRows(t, lw.uk.row(offHost).DBPath); n != 20 {
		t.Fatalf("the placed database has %d rows, want 20", n)
	}
	if lexists(lw.verifyDir()) {
		t.Fatal("the verify directory is still there")
	}
	lw.requirePromoted()
	p, ok := lw.promoted()
	if !ok || p != lw.promotedHere() {
		t.Fatalf("promoted record %+v %v", p, ok)
	}
}

// --- crashes, waits and failures --------------------------------------------

func TestOpenSurvivesACrashAtEveryPoint(t *testing.T) {
	for _, point := range []string{"restored", "promoting", "promoted", "placed", "marked", "released"} {
		t.Run(point, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.olderStay()
			crashed := lw.crashAt("offline-" + point)
			lw.flipAndLand(1)
			if *crashed == 1 { // a crash in the landing: it lands on a later pass
				lw.restart()
				lw.uk.tick()
			}
			lw.requireLanded()
			lw.wd.open()
			lw.uk.tick()
			if *crashed != 1 {
				t.Fatalf("the crash point %s was never reached", point)
			}
			if r := lw.report(); r.Phase == moves.OfflinePhaseOpened && point != "restored" {
				t.Fatal("fixture: opened in spite of the crash")
			}
			lw.restart()
			lw.uk.tick()
			lw.uk.tick()
			lw.requireOpened()
			lw.requirePromoted()
			if n := lw.wake(); n != 20 {
				t.Fatalf("the first wake has %d rows, want 20", n)
			}
		})
	}
}

func TestLandingWaitsWhenTheRestoreCannotFinish(t *testing.T) {
	staged := func(path string) bool {
		return strings.HasPrefix(path, "/"+sealUK+"/"+stagedLoc()) && strings.HasSuffix(path, ".ltx")
	}
	for _, c := range []struct {
		name string
		// block stops the restore and returns what lets it finish.
		block func(lw *landWorld) (mend func())
	}{
		{"the verify directory cannot be written", func(lw *landWorld) func() {
			if os.Getuid() == 0 {
				lw.t.Skip("root writes to any directory")
			}
			parent := filepath.Dir(lw.verifyDir())
			if err := os.MkdirAll(parent, 0o700); err != nil {
				lw.t.Fatal(err)
			}
			mode := func(m os.FileMode) {
				if err := os.Chmod(parent, m); err != nil {
					lw.t.Fatal(err)
				}
			}
			mode(0o500)
			lw.t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
			return func() { mode(0o700) }
		}},
		{"the storage refuses the reads", func(lw *landWorld) func() {
			return lw.breakReads(staged, func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>injected</Message></Error>`)
			})
		}},
		{"every read breaks off", func(lw *landWorld) func() {
			return lw.breakReads(staged, func(w http.ResponseWriter) {
				w.Header().Set("Content-Length", "4096")
				w.WriteHeader(http.StatusPartialContent)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorld(t)
			mend := c.block(lw)
			lw.flipAndLand(2)
			r := lw.report()
			if it := r.Items["db"]; it.OK || it.Reason != "the staged replica could not be verified this pass" {
				t.Fatalf("db %+v", it)
			}
			if r.Phase == moves.OfflinePhaseFailed || lw.state() != provision.OfflineLanding {
				t.Fatalf("phase %s, state %s: a restore that could not finish failed the landing", r.Phase, lw.state())
			}
			if db := provision.DefaultDBPath(lw.uk.dd, offHost); lexists(db) {
				t.Fatalf("%s is there before open", db)
			}
			mend()
			lw.uk.tick()
			lw.requireLanded()
		})
	}
}

// breakReads puts a proxy before the fake S3 that answers every GET pick
// chooses with answer, until the returned func is called.
func (lw *landWorld) breakReads(pick func(path string) bool, answer func(w http.ResponseWriter)) func() {
	t := lw.t
	t.Helper()
	target, err := url.Parse(os.Getenv("CARLOS_S3_ENDPOINT"))
	if err != nil {
		t.Fatal(err)
	}
	var on atomic.Bool
	on.Store(true)
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = r.In.Host // the signature covers it
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if on.Load() && r.Method == http.MethodGet && pick(r.URL.Path) {
			answer(w)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	return func() { on.Store(false) }
}

// A sealed replica that does not restore clean fails the landing, so the
// move goes back: another pass would read the same bytes.
func TestLandingFailsAReplicaThatDoesNotRestoreClean(t *testing.T) {
	lw := newLandWorld(t)
	for rel := range lw.seal.Staged {
		if !strings.HasSuffix(rel, ".ltx") {
			continue
		}
		body, ok := lw.s3.f.Current(sealUK, stagedLoc()+rel)
		if !ok {
			t.Fatalf("%s is not staged under the move's own prefix", rel)
		}
		body = append([]byte(nil), body...)
		body[len(body)/2] ^= 0xff
		lw.s3.f.Put(sealUK, stagedLoc()+rel, body)
	}
	lw.reseal()
	lw.flipAndLand(1)
	r := lw.report()
	if it := r.Items["db"]; it.OK || it.Reason != "the staged replica does not restore clean" || r.Phase != moves.OfflinePhaseFailed {
		t.Fatalf("phase %s, db %+v", r.Phase, it)
	}
	if lexists(lw.verifyDir()) {
		t.Fatal("a failed restore left its file on the box")
	}
}

// reseal makes the seal name what is staged now, as if the sealer had sealed
// exactly that.
func (lw *landWorld) reseal() {
	t := lw.t
	t.Helper()
	staged := map[string]moves.StagedObject{}
	for k, o := range lw.sw.list(sealUK, stagedLoc()) {
		staged[strings.TrimPrefix(k, stagedLoc())] = moves.StagedObject{Size: o.Size, ETag: o.ETag}
	}
	lw.seal.Staged = staged
	lw.sealRaw = mustJSON(t, lw.seal)
	if err := moves.PutReplace(context.Background(), lw.wd.s, moves.OfflineSealKey(offHost, offID), lw.sealRaw); err != nil {
		t.Fatal(err)
	}
	lw.wd.move(func(rec *provision.Record) error {
		rec.Move.Source.Evidence = moves.OfflineSealEvidence(offHost, offID, lw.sealRaw)
		lw.src = *rec.Move.Source
		return nil
	})
}

// A location in the storage-generations layout is refused while the move can
// still go back, and an answer the box could not get is a wait.
func TestLandingRefusesAStorageGenerationsLocation(t *testing.T) {
	lw := newLandWorld(t)
	failing := true
	lw.uk.w.cfg.HasHead = func(ctx context.Context, bucket, loc, region string) (bool, error) {
		if failing {
			return false, errors.New("injected")
		}
		return lease.HasHead(ctx, bucket, loc, region)
	}
	lw.s3.f.Put(sealUK, ownLoc()+"head.json", []byte(`{}`))
	lw.flipAndLand(1)
	if r := lw.report(); r.Phase == moves.OfflinePhaseFailed || r.Items["db"].OK || r.Items["db"].Reason != "the staged replica could not be verified this pass" {
		t.Fatalf("no answer: phase %s, db %+v", r.Phase, r.Items["db"])
	}
	failing = false
	lw.uk.w.cfg.HasHead = func(context.Context, string, string, string) (bool, error) { return true, nil }
	out := logged(t)
	lw.uk.tick()
	if r := lw.report(); r.Phase != moves.OfflinePhaseFailed || r.Items["db"].Reason != "the target region already has region HA data for this instance. moves do not support that yet" {
		t.Fatalf("a generations location: phase %s, db %+v", r.Phase, r.Items["db"])
	}
	if !strings.Contains(out.String(), lease.ErrGenerationsMove.Error()) {
		t.Fatal("the box's log does not name the cause")
	}
}

// A refusal is logged whatever the item logged in the minute before it: a
// wait, or a refusal for another cause. The same one again is not.
func TestLandingLogsEachCauseOfARefusal(t *testing.T) {
	r := &landRun{w: newLandWorld(t).uk.w, host: offHost, m: &provision.MoveState{ID: offID}, items: map[string]moves.Check{}}
	out := logged(t)
	r.landWaitErr("db", "wait", errors.New("no answer"))
	for i := range 3 {
		r.landFailErr("db", "refused", fmt.Errorf("gap %d: %w", i, lease.ErrChainGap))
		r.landFailErr("db", "refused", fmt.Errorf("short %d: %w", i, lease.ErrShortBackupFile))
		r.landFailErr("db", "refused otherwise", errors.New("other"))
	}
	for _, line := range []string{"wait: no answer", "refused: gap 0: ", "refused: short 0: ", "refused otherwise: other"} {
		if n := strings.Count(out.String(), line); n != 1 {
			t.Errorf("%q is logged %d times, want once", line, n)
		}
	}
	if n := strings.Count(out.String(), "\n"); n != 4 {
		t.Errorf("%d lines, want 4:\n%s", n, out)
	}

	// The staged copy changes in the minute after a wait.
	lw := newLandWorld(t)
	lw.uk.w.cfg.HasHead = func(context.Context, string, string, string) (bool, error) { return false, errors.New("injected") }
	lw.flipAndLand(1)
	lw.s3.f.Put(sealUK, stagedLoc()+"0000/new", []byte("x"))
	out = logged(t)
	lw.uk.tick()
	if r := lw.report(); r.Phase != moves.OfflinePhaseFailed || !strings.Contains(out.String(), "the staged replica differs from the seal's") {
		t.Fatalf("phase %s, db %+v, and the log does not name the cause", r.Phase, r.Items["db"])
	}
}

// --- a target box lost and built again ----------------------------------------

func TestTargetRebuiltAtOpenLandsAgain(t *testing.T) {
	lw := newLandWorld(t)
	lw.olderStay()
	lw.landAndOpen()
	lw.rebuildTarget()
	lw.uk.reconcile()
	if rt := lw.uk.row(offHost); rt == nil || rt.Status != "landing" || rt.HoldOp != offID {
		t.Fatalf("the rebuilt box's row %+v, want it minted held by the move", rt)
	}
	for range 3 {
		lw.tickHeld()
	}
	lw.requireOpened()
	if n := lw.wake(); n != 20 {
		t.Fatalf("the first wake has %d rows, want 20", n)
	}
}

func TestARowAlreadyReleasedIsNotHeldAgainAtOpen(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	lw.uk.tick()
	for i := range 3 {
		lw.uk.reconcile()
		if rt := lw.uk.row(offHost); rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
			t.Fatalf("pass %d: %+v", i, rt)
		}
	}
}

// A ready row on a box that never opened the move says nothing about the
// files being there. The box does not vouch for it.
func TestAReadyRowThisBoxDidNotOpenIsNotReported(t *testing.T) {
	const qm6 = "this box did not open the move. it may have been rebuilt since the landing"
	lw := newLandWorld(t)
	lw.landAndOpen()
	if _, err := lw.uk.reg.ReleaseHold(offHost, offID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := lw.uk.w.offlineTargetStep(context.Background(), lw.wd.s, lw.wd.record())
		if err == nil || !strings.Contains(err.Error(), qm6) {
			t.Fatalf("error %v", err)
		}
		r := lw.report()
		if r.Phase == moves.OfflinePhaseOpened || r.Items["row"].OK || r.Items["row"].Reason != qm6 {
			t.Fatalf("phase %s, row %+v", r.Phase, r.Items["row"])
		}
		if len(lw.s3.current(t, sealUK, moves.OfflineArchivePrefix(offHost, offID)+offlineArchiveSealed)) == 0 {
			t.Fatal("the archive is deleted")
		}
	}
}

// The registry comes back with a ready row before the move has filled the
// location. Reconcile holds the row, so nothing wakes on what an earlier stay
// left there, or on nothing, and the move then lands and opens with every row.
// A wake that came before the first reconcile leaves its database parked.
func TestAReadyRowWaitsForTheLocationToBeFilled(t *testing.T) {
	for _, older := range []bool{true, false} {
		for _, early := range []bool{false, true} {
			for _, judged := range []bool{false, true} {
				t.Run(fmt.Sprintf("an older stay %v, a wake before the first reconcile %v, judged %v", older, early, judged), func(t *testing.T) {
					lw := newLandWorld(t)
					if judged {
						lw.wd.judge = provision.NewLifetimeJudge()
						lw.restart()
					}
					if older {
						lw.olderStay()
					}
					lw.landAndOpen()
					if _, err := lw.uk.reg.ReleaseHold(offHost, offID); err != nil {
						t.Fatal(err)
					}
					lw.restart()
					stray := 0
					if early {
						rows, fresh := lw.wakeAny()
						if fresh == older || (older && rows != 5) {
							t.Fatalf("fixture: the early wake has %d rows, fresh %v", rows, fresh)
						}
						stray = rows + 2
						lw.sw.writeRows(lw.uk, lw.uk.row(offHost).DBPath, rows, stray, false)
					}
					lw.uk.reconcile()
					lw.requireNoWake("before the location is filled")
					lw.uk.reconcile()
					lw.requireNoWake("on the next pass")
					lw.uk.pass()
					lw.requireOpened()
					lw.requirePromoted()
					if n := lw.wake(); n != 20 {
						t.Fatalf("the first wake has %d rows, want 20", n)
					}
					if early {
						db := filepath.Join(moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore), offHost+".db")
						if n := countRows(t, db); n != stray {
							t.Fatalf("the early wake's database is parked with %d rows, want %d", n, stray)
						}
					}
					lw.uk.tick()
					lw.requireOpened()
				})
			}
		}
	}
}

// A ready row that may have served is never taken down for want of an answer.
func TestAServingRowIsNotHeldForWantOfAnAnswer(t *testing.T) {
	for _, data := range []bool{false, true} {
		t.Run(fmt.Sprintf("the data directory lost %v", data), func(t *testing.T) {
			lw := newLandWorld(t)
			lw.landAndOpen()
			lw.uk.tick()
			lw.requireOpened()
			lw.serve()
			if data {
				lw.lose(false, true)
			}
			blind := &blindStore{Store: lw.wd.s, key: moves.OfflinePromotedKey(offHost, offID)}
			lw.wd.s = blind
			for range 2 {
				lw.uk.reconcile()
				if rt := lw.uk.row(offHost); rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
					t.Fatalf("the row is %+v", rt)
				}
			}
			lw.wd.s = blind.Store
			lw.uk.reconcile()
			if n := lw.wake(); n != 30 {
				t.Fatalf("the wake has %d rows, want 30", n)
			}
		})
	}
}

// --- which copy decides ----------------------------------------------------------

// A promoted record that cannot be read is a wait. Read as absent, it would
// let the staged copy replace what the instance has written since.
func TestAnUnreadablePromotedRecordIsNeverAbsent(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	crashed := lw.crashAt("offline-marked")
	lw.uk.tick()
	if *crashed != 1 {
		t.Fatal("fixture: not promoted")
	}
	before := lw.s3.current(t, sealUK, ownLoc())
	blind := &blindStore{Store: lw.wd.s, key: moves.OfflinePromotedKey(offHost, offID)}
	if err := lw.uk.w.offlineTargetStep(context.Background(), blind, lw.wd.record()); err == nil {
		t.Fatal("the pass went on without the promoted record")
	}
	r := lw.report()
	if r.Phase != moves.OfflinePhaseLanded || r.Items["db"].Reason != "the staged replica could not be verified this pass" {
		t.Fatalf("phase %s, db %+v", r.Phase, r.Items["db"])
	}
	if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) {
		t.Fatalf("released: %+v", rt)
	}
	if got := lw.s3.current(t, sealUK, ownLoc()); !reflect.DeepEqual(got, before) {
		t.Fatal("the location was written to")
	}
}

// blindStore fails every read of one key.
type blindStore struct {
	release.Store
	key string
}

func (b *blindStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == b.key {
		return nil, "", errors.New("injected")
	}
	return b.Store.Get(ctx, key)
}

// Another box can promote while this pass waits for the location's lease, after
// the db item found no record. What decides is the read made under the lease:
// one made before it would copy the staged replica over what the instance has
// written since.
func TestOpenReadsThePromotedRecordUnderTheLease(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	old := acquirePromoteLease
	t.Cleanup(func() { acquirePromoteLease = old })
	acquirePromoteLease = func(ctx context.Context, bucket, prefix, region string) (*lease.Held, error) {
		held, err := old(ctx, bucket, prefix, region)
		lw.s3.f.Put(sealUK, ownLoc()+"newer.bin", []byte("written since"))
		lw.putPromoted(lw.promotedHere())
		return held, err
	}
	lw.uk.pass()
	if _, ok := lw.s3.f.Current(sealUK, ownLoc()+"newer.bin"); !ok {
		t.Fatal("the staged copy replaced a promoted location")
	}
	if db := lw.uk.row(offHost).DBPath; lexists(db) {
		t.Fatal("a pass that did not promote placed its file")
	}
	lw.requireOpened()
}

// The location is compared with the seal after the copy: anything else there
// keeps the row held and leaves no promoted record.
func TestOpenChecksTheLocationAgainstTheSeal(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	stray := ownLoc() + "stray.bin" // no LTX file, so the position is still the seal's
	lw.restart()                    // the worker keeps the mirror it has opened
	mirror, lists := lw.uk.w.cfg.Mirror, 0
	lw.uk.w.cfg.Mirror = func(ctx context.Context, region string) (lease.MirrorStore, error) {
		m, err := mirror(ctx, region)
		return strayMirror{m, ownLoc(), &lists, func() { lw.s3.f.Put(sealUK, stray, []byte("not the move's")) }}, err
	}
	lw.uk.pass()
	if _, ok := lw.s3.f.Current(sealUK, stray); !ok {
		t.Fatal("fixture: the copy removed the stray object")
	}
	if _, ok := lw.promoted(); ok {
		t.Fatal("promoted a location that is not what the seal staged")
	}
	if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) || lexists(rt.DBPath) {
		t.Fatalf("opened: %+v", rt)
	}
	lw.restart()
	lw.uk.tick() // the next pass's copy removes it
	lw.requireOpened()
	lw.requirePromoted()
}

// strayMirror calls put before every listing of prefix after the first, which
// is the copy's own.
type strayMirror struct {
	lease.MirrorStore
	prefix string
	lists  *int
	put    func()
}

func (m strayMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	if prefix == m.prefix {
		if *m.lists++; *m.lists > 1 {
			m.put()
		}
	}
	return m.MirrorStore.List(ctx, bucket, prefix)
}

// A promotion whose lease was lost may have run beside another writer, so it
// writes no promoted record, and the next pass promotes again.
func TestALostLeaseLeavesNoPromotedRecord(t *testing.T) {
	old := acquirePromoteLease
	t.Cleanup(func() { acquirePromoteLease = old })
	var held *lease.Held
	acquirePromoteLease = func(ctx context.Context, bucket, prefix, region string) (*lease.Held, error) {
		var err error
		held, err = lease.AcquireTTL(ctx, bucket, prefix, region, 600*time.Millisecond)
		return held, err
	}
	lw := newLandWorld(t)
	lw.landAndOpen()
	log := lw.watchS3(nil)
	lw.uk.w.cfg.landFault = func(p string) error {
		if p == "offline-promoting" {
			log.mu.Lock()
			log.fail = func(op, key string) error {
				if op == "put" && key == ownLoc()+"lock.json" {
					return errors.New("injected")
				}
				return nil
			}
			log.mu.Unlock()
			<-held.Lost()
		}
		return nil
	}
	lw.uk.pass()
	if _, ok := lw.promoted(); ok {
		t.Fatal("promoted without the lease")
	}
	if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) || lexists(rt.DBPath) {
		t.Fatalf("opened without the lease: %+v", rt)
	}
	acquirePromoteLease = old
	lw.sw.fake.FailOn = nil
	lw.restart()
	lw.uk.tick()
	lw.requireOpened()
	lw.requirePromoted()
}

// placeDatabase never takes the place of a file it did not put there.
func TestPlaceDatabaseRefusesWhatIsAlreadyThere(t *testing.T) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		lw := newLandWorld(t)
		lw.flipAndLand(1)
		rt := lw.uk.row(offHost)
		writeFile(t, rt.DBPath+suffix, "something else's")
		if err := lw.uk.w.placeDatabase(offHost, offID, rt); err == nil {
			t.Fatalf("placed beside %s", rt.DBPath+suffix)
		}
		if got, err := os.ReadFile(rt.DBPath + suffix); err != nil || string(got) != "something else's" {
			t.Fatalf("%s is now %q (%v)", rt.DBPath+suffix, got, err)
		}
		if !lexists(filepath.Join(lw.verifyDir(), "restored.db")) {
			t.Fatal("the restored file is gone")
		}
	}
}

// Root picks the build of a ready row from the registry's copy of its build
// state, which this box reads from the host's own location. The copy has to
// be read again once the location is filled and before the row is ready, or
// root sees an instance that has never run and installs the newest build.
func TestOpenRefreshesTheBuildStateBeforeTheRelease(t *testing.T) {
	lw := newLandWorld(t)
	lw.s3.f.Put(sealUK, stagedLoc()+"build-state.json", []byte(`{"schema":1,"host":"`+offHost+`","last_executed":"`+sealVersion+`"}`))
	lw.reseal()
	copyNow := func() release.BuildStateCopy {
		c, err := release.ParseBuildStateCopy(lw.uk.row(offHost).BuildState)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	store, err := lease.ExecutionStore(context.Background(), sealUK, sealUKRegion)
	if err != nil {
		t.Fatal(err)
	}
	bs := &buildStates{hibBucket: sealUK, prefix: func(h string) string { return activator.HibernatePrefix(sealPrefix, h) }, staged: activator.MovesPrefix,
		storeFor: storesOf(map[string]release.Store{sealUK: store}), reg: lw.uk.reg, now: time.Now}
	lw.uk.w.cfg.RefreshBuildState = bs.refresh
	lw.landAndOpen()
	if err := bs.refresh(context.Background(), offHost); err != nil {
		t.Fatal(err)
	}
	if c := copyNow(); c.State != nil {
		t.Fatalf("fixture: the copy names a build before the open: %+v", c.State)
	}
	released := false
	lw.uk.w.cfg.landFault = func(p string) error {
		if p == "offline-released" {
			released = true
			if c := copyNow(); !c.Read() || c.State == nil || c.State.LastExecuted != sealVersion {
				t.Errorf("the row is ready with the build state copy %+v", c)
			}
		}
		return nil
	}
	lw.uk.pass()
	if !released {
		t.Fatal("not released")
	}

	// A copy that cannot be read keeps the row held.
	lw2 := newLandWorld(t)
	lw2.uk.w.cfg.RefreshBuildState = func(context.Context, string) error { return errors.New("injected") }
	lw2.landAndOpen()
	for i := range 2 { // the second pass finds the disk marked placed
		lw2.uk.tick()
		if rt := lw2.uk.row(offHost); !registry.IsHold(rt.Status) {
			t.Fatalf("pass %d: released with an unread build state: %+v", i, rt)
		}
	}
}

// --- the move's own prefix ----------------------------------------------------------

// sourcePass is one pass of the source box once the target publishes its data
// bucket, as a real box's edges file always does (the fixture's does not).
func (lw *landWorld) sourcePass() error {
	lw.t.Helper()
	lw.sw.publishTarget(sealUK, sealUKRegion)
	return lw.sw.pass(lw.ie)
}

// finishing takes an opened move to offline-finishing, with the source's
// files parked.
func (lw *landWorld) finishing() {
	lw.t.Helper()
	if err := lw.sourcePass(); err != nil {
		lw.t.Fatal(err)
	}
	if r := lw.wd.report(moves.OfflineRoleSource, "ie-a"); r.Phase != moves.OfflinePhaseParked {
		lw.t.Fatalf("fixture: the source reports %s", r.Phase)
	}
	lw.wd.finishing()
}

func TestOfflineMoveWritesNothingUnderTheHostsOwnStagingPrefix(t *testing.T) {
	lw := newLandWorldWith(t, landOpts{staged: true})
	lw.landAndOpen()
	lw.uk.tick()
	lw.requireOpened()
	lw.finishing()
	for range 3 {
		if err := lw.sourcePass(); err != nil {
			t.Fatal(err)
		}
	}
	if r := lw.wd.report(moves.OfflineRoleSealer, "ie-a"); r.Phase != moves.OfflinePhaseLifted {
		t.Fatalf("fixture: not finished: %+v", r)
	}
	// Every version ever written, deleted ones included.
	vers, err := lw.sw.fake.ListVersions(context.Background(), sealUK, activator.MovesPrefix(offHost))
	if err != nil || len(vers) != 0 {
		t.Fatalf("written under %s: %+v (%v)", activator.MovesPrefix(offHost), vers, err)
	}
}

func TestFinishDeletesTheMovesObjectsAndRetries(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	lw.uk.tick()
	lw.requireOpened()
	lw.finishing()
	archive := moves.OfflineArchivePrefix(offHost, offID)
	deletes := 0
	log := lw.watchS3(func(op, key string) error {
		if op == "delete" && strings.HasPrefix(key, archive) {
			if deletes++; deletes >= 3 {
				return errors.New("injected")
			}
		}
		return nil
	})
	var failed error
	for range 3 {
		if failed = lw.sourcePass(); failed != nil {
			break
		}
	}
	if failed == nil || deletes < 3 {
		t.Fatalf("the failed delete was not reported: %v after %d deletes", failed, deletes)
	}
	if r := lw.wd.report(moves.OfflineRoleSealer, "ie-a"); r.Phase == moves.OfflinePhaseLifted {
		t.Fatal("reported lifted with the move's objects still there")
	}
	if len(lw.s3.current(t, sealUK, archive)) == 0 {
		t.Fatal("fixture: nothing is left to delete")
	}
	if rt := lw.uk.row(offHost); lw.state() != provision.OfflineFinishing || rt.Status != "ready" {
		t.Fatalf("state %s, row %+v", lw.state(), rt)
	}
	log.mu.Lock()
	log.fail = nil
	log.mu.Unlock()
	if err := lw.sourcePass(); err != nil {
		t.Fatal(err)
	}
	if left := lw.s3.current(t, sealUK, "moves/@offline/"+offHost+"/"); len(left) != 0 {
		t.Fatalf("left after finish: %v", keysOf(left))
	}
	if r := lw.wd.report(moves.OfflineRoleSealer, "ie-a"); r.Phase != moves.OfflinePhaseLifted {
		t.Fatalf("report %+v", r)
	}
	if n := lw.wake(); n != 20 {
		t.Fatalf("after finish the wake has %d rows, want 20", n)
	}
}

// A box whose build-state store did not start opens nothing: root would pick
// the instance's build from a copy no one refreshed. A box that keeps no
// build state has nothing to refresh.
func TestMoveRefreshNeedsTheBuildStateStore(t *testing.T) {
	broken := moveRefresh(nil, errors.New("no bucket"))
	if broken == nil || broken(context.Background(), offHost) == nil {
		t.Fatal("a store that did not start refreshes without an error")
	}
	if moveRefresh(nil, nil) != nil {
		t.Fatal("a box with no build state store has a refresh")
	}
}
