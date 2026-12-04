package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/provision/judgediff"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// The run sweep judges only the records with an ActiveRun or Interactive
// marker between housekeeping passes (S3 polling part 4, Task 5, spec
// §3.2). There the app set and completeness are not consulted (the orphan
// phase returns first), and only those two markers are acted on. A
// housekeeping pass judges every record, as today, and its orphan gate
// asks Coverage.Certifies.

// runSweepStore is the bucket-shaped counting DirStore with the listings of
// runs/ and interactive/ prefixes noted: the orphan run and grant scans.
type runSweepStore struct {
	*bucketShapedDirStore
	mu    sync.Mutex
	lists []string
}

func (s *runSweepStore) note(op, prefix string) {
	if strings.Contains(prefix, "/runs/") || strings.Contains(prefix, "/interactive/") {
		s.mu.Lock()
		s.lists = append(s.lists, op+" "+prefix)
		s.mu.Unlock()
	}
}

func (s *runSweepStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.note("ListDirs", prefix)
	return s.bucketShapedDirStore.ListDirs(ctx, prefix)
}

func (s *runSweepStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	s.note("ListMod", prefix)
	return s.DirStore.ListMod(ctx, prefix)
}

func (s *runSweepStore) takeLists() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Sorted(slices.Values(s.lists))
	s.lists = nil
	return out
}

// runSweepThisBoot stands for the sweeping console's own boot id in a
// fixture body, so two worlds (two consoles, two boot ids) write the same
// Spec the same way.
const runSweepThisBoot = "<this boot>"

// runSweepID is a valid id of the given kind derived from seed.
func runSweepID(kind, seed string) string {
	sum := sha256.Sum256([]byte(kind + "|" + seed))
	mint := runs.NewID
	if kind == "tty" {
		mint = interactive.NewID
	}
	id, err := mint(bytes.NewReader(sum[:16]))
	if err != nil {
		panic(err)
	}
	return id
}

// runSweepVariant picks one of n shapes for key, deterministically.
func runSweepVariant(key string, n int) int {
	sum := sha256.Sum256([]byte("variant|" + key))
	return int(sum[0]) % n
}

var (
	runSweepOld   = 30 * time.Hour // past runs.KeepFor
	runSweepYoung = time.Hour      // within it
)

// writeRunSweepObjects writes what the run sweep acts on beyond the Spec's
// records (judgediff.Materialize does not write runs or grants): each valid
// marker record's run or session in one of the shapes the sweep treats
// differently, the run's request.json (and result.json when it has one),
// the session's grant, and sp's orphan runs (old, young, or a stray with no
// request) and orphan grants (old or young). put writes a key; age stamps
// a key's modification time at sp.Now minus d. boot is the sweeping
// console's boot id, as runSweepThisBoot stands for it.
func writeRunSweepObjects(t testing.TB, sp judgediff.Spec, put func(key string, body []byte), age func(key string, d time.Duration), boot string) {
	t.Helper()
	now := sp.Now
	js := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	request := func(acct, app, host, id string, at time.Time) {
		key := runs.RequestKey(acct, app, id)
		put(key, js(runs.Request{Schema: 1, ID: id, Account: acct, App: app, Host: host, Argv: []string{"true"}, TimeoutS: 60, By: "alice@keymail.dev", RequestedAt: at}))
		age(key, now.Sub(at))
	}
	result := func(acct, app, id string, ended time.Time) {
		key := runs.ResultKey(acct, app, id)
		put(key, js(runs.Result{Exit: 0, LastSeq: 0, Ended: ended}))
		age(key, now.Sub(ended))
	}
	for _, r := range sp.Records {
		if r.Body != judgediff.BodyValid || !(r.ActiveRun || r.Interactive) {
			continue
		}
		rec := r.Record(now)
		key := r.Key()
		if r.ActiveRun {
			id := runSweepID("run", key)
			run := &provision.RunState{ID: id, By: "alice@keymail.dev"}
			switch runSweepVariant("run|"+key, 8) {
			case 0: // queued past its pickup deadline: expired
				run.State, run.Deadline = provision.RunQueued, now.Add(-time.Minute)
			case 1: // queued within it: left
				run.State, run.Deadline = provision.RunQueued, now.Add(time.Minute)
			case 2: // picked, an hour past its deadline: lost
				run.State, run.Box, run.BootID, run.Deadline = provision.RunPicked, "box-1", "boot-1", now.Add(-2*time.Hour)
			case 3: // cancelling, an hour past its deadline: lost
				run.State, run.Box, run.BootID, run.Deadline = provision.RunCancel, "box-1", "boot-1", now.Add(-2*time.Hour)
			case 4: // done a day and more ago: cleared on housekeeping
				run.State, run.Deadline = provision.RunDone, now.Add(-runSweepOld)
				result(r.Account, r.App, id, now.Add(-runSweepOld))
			case 5: // done an hour ago: its row on housekeeping, kept
				run.State, run.Deadline = provision.RunDone, now.Add(-runSweepYoung)
				result(r.Account, r.App, id, now.Add(-runSweepYoung))
			case 6: // expired with no result: its result and row on housekeeping
				run.State, run.Deadline = provision.RunExpired, now.Add(-runSweepOld)
			case 7: // picked within its deadline: left
				run.State, run.Box, run.BootID, run.Deadline = provision.RunPicked, "box-1", "boot-1", now.Add(time.Hour)
			}
			rec.ActiveRun = run
			request(r.Account, r.App, r.Host, id, now.Add(-2*time.Hour))
		}
		if r.Interactive {
			id := runSweepID("tty", key)
			m := &provision.InteractiveState{ID: id, By: "alice@keymail.dev", Console: boot, PickupBy: now.Add(time.Minute)}
			switch runSweepVariant("tty|"+key, 3) {
			case 0: // another console's session: dead
				m.Console = "boot-other"
			case 1: // this console's, within its pickup window: left
			case 2: // this console's, past its pickup window, not held: dead
				m.PickupBy = now.Add(-time.Minute)
			}
			rec.Interactive = m
			gk := interactive.GrantKey(r.Account, r.App, id)
			put(gk, []byte(`{"grant":"fixture"}`))
			age(gk, runSweepYoung)
		}
		put(key, js(rec))
	}
	for i, o := range sp.OrphanRuns {
		id := runSweepID("run", fmt.Sprintf("orphan|%s|%s|%s", o.Account, o.App, o.ID))
		switch i % 3 {
		case 0:
			request(o.Account, o.App, "gone.example.com", id, now.Add(-runSweepOld))
		case 1:
			request(o.Account, o.App, "gone.example.com", id, now.Add(-runSweepYoung))
		case 2: // a stray: a result with no request, a day old
			result(o.Account, o.App, id, now.Add(-runSweepOld))
		}
	}
	for i, o := range sp.OrphanGrants {
		gk := interactive.GrantKey(o.Account, o.App, runSweepID("tty", fmt.Sprintf("orphan|%s|%s|%s", o.Account, o.App, o.ID)))
		put(gk, []byte(`{"grant":"orphan"}`))
		if i%2 == 0 {
			age(gk, runSweepOld)
		} else {
			age(gk, runSweepYoung)
		}
	}
}

// rawPut writes body at key under root as a file, replacing whatever is
// there: a fixture's objects, written without the store's fsyncs and
// change-index bumps (a record view built after reads them all), as the
// host tests' judgediff backend does.
func rawPut(root, key string, body []byte) error {
	p := filepath.Join(root, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, body, 0o644)
}

// runSweepWorld is one materialized Spec on a claims-off console with
// lifetimes on (so a pass carries the console's judge), every Spec account
// in the console, and the record view armed when the Spec says so.
type runSweepWorld struct {
	sp    judgediff.Spec
	world *judgediff.World
	s     *runSweepStore
	root  string
	fx    *consoleFixture
}

func newRunSweepWorld(t *testing.T, sp judgediff.Spec) *runSweepWorld {
	t.Helper()
	// Building the world logs (the console's start, the cutover); only the
	// pass's own lines are compared, so they go nowhere.
	out := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(out)

	clock := useLifetimesClock(t)
	// A write to a record a migration has marked waits out the migration
	// (provision's migrationWait), as today; a short wait keeps the seeds
	// quick and changes no outcome.
	t.Cleanup(provision.SetRecordMigrationWaitForTest(20*time.Millisecond, 5*time.Millisecond))
	root := t.TempDir()
	d := release.NewDirStore(root)
	d.EnableChangeIndex()
	s := &runSweepStore{bucketShapedDirStore: newBucketShapedDirStore(d)}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Releases: s})
	put := func(key string, body []byte) {
		t.Helper()
		if err := rawPut(root, key, body); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	b := judgediff.Backend{
		Put:        func(key string, body []byte) error { return rawPut(root, key, body) },
		SetGetHook: func(h func(string) error) { d.GetHook = h },
	}
	world := judgediff.Materialize(t, sp, b, nil)
	age := func(key string, by time.Duration) {
		t.Helper()
		at := sp.Now.Add(-by)
		if err := os.Chtimes(filepath.Join(root, filepath.FromSlash(key)), at, at); err != nil {
			t.Fatal(err)
		}
	}
	writeRunSweepObjects(t, sp, put, age, fx.srv.bootID)
	for _, a := range sp.Accounts {
		if err := fx.st.CreateAccount(a.ID, a.Sqid, "judgediff", "paul@keymail.dev", sp.Now); err != nil {
			t.Fatal(err)
		}
	}
	turnLifetimesOn(t, fx.srv, clock)
	if sp.RecordViewArmed {
		fx.srv.SetRecordView(provision.NewRecordView(s, release.NewChangeWatch(s)))
	}
	s.takeLists()
	return &runSweepWorld{sp: sp, world: world, s: s, root: root, fx: fx}
}

// runSweepOutcome is one pass: what its walk returned, and everything it
// did, as a delta from the store, the audit table and the server's state
// before it.
type runSweepOutcome struct {
	sp           judgediff.Spec
	housekeeping bool
	boot         string

	recs     []provision.Record
	complete bool
	cov      provision.Coverage
	walkErr  error

	store          map[string]string // key -> body after the pass ("<deleted>" when gone), for keys the pass changed
	events         []string          // the audit rows it wrote (actor included), sorted
	lists          []string          // its runs/ and interactive/ listings, sorted
	lastOrphanFull time.Time
	lastGrantScan  map[[2]string]time.Time
	jobState       JobState
	jobErr         string
	pending        int // sessions the hub holds for a later pass

	ref func() runSweepRef // the off run's reference, in the differential
}

func (o runSweepOutcome) PassFacts() judgediff.PassFacts {
	return judgediff.PassFacts{Housekeeping: o.housekeeping}
}

// snapshot is every object under the world's root (storeTree).
func (x *runSweepWorld) snapshot(t *testing.T) map[string]string {
	t.Helper()
	return storeTree(t, x.root)
}

func (x *runSweepWorld) auditMax(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := x.fx.st.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM audit`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// wallTime matches an RFC 3339 time in a body. A time the pass stamped from
// the wall clock (time.Now, not the pass's now: endUnpicked's result, the
// audit rows) falls inside the pass's own wall interval and is normalized
// away; any other time, a stamp hours off included, is compared as
// written (Astra R1).
var wallTime = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)

func normalizeWall(s string, from, to time.Time) string {
	return wallTime.ReplaceAllStringFunc(s, func(m string) string {
		if at, err := time.Parse(time.RFC3339Nano, m); err == nil && !at.Before(from) && !at.After(to) {
			return "<wall>"
		}
		return m
	})
}

// normalize is s with wall-clock times (normalizeWall) and this console's
// boot id (runSweepThisBoot) normalized away: two worlds differ in both.
func (x *runSweepWorld) normalize(s string, from, to time.Time) string {
	return normalizeWall(strings.ReplaceAll(s, x.fx.srv.bootID, runSweepThisBoot), from, to)
}

// pass runs one run sweep pass as StartRunSweep does (one admitted unit,
// one job run) at sp.Now, and returns its outcome.
func (x *runSweepWorld) pass(t *testing.T, housekeeping bool) runSweepOutcome {
	t.Helper()
	out := runSweepOutcome{sp: x.sp, housekeeping: housekeeping, boot: x.fx.srv.bootID}
	before := x.snapshot(t)
	auditFrom := x.auditMax(t)
	walked := false
	runSweepWalked = func(recs []provision.Record, complete bool, cov provision.Coverage, err error) {
		walked = true
		out.recs, out.complete, out.cov, out.walkErr = recs, complete, cov, err
	}
	defer func() { runSweepWalked = nil }()
	// RFC 3339 in a body is at second precision at worst: widen by one.
	wall := time.Now().Add(-time.Second)
	srv := x.fx.srv
	if !srv.lifetimesIteration(context.Background(), "run sweep", true, false, func(ctx context.Context) {
		_ = srv.jobs.Run(ctx, "StartRunSweep", func(ctx context.Context) error {
			srv.runSweepPass(ctx, x.sp.Now, housekeeping)
			return nil
		})
	}) {
		t.Fatal("fixture: the run sweep was not admitted")
	}
	if !walked {
		t.Fatal("fixture: the pass did not walk the records")
	}
	wallEnd := time.Now().Add(time.Second)
	after := x.snapshot(t)
	out.store = map[string]string{}
	for k, v := range after {
		if before[k] != v {
			out.store[k] = x.normalize(v, wall, wallEnd)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			out.store[k] = "<deleted>"
		}
	}
	rows, err := x.fx.st.db.Query(`SELECT account_id, app, address, action, target_type, target, message, detail FROM audit WHERE id > ?`, auditFrom)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var acct int64
		var app, address, action, tt, target, msg, detail string
		if err := rows.Scan(&acct, &app, &address, &action, &tt, &target, &msg, &detail); err != nil {
			t.Fatal(err)
		}
		out.events = append(out.events, x.normalize(fmt.Sprintf("%d %s %s %s %s %s %q %s", acct, app, address, action, tt, target, msg, detail), wall, wallEnd))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out.events)
	out.lists = x.s.takeLists()
	out.lastOrphanFull = srv.lastOrphanFull
	out.lastGrantScan = maps.Clone(srv.lastGrantScan)
	for _, j := range srv.jobs.Snapshot() {
		if j.Name == "StartRunSweep" {
			out.jobState, out.jobErr = j.State, j.Err
		}
	}
	h := srv.interactive
	h.mu.Lock()
	out.pending = len(h.endPending)
	h.mu.Unlock()
	// A record that names this console's boot reads the same in every
	// world.
	for i, r := range out.recs {
		if r.Interactive != nil && r.Interactive.Console == x.fx.srv.bootID {
			m := *r.Interactive
			m.Console = runSweepThisBoot
			out.recs[i].Interactive = &m
		}
	}
	return out
}

// runSweepRef is a full tolerant judged walk of a fresh copy of the Spec
// (with the same failures), made apart from both runs: the records the
// slots vouch for and the keys whose observation failed. A run that judged
// any subset of the keys walks exactly the reference's records at those
// keys, and is complete exactly when none of them failed.
type runSweepRef struct {
	recs   []provision.Record
	failed map[string]bool
}

var runSweepRefLine = regexp.MustCompile(`^provision: skipping record (\S+): unreadable: `)

func runSweepReference(t *testing.T, sp judgediff.Spec) runSweepRef {
	t.Helper()
	root := t.TempDir()
	d := release.NewDirStore(root)
	s := newBucketShapedDirStore(d)
	ctx := context.Background()
	b := judgediff.Backend{
		Put:        func(key string, body []byte) error { return rawPut(root, key, body) },
		SetGetHook: func(h func(string) error) { d.GetHook = h },
	}
	judgediff.Materialize(t, sp, b, nil)
	put := func(key string, body []byte) {
		if err := rawPut(root, key, body); err != nil {
			t.Fatal(err)
		}
	}
	writeRunSweepObjects(t, sp, put, func(string, time.Duration) {}, runSweepThisBoot)
	logs := judgediff.CaptureLogs(t)
	recs, _, _, cov, err := provision.ListAllRecordsSelected(ctx, s, provision.NewLifetimeJudge(), false, nil, nil)
	lines := logs.Lines()
	if err != nil || cov.Filtered() {
		t.Fatalf("seed %d: reference walk: %v %+v", sp.Seed, err, cov)
	}
	ref := runSweepRef{recs: recs, failed: map[string]bool{}}
	for _, l := range lines {
		if m := runSweepRefLine.FindStringSubmatch(l); m != nil {
			ref.failed[m[1]] = true
		}
	}
	return ref
}

// at is the reference restricted to the keys cov judged.
func (r runSweepRef) at(cov provision.Coverage) (recs []provision.Record, complete bool) {
	for _, rec := range r.recs {
		if !cov.Skipped[provision.RecordKey(rec.Account, rec.App, rec.Host)] {
			recs = append(recs, rec)
		}
	}
	complete = true
	for k := range r.failed {
		if !cov.Skipped[k] {
			complete = false
		}
	}
	return recs, complete
}

// Equal is the outcome rule. The selection is checked against the Spec: a
// housekeeping pass skips nothing; any other pass skips exactly the valid
// bodies with neither marker. Each run's walk is the independent
// reference's at the keys it judged (whole records, and completeness).
// Every action (the store's changes, whole bodies, and the audit rows: the
// expiries, lost runs, terminal runs, marker clears, orphan run and grant
// deletions), the orphan and grant listings, lastOrphanFull,
// lastGrantScan, the hub's pending ends and the job's status are the
// filter-off run's exactly. Log lines are DiffLogs' (runSweepAllowedLogs).
func (off runSweepOutcome) Equal(o judgediff.Outcome) error {
	on := o.(runSweepOutcome)
	if off.ref == nil {
		return errors.New("the full run carries no reference")
	}
	if off.walkErr != nil || on.walkErr != nil {
		return fmt.Errorf("walk errors: off %v, on %v", off.walkErr, on.walkErr)
	}
	if off.cov.Filtered() {
		return fmt.Errorf("the full run filtered: %+v", off.cov)
	}
	for _, r := range on.sp.Records {
		skippable := !on.housekeeping && r.Body == judgediff.BodyValid && !r.ActiveRun && !r.Interactive
		switch skipped := on.cov.Skipped[r.Key()]; {
		case skipped && !skippable:
			return fmt.Errorf("the filtered run skipped %s (body %d, run %v, interactive %v, housekeeping %v)", r.Key(), r.Body, r.ActiveRun, r.Interactive, on.housekeeping)
		case !skipped && skippable && provision.ValidHostShape(r.Host):
			// (A body at a host of bad shape does not decode at its path,
			// so it is judged, as every undecodable body is.)
			return fmt.Errorf("the filtered run judged %s, a valid body with no marker, on a pass between housekeeping", r.Key())
		}
	}
	ref := off.ref()
	for _, run := range []struct {
		name string
		out  runSweepOutcome
	}{{"full", off}, {"filtered", on}} {
		recs, complete := ref.at(run.out.cov)
		if !reflect.DeepEqual(recs, run.out.recs) {
			return fmt.Errorf("the %s run walked %d records, the reference predicts %d:\n got %+v\nwant %+v", run.name, len(run.out.recs), len(recs), run.out.recs, recs)
		}
		if complete != run.out.complete {
			return fmt.Errorf("the %s run's walk complete %v, the reference predicts %v", run.name, run.out.complete, complete)
		}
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
	if !slices.Equal(off.events, on.events) {
		return fmt.Errorf("audit rows differ:\n off %q\n  on %q", off.events, on.events)
	}
	if !slices.Equal(off.lists, on.lists) {
		return fmt.Errorf("orphan listings differ: off %q, on %q", off.lists, on.lists)
	}
	if !off.lastOrphanFull.Equal(on.lastOrphanFull) {
		return fmt.Errorf("lastOrphanFull: off %v, on %v", off.lastOrphanFull, on.lastOrphanFull)
	}
	if !reflect.DeepEqual(off.lastGrantScan, on.lastGrantScan) {
		return fmt.Errorf("lastGrantScan: off %v, on %v", off.lastGrantScan, on.lastGrantScan)
	}
	if off.jobState != on.jobState || off.jobErr != on.jobErr {
		return fmt.Errorf("job status: off %v %q, on %v %q", off.jobState, off.jobErr, on.jobState, on.jobErr)
	}
	if off.pending != on.pending {
		return fmt.Errorf("pending ends: off %d, on %d", off.pending, on.pending)
	}
	return nil
}

// runSweepAllowedLogs is the run sweep's G2 allowlist: the walk's
// per-record unreadable line for a key the filtered walk skips, and the
// pass's "some records could not be read" warning, which may go only on a
// pass that is not housekeeping (a housekeeping pass judges every record)
// and only when a skipped record's slot failed.
var runSweepAllowedLogs = []judgediff.Allowed{{
	Pattern:   regexp.MustCompile(`^provision: skipping record \S+: unreadable: `),
	PerRecord: true,
	Why:       "G2: a skipped record's slot is not read, so its unreadable observation is not logged",
}, {
	Pattern:             regexp.MustCompile(`^console: run sweep: some records could not be read; `),
	NeedsSkippedFailure: true,
	When:                func(f judgediff.PassFacts) bool { return !f.Housekeeping },
	Why:                 "G2: the run sweep's non-housekeeping warning arises only from reading a record it no longer reads",
}}

func init() { judgediff.Allowances.Register("run-sweep", runSweepAllowedLogs) }

// runSweepSpec is one account (in the console) with n records, five to an
// app, at h<i>.example.com, each with a live slot; the records at runAt
// carry a run and those at ixAt a session.
func runSweepSpec(n int, runAt, ixAt []int) judgediff.Spec {
	sp := judgediff.Spec{Seed: 1, Now: judgediff.FixedNow, Accounts: []judgediff.Account{{ID: 2, Sqid: domains.Sqid(2)}}}
	for i := range n {
		r := judgediff.RecordSpec{Account: sp.Accounts[0].Sqid, App: fmt.Sprintf("app%d", i/5), Host: fmt.Sprintf("h%d.example.com", i),
			Region: "region-a", Channel: "edge", Incarnation: 1, ActiveRun: slices.Contains(runAt, i), Interactive: slices.Contains(ixAt, i)}
		sp.Records = append(sp.Records, r)
		sp.Slots = append(sp.Slots, judgediff.SlotSpec{Host: r.Host, Account: r.Account, App: r.App, Incarnation: 1, State: provision.SlotLive})
	}
	return sp
}

// runRunSweep runs sp's pass twice from fresh worlds, the filter forced
// off then on; the off outcome carries the reference.
func runRunSweep(t *testing.T, sp judgediff.Spec, housekeeping bool) (off, on runSweepOutcome) {
	t.Helper()
	func() {
		defer provision.ForceJudgeAllForTest(true)()
		off = newRunSweepWorld(t, sp).pass(t, housekeeping)
	}()
	off.ref = func() runSweepRef { return runSweepReference(t, sp) }
	on = newRunSweepWorld(t, sp).pass(t, housekeeping)
	return off, on
}

var (
	runSweepRuns = []int{4, 17, 33}
	runSweepIxs  = []int{9, 26}
)

// warmSlotGETs runs a pass cold (building the record view), then warm with
// the request counter reset right before it, and returns the warm pass's
// slot GETs, the hosts they read, and its outcome.
func warmSlotGETs(t *testing.T, x *runSweepWorld, housekeeping bool) (int, map[string]bool, runSweepOutcome) {
	t.Helper()
	x.pass(t, housekeeping)
	x.world.ResetReads()
	x.s.wit.Reset()
	out := x.pass(t, housekeeping)
	return x.s.wit.Counts()["GetObject slots"], x.world.SlotReads(), out
}

// noopMarkers is runSweepSpec(40, ...) with every run and session in a
// shape the sweep leaves alone, so a cold pass changes nothing and the warm
// pass reads what the cold one did.
func noopMarkersSpec() judgediff.Spec {
	sp := runSweepSpec(40, runSweepRuns, runSweepIxs)
	sp.RecordViewArmed = true
	return sp
}

// Forty records, three with a run and two with a session: a warm pass
// that is not housekeeping makes exactly five slot GETs, those records'.
// Its actions are today's: the same pass with the filter off, and with
// runs and sessions the sweep acts on, does the same.
func TestRunSweepNonHousekeepingJudgesOnlyMarkers(t *testing.T) {
	sp := noopMarkersSpec()
	x := newRunSweepWorld(t, sp)
	quietRunSweep(t, x, sp)
	n, hosts, out := warmSlotGETs(t, x, false)
	want := map[string]bool{}
	for _, i := range append(slices.Clone(runSweepRuns), runSweepIxs...) {
		want[sp.Records[i].Host] = true
	}
	if n != 5 || !maps.Equal(hosts, want) {
		t.Fatalf("warm slot GETs %d of %v, want 5 of %v", n, slices.Sorted(maps.Keys(hosts)), slices.Sorted(maps.Keys(want)))
	}
	if out.cov.Listed != 40 || out.cov.Judged != 5 || !out.cov.Filtered() {
		t.Fatalf("coverage %+v, want 5 of 40 judged", out.cov)
	}

	// Actions as today, over every shape of run and session.
	sp = runSweepSpec(40, []int{1, 4, 7, 12, 17, 21, 28, 33, 36, 39}, []int{2, 9, 15, 26, 31})
	off, on := runRunSweep(t, sp, false)
	if len(on.cov.Skipped) != 25 {
		t.Fatalf("the filtered pass skipped %d records, want 25", len(on.cov.Skipped))
	}
	if len(off.store) == 0 {
		t.Fatal("fixture: the pass acted on nothing")
	}
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
}

// quietRunSweep rewrites x's marker records into shapes no pass acts
// on: queued with time to go, a session of this console in its window.
func quietRunSweep(t *testing.T, x *runSweepWorld, sp judgediff.Spec) {
	t.Helper()
	for _, r := range sp.Records {
		if !r.ActiveRun && !r.Interactive {
			continue
		}
		rec := r.Record(sp.Now)
		if r.ActiveRun {
			rec.ActiveRun = &provision.RunState{ID: runSweepID("run", r.Key()), State: provision.RunQueued, Deadline: sp.Now.Add(time.Hour)}
		}
		if r.Interactive {
			rec.Interactive = &provision.InteractiveState{ID: runSweepID("tty", r.Key()), Console: x.fx.srv.bootID, PickupBy: sp.Now.Add(time.Hour)}
		}
		body, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := rawPut(x.root, r.Key(), body); err != nil {
			t.Fatal(err)
		}
	}
}

// The same fixture on a housekeeping pass: every record judged, forty slot
// GETs, as today.
func TestRunSweepHousekeepingJudgesEverything(t *testing.T) {
	sp := noopMarkersSpec()
	x := newRunSweepWorld(t, sp)
	quietRunSweep(t, x, sp)
	n, hosts, out := warmSlotGETs(t, x, true)
	if n != 40 || len(hosts) != 40 {
		t.Fatalf("warm housekeeping slot GETs %d of %d hosts, want 40", n, len(hosts))
	}
	if out.cov.Filtered() || out.cov.Judged != 40 {
		t.Fatalf("housekeeping coverage %+v, want every record judged", out.cov)
	}
}

// orphanSpec is runSweepSpec(n, nil, nil) with an old orphan run, an old
// orphan grant, and their young siblings in app0.
func orphanSpec(n int) judgediff.Spec {
	sp := runSweepSpec(n, nil, nil)
	a := sp.Accounts[0].Sqid
	sp.OrphanRuns = []judgediff.Orphan{{Account: a, App: "app0", ID: "old"}, {Account: a, App: "app0", ID: "young"}, {Account: a, App: "app0", ID: "stray"}}
	sp.OrphanGrants = []judgediff.Orphan{{Account: a, App: "app0", ID: "old"}, {Account: a, App: "app0", ID: "young"}}
	return sp
}

// deletedUnder is the keys under prefix a pass deleted.
func deletedUnder(out runSweepOutcome, part string) []string {
	var keys []string
	for k, v := range out.store {
		if v == "<deleted>" && strings.Contains(k, part) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// The orphan gate asks Coverage.Certifies: a housekeeping pass whose
// coverage does not certify (forced here; a housekeeping pass never
// filters) deletes no orphan run or grant, though its walk was complete.
// The same pass with a coverage that certifies deletes them.
func TestRunSweepOrphanGateUsesCoverage(t *testing.T) {
	sp := orphanSpec(5)
	full := newRunSweepWorld(t, sp).pass(t, true)
	if !full.complete || len(deletedUnder(full, "/runs/")) == 0 || len(deletedUnder(full, "/interactive/")) == 0 {
		t.Fatalf("fixture: a certifying housekeeping pass deleted runs %v and grants %v (complete %v)",
			deletedUnder(full, "/runs/"), deletedUnder(full, "/interactive/"), full.complete)
	}
	var forced runSweepOutcome
	func() {
		defer provision.ForceFilteredForTest(true)()
		forced = newRunSweepWorld(t, sp).pass(t, true)
	}()
	if !forced.complete || forced.cov.Certifies(forced.complete) {
		t.Fatalf("fixture: the forced pass's walk complete %v, coverage %+v", forced.complete, forced.cov)
	}
	if d := append(deletedUnder(forced, "/runs/"), deletedUnder(forced, "/interactive/")...); len(d) != 0 {
		t.Fatalf("a housekeeping pass whose coverage does not certify deleted %v", d)
	}
	if len(forced.lists) != 0 || forced.lastGrantScan != nil && len(forced.lastGrantScan) != 0 {
		t.Fatalf("the orphan phase ran under an uncertified coverage: listed %v, scanned %v", forced.lists, forced.lastGrantScan)
	}
}

// A marker-free app (no record of it carries a run or a session) with
// orphan runs and grants, old and young (spec §4, codex 2): passes between
// housekeeping judge none of its records and delete nothing, as today; a
// housekeeping pass judges them all and deletes the old orphans exactly as
// today, keeping the young ones.
func TestRunSweepMarkerFreeAppOrphans(t *testing.T) {
	sp := orphanSpec(10)
	sp.Records[7].ActiveRun = true // another app's run: the pass has something to judge
	for _, housekeeping := range []bool{false, true} {
		off, on := runRunSweep(t, sp, housekeeping)
		if err := off.Equal(on); err != nil {
			t.Fatalf("housekeeping %v: %v", housekeeping, err)
		}
		runsGone, grantsGone := deletedUnder(on, "/app0/runs/"), deletedUnder(on, "/app0/interactive/")
		if !housekeeping {
			if len(runsGone)+len(grantsGone) != 0 || on.cov.Judged != 1 {
				t.Fatalf("a pass between housekeeping deleted %v %v, judging %d", runsGone, grantsGone, on.cov.Judged)
			}
			continue
		}
		a := sp.Accounts[0].Sqid
		oldRun := runSweepID("run", "orphan|"+a+"|app0|old")
		stray := runSweepID("run", "orphan|"+a+"|app0|stray")
		youngRun := runSweepID("run", "orphan|"+a+"|app0|young")
		oldGrant := interactive.GrantKey(a, "app0", runSweepID("tty", "orphan|"+a+"|app0|old"))
		youngGrant := interactive.GrantKey(a, "app0", runSweepID("tty", "orphan|"+a+"|app0|young"))
		if !slices.Contains(runsGone, runs.RequestKey(a, "app0", oldRun)) || !slices.Contains(runsGone, runs.ResultKey(a, "app0", stray)) {
			t.Fatalf("housekeeping deleted runs %v; want the old orphan %s and the stray %s", runsGone, oldRun, stray)
		}
		if slices.ContainsFunc(runsGone, func(k string) bool { return strings.Contains(k, youngRun) }) {
			t.Fatalf("housekeeping deleted the young orphan run: %v", runsGone)
		}
		if !slices.Equal(grantsGone, []string{oldGrant}) || on.store[youngGrant] != "" {
			t.Fatalf("housekeeping deleted grants %v; want only %s", grantsGone, oldGrant)
		}
	}
}

// Marker-free apps with stale lifetimes (Astra R1, controller): app0 mixes
// live records with stale ones (a retired slot, a re-created host), app1
// has only stale ones (retired, re-created, another owner's slot); both
// have orphan runs and grants, old and young. Today's judged walk drops
// the stale records, so app0 is in the housekeeping app set and app1 is
// not: app0's old orphans go and its young ones stay; app1's runs/ and
// interactive/ are never listed and nothing of it is deleted. Between
// housekeeping passes nothing is judged, listed or deleted. The filtered
// pass does exactly what the filter-off pass does, and both match these
// expectations.
func TestRunSweepMarkerFreeAppOrphansStaleLifetimes(t *testing.T) {
	sp := orphanSpec(10)
	a := sp.Accounts[0].Sqid
	for _, o := range slices.Clone(sp.OrphanRuns) {
		sp.OrphanRuns = append(sp.OrphanRuns, judgediff.Orphan{Account: a, App: "app1", ID: o.ID})
	}
	for _, o := range slices.Clone(sp.OrphanGrants) {
		sp.OrphanGrants = append(sp.OrphanGrants, judgediff.Orphan{Account: a, App: "app1", ID: o.ID})
	}
	stale := map[int]func(*judgediff.SlotSpec){
		1: func(s *judgediff.SlotSpec) { s.State = provision.SlotRetired }, // app0
		3: func(s *judgediff.SlotSpec) { s.Incarnation = 2 },               // app0: re-created
		5: func(s *judgediff.SlotSpec) { s.State = provision.SlotRetired }, // app1, h5-h9
		6: func(s *judgediff.SlotSpec) { s.Incarnation = 2 },
		7: func(s *judgediff.SlotSpec) { s.App = "other" },
		8: func(s *judgediff.SlotSpec) { s.State = provision.SlotRetired },
		9: func(s *judgediff.SlotSpec) { s.Incarnation = 3 },
	}
	for i, f := range stale {
		f(&sp.Slots[i])
	}
	live := []string{"h0.example.com", "h2.example.com", "h4.example.com"}

	orphanKeys := func(app string) (oldRun, stray, youngRun, oldGrant, youngGrant string) {
		id := func(kind, which string) string { return runSweepID(kind, "orphan|"+a+"|"+app+"|"+which) }
		return runs.RequestKey(a, app, id("run", "old")), runs.ResultKey(a, app, id("run", "stray")),
			runs.RequestKey(a, app, id("run", "young")),
			interactive.GrantKey(a, app, id("tty", "old")), interactive.GrantKey(a, app, id("tty", "young"))
	}
	for _, housekeeping := range []bool{false, true} {
		off, on := runRunSweep(t, sp, housekeeping)
		if err := off.Equal(on); err != nil {
			t.Fatalf("housekeeping %v: %v", housekeeping, err)
		}
		for _, run := range []struct {
			name string
			out  runSweepOutcome
		}{{"full", off}, {"filtered", on}} {
			out := run.out
			var hosts []string
			for _, r := range out.recs {
				hosts = append(hosts, r.Host)
			}
			slices.Sort(hosts)
			wantHosts := live
			if !housekeeping {
				wantHosts = nil // no record carries a marker: nothing judged
				if run.name == "full" {
					wantHosts = live // the filter-off run judges every record
				}
			}
			if !slices.Equal(hosts, wantHosts) {
				t.Fatalf("housekeeping %v, %s run: walked %v, want %v", housekeeping, run.name, hosts, wantHosts)
			}
			gone := append(deletedUnder(out, "/runs/"), deletedUnder(out, "/interactive/")...)
			if !housekeeping {
				if len(gone) != 0 || len(out.lists) != 0 || len(out.lastGrantScan) != 0 {
					t.Fatalf("%s pass between housekeeping: deleted %v, listed %v, scanned %v", run.name, gone, out.lists, out.lastGrantScan)
				}
				continue
			}
			oldRun, stray, youngRun, oldGrant, youngGrant := orphanKeys("app0")
			slices.Sort(gone)
			want := []string{oldRun, stray, oldGrant}
			// DeleteRun removes every object of the old orphan, the run-end
			// row's audited marker and lost result included; only what
			// was there before the pass shows as deleted.
			for _, k := range []string{oldRun, stray, oldGrant} {
				if !slices.Contains(gone, k) {
					t.Fatalf("%s housekeeping: deleted %v, want %v among them", run.name, gone, want)
				}
			}
			for _, k := range gone {
				if !strings.Contains(k, "/app0/") {
					t.Fatalf("%s housekeeping deleted %s, outside app0 (app1 has only stale records)", run.name, k)
				}
			}
			if slices.Contains(gone, youngRun) || slices.Contains(gone, youngGrant) {
				t.Fatalf("%s housekeeping deleted a young orphan: %v", run.name, gone)
			}
			// app0's runs/ and interactive/, and the stray's directory
			// (strayIsOld reads its objects' ages); nothing of app1.
			wantLists := []string{"ListDirs " + runs.RunsPrefix(a, "app0"), "ListMod " + interactive.Prefix(a, "app0"),
				"ListMod " + runs.Prefix(a, "app0", runSweepID("run", "orphan|"+a+"|app0|stray"))}
			slices.Sort(wantLists)
			if !slices.Equal(out.lists, wantLists) {
				t.Fatalf("%s housekeeping listed %v, want %v", run.name, out.lists, wantLists)
			}
			if _, ok := out.lastGrantScan[[2]string{a, "app0"}]; !ok || len(out.lastGrantScan) != 1 {
				t.Fatalf("%s housekeeping scanned %v, want app0 only", run.name, out.lastGrantScan)
			}
		}
	}
}

// A slot failure on a record with no marker, on a pass between
// housekeeping: today's pass logs "some records could not be read"; the
// filtered pass does not read that slot and does not log it; every action
// is identical (G2's stated diagnostic).
func TestRunSweepSkippedSlotFailureOnlyDropsWarning(t *testing.T) {
	sp := runSweepSpec(10, []int{1, 6}, []int{3})
	sp.FailSlots = map[string]bool{sp.Records[8].Host: true}
	var logs [2][]string
	var outs [2]runSweepOutcome
	for i, filtered := range []bool{false, true} {
		func() {
			defer provision.ForceJudgeAllForTest(!filtered)()
			x := newRunSweepWorld(t, sp)
			l := judgediff.CaptureLogs(t)
			outs[i] = x.pass(t, false)
			logs[i] = l.Lines()
		}()
	}
	off, on := outs[0], outs[1]
	off.ref = func() runSweepRef { return runSweepReference(t, sp) }
	warned := func(lines []string) bool {
		return slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "some records could not be read") })
	}
	if !warned(logs[0]) || off.complete {
		t.Fatalf("today's pass: complete %v, logs %q; want the warning", off.complete, logs[0])
	}
	if warned(logs[1]) || !on.complete {
		t.Fatalf("filtered pass: complete %v, logs %q; want no warning", on.complete, logs[1])
	}
	if len(off.store) == 0 {
		t.Fatal("fixture: the pass acted on nothing")
	}
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
	skipped := map[string]bool{}
	maps.Copy(skipped, on.cov.Skipped)
	maps.Copy(skipped, on.cov.SkippedHosts)
	facts := judgediff.PassFacts{Housekeeping: false, SkippedFailures: 1}
	if err := judgediff.DiffLogs(judgediff.LogsOf(logs[0]...), judgediff.LogsOf(logs[1]...), skipped, facts, runSweepAllowedLogs); err != nil {
		t.Fatal(err)
	}
	// The same lines on a housekeeping pass would not be allowed to go.
	facts.Housekeeping = true
	if err := judgediff.DiffLogs(judgediff.LogsOf(logs[0]...), judgediff.LogsOf(logs[1]...), skipped, facts, runSweepAllowedLogs); err == nil {
		t.Fatal("the allowlist let the warning go on a housekeeping pass")
	}
}

func runSweepDiffOptions() judgediff.Options {
	o := judgediff.DefaultOptions()
	o.ActiveRun, o.Interactive = 0.25, 0.15
	o.OrphanRun, o.OrphanGrant = 0.4, 0.4
	o.Undecodable, o.WrongPath = 0.02, 0.02
	o.Journal, o.ReplicaPending, o.RouteRow, o.Snapshot, o.Release = 0, 0, 0, 0, 0
	return o
}

// The run sweep filtered against the filter forced off (spec §4), on both
// kinds of pass, with slot failures only on records the filter skips.
func TestRunSweepJudgeSelectionDifferential(t *testing.T) {
	for _, housekeeping := range []bool{false, true} {
		t.Run(fmt.Sprintf("housekeeping=%v", housekeeping), func(t *testing.T) {
			var mu sync.Mutex
			filtered, failed, acted, orphaned := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
			t.Cleanup(func() {
				n := len(judgediff.Seeds(t))
				t.Logf("%d of %d seeds filtered, %d failed a skipped slot, %d acted, %d deleted runs or grants", len(filtered), n, len(failed), len(acted), len(orphaned))
				if n <= 1 {
					return
				}
				if !housekeeping && (len(filtered) < n/2 || len(failed) < n/2 || len(acted) < n/2) {
					t.Errorf("the seeds exercise too little: %d filtered, %d failed, %d acted of %d", len(filtered), len(failed), len(acted), n)
				}
				if housekeeping && (len(filtered) != 0 || len(acted) < n/2 || len(orphaned) == 0) {
					t.Errorf("housekeeping seeds: %d filtered (want 0), %d acted, %d deleted runs or grants of %d", len(filtered), len(acted), len(orphaned), n)
				}
			})
			judgediff.Run(t, "run-sweep", runSweepDiffOptions(), func(t *testing.T, sp judgediff.Spec, on bool) (judgediff.Outcome, provision.Coverage) {
				out := newRunSweepWorld(t, sp).pass(t, housekeeping)
				if !on {
					out.ref = func() runSweepRef { return runSweepReference(t, sp) }
				}
				if on && sp.FailSlots != nil {
					mu.Lock()
					if out.cov.Filtered() {
						filtered[sp.Seed] = true
					}
					if len(sp.FailSlots) > 0 {
						failed[sp.Seed] = true
					}
					if len(out.store) > 0 {
						acted[sp.Seed] = true
					}
					if len(deletedUnder(out, "/runs/"))+len(deletedUnder(out, "/interactive/")) > 0 {
						orphaned[sp.Seed] = true
					}
					mu.Unlock()
				}
				return out, out.cov
			})
		})
	}
}
