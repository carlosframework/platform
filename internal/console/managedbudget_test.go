package console

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/carlosframework/platform/internal/compute"
	"reflect"
	"testing"
	"time"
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
