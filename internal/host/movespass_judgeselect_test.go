package host

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/provision/judgediff"
	"github.com/carlosframework/platform/internal/release/requestwitness"
)

// The moves idle check judges only records whose body carries a move (S3
// polling part 4, Task 4, spec §3.1): movesIdle lists the record view under
// the pass's judge with movesIdleSelector. The one decision this may change
// is the spec's stated exception: a slot that cannot be read for a record
// with no move made today's check answer "not idle"; filtered, the check
// answers idle, and the next pass that walks fails on that slot as before.

// movesIdleWorld is one materialized Spec with the record view armed and a
// moves worker whose last pass walked and found nothing (walkedIdle), so
// movesIdle lists the view.
type movesIdleWorld struct {
	sp    judgediff.Spec
	world *judgediff.World
	s     *bucketShapedDirStore
	mw    *movesWorker
}

func newMovesIdleWorld(t *testing.T, sp judgediff.Spec) *movesIdleWorld {
	t.Helper()
	t.Setenv("CARLOS_HOST_CLAIM", "") // claims off: the provision guards read the process env
	viewUse.mu.Lock()
	viewUse.last = 0 // every run logs the view's state once, the same way
	viewUse.mu.Unlock()
	b, s := hostJudgediffBackend(t)
	world := judgediff.Materialize(t, sp, b, nil)
	armView(t, s)
	mw := newMovesWorker(moveCfg{Judge: provision.NewLifetimeJudge(), Region: "region-a"})
	mw.walkedIdle = true
	return &movesIdleWorld{sp: sp, world: world, s: s, mw: mw}
}

// movesIdleOutcome is one idle check: its answer and what its walk of the
// view returned.
type movesIdleOutcome struct {
	sp         judgediff.Spec
	idle       bool
	recs       []provision.Record
	unreadable map[string]bool
	cov        provision.Coverage
	err        error
	ref        func() movesIdleRef // set on the differential's off run only
}

// movesIdleRef is what a full tolerant walk of a fresh copy of the Spec,
// with the same failures, says key by key: which keys' observations fail
// and with what error, the records the slots vouch for (a stale record,
// Move or not, is not among them), and the hosts whose body is corrupt. It
// judges every key and never stops early, so it predicts what a strict walk
// judging any subset of the keys returns: its first failing key in walk
// order (plan R3-1), or else the reference's records and unreadable hosts
// restricted to the keys it judged.
type movesIdleRef struct {
	keys       []string          // every listed key, in walk order
	failed     map[string]string // key -> error text
	recs       []provision.Record
	unreadable map[string]bool
}

var movesIdleRefLine = regexp.MustCompile(`^provision: skipping record (\S+): unreadable: (.*)$`)

func movesIdleReference(t *testing.T, sp judgediff.Spec) movesIdleRef {
	t.Helper()
	t.Setenv("CARLOS_HOST_CLAIM", "")
	b, s := hostJudgediffBackend(t)
	judgediff.Materialize(t, sp, b, nil)
	logs := judgediff.CaptureLogs(t)
	recs, _, unreadable, cov, err := provision.ListAllRecordsSelected(context.Background(), s, provision.NewLifetimeJudge(), false, nil, nil)
	lines := logs.Lines()
	if err != nil || cov.Filtered() {
		t.Fatalf("seed %d: reference walk: %v %+v", sp.Seed, err, cov)
	}
	ref := movesIdleRef{failed: map[string]string{}, recs: recs, unreadable: unreadable}
	for _, r := range sp.Records {
		ref.keys = append(ref.keys, r.Key())
	}
	slices.Sort(ref.keys)
	for _, l := range lines {
		if m := movesIdleRefLine.FindStringSubmatch(l); m != nil {
			ref.failed[m[1]] = m[2]
		}
	}
	return ref
}

// firstFailure is the error a strict walk judging the keys judged admits
// returns, or nil.
func (r movesIdleRef) firstFailure(judged func(string) bool) error {
	for _, k := range r.keys {
		if e, ok := r.failed[k]; ok && judged(k) {
			return fmt.Errorf("provision: read record %s: %s", k, e)
		}
	}
	return nil
}

// walk is what a strict walk that judged every key but skipped returns
// when it succeeds: the reference's records at the judged keys, and its
// unreadable hosts other than skippedHosts.
func (r movesIdleRef) walk(cov provision.Coverage) (recs []provision.Record, unreadable map[string]bool) {
	for _, rec := range r.recs {
		if !cov.Skipped[provision.RecordKey(rec.Account, rec.App, rec.Host)] {
			recs = append(recs, rec)
		}
	}
	unreadable = map[string]bool{}
	for h := range r.unreadable {
		if !cov.SkippedHosts[h] {
			unreadable[h] = true
		}
	}
	return recs, unreadable
}

// idleWith is the idle answer the reference predicts for a walk that
// judged every key but cov's skipped ones: no failure among them, no
// corrupt body, no vouched record with a move (and, in these fixtures, no
// move state held by the worker).
func (r movesIdleRef) idleWith(cov provision.Coverage) bool {
	if r.firstFailure(func(k string) bool { return !cov.Skipped[k] }) != nil {
		return false
	}
	recs, unreadable := r.walk(cov)
	return len(unreadable) == 0 && !slices.ContainsFunc(recs, func(rec provision.Record) bool { return rec.Move != nil })
}

// idle runs one idle check under the pass lock, as movesPass does.
func (x *movesIdleWorld) idle(t *testing.T) movesIdleOutcome {
	t.Helper()
	out := movesIdleOutcome{sp: x.sp}
	walked := false
	movesIdleWalked = func(recs []provision.Record, unreadable map[string]bool, cov provision.Coverage, err error) {
		walked = true
		out.recs, out.unreadable, out.cov, out.err = recs, unreadable, cov, err
	}
	defer func() { movesIdleWalked = nil }()
	x.mw.pass.Lock()
	out.idle = x.mw.movesIdle(context.Background(), x.s, x.mw.cfg.Judge)
	x.mw.pass.Unlock()
	if !walked {
		t.Fatal("fixture: the idle check did not list the record view")
	}
	return out
}

// movesIdleNames is the keys and hosts a run did not judge.
func movesIdleNames(cov provision.Coverage) map[string]bool {
	out := map[string]bool{}
	maps.Copy(out, cov.Skipped)
	maps.Copy(out, cov.SkippedHosts)
	return out
}

// Equal is the outcome rule (plan R2-5, R3-1), with every expectation
// taken from the off run's independent reference (movesIdleRef), never
// from the filtered run's own output. The selection is checked against
// the Spec: a filtered run skips only valid bodies with no move. Each
// run's error is the reference's first failure among the keys it judged,
// through StrictErrorAllowedWithReference. Each run that succeeds returns
// exactly the reference's records and unreadable hosts at the keys it
// judged, and the idle answer they imply. The idle answer may then differ
// only from not idle (off) to idle (on), and only when the off run's error
// names a skipped key and the reference, at the keys the filtered run
// judged, has no failure, no corrupt body and no vouched record with a
// move: the spec §3.1 exception, exactly.
func (off movesIdleOutcome) Equal(o judgediff.Outcome) error {
	on := o.(movesIdleOutcome)
	if off.ref == nil {
		return errors.New("the full run carries no reference")
	}
	ref := off.ref()
	skipped := movesIdleNames(on.cov)
	for _, r := range on.sp.Records {
		if on.cov.Skipped[r.Key()] && (r.Move || r.Body != judgediff.BodyValid) {
			return fmt.Errorf("the filtered run skipped %s (move %v, body %d)", r.Key(), r.Move, r.Body)
		}
	}
	if off.cov.Filtered() {
		return fmt.Errorf("the full run filtered: %+v", off.cov)
	}
	if want := ref.firstFailure(func(string) bool { return true }); fmt.Sprint(off.err) != fmt.Sprint(want) {
		return fmt.Errorf("the full run's error is %v, the reference predicts %v", off.err, want)
	}
	want := ref.firstFailure(func(k string) bool { return !on.cov.Skipped[k] })
	if err := judgediff.StrictErrorAllowedWithReference(off.err, on.err, want, skipped); err != nil {
		return err
	}
	for _, run := range []struct {
		name string
		out  movesIdleOutcome
	}{{"full", off}, {"filtered", on}} {
		if run.out.idle != (run.out.err == nil && ref.idleWith(run.out.cov)) {
			return fmt.Errorf("the %s run answered idle %v, the reference predicts %v", run.name, run.out.idle, !run.out.idle)
		}
		if run.out.err != nil {
			continue
		}
		recs, unreadable := ref.walk(run.out.cov)
		if !reflect.DeepEqual(recs, run.out.recs) {
			return fmt.Errorf("the %s run's records %v, the reference predicts %v", run.name, run.out.recs, recs)
		}
		if !maps.Equal(unreadable, run.out.unreadable) {
			return fmt.Errorf("the %s run's unreadable %v, the reference predicts %v", run.name, run.out.unreadable, unreadable)
		}
	}
	switch {
	case off.idle == on.idle:
		return nil
	case off.idle:
		return errors.New("the full check answered idle, the filtered one not idle")
	case movesIdleException(off, on, ref, skipped):
		return nil
	}
	return fmt.Errorf("idle: off %v (error %v), on %v (error %v, unreadable %v): not the §3.1 exception", off.idle, off.err, on.idle, on.err, on.unreadable)
}

// movesIdleException is the spec §3.1 exception: the full check failed on
// a key the filtered one skipped, the filtered walk succeeded, and the
// reference, at the keys the filtered run judged, has no failure, no
// corrupt body and no vouched record carrying a move.
func movesIdleException(off, on movesIdleOutcome, ref movesIdleRef, skipped map[string]bool) bool {
	if off.err == nil || on.err != nil {
		return false
	}
	if !slices.ContainsFunc(slices.Collect(maps.Keys(skipped)), func(n string) bool { return judgediff.Names(off.err.Error(), n) }) {
		return false
	}
	return ref.idleWith(on.cov)
}

// movesIdleAllowedLogs is the idle check's G2 allowlist: the walk's
// per-record unreadable line for a key the filtered walk skips. (The idle
// check's walk is strict, which returns that failure as its error rather
// than logging it; the entry keeps the oracle the same as the other judged
// walks' should the walk ever log it.)
var movesIdleAllowedLogs = []judgediff.Allowed{{
	Pattern:   regexp.MustCompile(`^provision: skipping record \S+: unreadable: `),
	PerRecord: true,
	Why:       "G2: a skipped record's slot is not read, so its unreadable observation is not logged",
}}

func init() { judgediff.Allowances.Register("moves-idle", movesIdleAllowedLogs) }

// movesIdleSpec is one account with a record per app at h<i>.example.com
// in region-a, each with a live slot; the records at moves carry a move.
func movesIdleSpec(n int, moves ...int) judgediff.Spec {
	sp := judgediff.Spec{Seed: 1, Now: judgediff.FixedNow, Accounts: []judgediff.Account{{ID: 2, Sqid: domains.Sqid(2)}}}
	for i := range n {
		r := judgediff.RecordSpec{Account: sp.Accounts[0].Sqid, App: fmt.Sprintf("app%d", i), Host: fmt.Sprintf("h%d.example.com", i),
			Region: "region-a", Channel: "edge", Incarnation: 1, Move: slices.Contains(moves, i)}
		sp.Records = append(sp.Records, r)
		sp.Slots = append(sp.Slots, judgediff.SlotSpec{Host: r.Host, Account: r.Account, App: r.App, Incarnation: 1, State: provision.SlotLive})
	}
	return sp
}

// runMovesIdle runs sp's idle check twice from fresh worlds: the filter
// forced off, then on. The off outcome carries the reference.
func runMovesIdle(t *testing.T, sp judgediff.Spec) (off, on movesIdleOutcome) {
	t.Helper()
	func() {
		defer provision.ForceJudgeAllForTest(true)()
		off = newMovesIdleWorld(t, sp).idle(t)
	}()
	off.ref = func() movesIdleRef { return movesIdleReference(t, sp) }
	on = newMovesIdleWorld(t, sp).idle(t)
	return off, on
}

// Ten records, two with a move: the warm idle check makes the change
// index poll and those two slot GETs, once each, and nothing else, and
// answers not idle (a move exists).
func TestMovesIdleJudgesOnlyMoveRecords(t *testing.T) {
	x := newMovesIdleWorld(t, movesIdleSpec(10, 3, 7))
	x.idle(t) // cold: builds the view
	x.world.ResetReads()
	x.s.wit.Reset()
	out := x.idle(t)
	requestwitness.Require(t, "moves idle, two moves", x.s.wit.Counts(), map[string]int{
		"GetObject control": 1, // the change index poll
		"GetObject slots":   2, // the two move records' slots
	})
	if out.idle {
		t.Fatal("the idle check answered idle with two records carrying a move")
	}
	want := map[string]bool{"h3.example.com": true, "h7.example.com": true}
	if got := x.world.SlotReads(); !maps.Equal(got, want) {
		t.Fatalf("warm slot GETs %v, want the two move records' %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	if out.cov.Judged != 2 || out.cov.Listed != 10 || !out.cov.Filtered() {
		t.Fatalf("coverage %+v, want 2 of 10 judged", out.cov)
	}
}

// The spec §3.1 exception, pinned: a record with no move whose slot cannot
// be read. Today's full check answers not idle; the filtered one answers
// idle. The next pass that walks (here, held to walk by a wake fence) runs
// the full strict walk exactly as today: it fails on that slot and lifts
// nothing; once the slot reads again, liftFences lifts the fence.
func TestMovesIdleSlotFailureOnMovelessRecord(t *testing.T) {
	sp := movesIdleSpec(3)
	sp.FailSlots = map[string]bool{"h1.example.com": true}
	off, on := runMovesIdle(t, sp)
	if off.idle || off.err == nil || !strings.Contains(off.err.Error(), sp.Records[1].Key()) {
		t.Fatalf("full check: idle %v, error %v; want not idle, failing on %s", off.idle, off.err, sp.Records[1].Key())
	}
	if !on.idle || on.err != nil || on.cov.Judged != 0 {
		t.Fatalf("filtered check: idle %v, error %v, coverage %+v; want idle, judging nothing", on.idle, on.err, on.cov)
	}
	if err := off.Equal(on); err != nil {
		t.Fatalf("the exception is refused: %v", err)
	}

	walk := func(filtered bool) (errs []string, lifted []string) {
		restore := provision.ForceJudgeAllForTest(!filtered)
		defer restore()
		x := newMovesIdleWorld(t, sp)
		var mu sync.Mutex
		x.mw.cfg.LiftFence = func(host string, gen uint64) bool {
			mu.Lock()
			lifted = append(lifted, fmt.Sprintf("%s@%d", host, gen))
			mu.Unlock()
			return true
		}
		x.mw.fenced.Store("h2.example.com", uint64(4)) // a cut's wake fence: the pass walks
		for _, fail := range []bool{true, false} {
			if !fail {
				x.s.DirStore.GetHook = nil // the slot reads again
			}
			err := movesPass(context.Background(), x.s, x.mw)
			errs = append(errs, fmt.Sprint(err))
		}
		return errs, lifted
	}
	offErrs, offLifted := walk(false)
	onErrs, onLifted := walk(true)
	if !slices.Equal(offErrs, onErrs) || !slices.Equal(offLifted, onLifted) {
		t.Fatalf("the walking pass differs: off %v lifted %v, on %v lifted %v", offErrs, offLifted, onErrs, onLifted)
	}
	if !strings.Contains(onErrs[0], "moves: list records: ") || !strings.Contains(onErrs[0], sp.Records[1].Key()) || onErrs[1] != "<nil>" {
		t.Fatalf("walking passes returned %v; want the strict walk's failure on %s, then success", onErrs, sp.Records[1].Key())
	}
	if !slices.Equal(onLifted, []string{"h2.example.com@4"}) {
		t.Fatalf("lifted %v; want the fence lifted only on the walk that read every slot", onLifted)
	}
}

// A corrupt body is judged (by the walk, whatever the selector says), lands
// in unreadable, and the check answers not idle, as today.
func TestMovesIdleUndecodableBodyNotIdle(t *testing.T) {
	sp := movesIdleSpec(4)
	sp.Records[2].Body = judgediff.BodyUndecodable
	off, on := runMovesIdle(t, sp)
	if on.idle || !on.unreadable["h2.example.com"] {
		t.Fatalf("filtered check: idle %v, unreadable %v; want not idle, h2 unreadable", on.idle, on.unreadable)
	}
	if off.idle != on.idle || !maps.Equal(off.unreadable, on.unreadable) {
		t.Fatalf("off idle %v unreadable %v, on idle %v unreadable %v", off.idle, off.unreadable, on.idle, on.unreadable)
	}
}

// One record with a valid move, and a skipped record with no move whose
// slot fails: both checks answer not idle. The full run fails on the
// skipped key; the filtered walk succeeds and sees the move.
func TestMovesIdleMoveRecordPlusSkippedFailure(t *testing.T) {
	sp := movesIdleSpec(3, 0)
	sp.FailSlots = map[string]bool{"h2.example.com": true}
	off, on := runMovesIdle(t, sp)
	if off.idle || on.idle {
		t.Fatalf("idle: off %v, on %v; want both not idle", off.idle, on.idle)
	}
	if off.err == nil || !strings.Contains(off.err.Error(), sp.Records[2].Key()) {
		t.Fatalf("full run's error %v; want it to name %s", off.err, sp.Records[2].Key())
	}
	if on.err != nil || !on.cov.Skipped[sp.Records[2].Key()] {
		t.Fatalf("filtered run: error %v, coverage %+v; want success with %s skipped", on.err, on.cov, sp.Records[2].Key())
	}
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
}

// A corrupt body anywhere makes the idle check's walk judge every key:
// identical to today, the same error from the same failing slot and the
// same slot reads.
func TestMovesIdleCorruptBodyFallsBackFull(t *testing.T) {
	sp := movesIdleSpec(5)
	sp.Records[4].Body = judgediff.BodyUndecodable
	sp.FailSlots = map[string]bool{"h1.example.com": true}
	var reads [2]map[string]bool
	var outs [2]movesIdleOutcome
	for i, filtered := range []bool{false, true} {
		func() {
			defer provision.ForceJudgeAllForTest(!filtered)()
			x := newMovesIdleWorld(t, sp)
			x.idle(t) // cold: builds the view
			x.world.ResetReads()
			outs[i] = x.idle(t)
			reads[i] = x.world.SlotReads()
		}()
	}
	off, on := outs[0], outs[1]
	if on.cov.Filtered() {
		t.Fatalf("the filtered run filtered with a corrupt body listed: %+v", on.cov)
	}
	if fmt.Sprint(off.err) != fmt.Sprint(on.err) || off.idle != on.idle || on.idle || !maps.Equal(reads[0], reads[1]) {
		t.Fatalf("off: idle %v error %v reads %v; on: idle %v error %v reads %v", off.idle, off.err, reads[0], on.idle, on.err, reads[1])
	}
}

// The oracle itself (Astra R1): the full walk fails on skipped moveless
// record A, selected record B carries a live move, and record C carries a
// move its slot no longer vouches for (retired). The true outcomes pass.
// A filtered result that drops B and answers idle must be refused, though
// its own records hold no move. Without B, C's stale move does not count:
// the exception stands.
func TestMovesIdleOracleRefusesDroppedMoveRecord(t *testing.T) {
	sp := movesIdleSpec(3, 1, 2)
	sp.Slots[2].State = provision.SlotRetired
	sp.FailSlots = map[string]bool{"h0.example.com": true}
	off, on := runMovesIdle(t, sp)
	if off.idle || on.idle || off.err == nil || on.err != nil || len(on.recs) != 1 || on.recs[0].Host != "h1.example.com" {
		t.Fatalf("fixture: off idle %v error %v; on idle %v error %v records %v", off.idle, off.err, on.idle, on.err, on.recs)
	}
	if err := off.Equal(on); err != nil {
		t.Fatalf("the true outcomes are refused: %v", err)
	}
	dropped := on
	dropped.recs, dropped.idle = nil, true
	if err := off.Equal(dropped); err == nil {
		t.Fatal("the oracle accepted a filtered walk that dropped selected live-move record B and answered idle")
	}

	// Without B: C is judged (its body has a move) but stale, so the
	// filtered check is idle and the exception holds.
	sp = movesIdleSpec(3, 2)
	sp.Slots[2].State = provision.SlotRetired
	sp.FailSlots = map[string]bool{"h0.example.com": true}
	off, on = runMovesIdle(t, sp)
	if !on.cov.Skipped[sp.Records[0].Key()] || on.cov.Skipped[sp.Records[2].Key()] {
		t.Fatalf("fixture: coverage %+v; want A skipped and C judged", on.cov)
	}
	if off.idle || !on.idle {
		t.Fatalf("idle: off %v, on %v; want the exception (off not idle, on idle)", off.idle, on.idle)
	}
	if err := off.Equal(on); err != nil {
		t.Fatalf("the exception with a stale move record is refused: %v", err)
	}
}

func movesIdleDiffOptions() judgediff.Options {
	o := judgediff.DefaultOptions()
	o.Move = 0.03 // most seeds have no move, so the exception is reached
	o.Undecodable, o.WrongPath = 0.01, 0.01
	o.Journal, o.ReplicaPending, o.RouteRow = 0, 0, 0
	o.Snapshot, o.Release, o.OrphanRun, o.OrphanGrant = 0, 0, 0, 0
	return o
}

// The idle check filtered against the filter forced off (spec §4), with
// slot failures only on records the filter skips.
func TestMovesIdleJudgeSelectionDifferential(t *testing.T) {
	var mu sync.Mutex
	filtered, exception, moved := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	t.Cleanup(func() {
		n := len(judgediff.Seeds(t))
		t.Logf("%d of %d seeds filtered, %d reached the §3.1 exception, %d had a move", len(filtered), n, len(exception), len(moved))
		if n > 1 && (len(filtered) < n/2 || len(exception) == 0 || len(moved) == 0) {
			t.Errorf("the seeds exercise too little: %d filtered, %d exceptions, %d moves of %d", len(filtered), len(exception), len(moved), n)
		}
	})
	var lastOff movesIdleOutcome
	judgediff.Run(t, "moves-idle", movesIdleDiffOptions(), func(t *testing.T, sp judgediff.Spec, on bool) (judgediff.Outcome, provision.Coverage) {
		out := newMovesIdleWorld(t, sp).idle(t)
		if !on {
			out.ref = func() movesIdleRef { return movesIdleReference(t, sp) }
			lastOff = out
		}
		if on && sp.FailSlots != nil {
			mu.Lock()
			if out.cov.Filtered() {
				filtered[sp.Seed] = true
			}
			if out.idle && !lastOff.idle {
				exception[sp.Seed] = true
			}
			if slices.ContainsFunc(sp.Records, func(r judgediff.RecordSpec) bool { return r.Move }) {
				moved[sp.Seed] = true
			}
			mu.Unlock()
		}
		return out, out.cov
	})
}
