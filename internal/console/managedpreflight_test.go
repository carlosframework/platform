package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Pre-switch-on witnesses for managed fleets 2b-1 Task 1: bounded request
// aliases, the new-ID budget, stale preparation errors, registry reads
// outside the SQL transaction, and retryable enrolment status.

func preflightCount(t *testing.T, s *Store, q string, args ...any) int {
	t.Helper()
	var n int
	if e := s.db.QueryRow(q, args...).Scan(&n); e != nil {
		t.Fatal(e)
	}
	return n
}
func preflightID(prefix string, i int) string { return fmt.Sprintf("%s-%020d", prefix, i) }
func preflightRefusal(t *testing.T, e error, status int) *managedStoreError {
	t.Helper()
	var refusal *managedStoreError
	if !errors.As(e, &refusal) || refusal.Status != status {
		t.Fatalf("want a %d refusal, got %v", status, e)
	}
	return refusal
}

const preflightAliases = `SELECT count(*) FROM managed_request_aliases WHERE op_id=?`

func preflightJoin(t *testing.T, s *Store, r managedRequest, op managedOp, id string) error {
	t.Helper()
	r.RequestID = id
	got, _, existing, e := reserveTest(s, r, managedConfig{})
	if e == nil && (!existing || got.ID != op.ID) {
		t.Fatalf("request %s did not return the open operation: %+v", id, got)
	}
	return e
}

func TestManagedAliasCap(t *testing.T) {
	s, p := managedDB(t)
	c := validManagedConfig()
	r := managedReq("production", "a")
	op, _, _, e := reserveTest(s, r, c)
	if e != nil {
		t.Fatal(e)
	}
	for i := 1; i < managedAliasLimit; i++ {
		if e := preflightJoin(t, s, r, op, preflightID("join", i)); e != nil {
			t.Fatalf("join %d: %v", i, e)
		}
	}
	if n := preflightCount(t, s, preflightAliases, op.ID); n != managedAliasLimit {
		t.Fatalf("aliases=%d, want %d including the original", n, managedAliasLimit)
	}
	if n := preflightCount(t, s, `SELECT count(*) FROM managed_ops`); n != 1 {
		t.Fatalf("operations=%d", n)
	}
	boxes := preflightCount(t, s, `SELECT count(*) FROM managed_boxes`)
	refusal := preflightRefusal(t, preflightJoin(t, s, r, op, preflightID("join", managedAliasLimit)), 429)
	if refusal.OpID != "" {
		t.Fatal("cap refusal carried an operation ID")
	}
	if n := preflightCount(t, s, preflightAliases, op.ID); n != managedAliasLimit {
		t.Fatalf("aliases after cap=%d", n)
	}
	if n := preflightCount(t, s, `SELECT count(*) FROM managed_boxes`); n != boxes {
		t.Fatalf("boxes after cap=%d, want %d", n, boxes)
	}
	for _, id := range []string{r.RequestID, preflightID("join", 1), preflightID("join", managedAliasLimit-1)} {
		if e := preflightJoin(t, s, r, op, id); e != nil {
			t.Fatalf("replay %s at cap: %v", id, e)
		}
	}
	changed := r
	changed.Boxes = 3
	if _, _, _, e := reserveTest(s, changed, c); e != nil {
		preflightRefusal(t, e, 409)
	} else {
		t.Fatal("changed payload replayed")
	}
	changed.RequestID = preflightID("changed", 1)
	if _, _, _, e := reserveTest(s, changed, c); e != nil {
		preflightRefusal(t, e, 409)
	} else {
		t.Fatal("changed payload joined")
	}
	for _, id := range []string{preflightID("foreign", 1), r.RequestID} {
		foreign := r
		foreign.Account, foreign.RequestID = "b", id
		_, _, _, e := reserveTest(s, foreign, c)
		if ref := preflightRefusal(t, e, 409); ref.OpID != "" || strings.Contains(ref.Reason, op.ID) {
			t.Fatal("foreign owner received the operation ID")
		}
	}
	// A database that grew past the cap before it existed keeps every row
	// and replays them, but admits no new alias for the operation.
	for i := 0; i < 6; i++ {
		if _, e := s.db.Exec(`INSERT INTO managed_request_aliases(account,request_id,op_id,payload) VALUES (?,?,?,?)`, r.Account, preflightID("legacy", i), op.ID, managedPayload(r)); e != nil {
			t.Fatal(e)
		}
	}
	preflightRefusal(t, preflightJoin(t, s, r, op, preflightID("join", managedAliasLimit+1)), 429)
	if n := preflightCount(t, s, preflightAliases, op.ID); n != managedAliasLimit+6 {
		t.Fatalf("over-limit rows=%d", n)
	}
	if e := preflightJoin(t, s, r, op, preflightID("legacy", 5)); e != nil {
		t.Fatal(e)
	}
	_, bs, e := s.ManagedFleet(t.Context(), "a", "production")
	if e != nil {
		t.Fatal(e)
	}
	for _, b := range bs {
		next := b
		next.State = "terminated"
		if ok, e := s.AdvanceManagedBox(t.Context(), b, next); e != nil || !ok {
			t.Fatal(ok, e)
		}
	}
	if e := s.FinishManagedOp(t.Context(), op.ID, time.Now()); e != nil {
		t.Fatal(e)
	}
	other, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	for _, id := range []string{r.RequestID, preflightID("join", 1), preflightID("join", managedAliasLimit-1), preflightID("legacy", 0)} {
		replay := r
		replay.RequestID = id
		got, _, existing, e := reserveTest(other, replay, managedConfig{})
		if e != nil || !existing || got.ID != op.ID || got.State != "failed" {
			t.Fatalf("replay %s after closure, reopen and disabled config: %+v %v", id, got, e)
		}
	}

	t.Run("concurrent", func(t *testing.T) {
		s, p := managedDB(t)
		op, _, _, e := reserveTest(s, r, c)
		if e != nil {
			t.Fatal(e)
		}
		for i := 1; i < managedAliasLimit-1; i++ {
			if e := preflightJoin(t, s, r, op, preflightID("join", i)); e != nil {
				t.Fatal(e)
			}
		}
		other, e := Open(p)
		if e != nil {
			t.Fatal(e)
		}
		defer other.Close()
		results := make(chan error, 2)
		var wg sync.WaitGroup
		for i, st := range []*Store{s, other} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				j := r
				j.RequestID = preflightID("race", i)
				_, _, _, e := reserveTest(st, j, managedConfig{})
				results <- e
			}()
		}
		wg.Wait()
		close(results)
		ok := 0
		for e := range results {
			if e == nil {
				ok++
			} else {
				preflightRefusal(t, e, 429)
			}
		}
		if ok != 1 || preflightCount(t, s, preflightAliases, op.ID) != managedAliasLimit {
			t.Fatalf("concurrent joins at %d: successes=%d", managedAliasLimit-1, ok)
		}
	})
}

func TestManagedNewRequestBudget(t *testing.T) {
	for _, door := range []string{"create", "add"} {
		t.Run(door, func(t *testing.T) {
			s := managedAPIFixture(t)
			spy := &managedStorageSpy{Fake: fleetstore.NewFake()}
			s.cfg.ManagedStorage = spy
			body := managedAPIBody("a", 1)
			original := managedAPIReply(t, managedAPICall(s, "create", "abc", "", body))
			fleet, newBody := "", strings.ReplaceAll(strings.ReplaceAll(body, "production", "staging"), strings.Repeat("a", 22), strings.Repeat("n", 22))
			allow := s.allowCreate
			if door == "add" {
				fleet = "production"
				if _, err := s.store.db.Exec(`UPDATE managed_ops SET state='done'`); err != nil {
					t.Fatal(err)
				}
				body = `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`
				original = managedAPIReply(t, managedAPICall(s, "add", "abc", fleet, body))
				// Closed, so a new request ID asks for a new operation.
				if _, err := s.store.db.Exec(`UPDATE managed_ops SET state='done'`); err != nil {
					t.Fatal(err)
				}
				newBody = strings.ReplaceAll(body, strings.Repeat("b", 22), strings.Repeat("n", 22))
				allow = s.allowWrite
			}
			p := Principal{Kind: PrincipalUser, Address: "member@example.com"}
			for allow(p, time.Now()) {
			}
			ops := preflightCount(t, s.store, `SELECT count(*) FROM managed_ops`)
			aliases := preflightCount(t, s.store, `SELECT count(*) FROM managed_request_aliases`)
			boxes := preflightCount(t, s.store, `SELECT count(*) FROM managed_boxes`)
			denied := managedAPICall(s, door, "abc", fleet, newBody)
			if denied.Code != 429 {
				t.Fatalf("new request ID over budget: %d %s", denied.Code, denied.Body)
			}
			if preflightCount(t, s.store, `SELECT count(*) FROM managed_ops`) != ops || preflightCount(t, s.store, `SELECT count(*) FROM managed_request_aliases`) != aliases || preflightCount(t, s.store, `SELECT count(*) FROM managed_boxes`) != boxes {
				t.Fatal("denied request wrote an operation, alias or reservation")
			}
			if n := preflightCount(t, s.store, `SELECT count(*) FROM managed_request_aliases WHERE request_id=?`, strings.Repeat("n", 22)); n != 0 {
				t.Fatal("denied request ID stored")
			}
			reg, _ := openRegistry(s.cfg.Registry)
			if f, err := reg.GetFleet("staging"); err != nil || f != nil {
				t.Fatalf("denied create claimed a name: %+v %v", f, err)
			}
			if calls := s.cfg.ManagedCompute.(*compute.Fake).Calls(); len(calls) != 0 || spy.ensures != 0 || spy.rotations != 0 {
				t.Fatalf("denied request reached providers: %v storage=%d/%d", calls, spy.ensures, spy.rotations)
			}
			retry := managedAPIReply(t, managedAPICall(s, door, "abc", fleet, body))
			if retry.Operation.ID != original.Operation.ID {
				t.Fatal("accepted request ID lost its operation over budget")
			}
		})
	}
}

func TestManagedPreparedErrorCleared(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	ctx := t.Context()
	op, bs, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if e != nil {
		t.Fatal(e)
	}
	if e = s.prepareManagedFleet(ctx, op, bs); e != nil {
		t.Fatal(e)
	}
	opError := func() string {
		t.Helper()
		var v string
		if e := s.store.db.QueryRow(`SELECT error FROM managed_ops WHERE id=?`, op.ID).Scan(&v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	setError := func(v string) {
		t.Helper()
		if _, e := s.store.db.Exec(`UPDATE managed_ops SET error=? WHERE id=?`, v, op.ID); e != nil {
			t.Fatal(e)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if e = s.prepareManagedFleet(cancelled, op, bs); e == nil {
		t.Fatal("cancelled pass reported success")
	}
	if got := opError(); got != "" {
		t.Fatalf("cancelled pass after preparation wrote %q", got)
	}
	setError(errManagedPreparation.Error())
	if e = s.prepareManagedFleet(ctx, op, bs); e != nil {
		t.Fatal(e)
	}
	if got := opError(); got != "" {
		t.Fatalf("already-prepared return kept %q", got)
	}
	setError("managed_partial_failure")
	if e = s.prepareManagedFleet(ctx, op, bs); e != nil || opError() != "managed_partial_failure" {
		t.Fatalf("unrelated error not kept: %v %q", e, opError())
	}
	setError(errManagedPreparation.Error())
	if e = s.RunManagedFleetsPass(ctx, time.Now()); e != nil {
		t.Fatal(e)
	}
	if got := opError(); got != "" {
		t.Fatalf("worker pass kept %q", got)
	}
	// A transient error written after the last preparation pass still
	// cannot survive closure once storage is prepared.
	setError(errManagedPreparation.Error())
	_, bs, e = s.store.ManagedFleet(ctx, op.Account, op.Fleet)
	if e != nil {
		t.Fatal(e)
	}
	for _, b := range bs {
		next := b
		next.State, next.ReadyAt, next.DrainClearCompleted = "ready", time.Now(), true
		if ok, e := s.store.AdvanceManagedBox(ctx, b, next); e != nil || !ok {
			t.Fatal(ok, e)
		}
	}
	if e = s.store.FinishManagedOp(ctx, op.ID, time.Now()); e != nil {
		t.Fatal(e)
	}
	view, e := s.managedFleetView(ctx, op.Account, op.Fleet, nil)
	if e != nil || view.Operation.State != "done" || view.Operation.Outcome != "success" || view.Operation.Error != "" {
		t.Fatalf("completed show: %+v %v", view.Operation, e)
	}
}

// preflightRegistry is a managed registry snapshot source with failure modes.
type preflightRegistry struct {
	account string
	labels  []string
	byo     bool
	err     error
}

func (f preflightRegistry) GetFleetContext(ctx context.Context, name string) (*registry.Fleet, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &registry.Fleet{Name: name, Account: f.account, Managed: !f.byo}, nil
}
func (f preflightRegistry) ListFleetBoxesContext(ctx context.Context, name string) (out []registry.FleetBox, err error) {
	if f.err != nil {
		return nil, f.err
	}
	for _, label := range f.labels {
		out = append(out, registry.FleetBox{Fleet: name, Label: label})
	}
	return out, nil
}

// parkedRegistry blocks one read until released or until its context ends.
type parkedRegistry struct {
	preflightRegistry
	park     string
	entered  chan time.Time
	release  chan struct{}
	returned chan error
}

func (p *parkedRegistry) wait(ctx context.Context) error {
	deadline, _ := ctx.Deadline()
	p.entered <- deadline
	select {
	case <-p.release:
		return nil
	case <-ctx.Done():
		p.returned <- ctx.Err()
		return ctx.Err()
	}
}
func (p *parkedRegistry) GetFleetContext(ctx context.Context, name string) (*registry.Fleet, error) {
	if p.park == "get" {
		if e := p.wait(ctx); e != nil {
			return nil, e
		}
	}
	return p.preflightRegistry.GetFleetContext(ctx, name)
}
func (p *parkedRegistry) ListFleetBoxesContext(ctx context.Context, name string) ([]registry.FleetBox, error) {
	if p.park == "list" {
		if e := p.wait(ctx); e != nil {
			return nil, e
		}
	}
	return p.preflightRegistry.ListFleetBoxesContext(ctx, name)
}

func preflightPrepared(t *testing.T, s *Store, fleet string) {
	t.Helper()
	if _, e := s.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,prepared) VALUES (?,'a','bucket','eu-west-1',1)`, fleet); e != nil {
		t.Fatal(e)
	}
}

func TestManagedRegistryOutsideTransaction(t *testing.T) {
	snap := managedConfigSnapshot{validManagedConfig(), 7}
	for _, call := range []string{"reserve", "allocate"} {
		for _, park := range []string{"get", "list"} {
			for _, end := range []string{"release", "cancel"} {
				t.Run(call+"-"+park+"-"+end, func(t *testing.T) {
					s, _ := managedDB(t)
					r := managedReq("production", "a")
					var opID string
					if call == "allocate" {
						r.Kind = "add"
						op, bs, _, e := reserveTest(s, r, validManagedConfig())
						if e != nil || len(bs) != 0 {
							t.Fatal(bs, e)
						}
						opID = op.ID
						preflightPrepared(t, s, r.Fleet)
					}
					reg := &parkedRegistry{preflightRegistry: preflightRegistry{account: "a"}, park: park, entered: make(chan time.Time, 1), release: make(chan struct{}), returned: make(chan error, 1)}
					s.managedRegistry = reg
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					var once sync.Once
					release := func() { once.Do(func() { close(reg.release) }) }
					var result error
					finished := make(chan struct{})
					t.Cleanup(func() { release(); <-finished })
					start := time.Now()
					go func() {
						defer close(finished)
						if call == "reserve" {
							_, _, _, result = s.ReserveManaged(ctx, r, snap, "deployment", time.Now().UTC(), managedHash)
						} else {
							_, result = s.AllocatePreparedManaged(ctx, opID, snap, "deployment", time.Now().UTC(), managedHash)
						}
					}()
					var deadline time.Time
					select {
					case deadline = <-reg.entered:
					case <-time.After(10 * time.Second):
						t.Fatal("registry was never read")
					}
					if deadline.IsZero() || deadline.Before(start.Add(managedCallTimeout-time.Second)) || deadline.After(time.Now().Add(managedCallTimeout)) {
						t.Errorf("registry read deadline %v after start, want %v", deadline.Sub(start), managedCallTimeout)
					}
					qctx, qcancel := context.WithTimeout(t.Context(), 2*time.Second)
					var n int
					e := s.db.QueryRowContext(qctx, `SELECT count(*) FROM managed_ops`).Scan(&n)
					qcancel()
					if e != nil {
						t.Fatalf("unrelated SELECT waited behind the registry read: %v", e)
					}
					if end == "release" {
						release()
						<-finished
						if result != nil {
							t.Fatal(result)
						}
						if n := preflightCount(t, s, `SELECT count(*) FROM managed_boxes`); n != r.Boxes {
							t.Fatalf("boxes=%d", n)
						}
						return
					}
					cancel()
					<-finished
					if !errors.Is(result, context.Canceled) {
						t.Fatalf("cancelled read = %v", result)
					}
					select {
					case <-reg.returned:
					default:
						t.Fatal("registry read still blocked")
					}
					if n := preflightCount(t, s, `SELECT count(*) FROM managed_boxes`); n != 0 {
						t.Fatalf("partial reservation: %d boxes", n)
					}
					wantOps := 0
					if call == "allocate" {
						wantOps = 1
						var state, opErr string
						if e := s.db.QueryRow(`SELECT state,error FROM managed_ops WHERE id=?`, opID).Scan(&state, &opErr); e != nil || state != "open" || opErr != "" {
							t.Fatalf("cancelled allocation changed the operation: %s %q %v", state, opErr, e)
						}
					}
					if preflightCount(t, s, `SELECT count(*) FROM managed_ops`) != wantOps || preflightCount(t, s, `SELECT count(*) FROM managed_request_aliases`) != wantOps {
						t.Fatal("cancelled reservation left an operation or alias")
					}
				})
			}
		}
	}
}

func TestManagedRegistrySnapshotAllocation(t *testing.T) {
	snap := managedConfigSnapshot{validManagedConfig(), 7}
	now := time.Now().UTC()
	retained := func(t *testing.T, s *Store, label string) {
		t.Helper()
		data, _ := json.Marshal(managedBox{Fleet: "production", Label: label, OpID: "earlier", Account: "a", State: "terminated", ClientToken: "retained-" + label})
		if _, e := s.db.Exec(`INSERT INTO managed_boxes(fleet,label,op_id,account,state,client_token,cloud_id,launch) VALUES ('production',?,'earlier','a','terminated',?,'',?)`, label, "retained-"+label, data); e != nil {
			t.Fatal(e)
		}
	}
	add := managedReq("production", "a")
	add.Kind, add.Boxes = "add", 1
	t.Run("reserve", func(t *testing.T) {
		s, _ := managedDB(t)
		retained(t, s, "box-9")
		preflightPrepared(t, s, "production")
		s.managedRegistry = preflightRegistry{account: "a", labels: []string{"box-8"}}
		_, bs, _, e := s.ReserveManaged(t.Context(), add, snap, "deployment", now, managedHash)
		if e != nil || len(bs) != 1 || bs[0].Label != "box-10" {
			t.Fatal(bs, e)
		}
	})
	t.Run("allocate", func(t *testing.T) {
		s, _ := managedDB(t)
		s.managedRegistry = preflightRegistry{account: "a"}
		op, bs, _, e := s.ReserveManaged(t.Context(), add, snap, "deployment", now, managedHash)
		if e != nil || len(bs) != 0 {
			t.Fatal(bs, e)
		}
		retained(t, s, "box-9")
		preflightPrepared(t, s, "production")
		s.managedRegistry = preflightRegistry{account: "a", labels: []string{"box-8"}}
		bs, e = s.AllocatePreparedManaged(t.Context(), op.ID, snap, "deployment", now, managedHash)
		if e != nil || len(bs) != 1 || bs[0].Label != "box-10" {
			t.Fatal(bs, e)
		}
	})
	for _, mode := range []string{"error", "foreign", "byo"} {
		reg := preflightRegistry{account: "a"}
		switch mode {
		case "error":
			reg.err = errors.New("registry unavailable")
		case "foreign":
			reg.account = "other"
		case "byo":
			reg.byo = true
		}
		t.Run("reserve-"+mode, func(t *testing.T) {
			s, _ := managedDB(t)
			preflightPrepared(t, s, "production")
			s.managedRegistry = reg
			_, _, _, e := s.ReserveManaged(t.Context(), add, snap, "deployment", now, managedHash)
			if e == nil {
				t.Fatal("reserved without a usable registry snapshot")
			}
			if mode != "error" {
				preflightRefusal(t, e, 409)
			}
			if preflightCount(t, s, `SELECT count(*) FROM managed_ops`)+preflightCount(t, s, `SELECT count(*) FROM managed_request_aliases`)+preflightCount(t, s, `SELECT count(*) FROM managed_boxes`) != 0 {
				t.Fatal("refused reservation wrote rows")
			}
		})
		t.Run("allocate-"+mode, func(t *testing.T) {
			s, _ := managedDB(t)
			s.managedRegistry = preflightRegistry{account: "a"}
			op, _, _, e := s.ReserveManaged(t.Context(), add, snap, "deployment", now, managedHash)
			if e != nil {
				t.Fatal(e)
			}
			preflightPrepared(t, s, "production")
			s.managedRegistry = reg
			if bs, e := s.AllocatePreparedManaged(t.Context(), op.ID, snap, "deployment", now, managedHash); e == nil || len(bs) != 0 {
				t.Fatal("allocated without a usable registry snapshot", bs)
			}
			var state string
			if e := s.db.QueryRow(`SELECT state FROM managed_ops WHERE id=?`, op.ID).Scan(&state); e != nil || state != "open" || preflightCount(t, s, `SELECT count(*) FROM managed_boxes`) != 0 {
				t.Fatalf("refused allocation: state=%s %v", state, e)
			}
		})
	}
	for _, call := range []string{"reserve", "allocate"} {
		t.Run("account-quota-"+call, func(t *testing.T) {
			s, p := managedDB(t)
			other, e := Open(p)
			if e != nil {
				t.Fatal(e)
			}
			defer other.Close()
			c := validManagedConfig()
			c.Ceiling = 3
			limited := managedConfigSnapshot{c, 7}
			stores := []*Store{s, other}
			ids := make([]string, 2)
			for i, fleet := range []string{"one", "two"} {
				stores[i].managedRegistry = preflightRegistry{account: "a"}
				if call == "allocate" {
					r := managedReq(fleet, "a")
					r.Kind, r.RequestID = "add", preflightID("quota", i)
					op, _, _, e := s.ReserveManaged(t.Context(), r, limited, "deployment", now, managedHash)
					if e != nil {
						t.Fatal(e)
					}
					ids[i] = op.ID
					preflightPrepared(t, s, fleet)
				}
			}
			errs := make(chan error, 2)
			var wg sync.WaitGroup
			for i, fleet := range []string{"one", "two"} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					var e error
					if call == "reserve" {
						r := managedReq(fleet, "a")
						r.RequestID = preflightID("quota", i)
						_, _, _, e = stores[i].ReserveManaged(context.Background(), r, limited, "deployment", now, managedHash)
					} else {
						_, e = stores[i].AllocatePreparedManaged(context.Background(), ids[i], limited, "deployment", now, managedHash)
					}
					errs <- e
				}()
			}
			wg.Wait()
			close(errs)
			ok := 0
			for e := range errs {
				if e == nil {
					ok++
				} else {
					preflightRefusal(t, e, 409)
				}
			}
			if ok != 1 || preflightCount(t, s, `SELECT count(*) FROM managed_boxes WHERE state!='terminated'`) != 2 {
				t.Fatalf("account quota across fleets: successes=%d", ok)
			}
		})
	}
}

func TestManagedEnrolRetryStatus(t *testing.T) {
	for _, failure := range []string{"history", "history-cas", "registry"} {
		t.Run(failure, func(t *testing.T) {
			s, _, token, _ := enrolFixture(t)
			setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeActive})
			reg, _ := openRegistry(s.cfg.Registry)
			probe := &enrolHistoryStore{Store: s.cfg.Releases, t: t, reg: reg}
			s.cfg.Releases = probe
			registryPath := s.cfg.Registry
			switch failure {
			case "history":
				probe.fail = errors.New("private storage error")
			case "history-cas":
				probe.fail = release.ErrCASConflict
			case "registry":
				s.cfg.Registry = filepath.Join(t.TempDir(), "missing", "registry.db")
			}
			w := enrolHTTP(s, enrolBody(token))
			if w.Code != 503 || w.Header().Get("Retry-After") != "5" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("transient refusal: %d %v %s", w.Code, w.Header(), w.Body)
			}
			for _, private := range []string{"private storage error", token, s.cfg.Registry, registryPath} {
				if strings.Contains(w.Body.String(), private) {
					t.Fatalf("retry body leaked %q", private)
				}
			}
			b := workerBox(t, s)
			var delivered string
			if e := s.store.db.QueryRow(`SELECT delivered_key_id FROM managed_fleet_storage`).Scan(&delivered); e != nil {
				t.Fatal(e)
			}
			if bs, _ := reg.ListFleetBoxes(b.Fleet); !b.EnrolUsedAt.IsZero() || b.EnrolDrainStart != 0 || len(bs) != 0 || delivered != "" {
				t.Fatalf("retryable refusal consumed the token: used=%v active=%d delivered=%q", b.EnrolUsedAt, len(bs), delivered)
			}
			probe.fail = nil
			s.cfg.Registry = registryPath
			if w = enrolHTTP(s, enrolBody(token)); w.Code != 200 {
				t.Fatalf("repaired backend: %d %s", w.Code, w.Body)
			}
			replay := enrolHTTP(s, enrolBody(token))
			unknown := enrolHTTP(s, enrolBody(strings.Repeat("b", 64)))
			if replay.Code != 403 || unknown.Code != 403 || replay.Body.String() != unknown.Body.String() || replay.Header().Get("Retry-After") != "" {
				t.Fatalf("used/unknown refusals differ: %d %s / %d %s", replay.Code, replay.Body, unknown.Code, unknown.Body)
			}
		})
	}
	t.Run("permanent", func(t *testing.T) {
		for _, mode := range []string{provision.HostsModeInvalidated, "closed"} {
			s, _, token, _ := enrolFixture(t)
			st := provision.HostsState{Mode: mode}
			if mode == "closed" {
				st = provision.HostsState{Mode: provision.HostsModeActive, Closed: []string{"fleet:shop"}}
			}
			setManagedHistory(t, s, st)
			if w := enrolHTTP(s, enrolBody(token)); w.Code != 403 {
				t.Fatalf("%s history: %d", mode, w.Code)
			}
		}
	})
	t.Run("postclaim", func(t *testing.T) {
		s, _, token, _ := enrolFixture(t)
		if _, e := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_sealed=X'00'`); e != nil {
			t.Fatal(e)
		}
		for i := 0; i < 2; i++ {
			if w := enrolHTTP(s, enrolBody(token)); w.Code != 403 || w.Header().Get("Retry-After") != "" {
				t.Fatalf("attempt %d after a post-claim failure: %d", i+1, w.Code)
			}
		}
		if b := workerBox(t, s); b.EnrolUsedAt.IsZero() || b.State != "failed" {
			t.Fatal("post-claim failure not terminal")
		}
	})
	t.Run("claim-write", func(t *testing.T) {
		// A claim write that fails is uncertain: never promise a retry.
		s, _, token, _ := enrolFixture(t)
		if _, e := s.store.db.Exec(`CREATE TRIGGER refuse_claim BEFORE UPDATE OF enrol_used_at ON managed_boxes WHEN OLD.enrol_used_at = 0 AND NEW.enrol_used_at != 0 BEGIN SELECT RAISE(ABORT,'interrupted'); END`); e != nil {
			t.Fatal(e)
		}
		if w := enrolHTTP(s, enrolBody(token)); w.Code != 403 || w.Header().Get("Retry-After") != "" {
			t.Fatalf("failed claim write: %d %v", w.Code, w.Header())
		}
	})
	t.Run("host-claim", func(t *testing.T) {
		s, _, token, _ := enrolFixture(t)
		s.cfg.HostClaim = true
		if w := enrolHTTP(s, enrolBody(token)); w.Code != 409 {
			t.Fatalf("host claim: %d", w.Code)
		}
	})
	t.Run("lookup", func(t *testing.T) {
		s, _, token, now := enrolFixture(t)
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := s.enrolManagedBox(cancelled, managedEnrolRequest{Token: token, DataDirEmpty: true}, now); !errors.Is(err, errManagedEnrolRetryable) {
			t.Fatalf("unreadable lookup = %v", err)
		}
		if b := workerBox(t, s); !b.EnrolUsedAt.IsZero() {
			t.Fatal("unreadable lookup consumed the token")
		}
	})
}
