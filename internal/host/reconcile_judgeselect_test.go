package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"hash/fnv"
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

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/provision/judgediff"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/rollout"
)

// The agent decides when a Reconcile pass may filter (S3 polling part 4,
// Task 3, spec §3.1 rules 9 and 10): never while a departure is in
// progress, never before startup admission has seen its Reconciled fact,
// and a filtered pass never certifies admission. These are the
// deterministic witnesses; the randomized one is
// TestReconcileSerializedJudgeSelectionDifferential.

const (
	filterLocal  = "local.example.com"  // region-a: in scope, judged
	filterRemote = "remote.example.com" // region-b, no row: a filtered pass skips it
)

// filterRecord is one instance record of a filterWorld, in its own app.
type filterRecord struct{ host, app, region string }

// filterWorld is a box in region-a over a bucket-shaped store whose slot
// GETs it counts and can fail, with the record view armed (so HA ingress
// does not run from the scan, rule 8) or disarmed, and the agent's
// reconcile entry (reconcileSerializedAuth) wired to report each pass's
// JudgeSelected decision and report.
type filterWorld struct {
	s       *bucketShapedDirStore
	root    string
	regPath string
	reg     *registry.Registry
	cfg     provision.ReconcileConfig
	auth    *assetAuthority
	acct    string
	now     time.Time

	mu    sync.Mutex
	slots map[string]int
	fail  map[string]bool
	onGet func(key string)
	last  filterPassSeen
	// before and after bound the last pass in real time: the departure
	// inventory's walk start comes from that clock (inventoryEvidence).
	before, after time.Time
}

type filterPassSeen struct {
	judgeSelected bool
	rep           provision.ReconcileReport
}

// isolateReconcileGlobals gives a test its own departure inventory, no
// armed admission and no report hook, and restores the process's after.
func isolateReconcileGlobals(t *testing.T) {
	t.Helper()
	t.Setenv("CARLOS_HOST_CLAIM", "") // claims off: the provision guards read the process env
	oldInventory, oldAdmission, oldDone := boxDepartureInventory, armedFixedAdmission.Load(), reconcilePassDone
	boxHAIngress.mu.Lock()
	oldEpoch := boxHAIngress.epoch
	boxHAIngress.mu.Unlock()
	oldRoutes := boxHAIngress.routes.Load()
	boxDepartureInventory = &provision.DepartureInventory{}
	armedFixedAdmission.Store(nil)
	departureSummaryLog.note(nil) // a summary error an earlier test left logs nothing here
	t.Cleanup(func() {
		boxDepartureInventory = oldInventory
		armedFixedAdmission.Store(oldAdmission)
		reconcilePassDone = oldDone
		boxHAIngress.mu.Lock()
		boxHAIngress.epoch = oldEpoch
		boxHAIngress.mu.Unlock()
		boxHAIngress.routes.Store(oldRoutes)
	})
}

func newFilterWorld(t *testing.T, armed bool, extra ...filterRecord) *filterWorld {
	t.Helper()
	isolateReconcileGlobals(t)
	root := t.TempDir()
	d := release.NewDirStore(root)
	d.EnableChangeIndex() // so the record view sees a deletion
	fw := &filterWorld{s: newBucketShapedDirStore(d), root: root, acct: domains.Sqid(2), now: judgediffNow, slots: map[string]int{}, fail: map[string]bool{}}
	fw.putJSON(t, domains.AccountManifestKey(fw.acct), domains.AccountManifest{ID: 2, Sqid: fw.acct, Name: "filter", CreatedAt: fw.now})
	recs := append([]filterRecord{{filterLocal, "near", "region-a"}, {filterRemote, "far", "region-b"}}, extra...)
	for _, r := range recs {
		fw.record(t, r)
	}
	d.GetHook = fw.hook
	fw.regPath = filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(fw.regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	fw.reg = reg
	if armed {
		armView(t, fw.s)
	} else {
		disarmView(t)
	}
	fw.cfg = provision.ReconcileConfig{Region: "region-a", DataDir: t.TempDir(), Layout: flatLayout, Judge: provision.NewLifetimeJudge(),
		Now: func() time.Time { return fw.now }}
	fw.auth = newAssetAuthority(func() time.Time { return fw.now })
	return fw
}

// judgediffNow is the fixtures' fixed clock.
var judgediffNow = time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)

func (fw *filterWorld) putJSON(t *testing.T, key string, v any) {
	t.Helper()
	w := &witnessWorld{s: fw.s}
	w.putJSON(t, key, v)
}

func (fw *filterWorld) record(t *testing.T, r filterRecord) {
	t.Helper()
	ctx := context.Background()
	rec := provision.Record{Schema: 1, Host: r.host, Slug: strings.SplitN(r.host, ".", 2)[0], Account: fw.acct, App: r.app,
		Region: r.region, Channel: "stable", CreatedAt: fw.now, Incarnation: 1}
	if err := provision.CreateRecord(ctx, fw.s, rec); err != nil {
		t.Fatal(err)
	}
	slot := provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: fw.acct, App: r.app}
	if _, err := provision.WriteHostIncarnation(ctx, fw.s, r.host, slot, ""); err != nil {
		t.Fatal(err)
	}
}

// deleteRecord removes host's record (app's) from the bucket, as a console
// deletion would, without touching anything the box holds.
func (fw *filterWorld) deleteRecord(t *testing.T, app, host string) {
	t.Helper()
	if err := fw.s.Delete(context.Background(), provision.RecordKey(fw.acct, app, host)); err != nil {
		t.Fatal(err)
	}
}

func (fw *filterWorld) hook(key string) error {
	fw.mu.Lock()
	onGet := fw.onGet
	fw.mu.Unlock()
	if onGet != nil {
		onGet(key)
	}
	host, ok := strings.CutPrefix(key, "control/host-incarnations/")
	if !ok {
		return nil
	}
	host = strings.TrimSuffix(host, ".json")
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.slots[host]++
	if fw.fail[host] {
		return errors.New("filter fixture: injected slot read failure")
	}
	return nil
}

func (fw *filterWorld) failSlot(host string, on bool) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.fail[host] = on
}

// slotReads is the slot GETs per host since the last pass began.
func (fw *filterWorld) slotReads() map[string]int {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return maps.Clone(fw.slots)
}

// pass runs one pass through the agent's reconcile entry.
func (fw *filterWorld) pass(t *testing.T) error {
	t.Helper()
	fw.mu.Lock()
	fw.slots = map[string]int{}
	fw.mu.Unlock()
	reconcilePassDone = func(sel bool, rep provision.ReconcileReport) { fw.last = filterPassSeen{sel, rep} }
	fw.before = time.Now()
	defer func() { fw.after = time.Now() }()
	return reconcileSerializedAuth(context.Background(), fw.s, fw.reg, fw.cfg, nil, fw.auth)
}

// inventoryEvidence checks that inv carries the time evidence of the pass
// that ran between before and after over live: its Generation is
// "<view epoch>/<walk start>", its walk start is that pass's (inside
// [before, after]), and its source read start is the record view
// snapshot's when the pass read the view, the walk start otherwise, never
// after the walk start. It returns the evidence with the real clock values
// replaced by where they came from, so two runs on independent clocks
// compare.
func inventoryEvidence(t *testing.T, inv provision.InventorySnapshot, live release.Store, before, after time.Time) string {
	t.Helper()
	var epoch uint64
	source, cached := time.Time{}, false
	if v := armedRecordView.Load(); v != nil {
		if sn := v.Snapshot(); sn != nil {
			epoch = sn.Epoch
			source, cached = provision.DepartureSource(sn.Store(live))
		}
	}
	var bad []string
	if want := fmt.Sprintf("%d/%d", epoch, inv.WalkStartedAt.UnixNano()); inv.Generation != want {
		bad = append(bad, fmt.Sprintf("Generation %q, want %q (view epoch / walk start)", inv.Generation, want))
	}
	if inv.WalkStartedAt.Before(before) || inv.WalkStartedAt.After(after) {
		bad = append(bad, fmt.Sprintf("WalkStartedAt %v is not this pass's [%v, %v]", inv.WalkStartedAt, before, after))
	}
	from := "walk"
	if cached {
		from = "view"
		if !inv.SourceReadStartedAt.Equal(source) {
			bad = append(bad, fmt.Sprintf("SourceReadStartedAt %v, want the view snapshot's %v", inv.SourceReadStartedAt, source))
		}
	} else if !inv.SourceReadStartedAt.Equal(inv.WalkStartedAt) {
		bad = append(bad, fmt.Sprintf("SourceReadStartedAt %v, want the walk start %v (no view)", inv.SourceReadStartedAt, inv.WalkStartedAt))
	}
	if inv.SourceReadStartedAt.After(inv.WalkStartedAt) {
		bad = append(bad, "SourceReadStartedAt is after WalkStartedAt")
	}
	if len(bad) > 0 {
		t.Errorf("inventory time evidence: %s", strings.Join(bad, "; "))
	}
	return fmt.Sprintf("generation=%d/walk walk=pass source=%s", epoch, from)
}

func (fw *filterWorld) mustPass(t *testing.T) {
	t.Helper()
	if err := fw.pass(t); err != nil {
		t.Fatal(err)
	}
}

// fullPass is one pass with the filter forced off: today's pass.
func (fw *filterWorld) fullPass(t *testing.T) {
	t.Helper()
	defer provision.ForceJudgeAllForTest(true)()
	fw.mustPass(t)
}

func (fw *filterWorld) rows(t *testing.T) []string {
	t.Helper()
	rows, err := fw.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Host)
	}
	slices.Sort(out)
	return out
}

// enrollDeparture enrolls one departure in reg, as the controller's
// Enqueue does: a registry row in phase pending.
func enrollDeparture(t *testing.T, reg *registry.Registry, id string) {
	t.Helper()
	d := registry.HADeparture{Departure: hadeparture.Departure{ID: id, Box: hadeparture.Box{Ref: "gone-" + id, InstanceID: "i-0123456789abcdef1"},
		EdgesKey: "control/edges/gone-" + id + ".json", ObservedAt: time.Now()}, ProofKey: "proof/" + id, ProofDigest: "digest"}
	if err := reg.EnrollDeparture(context.Background(), d, ""); err != nil {
		t.Fatal(err)
	}
}

// completeDeparture walks id's row to complete through the phases the
// controller saves.
func completeDeparture(t *testing.T, reg *registry.Registry, id string) {
	t.Helper()
	for _, phase := range []string{"scanning", "authority_complete", "edges_deleted_or_absent", "indexed", "complete"} {
		s, err := reg.DepartureScan(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.SaveDepartureScan(context.Background(), id, phase, s); err != nil {
			t.Fatalf("departure %s to %s: %v", id, phase, err)
		}
	}
}

func inventoryHosts(inv provision.InventorySnapshot) []string {
	var out []string
	for _, h := range inv.Records {
		out = append(out, h.Host)
	}
	return out
}

// startingAdmission is a starting box's group admission: role Serve and
// every fact but Reconciled observed.
func startingAdmission(t *testing.T) *fixedAdmission {
	t.Helper()
	a := newFixedAdmission(admissionEnv, admissionHealth())
	if err := a.applyRole(boxroles.Serve, true); err != nil {
		t.Fatal(err)
	}
	a.observe(groupadmission.Facts{EnvLoaded: true, RolePublished: true, TerminationStarted: true})
	armedFixedAdmission.Store(a)
	return a
}

// --- rule 10 and the admission gate -----------------------------------------

// The spec §4 startup witness (codex R3-1): a starting box with group
// admission, the record view armed, no pending departure, and a slot
// failure only on a record the filter would skip. The first pass is full
// (rule 10), so the failure holds admission exactly as today; once it
// clears, a full pass certifies, and only the passes after that filter.
func TestFilteredPassNeverCertifiesAdmission(t *testing.T) {
	type step struct {
		Selected, RemoteRead          bool
		Reconciled, Admitted, Hosting bool
		Rows                          []string
	}
	run := func(t *testing.T, today bool) []step {
		fw := newFilterWorld(t, true)
		if today {
			defer provision.ForceJudgeAllForTest(true)()
		}
		a := startingAdmission(t)
		fw.failSlot(filterRemote, true)
		var steps []step
		for i := range 3 {
			if i == 1 {
				fw.failSlot(filterRemote, false)
			}
			// The pass's own error: the failure is on a record, which a
			// pass logs and protects; it returns nil either way.
			if err := fw.pass(t); err != nil {
				t.Fatalf("pass %d: %v", i, err)
			}
			a.tick(context.Background())
			steps = append(steps, step{fw.last.judgeSelected, fw.slotReads()[filterRemote] > 0,
				a.state.Facts().Reconciled, a.TenantAdmitted(), a.health.Hosting(), fw.rows(t)})
		}
		return steps
	}
	today := run(t, true)
	got := run(t, false)
	want := []step{
		{Selected: false, RemoteRead: true, Reconciled: false, Admitted: false, Hosting: false},
		{Selected: false, RemoteRead: true, Reconciled: true, Admitted: true, Hosting: true},
		{Selected: true, RemoteRead: false, Reconciled: true, Admitted: true, Hosting: true},
	}
	for i := range want {
		g := got[i]
		if g.Selected != want[i].Selected || g.RemoteRead != want[i].RemoteRead {
			t.Errorf("pass %d: JudgeSelected %v, remote slot read %v; want %v, %v", i, g.Selected, g.RemoteRead, want[i].Selected, want[i].RemoteRead)
		}
		if g.Reconciled != want[i].Reconciled || g.Admitted != want[i].Admitted || g.Hosting != want[i].Hosting {
			t.Errorf("pass %d: Reconciled %v admitted %v hosting %v; want %v %v %v", i, g.Reconciled, g.Admitted, g.Hosting, want[i].Reconciled, want[i].Admitted, want[i].Hosting)
		}
		td := today[i]
		if g.Reconciled != td.Reconciled || g.Admitted != td.Admitted || g.Hosting != td.Hosting || !slices.Equal(g.Rows, td.Rows) {
			t.Errorf("pass %d differs from today's: %+v, today %+v", i, g, td)
		}
	}
}

// Guard for the rep.Certifies term: a forced-filtered pass whose departure
// snapshot looks complete (a stale one from an earlier full pass, swapped
// in after the pass began) never observes Reconciled.
func TestAdmissionNotObservedOnFilteredPass(t *testing.T) {
	fw := newFilterWorld(t, true)
	fw.fullPass(t)
	stale := boxDepartureInventory
	if !stale.Snapshot().Complete {
		t.Fatal("fixture: the full pass's snapshot is not complete")
	}
	boxDepartureInventory = &provision.DepartureInventory{}
	a := startingAdmission(t)
	var once sync.Once
	fw.mu.Lock()
	fw.onGet = func(key string) {
		if strings.HasPrefix(key, "control/host-incarnations/") {
			once.Do(func() { boxDepartureInventory = stale })
		}
	}
	fw.mu.Unlock()
	func() {
		defer provision.ForceFilteredForTest(true)()
		fw.mustPass(t)
	}()
	fw.mu.Lock()
	fw.onGet = nil
	fw.mu.Unlock()
	if !fw.last.rep.Coverage.Filtered() {
		t.Fatal("fixture: the pass is not filtered under ForceFilteredForTest")
	}
	if !boxDepartureInventory.Snapshot().Complete {
		t.Fatal("fixture: the snapshot the gate reads is not complete-looking")
	}
	if a.state.Facts().Reconciled {
		t.Fatal("a filtered pass observed admission's Reconciled fact")
	}
}

// --- rule 9 --------------------------------------------------------------------

// A non-complete departure row makes the pass judge everything, with
// today's slot GETs; a completed one lets it filter again; an error reading
// the departure summary makes it full.
func TestDepartureInProgressJudgesEverything(t *testing.T) {
	fw := newFilterWorld(t, true)
	fw.fullPass(t)
	today := fw.slotReads()
	if today[filterRemote] != 1 || today[filterLocal] != 1 {
		t.Fatalf("fixture: today's pass read slots %v", today)
	}

	fw.mustPass(t)
	if !fw.last.judgeSelected || fw.slotReads()[filterRemote] != 0 {
		t.Fatalf("fixture: with no departure the pass does not filter (JudgeSelected %v, slots %v)", fw.last.judgeSelected, fw.slotReads())
	}

	enrollDeparture(t, fw.reg, "d1")
	fw.mustPass(t)
	if fw.last.judgeSelected || fw.last.rep.Coverage.Filtered() {
		t.Fatalf("departure in progress: JudgeSelected %v, coverage %+v", fw.last.judgeSelected, fw.last.rep.Coverage)
	}
	if got := fw.slotReads(); !maps.Equal(got, today) {
		t.Fatalf("departure in progress: slot GETs %v, today %v", got, today)
	}
	if !boxDepartureInventory.Snapshot().Complete {
		t.Fatal("departure in progress: the full pass's inventory is not complete")
	}

	completeDeparture(t, fw.reg, "d1")
	fw.mustPass(t)
	if !fw.last.judgeSelected {
		t.Fatal("a completed departure still holds the filter off")
	}

	// The summary cannot be read: full.
	db, err := sql.Open("sqlite", fw.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`DROP TABLE ha_departures`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := fw.reg.DepartureSummary(context.Background()); err == nil {
		t.Fatal("fixture: the departure summary still reads")
	}
	fw.mustPass(t)
	if fw.last.judgeSelected {
		t.Fatal("a departure summary error let the pass filter")
	}
	if got := fw.slotReads(); !maps.Equal(got, today) {
		t.Fatalf("summary error: slot GETs %v, today %v", got, today)
	}
	if passMayFilter(context.Background(), nil) {
		t.Fatal("no registry: passMayFilter true")
	}
}

// A departure that enrolls after a filtered pass finds an inventory that
// is not FreshAfter its evidence; the controller requests inventory and
// waits; the next pass is full (rule 9) and complete, and the departure
// ends exactly as it does today.
func TestDepartureEnrolledAfterFilteredPassWaitsForFullInventory(t *testing.T) {
	type result struct {
		Phase     string
		EdgesGone bool
		Hosts     map[string]registry.HADepartureHostScan
	}
	run := func(t *testing.T, today bool) result {
		var seen filterPassSeen
		filterReconcile := func(t *testing.T, a departureArm, s release.Store) {
			t.Helper()
			reconcilePassDone = func(sel bool, rep provision.ReconcileReport) { seen = filterPassSeen{sel, rep} }
			cfg := provision.ReconcileConfig{DataDir: t.TempDir(), Judge: provision.NewLifetimeJudge(),
				Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
			if err := reconcileSerializedAuth(t.Context(), s, a.Registry, cfg, nil, newAssetAuthority(nil)); err != nil {
				t.Fatal(err)
			}
		}
		oldDone := reconcilePassDone
		t.Cleanup(func() { reconcilePassDone = oldDone })
		t.Setenv("CARLOS_HOST_CLAIM", "")
		c, a, s, _, id := departureInventoryRigBefore(t, func(a departureArm, s release.Store) {
			if today {
				defer provision.ForceJudgeAllForTest(true)()
			}
			filterReconcile(t, a, s)
			inv := a.Inventory.Snapshot()
			if today {
				if seen.rep.Coverage.Filtered() || !inv.Complete {
					t.Fatalf("today's pass: coverage %+v, complete %v", seen.rep.Coverage, inv.Complete)
				}
				return
			}
			if !seen.judgeSelected || !seen.rep.Coverage.Filtered() || inv.Complete {
				t.Fatalf("fixture: the pass before the departure did not filter (JudgeSelected %v, coverage %+v, complete %v)", seen.judgeSelected, seen.rep.Coverage, inv.Complete)
			}
		})
		requests := 0
		hook := c.cfg.RequestInventory
		c.cfg.RequestInventory = func(ctx context.Context, at time.Time) { requests++; hook(ctx, at) }
		now := time.Now()
		c.cfg.Now = func() time.Time { return now }
		if err := c.step(t.Context()); err != nil {
			t.Fatal(err)
		}
		d, err := a.Registry.Departure(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if c.cfg.Inventory().FreshAfter(d.ObservedAt) {
			t.Fatal("the inventory is fresh after evidence before any pass ran")
		}
		if requests == 0 {
			t.Fatal("the controller did not request inventory")
		}
		if _, _, err = s.Get(t.Context(), d.EdgesKey); err != nil {
			t.Fatal("deleted before a fresh inventory", err)
		}
		waitInventoryRound(t)
		filterReconcile(t, a, s)
		if seen.judgeSelected || seen.rep.Coverage.Filtered() {
			t.Fatalf("departure in progress, and the pass filtered: JudgeSelected %v, coverage %+v", seen.judgeSelected, seen.rep.Coverage)
		}
		if inv := c.cfg.Inventory(); !inv.Complete || !inv.FreshAfter(d.ObservedAt) {
			t.Fatalf("the full pass's inventory: complete %v, fresh %v", inv.Complete, inv.FreshAfter(d.ObservedAt))
		}
		for range 2 {
			now = now.Add(30 * time.Second)
			if err = c.step(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if d, err = a.Registry.Departure(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		scan, err := a.Registry.DepartureScan(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		_, _, gerr := s.Get(t.Context(), d.EdgesKey)
		return result{Phase: d.Phase, EdgesGone: errors.Is(gerr, os.ErrNotExist), Hosts: scan.Hosts}
	}
	today := run(t, true)
	got := run(t, false)
	if today.Phase != "complete" || !today.EdgesGone {
		t.Fatalf("fixture: today's departure did not complete: %+v", today)
	}
	if got.Phase != today.Phase || got.EdgesGone != today.EdgesGone || !reflect.DeepEqual(got.Hosts, today.Hosts) {
		t.Fatalf("departure result %+v, today %+v", got, today)
	}
}

// Rule 9 without the nudger (plan R1-2): the controller requests inventory
// only from ScanPass and complete, each working a departure it read from
// the registry that is not complete, so while any request can be
// outstanding DepartureSummary counts it and passMayFilter is false.
func TestInventoryRequestImpliesDepartureRow(t *testing.T) {
	// Every call site, from the source: a new caller fails here first.
	// Every non-test .go file in the directory, whatever its build tags (as
	// parser.ParseDir read them).
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	calls := map[string]int{}
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
					if id, ok := star.X.(*ast.Ident); ok {
						name = id.Name + "." + name
					}
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					if x.Sel.Name == "requestInventory" || x.Sel.Name == "RequestInventory" {
						calls[name+" -> "+x.Sel.Name]++
					}
				case *ast.Ident:
					if x.Name == "requestDepartureInventory" {
						calls[name+" -> requestDepartureInventory"]++
					}
				}
				return true
			})
		}
	}
	want := map[string]int{
		"Controller.ScanPass -> requestInventory":         1,
		"Controller.complete -> requestInventory":         1,
		"Controller.requestInventory -> RequestInventory": 2, // the nil check and the call
		"armHADepartures -> requestDepartureInventory":    1, // the controller's hook
	}
	if !maps.Equal(calls, want) {
		t.Fatalf("inventory request sites changed:\n got  %v\n want %v\nconfirm every new caller works from a non-complete registry departure, then update this pin", calls, want)
	}

	// At run time, on both paths: every request sees a departure row and a
	// pass that may not filter.
	c, a, s, _, id := departureInventoryRig(t)
	paths := map[string]int{}
	path := ""
	hook := c.cfg.RequestInventory
	c.cfg.RequestInventory = func(ctx context.Context, at time.Time) {
		paths[path]++
		sum, err := a.Registry.DepartureSummary(ctx)
		if err != nil || sum.Count == 0 {
			t.Errorf("%s: an inventory request with departure summary %+v, %v", path, sum, err)
		}
		if passMayFilter(ctx, a.Registry) {
			t.Errorf("%s: passMayFilter true while inventory is requested", path)
		}
		hook(ctx, at)
	}
	now := time.Now()
	c.cfg.Now = func() time.Time { return now }
	setInventoryNudgeTime(now)
	path = "ScanPass"
	if _, err := c.ScanPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitInventoryRound(t)
	path = "complete"
	if err := a.Registry.SaveDepartureScan(t.Context(), id, "scanning", registry.HADepartureScan{}); err != nil {
		t.Fatal(err)
	}
	scan, err := a.Registry.DepartureScan(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	scan.Generation = departureInventoryDigest(c.cfg.Inventory())
	if err = a.Registry.SaveDepartureScan(t.Context(), id, "authority_complete", scan); err != nil {
		t.Fatal(err)
	}
	if err = c.Complete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if paths["ScanPass"] == 0 || paths["complete"] == 0 {
		t.Fatalf("fixture: inventory requests per path %v", paths)
	}
	_ = s
}

// --- the filtered inventory ----------------------------------------------------

// What a filtered pass publishes (plan R1-4): this pass's selected instance
// records, the sidecars, and every earlier record whose host neither family
// names, never Complete. The next full pass (a departure enrolled) drops
// what is gone and is Complete.
func TestFilteredInventorySemantics(t *testing.T) {
	t.Run("fresh inventory", func(t *testing.T) {
		fw := newFilterWorld(t, true)
		a := startingAdmission(t)
		a.observe(groupadmission.Facts{Reconciled: true})
		fw.mustPass(t)
		inv := boxDepartureInventory.Snapshot()
		if !fw.last.rep.Coverage.Filtered() {
			t.Fatal("fixture: the pass did not filter")
		}
		if got := inventoryHosts(inv); !slices.Equal(got, []string{filterLocal}) || inv.Complete {
			t.Fatalf("filtered inventory: hosts %v complete %v; want [%s] false", got, inv.Complete, filterLocal)
		}
		if got := inventoryEvidence(t, inv, fw.s, fw.before, fw.after); got != "generation=1/walk walk=pass source=view" {
			t.Fatalf("filtered inventory evidence %s", got)
		}
		if !a.state.Facts().Reconciled {
			t.Fatal("admission's facts changed")
		}
		// Today: both records, complete.
		fw.fullPass(t)
		inventoryEvidence(t, boxDepartureInventory.Snapshot(), fw.s, fw.before, fw.after)
		if got := inventoryHosts(boxDepartureInventory.Snapshot()); !slices.Equal(got, []string{filterLocal, filterRemote}) || !boxDepartureInventory.Snapshot().Complete {
			t.Fatalf("today's inventory: %v", boxDepartureInventory.Snapshot())
		}
	})
	t.Run("retained, then dropped", func(t *testing.T) {
		const gone = "gone.example.com"
		fw := newFilterWorld(t, true, filterRecord{gone, "gone", "region-b"})
		fw.fullPass(t)
		prior := boxDepartureInventory.Snapshot()
		if got := inventoryHosts(prior); !slices.Equal(got, []string{gone, filterLocal, filterRemote}) || !prior.Complete {
			t.Fatalf("fixture: prior inventory %+v", prior)
		}
		fw.deleteRecord(t, "gone", gone)
		fw.mustPass(t)
		inv := boxDepartureInventory.Snapshot()
		if !fw.last.rep.Coverage.Filtered() {
			t.Fatal("fixture: the pass did not filter")
		}
		if inv.Complete || !slices.Equal(inv.Records, prior.Records) {
			t.Fatalf("filtered inventory: %+v\nwant the prior records, not complete: %+v", inv, prior.Records)
		}
		// This pass's evidence, not the retained records' pass's: a new
		// generation and walk start. The source read start is the view
		// snapshot's (inventoryEvidence), which an incremental refresh does
		// not move: never earlier than the prior pass's.
		inventoryEvidence(t, inv, fw.s, fw.before, fw.after)
		if inv.Generation == prior.Generation || !inv.WalkStartedAt.After(prior.WalkStartedAt) || inv.SourceReadStartedAt.Before(prior.SourceReadStartedAt) {
			t.Fatalf("the filtered snapshot kept the prior pass's evidence: %+v\nprior %+v", inv, prior)
		}
		filtered := inv
		enrollDeparture(t, fw.reg, "d1")
		fw.mustPass(t)
		inv = boxDepartureInventory.Snapshot()
		want := slices.DeleteFunc(slices.Clone(prior.Records), func(h provision.DepartureHost) bool { return h.Host == gone })
		if fw.last.judgeSelected || !inv.Complete || !slices.Equal(inv.Records, want) {
			t.Fatalf("full pass (departure in progress): JudgeSelected %v, %+v\nwant %+v complete", fw.last.judgeSelected, inv, want)
		}
		inventoryEvidence(t, inv, fw.s, fw.before, fw.after)
		if !inv.WalkStartedAt.After(filtered.WalkStartedAt) || inv.SourceReadStartedAt.Before(filtered.SourceReadStartedAt) {
			t.Fatalf("the full pass's evidence is not after the filtered pass's: %+v\nfiltered %+v", inv, filtered)
		}
	})
}

// --- rule 5: replica-watched hosts -----------------------------------------------

// A host the placement or deploy worker holds pending is selected, so the
// observation of its record (which no longer carries an assignment) still
// reaches the worker, which drops the host exactly as today.
func TestReplicaWatchedCoversHeldHosts(t *testing.T) {
	const heldP, heldD = "held-p.example.com", "held-d.example.com"
	type result struct {
		Placement, Deploy []string
		Slots             map[string]int
	}
	run := func(t *testing.T, today bool) result {
		fw := newFilterWorld(t, true, filterRecord{heldP, "hp", "region-b"}, filterRecord{heldD, "hd", "region-b"})
		assigned := provision.Record{Account: fw.acct, App: "hp", Host: heldP, Region: "region-b", CreatedAt: fw.now,
			ReplicaAssignment: &replicas.Assignment{Desired: 1, Revision: 1, Boxes: []string{"box-1"}}}
		pw := &replicaPlacementWorker{box: "box-1", pending: map[string]replicaPlacementWork{heldP: {rec: assigned}}}
		dw := &replicaDeployWorker{box: "box-1", pending: map[string]replicaDeployWork{heldD: {rec: assigned}}}
		fw.cfg.ReplicaWatched = replicaWatched(pw, dw, func() *rollout.Manager { return nil })
		fw.cfg.ReplicaObserved = replicaObserved(pw, dw, nil)
		if today {
			fw.fullPass(t)
		} else {
			fw.mustPass(t)
			if !fw.last.rep.Coverage.Filtered() {
				t.Fatal("fixture: the pass did not filter")
			}
		}
		return result{slices.Sorted(maps.Keys(pw.pending)), slices.Sorted(maps.Keys(dw.pending)), fw.slotReads()}
	}
	today := run(t, true)
	got := run(t, false)
	if len(today.Placement) != 0 || len(today.Deploy) != 0 {
		t.Fatalf("fixture: today the workers keep %v %v", today.Placement, today.Deploy)
	}
	if len(got.Placement) != 0 || len(got.Deploy) != 0 {
		t.Fatalf("filtered pass: the workers still hold %v (placement) %v (deploy)", got.Placement, got.Deploy)
	}
	if got.Slots[heldP] != 1 || got.Slots[heldD] != 1 || got.Slots[filterRemote] != 0 {
		t.Fatalf("filtered pass slot GETs %v: want the held hosts judged and the unrelated remote skipped", got.Slots)
	}

	// The holders, one by one.
	pw := &replicaPlacementWorker{pending: map[string]replicaPlacementWork{"a.example.com": {}}}
	dw := &replicaDeployWorker{pending: map[string]replicaDeployWork{"b.example.com": {}}}
	w := replicaWatched(pw, dw, func() *rollout.Manager { return nil })
	for host, want := range map[string]bool{"a.example.com": true, "b.example.com": true, "c.example.com": false} {
		if w(host) != want {
			t.Errorf("replicaWatched(%s) = %v, want %v", host, !want, want)
		}
	}
	if replicaWatched(nil, nil, func() *rollout.Manager { return nil })("a.example.com") {
		t.Error("no workers: a host is watched")
	}

	// The agent's pass config wires it with the observation.
	isolateReconcileGlobals(t)
	oldP, oldD := armedReplicaPlacement.Load(), armedReplicaDeploy.Load()
	t.Cleanup(func() { armedReplicaPlacement.Store(oldP); armedReplicaDeploy.Store(oldD) })
	armedReplicaPlacement.Store(pw)
	armedReplicaDeploy.Store(nil)
	cfg := BoxProvisionConfig(restartTestRegistry(t), func(string) string { return "" }, nil, nil)
	if cfg.ReplicaObserved == nil || cfg.ReplicaWatched == nil || !cfg.ReplicaWatched("a.example.com") || cfg.ReplicaWatched("c.example.com") {
		t.Fatal("BoxProvisionConfig does not wire ReplicaWatched beside ReplicaObserved")
	}
}

// --- the differential ----------------------------------------------------------

// reconcileAgentAllowedLogs is the agent pass's G2 allowlist: Reconcile's
// own (provision's reconcileAllowedLogs, reader "reconcile"), the per-record
// lines a key the filtered pass skips no longer produces.
var reconcileAgentAllowedLogs = []judgediff.Allowed{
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

func init() { judgediff.Allowances.Register("reconcile-agent", reconcileAgentAllowedLogs) }

// agentFleet is the fleet a hub's fixtures place fleet-labelled records on.
const agentFleet = "f1"

// agentAdmission is the seed's admission: none, a starting box (Reconciled
// not yet observed: rule 10 holds the pass full), or one past startup.
type agentAdmission int

const (
	admissionAbsent agentAdmission = iota
	admissionStarting
	admissionReconciled
)

// agentWorld is one materialized Spec for the agent's reconcile entry.
type agentWorld struct {
	sp        judgediff.Spec
	s         *bucketShapedDirStore
	reg       *registry.Registry
	cfg       provision.ReconcileConfig
	auth      *assetAuthority
	adm       *fixedAdmission
	admMode   agentAdmission
	departure bool
	dep       *agentDeparture
	prior     []provision.DepartureHost
	hasPrior  bool
	pw        *replicaPlacementWorker

	mu       sync.Mutex
	observed map[string][]provision.Record
	holds    []string
	seen     filterPassSeen
}

// hostJudgediffBackend is a fresh bucket-shaped DirStore and the Backend
// judgediff writes it through: Put writes the file under the root (a
// DirStore's ETag is its content's hash), the read hook is DirStore's.
func hostJudgediffBackend(t *testing.T) (judgediff.Backend, *bucketShapedDirStore) {
	t.Helper()
	root := t.TempDir()
	d := release.NewDirStore(root)
	s := newBucketShapedDirStore(d)
	return judgediff.Backend{
		Put: func(key string, body []byte) error {
			p := filepath.Join(root, filepath.FromSlash(key))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			return os.WriteFile(p, body, 0o644)
		},
		SetGetHook: func(h func(string) error) { d.GetHook = h },
	}, s
}

// cleanDepartureSpec is sp with only records a full pass can certify:
// valid bodies at valid hosts, one key per host, a channel, a live slot,
// and HA for every record in the box's region.
// Most departure seeds use it, so their inventory is Complete and the
// controller scans, adopts, refuses and completes rather than only waiting
// for inventory (as every seed with an unusable record does, today too).
func cleanDepartureSpec(sp judgediff.Spec) judgediff.Spec {
	seen := map[string]bool{}
	var recs []judgediff.RecordSpec
	var slots []judgediff.SlotSpec
	for _, r := range sp.Records {
		if r.Body != judgediff.BodyValid || !provision.ValidHostShape(r.Host) || r.Channel == "" || seen[r.Host] {
			continue
		}
		seen[r.Host] = true
		r.Retired, r.Migrating = false, false
		// HA in the box's region: hosts this box may adopt.
		r.HA = r.HA || r.Region == sp.Box.Region
		if r.Incarnation == 0 {
			r.Incarnation = 1
		}
		recs = append(recs, r)
		slots = append(slots, judgediff.SlotSpec{Host: r.Host, Account: r.Account, App: r.App, Incarnation: r.Incarnation, State: provision.SlotLive})
	}
	sp.Records, sp.Slots = recs, slots
	return sp
}

// agentRow is the row a box holds for host: the route the first listed
// valid record there describes, provisioned at the box's region and pool,
// or a bare row when no valid record names the host.
func agentRow(sp judgediff.Spec, host, acct, app string) registry.Route {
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

func newAgentWorld(t *testing.T, sp judgediff.Spec) *agentWorld {
	t.Helper()
	isolateReconcileGlobals(t)
	viewUse.mu.Lock()
	viewUse.last = 0 // every run logs the view's state once, the same way
	viewUse.mu.Unlock()
	sp.Records = slices.Clone(sp.Records)
	if len(sp.Box.FleetOwners) > 0 {
		for i, r := range sp.Records {
			if r.Fleet != "" {
				sp.Records[i].Region, sp.Records[i].Fleet = registry.PlacementTarget(agentFleet), ""
			}
		}
	}
	if sp.DepartureInProgress && sp.Seed%4 != 0 {
		sp = cleanDepartureSpec(sp)
	}
	b, s := hostJudgediffBackend(t)
	judgediff.Materialize(t, sp, b, nil)
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	rows := map[string]registry.Route{}
	for _, r := range sp.Routes {
		if _, dup := rows[r.Host]; dup || !provision.ValidHostShape(r.Host) {
			continue
		}
		rows[r.Host] = agentRow(sp, r.Host, r.Account, r.App)
	}
	for _, h := range slices.Sorted(maps.Keys(rows)) {
		if err := reg.Upsert(rows[h]); err != nil {
			t.Fatalf("row %s: %v", h, err)
		}
	}
	x := &agentWorld{sp: sp, s: s, reg: reg, admMode: agentAdmission(sp.Seed % 3), departure: sp.DepartureInProgress,
		hasPrior: sp.Seed%2 == 1, observed: map[string][]provision.Record{}}
	x.cfg = provision.ReconcileConfig{
		Region: sp.Box.Region, Pools: sp.Box.Pools, DataDir: "/data", Layout: flatLayout,
		Now:       func() time.Time { return sp.Now },
		Judge:     provision.NewLifetimeJudge(),
		Lifetimes: &provision.LifetimeIndex{},
		Hold: func(r provision.Record) (string, string, bool) {
			if r.Move == nil {
				return "", "", false
			}
			return "moving", "op_" + strings.ReplaceAll(r.Host, ".", "_"), true
		},
		HoldWritten: func(host string) { x.mu.Lock(); x.holds = append(x.holds, host); x.mu.Unlock() },
	}
	if len(sp.Box.FleetOwners) > 0 {
		owner := sp.Box.FleetOwners[0]
		x.cfg.FleetOwners = func() (map[string]string, error) { return map[string]string{agentFleet: owner}, nil }
	}
	// The replica placement worker holds the pending hosts (rule 5), with
	// the agent's own wiring of watch and observation.
	x.pw = &replicaPlacementWorker{box: "box-1", pending: map[string]replicaPlacementWork{}}
	for h := range sp.ReplicaPending {
		x.pw.pending[h] = replicaPlacementWork{rec: provision.Record{Host: h, ReplicaAssignment: &replicas.Assignment{Desired: 1, Revision: 1, Boxes: []string{"box-1"}}}}
	}
	x.cfg.ReplicaWatched = replicaWatched(x.pw, nil, func() *rollout.Manager { return nil })
	fan := replicaObserved(x.pw, nil, nil)
	x.cfg.ReplicaObserved = func(r provision.Record) {
		x.mu.Lock()
		x.observed[r.Host] = append(x.observed[r.Host], r)
		x.mu.Unlock()
		fan(r)
	}

	// A prior inventory: a full pass's, published before this one, over a
	// throwaway registry, and then one record deleted from the bucket.
	if x.hasPrior {
		x.priorPass(t)
	}
	if sp.RecordViewArmed {
		armView(t, s)
	} else {
		disarmView(t)
	}
	if x.departure {
		x.dep = newAgentDeparture(t, sp, reg)
	}
	if x.admMode != admissionAbsent {
		x.adm = startingAdmission(t)
		if x.admMode == admissionReconciled {
			x.adm.observe(groupadmission.Facts{Reconciled: true})
		}
	}
	x.auth = newAssetAuthority(func() time.Time { return sp.Now })
	return x
}

func (x *agentWorld) priorPass(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "prior.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	at := x.sp.Now.Add(-time.Hour)
	cfg := provision.ReconcileConfig{Region: x.sp.Box.Region, Pools: x.sp.Box.Pools, DataDir: "/data", Layout: flatLayout,
		Now: func() time.Time { return x.sp.Now }, Judge: provision.NewLifetimeJudge(),
		Departures: boxDepartureInventory.Begin("prior", at, at, true)}
	if err := provision.Reconcile(ctx, x.s, reg, cfg); err != nil {
		t.Fatalf("prior pass: %v", err)
	}
	if err := provision.ReconcileSidecars(ctx, x.s, reg, cfg); err != nil {
		t.Fatalf("prior pass: %v", err)
	}
	x.prior = boxDepartureInventory.Snapshot().Records
	// One record has since been deleted: the last valid one listed.
	for i := len(x.sp.Records) - 1; i >= 0; i-- {
		if r := x.sp.Records[i]; r.Body == judgediff.BodyValid && provision.ValidHostShape(r.Host) {
			if err := x.s.Delete(ctx, r.Key()); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
}

// agentOutcome is everything one pass through the agent's entry decided.
type agentOutcome struct {
	err           string
	judgeSelected bool
	rows          []registry.Route
	life          map[string]string
	complete      map[string]bool
	confirmed     map[string]time.Time // assetAuthority's records confirmed times
	evidence      string               // the inventory's time evidence, by provenance (inventoryEvidence)
	holds         []string
	observed      map[string][]provision.Record
	pending       []string // the placement worker's after the pass
	facts         groupadmission.Facts
	admitted      bool
	hosting       bool
	inventory     provision.InventorySnapshot
	dep           departureOutcome // the departure controller's run, departure seeds only
	cov           provision.Coverage
	departure     bool
	admMode       agentAdmission
	hasPrior      bool
	prior         []provision.DepartureHost
	watched       map[string]bool
}

func (x *agentWorld) pass(t *testing.T) agentOutcome {
	t.Helper()
	ctx := context.Background()
	reconcilePassDone = func(sel bool, rep provision.ReconcileReport) { x.seen = filterPassSeen{sel, rep} }
	before := time.Now()
	err := reconcileSerializedAuth(ctx, x.s, x.reg, x.cfg, nil, x.auth)
	after := time.Now()
	out := agentOutcome{err: fmt.Sprint(err), judgeSelected: x.seen.judgeSelected, cov: x.seen.rep.Coverage,
		complete: maps.Clone(x.seen.rep.Complete), departure: x.departure, admMode: x.admMode, hasPrior: x.hasPrior,
		prior: x.prior, watched: x.sp.ReplicaPending}
	rows, lerr := x.reg.List()
	if lerr != nil {
		t.Fatal(lerr)
	}
	slices.SortFunc(rows, func(a, b registry.Route) int { return strings.Compare(a.Host, b.Host) })
	for i := range rows {
		rows[i].CreatedAt = 0 // the registry's wall clock at insert
	}
	out.rows = rows
	out.life = map[string]string{}
	for _, r := range x.sp.Records {
		if e, ok := x.cfg.Lifetimes.Lookup(r.Host); ok {
			out.life[r.Host] = fmt.Sprintf("%+v", e)
		}
	}
	x.auth.mu.Lock()
	out.confirmed = maps.Clone(x.auth.records)
	x.auth.mu.Unlock()
	for app, at := range out.confirmed {
		// The pass's start, from the authority's fixed clock.
		if !at.Equal(x.sp.Now) {
			t.Errorf("asset authority confirmed %s at %v, want the pass start %v", app, at, x.sp.Now)
		}
	}
	x.mu.Lock()
	out.holds = slices.Sorted(slices.Values(x.holds))
	out.observed = maps.Clone(x.observed)
	x.mu.Unlock()
	x.pw.mu.Lock()
	out.pending = slices.Sorted(maps.Keys(x.pw.pending))
	x.pw.mu.Unlock()
	if x.adm != nil {
		x.adm.tick(ctx)
		out.facts, out.admitted, out.hosting = x.adm.state.Facts(), x.adm.TenantAdmitted(), x.adm.health.Hosting()
	}
	out.inventory = boxDepartureInventory.Snapshot()
	out.evidence = inventoryEvidence(t, out.inventory, x.s, before, after)
	if x.dep != nil {
		out.dep = x.dep.run(t, out.inventory.Generation)
	}
	return out
}

// canonicalHosts sorts departure hosts by every field, so two inventories
// compare as sets (the inventory sorts by host only).
func canonicalHosts(hs []provision.DepartureHost) []provision.DepartureHost {
	hs = slices.Clone(hs)
	slices.SortFunc(hs, func(a, b provision.DepartureHost) int {
		return strings.Compare(fmt.Sprintf("%+v", a), fmt.Sprintf("%+v", b))
	})
	return hs
}

// filteredInventory is what a filtered pass publishes, computed from the
// full pass's snapshot (plan R1-4): the selected instance records (the full
// pass's, less the keys the filtered pass skipped), the sidecars, and every
// record of the prior snapshot whose host neither family names.
func filteredInventory(full provision.InventorySnapshot, prior []provision.DepartureHost, skipped map[string]bool) []provision.DepartureHost {
	var keep []provision.DepartureHost
	named := map[string]bool{}
	for _, h := range full.Records {
		if h.Kind == provision.SidecarKind || !skipped[provision.RecordKey(h.Account, h.App, h.Host)] {
			keep = append(keep, h)
			named[h.Host] = true
		}
	}
	for _, h := range prior {
		if !named[h.Host] {
			keep = append(keep, h)
		}
	}
	return canonicalHosts(keep)
}

// Equal: the agent's filtered pass decides exactly what the full one did;
// it filters only with no departure in progress and admission past its
// Reconciled fact (rules 9 and 10), and then its inventory is the filtered
// one, never Complete.
func (off agentOutcome) Equal(o judgediff.Outcome) error {
	on := o.(agentOutcome)
	var diffs []string
	check := func(what string, a, b any) {
		if !reflect.DeepEqual(a, b) {
			diffs = append(diffs, fmt.Sprintf("%s:\n    off %+v\n    on  %+v", what, a, b))
		}
	}
	mayFilter := !on.departure && on.admMode != admissionStarting
	if off.judgeSelected != mayFilter || on.judgeSelected != mayFilter {
		diffs = append(diffs, fmt.Sprintf("JudgeSelected off %v on %v, want %v (departure %v, admission %d)", off.judgeSelected, on.judgeSelected, mayFilter, on.departure, on.admMode))
	}
	if !mayFilter && on.cov.Filtered() {
		diffs = append(diffs, fmt.Sprintf("a pass filtered with departure %v and admission %d", on.departure, on.admMode))
	}
	check("error", off.err, on.err)
	check("rows", off.rows, on.rows)
	check("lifetime index", off.life, on.life)
	check("report Complete", off.complete, on.complete)
	check("asset authority confirmations", off.confirmed, on.confirmed)
	check("HoldWritten", off.holds, on.holds)
	check("replica placement pending", off.pending, on.pending)
	check("admission facts", off.facts, on.facts)
	check("admitted", off.admitted, on.admitted)
	check("hosting", off.hosting, on.hosting)
	check("inventory time evidence", off.evidence, on.evidence)
	check("departure controller", off.dep, on.dep)
	want := map[string][]provision.Record{}
	for h, v := range off.observed {
		if !on.cov.SkippedHosts[h] {
			want[h] = v
		}
	}
	check("ReplicaObserved (judged hosts)", want, on.observed)
	for h := range on.watched {
		if on.cov.SkippedHosts[h] {
			diffs = append(diffs, fmt.Sprintf("replica-watched host %s skipped", h))
		}
	}
	if on.cov.Filtered() {
		check("filtered inventory", filteredInventory(off.inventory, on.prior, on.cov.Skipped), canonicalHosts(on.inventory.Records))
		if on.inventory.Complete {
			diffs = append(diffs, "a filtered pass published a Complete inventory")
		}
	} else {
		check("inventory", canonicalHosts(off.inventory.Records), canonicalHosts(on.inventory.Records))
		check("inventory Complete", off.inventory.Complete, on.inventory.Complete)
	}
	if len(diffs) > 0 {
		return fmt.Errorf("%s", strings.Join(diffs, "\n  "))
	}
	return nil
}

func agentDiffOptions() judgediff.Options {
	o := judgediff.DefaultOptions()
	o.Regions = []string{"region-a", "region-b", "region-c"}
	o.Pools = []string{"", "hapair"}
	o.Apps = 4
	o.RouteRow = 0.15
	o.DuplicateHost = 0.15
	o.Journal = 0
	o.ReplicaPending = 0.1
	o.Departure = 0.3
	o.RecordViewArmed = 0.7
	o.Snapshot, o.Release, o.OrphanRun, o.OrphanGrant = 0, 0, 0, 0
	return o
}

// The agent's reconcile entry, filtered against the filter forced off,
// across departures on and off, admission absent, starting and past
// startup, and with and without a prior inventory (spec §4).
func TestReconcileSerializedJudgeSelectionDifferential(t *testing.T) {
	var mu sync.Mutex
	filtered, gated, retained := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	completed, held, paged, unresolved := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	t.Cleanup(func() {
		n := len(judgediff.Seeds(t))
		t.Logf("%d of %d seeds filtered (%d over a prior inventory), %d held full by a departure or startup admission", len(filtered), n, len(retained), len(gated))
		t.Logf("departures: %d completed, %d held (%d with an unresolved host), %d paged", len(completed), len(held), len(unresolved), len(paged))
		// The departure outcomes need the full seed count to all appear.
		few := n >= 100 && (len(completed) == 0 || len(held) == 0 || len(unresolved) == 0)
		if n > 1 && (len(filtered) < n/4 || len(gated) < n/4 || len(retained) == 0 || few) {
			t.Errorf("the seeds exercise too little: %d filtered, %d gated of %d", len(filtered), len(gated), n)
		}
	})
	judgediff.Run(t, "reconcile-agent", agentDiffOptions(), func(t *testing.T, sp judgediff.Spec, on bool) (judgediff.Outcome, provision.Coverage) {
		x := newAgentWorld(t, sp)
		out := x.pass(t)
		if on && sp.FailSlots != nil {
			mu.Lock()
			if out.cov.Filtered() {
				filtered[sp.Seed] = true
				if out.hasPrior {
					retained[sp.Seed] = true
				}
			}
			if out.departure || out.admMode == admissionStarting {
				gated[sp.Seed] = true
			}
			if out.departure {
				switch {
				case out.dep.Departure.Phase == "complete" && out.dep.EdgesGone:
					completed[sp.Seed] = true
				default:
					held[sp.Seed] = true
				}
				if len(out.dep.Pages) > 0 {
					paged[sp.Seed] = true
				}
				if len(out.dep.Refused) > 0 {
					unresolved[sp.Seed] = true
				}
			}
			mu.Unlock()
		}
		return out, out.cov
	})
}

// --- the departure controller in the differential -----------------------------

// agentDeparture is a departure seed's controller, built identically in
// every run of the seed: the same departure and evidence time, a clock
// that starts at the Spec's and steps 301 s a pass, and a lock reader
// whose answer for each host is a function of the host and seed only. The
// controller reads the world's registry and the agent's departure
// inventory (departureInventorySnapshot, as production wires it).
type agentDeparture struct {
	c     *Controller
	d     registry.HADeparture
	reg   *registry.Registry
	store *release.DirStore // the departed box's edges file
	now   time.Time
	locks *agentLocks

	mu      sync.Mutex
	pages   []string
	logs    []string
	adopted []string
	refused []string
}

// departureOutcome is what the controller did over five scan passes.
type departureOutcome struct {
	Fresh     bool // the inventory was FreshAfter the evidence before the first pass
	Passes    []string
	Departure registry.HADeparture
	Scan      registry.HADepartureScan // InventoryGeneration by provenance
	EdgesGone bool
	Pages     []string
	Logs      []string
	Adopted   []string
	Refused   []string // adoptions the importer refused: hosts left unresolved
}

// agentLocks is the departed box's lock bucket as the controller reads it.
// Per host (lockKind): no lock; the dead box's released marker; the dead
// box's own HA lock, expired; another box's lock. An adoption replaces the
// view with this box's marker, as a real one would.
type agentLocks struct {
	mu       sync.Mutex
	seed     int64
	views    map[string]hafresh.View
	ref, iid string
	expired  time.Time
	// adoptable, when set, limits the dead box's locks to hosts this box
	// can adopt (CanAdopt), so the departure can complete.
	adoptable func(provision.DepartureHost) bool
}

func (l *agentLocks) kind(host string) uint32 {
	h := fnv.New32a()
	fmt.Fprintf(h, "%d/%s", l.seed, host)
	k := h.Sum32() % 5
	if l.adoptable != nil && (k == 1 || k == 2) {
		if rec, ok := l.record(host); !ok || !l.adoptable(rec) {
			return 0
		}
	}
	return k
}

// record is host's entry in the agent's departure inventory.
func (l *agentLocks) record(host string) (provision.DepartureHost, bool) {
	for _, h := range boxDepartureInventory.Snapshot().Records {
		if h.Host == host {
			return h, true
		}
	}
	return provision.DepartureHost{}, false
}

// lifetime is host's lifetime in the agent's departure inventory: the
// dead box's lock names the lifetime it held.
func (l *agentLocks) lifetime(host string) string {
	if h, ok := l.record(host); ok {
		return h.Lifetime
	}
	return "unknown"
}

func (l *agentLocks) ReadLock(_ context.Context, _, prefix string) (hafresh.View, error) {
	l.mu.Lock()
	v, ok := l.views[prefix]
	l.mu.Unlock()
	if ok {
		return v, nil
	}
	switch l.kind(prefix) {
	case 1:
		m := hafresh.Marker{V: 1, Box: l.ref, IID: l.iid, Lifetime: l.lifetime(prefix)}
		return hafresh.View{ETag: "dead", Lock: hafresh.Lock{Generation: 1, ExpiresAt: time.Unix(0, 0), Owner: hafresh.MarkerOwner(m), Release: &m}}, nil
	case 2:
		return hafresh.View{ETag: "held", Lock: hafresh.Lock{Generation: 1, ExpiresAt: l.expired, Owner: hafresh.OwnerFor(hafresh.Self{Ref: l.ref, IID: l.iid}, 1, true)}}, nil
	case 3:
		return hafresh.View{ETag: "other", Lock: hafresh.Lock{Generation: 1, ExpiresAt: l.expired, Owner: hafresh.OwnerFor(hafresh.Self{Ref: "box-other", IID: "i-0fedcba987654321f"}, 1, true)}}, nil
	}
	return hafresh.View{Absent: true}, nil
}

func newAgentDeparture(t *testing.T, sp judgediff.Spec, reg *registry.Registry) *agentDeparture {
	t.Helper()
	const account, iid = "111122223333", "i-1123456789abcdef0"
	ref := groupReferenceOf(account, iid)
	scope := hadeparture.Scope{CloudRegion: "eu-west-1", Placement: sp.Box.Region, DataBucket: "data", SecretsKeyFP: "fp"}
	x := &agentDeparture{reg: reg, store: release.NewDirStore(t.TempDir()), now: sp.Now,
		locks: &agentLocks{seed: sp.Seed, views: map[string]hafresh.View{}, ref: ref, iid: iid, expired: sp.Now.Add(-2 * time.Hour)}}
	x.d = registry.HADeparture{Departure: hadeparture.Departure{ID: "dead", Box: hadeparture.Box{Ref: ref, InstanceID: iid, Account: account, Scope: scope},
		ObservedAt: sp.Now.Add(-time.Hour), EdgesKey: "control/edges/" + ref + ".json"}, ProofKey: "proof", ProofDigest: "digest"}
	body, _ := json.Marshal(map[string]string{"box": ref})
	var err error
	if x.d.EdgesETag, err = x.store.Put(t.Context(), x.d.EdgesKey, body, ""); err != nil {
		t.Fatal(err)
	}
	if err = reg.EnrollDeparture(t.Context(), x.d, ""); err != nil {
		t.Fatal(err)
	}
	// Odd seeds' importer refuses a third of the hosts: those stay
	// unresolved and the departure is held.
	refuse := func(host string) bool {
		h := fnv.New32a()
		fmt.Fprintf(h, "adopt/%s", host)
		return sp.Seed%2 == 1 && h.Sum32()%3 == 0
	}
	self := hadeparture.Box{Ref: "self", InstanceID: "i-0123456789abcdef0", Account: account, Scope: scope}
	policy := LocalPolicy{Scope: scope, Pools: sp.Box.Pools}
	if sp.Seed%3 == 0 {
		x.locks.adoptable = func(h provision.DepartureHost) bool { return CanAdopt(h, policy) }
	}
	x.c = &Controller{cfg: DepartureConfig{
		Registry: reg, Self: self,
		Inventory: func() provision.InventorySnapshot { return departureInventorySnapshot(boxDepartureInventory) },
		Policy:    func() LocalPolicy { return policy },
		Now:       func() time.Time { return x.now },
		Logf: func(f string, args ...any) {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.logs = append(x.logs, fmt.Sprintf(f, args...))
		},
		OpenStore:         func(context.Context) (release.Store, error) { return x.store, nil },
		NewReader:         func(context.Context, string) (DepartureLockReader, error) { return x.locks, nil },
		Prefix:            func(h string) string { return h },
		ValidateSuccessor: func(context.Context, string, string) (bool, error) { return true, nil },
		Page: func(_ context.Context, d registry.HADeparture, hosts []provision.DepartureHost) error {
			var names []string
			for _, h := range hosts {
				names = append(names, h.Host)
			}
			x.mu.Lock()
			defer x.mu.Unlock()
			x.pages = append(x.pages, fmt.Sprintf("page %s %v", d.ID, names))
			return nil
		},
		PageIdentity: func(_ context.Context, h registry.HAPendingTermination, code string) error {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.pages = append(x.pages, fmt.Sprintf("identity %s %s", h.IID, code))
			return nil
		},
	}, evidence: map[string]bool{"dead": true}}
	x.c.cfg.Adopt = func(_ context.Context, h provision.DepartureHost, _ registry.HADeparture, v hafresh.View) (activator.AdoptResult, error) {
		if refuse(h.Host) {
			x.mu.Lock()
			x.refused = append(x.refused, h.Host)
			x.mu.Unlock()
			return activator.Deferred, errors.New("agent departure fixture: adoption refused")
		}
		v.ETag = "adopted"
		v.Lock.Generation++
		m := hafresh.Marker{V: 1, Box: self.Ref, IID: self.InstanceID, Lifetime: h.Lifetime}
		v.Lock.Release, v.Lock.ExpiresAt, v.Lock.Owner = &m, time.Unix(0, 0), hafresh.MarkerOwner(m)
		x.locks.mu.Lock()
		x.locks.views[h.Host] = v
		x.locks.mu.Unlock()
		x.mu.Lock()
		x.adopted = append(x.adopted, h.Host)
		x.mu.Unlock()
		return activator.Adopted, nil
	}
	return x
}

// run drives five scan passes after the reconcile pass and returns what
// the controller did. generation is the pass's inventory Generation, which
// comes from the run's own clock: it is reported by provenance.
func (x *agentDeparture) run(t *testing.T, generation string) departureOutcome {
	t.Helper()
	var out departureOutcome
	out.Fresh = x.c.cfg.Inventory().FreshAfter(x.d.ObservedAt)
	for range 5 {
		worked, err := x.c.ScanPass(t.Context())
		out.Passes = append(out.Passes, fmt.Sprintf("worked=%v err=%v", worked, err))
		x.now = x.now.Add(301 * time.Second)
	}
	var err error
	if out.Departure, err = x.reg.Departure(t.Context(), x.d.ID); err != nil {
		t.Fatal(err)
	}
	if out.Scan, err = x.reg.DepartureScan(t.Context(), x.d.ID); err != nil {
		t.Fatal(err)
	}
	byProvenance := func(g string) string {
		if g != "" && g == generation {
			return "<this pass's inventory>"
		}
		return g
	}
	out.Scan.InventoryGeneration = byProvenance(out.Scan.InventoryGeneration)
	out.Departure.InventoryGeneration = byProvenance(out.Departure.InventoryGeneration)
	_, _, gerr := x.store.Get(t.Context(), x.d.EdgesKey)
	out.EdgesGone = errors.Is(gerr, os.ErrNotExist)
	x.mu.Lock()
	defer x.mu.Unlock()
	out.Pages, out.Adopted, out.Refused = slices.Clone(x.pages), slices.Clone(x.adopted), slices.Clone(x.refused)
	for _, l := range x.logs {
		if generation != "" {
			l = strings.ReplaceAll(l, generation, "<this pass's inventory>")
		}
		out.Logs = append(out.Logs, departureLatency.ReplaceAllString(l, "latency_ms=<wall clock>"))
	}
	return out
}

// departureLatency is the telemetry lines' latency_ms, measured on the wall
// clock (time.Since in the controller), so it differs between two runs of
// the same seed and decides nothing (Task 9's 200-seed run, seed 103).
var departureLatency = regexp.MustCompile(`latency_ms=\d+`)
