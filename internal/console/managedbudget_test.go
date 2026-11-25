package console

import (
	"context"
	"database/sql"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Count entry calls, including calls that a closed pool would refuse before SQL
// execution. Install after startup, because reservation requires the raw pool.
type managedSQLCounter struct {
	sqlHandle
	calls int
}

func (c *managedSQLCounter) Exec(q string, a ...any) (sql.Result, error) {
	c.calls++
	return c.sqlHandle.Exec(q, a...)
}
func (c *managedSQLCounter) ExecContext(ctx context.Context, q string, a ...any) (sql.Result, error) {
	c.calls++
	return c.sqlHandle.ExecContext(ctx, q, a...)
}
func (c *managedSQLCounter) Query(q string, a ...any) (*sql.Rows, error) {
	c.calls++
	return c.sqlHandle.Query(q, a...)
}
func (c *managedSQLCounter) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	c.calls++
	return c.sqlHandle.QueryContext(ctx, q, a...)
}
func (c *managedSQLCounter) QueryRow(q string, a ...any) *sql.Row {
	c.calls++
	return c.sqlHandle.QueryRow(q, a...)
}
func (c *managedSQLCounter) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	c.calls++
	return c.sqlHandle.QueryRowContext(ctx, q, a...)
}
func (c *managedSQLCounter) Begin() (*sql.Tx, error) { c.calls++; return c.sqlHandle.Begin() }
func (c *managedSQLCounter) BeginTx(ctx context.Context, o *sql.TxOptions) (*sql.Tx, error) {
	c.calls++
	return c.sqlHandle.BeginTx(ctx, o)
}
func (c *managedSQLCounter) Prepare(q string) (*sql.Stmt, error) {
	c.calls++
	return c.sqlHandle.Prepare(q)
}
func (c *managedSQLCounter) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	c.calls++
	return c.sqlHandle.PrepareContext(ctx, q)
}

func TestManagedIdleBudget(t *testing.T) {
	s := managedAPIFixture(t)
	now := time.Now()
	e2ePass(t, s, now)
	st := &opCountStore{Store: s.cfg.Releases}
	s.cfg.Releases = st
	db := &managedSQLCounter{sqlHandle: s.store.db}
	s.store.db = db
	p := s.cfg.ManagedCompute.(*compute.Fake)
	before := p.Calls()
	for i := 0; i < 100; i++ {
		e2ePass(t, s, now.Add(time.Duration(i)*time.Hour))
	}
	if db.calls != 0 || st.total() != 0 || !reflect.DeepEqual(before, p.Calls()) {
		t.Fatal("idle calls", db.calls, st.snapshot(), p.Calls())
	}
}
func TestManagedSteadyBudget(t *testing.T) {
	for _, n := range []int{1, 10, 100} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, p, now := managedE2E(t, n)
			e2ePass(t, s, now)
			// Seed settled rows to isolate worker cost at scale. End-to-end readiness
			// is covered separately through actual enrolment and six persisted checks.
			for _, b := range e2eBoxes(t, s) {
				next := b
				next.State = "ready"
				next.ReadyAt = now
				next.DrainClearCompleted = true
				if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			e2ePass(t, s, now.Add(time.Minute))
			st := &opCountStore{Store: s.cfg.Releases}
			s.cfg.Releases = st
			db := &managedSQLCounter{sqlHandle: s.store.db}
			s.store.db = db
			before := p.Calls()
			for i := 0; i < 100; i++ {
				e2ePass(t, s, now.Add(time.Duration(i+1)*time.Hour))
			}
			if st.total() != 0 || db.calls != 0 || !reflect.DeepEqual(before, p.Calls()) {
				t.Fatal("steady calls", n, db.calls, st.snapshot(), p.Calls())
			}
		})
	}
}
func TestManagedFollowStoreBudget(t *testing.T) {
	s, _, now := managedE2E(t, 3)
	e2ePass(t, s, now)
	for _, b := range e2eBoxes(t, s) {
		e2eEnrol(t, s, b)
	}
	st := &opCountStore{Store: s.cfg.Releases}
	s.cfg.Releases = st
	for i := 0; i < 100; i++ {
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if len(out.Boxes) != 3 {
			t.Fatal("missing boxes")
		}
	}
	if st.total() != 0 {
		t.Fatal("follow store calls", st.snapshot())
	}
	t.Run("preparation_failure", TestManagedAPIAddPreparation)
	foreign := managedAPICall(s, "show", "other", "production", "")
	absent := managedAPICall(s, "show", "other", "absent", "")
	if foreign.Code != 404 || absent.Code != 404 || foreign.Body.String() != absent.Body.String() {
		t.Fatal("foreign existence disclosure")
	}
}
func TestManagedOpenBudget(t *testing.T) {
	s, p, now := managedE2E(t, 3)
	e2ePass(t, s, now)
	bs := e2eBoxes(t, s)
	for i, b := range bs {
		if i == 0 {
			e2eEnrol(t, s, b)
			continue
		}
		next := b
		next.State = []string{"", "ready", "terminated"}[i]
		next.ReadyAt = now
		next.DrainClearCompleted = true
		if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	st := countReadiness(s)
	before := p.Calls()
	for i := 1; i <= 10; i++ {
		e2ePass(t, s, now.Add(time.Duration(i)*10*time.Second))
	}
	for _, b := range bs[1:] {
		if st.gets["fleets/"+b.Fleet+"/status/boxes/"+b.Label+".json"] != 0 {
			t.Fatal("settled heartbeat read", st.gets)
		}
	}
	if !reflect.DeepEqual(before, p.Calls()) || st.gets["fleets/production/status/boxes/box-1.json"] != 2 {
		t.Fatal("open polling", st.gets, p.Calls())
	}
	t.Run("config_generation", TestManagedConfigGeneration)
}
func TestFleetShowNoProviderCalls(t *testing.T) {
	s, p, now := managedE2E(t, 3)
	e2ePass(t, s, now)
	before := p.Calls()
	for i := 0; i < 3; i++ {
		managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	}
	e2ePage(t, s)
	if !reflect.DeepEqual(before, p.Calls()) {
		t.Fatal("show called compute", p.Calls())
	}
}

// TestManagedPublicationRefreshBudget: a delayed publication re-reads the
// heartbeat at most once a minute, the stable pointer once per due pass, the
// owner record only after the other five pass, and never lists. Matching
// objects and settled boxes read nothing.
func TestManagedPublicationRefreshBudget(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		s, b, now := readyFixture(t)
		st := countReadiness(s)
		st.failPut = true
		b = workerStep(t, s, now)
		st.failPut = false
		beat := "fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json"
		pointer := release.SystemPointerKey("router", "stable")
		owner := release.FleetOwnerKey(b.Account, b.Fleet)
		readyStable(t, s, "v0.35.0")
		st.gets, st.lists = map[string]int{}, 0
		at := now.Add(time.Minute)
		for i := 0; i <= 12; i++ {
			pass := at.Add(time.Duration(i) * 10 * time.Second)
			readyBeatIn(t, st.Store, b, status.Box{Label: b.Label, GeneratedAt: pass, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
			if err := s.RunManagedFleetsPass(context.Background(), pass); err != nil {
				t.Fatal(err)
			}
			due := i/6 + 1
			if st.gets[beat] != due || st.gets[pointer] != due || st.gets[owner] != 0 || st.lists != 0 || st.puts != 1 {
				t.Fatalf("pass %d: %v lists=%d puts=%d", i, st.gets, st.lists, st.puts)
			}
		}
		pass := at.Add(3 * time.Minute)
		readyBeatIn(t, st.Store, b, status.Box{Label: b.Label, GeneratedAt: pass, Metrics: &status.BoxMetrics{Release: "v0.35.0", RootfsReady: true}})
		if err := s.RunManagedFleetsPass(context.Background(), pass); err != nil {
			t.Fatal(err)
		}
		if got := workerBox(t, s); got.State != "ready" || st.gets[owner] != 1 || st.gets[pointer] != 4 || st.puts != 2 {
			t.Fatalf("fresh publication: %+v %v", got, st.gets)
		}
		reads := map[string]int{beat: st.gets[beat], pointer: st.gets[pointer], owner: st.gets[owner]}
		for i := 1; i <= 3; i++ {
			s.wakeManagedFleets()
			if err := s.RunManagedFleetsPass(context.Background(), pass.Add(time.Duration(i)*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		for key, n := range reads {
			if st.gets[key] != n || st.lists != 0 {
				t.Fatal("settled box read readiness", key, st.gets)
			}
		}
	})
	t.Run("matching", func(t *testing.T) {
		s, _, now := readyFixture(t)
		st := countReadiness(s)
		st.failPut = true
		b := workerStep(t, s, now)
		raw, _ := s.managedReadyWire(b)
		if _, err := st.Store.Put(context.Background(), managedReadyKey(b), raw, ""); err != nil {
			t.Fatal(err)
		}
		st.gets, st.lists = map[string]int{}, 0
		if b = workerStep(t, s, now.Add(time.Hour)); b.State != "ready" {
			t.Fatal(b.State)
		}
		for _, key := range []string{"fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json", release.SystemPointerKey("router", "stable"), release.FleetOwnerKey(b.Account, b.Fleet)} {
			if st.gets[key] != 0 || st.lists != 0 {
				t.Fatal("matching recovery read readiness", st.gets)
			}
		}
	})
	t.Run("crash-after-attempt", func(t *testing.T) {
		s, _, now := readyFixture(t)
		st := countReadiness(s)
		st.failPut = true
		b := workerStep(t, s, now)
		st.failPut = false
		// The attempt stamp was written, then the process died before any
		// observation: the old passing checks must not authorize a PUT.
		workerAdvance(t, s, b, func(b *managedBox) { b.LastHeartbeatAt = now.Add(90 * time.Second) })
		extra := s.managedExtra
		s = restartManagedWorker(t, s)
		s.managedExtra = extra
		st.gets, st.puts = map[string]int{}, 0
		b = workerStep(t, s, now.Add(100*time.Second))
		if b.State != "publishing" || st.puts != 0 || st.gets["fleets/"+b.Fleet+"/status/boxes/"+b.Label+".json"] != 0 {
			t.Fatalf("stale passes authorized a PUT: %d %+v", st.puts, b)
		}
		readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: now.Add(150 * time.Second), Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
		if b = workerStep(t, s, now.Add(150*time.Second)); b.State != "ready" || st.puts != 1 {
			t.Fatalf("next allowed attempt: %d %+v", st.puts, b)
		}
	})
}

// managedStorageCount counts every fleet-storage provider call.
type managedStorageCount struct {
	fleetstore.Provisioner
	mu    sync.Mutex
	calls int
}

func (c *managedStorageCount) note() { c.mu.Lock(); c.calls++; c.mu.Unlock() }
func (c *managedStorageCount) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}
func (c *managedStorageCount) EnsureFleetStorage(ctx context.Context, fleet, region string) (fleetstore.FleetStorage, error) {
	c.note()
	return c.Provisioner.EnsureFleetStorage(ctx, fleet, region)
}
func (c *managedStorageCount) FleetCredentials(ctx context.Context, fleet string) (fleetstore.Credentials, error) {
	c.note()
	return c.Provisioner.FleetCredentials(ctx, fleet)
}
func (c *managedStorageCount) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	c.note()
	return c.Provisioner.RotateFleetCredentials(ctx, fleet, keep, delivered)
}

func managedBudgetE2E(t *testing.T, n int) (*Server, *compute.Fake, *managedStorageCount, time.Time) {
	t.Helper()
	s, p, now := managedE2E(t, n)
	storage := &managedStorageCount{Provisioner: s.cfg.ManagedStorage}
	s.cfg.ManagedStorage = storage
	return s, p, storage, now
}

func managedSettle(t *testing.T, s *Server, b managedBox, now time.Time) {
	t.Helper()
	next := b
	next.State, next.ReadyAt, next.DrainClearCompleted = "ready", now, true
	if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

// managedNoInventoryPolling: neither the fake nor any console source asks
// the provider for a deployment inventory or console output.
func managedNoInventoryPolling(t *testing.T, p *compute.Fake) {
	t.Helper()
	if c := p.Calls(); c["ListDeployment"] != 0 || c["ConsoleOutput"] != 0 {
		t.Fatal("background inventory or console-output polling", c)
	}
}

// TestManaged2B1Budget: the request budget of spec §6 with the slice's
// changes in place (delivered-key set, needs-operator, freshness refresh,
// deadline scheduling). Settled fleets cost nothing; follow polls never
// reach the store or a provider; enrolled boxes read at most one heartbeat a
// minute even when woken every few seconds; a delayed publication's refresh
// is counted on its own box only.
func TestManaged2B1Budget(t *testing.T) {
	t.Run("source", func(t *testing.T) {
		outputs := 0
		entries, err := os.ReadDir(".")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				fn, _ := d.(*ast.FuncDecl)
				ast.Inspect(d, func(n ast.Node) bool {
					sel, ok := n.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					// The one console-output read: a box that missed its
					// readiness deadline, inside cleanup (2b-2 Task 6).
					if sel.Sel.Name == "ConsoleOutput" && e.Name() == "managedworker.go" && fn != nil && fn.Name.Name == "recordManagedBreadcrumbs" {
						outputs++
						return true
					}
					if sel.Sel.Name == "ListDeployment" || sel.Sel.Name == "ConsoleOutput" {
						t.Errorf("%s calls %s", e.Name(), sel.Sel.Name)
					}
					return true
				})
			}
		}
		if outputs != 1 {
			t.Errorf("console-output call sites: %d, want 1", outputs)
		}
	})
	for _, n := range []int{1, 10, 100} {
		t.Run(fmt.Sprintf("ready-%d", n), func(t *testing.T) {
			s, p, storage, now := managedBudgetE2E(t, n)
			e2ePass(t, s, now)
			for _, b := range e2eBoxes(t, s) {
				managedSettle(t, s, b, now)
			}
			// A settled fleet that needs an operator, with a delivered-key
			// history, polls nothing either.
			if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_state=?,credential_reason=?`, managedNeedsOperator, managedReasonDeliveredKeyLive); err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.db.Exec(`INSERT INTO managed_fleet_delivered_keys(fleet,account,key_id) VALUES('production','abc','gone-1')`); err != nil {
				t.Fatal(err)
			}
			managedWokenPass(t, s, now.Add(time.Minute))
			st := &opCountStore{Store: s.cfg.Releases}
			s.cfg.Releases = st
			db := &managedSQLCounter{sqlHandle: s.store.db}
			s.store.db = db
			before, ensures := p.Calls(), storage.total()
			for i := 0; i < 100; i++ {
				e2ePass(t, s, now.Add(time.Duration(i+1)*time.Hour))
			}
			if db.calls != 0 || st.total() != 0 || !reflect.DeepEqual(before, p.Calls()) || storage.total() != ensures {
				t.Fatal("idle calls", db.calls, st.snapshot(), p.Calls(), storage.total()-ensures)
			}
			// Woken passes (member operations wake the worker) may use SQL,
			// which needs the raw pool for transactions, but never the store
			// or a provider.
			s.store.db = db.sqlHandle
			for i := 0; i < 10; i++ {
				managedWokenPass(t, s, now.Add(time.Duration(200+i)*time.Hour))
			}
			if st.total() != 0 || !reflect.DeepEqual(before, p.Calls()) || storage.total() != ensures {
				t.Fatal("woken settled calls", st.snapshot(), p.Calls(), storage.total()-ensures)
			}
			managedNoInventoryPolling(t, p)
		})
	}
	t.Run("follow", func(t *testing.T) {
		s, p, storage, now := managedBudgetE2E(t, 3)
		e2ePass(t, s, now)
		for _, b := range e2eBoxes(t, s) {
			e2eEnrol(t, s, b)
		}
		st := &opCountStore{Store: s.cfg.Releases}
		s.cfg.Releases = st
		before, ensures := p.Calls(), storage.total()
		for i := 0; i < 100; i++ {
			out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
			if len(out.Boxes) != 3 || out.Operation == nil || out.Operation.State != "open" {
				t.Fatalf("poll %d: %+v", i, out)
			}
		}
		if st.total() != 0 || !reflect.DeepEqual(before, p.Calls()) || storage.total() != ensures {
			t.Fatal("follow calls", st.snapshot(), p.Calls(), storage.total()-ensures)
		}
		managedNoInventoryPolling(t, p)
	})
	t.Run("enrolled", func(t *testing.T) {
		s, p, storage, now := managedBudgetE2E(t, 3)
		s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pending"}}
		e2ePass(t, s, now)
		bs := e2eBoxes(t, s)
		for _, b := range bs {
			e2eEnrol(t, s, b)
		}
		st := countReadiness(s)
		before, ensures := p.Calls(), storage.total()
		start := now.Add(time.Minute)
		const minutes = 10
		for i := 0; i <= minutes*12; i++ {
			managedWokenPass(t, s, start.Add(time.Duration(i)*5*time.Second))
		}
		for _, b := range bs {
			beat := "fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json"
			if n := st.gets[beat]; n < 1 || n > minutes+1 {
				t.Fatalf("%s: %d heartbeat reads in %d minutes", b.Label, n, minutes)
			}
		}
		if st.lists != 0 || st.puts != 0 || !reflect.DeepEqual(before, p.Calls()) || storage.total() != ensures {
			t.Fatal("enrolled calls", st.lists, st.puts, p.Calls(), storage.total()-ensures)
		}
		managedNoInventoryPolling(t, p)
	})
	t.Run("delayed-publication", func(t *testing.T) {
		s, p, storage, now := managedBudgetE2E(t, 3)
		e2ePass(t, s, now)
		bs := e2eBoxes(t, s)
		e2eEnrol(t, s, bs[0])
		for _, b := range bs[1:] {
			managedSettle(t, s, b, now)
		}
		st := countReadiness(s)
		st.failPut = true
		at := now.Add(time.Minute)
		readyBeatIn(t, st.Store, bs[0], status.Box{Label: bs[0].Label, GeneratedAt: at, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
		managedWokenPass(t, s, at)
		if b := e2eBoxes(t, s)[0]; b.State != "publishing" || st.puts != 1 {
			t.Fatalf("fixture: %+v puts=%d", b, st.puts)
		}
		st.failPut = false
		// The stable release moved on, so refreshed checks never pass and
		// the box stays a delayed publication.
		readyStable(t, s, "v0.35.0")
		st.gets, st.puts, st.lists = map[string]int{}, 0, 0
		before, ensures := p.Calls(), storage.total()
		const minutes = 6
		start := at.Add(time.Minute)
		for i := 0; i <= minutes*6; i++ {
			pass := start.Add(time.Duration(i) * 10 * time.Second)
			readyBeatIn(t, st.Store, bs[0], status.Box{Label: bs[0].Label, GeneratedAt: pass, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
			managedWokenPass(t, s, pass)
		}
		beat := func(b managedBox) int { return st.gets["fleets/"+b.Fleet+"/status/boxes/"+b.Label+".json"] }
		if n := beat(bs[0]); n < 1 || n > minutes+1 {
			t.Fatalf("delayed publication read %d heartbeats in %d minutes", n, minutes)
		}
		for _, b := range bs[1:] {
			if beat(b) != 0 {
				t.Fatalf("settled %s read with the delayed one: %v", b.Label, st.gets)
			}
		}
		if st.puts != 0 || st.lists != 0 || st.gets[release.FleetOwnerKey(bs[0].Account, bs[0].Fleet)] != 0 || !reflect.DeepEqual(before, p.Calls()) || storage.total() != ensures {
			t.Fatal("delayed publication calls", st.puts, st.lists, st.gets, p.Calls(), storage.total()-ensures)
		}
		managedNoInventoryPolling(t, p)
	})
}
