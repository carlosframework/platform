package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/provision/judgediff"
	"github.com/carlosframework/platform/internal/release"
)

// The lifetime migration idle walk judges only pre-lifetime bodies
// (Incarnation 0 and not retired; S3 polling part 4, Task 7, spec §3.2):
// the pass acts on nothing else, and re-observes each candidate under its
// locks (classifyLocked) before it acts. The tolerant walk has no whole-set
// gate, so nothing else consults what it skipped.

// migrationWorld is one materialized Spec on a claims-off console with
// lifetimes on and CARLOS_LIFETIMES_MIGRATE set, every Spec account in the
// console.
type migrationWorld struct {
	sp    judgediff.Spec
	world *judgediff.World
	s     *bucketShapedDirStore
	root  string
	fx    *consoleFixture
}

func newMigrationWorld(t *testing.T, sp judgediff.Spec) *migrationWorld {
	t.Helper()
	// Building the world logs; only the pass's own lines are compared.
	out := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(out)

	clock := useLifetimesClock(t)
	t.Cleanup(provision.SetRecordMigrationWaitForTest(20*time.Millisecond, 5*time.Millisecond))
	root := t.TempDir()
	d := release.NewDirStore(root)
	d.EnableChangeIndex()
	s := newBucketShapedDirStore(d)
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Releases: s})
	b := judgediff.Backend{
		Put:        func(key string, body []byte) error { return rawPut(root, key, body) },
		SetGetHook: func(h func(string) error) { d.GetHook = h },
	}
	world := judgediff.Materialize(t, sp, b, nil)
	for _, a := range sp.Accounts {
		if err := fx.st.CreateAccount(a.ID, a.Sqid, "judgediff", "paul@keymail.dev", sp.Now); err != nil {
			t.Fatal(err)
		}
	}
	turnLifetimesOn(t, fx.srv, clock)
	fx.srv.cfg.LifetimesMigrate = true
	return &migrationWorld{sp: sp, world: world, s: s, root: root, fx: fx}
}

// migrationOutcome is one pass: its walk's Coverage, the candidates in the
// order it took them, what it attempted and returned, and everything it did
// as a delta from the store, the migration table and the job's status.
type migrationOutcome struct {
	sp         judgediff.Spec
	cov        provision.Coverage
	candidates []string // record keys, in the pass's order
	attempted  int
	passErr    error
	rows       []string          // record_migrations, op ids and ETags aside, sorted
	store      map[string]string // key -> body after the pass ("<deleted>" when gone), for keys it changed
	jobState   JobState
	jobErr     string

	ref func() []string // the off run's reference candidates, in the differential
}

// migrationOpETag matches a slot's bound record ETag: the ETag of a body
// that carries a random op id, so two worlds differ in it.
var migrationOpETag = regexp.MustCompile(`"record_etag":"[^"]*"`)

// pass runs one migration pass as incarnationMigrationPass does (one
// admitted unit, one job run) and returns its outcome. atWalk, when not nil,
// runs after the walk and before any candidate's locks.
func (x *migrationWorld) pass(t *testing.T, atWalk func()) migrationOutcome {
	t.Helper()
	out := migrationOutcome{sp: x.sp}
	before := storeTree(t, x.root)
	walked := false
	migrationPassWalked = func(cov provision.Coverage, candidates []provision.Record) {
		walked = true
		out.cov = cov
		for _, c := range candidates {
			out.candidates = append(out.candidates, provision.RecordKey(c.Account, c.App, c.Host))
		}
		if atWalk != nil {
			atWalk()
		}
	}
	defer func() { migrationPassWalked = nil }()
	srv := x.fx.srv
	if !srv.lifetimesIteration(context.Background(), "incarnation migration", true, true, func(ctx context.Context) {
		_ = srv.jobs.Run(ctx, "StartIncarnationMigrationPass", func(ctx context.Context) error {
			out.attempted, out.passErr = srv.migratePreLifetimeRecords(ctx)
			return out.passErr
		})
	}) {
		t.Fatal("fixture: the migration pass was not admitted")
	}
	if !walked {
		t.Fatal("fixture: the pass did not walk the records")
	}
	rows, err := x.fx.st.db.Query(`SELECT op_id, account, app, host, expect_etag, state FROM record_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ops := map[string]string{} // op id -> its stand-in
	for rows.Next() {
		var op, acct, app, host, expect, state string
		if err := rows.Scan(&op, &acct, &app, &host, &expect, &state); err != nil {
			t.Fatal(err)
		}
		ops[op] = "<op " + acct + "/" + app + "/" + host + ">"
		out.rows = append(out.rows, fmt.Sprintf("%s/%s/%s expect=%q %s", acct, app, host, expect, state))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out.rows)
	norm := func(s string) string {
		for op, as := range ops {
			s = strings.ReplaceAll(s, op, as)
		}
		return migrationOpETag.ReplaceAllString(s, `"record_etag":"<etag>"`)
	}
	after := storeTree(t, x.root)
	out.store = map[string]string{}
	for k, v := range after {
		if before[k] != v {
			out.store[k] = norm(v)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			out.store[k] = "<deleted>"
		}
	}
	for _, j := range srv.jobs.Snapshot() {
		if j.Name == "StartIncarnationMigrationPass" {
			out.jobState, out.jobErr = j.State, j.Err
		}
	}
	return out
}

// committed is the migrations the pass committed.
func (o migrationOutcome) committed() int {
	n := 0
	for _, r := range o.rows {
		if strings.HasSuffix(r, " "+lifetimeCommitted) {
			n++
		}
	}
	return n
}

// migrationReference is the candidates a full tolerant judged walk of a
// fresh copy of the Spec (with the same failures), made apart from both
// runs, predicts: the records the slots vouch for with no lifetime yet,
// oldest first, then by key.
func migrationReference(t *testing.T, sp judgediff.Spec) []string {
	t.Helper()
	root := t.TempDir()
	d := release.NewDirStore(root)
	s := newBucketShapedDirStore(d)
	b := judgediff.Backend{
		Put:        func(key string, body []byte) error { return rawPut(root, key, body) },
		SetGetHook: func(h func(string) error) { d.GetHook = h },
	}
	judgediff.Materialize(t, sp, b, nil)
	logs := judgediff.CaptureLogs(t)
	recs, _, _, cov, err := provision.ListAllRecordsSelected(context.Background(), s, provision.NewLifetimeJudge(), false, nil, nil)
	logs.Stop()
	if err != nil || cov.Filtered() {
		t.Fatalf("seed %d: reference walk: %v %+v", sp.Seed, err, cov)
	}
	var pre []provision.Record
	for _, r := range recs {
		if r.Incarnation == 0 && !r.Retired {
			pre = append(pre, r)
		}
	}
	sort.SliceStable(pre, func(i, j int) bool {
		if !pre[i].CreatedAt.Equal(pre[j].CreatedAt) {
			return pre[i].CreatedAt.Before(pre[j].CreatedAt)
		}
		return provision.RecordKey(pre[i].Account, pre[i].App, pre[i].Host) < provision.RecordKey(pre[j].Account, pre[j].App, pre[j].Host)
	})
	var keys []string
	for _, r := range pre {
		keys = append(keys, provision.RecordKey(r.Account, r.App, r.Host))
	}
	return keys
}

// Equal is the outcome rule. The selection is checked against the Spec:
// the filtered run skips exactly the valid bodies that already have a
// lifetime (incarnation set, or retired). Both runs'
// candidates, in order, are the independent reference's. The attempts,
// the pass's returned error, the migration table (committed migrations
// and every other state), the store's changes (whole bodies) and the job's
// status are the filter-off run's exactly. Log lines are DiffLogs'
// (migrationAllowedLogs).
func (off migrationOutcome) Equal(o judgediff.Outcome) error {
	on := o.(migrationOutcome)
	if off.ref == nil {
		return errors.New("the full run carries no reference")
	}
	if off.cov.Filtered() || off.cov.Judged != off.cov.Listed {
		return fmt.Errorf("the full run filtered: %+v", off.cov)
	}
	for _, r := range on.sp.Records {
		skippable := r.Body == judgediff.BodyValid && (r.Incarnation != 0 || r.Retired)
		if skipped := on.cov.Skipped[r.Key()]; skipped != skippable {
			return fmt.Errorf("the filtered run skipped %s: %v; want %v (body %d, incarnation %d, retired %v)", r.Key(), skipped, skippable, r.Body, r.Incarnation, r.Retired)
		}
	}
	ref := off.ref()
	if !slices.Equal(off.candidates, ref) || !slices.Equal(on.candidates, ref) {
		return fmt.Errorf("candidates: off %v, on %v; the reference predicts %v", off.candidates, on.candidates, ref)
	}
	if off.attempted != on.attempted {
		return fmt.Errorf("attempts: off %d, on %d", off.attempted, on.attempted)
	}
	if migrationErrText(off.passErr) != migrationErrText(on.passErr) {
		return fmt.Errorf("the pass returned: off %v, on %v", off.passErr, on.passErr)
	}
	if !slices.Equal(off.rows, on.rows) {
		return fmt.Errorf("migrations differ:\n off %q\n  on %q", off.rows, on.rows)
	}
	if !maps.Equal(off.store, on.store) {
		var diff []string
		for _, k := range slices.Sorted(maps.Keys(off.store)) {
			if on.store[k] != off.store[k] {
				diff = append(diff, fmt.Sprintf("%s: off %q, on %q", k, off.store[k], on.store[k]))
			}
		}
		for _, k := range slices.Sorted(maps.Keys(on.store)) {
			if _, ok := off.store[k]; !ok {
				diff = append(diff, fmt.Sprintf("%s: only on, %q", k, on.store[k]))
			}
		}
		return fmt.Errorf("the store's changes differ:\n  %s", strings.Join(diff, "\n  "))
	}
	if off.jobState != on.jobState || off.jobErr != on.jobErr {
		return fmt.Errorf("job status: off %v %q, on %v %q", off.jobState, off.jobErr, on.jobState, on.jobErr)
	}
	return nil
}

func migrationErrText(err error) string {
	if err == nil {
		return ""
	}
	return "error: " + err.Error()
}

// migrationAllowedLogs is the migration idle walk's G2 allowlist: the
// tolerant walk's per-record unreadable line, for a key the filtered walk
// skips, when a skipped record's slot failed.
var migrationAllowedLogs = []judgediff.Allowed{{
	Pattern:             regexp.MustCompile(`^provision: skipping record \S+: unreadable: `),
	PerRecord:           true,
	NeedsSkippedFailure: true,
	Why:                 "G2: a skipped record's slot is not read, so its unreadable observation is not logged",
}}

func init() { judgediff.Allowances.Register("migration", migrationAllowedLogs) }

// migrationSpec is runSweepSpec(n, nil, nil) with the records at pre
// pre-lifetime: incarnation 0 and no slot.
func migrationSpec(n int, pre []int) judgediff.Spec {
	sp := runSweepSpec(n, nil, nil)
	gone := map[string]bool{}
	for _, i := range pre {
		sp.Records[i].Incarnation = 0
		gone[sp.Records[i].Host] = true
	}
	sp.Slots = slices.DeleteFunc(sp.Slots, func(s judgediff.SlotSpec) bool { return gone[s.Host] })
	return sp
}

// migrationGETs is one pass's slot GETs, split at the walk: those of the
// selection walk itself, and those made after it, under the candidates'
// locks. The request counter is reset just before the pass and again at
// the walk's end.
type migrationGETs struct {
	walk, locked           int
	walkHosts, lockedHosts map[string]bool
	out                    migrationOutcome
}

func measureMigration(t *testing.T, sp judgediff.Spec, filtered bool, prepare func(x *migrationWorld), atWalk func(x *migrationWorld)) migrationGETs {
	t.Helper()
	defer provision.ForceJudgeAllForTest(!filtered)()
	x := newMigrationWorld(t, sp)
	if prepare != nil {
		prepare(x)
	}
	var g migrationGETs
	x.world.ResetReads()
	x.s.wit.Reset()
	g.out = x.pass(t, func() {
		g.walk, g.walkHosts = x.s.wit.Counts()["GetObject slots"], x.world.SlotReads()
		x.world.ResetReads()
		x.s.wit.Reset()
		if atWalk != nil {
			atWalk(x)
		}
	})
	g.locked, g.lockedHosts = x.s.wit.Counts()["GetObject slots"], x.world.SlotReads()
	return g
}

// Forty records, three pre-lifetime. With every candidate refused by admit
// (another operation of its hostname is pending), no locked re-observation
// runs, so the pass's slot GETs are its selection walk's: three, those
// records', where today's walk reads forty (plan R2-6). The candidates are
// the reference's, in order. Admitted, each candidate is re-observed under
// its locks (classifyLocked) with exactly the slot GETs today's pass makes
// there, measured apart from the walk: a slot that appears for one
// candidate after the walk keeps that candidate from being migrated, in
// both runs.
func TestMigrationWalkJudgesOnlyPreLifetime(t *testing.T) {
	pre := []int{5, 18, 31}
	sp := migrationSpec(40, pre)
	want := map[string]bool{}
	var wantKeys []string
	for _, i := range pre {
		want[sp.Records[i].Host] = true
		wantKeys = append(wantKeys, sp.Records[i].Key())
	}
	ref := migrationReference(t, sp)
	if !slices.Equal(ref, wantKeys) {
		t.Fatalf("fixture: the reference's candidates %v, want %v", ref, wantKeys)
	}

	refuse := func(x *migrationWorld) {
		for _, i := range pre {
			r := sp.Records[i]
			if err := x.fx.st.BeginAllocation(Allocation{OpID: "blocker-" + r.Host, Account: r.Account, App: r.App, Host: r.Host, Incarnation: 1, Body: []byte(`{}`)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("refused", func(t *testing.T) {
		off := measureMigration(t, sp, false, refuse, nil)
		on := measureMigration(t, sp, true, refuse, nil)
		if off.walk != 40 || len(off.walkHosts) != 40 {
			t.Fatalf("fixture: today's walk made %d slot GETs of %d hosts, want 40", off.walk, len(off.walkHosts))
		}
		if on.walk != 3 || !maps.Equal(on.walkHosts, want) {
			t.Fatalf("the selection walk made %d slot GETs of %v, want 3 of %v", on.walk, slices.Sorted(maps.Keys(on.walkHosts)), slices.Sorted(maps.Keys(want)))
		}
		for name, g := range map[string]migrationGETs{"off": off, "on": on} {
			if g.locked != 0 || g.out.attempted != 0 || len(g.out.rows) != 0 || len(g.out.store) != 0 {
				t.Fatalf("%s: refused candidates made %d locked slot GETs, %d attempts, rows %v, changes %v", name, g.locked, g.out.attempted, g.out.rows, g.out.store)
			}
			if !slices.Equal(g.out.candidates, ref) {
				t.Fatalf("%s: candidates %v, the reference's %v", name, g.out.candidates, ref)
			}
		}
		if on.out.cov.Listed != 40 || on.out.cov.Judged != 3 {
			t.Fatalf("coverage %+v, want 3 of 40 judged", on.out.cov)
		}
		off.out.ref = func() []string { return ref }
		if err := off.out.Equal(on.out); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("admitted", func(t *testing.T) {
		// The second candidate's hostname gains a slot after the walk:
		// only the re-observation under its locks can see it.
		raced := sp.Records[pre[1]]
		race := func(x *migrationWorld) {
			writeSlot(t, x.fx.rel, raced.Host, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: raced.Account, App: "other", Intent: "create other"})
			x.world.ResetReads() // the fixture's own reads and write are not the pass's
			x.s.wit.Reset()
		}
		off := measureMigration(t, sp, false, nil, race)
		on := measureMigration(t, sp, true, nil, race)
		if off.walk != 40 || on.walk != 3 || !maps.Equal(on.walkHosts, want) {
			t.Fatalf("selection walk slot GETs: today %d, filtered %d of %v; want 40 and 3 of %v", off.walk, on.walk, slices.Sorted(maps.Keys(on.walkHosts)), slices.Sorted(maps.Keys(want)))
		}
		if on.locked != off.locked || on.locked == 0 {
			t.Fatalf("locked slot GETs: filtered %d, today %d; want today's, and some", on.locked, off.locked)
		}
		if !maps.Equal(on.lockedHosts, want) || !maps.Equal(off.lockedHosts, want) {
			t.Fatalf("locked slot reads: filtered %v, today %v; want each candidate's, %v",
				slices.Sorted(maps.Keys(on.lockedHosts)), slices.Sorted(maps.Keys(off.lockedHosts)), slices.Sorted(maps.Keys(want)))
		}
		if on.out.attempted != 2 || on.out.committed() != 2 {
			t.Fatalf("attempted %d, committed %d (%v); want the two candidates the race left", on.out.attempted, on.out.committed(), on.out.rows)
		}
		if _, ok := on.out.store[raced.Key()]; ok {
			t.Fatalf("the raced candidate's record changed: %s", on.out.store[raced.Key()])
		}
		off.out.ref = func() []string { return ref }
		if err := off.out.Equal(on.out); err != nil {
			t.Fatal(err)
		}
	})
}

// migrationDiffOptions weights the Spec for the migration pass: many
// pre-lifetime and marked records among retired, re-created and migrated
// lifetimes (a re-created host's record at an older incarnation, records
// already at an incarnation under their slot), duplicate hosts and
// undecodable bodies.
func migrationDiffOptions() judgediff.Options {
	o := judgediff.DefaultOptions()
	o.PreLifetime, o.Migrating, o.Retired, o.Recreated = 0.2, 0.08, 0.1, 0.1
	o.Journal, o.ReplicaPending, o.RouteRow, o.Snapshot, o.Release, o.OrphanRun, o.OrphanGrant = 0, 0, 0, 0, 0, 0, 0
	return o
}

// The migration idle walk filtered against the filter forced off (spec §4),
// with slot failures only on records the filter skips.
func TestMigrationJudgeSelectionDifferential(t *testing.T) {
	var mu sync.Mutex
	filtered, failed, committed, adopted := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	t.Cleanup(func() {
		n := len(judgediff.Seeds(t))
		t.Logf("%d of %d seeds filtered, %d failed a skipped slot, %d committed a migration, %d adopted a marker", len(filtered), n, len(failed), len(committed), len(adopted))
		if n <= 1 {
			return
		}
		if len(filtered) < n/2 || len(failed) < n/2 || len(committed) < n/2 || len(adopted) == 0 {
			t.Errorf("the seeds exercise too little: %d filtered, %d failed, %d committed, %d adopted of %d", len(filtered), len(failed), len(committed), len(adopted), n)
		}
	})
	judgediff.Run(t, "migration", migrationDiffOptions(), func(t *testing.T, sp judgediff.Spec, on bool) (judgediff.Outcome, provision.Coverage) {
		out := newMigrationWorld(t, sp).pass(t, nil)
		if !on {
			out.ref = func() []string { return migrationReference(t, sp) }
		}
		if on && sp.FailSlots != nil {
			mu.Lock()
			if out.cov.Filtered() {
				filtered[sp.Seed] = true
			}
			if len(sp.FailSlots) > 0 {
				failed[sp.Seed] = true
			}
			if out.committed() > 0 {
				committed[sp.Seed] = true
			}
			for _, r := range sp.Records {
				if r.Migrating && slices.Contains(out.candidates, r.Key()) {
					adopted[sp.Seed] = true
				}
			}
			mu.Unlock()
		}
		return out, out.cov
	})
}
