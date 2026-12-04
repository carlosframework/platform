package provision_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/provision/judgediff"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/s3meter"
	"github.com/carlosframework/platform/internal/seeds"
)

// Reconcile judges only what this box can act on (S3 polling part 4, Task
// 2, spec §3.1 and §4): the differential test and the deterministic
// witnesses. The selector's rules, row by row, are in
// reconcile_judgeselect_test.go (package provision).

// reconcileAllowedLogs is Reconcile's G2 allowlist: the per-record lines a
// key the filtered pass skips no longer produces, because it is no longer
// judged (its slot is not read) or validated.
var reconcileAllowedLogs = []judgediff.Allowed{
	{Pattern: regexp.MustCompile(`^provision: skipping record \S+: its lifetime could not be judged: `), PerRecord: true,
		Why: "G2: a skipped record's slot is not read, so its unreadable lifetime is not logged"},
	{Pattern: regexp.MustCompile(`^provision: skipping record \S+: its host incarnation slot no longer vouches for it$`), PerRecord: true,
		Why: "G2: a skipped record is not judged, so its stale lifetime is not logged"},
	{Pattern: regexp.MustCompile(`^provision: skipping record \S+: invalid shape: `), PerRecord: true,
		Why: "G2: a skipped record is not validated (it is skipped before the checks, as out-of-scope records are after them)"},
	{Pattern: regexp.MustCompile(`^provision: skipping record \S+: empty channel$`), PerRecord: true,
		Why: "G2: a skipped record is not validated"},
	{Pattern: regexp.MustCompile(`^provision: skipping record \S+: host "[^"]*" is not a hostname$`), PerRecord: true,
		Why: "G2: a skipped record is not validated"},
}

func init() { judgediff.Allowances.Register("reconcile", reconcileAllowedLogs) }

// reconcileFleet is the fleet the hub's fixtures place records on.
const reconcileFleet = "f1"

// reconcileSpec is sp as Reconcile's fixtures use it: on a hub, a record
// generated with a fleet-box label is placed on the hub's fleet instead, so
// the forward phase has records to decide. It copies what it changes.
func reconcileSpec(sp judgediff.Spec) judgediff.Spec {
	sp.Records = slices.Clone(sp.Records)
	if len(sp.Box.FleetOwners) > 0 {
		for i, r := range sp.Records {
			if r.Fleet != "" {
				sp.Records[i].Region, sp.Records[i].Fleet = registry.PlacementTarget(reconcileFleet), ""
			}
		}
	}
	return sp
}

// reconcileRecorder is every hook call a pass makes, in call order per
// hook.
type reconcileRecorder struct {
	mu        sync.Mutex
	ingress   []ingressCall
	replica   map[string][]provision.Record // host -> the records observed there, whole
	runs      []string
	sessions  []string
	holds     []string
	seedSteps []string
}

func (r *reconcileRecorder) add(to *[]string, s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*to = append(*to, s)
}

// reconcileWorld is one materialized copy of a Spec for Reconcile: the
// bucket, the box's registry (rows and import journals), the record view
// when armed, and a pass configuration wired to a recorder.
type reconcileWorld struct {
	sp    judgediff.Spec
	w     *judgediff.World
	b     judgediff.Backend
	s     *bucketShapedDirStore
	reg   *registry.Registry
	cfg   provision.ReconcileConfig
	rec   *reconcileRecorder
	rep   *provision.ReconcileReport
	life  *provision.LifetimeIndex
	haIng bool // HAIngress is wired (record view disarmed seeds only)
}

// reconcileRow is the row a box holds for host: the route the first
// listed valid record there describes, provisioned, at this box's region
// and pool (so the removal phase may retire it), or a bare row for a host
// no valid record names.
func reconcileRow(sp judgediff.Spec, host, acct, app string) registry.Route {
	for _, r := range sp.Records {
		if r.Host == host && r.Body == judgediff.BodyValid {
			rt := provision.RouteFor(r.Record(sp.Now), "/data", "", false, nil)
			rt.Provisioned, rt.Region, rt.Pool = true, sp.Box.Region, sp.Box.Pools[0]
			return rt
		}
	}
	return registry.Route{Host: host, Kind: "instance", App: app, Account: acct, Provisioned: true, Region: sp.Box.Region, Pool: sp.Box.Pools[0],
		Socket: "/data/" + host + ".sock", Channel: "edge"}
}

// insertJournal writes one import journal row as a swap would have left it
// (registry.SwapForImport refuses rows a fixture needs, such as one whose
// route row is gone).
func insertJournal(t *testing.T, path string, j registry.ImportJournal) {
	t.Helper()
	orig, err := json.Marshal(j.Original)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO import_journal (host, seed_id, original, record_key, state, fence_gen, at) VALUES (?,?,?,?,?,?,?)`,
		j.Host, j.SeedID, string(orig), j.RecordKey, j.State, j.FenceGen, j.At); err != nil {
		t.Fatal(err)
	}
}

// newReconcileWorld materializes sp (after reconcileSpec) for one Reconcile
// pass. extraRows are bare rows for hosts no record names.
func newReconcileWorld(t *testing.T, sp judgediff.Spec, extraRows ...string) *reconcileWorld {
	t.Helper()
	sp = reconcileSpec(sp)
	b, s := judgediffBackend(t)
	w := judgediff.Materialize(t, sp, b, nil)
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })

	noRow := map[string]bool{}
	for _, j := range sp.Journals {
		if !j.RouteRow {
			noRow[j.Host] = true
		}
	}
	rows := map[string]registry.Route{}
	for _, r := range sp.Routes {
		if _, dup := rows[r.Host]; dup || noRow[r.Host] || !provision.ValidHostShape(r.Host) {
			continue
		}
		rows[r.Host] = reconcileRow(sp, r.Host, r.Account, r.App)
	}
	for _, j := range sp.Journals {
		if _, dup := rows[j.Host]; !dup && j.RouteRow && provision.ValidHostShape(j.Host) {
			rows[j.Host] = reconcileRow(sp, j.Host, j.Account, j.App)
		}
	}
	for _, h := range extraRows {
		rows[h] = reconcileRow(sp, h, sp.Accounts[0].Sqid, "app0")
	}
	for _, h := range slices.Sorted(maps.Keys(rows)) {
		if err := reg.Upsert(rows[h]); err != nil {
			t.Fatalf("row %s: %v", h, err)
		}
	}
	journaled := map[string]bool{}
	for _, j := range sp.Journals {
		if journaled[j.Host] || !provision.ValidHostShape(j.Host) {
			continue
		}
		journaled[j.Host] = true
		insertJournal(t, path, registry.ImportJournal{Host: j.Host, SeedID: j.SeedID, State: registry.JournalSwapped, At: 1,
			RecordKey: provision.RecordKey(j.Account, j.App, j.Host),
			Original:  registry.Route{Host: j.Host, Kind: "instance", App: j.App, Account: j.Account, Socket: "/data/" + j.Host + ".sock"}})
	}

	x := &reconcileWorld{sp: sp, w: w, b: b, s: s, reg: reg, rec: &reconcileRecorder{replica: map[string][]provision.Record{}},
		rep: &provision.ReconcileReport{}, life: &provision.LifetimeIndex{}}
	rec := x.rec
	var gen atomic.Uint64
	x.cfg = provision.ReconcileConfig{
		Region: sp.Box.Region, Pools: sp.Box.Pools, DataDir: "/data",
		Now:           func() time.Time { return sp.Now },
		Judge:         provision.NewLifetimeJudge(),
		JudgeSelected: true,
		Report:        x.rep,
		Lifetimes:     x.life,
		DeleteIfHold:  reg.DeleteIfHoldWithTimers,
		ReplicaWatched: func(host string) bool {
			return sp.ReplicaPending[host]
		},
		ReplicaObserved: func(r provision.Record) {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.replica[r.Host] = append(rec.replica[r.Host], r)
		},
		RunSeen:         func(r provision.Record) { rec.add(&rec.runs, r.Host) },
		InteractiveSeen: func(r provision.Record) { rec.add(&rec.sessions, r.Host) },
		Hold: func(r provision.Record) (string, string, bool) {
			if r.Move == nil {
				return "", "", false
			}
			return "moving", "op_" + strings.ReplaceAll(r.Host, ".", "_"), true
		},
		HoldWritten: func(host string) { rec.add(&rec.holds, host) },
		Seeds: &provision.SeedHooks{
			Data:         release.NewDirStore(t.TempDir()),
			NextFenceGen: func() (uint64, error) { return gen.Add(1), nil },
			FenceForRollback: func(_ context.Context, host string, g uint64) (bool, error) {
				rec.add(&rec.seedSteps, fmt.Sprintf("fence %s %d", host, g))
				return true, nil
			},
			LiftFence:   func(host string, g uint64) { rec.add(&rec.seedSteps, fmt.Sprintf("lift %s %d", host, g)) },
			RemoveLocal: func(rt registry.Route) error { rec.add(&rec.seedSteps, "remove-local "+rt.Host); return nil },
			DeleteReplica: func(_ context.Context, host string) error {
				rec.add(&rec.seedSteps, "delete-replica "+host)
				return nil
			},
			LocalSeedID: func(string) (string, error) { return "", nil },
			RetireKey: func(db, host, before string) error {
				rec.add(&rec.seedSteps, "retire-key "+host+" "+before)
				return nil
			},
		},
	}
	if len(sp.Box.FleetOwners) > 0 {
		owner := sp.Box.FleetOwners[0]
		x.cfg.FleetOwners = func() (map[string]string, error) { return map[string]string{reconcileFleet: owner}, nil }
	}
	// HA ingress from the scan runs only with the record view disarmed
	// (host/agent.go, wireHAIngressScan), and forces a full pass (rule 8).
	if !sp.RecordViewArmed && sp.Seed%3 == 0 {
		x.haIng = true
		x.cfg.HAIngress = func(recs []provision.Record, err error) {
			recs = slices.Clone(recs)
			slices.SortStableFunc(recs, func(a, b provision.Record) int {
				return strings.Compare(provision.RecordKey(a.Account, a.App, a.Host), provision.RecordKey(b.Account, b.App, b.Host))
			})
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.ingress = append(rec.ingress, ingressCall{recs: recs, err: fmt.Sprint(err)})
		}
	}
	return x
}

// store is the store the pass reads: the record view's snapshot over the
// bucket when armed, the bucket otherwise.
func (x *reconcileWorld) store(t *testing.T) release.Store {
	t.Helper()
	if !x.sp.RecordViewArmed {
		return x.s
	}
	v := provision.NewRecordView(x.s, release.NewChangeWatch(x.s))
	if err := v.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	sn := v.Snapshot()
	if sn == nil || !sn.Complete {
		t.Fatal("fixture: the record view's snapshot is not Complete")
	}
	return sn.Store(x.s)
}

// pass runs one Reconcile over the world and returns its outcome.
func (x *reconcileWorld) pass(t *testing.T) reconcileOutcome {
	t.Helper()
	err := provision.Reconcile(context.Background(), x.store(t), x.reg, x.cfg)
	return x.outcome(t, err)
}

// ingressCall is one HAIngress call: the records handed over, whole, in key
// order, and the error's text.
type ingressCall struct {
	recs []provision.Record
	err  string
}

// reconcileOutcome is everything one pass decided (plan R2-5).
type reconcileOutcome struct {
	err       string
	rows      []registry.Route
	journals  []registry.ImportJournal
	life      map[string]string
	complete  map[string]bool
	ingress   []ingressCall
	replica   map[string][]provision.Record
	runs      []string
	sessions  []string
	holds     []string
	seedSteps []string
	cov       provision.Coverage
	watched   map[string]bool // the replica-watched hosts (rule 5)
}

func (x *reconcileWorld) outcome(t *testing.T, err error) reconcileOutcome {
	t.Helper()
	rows, lerr := x.reg.List()
	if lerr != nil {
		t.Fatal(lerr)
	}
	slices.SortFunc(rows, func(a, b registry.Route) int { return strings.Compare(a.Host, b.Host) })
	for i := range rows {
		rows[i].CreatedAt = 0 // the registry's wall clock at insert
	}
	js, jerr := x.reg.ImportJournals()
	if jerr != nil {
		t.Fatal(jerr)
	}
	slices.SortFunc(js, func(a, b registry.ImportJournal) int { return strings.Compare(a.Host, b.Host) })
	life := map[string]string{}
	for _, r := range x.sp.Records {
		if e, ok := x.life.Lookup(r.Host); ok {
			life[r.Host] = fmt.Sprintf("%+v", e)
		}
	}
	x.rec.mu.Lock()
	defer x.rec.mu.Unlock()
	sorted := func(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }
	return reconcileOutcome{
		err: fmt.Sprint(err), rows: rows, journals: js, life: life,
		complete: maps.Clone(x.rep.Complete), ingress: slices.Clone(x.rec.ingress),
		replica: maps.Clone(x.rec.replica), runs: sorted(x.rec.runs), sessions: sorted(x.rec.sessions),
		holds: sorted(x.rec.holds), seedSteps: sorted(x.rec.seedSteps), cov: x.rep.Coverage,
		watched: x.sp.ReplicaPending,
	}
}

// Equal: the filtered pass decides exactly what the full one did. The one
// expected difference, the departure family's published completeness, is
// not here (departures are off; Task 3 checks them). Replica observations
// are compared for the hosts the filtered pass judged; it makes none for a
// host it skipped, and skips no replica-watched host (rule 5: a worker
// holding state for a host must still be told when its record lost its
// assignment).
func (off reconcileOutcome) Equal(o judgediff.Outcome) error {
	on := o.(reconcileOutcome)
	var diffs []string
	check := func(what string, a, b any) {
		if !reflect.DeepEqual(a, b) {
			diffs = append(diffs, fmt.Sprintf("%s:\n    off %+v\n    on  %+v", what, a, b))
		}
	}
	check("error", off.err, on.err)
	check("rows", off.rows, on.rows)
	check("import journals", off.journals, on.journals)
	check("lifetime index", off.life, on.life)
	check("report Complete", off.complete, on.complete)
	check("HA ingress calls", off.ingress, on.ingress)
	check("RunSeen", off.runs, on.runs)
	check("InteractiveSeen", off.sessions, on.sessions)
	check("HoldWritten", off.holds, on.holds)
	check("seed rollback steps", off.seedSteps, on.seedSteps)
	want := map[string][]provision.Record{}
	for h, v := range off.replica {
		if !on.cov.SkippedHosts[h] {
			want[h] = v
		}
	}
	for h := range on.replica {
		if on.cov.SkippedHosts[h] {
			diffs = append(diffs, fmt.Sprintf("ReplicaObserved for skipped host %s", h))
		}
	}
	for h := range on.watched {
		if on.cov.SkippedHosts[h] {
			diffs = append(diffs, fmt.Sprintf("replica-watched host %s skipped", h))
		}
	}
	check("ReplicaObserved (judged hosts)", want, on.replica)
	if len(diffs) > 0 {
		return fmt.Errorf("%s", strings.Join(diffs, "\n  "))
	}
	return nil
}

// reconcileDiffOptions: several regions and pools, everywhere-class, fleet
// placement (on hubs), HA, record view armed and disarmed, replica pending,
// duplicate hosts, undecodable bodies, rows and journals; departures off.
func reconcileDiffOptions() judgediff.Options {
	o := judgediff.DefaultOptions()
	o.Regions = []string{"region-a", "region-b", "region-c"}
	o.Pools = []string{"", "hapair"}
	o.Departure = 0
	o.Apps = 4
	o.RouteRow = 0.15 // fewer rows, so rules 2 and 7 leave more to skip
	o.DuplicateHost = 0.15
	o.Journal = 0.1
	o.ReplicaPending = 0.1
	o.Snapshot, o.Release, o.OrphanRun, o.OrphanGrant = 0, 0, 0, 0
	return o
}

func TestReconcileJudgeSelectionDifferential(t *testing.T) {
	// The seeds whose filtered pass skipped something, and the skipped keys
	// in all: the test must exercise the filter, not only full passes.
	var mu sync.Mutex
	filteredSeeds, skippedKeys, removals, views := map[int64]bool{}, 0, 0, 0
	t.Cleanup(func() {
		n := len(judgediff.Seeds(t))
		t.Logf("%d of %d seeds filtered, %d keys skipped, %d filtered passes removed a row, %d over the record view", len(filteredSeeds), n, skippedKeys, removals, views)
		if n > 1 && len(filteredSeeds) < n/2 {
			t.Errorf("only %d of %d seeds filtered anything", len(filteredSeeds), n)
		}
	})
	judgediff.Run(t, "reconcile", reconcileDiffOptions(), func(t *testing.T, sp judgediff.Spec, filtered bool) (judgediff.Outcome, provision.Coverage) {
		var extra []string
		if sp.Seed%4 == 0 {
			extra = append(extra, fmt.Sprintf("gone-%d.example.com", sp.Seed))
		}
		x := newReconcileWorld(t, sp, extra...)
		before, err := x.reg.List()
		if err != nil {
			t.Fatal(err)
		}
		out := x.pass(t)
		if filtered && sp.FailSlots != nil && out.cov.Filtered() {
			mu.Lock()
			if !filteredSeeds[sp.Seed] {
				filteredSeeds[sp.Seed] = true
				skippedKeys += len(out.cov.Skipped)
				if len(out.rows) < len(before) {
					removals++
				}
				if sp.RecordViewArmed {
					views++
				}
			}
			mu.Unlock()
		}
		if filtered && x.haIng && out.cov.Filtered() {
			t.Fatalf("HA ingress from the scan, and the pass filtered: %+v", out.cov)
		}
		return out, out.cov
	})
}

// --- deterministic witnesses ------------------------------------------------

// witnessSpec is a hand-built Spec: one account (bac), box in region-a and
// the shared pool, every record live at incarnation 1, with a slot naming
// the first record listed at its host.
func witnessSpec(recs ...judgediff.RecordSpec) judgediff.Spec {
	acct := judgediff.Account{ID: 2, Sqid: domains.Sqid(2)}
	sp := judgediff.Spec{Seed: 1, Now: judgediff.FixedNow, Accounts: []judgediff.Account{acct},
		Box: judgediff.Box{Region: "region-a", Pools: []string{""}}, ReplicaPending: map[string]bool{}}
	for _, r := range recs {
		if r.Account == "" {
			r.Account = acct.Sqid
		}
		if r.Channel == "" {
			r.Channel = "edge"
		}
		if r.Incarnation == 0 {
			r.Incarnation = 1
		}
		if !slices.ContainsFunc(sp.Slots, func(s judgediff.SlotSpec) bool { return s.Host == r.Host }) {
			sp.Slots = append(sp.Slots, judgediff.SlotSpec{Host: r.Host, Account: r.Account, App: r.App, Incarnation: r.Incarnation, State: provision.SlotLive})
		}
		sp.Records = append(sp.Records, r)
	}
	return sp
}

// preLifetime makes every record at host a pre-lifetime record with no
// slot, which the judge takes as valid: two records of different apps at
// one host are then both usable, as on a box with no lifetimes yet.
func preLifetime(sp judgediff.Spec, host string) judgediff.Spec {
	for i := range sp.Records {
		if sp.Records[i].Host == host {
			sp.Records[i].Incarnation = 0
		}
	}
	sp.Slots = slices.DeleteFunc(sp.Slots, func(s judgediff.SlotSpec) bool { return s.Host == host })
	return sp
}

func local(app, host string) judgediff.RecordSpec {
	return judgediff.RecordSpec{App: app, Host: host, Region: "region-a"}
}

func remote(app, host string) judgediff.RecordSpec {
	return judgediff.RecordSpec{App: app, Host: host, Region: "region-b"}
}

func hasRow(o reconcileOutcome, host string) bool {
	return slices.ContainsFunc(o.rows, func(rt registry.Route) bool { return rt.Host == host })
}

// fullPass runs fn with the filter forced off.
func fullPass[T any](fn func() T) T {
	defer provision.ForceJudgeAllForTest(true)()
	return fn()
}

// slotGets counts the slot GETs of each host in the world's reads, one per
// GET (a host read twice counts two).
func slotGets(w *judgediff.World) map[string]int {
	out := map[string]int{}
	for _, k := range w.Reads() {
		if h, ok := strings.CutPrefix(k, "control/host-incarnations/"); ok {
			out[strings.TrimSuffix(h, ".json")]++
		}
	}
	return out
}

// requests is the store's request counter as op/class -> count, every class.
func requests(s *bucketShapedDirStore) map[string]int {
	out := map[string]int{}
	for _, op := range []string{"GetObject", "PutObject", "ListObjectsV2", "DeleteObject", "DeleteObjects"} {
		for _, c := range []s3meter.Class{s3meter.ClassSlots, s3meter.ClassApps, s3meter.ClassAccounts, s3meter.ClassMetrics, s3meter.ClassControl, s3meter.ClassOther} {
			if n := s.Requests.Get(op, c); n > 0 {
				out[op+"/"+string(c)] = n
			}
		}
	}
	return out
}

// withoutSlots is requests with the slot GETs left out.
func withoutSlots(m map[string]int) map[string]int {
	m = maps.Clone(m)
	delete(m, "GetObject/"+string(s3meter.ClassSlots))
	return m
}

// TestReconcileFullWhenNotSelected: JudgeSelected false judges every record,
// one slot GET per listed host as today, and certifies; so does a pass with
// HA ingress from the scan, JudgeSelected or not (rule 8). A filtered pass
// GETs only the in-scope host's slot, once, and makes exactly the full
// pass's other bucket requests (request budget: no new reads).
func TestReconcileFullWhenNotSelected(t *testing.T) {
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", "r1.example.com"), remote("app2", "r2.example.com"))
	all := map[string]int{"a.example.com": 1, "r1.example.com": 1, "r2.example.com": 1}
	slotClass := "GetObject/" + string(s3meter.ClassSlots)

	full := newReconcileWorld(t, sp)
	full.cfg.JudgeSelected = false
	if o := full.pass(t); o.cov.Filtered() || !o.cov.Certifies(true) || !full.rep.Certifies(true) {
		t.Fatalf("JudgeSelected false: coverage %+v", o.cov)
	}
	if got := slotGets(full.w); !maps.Equal(got, all) {
		t.Fatalf("JudgeSelected false: slot GETs %v, want one per listed host %v", got, all)
	}
	fullReqs := requests(full.s)
	if fullReqs[slotClass] != 3 {
		t.Fatalf("JudgeSelected false: %d slot GETs counted, want 3 (%v)", fullReqs[slotClass], fullReqs)
	}

	x := newReconcileWorld(t, sp)
	x.cfg.HAIngress = func([]provision.Record, error) {}
	if o := x.pass(t); o.cov.Filtered() {
		t.Fatalf("HA ingress from the scan: filtered %+v", o.cov)
	}
	if got := slotGets(x.w); !maps.Equal(got, all) {
		t.Fatalf("HA ingress from the scan: slot GETs %v, want %v", got, all)
	}

	// And the filter does filter: the two remote records are not judged.
	x = newReconcileWorld(t, sp)
	o := x.pass(t)
	if !o.cov.Filtered() || x.rep.Certifies(true) {
		t.Fatalf("JudgeSelected: coverage %+v", o.cov)
	}
	if got := slotGets(x.w); !maps.Equal(got, map[string]int{"a.example.com": 1}) {
		t.Fatalf("JudgeSelected: slot GETs %v, want one, of the in-scope host", got)
	}
	reqs := requests(x.s)
	if reqs[slotClass] != 1 {
		t.Fatalf("JudgeSelected: %d slot GETs counted, want 1 (%v)", reqs[slotClass], reqs)
	}
	if !maps.Equal(withoutSlots(reqs), withoutSlots(fullReqs)) {
		t.Fatalf("the filtered pass's other requests %v differ from the full pass's %v", withoutSlots(reqs), withoutSlots(fullReqs))
	}
}

// TestReconcileFilteredPassDepartureFamilyIncomplete: a filtered pass
// publishes the instance family incomplete (Coverage.Certifies); the same
// pass with nothing skipped publishes it complete.
func TestReconcileFilteredPassDepartureFamilyIncomplete(t *testing.T) {
	for _, c := range []struct {
		name string
		sp   judgediff.Spec
		want bool
	}{
		{"something skipped", witnessSpec(local("app0", "a.example.com"), remote("app1", "r.example.com")), false},
		{"nothing skipped", witnessSpec(local("app0", "a.example.com"), local("app1", "b.example.com")), true},
	} {
		x := newReconcileWorld(t, c.sp)
		inv := &provision.DepartureInventory{}
		x.cfg.Departures = inv.Begin("g", c.sp.Now, c.sp.Now, true)
		if err := provision.Reconcile(context.Background(), x.s, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		if err := provision.ReconcileSidecars(context.Background(), x.s, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		if got := inv.Snapshot().Complete; got != c.want {
			t.Errorf("%s: departure inventory complete %v, want %v (coverage %+v)", c.name, got, c.want, x.rep.Coverage)
		}
	}
}

// TestReconcileForcedFilteredIngressIncomplete: HA ingress takes its
// completeness through Coverage.Certifies too (plan R1-7): under a forced
// filtered Coverage it receives an error.
func TestReconcileForcedFilteredIngressIncomplete(t *testing.T) {
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", "r.example.com"))
	for _, forced := range []bool{false, true} {
		x := newReconcileWorld(t, sp)
		var got []error
		x.cfg.HAIngress = func(_ []provision.Record, err error) { got = append(got, err) }
		func() {
			defer provision.ForceFilteredForTest(forced)()
			x.pass(t)
		}()
		if len(got) != 1 || (got[0] != nil) != forced {
			t.Fatalf("forced filtered %v: HA ingress errors %v", forced, got)
		}
	}
}

// TestReconcileFilteredKeepsRowMintedAfterSelection (Review Focus 2): a row
// minted for a skipped host after the scan selected is not removed by this
// pass, which judged nothing there; the next pass selects it (rule 2) and
// removes it once its record is gone.
func TestReconcileFilteredKeepsRowMintedAfterSelection(t *testing.T) {
	const late = "late.example.com"
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", late))
	x := newReconcileWorld(t, sp)
	row := reconcileRow(x.sp, late, x.sp.Accounts[0].Sqid, "app1")
	var once sync.Once
	x.w.OnGet(func(key string) {
		if strings.HasPrefix(key, "control/host-incarnations/") {
			once.Do(func() {
				if err := x.reg.Upsert(row); err != nil {
					t.Error(err)
				}
			})
		}
	})
	logs := judgediff.CaptureLogs(t)
	o := x.pass(t)
	lines := logs.Lines()
	if !o.cov.SkippedHosts[late] {
		t.Fatalf("fixture: %s was judged: %+v", late, o.cov)
	}
	if !hasRow(o, late) {
		t.Fatalf("the row minted after selection was removed this pass; logs:\n%s", strings.Join(lines, "\n"))
	}
	x.w.OnGet(nil)
	if err := x.s.Delete(context.Background(), provision.RecordKey(x.sp.Accounts[0].Sqid, "app1", late)); err != nil {
		t.Fatal(err)
	}
	if o := x.pass(t); hasRow(o, late) {
		t.Fatalf("the next pass kept the row of a gone record: %+v", o.rows)
	}
}

// TestReconcileHubKeepsForwardRowMintedAfterSelection: the hub's forward
// phase has the same rule. A forward row written after the scan selected,
// at a host whose only listed record the scan skipped, is kept this pass
// (a full pass would judge that record and find it is no fleet record).
func TestReconcileHubKeepsForwardRowMintedAfterSelection(t *testing.T) {
	const late = "late.example.com"
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", late))
	sp.Box.FleetOwners = []string{sp.Accounts[0].Sqid}
	x := newReconcileWorld(t, sp)
	row := registry.Route{Host: late, Kind: registry.KindForward, App: "app1", Account: x.sp.Accounts[0].Sqid,
		Region: registry.PlacementTarget(reconcileFleet), Channel: "edge", Status: "ready", Provisioned: true}
	var once sync.Once
	x.w.OnGet(func(key string) {
		if strings.HasPrefix(key, "control/host-incarnations/") {
			once.Do(func() {
				if err := x.reg.PutForward(row); err != nil {
					t.Error(err)
				}
			})
		}
	})
	o := x.pass(t)
	if !o.cov.SkippedHosts[late] {
		t.Fatalf("fixture: %s was judged: %+v", late, o.cov)
	}
	if !hasRow(o, late) {
		t.Fatal("the forward row written after selection was retired this pass")
	}
	x.w.OnGet(nil)
	if o := x.pass(t); hasRow(o, late) {
		t.Fatal("the next pass kept a forward row no fleet record names")
	}
}

// TestReconcileUnlistedRowRemovedAsToday: a row whose host no listed key
// names is removed on a filtered pass exactly as on a full one.
func TestReconcileUnlistedRowRemovedAsToday(t *testing.T) {
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", "r.example.com"))
	const gone = "gone.example.com"
	off := fullPass(func() reconcileOutcome { return newReconcileWorld(t, sp, gone).pass(t) })
	on := newReconcileWorld(t, sp, gone).pass(t)
	if hasRow(off, gone) || hasRow(on, gone) {
		t.Fatalf("unlisted row kept: full %v, filtered %v", hasRow(off, gone), hasRow(on, gone))
	}
	if !on.cov.Filtered() {
		t.Fatalf("fixture: nothing skipped %+v", on.cov)
	}
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
}

// TestReconcileHAIngressRemoteSlotFailureHoldsGate (codex 1): record view
// disarmed and HA ingress from the scan; a slot failure on an unrelated
// remote record is judged (the pass is full) and holds ingress incomplete,
// as today.
func TestReconcileHAIngressRemoteSlotFailureHoldsGate(t *testing.T) {
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", "r.example.com"))
	sp.FailSlots = map[string]bool{"r.example.com": true}
	x := newReconcileWorld(t, sp)
	var got []error
	x.cfg.HAIngress = func(_ []provision.Record, err error) { got = append(got, err) }
	o := x.pass(t)
	if o.cov.Filtered() {
		t.Fatalf("HA ingress from the scan, filtered: %+v", o.cov)
	}
	if !x.w.SlotReads()["r.example.com"] {
		t.Fatal("the remote record's slot was not read")
	}
	if len(got) != 1 || got[0] == nil || !strings.Contains(got[0].Error(), "incomplete instance scan") {
		t.Fatalf("HA ingress errors %v, want the incomplete scan", got)
	}
}

// TestReconcileJournalWithoutRouteRefused (codex R2-1): an import journal
// whose route row is gone, its record valid but for an empty channel, in
// another region, with its seed aborted. The pre-scope channel check
// protects the host, so the journal is refused: no rollback, no cleanup.
// Rule 6 keeps that on a filtered pass.
func TestReconcileJournalWithoutRouteRefused(t *testing.T) {
	const host = "j.example.com"
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", host), remote("app2", "r.example.com"))
	acct := sp.Accounts[0].Sqid
	for i := range sp.Records {
		if sp.Records[i].Host == host {
			sp.Records[i].Seed = true // its body is rewritten below: aborted, empty channel
		}
	}
	sp.Journals = []judgediff.Journal{{Host: host, Account: acct, App: "app1", SeedID: "seed_" + host, RouteRow: false}}
	for _, mode := range []string{"full", "filtered"} {
		run := func() reconcileOutcome {
			x := newReconcileWorld(t, sp)
			rec := x.sp.Records[1].Record(x.sp.Now)
			rec.Channel = ""
			rec.Seed.State = seeds.StateAborted
			body, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := x.b.Put(provision.RecordKey(acct, "app1", host), body); err != nil {
				t.Fatal(err)
			}
			return x.pass(t)
		}
		var o reconcileOutcome
		if mode == "full" {
			o = fullPass(run)
		} else {
			o = run()
		}
		if len(o.journals) != 1 || o.journals[0].State != registry.JournalSwapped {
			t.Fatalf("%s: journals %+v, want the one row left as it was", mode, o.journals)
		}
		if len(o.seedSteps) != 0 {
			t.Fatalf("%s: rollback steps %v, want none", mode, o.seedSteps)
		}
		if mode == "filtered" && (o.cov.Skipped[provision.RecordKey(acct, "app1", host)] || !o.cov.Filtered()) {
			t.Fatalf("filtered: coverage %+v", o.cov)
		}
	}
}

// TestReconcileRecreatedInScopeMintsNextPass (codex 7, G2): a record read
// out of scope at incarnation 1 is re-created in scope at incarnation 2
// between the body read and the slot reads. The filtered pass skipped it,
// so it is not minted this pass; the next pass mints it.
func TestReconcileRecreatedInScopeMintsNextPass(t *testing.T) {
	const host = "re.example.com"
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", host))
	x := newReconcileWorld(t, sp)
	acct := x.sp.Accounts[0].Sqid
	recreated := x.sp.Records[1]
	recreated.Region, recreated.Incarnation = "region-a", 2
	body, _ := json.Marshal(recreated.Record(x.sp.Now))
	slot, _ := json.Marshal(provision.HostIncarnation{Incarnation: 2, State: provision.SlotLive, Account: acct, App: "app1"})
	var once sync.Once
	x.w.OnGet(func(key string) {
		if strings.HasPrefix(key, "control/host-incarnations/") {
			once.Do(func() {
				if err := x.b.Put(provision.RecordKey(acct, "app1", host), body); err != nil {
					t.Error(err)
				}
				if err := x.b.Put(provision.HostIncarnationKey(host), slot); err != nil {
					t.Error(err)
				}
			})
		}
	})
	if o := x.pass(t); hasRow(o, host) {
		t.Fatal("minted on the pass that read the record out of scope")
	}
	x.w.OnGet(nil)
	o := x.pass(t)
	i := slices.IndexFunc(o.rows, func(rt registry.Route) bool { return rt.Host == host })
	if i < 0 || o.rows[i].Incarnation != 2 {
		t.Fatalf("the next pass did not mint incarnation 2: %+v", o.rows)
	}
}

// TestReconcileDuplicateHostAcrossRegions (plan R2-2): one in-scope and one
// remote key at one host are both judged (rule 3); the remote one leaves
// at the scope test before the duplicate check, so there is no duplicate
// warning and its app is not unread, exactly as on a full pass.
func TestReconcileDuplicateHostAcrossRegions(t *testing.T) {
	const host = "d.example.com"
	sp := preLifetime(witnessSpec(local("app0", host), remote("app1", host), remote("app2", "r.example.com")), host)
	acct := sp.Accounts[0].Sqid
	offLogs := judgediff.CaptureLogs(t)
	off := fullPass(func() reconcileOutcome { return newReconcileWorld(t, sp).pass(t) })
	offLines := offLogs.Lines()
	onLogs := judgediff.CaptureLogs(t)
	on := newReconcileWorld(t, sp).pass(t)
	onLines := onLogs.Lines()
	for _, k := range []string{provision.RecordKey(acct, "app0", host), provision.RecordKey(acct, "app1", host)} {
		if on.cov.Skipped[k] {
			t.Fatalf("%s skipped: %+v", k, on.cov)
		}
	}
	if !on.cov.Filtered() {
		t.Fatalf("fixture: nothing skipped %+v", on.cov)
	}
	for _, l := range append(offLines, onLines...) {
		if strings.Contains(l, "duplicate host") {
			t.Fatalf("a duplicate warning: %s", l)
		}
	}
	if !on.complete[acct+"/app0"] {
		t.Fatalf("app0 not complete: %v", on.complete)
	}
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
}

// TestReconcileDuplicateHostInScope (plan R2-2): two in-scope keys at one
// host log the duplicate warning and leave both apps unread, as today.
func TestReconcileDuplicateHostInScope(t *testing.T) {
	const host = "d.example.com"
	sp := preLifetime(witnessSpec(local("app0", host), local("app1", host), remote("app2", "r.example.com")), host)
	acct := sp.Accounts[0].Sqid
	logs := judgediff.CaptureLogs(t)
	on := newReconcileWorld(t, sp).pass(t)
	lines := logs.Lines()
	if !on.cov.Filtered() {
		t.Fatalf("fixture: nothing skipped %+v", on.cov)
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "duplicate host "+host) }) {
		t.Fatalf("no duplicate warning:\n%s", strings.Join(lines, "\n"))
	}
	if on.complete[acct+"/app0"] || on.complete[acct+"/app1"] {
		t.Fatalf("a disputed app is complete: %v", on.complete)
	}
	off := fullPass(func() reconcileOutcome { return newReconcileWorld(t, sp).pass(t) })
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
}

// TestReconcileHubForwardDisputeUnchanged: on the hub, a fleet record and a
// remote non-fleet record at one host whose slot cannot be read: the host
// is disputed (no forward row), as today. Without the second record the
// fleet record is forwarded.
func TestReconcileHubForwardDisputeUnchanged(t *testing.T) {
	const host = "fw.example.com"
	fleetRec := judgediff.RecordSpec{App: "app0", Host: host, Region: registry.PlacementTarget(reconcileFleet)}
	hub := func(sp judgediff.Spec) judgediff.Spec {
		sp.Box.FleetOwners = []string{sp.Accounts[0].Sqid}
		return sp
	}
	forwarded := func(o reconcileOutcome) bool {
		return slices.ContainsFunc(o.rows, func(rt registry.Route) bool { return rt.Host == host && rt.IsForward() })
	}

	alone := hub(witnessSpec(fleetRec, remote("app2", "r.example.com")))
	if o := newReconcileWorld(t, alone).pass(t); !forwarded(o) {
		t.Fatalf("fixture: the fleet record alone is not forwarded: %+v", o.rows)
	}

	sp := hub(witnessSpec(fleetRec, remote("app1", host), remote("app2", "r.example.com")))
	sp.Slots = slices.DeleteFunc(sp.Slots, func(s judgediff.SlotSpec) bool { return s.Host == host && s.App == "app1" })
	sp.FailSlots = map[string]bool{host: true}
	off := fullPass(func() reconcileOutcome { return newReconcileWorld(t, sp).pass(t) })
	on := newReconcileWorld(t, sp).pass(t)
	if forwarded(off) || forwarded(on) {
		t.Fatalf("a disputed host was forwarded: full %v, filtered %v", forwarded(off), forwarded(on))
	}
	if !on.cov.Filtered() || len(on.cov.Skipped) != 1 {
		t.Fatalf("filtered pass skipped %v, want only the unrelated record", on.cov.Skipped)
	}
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
}

// TestReconcileSnapshotRemovalLiveScanFiltered: over an armed record view,
// a removal to decide sends the pass to the bucket's own walk, which
// selects over its own listing by the same rules: the row is removed as
// today, and the unrelated remote record's slot (which would fail) is not
// read by either walk.
func TestReconcileSnapshotRemovalLiveScanFiltered(t *testing.T) {
	const flipped, unrelated = "flip.example.com", "r.example.com"
	sp := witnessSpec(local("app0", "a.example.com"), remote("app1", flipped), remote("app2", unrelated))
	sp.RecordViewArmed = true
	sp.Routes = []judgediff.Route{{Host: flipped, Account: sp.Accounts[0].Sqid, App: "app1"}}
	sp.FailSlots = map[string]bool{unrelated: true}

	off := fullPass(func() reconcileOutcome { return newReconcileWorld(t, sp).pass(t) })
	x := newReconcileWorld(t, sp)
	on := x.pass(t)
	if hasRow(off, flipped) || hasRow(on, flipped) {
		t.Fatalf("the out-of-scope row was kept: full %v, filtered %v", hasRow(off, flipped), hasRow(on, flipped))
	}
	if x.w.SlotReads()[unrelated] {
		t.Fatal("a walk read the unrelated record's slot")
	}
	if !x.w.SlotReads()[flipped] {
		t.Fatal("the removed row's record was not judged")
	}
	// The full pass logged the unrelated record's unreadable lifetime; the
	// rest is equal.
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
}

// TestReconcileSnapshotReScanJudgesReportedApps (rule 7'): over a record
// view, the bucket's own walk feeds the report for the apps the snapshot's
// scan holds. An app whose in-scope record the bucket no longer has, and
// which gained a remote record whose slot cannot be read, is left out of
// the report on a full pass; the filtered re-scan judges every record of
// that app too, so it is left out there as well.
func TestReconcileSnapshotReScanJudgesReportedApps(t *testing.T) {
	const late = "late.example.com"
	sp := witnessSpec(local("app0", "a.example.com"), remote("app2", "r.example.com"))
	sp.RecordViewArmed = true
	acct := sp.Accounts[0].Sqid
	run := func() reconcileOutcome {
		x := newReconcileWorld(t, sp, "gone.example.com")
		st := x.store(t)
		// The bucket moves on without the view seeing it: app0's in-scope
		// record goes, and app0 gains a remote record.
		if err := x.s.Delete(context.Background(), provision.RecordKey(acct, "app0", "a.example.com")); err != nil {
			t.Fatal(err)
		}
		gained := remote("app0", late)
		gained.Account, gained.Channel, gained.Incarnation = acct, "edge", 1
		body, _ := json.Marshal(gained.Record(x.sp.Now))
		if err := x.b.Put(provision.RecordKey(acct, "app0", late), body); err != nil {
			t.Fatal(err)
		}
		x.w.FailSlots(map[string]bool{late: true})
		return x.outcome(t, provision.Reconcile(context.Background(), st, x.reg, x.cfg))
	}
	off := fullPass(run)
	on := run()
	if off.complete[acct+"/app0"] {
		t.Fatalf("fixture: the full pass reports app0 complete: %v", off.complete)
	}
	if on.complete[acct+"/app0"] {
		t.Fatalf("the filtered pass reports app0 complete: %v", on.complete)
	}
	if err := off.Equal(on); err != nil {
		t.Fatal(err)
	}
}

// TestReconcileOutcomeRejectsChangedPayload: the oracle compares the whole
// record a hook was handed, not only its key. A filtered run that observes
// the same host with a changed body, or hands HA ingress a changed record,
// is refused; one that leaves out a skipped host's observation is not.
func TestReconcileOutcomeRejectsChangedPayload(t *testing.T) {
	rec := provision.Record{Schema: 1, Account: "bac", App: "app0", Host: "h1.example.com", Region: "region-a", Channel: "edge", Incarnation: 1}
	skippedRec := rec
	skippedRec.Host = "h2.example.com"
	cov := provision.Coverage{Listed: 2, Judged: 1, Skipped: map[string]bool{provision.RecordKey("bac", "app0", "h2.example.com"): true}, SkippedHosts: map[string]bool{"h2.example.com": true}}
	off := reconcileOutcome{
		replica: map[string][]provision.Record{rec.Host: {rec}, skippedRec.Host: {skippedRec}},
		ingress: []ingressCall{{recs: []provision.Record{rec}, err: "<nil>"}},
	}
	same := reconcileOutcome{
		replica: map[string][]provision.Record{rec.Host: {rec}},
		ingress: []ingressCall{{recs: []provision.Record{rec}, err: "<nil>"}},
		cov:     cov,
	}
	if err := off.Equal(same); err != nil {
		t.Fatalf("the right filtered outcome is refused: %v", err)
	}
	for name, change := range map[string]func(*provision.Record){
		"region":             func(r *provision.Record) { r.Region = "region-b" },
		"pool":               func(r *provision.Record) { r.Pool = "hapair" },
		"HA":                 func(r *provision.Record) { r.HA = true },
		"incarnation":        func(r *provision.Record) { r.Incarnation = 2 },
		"replica assignment": func(r *provision.Record) { r.ReplicaAssignment = &replicas.Assignment{Revision: 7} },
		"replica deploy":     func(r *provision.Record) { r.ReplicaDeploy = &replicas.Deploy{ID: "d1"} },
	} {
		changed := rec
		change(&changed)
		replica := same
		replica.replica = map[string][]provision.Record{rec.Host: {changed}}
		if err := off.Equal(replica); err == nil {
			t.Errorf("ReplicaObserved with a changed %s accepted", name)
		}
		ingress := same
		ingress.ingress = []ingressCall{{recs: []provision.Record{changed}, err: "<nil>"}}
		if err := off.Equal(ingress); err == nil {
			t.Errorf("HA ingress with a changed %s accepted", name)
		}
	}
}
