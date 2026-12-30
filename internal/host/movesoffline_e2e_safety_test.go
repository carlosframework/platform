//go:build linux

package host

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// What an offline move may never do, whatever stops on the way: an agent at
// any of its crash points, the target box, the source box. The world is the
// two-box one of movesoffline_e2e_test.go. Every run keeps three rules:
//
//   - one writer: after every pass of either box, the only box that can take
//     an instance's lease is the one the record says serves it, and from the
//     seal until open that is none (requireOneWriter);
//   - no lost write and no stale copy: every row acknowledged before the stop
//     is in the file the instance wakes on and in a fresh restore from its
//     location (requireServes);
//   - nothing is left under moves/ in either bucket, except the sealed archive
//     of a move that was aborted (requireServes).

// e2eDeath is an agent that stops at one of its crash points: from then on
// every point of that worker fails, until the box's next start.
type e2eDeath struct{ at string }

var errAgentStopped = errors.New("the agent stopped")

// dieWhen arms b's agent to stop at the first crash point pick chooses. The
// next tick that meets it ends with a fresh agent on the box (tickAt).
func (w *e2eWorld) dieWhen(b *offBox, pick func(point string) bool) *e2eDeath {
	d := &e2eDeath{}
	fault := func(point string) error {
		point = strings.TrimPrefix(point, "offline-")
		if d.at == "" && pick(point) {
			d.at = point
		}
		if d.at != "" {
			return errAgentStopped
		}
		return nil
	}
	worker := b.w
	worker.cfg.landFault = fault
	offlineSealFaults.Store(worker, fault)
	w.t.Cleanup(func() { offlineSealFaults.Delete(worker) })
	if w.deaths == nil {
		w.deaths = map[*offBox]*e2eDeath{}
	}
	w.deaths[b] = d
	return d
}

func (w *e2eWorld) dieAt(b *offBox, point string) *e2eDeath {
	return w.dieWhen(b, func(p string) bool { return p == point })
}

// place is the bucket, location and region of b's copy of the instance.
func (w *e2eWorld) place(b *offBox) (bucket, loc, region string) {
	loc = activator.HibernatePrefix(sealPrefix, offHost)
	if b == w.uk {
		return sealUK, loc, sealUKRegion
	}
	return sealIE, loc, sealIERegion
}

// startAgent is an agent start on either box, armed for either side of a
// move: a fresh activator and worker over the box's registry, data directory
// and bucket, wired as armMovesPass wires them.
func (w *e2eWorld) startAgent(b *offBox) {
	bucket, _, region := w.place(b)
	env := e2eIEAgentEnv
	if b == w.uk {
		env = e2eUKAgentEnv
	}
	b.env["CARLOS_RELEASE_PUBKEY"] = w.uk.env["CARLOS_RELEASE_PUBKEY"]
	offlineSealFaults.Delete(b.w)
	delete(w.deaths, b)
	w.arm(b)
	c := &b.w.cfg
	c.LaunchLayers = withAgentEnv(env, (&activator.ExecBackend{ServedPools: testSharedPoolEvidence, DataDir: b.dd, OptDir: b.opt}).LaunchLayers)
	c.HasHead = lease.HasHead
	c.CheckReplica = lease.CheckReplica
	c.Checkpoint = func(ctx context.Context, dbPath string) error { return replicateDB(ctx, dbPath, bucket, region) }
	bs, err := newBuildStates(&activator.Config{Bucket: bucket, Region: region, Prefix: sealPrefix}, b.reg, b.opt)
	c.CarryRequest, c.RefreshBuildState = moveCarry(bs, err), moveRefresh(bs, err)
	c.Page = func(_ context.Context, level, subject, body string) error {
		w.sw.pages = append(w.sw.pages, level+": "+subject)
		w.sw.bodies = append(w.sw.bodies, body)
		return nil
	}
}

// replicateDB syncs the database at path to the instance's location in bucket,
// under its lease, as a serving instance's stop does.
func replicateDB(ctx context.Context, path, bucket, region string) error {
	rep, err := lease.ReplicateWithLease(ctx, path, bucket, activator.HibernatePrefix(sealPrefix, offHost), region)
	if err != nil {
		return err
	}
	return errors.Join(rep.SyncAndWait(ctx), rep.Close(ctx))
}

// mayServe is the box the record lets serve the instance now, nil for none.
func (w *e2eWorld) mayServe() *offBox {
	w.t.Helper()
	at := func(region string) *offBox {
		if region == "uk" {
			return w.uk
		}
		return w.ie
	}
	rec := w.wd.record()
	if rec.Move == nil {
		return at(rec.Region)
	}
	switch rec.Move.State {
	case provision.OfflineStaging, provision.OfflineStopping, provision.OfflineReverting:
		return at(rec.Move.From)
	case provision.OfflineOpen, provision.OfflineFinishing:
		return at(rec.Move.To)
	}
	return nil
}

// requireOneWriter: only the box the record lets serve could wake the
// instance now (a ready row, and a lease no one holds) or holds its lease.
func (w *e2eWorld) requireOneWriter() {
	t := w.t
	t.Helper()
	may := w.mayServe()
	for _, b := range w.boxes() {
		bucket, loc, region := w.place(b)
		if b == w.pool {
			bucket, region = sealUK, sealUKRegion
		}
		held, owner, _, err := lease.LockState(context.Background(), bucket, loc, region)
		if err != nil {
			t.Fatal(err)
		}
		rt := b.row(offHost)
		wakes := rt != nil && rt.Status == "ready" && rt.HoldOp == "" && !held
		writes := held && !strings.HasPrefix(owner, moves.TombstoneOwner("")) && b != w.pool
		if b != may && (wakes || writes) {
			t.Fatalf("a second writer: %s can wake the instance (%v) or holds its lease (%v, %q); the record is %s", b.name, wakes, writes, owner, w.snap())
		}
	}
}

// rowBodies are the rows of the database at path, in order.
func rowBodies(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, body FROM t ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int
		var body string
		if err := rows.Scan(&id, &body); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d %s", id, body))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (w *e2eWorld) requireRows(path, what string) {
	w.t.Helper()
	var want []string
	for i := range w.rows {
		want = append(want, fmt.Sprintf("%d row-%d", i, i))
	}
	if got := rowBodies(w.t, path); !slices.Equal(got, want) {
		w.t.Fatalf("%s has %d rows, want the %d acknowledged: %q", what, len(got), len(want), got)
	}
}

// wakeOn is one wake of the instance on b through the real exec backend, with
// its lease held while use runs.
func (w *e2eWorld) wakeOn(b *offBox, use func(db string)) {
	t, ctx := w.t, context.Background()
	t.Helper()
	bucket, _, region := w.place(b)
	rt := b.row(offHost)
	if rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("%s does not serve the instance: %+v; the record is %s", b.name, rt, w.snap())
	}
	m, err := lease.NewS3Mirror(ctx, region, region)
	if err != nil {
		t.Fatal(err)
	}
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: activator.Config{Bucket: bucket, Region: region, Prefix: sealPrefix}, DataDir: b.dd, OptDir: b.opt, Mirror: m}
	l, err := eb.Acquire(ctx, *rt)
	if err != nil {
		t.Fatalf("the wake's lease on %s: %v", b.name, err)
	}
	defer l.Release(ctx)
	if fresh, err := eb.Restore(ctx, *rt); err != nil || fresh {
		t.Fatalf("the wake's restore on %s: an empty database %v, %v", b.name, fresh, err)
	}
	if err := lease.CheckDB(rt.DBPath); err != nil {
		t.Fatal(err)
	}
	use(rt.DBPath)
}

// requireFreshRestore: b's location alone gives back every row.
func (w *e2eWorld) requireFreshRestore(b *offBox) {
	w.t.Helper()
	bucket, loc, region := w.place(b)
	scratch := filepath.Join(w.t.TempDir(), "fresh.db")
	if ok, err := lease.Restore(context.Background(), scratch, bucket, loc, region); err != nil || !ok {
		w.t.Fatalf("a fresh restore from %s: %v %v", bucket, ok, err)
	}
	w.requireRows(scratch, "a fresh restore from "+bucket)
}

// keptArchive is what an aborted move keeps: its archive's four objects.
func keptArchive(id string) []string {
	p := moves.OfflineArchivePrefix(offHost, id)
	return []string{p + offlineEnvReportObject, p + offlineArchiveManifest, p + offlineArchiveSealed, p + offlineTimersObject}
}

// requireServes: b serves the instance with every acknowledged row, in its
// location and in the file it wakes on, no other box can, and moves/ holds
// exactly kept.
func (w *e2eWorld) requireServes(b *offBox, kept ...string) {
	w.t.Helper()
	w.requireOneWriter()
	if may := w.mayServe(); may != b {
		w.t.Fatalf("the record is %s in region %q, want %s serving", w.snap(), w.wd.record().Region, b.name)
	}
	w.requireFreshRestore(b)
	w.wakeOn(b, func(db string) { w.requireRows(db, "the live file on "+b.name) })
	w.requireLeft(kept...)
}

// requireLeft: moves/ holds exactly kept, over both buckets.
func (w *e2eWorld) requireLeft(kept ...string) {
	w.t.Helper()
	left := append(keysOf(w.s3.current(w.t, sealIE, "moves/")), keysOf(w.s3.current(w.t, sealUK, "moves/"))...)
	slices.Sort(left)
	slices.Sort(kept)
	if !slices.Equal(left, kept) {
		w.t.Fatalf("under moves/ %q, want %q", left, kept)
	}
}

// serveMoreOn wakes the instance on b, writes ten rows and replicates them.
func (w *e2eWorld) serveMoreOn(b *offBox) {
	w.t.Helper()
	bucket, _, region := w.place(b)
	var db string
	w.wakeOn(b, func(p string) { db = p; w.requireRows(p, "the live file on "+b.name) })
	w.sw.writeRows(b, db, w.rows, w.rows+10, false)
	if err := replicateDB(context.Background(), db, bucket, region); err != nil {
		w.t.Fatal(err)
	}
	w.rows += 10
}

// loseLocalDB removes b's database and everything a wake would trust with it,
// so the next wake can only have what the buckets hold.
func (w *e2eWorld) loseLocalDB(b *offBox) {
	w.t.Helper()
	for _, p := range dbArtifacts(b.row(offHost).DBPath) {
		if err := os.RemoveAll(p); err != nil {
			w.t.Fatal(err)
		}
	}
}

// loseBox is b lost and built again under its own name, with an empty
// registry and data directory.
func (w *e2eWorld) loseBox(b *offBox) {
	w.t.Helper()
	if b == w.uk {
		w.lose(true, true)
		w.startAgent(w.uk)
		return
	}
	w.rebuildSource()
	w.startAgent(w.ie)
	w.ieEB = &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: w.ieEB.Cfg, DataDir: w.ie.dd, OptDir: w.ie.opt}
}

// newSafetyWorld is an end-to-end world whose agents can be started again on
// either box, with an older stay's copy in data-uk: five rows, which no run
// may ever serve.
func newSafetyWorld(t *testing.T) *e2eWorld {
	t.Helper()
	w := newE2EWorld(t, landOpts{})
	w.startAgent(w.ie)
	w.startAgent(w.uk)
	w.olderStay()
	return w
}

// putFilesBack is the runbook's step for a target that lost its data
// directory after open: the app's files and env file from where the source
// parked them, and the marker. Both boxes are flat.
func (w *e2eWorld) putFilesBack() {
	w.t.Helper()
	from := filepath.Join(w.ie.dd, ".offline-moves", offHost, w.id, "source")
	if err := os.CopyFS(filepath.Join(w.uk.dd, offHost), os.DirFS(filepath.Join(from, offHost))); err != nil {
		w.t.Fatal(err)
	}
	writeFile(w.t, filepath.Join(w.uk.dd, offHost+".env"), string(mustRead(w.t, filepath.Join(from, offHost+".env"))))
	mark := filepath.Join(w.uk.dd, ".offline-moves", offHost, w.id, "target")
	if err := os.MkdirAll(mark, 0o700); err != nil {
		w.t.Fatal(err)
	}
	writeFile(w.t, filepath.Join(mark, "placed"), "opened\n")
}

// An agent that stops at each point where the landing keeps the restored
// file, open fills the location and releases the row, and finish deletes the
// move's objects. Each run meets one of each.
func TestOfflineMoveE2EAnAgentStops(t *testing.T) {
	for _, c := range []struct{ target, finish string }{
		{"restored", "lift"},
		{"promoting", "delete"},
		{"promoted", "report"},
		{"placed", "lift"},
		{"marked", "delete"},
		{"released", "report"},
	} {
		t.Run(c.target+", then "+c.finish+" at finish", func(t *testing.T) {
			w := newSafetyWorld(t)
			w.begin()
			w.seal()
			d := w.dieAt(w.uk, c.target)
			w.flipAndLand()
			w.open()
			if d.at != c.target {
				t.Fatal("the target's agent never stopped")
			}
			w.requireLeftSome()

			var stopped func() bool
			switch c.finish {
			case "delete": // part way through the deletes
				d := w.dieAt(w.ie, "delete")
				deletes := 0
				w.sw.fake.FailOn = func(op, key string) error {
					if op == "delete" && strings.HasPrefix(key, moves.OfflineArchivePrefix(offHost, w.id)) && d.at == "" {
						if deletes++; deletes == 3 {
							d.at = "delete"
							return errAgentStopped
						}
					}
					return nil
				}
				stopped = func() bool { return d.at != "" }
			case "report": // everything is deleted, and nothing says so
				fs := &failPut{Store: w.wd.s, key: moves.OfflineReportKey(offHost, w.id, moves.OfflineRoleSealer, "ie-box"), want: `"lifted"`}
				w.wd.s = fs
				stopped = func() bool { return fs.failed }
			default:
				d := w.dieAt(w.ie, c.finish)
				stopped = func() bool { return d.at == c.finish }
			}
			w.finish("done")
			if !stopped() {
				t.Fatal("the source's agent never stopped")
			}
			w.requireServes(w.uk)
			// What the target wrote since wins over every other copy.
			w.serveMoreOn(w.uk)
			w.loseLocalDB(w.uk)
			w.requireServes(w.uk)
			if len(w.sw.pages) != 0 {
				t.Fatalf("pages %q", w.sw.pages)
			}
		})
	}
}

// requireLeftSome: the move's objects are all kept until finish.
func (w *e2eWorld) requireLeftSome() {
	w.t.Helper()
	got := keysOf(w.s3.current(w.t, sealUK, moves.OfflineArchivePrefix(offHost, w.id)))
	for _, k := range keptArchive(w.id) {
		if !slices.Contains(got, k) {
			w.t.Fatalf("%s is gone before finish; there is %q", k, got)
		}
	}
	if len(got) == 4 {
		w.t.Fatal("the staged replica is gone before finish")
	}
}

// A target box lost at open. Before its location is filled it lands the move
// again. After that it is an ordinary lost box: it comes back with its
// replicated database and without the app's files, and finish waits for a
// person to put them back.
func TestOfflineMoveE2ETheTargetIsLost(t *testing.T) {
	for _, c := range []struct {
		name  string
		point string // where the target's agent stops as its box is lost
		serve bool   // the app has served and written there
		files bool   // the files come back by themselves
	}{
		{"before its location is filled", "promoting", false, true},
		{"once its location is filled", "promoted", false, false},
		{"once the row is released", "released", false, false},
		{"after it served", "", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newSafetyWorld(t)
			w.begin()
			w.seal()
			w.flipAndLand()
			if c.point != "" {
				d := w.dieAt(w.uk, c.point)
				w.accept("open", "", provision.OfflineOpen)
				w.tickAll()
				if d.at != c.point {
					t.Fatal("the target's agent never stopped")
				}
			} else {
				w.open()
			}
			if c.serve {
				w.serveMoreOn(w.uk)
			}
			w.loseBox(w.uk)
			w.tickAll()
			w.tickAll()
			w.requireLeftSome()
			// Lost or not, what it wakes on is every acknowledged row.
			w.wakeOn(w.uk, func(db string) { w.requireRows(db, "the lost box's live file") })
			r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, "uk-box")
			if opened := r.Phase == moves.OfflinePhaseOpened; opened != c.files || isDir(filepath.Join(w.uk.dd, offHost)) != c.files {
				t.Fatalf("phase %s, the app's files there %v; want both %v", r.Phase, !c.files, c.files)
			}
			if !c.files {
				if r.Items["row"].Reason != notOpened {
					t.Fatalf("row %+v", r.Items["row"])
				}
				e2eFinishRefused(w)
				w.putFilesBack()
				w.tickAll()
			}
			w.finish("done")
			w.requireServes(w.uk)
		})
	}
}

// A sealed move that is aborted, with the source box as it was or lost. The
// source serves again with every row, the archive is kept, and a person is
// paged once when the box no longer has the files.
func TestOfflineMoveE2ETheSourceIsLostAndTheMoveAborted(t *testing.T) {
	for _, c := range []struct {
		name  string
		run   func(w *e2eWorld)
		paged bool
	}{
		{"its agent stops once the tombstone is lifted", func(w *e2eWorld) {
			w.flipAndLand()
			d := w.dieAt(w.ie, "revert-lift")
			w.accept("abort", "", provision.OfflineReverting)
			w.tickAll()
			if d.at == "" {
				w.t.Fatal("the source's agent never stopped")
			}
		}, false},
		{"lost while sealed", func(w *e2eWorld) {
			w.loseBox(w.ie)
			w.tickAll()
			w.requireTombstoned("on the rebuilt source")
			w.accept("abort", "", provision.OfflineReverting)
		}, true},
		{"lost while reverting", func(w *e2eWorld) {
			w.flipAndLand()
			w.accept("abort", "", provision.OfflineReverting)
			w.tick(w.uk)
			w.loseBox(w.ie)
		}, true},
		{"lost while reverting, once the tombstone is lifted", func(w *e2eWorld) {
			w.flipAndLand()
			d := w.dieAt(w.ie, "revert-lift")
			w.accept("abort", "", provision.OfflineReverting)
			w.tickAll()
			if d.at == "" {
				w.t.Fatal("the source's agent never stopped")
			}
			w.loseBox(w.ie)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newSafetyWorld(t)
			w.begin()
			w.seal()
			c.run(w)
			w.until("the revert", nextIs("finish"))
			w.finish("aborted")
			w.startAgent(w.ie)
			w.tickAll()
			w.requireServes(w.ie, keptArchive(w.id)...)
			if rt := w.uk.row(offHost); rt != nil {
				t.Fatalf("uk-box has a row after the abort: %+v", rt)
			}
			want := []string(nil)
			if c.paged {
				want = []string{"incident: " + keptSubject}
			}
			if !slices.Equal(w.sw.pages, want) || c.paged && !strings.Contains(w.sw.bodies[0], moves.OfflineArchivePrefix(offHost, w.id)) {
				t.Fatalf("pages %q, bodies %q; want %q", w.sw.pages, w.sw.bodies, want)
			}
		})
	}
}

// adopt stands in for root on b: the instance's build in the version store,
// and its live link.
func (w *e2eWorld) adopt(b *offBox) {
	w.t.Helper()
	bin := release.VersionPath(b.opt, w.wd.acct, sealVersion, "app")
	if err := os.RemoveAll(bin); err != nil { // the seal world's stand-in is a directory
		w.t.Fatal(err)
	}
	writeFile(w.t, bin, "#!/bin/sh\nexit 0\n")
	if err := release.PointLive(context.Background(), nil, b.opt, offHost, w.wd.acct, sealVersion, "app"); err != nil {
		w.t.Fatal(err)
	}
}

// goBack starts a move of the instance home from uk, up to landed. The
// console does not allow a return yet (slice 2), so the record takes each of
// its transitions directly, and the boxes do the rest.
func (w *e2eWorld) goBack(id string) {
	t := w.t
	t.Helper()
	w.id = id
	w.wd.move(provision.OfflineStage(id, "uk", "", e2eAddr, provision.StageTarget{Stager: "uk-box", Bucket: sealIE, Region: sealIERegion}, time.Now()))
	w.tickAll()
	if r := w.wd.reportFor(id, moves.OfflineRoleStager, "uk-box"); r.Phase != moves.OfflinePhaseStaged {
		t.Fatalf("the stage back: %+v", r)
	}
	w.wd.move(provision.OfflineStartStaged(id, e2eAddr, time.Now()))
	w.tickAll()
	w.wd.move(provision.OfflineSeal(id, "uk-box", []string{"uk-box"}))
	w.tickTo(provision.OfflineSealed)
	w.wd.move(provision.OfflineFlip(id))
	w.tickTo(provision.OfflineLanded)
}

// tickTo ticks both boxes until the record's move is in state.
func (w *e2eWorld) tickTo(state string) {
	w.t.Helper()
	for range 4 {
		w.tickAll()
		if w.snap().state == state {
			return
		}
	}
	w.t.Fatalf("the move is %s, want %s; ie %+v uk %+v", w.snap(), state,
		w.itemsNotOK("ie-box"), w.itemsNotOK("uk-box"))
}

// itemsNotOK is what a box's reports of the move say is wrong.
func (w *e2eWorld) itemsNotOK(box string) (out []string) {
	for _, role := range []string{moves.OfflineRoleSealer, moves.OfflineRoleTarget} {
		if _, _, err := w.wd.s.Get(context.Background(), moves.OfflineReportKey(offHost, w.id, role, box)); err != nil {
			continue
		}
		for id, c := range w.wd.reportFor(w.id, role, box).Items {
			if !c.OK {
				out = append(out, role+" "+id+": "+c.Reason)
			}
		}
	}
	return out
}

// There and back, over what the first move left in the old region: its
// replica at the instance's location, its lifted tombstone and its parked
// files. The first try back is aborted once landed and changes none of it.
// The second ends, and home serves what uk wrote.
func TestOfflineMoveE2EThereAndBack(t *testing.T) {
	w := newSafetyWorld(t)
	w.begin()
	w.seal()
	w.flipAndLand()
	w.open()
	w.finish("done")
	w.adopt(w.uk)
	w.adopt(w.ie) // the link it keeps, as root wrote it
	w.serveMoreOn(w.uk)
	loc := activator.HibernatePrefix(sealPrefix, offHost) + "/"
	old := w.s3.current(t, sealIE, loc)
	if len(old) < 2 {
		t.Fatalf("fixture: the old region keeps %q", keysOf(old))
	}

	w.goBack("mv_" + strings.Repeat("a", 26))
	first := w.id
	w.wd.move(provision.OfflineAbort(first))
	w.tickAll()
	w.tickAll()
	w.wd.move(provision.OfflineFinish(first, time.Now()))
	w.tickAll()
	w.requireServes(w.uk, keptArchive(first)...)
	if got := w.s3.current(t, sealIE, loc); len(got) != len(old) {
		t.Fatalf("the aborted return changed the old copy: %q, was %q", keysOf(got), keysOf(old))
	} else {
		for k, v := range old {
			if string(got[k]) != string(v) {
				t.Fatalf("the aborted return changed %s", k)
			}
		}
	}

	w.serveMoreOn(w.uk)
	w.goBack("mv_" + strings.Repeat("b", 26))
	d := w.dieAt(w.ie, "promoting")
	w.wd.move(provision.OfflineOpenTransition(w.id, time.Now()))
	w.tickAll()
	w.tickAll()
	if d.at == "" {
		t.Fatal("home's agent never stopped")
	}
	if r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, "ie-box"); r.Phase != moves.OfflinePhaseOpened {
		t.Fatalf("not opened at home: %+v", r)
	}
	w.wd.move(provision.OfflineFinishingTransition(w.id, nil))
	for range 3 {
		w.tickAll()
	}
	if r := w.wd.reportFor(w.id, moves.OfflineRoleSealer, "uk-box"); r.Phase != moves.OfflinePhaseLifted {
		t.Fatalf("not finished: %+v", r)
	}
	w.wd.move(provision.OfflineFinish(w.id, time.Now()))
	w.tickAll()
	w.requireServes(w.ie, keptArchive(first)...)
	w.loseLocalDB(w.ie)
	w.requireServes(w.ie, keptArchive(first)...)
	if rt := w.uk.row(offHost); rt != nil {
		t.Fatalf("uk-box still has a row: %+v", rt)
	}
	if len(w.sw.pages) != 0 {
		t.Fatalf("pages %q", w.sw.pages)
	}
}

// --- the run simulation -----------------------------------------------------------

// The simulation's odds of an agent stopping, at each crash point it meets:
// around the promotion, the release and the finish, which a run meets once,
// and at any other.
const (
	simStopOnce = 0.2
	simStopAny  = 0.01
)

var simStopsOnce = []string{"restored", "promoting", "promoted", "placed", "marked", "released", "lift", "revert-lift"}

// simStops arms a random stop of b's agent for its next pass. Its dice are its
// own, so the seed's other faults do not depend on how many points a pass has.
func (w *e2eWorld) simStops(seed uint64) func(b *offBox) {
	rng := rand.New(rand.NewPCG(seed, 0xdead))
	return func(b *offBox) {
		w.dieWhen(b, func(point string) bool {
			if slices.Contains(simStopsOnce, point) {
				return rng.Float64() < simStopOnce
			}
			return rng.Float64() < simStopAny
		})
	}
}

// requireEnded holds a simulated run's finished move, done or aborted, to the
// three rules.
func (w *e2eWorld) requireEnded(id string, done bool) {
	t := w.t
	t.Helper()
	if done {
		w.requireServes(w.uk)
		return
	}
	_, _, err := w.wd.s.Get(context.Background(), moves.OfflineSealKey(offHost, id))
	if err == nil {
		w.requireServes(w.ie, keptArchive(id)...)
		return
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	// Never sealed: the source's last rows may be on its disk alone until it
	// wakes and syncs them, and what a sealer that stopped had put in the
	// archive stays.
	w.wakeOn(w.ie, func(db string) { w.requireRows(db, "the live file on ie-box") })
	if err := replicateDB(context.Background(), w.ie.row(offHost).DBPath, sealIE, sealIERegion); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, k := range keptArchive(id) {
		if _, ok := w.sw.fake.Current(sealUK, k); ok {
			kept = append(kept, k)
		}
	}
	w.requireServes(w.ie, kept...)
}
