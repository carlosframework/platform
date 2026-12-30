package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/moves/offlinerun"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// What must never cost an instance its data around an offline move: a copy
// left behind, here or from another move, and a move that is tried again.
// The source has twenty rows at the seal.

// A staged object the finish could not delete never replaces what the
// instance has replicated since. The control deletes them all.
func TestALeftoverStagedReplicaNeverReplacesANewerOne(t *testing.T) {
	for _, c := range []struct {
		name string
		keep func(i int, key string) bool
	}{
		{"control: every staged object deleted", func(int, string) bool { return false }},
		{"no staged object deleted", func(int, string) bool { return true }},
		{"one database file left", func(i int, _ string) bool { return i == 0 }},
		{"only build-state.json left", func(_ int, key string) bool { return key == "build-state.json" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorldWith(t, landOpts{staged: true})
			lw.landAndOpen()
			lw.uk.tick()
			lw.requireOpened()
			stuck := map[string]bool{}
			for i, k := range slices.Sorted(slices.Values(keysOf(lw.s3.current(t, sealUK, stagedLoc())))) {
				if c.keep(i, strings.TrimPrefix(k, stagedLoc())) {
					stuck[k] = true
				}
			}
			lw.watchS3(func(op, key string) error {
				if op == "delete" && stuck[key] {
					return errors.New("the delete failed")
				}
				return nil
			})
			lw.finishing()
			var failed error
			for range 3 {
				failed = errors.Join(failed, lw.sourcePass())
			}
			if (failed != nil) != (len(stuck) > 0) {
				t.Fatalf("fixture: %d deletes fail, the source's passes say %v", len(stuck), failed)
			}
			for k := range stuck {
				if _, ok := lw.s3.f.Current(sealUK, k); !ok {
					t.Fatalf("fixture: %s was deleted", k)
				}
			}

			// Ten more rows, all replicated, and then the local copy is gone.
			lw.serve()
			db := lw.uk.row(offHost).DBPath
			activator.PurgeLocalDBArtifacts(db, true)
			if lexists(db) {
				t.Fatal("fixture: the local database is still there")
			}
			if n := lw.wake(); n != 30 {
				t.Fatalf("the instance has %d rows, want the 30 it replicated", n)
			}
		})
	}
}

// leftoverKey is where another move's staged copy sits, and leftoverBody what
// it holds.
const leftoverBody = "another move's staged copy"

func leftoverKey() string {
	return activator.MovesPrefix(offHost) + "0000/0000000000000001-0000000000000001.ltx"
}

// leftoverCases are the two buckets a leftover is looked for in, and what a
// stage or a seal that finds one says.
var leftoverCases = []struct{ name, bucket, want string }{
	{"the target's bucket", sealUK, "the region it moves to already holds a staged copy of " + offHost + " from another move. an operator has to look at it first"},
	{"the source's bucket", sealIE, offHost + " has a staged copy in its own region from an earlier move. an operator has to look at it first"},
}

// requireLeftover: the refusal left the other copy as it was.
func (sw *sealWorld) requireLeftover(bucket string) {
	sw.t.Helper()
	if body, ok := sw.fake.Current(bucket, leftoverKey()); !ok || string(body) != leftoverBody {
		sw.t.Fatalf("the leftover in %s is %q (%v)", bucket, body, ok)
	}
}

// requireServing: the app still serves from the source, and a wake there can
// take its lease.
func (sw *sealWorld) requireServing() {
	t := sw.t
	t.Helper()
	if rt := sw.ie.row(offHost); rt == nil || rt.Status != "ready" || rt.HoldOp != "" || sw.ie.svc.Fenced(offHost) {
		t.Fatalf("the source's row %+v, fenced %v", rt, sw.ie.svc.Fenced(offHost))
	}
	h, err := acquireAsAWake(context.Background())
	if err != nil {
		t.Fatalf("a wake on the source: %v", err)
	}
	h.Release(context.Background())
}

// requireStageRefused runs the stager's pass and wants its round refused
// with want, nothing copied and the app still serving.
func (sw *sealWorld) requireStageRefused(want string) {
	t := sw.t
	t.Helper()
	spy := sw.spyCopies()
	before := len(sw.stagedRel())
	if err := sw.stagePass(sw.ie); err == nil {
		t.Fatal("the round was not refused")
	}
	if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseFailed || r.StageError != want {
		t.Fatalf("the stager reports %s, %q\nwant %q", r.Phase, r.StageError, want)
	}
	if got := spy.take(); len(got) != 0 || len(sw.stagedRel()) != before {
		t.Fatalf("a refused round copied %v", got)
	}
	sw.requireServing()
}

// requireSealRefused runs the sealer's pass and wants its db item refused
// with want before the tombstone.
func (sw *sealWorld) requireSealRefused(want string) {
	t := sw.t
	t.Helper()
	spy := sw.spyCopies()
	if err := sw.pass(sw.ie); err == nil {
		t.Fatal("the seal was not refused")
	}
	r := sw.report(moves.OfflineRoleSealer, "ie-a")
	if it := r.Items["db"]; r.Phase != moves.OfflinePhaseFailed || it.OK || it.Reason != want {
		t.Fatalf("the sealer reports %s, db %+v\nwant %q", r.Phase, it, want)
	}
	if owner, _, _ := sw.lock(); strings.HasPrefix(owner, "moved:") {
		t.Fatalf("%s took the lease", owner)
	}
	if got := spy.take(); len(got) != 0 {
		t.Fatalf("a refused seal copied %v", got)
	}
	if _, _, ok := sw.sealRecord(); ok {
		t.Fatal("a refused seal wrote its record")
	}
}

// stopStaged takes a staged move to offline-sealing.
func (sw *sealWorld) stopStaged() {
	sw.t.Helper()
	sw.move(provision.OfflineStartStaged(offID, "op@example.com", sw.clock()))
	sw.ie.tick()
	sw.move(provision.OfflineSeal(offID, "ie-a", []string{"ie-a"}))
}

// requireGoesBack aborts, and wants the source serving again with its rows.
func (sw *sealWorld) requireGoesBack(rows int) {
	sw.t.Helper()
	sw.abort()
	sw.mustStagePass(sw.ie)
	sw.requireServing()
	if n := countRows(sw.t, sw.dbPath(sw.ie)); n != rows {
		sw.t.Fatalf("the source has %d rows, want %d", n, rows)
	}
}

// A copy another move left at moves/<host>/ is read by any wake with no
// local database. The stage refuses it while the app still serves, and the
// seal again, before it takes the lease.
func TestStageRefusesALeftoverInEitherRegion(t *testing.T) {
	for _, c := range leftoverCases {
		t.Run("before the stage, in "+c.name, func(t *testing.T) {
			sw := newSealWorld(t)
			sw.instance(sw.ie)
			sw.fake.Put(c.bucket, leftoverKey(), []byte(leftoverBody))
			sw.stage()
			sw.requireStageRefused(c.want)
			if n := len(sw.stagedRel()); n != 0 {
				t.Fatalf("%d objects staged", n)
			}
			sw.requireLeftover(c.bucket)

			// Once an operator has dealt with it, the same move goes on.
			sw.fake.BareDelete(c.bucket, leftoverKey())
			sw.restage()
			sw.mustStagePass(sw.ie)
			if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseStaged || r.StageError != "" {
				t.Fatalf("after the leftover is gone: %+v", r)
			}
		})
		t.Run("after the stage, in "+c.name, func(t *testing.T) {
			sw := newSealWorld(t)
			sw.instance(sw.ie)
			sw.stage()
			sw.mustStagePass(sw.ie)
			sw.stopStaged()
			sw.fake.Put(c.bucket, leftoverKey(), []byte(leftoverBody))
			sw.requireSealRefused(c.want)
			sw.requireGoesBack(20)
			sw.requireLeftover(c.bucket)
		})
	}
}

// A neighbour whose name starts with the host's is not the host.
func TestALeftoverOfAnotherHostRefusesNothing(t *testing.T) {
	sw := newSealWorld(t)
	sw.instance(sw.ie)
	for _, bucket := range []string{sealIE, sealUK} {
		sw.fake.Put(bucket, "moves/"+offHost+".example.net/0000/x.ltx", []byte("x"))
		sw.fake.Put(bucket, "moves/@offline/"+offHost+"/"+offID2+"/replica/0000/x.ltx", []byte("x"))
	}
	sw.stage()
	sw.mustStagePass(sw.ie)
	sw.stopStaged()
	sw.mustPass(sw.ie)
	if st := sw.record().Move.State; st != provision.OfflineSealed {
		t.Fatalf("state %s, want sealed", st)
	}
}

var noBackup = "the backup of " + offHost + " cannot be restored as it is, so it cannot be moved. see the offline move runbook"

// spoilCases are the replicas no restore may use, and the cause each leaves
// in the box's log. All but the last two are condemned by their listing.
var spoilCases = []struct {
	name  string
	spoil func(lw *landWorld, loc string)
	cause error
}{
	{"two formats side by side", func(lw *landWorld, loc string) { putV3Backup(lw, sealIE, loc, 5) }, lease.ErrMixedBackupFormats},
	{"a gap in the chain", func(lw *landWorld, loc string) {
		files := lw.ltxIn(sealIE, loc)
		lw.s3.f.BareDelete(sealIE, loc+files[len(files)/2])
	}, lease.ErrChainGap},
	{"a file cut short", func(lw *landWorld, loc string) {
		lw.s3.f.Put(sealIE, loc+lw.ltxIn(sealIE, loc)[0], []byte("short"))
	}, lease.ErrShortBackupFile},
	{"files a restore would leave out", func(lw *landWorld, loc string) {
		files := lw.ltxIn(sealIE, loc)
		_, newest, err := ltx.ParseFilename(filepath.Base(files[len(files)-1]))
		if err != nil {
			lw.t.Fatal(err)
		}
		lw.s3.f.Put(sealIE, loc+"0009/"+ltx.FormatFilename(1, newest+5), backupFile(lw.t, 1, newest+5, lw.s3.f.Now().Add(-time.Hour)))
	}, lease.ErrHiddenFiles},
	// The store says that the file was there before the snapshot; its header,
	// that it was made after it. A landing's copy has only the header.
	{"files only the landing would refuse", func(lw *landWorld, loc string) {
		files := lw.ltxIn(sealIE, loc)
		_, newest, err := ltx.ParseFilename(filepath.Base(files[len(files)-1]))
		if err != nil {
			lw.t.Fatal(err)
		}
		lw.s3.f.Put(sealIE, loc+"0000/"+ltx.FormatFilename(newest+1, newest+1), backupFile(lw.t, newest+1, newest+1, lw.s3.f.Now().Add(time.Hour)))
		lw.s3.f.Advance(3 * time.Second)
		lw.s3.f.Put(sealIE, loc+"0009/"+ltx.FormatFilename(1, newest+5), backupFile(lw.t, 1, newest+5, lw.s3.f.Now()))
	}, lease.ErrHiddenFiles},
}

// backupFile is a backup file of lo to hi with one page, made at made.
func backupFile(t *testing.T, lo, hi ltx.TXID, made time.Time) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc, err := ltx.NewEncoder(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: 4096, Commit: 1,
		MinTXID: lo, MaxTXID: hi, Timestamp: made.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodePage(ltx.PageHeader{Pgno: 1}, make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// newSpoilWorld is a source with a replica of several files, 23 rows, and the
// helpers that spoil it.
func newSpoilWorld(t *testing.T) (*sealWorld, *landWorld, string) {
	t.Helper()
	sw := newSealWorld(t)
	sw.instance(sw.ie)
	for i := range 3 {
		sw.writeRows(sw.ie, sw.dbPath(sw.ie), 20+i, 21+i, true)
	}
	lw := &landWorld{t: t, sw: sw, wd: sw.offWorld, s3: &landS3{f: sw.fake}, ie: sw.ie, uk: sw.uk}
	loc := activator.HibernatePrefix(sealPrefix, offHost) + "/"
	if n := len(lw.ltxIn(sealIE, loc)); n < 3 {
		t.Fatalf("fixture: the replica has %d files", n)
	}
	return sw, lw, loc
}

// A replica no restore can use would be refused at the landing, with the
// instance offline. The stage refuses it first, and the seal again.
func TestStageRefusesABackupThatDoesNotRestore(t *testing.T) {
	for _, c := range spoilCases {
		t.Run("before the stage, "+c.name, func(t *testing.T) {
			sw, lw, loc := newSpoilWorld(t)
			c.spoil(lw, loc)
			out := logged(t)
			sw.stage()
			sw.requireStageRefused(noBackup)
			if n := len(sw.stagedRel()); n != 0 {
				t.Fatalf("%d objects staged", n)
			}
			if !strings.Contains(out.String(), c.cause.Error()) {
				t.Fatalf("the box's log does not say %q", c.cause)
			}
		})
		t.Run("after the stage, "+c.name, func(t *testing.T) {
			sw, lw, loc := newSpoilWorld(t)
			sw.stage()
			sw.mustStagePass(sw.ie)
			sw.stopStaged()
			c.spoil(lw, loc)
			out := logged(t)
			sw.requireSealRefused(noBackup)
			if !strings.Contains(out.String(), c.cause.Error()) {
				t.Fatalf("the box's log does not say %q", c.cause)
			}
			sw.requireGoesBack(23)
		})
	}
}

// A listing that could not be judged is a wait, not a refusal: the next pass
// asks again and the move goes on.
func TestAReplicaThatCannotBeJudgedIsAWait(t *testing.T) {
	sw, _, _ := newSpoilWorld(t)
	fail := true
	offlineSealFaults.Store(sw.ie.w, func(point string) error {
		if point == "restorable" && fail {
			return errors.New("no answer")
		}
		return nil
	})
	t.Cleanup(func() { offlineSealFaults.Delete(sw.ie.w) })
	sw.stage()
	if err := sw.stagePass(sw.ie); err == nil || len(sw.stagedRel()) != 0 {
		t.Fatalf("the round went on: %v, %d objects staged", err, len(sw.stagedRel()))
	}
	if r, ok := sw.reportIf(moves.OfflineRoleStager, "ie-a"); ok {
		t.Fatalf("a round with no answer reported %+v", r)
	}
	fail = false
	sw.mustStagePass(sw.ie)
	if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseStaged {
		t.Fatalf("the next pass: %+v", r)
	}
	sw.stopStaged()
	fail = true
	if err := sw.pass(sw.ie); err == nil {
		t.Fatal("the seal went on")
	}
	if r, ok := sw.reportIf(moves.OfflineRoleSealer, "ie-a"); ok {
		t.Fatalf("a seal with no answer reported %+v", r)
	}
	if owner, _, _ := sw.lock(); strings.HasPrefix(owner, "moved:") {
		t.Fatalf("%s took the lease", owner)
	}
	fail = false
	sw.mustPass(sw.ie)
	if st := sw.record().Move.State; st != provision.OfflineSealed {
		t.Fatalf("state %s, want sealed", st)
	}
}

// onSecondList calls do just before the round lists the source's replica the
// second time, to measure what it staged.
func (sw *sealWorld) onSecondList(loc string, do func()) {
	mirror, n := sw.ie.w.cfg.Mirror, 0
	sw.ie.w.cfg.Mirror = func(ctx context.Context, region string) (lease.MirrorStore, error) {
		m, err := mirror(ctx, region)
		return tamperMirror{MirrorStore: m, list: func(prefix string) {
			if prefix != loc {
				return
			}
			if n++; n == 2 {
				do()
			}
		}}, err
	}
}

// The instance serves on while a round copies. A replica spoiled by then is
// refused by that round, not by the seal with the instance offline.
func TestAReplicaSpoiledDuringTheRoundIsRefused(t *testing.T) {
	for _, c := range spoilCases {
		t.Run(c.name, func(t *testing.T) {
			sw, lw, loc := newSpoilWorld(t)
			sw.onSecondList(loc, func() { c.spoil(lw, loc) })
			out := logged(t)
			sw.stage()
			if err := sw.stagePass(sw.ie); err == nil {
				t.Fatal("the round was not refused")
			}
			if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseFailed || r.StageError != noBackup {
				t.Fatalf("the stager reports %s, %q", r.Phase, r.StageError)
			}
			if len(sw.stagedRel()) == 0 || !strings.Contains(out.String(), c.cause.Error()) {
				t.Fatalf("%d objects staged, and the log must say %q", len(sw.stagedRel()), c.cause)
			}
			sw.requireServing()
		})
	}
	t.Run("no answer", func(t *testing.T) {
		sw, _, _ := newSpoilWorld(t)
		asked := 0
		offlineSealFaults.Store(sw.ie.w, func(point string) error {
			if point == "restorable" {
				if asked++; asked == 2 {
					return errors.New("no answer")
				}
			}
			return nil
		})
		t.Cleanup(func() { offlineSealFaults.Delete(sw.ie.w) })
		sw.stage()
		if err := sw.stagePass(sw.ie); err == nil {
			t.Fatal("the round went on")
		}
		if r, ok := sw.reportIf(moves.OfflineRoleStager, "ie-a"); ok {
			t.Fatalf("a round with no answer reported %+v", r)
		}
		sw.mustStagePass(sw.ie)
		if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseStaged {
			t.Fatalf("the next pass: %+v", r)
		}
	})
}

// What a healthy instance's own replication does between a round's two
// listings never refuses it: new writes, a compaction, and the deletes that
// follow one. Litestream writes the file that covers others before it deletes
// them, so every state on the way restores.
func TestReplicationDuringTheRoundIsNotARefusal(t *testing.T) {
	ctx := context.Background()
	type world struct {
		*sealWorld
		lw   *landWorld
		loc  string
		comp *litestream.Compactor
	}
	write := func(w world) error {
		w.writeRows(w.ie, w.dbPath(w.ie), 23, 24, true)
		return nil
	}
	compact := func(w world) error { _, err := w.comp.Compact(ctx, 1); return err }
	retain := func(w world) error { return w.comp.EnforceL0Retention(ctx, time.Nanosecond) }
	// The level 1 file starts at transaction 1, so it is a snapshot too.
	snapshot := func(w world) error {
		l1 := w.lw.ltxIn(sealIE, w.loc+"0001/")[0]
		body, _ := w.fake.Current(sealIE, w.loc+"0001/"+l1)
		w.fake.Put(sealIE, w.loc+"0009/"+l1, body)
		_, to, err := ltx.ParseFilename(l1)
		return errors.Join(err, w.comp.EnforceRetentionByTXID(ctx, 0, to+1))
	}
	for _, c := range []struct {
		name  string
		steps []func(world) error
	}{
		{"new writes", []func(world) error{write}},
		{"a compaction", []func(world) error{compact}},
		{"a compaction, new writes and its deletes", []func(world) error{compact, write, retain}},
		{"a snapshot, its deletes and new writes", []func(world) error{compact, snapshot, write}},
	} {
		t.Run(c.name, func(t *testing.T) {
			sw, lw, loc := newSpoilWorld(t)
			client := lss3.NewReplicaClient() // as the box's own replicator writes
			client.Bucket, client.Path, client.Region = sealIE, strings.TrimSuffix(loc, "/"), sealIERegion
			client.Endpoint, client.ForcePathStyle = os.Getenv("CARLOS_S3_ENDPOINT"), true
			w := world{sw, lw, loc, litestream.NewCompactor(client, nil)}
			before := lw.ltxIn(sealIE, loc)
			sw.onSecondList(loc, func() {
				for i, step := range c.steps {
					if err := step(w); err != nil {
						t.Errorf("step %d: %v", i, err)
					}
				}
			})
			sw.stage()
			sw.mustStagePass(sw.ie)
			after := lw.ltxIn(sealIE, loc)
			if slices.Equal(before, after) {
				t.Fatalf("fixture: the replica did not change: %v", after)
			}
			if r := sw.report(moves.OfflineRoleStager, "ie-a"); r.Phase != moves.OfflinePhaseStaged || r.StageError != "" {
				t.Fatalf("a healthy instance: %s, %q", r.Phase, r.StageError)
			}
			sw.stopStaged()
			sw.mustPass(sw.ie)
			if st := sw.record().Move.State; st != provision.OfflineSealed {
				t.Fatalf("state %s, want sealed", st)
			}
		})
	}
}

// Two rounds in one minute, refused for two causes: the box's log has both.
func TestEachCauseOfABackupRefusalIsLogged(t *testing.T) {
	sw, lw, loc := newSpoilWorld(t)
	file := loc + lw.ltxIn(sealIE, loc)[0]
	whole, _ := sw.fake.Current(sealIE, file)
	out := logged(t)
	sw.fake.Put(sealIE, file, []byte("short"))
	sw.stage()
	sw.requireStageRefused(noBackup)
	sw.fake.Put(sealIE, file, whole)
	putV3Backup(lw, sealIE, loc, 5)
	sw.restage()
	sw.requireStageRefused(noBackup)
	for _, cause := range []error{lease.ErrShortBackupFile, lease.ErrMixedBackupFormats} {
		if !strings.Contains(out.String(), cause.Error()) {
			t.Errorf("the box's log does not say %q", cause)
		}
	}
}

// The checks cost a round two listings, both of moves/<host>/: the backup is
// judged from the listing the round copies from.
func TestAStageRoundAddsOnlyTheTwoLeftoverListings(t *testing.T) {
	sw, _, loc := newSpoilWorld(t)
	lists := map[string]int{}
	mirror := sw.ie.w.cfg.Mirror
	sw.ie.w.cfg.Mirror = func(ctx context.Context, region string) (lease.MirrorStore, error) {
		m, err := mirror(ctx, region)
		return tamperMirror{MirrorStore: m, list: func(prefix string) { lists[prefix]++ }}, err
	}
	sw.stage()
	sw.mustStagePass(sw.ie)
	want := map[string]int{activator.MovesPrefix(offHost): 2, loc: 2, moves.OfflineReplicaPrefix(offHost, offID): 2}
	if !reflect.DeepEqual(lists, want) {
		t.Fatalf("the round listed %v, want %v", lists, want)
	}
}

// The target box goes down once it has landed, and the move is aborted
// without it. When it is back, the same instance moves again and lands whole:
// nothing the first move left refuses the second, whose finish leaves the
// first one's archive. Straight away is with the first move's row still held on
// the target when the second one starts (amadan #2197).
func TestAMoveCanBeRetriedAfterALateAbort(t *testing.T) {
	t.Run("once the target has passed", func(t *testing.T) { retryAfterALateAbort(t, 2) })
	t.Run("straight away", func(t *testing.T) { retryAfterALateAbort(t, 0) })
}

func retryAfterALateAbort(t *testing.T, passes int) {
	w := newE2EWorld(t, landOpts{})
	w.begin()
	w.seal()
	w.flipAndLand()
	w.sourceBack()
	if next := w.status().Next; next != "" {
		t.Fatalf("next %q while the target is up and has not gone back (amadan #2197)", next)
	}
	// It is down: its last report and its last status report are old.
	dead := w.wd.reportFor(w.id, moves.OfflineRoleTarget, w.uk.name)
	dead.At = time.Now().Add(-time.Hour)
	if err := writeOfflineReport(t.Context(), w.wd.s, dead); err != nil {
		t.Fatal(err)
	}
	w.heartbeat(w.uk, dead.At)
	w.finish("aborted")
	for _, p := range landedPaths(w.uk) {
		if !lexists(p) || !slices.Contains(dead.Lands, p) {
			t.Fatalf("%s: there %v, named in %v", p, lexists(p), dead.Lands)
		}
	}
	first := w.id
	archived := func() []string {
		return slices.Sorted(slices.Values(keysOf(w.s3.current(t, sealUK, moves.OfflineHostPrefix(offHost)))))
	}
	left := archived()
	if len(left) != 4 || !strings.HasPrefix(left[0], moves.OfflineArchivePrefix(offHost, first)) {
		t.Fatalf("the first move left %v", left)
	}

	w.reportStatus()
	for range passes {
		w.tickAll()
	}
	if rt := w.uk.row(offHost); (rt != nil) != (passes == 0) {
		t.Fatalf("after %d passes the target's row is %+v", passes, rt)
	}
	w.begin()
	if rt := w.uk.row(offHost); rt != nil {
		t.Fatalf("the target keeps the first move's row while the second is prepared: %+v", rt)
	}
	if w.id == first {
		t.Fatal("fixture: the second move has the first one's id")
	}
	w.seal()
	w.flipAndLand()
	w.open()
	w.finish("done")
	if got := archived(); !slices.Equal(got, left) {
		t.Fatalf("after the second move the bucket holds %v, want the first one's %v", got, left)
	}
	w.firstWake() // with every row the source had
	if code, out := w.door("abort", ""); code != http.StatusConflict {
		t.Fatalf("a move is still in flight: %d %s", code, out)
	}
}

// --- an abort never deletes the sealed files -----------------------------------------

var (
	keptSubject = offHost + " went back without its files"
	keptBody    = "The offline move " + offID + " of " + offHost + " was aborted, and ie-a does not have the files the move sealed. They are kept in the target region's bucket at moves/@offline/" + offHost + "/" + offID + "/. Put them back before the app is used."
)

// rebuildSource is the source box lost and built again under the same label,
// with an empty registry, data directory and opt directory.
func (lw *landWorld) rebuildSource() {
	lw.t.Helper()
	old := lw.ie
	lw.ie = lw.sw.sourceBox(old.name)
	lw.sw.ie = lw.ie
	if lw.ie.dd == old.dd || lw.ie.row(offHost) != nil || lexists(filepath.Join(lw.ie.dd, offHost)) {
		lw.t.Fatal("fixture: the rebuilt box is not empty")
	}
}

// restartSource is an agent restart on the source box.
func (lw *landWorld) restartSource() {
	lw.ie.restart()
	lw.sw.arm(lw.ie)
}

// runAborts is the operator's run watching a move that stays in state with no
// next step, as it does while the source box is down and its reports go stale:
// the run posts the abort itself once the budget is spent.
func runAborts(t *testing.T, state, reason string) {
	t.Helper()
	p := offlinerun.DefaultPolicy()
	v := offlinerun.View{State: state, ID: offID}
	act, m := offlinerun.Decide(v, p, offlinerun.NewMemory(offID), 0)
	if _, waits := act.(offlinerun.Wait); !waits {
		t.Fatalf("fixture: the run did not wait at first: %#v", act)
	}
	act, _ = offlinerun.Decide(v, p, m, p.Offline)
	if want := (offlinerun.Post{Verb: offlinerun.VerbAbort, Reason: reason}); act != want {
		t.Fatalf("fixture: the run decided %#v, want %#v", act, want)
	}
}

// revertSource runs the source box's pass after the abort, and requires that
// the box says it has gone back: what the finish door needs to end the move.
func (lw *landWorld) revertSource() {
	t := lw.t
	t.Helper()
	if st := lw.state(); st != provision.OfflineReverting {
		t.Fatalf("fixture: state %q", st)
	}
	lw.sw.mustPass(lw.ie)
	for _, role := range []string{moves.OfflineRoleSource, moves.OfflineRoleSealer} {
		if r := lw.wd.report(role, lw.ie.name); r.Phase != moves.OfflinePhaseReverted {
			t.Fatalf("the %s report says %s", role, r.Phase)
		}
	}
}

// requireTheFilesExist: after the move went back, the app's files and env file
// are on the source box, or the sealed archive that holds them is kept.
func (lw *landWorld) requireTheFilesExist() {
	t := lw.t
	t.Helper()
	files, env := isDir(filepath.Join(lw.ie.dd, offHost)), lexists(filepath.Join(lw.ie.dd, offHost+".env"))
	if files && env || lw.archiveThere() {
		return
	}
	t.Errorf("the source box went back without the app's files (files %v, env %v) and the archive is deleted", files, env)
	t.Logf("the target box's parked copy: %v", keysOf(lw.parked(moves.OfflineRoleTarget)))
}

// requireArchive: the sealed archive with what lies beside it, and nothing else
// of the move, is in the target's bucket.
func (lw *landWorld) requireArchive() {
	t := lw.t
	t.Helper()
	prefix := moves.OfflineArchivePrefix(offHost, offID)
	want := []string{prefix + offlineArchiveManifest, prefix + offlineArchiveSealed, prefix + offlineEnvReportObject, prefix + offlineTimersObject}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(keysOf(lw.s3.current(t, sealUK, moves.OfflineHostPrefix(offHost))))); !slices.Equal(got, want) {
		t.Fatalf("the target's bucket holds %v, want %v", got, want)
	}
}

// requireNotPaged and requirePaged: the archive is kept, and a person was
// paged never, or once.
func (lw *landWorld) requireNotPaged() {
	lw.t.Helper()
	lw.requireArchive()
	if len(lw.sw.pages) != 0 {
		lw.t.Fatalf("pages %q", lw.sw.pages)
	}
}

func (lw *landWorld) requirePaged() {
	lw.t.Helper()
	lw.requireArchive()
	if !slices.Equal(lw.sw.pages, []string{"incident: " + keptSubject}) || lw.sw.bodies[0] != keptBody {
		lw.t.Fatalf("pages %q, bodies %q", lw.sw.pages, lw.sw.bodies)
	}
}

// stopAtTheLift is a source pass whose agent dies once the tombstone is lifted:
// the instance can be woken, and the abort is not over.
func (lw *landWorld) stopAtTheLift() {
	t, w := lw.t, lw.ie.w
	t.Helper()
	offlineSealFaults.Store(w, func(point string) error {
		if point == "revert-lift" {
			return errors.New("the agent stopped")
		}
		return nil
	})
	defer offlineSealFaults.Delete(w)
	if err := lw.sw.pass(lw.ie); err == nil {
		t.Fatal("fixture: the pass did not stop")
	}
	lw.sw.requireServing()
}

// launch is what a launch and the app then leave on the source's disk: the env
// file and the key put back, and as many files as were sealed.
func (lw *landWorld) launch() {
	t, dd := lw.t, lw.ie.dd
	t.Helper()
	writeFile(t, filepath.Join(dd, offHost+".env"), "CARLOS_INSTANCE_KEY=the-instance-key\nCARLOS_ADMIN_TOKEN=token\n")
	writeFile(t, filepath.Join(dd, offHost, "instance.key"), "app key file")
	writeFile(t, filepath.Join(dd, offHost, "uploads", "new.png"), "written since")
}

// spoil writes a body that does not parse over a control object of the move.
func (lw *landWorld) spoil(key string) {
	lw.t.Helper()
	if err := moves.PutReplace(context.Background(), lw.wd.s, key, []byte("{")); err != nil {
		lw.t.Fatal(err)
	}
}

// Controls: an abort while the source still has its disk leaves the app's
// files where they were, and a move whose source box was rebuilt after the
// seal lands whole when it goes forward.
func TestOfflineSealedMoveKeepsTheFilesEitherWay(t *testing.T) {
	t.Run("abort, the source box intact", func(t *testing.T) {
		lw := newLandWorld(t)
		lw.wd.abort()
		lw.revertSource()
		if !isDir(lw.srcFiles) || !lexists(lw.srcEnv) {
			t.Fatal("the abort took the source's files")
		}
		lw.requireTheFilesExist()
	})
	t.Run("forward, the source box rebuilt", func(t *testing.T) {
		lw := newLandWorld(t)
		lw.rebuildSource()
		lw.sw.mustPass(lw.ie)
		lw.flipAndLand(1)
		lw.requireLanded()
		lw.wd.open()
		lw.uk.tick()
		if rt := lw.uk.row(offHost); rt == nil || rt.Status != "ready" {
			t.Fatalf("not opened: %+v", rt)
		}
		lw.requireSourceBytes()
	})
}

// Whatever became of the source box, an abort of a sealed move ends, keeps the
// sealed files and deletes the staged replica. It pages once when the files
// are gone from the box, over more passes and an agent restart.
func TestAnAbortNeverDeletesTheSealedFiles(t *testing.T) {
	sealer := moves.OfflineReportKey(offHost, offID, moves.OfflineRoleSealer, "ie-a")
	abort := func(lw *landWorld) { lw.wd.abort() }
	for _, c := range []struct {
		name  string
		opts  landOpts
		run   func(lw *landWorld)
		paged bool
	}{
		{"intact, flat", landOpts{}, abort, false},
		{"intact, nested", landOpts{nested: true}, abort, false},
		{"intact, an env file alone", landOpts{noFiles: true}, abort, false},
		{"intact, no env file", landOpts{noEnv: true, configKey: "the-instance-key"}, abort, false},
		{"intact, the target publishes another bucket", landOpts{}, func(lw *landWorld) {
			lw.wd.abort()
			lw.sw.publishTarget(sealIE, sealIERegion)
		}, false},
		{"intact, a sealer report that does not parse", landOpts{}, func(lw *landWorld) {
			lw.wd.abort()
			lw.spoil(sealer)
		}, false},
		{"intact, a seal that does not parse", landOpts{}, func(lw *landWorld) {
			lw.spoil(moves.OfflineSealKey(offHost, offID))
			lw.wd.abort()
		}, false},
		{"rebuilt while sealed, then the run aborts", landOpts{}, func(lw *landWorld) {
			lw.rebuildSource()
			lw.sw.mustPass(lw.ie)
			if rt := lw.ie.row(offHost); rt == nil || rt.HoldOp != offID {
				lw.t.Fatalf("fixture: the rebuilt box's row %+v", rt)
			}
			runAborts(lw.t, provision.OfflineSealed, offlinerun.ReasonBudgetOffline)
			lw.wd.abort()
		}, true},
		{"rebuilt after the abort", landOpts{}, func(lw *landWorld) {
			lw.wd.abort()
			lw.rebuildSource()
			lw.ie.reconcile()
		}, true},
		{"rebuilt after landing", landOpts{}, func(lw *landWorld) {
			lw.flipAndLand(1)
			lw.requireLanded()
			runAborts(lw.t, provision.OfflineLanded, offlinerun.ReasonBudgetOpenCheck)
			lw.wd.abort()
			lw.uk.tick()
			lw.rebuildSource()
		}, true},
		{"rebuilt after the lift, and woken", landOpts{}, func(lw *landWorld) {
			lw.wd.abort()
			lw.stopAtTheLift()
			lw.rebuildSource()
			lw.ie.reconcile()
			lw.launch()
		}, true},
		{"rebuilt while sealed, and the agent stops once the row is released", landOpts{}, func(lw *landWorld) {
			lw.rebuildSource()
			lw.sw.mustPass(lw.ie)
			lw.wd.abort()
			lw.stopAtTheLift()
			if len(lw.sw.pages) != 0 {
				lw.t.Fatalf("paged before the lift: %q", lw.sw.pages)
			}
		}, true},
		// Astra's sequence (round 2): a launch makes up for a lost files
		// directory on the disk the files were sealed from. Nobody is
		// paged, and the archive is what is left of them.
		{"the files directory lost, then woken, then a sealer report that does not parse", landOpts{}, func(lw *landWorld) {
			if err := os.RemoveAll(lw.srcFiles); err != nil {
				lw.t.Fatal(err)
			}
			lw.wd.abort()
			lw.stopAtTheLift()
			lw.launch()
			lw.spoil(sealer)
		}, false},
	} {
		for _, staged := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, staged %v", c.name, staged), func(t *testing.T) {
				c.opts.staged = staged
				lw := newLandWorldWith(t, c.opts)
				c.run(lw)
				for i := range 4 {
					if i == 3 {
						lw.restartSource()
					}
					lw.revertSource()
					if c.paged {
						lw.requirePaged()
					} else {
						lw.requireNotPaged()
					}
				}
				lw.requireTheFilesExist()
			})
		}
	}
}

// Only a seal's directory that is not there counts as the files gone. One that
// cannot be looked at says nothing.
func TestAnErrorLookingForTheSealsDirectoryIsNotPaged(t *testing.T) {
	lw := newLandWorldWith(t, landOpts{staged: true})
	dir := moves.OfflineParkDir(lw.ie.dd, offHost, offID, moves.OfflineRoleSealer)
	if err := os.RemoveAll(filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Dir(dir), "not a directory")
	if _, err := os.Lstat(dir); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture: %v", err)
	}
	lw.wd.abort()
	lw.revertSource()
	lw.requireNotPaged()
}

// Only a valid seal says that files were sealed, so a source built again
// without one is not paged for. The abort ends, and what there is of the
// archive stays.
func TestARebuiltSourceWithNoValidSealIsNotPaged(t *testing.T) {
	ctx, sealKey := context.Background(), moves.OfflineSealKey(offHost, offID)
	for name, spoil := range map[string]func(lw *landWorld) error{
		"no seal":        func(lw *landWorld) error { return lw.wd.s.Delete(ctx, sealKey) },
		"does not parse": func(lw *landWorld) error { return moves.PutReplace(ctx, lw.wd.s, sealKey, []byte("{")) },
		"not this move's": func(lw *landWorld) error {
			seal := lw.seal
			seal.Op = p1ID
			return moves.PutReplace(ctx, lw.wd.s, sealKey, mustJSON(lw.t, seal))
		},
		"does not read": func(lw *landWorld) error {
			lw.faultStore().getFails = func(key string) bool { return key == sealKey }
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			lw := newLandWorldWith(t, landOpts{staged: true})
			lw.wd.abort()
			lw.rebuildSource()
			if err := spoil(lw); err != nil {
				t.Fatal(err)
			}
			lw.revertSource()
			lw.requireNotPaged()
		})
	}
	t.Run("lost between the archive and its seal", func(t *testing.T) {
		sw := newSealWorld(t)
		sw.instance(sw.ie)
		sw.stage()
		sw.mustStagePass(sw.ie)
		sw.move(provision.OfflineStartStaged(offID, "op@example.com", sw.clock()))
		sw.ie.tick()
		sw.move(provision.OfflineSeal(offID, "ie-a", []string{"ie-a"}))
		w := sw.ie.w
		offlineSealFaults.Store(w, func(point string) error {
			if point == "archive" {
				return errors.New("the box is lost")
			}
			return nil
		})
		defer offlineSealFaults.Delete(w)
		if err := sw.pass(sw.ie); err == nil {
			t.Fatal("fixture: the pass did not stop")
		}
		archived := func() []string {
			return slices.Sorted(slices.Values(keysOf(sw.list(sealUK, moves.OfflineArchivePrefix(offHost, offID)))))
		}
		prefix := moves.OfflineArchivePrefix(offHost, offID)
		want := []string{prefix + offlineArchiveManifest, prefix + offlineArchiveSealed}
		if _, _, ok := sw.sealRecord(); ok || len(archived()) <= len(want) {
			t.Fatalf("fixture: sealed %v, the bucket holds %v", ok, archived())
		}
		lw := &landWorld{t: t, sw: sw, wd: sw.offWorld, s3: &landS3{f: sw.fake}, ie: sw.ie, uk: sw.uk}
		sw.abort()
		lw.rebuildSource()
		lw.revertSource()
		if got := archived(); !slices.Equal(got, want) || len(sw.pages) != 0 {
			t.Fatalf("the bucket holds %v, want %v; pages %q", got, want, sw.pages)
		}
	})
}

// stuckStore does not answer a read of key until the reader gives up. asked is
// called first.
type stuckStore struct {
	release.Store
	key   string
	asked func()
}

func (s *stuckStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key != s.key {
		return s.Store.Get(ctx, key)
	}
	s.asked()
	select {
	case <-ctx.Done():
		return nil, "", ctx.Err()
	case <-time.After(10 * time.Second):
		return nil, "", errors.New("the reader never gave up")
	}
}

// Nothing the question or its page waits for keeps the instance down (Astra
// round 3): by the time either is stuck, the source can be woken.
func TestTheInstanceIsBackBeforeAnythingIsAsked(t *testing.T) {
	t.Run("the seal's read is stuck", func(t *testing.T) {
		saved := offlineAskWait
		offlineAskWait = 50 * time.Millisecond
		t.Cleanup(func() { offlineAskWait = saved })
		lw := newLandWorldWith(t, landOpts{staged: true})
		lw.wd.abort()
		lw.rebuildSource()
		lw.ie.reconcile()
		asked, store := 0, lw.wd.s
		lw.wd.s = &stuckStore{Store: store, key: moves.OfflineSealKey(offHost, offID), asked: func() {
			asked++
			lw.sw.requireServing()
		}}
		t.Cleanup(func() { lw.wd.s = store })
		began := time.Now()
		lw.revertSource()
		if took := time.Since(began); asked != 1 || took > 8*time.Second {
			t.Fatalf("asked %d times, and the pass took %s", asked, took)
		}
		lw.requireNotPaged()
	})
	t.Run("the pager is stuck", func(t *testing.T) {
		lw := newLandWorldWith(t, landOpts{staged: true})
		lw.wd.abort()
		lw.rebuildSource()
		lw.ie.reconcile()
		stuck, release := make(chan struct{}), make(chan struct{})
		page := lw.ie.w.cfg.Page
		lw.ie.w.cfg.Page = func(ctx context.Context, level, subject, body string) error {
			close(stuck)
			<-release
			return page(ctx, level, subject, body)
		}
		done := make(chan error, 1)
		go func() { done <- lw.ie.w.offlineRound(context.Background(), lw.wd.s, lw.wd.record()) }()
		select {
		case <-stuck:
		case err := <-done:
			t.Fatalf("the round ended without paging: %v", err)
		}
		func() {
			defer close(release)
			lw.sw.requireServing()
		}()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		lw.revertSource()
		lw.requirePaged()
	})
}

// A move that was never staged has only its seal to say where the replica is,
// so its abort waits for the seal with the instance back.
func TestANeverStagedAbortWaitsForItsSealWithTheInstanceBack(t *testing.T) {
	lw := newLandWorldWith(t, landOpts{})
	lw.wd.abort()
	fs := lw.faultStore()
	fs.getFails = func(key string) bool { return key == moves.OfflineSealKey(offHost, offID) }
	if err := lw.sw.pass(lw.ie); err == nil {
		t.Fatal("the replica was deleted without knowing where it is")
	}
	lw.sw.requireServing()
	fs.getFails = nil
	lw.revertSource()
	lw.requireNotPaged()
}

// The stager and the sealer can be two boxes, and either can run first. Only
// the sealer asks about the files.
func TestAnAbortOverTwoBoxesNeverDeletesTheSealedFiles(t *testing.T) {
	for _, lost := range []bool{false, true} {
		for _, stagerFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("the files lost %v, the stager first %v", lost, stagerFirst), func(t *testing.T) {
				sw := newSealWorld(t)
				sw.instance(sw.ie)
				ieB := sw.sourceBox("ie-b")
				sw.stageBy("ie-b")
				sw.mustStagePass(ieB)
				sw.move(provision.OfflineStartStaged(offID, "op@example.com", sw.clock()))
				sw.ie.tick()
				ieB.tick()
				sw.move(provision.OfflineSeal(offID, "ie-a", []string{"ie-a", "ie-b"}))
				sw.mustPass(sw.ie)
				if st := sw.record().Move.State; st != provision.OfflineSealed {
					t.Fatalf("fixture: state %s", st)
				}
				lw := &landWorld{t: t, sw: sw, wd: sw.offWorld, s3: &landS3{f: sw.fake}, ie: sw.ie, uk: sw.uk}
				if lost {
					lw.rebuildSource()
				}
				sw.abort()
				if stagerFirst {
					sw.mustPass(ieB)
					lw.requireNotPaged()
				}
				lw.revertSource()
				if !stagerFirst {
					sw.mustPass(ieB)
				}
				if r := sw.report(moves.OfflineRoleStager, "ie-b"); r.Phase != moves.OfflinePhaseReverted {
					t.Fatalf("the stager reports %s", r.Phase)
				}
				if lost {
					lw.requirePaged()
				} else {
					lw.requireNotPaged()
				}
			})
		}
	}
}

// A page that did not go out is sent again by a box with Phase 1 off, after a
// restart too, and exactly once. Until then the box's passes are not idle;
// once it is sent and the move is over, they are.
func TestAPageThatFailedIsSentAgainWithPhase1Off(t *testing.T) {
	lw := newLandWorldWith(t, landOpts{staged: true})
	ctx := context.Background()
	lw.wd.abort()
	lw.rebuildSource()
	refuse, tries := true, 0
	pager := func() {
		page := lw.ie.w.cfg.Page
		lw.ie.w.cfg.Page = func(ctx context.Context, level, subject, body string) error {
			if tries++; refuse {
				return errors.New("the pager is down")
			}
			return page(ctx, level, subject, body)
		}
	}
	pager()
	if lw.ie.w.cfg.Enabled || !lw.ie.w.cfg.OfflineCapable {
		t.Fatal("fixture: want Phase 1 off on an offline-capable box")
	}
	lw.revertSource()
	lw.wd.move(provision.OfflineFinish(offID, lw.wd.clock()))
	pass := func() {
		t.Helper()
		if err := movesPass(ctx, lw.wd.s, lw.ie.w); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if tries != 1 || len(lw.sw.pages) != 0 || lw.ie.w.walkedIdle {
		t.Fatalf("inside the backoff: %d tries, pages %q, idle %v", tries, lw.sw.pages, lw.ie.w.walkedIdle)
	}
	lw.restartSource()
	pager()
	refuse = false
	lw.wd.advance(time.Hour)
	pass()
	if !slices.Equal(lw.sw.pages, []string{"incident: " + keptSubject}) || lw.sw.bodies[0] != keptBody {
		t.Fatalf("pages %q, bodies %q", lw.sw.pages, lw.sw.bodies)
	}
	if !lw.ie.w.walkedIdle || movesDirHolds(lw.ie.dd) {
		t.Fatal("a delivered page of a move that is over keeps the box from idling")
	}
	lw.restartSource()
	pager()
	lw.wd.advance(time.Hour)
	pass()
	pass()
	if len(lw.sw.pages) != 1 {
		t.Fatalf("paged again: %q", lw.sw.pages)
	}
}
