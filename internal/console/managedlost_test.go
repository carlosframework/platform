package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Managed fleets 2c-lite Task 7: lost-box confirmation.

// lostCompute is the fake provider with a Lookup that can be made to fail
// (err) or to answer another machine (answer), every call still counted.
type lostCompute struct {
	*compute.Fake
	mu     sync.Mutex
	err    error
	answer *compute.Instance
}

func (c *lostCompute) Lookup(ctx context.Context, region, cloudID string) (compute.Instance, error) {
	a, err := c.Fake.Lookup(ctx, region, cloudID)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.err != nil:
		return compute.Instance{}, c.err
	case c.answer != nil:
		return *c.answer, nil
	}
	return a, err
}

func (c *lostCompute) fail(err error) { c.mu.Lock(); c.err = err; c.mu.Unlock() }

// failPutStore fails the next n Puts of key.
type failPutStore struct {
	release.Store
	mu  sync.Mutex
	key string
	n   int
}

func (f *failPutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	f.mu.Lock()
	fail := key == f.key && f.n > 0
	if fail {
		f.n--
	}
	f.mu.Unlock()
	if fail {
		return "", errors.New("injected put failure")
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}

// lostRig is fleetRig (managed fleet shop of account abc with n ready
// boxes) with app blog placed on the fleet, operator@example.com a system
// operator, a Lookup that can fail, a counting store and every box
// reporting at the rig's start.
type lostRig struct {
	*fleetRig
	c  *lostCompute
	st *removalStore
	t0 time.Time
}

func newLostRig(t *testing.T, n int) *lostRig {
	t.Helper()
	g := &lostRig{fleetRig: newFleetRig(t, n)}
	if err := g.s.store.SetAppPlacement(42, "blog", registry.PlacementTarget("shop")); err != nil {
		t.Fatal(err)
	}
	g.s.cfg.SystemOperators = []string{"operator@example.com"}
	g.c = &lostCompute{Fake: g.p}
	g.s.cfg.ManagedCompute = g.c
	g.st = &removalStore{Store: g.s.cfg.Releases, gets: map[string]int{}, lists: map[string]int{}}
	g.s.cfg.Releases = g.st
	g.t0 = g.now
	for _, b := range g.boxes() {
		g.beat(b.Label, g.t0)
	}
	return g
}

func (g *lostRig) box(label string) managedBox {
	g.t.Helper()
	for _, b := range g.boxes() {
		if b.Label == label {
			return b
		}
	}
	g.t.Fatalf("no box %s", label)
	return managedBox{}
}

// beat writes label's heartbeat generated at (not counted).
func (g *lostRig) beat(label string, at time.Time) {
	g.t.Helper()
	readyBeatIn(g.t, g.st.Store, managedBox{Fleet: "shop", Label: label}, status.Box{Label: label, GeneratedAt: at,
		Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
}

func lostRecordKey(host string) string {
	return provision.RecordsPrefix("abc", "blog") + host + ".json"
}

// record writes blog's record at host labelled to box (not counted).
func (g *lostRig) record(host, box string) {
	g.t.Helper()
	g.recordWith(host, box, func(*provision.Record) {})
}

// recordWith is record with mut applied first.
func (g *lostRig) recordWith(host, box string, mut func(*provision.Record)) {
	g.t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.TrimSuffix(host, ".example.com"), App: "blog", Account: "abc",
		Region: registry.PlacementTarget("shop"), Channel: "edge", CreatedAt: time.Now().UTC(), FleetBox: box}
	mut(&rec)
	raw, err := json.Marshal(rec)
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err = g.st.Store.Put(context.Background(), lostRecordKey(host), raw, ""); err != nil {
		g.t.Fatal(err)
	}
}

// labelOf is the box host's record names.
func (g *lostRig) labelOf(host string) string {
	g.t.Helper()
	raw, _, err := g.st.Store.Get(context.Background(), lostRecordKey(host))
	if err != nil {
		g.t.Fatal(err)
	}
	var rec provision.Record
	if err = json.Unmarshal(raw, &rec); err != nil {
		g.t.Fatal(err)
	}
	return rec.FleetBox
}

func (g *lostRig) row(label string) registry.FleetBox {
	g.t.Helper()
	return managedRegRow(g.t, g.reg, g.box(label))
}

func (g *lostRig) relabel(at time.Time) {
	g.t.Helper()
	if err := g.s.fleetRelabelPass(context.Background(), at); err != nil {
		g.t.Fatal(err)
	}
}

func (g *lostRig) sweep(label string, at time.Time) {
	g.t.Helper()
	g.s.noteManagedLostFromSweep(context.Background(), g.box(label), at)
}

func (g *lostRig) kill(label string) { g.p.SetState(g.box(label).CloudID, compute.StateTerminated) }

func (g *lostRig) lookups() int { return g.p.Calls()["Lookup"] }

func (g *lostRig) beatGets(label string) int {
	g.st.mu.Lock()
	defer g.st.mu.Unlock()
	return g.st.gets["fleets/shop/status/boxes/"+label+".json"]
}

func (g *lostRig) inventoryLists() int {
	g.st.mu.Lock()
	defer g.st.mu.Unlock()
	return g.st.lists[provision.RecordsPrefix("abc", "blog")]
}

// canAddOne reports whether managedAllocate would admit one more box for
// account abc at an account limit equal to its rows not terminated: its
// own count decides, in a transaction that is rolled back.
func (g *lostRig) canAddOne() bool {
	g.t.Helper()
	ctx := context.Background()
	var live int
	if err := g.s.store.db.QueryRow(`SELECT count(*) FROM managed_boxes WHERE state!='terminated'`).Scan(&live); err != nil {
		g.t.Fatal(err)
	}
	snap := managedConfigSnapshot{Config: validManagedConfig(), Generation: 1}
	snap.Config.Ceiling, snap.Config.AccountLimit = 100, live
	rollback := errors.New("rollback")
	var allocErr error
	err := g.s.store.managedTransaction(ctx, func(c *sql.Conn) error {
		op := managedOp{ID: "probe0123456789abcdef0123456789ab", Account: "abc", Fleet: "shop", Requested: 1, Region: "eu-west-1", Size: "large"}
		_, allocErr = managedAllocate(ctx, c, op, snap, "test", time.Now(), managedHash, nil)
		return rollback
	})
	if !errors.Is(err, rollback) {
		g.t.Fatal(err)
	}
	return allocErr == nil
}

// confirmGone calls the confirm-gone door as addr with body.
func confirmGoneDoor(s *Server, addr, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/cli/system/managed-fleets/confirm-gone", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: addr}))
	w := httptest.NewRecorder()
	s.handleAPISystemManagedConfirmGone(w, r)
	return w
}

// confirmGone confirms label gone as an operator who accepts the instances
// the door names as having no saved copy, if it names any (#1969).
func (g *lostRig) confirmGone(label string) *httptest.ResponseRecorder {
	w := confirmGoneDoor(g.s, "operator@example.com", `{"fleet":"shop","label":"`+label+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), codeNoSavedCopy) {
		return w
	}
	return confirmGoneDoor(g.s, "operator@example.com", g.confirmBody(w, label))
}

// confirmBody is the body that accepts what asked, the door's 409, names.
func (g *lostRig) confirmBody(asked *httptest.ResponseRecorder, label string) string {
	g.t.Helper()
	_, accept := unsavedNamed(g.t, asked.Code, asked.Body.String())
	return `{"fleet":"shop","label":"` + label + `",` + accept + `}`
}

// note is show's note for label, as a member reads it.
func (g *lostRig) note(label string) string {
	g.t.Helper()
	out, err := g.s.managedFleetView(context.Background(), "abc", "shop", nil)
	if err != nil {
		g.t.Fatal(err)
	}
	for _, b := range out.Boxes {
		if b.Label == label {
			return b.Note
		}
	}
	g.t.Fatalf("show lists no %s", label)
	return ""
}

func operatorEvents(t *testing.T, s *Server) []string {
	t.Helper()
	evs, err := s.store.Events(OpsAccountID, "platform", 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		if e.Action == "managed-confirm-gone" {
			out = append(out, e.Address+" "+e.Detail)
		}
	}
	return out
}

// wantDetachedClean: label is terminated, detached and revoked, its
// ready object deleted, and no Terminate was ever sent.
func (g *lostRig) wantDetachedClean(label, token string) {
	g.t.Helper()
	b := g.box(label)
	if b.State != "terminated" || !b.TokenRevoked {
		g.t.Fatalf("%s: %s revoked %v", label, b.State, b.TokenRevoked)
	}
	if row := g.row(label); row.Status != "detached" || row.TokenHash == token {
		g.t.Fatalf("registry row: %+v", row)
	}
	if _, _, err := g.st.Store.Get(context.Background(), managedReadyKey(b)); !errors.Is(err, os.ErrNotExist) {
		g.t.Fatal("ready object kept", err)
	}
	if n := g.p.Calls()["Terminate"]; n != 0 {
		g.t.Fatalf("Terminate sent %d times", n)
	}
}

// settle runs a worker pass every ten seconds from at (box-1, box-3 ...
// reporting fresh each time) until done or n passes, and returns the time
// after the last.
func (g *lostRig) settle(at time.Time, n int, fresh []string, done func() bool) time.Time {
	g.t.Helper()
	for i := 0; i < n && !done(); i++ {
		for _, l := range fresh {
			g.beat(l, at)
		}
		g.pass(at)
		at = at.Add(10 * time.Second)
	}
	return at
}

// TestManagedLostEvidence is the exact Lookup's evidence table: only the
// persisted cloud ID observed terminated with the box's tags confirms;
// everything else holds and terminates nothing.
func TestManagedLostEvidence(t *testing.T) {
	t.Run("terminated", func(t *testing.T) {
		g := newLostRig(t, 2)
		g.record("blog-2.example.com", "box-2")
		token := g.row("box-2").TokenHash
		T := g.t0
		g.kill("box-2")
		g.sweep("box-2", T)
		g.pass(T)
		b := g.box("box-2")
		if b.State != "ready" || b.Lost == nil || b.Lost.ConfirmedBy != managedLostByConsole || b.Lost.Evidence != managedLostTerminated || !b.TerminationConfirmed ||
			b.Removal == nil || b.Removal.Reason != managedRemovalLost || b.Removal.By != managedLostByConsole || b.Removal.DrainStart != g.row("box-2").DrainingSince || b.Removal.HoldID != "" {
			t.Fatalf("confirmed: %s %+v %+v", b.State, b.Lost, b.Removal)
		}
		if !g.canAddOne() {
			t.Fatal("a confirmed lost box still counts toward the limit")
		}
		g.beat("box-1", T.Add(10*time.Second))
		g.pass(T.Add(10 * time.Second))
		if g.labelOf("blog-2.example.com") != "box-1" {
			t.Fatal("record not moved")
		}
		g.settle(T.Add(20*time.Second), 6, []string{"box-1"}, func() bool { return g.box("box-2").State == "terminated" })
		g.wantDetachedClean("box-2", token)
		if g.note("box-2") != managedNoteRemoved {
			t.Fatal("show:", g.note("box-2"))
		}
	})
	t.Run("terminated, the confirmation fails", func(t *testing.T) {
		g := newLostRig(t, 2)
		T := g.t0
		g.kill("box-2")
		// A registry row the drain cannot take: SetFleetBoxDraining refuses.
		if err := g.reg.SetFleetBoxStatus("shop", "box-2", "detached"); err != nil {
			t.Fatal(err)
		}
		g.sweep("box-2", T)
		_ = g.s.managedFleetsPass(context.Background(), T)
		b := g.box("box-2")
		if !b.Lost.ConfirmedAt.IsZero() || b.TerminationConfirmed || !b.NextCleanupAt.Equal(T.Add(2*time.Minute)) || g.lookups() != 1 {
			t.Fatalf("failed confirmation: %+v next %s, %d lookups", b.Lost, b.NextCleanupAt, g.lookups())
		}
		for at := T.Add(10 * time.Second); at.Before(T.Add(2 * time.Minute)); at = at.Add(10 * time.Second) {
			_ = g.s.managedFleetsPass(context.Background(), at)
		}
		if g.lookups() != 1 {
			t.Fatalf("%d lookups before the retry", g.lookups())
		}
	})
	t.Run("shutting-down then terminated", func(t *testing.T) {
		g := newLostRig(t, 2)
		T := g.t0
		g.p.SetState(g.box("box-2").CloudID, compute.StateShuttingDown)
		g.sweep("box-2", T)
		g.pass(T)
		if b := g.box("box-2"); b.Lost.Evidence != managedLostShuttingDown || !b.NextCleanupAt.Equal(T.Add(2*time.Minute)) {
			t.Fatalf("shutting down: %+v next %s", b.Lost, b.NextCleanupAt)
		}
		g.pass(T.Add(time.Minute))
		g.kill("box-2")
		g.pass(T.Add(2 * time.Minute))
		if b := g.box("box-2"); b.Lost.ConfirmedAt.IsZero() || g.lookups() != 2 {
			t.Fatalf("not confirmed after %d lookups: %+v", g.lookups(), b.Lost)
		}
	})
	for _, c := range []struct {
		state    compute.State
		evidence string
		n        int
	}{{compute.StateRunning, managedLostRunning, 2}, {compute.StateStopped, managedLostStopped, 2}, {compute.StateRunning, managedLostRunning, 1}} {
		t.Run(fmt.Sprintf("%s on %d boxes", c.state, c.n), func(t *testing.T) {
			g := newLostRig(t, c.n)
			label := fmt.Sprintf("box-%d", c.n)
			T := g.t0
			g.p.SetState(g.box(label).CloudID, c.state)
			g.sweep(label, T)
			g.pass(T)
			b := g.box(label)
			if b.State != "ready" || b.Lost.Evidence != c.evidence || !b.NextCleanupAt.Equal(T.Add(30*time.Minute)) || g.beatGets(label) != 1 || b.Removal != nil || b.TerminationConfirmed {
				t.Fatalf("%s: %+v next %s, %d beat reads", c.state, b.Lost, b.NextCleanupAt, g.beatGets(label))
			}
			// The sweep, not a silent heartbeat, noticed the box: no
			// heartbeat time, so the note opens "found missing at".
			wantNote := "found missing at %s UTC. its machine is still running. its instances move to the fleet's other boxes. the box is kept"
			if c.state == compute.StateStopped {
				wantNote = "found missing at %s UTC. its machine is stopped. its instances move to the fleet's other boxes. the box is kept"
			}
			if g.note(label) != fmt.Sprintf(wantNote, T.UTC().Format("2006-01-02 15:04")) {
				t.Fatal("show:", g.note(label))
			}
			g.pass(T.Add(29 * time.Minute))
			if g.lookups() != 1 {
				t.Fatal("looked up before the half hour")
			}
			// A heartbeat newer than the stamp clears it at the next check.
			g.beat(label, T.Add(30*time.Minute))
			g.pass(T.Add(30 * time.Minute))
			if b := g.box(label); b.Lost != nil || g.lookups() != 2 || g.beatGets(label) != 2 {
				t.Fatalf("not cleared: %+v, %d lookups, %d beat reads", b.Lost, g.lookups(), g.beatGets(label))
			}
			if c := g.p.Calls(); c["Terminate"] != 0 || c["Find"] != 0 {
				t.Fatal("provider calls", c)
			}
		})
	}
	t.Run("not found", func(t *testing.T) {
		g := newLostRig(t, 2)
		T := g.t0
		g.c.fail(os.ErrNotExist)
		g.sweep("box-2", T)
		g.pass(T)
		b := g.box("box-2")
		if b.Lost.Evidence != managedLostNotFound || b.State != "ready" || b.Removal != nil || b.TerminationConfirmed {
			t.Fatalf("not found: %+v", b.Lost)
		}
		if g.canAddOne() {
			t.Fatal("an unconfirmed lost box stopped counting")
		}
		for at := T.Add(10 * time.Second); at.Before(T.Add(24 * time.Hour)); at = at.Add(10 * time.Minute) {
			g.pass(at)
		}
		if g.lookups() != 1 || g.p.Calls()["Terminate"] != 0 {
			t.Fatal("calls after not_found", g.p.Calls())
		}
		if g.note("box-2") != fmt.Sprintf(managedNoteLostNotFound, T.UTC().Format("2006-01-02 15:04")) {
			t.Fatal("show:", g.note("box-2"))
		}
	})
	t.Run("throttled", func(t *testing.T) {
		g := newLostRig(t, 1)
		T := g.t0
		g.c.fail(errors.New("RequestLimitExceeded"))
		g.sweep("box-1", T)
		at := T
		for i, d := range []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute, time.Hour, time.Hour} {
			g.pass(at)
			b := g.box("box-1")
			if b.Lost.Evidence != managedLostLookupFailed || !b.NextCleanupAt.Equal(at.Add(d)) || g.lookups() != i+1 {
				t.Fatalf("lookup %d: %+v next %s (want +%s)", i+1, b.Lost, b.NextCleanupAt.Sub(at), d)
			}
			at = b.NextCleanupAt
		}
		if g.note("box-1") != fmt.Sprintf("found missing at %s UTC. the console is checking its machine", T.UTC().Format("2006-01-02 15:04")) {
			t.Fatal("show:", g.note("box-1"))
		}
	})
	t.Run("tags or machine differ", func(t *testing.T) {
		for _, other := range []string{"tags", "cloud id"} {
			g := newLostRig(t, 2)
			T := g.t0
			b := g.box("box-2")
			g.kill("box-2")
			if other == "tags" {
				id := b.Launch.Identity
				id.Operation = "another-operation"
				g.p.SetIdentity(b.CloudID, id)
			} else {
				g.c.answer = &compute.Instance{CloudID: "i-other", Region: b.Region, Identity: b.Launch.Identity, State: compute.StateTerminated}
			}
			g.sweep("box-2", T)
			g.pass(T)
			b = g.box("box-2")
			if b.Lost.Evidence != managedLostIdentityMismatch || !b.Lost.ConfirmedAt.IsZero() || b.TerminationConfirmed || !b.NextCleanupAt.Equal(T.Add(time.Hour)) {
				t.Fatalf("%s: %+v", other, b.Lost)
			}
			if g.canAddOne() || g.p.Calls()["Terminate"] != 0 {
				t.Fatal(other, ": released or terminated")
			}
		}
	})
	for _, how := range []string{"observed terminated", "not found, then an operator"} {
		t.Run("stopped member removal, "+how, func(t *testing.T) {
			g := newLostRig(t, 2)
			g.record("blog-2.example.com", "box-2")
			token := g.row("box-2").TokenHash
			d := g.t0.UnixNano()
			if _, err := g.reg.SetFleetBoxDraining("shop", "box-2", d); err != nil {
				t.Fatal(err)
			}
			unlock := g.s.lockFleet("shop")
			err := g.s.beginManagedRemovalHeld(context.Background(), g.box("box-2"), managedRemovalMember, "member@example.com", d, nil, g.t0)
			if err == nil {
				err = g.s.stopManagedRemoval(context.Background(), g.box("box-2"), managedStopNoReport, g.t0.Add(15*time.Minute))
			}
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			T := g.t0.Add(20 * time.Minute)
			g.kill("box-2")
			if how != "observed terminated" {
				g.c.fail(os.ErrNotExist)
			}
			g.sweep("box-2", T)
			g.pass(T)
			if how != "observed terminated" {
				if b := g.box("box-2"); b.Lost.Evidence != managedLostNotFound {
					t.Fatalf("not found: %+v", b.Lost)
				}
				g.c.fail(nil)
				g.now = T.Add(time.Minute)
				if w := g.confirmGone("box-2"); w.Code != http.StatusOK {
					t.Fatal(w.Code, w.Body)
				}
			}
			b := g.box("box-2")
			r := b.Removal
			if b.Lost.ConfirmedAt.IsZero() || r.Reason != managedRemovalMember || r.By != "member@example.com" || r.DrainStart != d || r.Stopped != "" || !r.StoppedAt.IsZero() || g.row("box-2").DrainingSince != d {
				t.Fatalf("confirmed: %+v %+v", b.Lost, r)
			}
			g.settle(T.Add(2*time.Minute), 10, []string{"box-1"}, func() bool { return g.box("box-2").State == "terminated" })
			g.wantDetachedClean("box-2", token)
			if g.labelOf("blog-2.example.com") != "box-1" {
				t.Fatal("record not moved")
			}
		})
	}
}

// TestManagedLostRemovalPrecedence: an active removal comes before an
// unconfirmed loss, whatever the loss's schedule.
func TestManagedLostRemovalPrecedence(t *testing.T) {
	g := newLostRig(t, 2)
	T := g.t0
	g.sweep("box-2", T)
	g.pass(T)
	if b := g.box("box-2"); b.Lost.Evidence != managedLostRunning || !b.NextCleanupAt.Equal(T.Add(30*time.Minute)) {
		t.Fatalf("fixture: %+v next %s", b.Lost, b.NextCleanupAt)
	}
	g.beat("box-1", T.Add(time.Minute))
	g.beat("box-2", T.Add(-30*time.Minute))
	g.now = T.Add(time.Minute)
	wantOutcome(t, removeDoor(g.s, "abc", "shop", "box-2", ""), managedRemoveStarted)
	g.pass(T.Add(time.Minute))
	if g.lookups() != 1 || g.hold.sends() != 1 {
		t.Fatalf("lookups %d, hold sends %d: the removal step did not run first", g.lookups(), g.hold.sends())
	}
	if g.note("box-2") == fmt.Sprintf(managedNoteLostRunning, T.UTC().Format("2006-01-02 15:04")) {
		t.Fatal("show names the loss while a removal runs")
	}
}

// TestManagedLostFirstLookupPrompt: the first lookup comes at the first
// worker pass after the suspicion, well inside the hour a terminated
// machine stays visible.
func TestManagedLostFirstLookupPrompt(t *testing.T) {
	g := newLostRig(t, 1)
	T := g.t0
	g.s.managedWorker.mu.Lock()
	gen := g.s.managedWorker.generation
	g.s.managedWorker.mu.Unlock()
	g.sweep("box-1", T)
	g.s.managedWorker.mu.Lock()
	woken := g.s.managedWorker.generation > gen
	g.s.managedWorker.mu.Unlock()
	if !woken || !g.box("box-1").NextCleanupAt.IsZero() {
		t.Fatal("suspicion did not wake the worker")
	}
	g.pass(T.Add(30 * time.Second))
	g.pass(T.Add(50 * time.Second))
	if g.lookups() != 1 {
		t.Fatalf("%d lookups by T+1m", g.lookups())
	}
}

// TestManagedLostOneSurvivor is Review Focus 4: box-2 of two is killed;
// the sweep's suspicion is confirmed before any 20-minute relabel, and the
// confirmed box moves its own records to box-1 before its terminating CAS.
func TestManagedLostOneSurvivor(t *testing.T) {
	setup := func(t *testing.T) (*lostRig, time.Time, string) {
		g := newLostRig(t, 2)
		g.record("blog-a.example.com", "box-2")
		g.record("blog-b.example.com", "box-2")
		token := g.row("box-2").TokenHash
		T := g.t0
		g.kill("box-2")
		g.sweep("box-2", T.Add(5*time.Minute))
		g.beat("box-1", T.Add(6*time.Minute))
		g.pass(T.Add(6 * time.Minute))
		if b := g.box("box-2"); b.Lost.ConfirmedAt.IsZero() || b.State != "ready" {
			t.Fatalf("not confirmed at T+6m: %+v", b.Lost)
		}
		return g, T.Add(6*time.Minute + 10*time.Second), token
	}
	t.Run("moves then detaches", func(t *testing.T) {
		g, at, token := setup(t)
		g.beat("box-1", at)
		g.pass(at)
		b := g.box("box-2")
		if g.labelOf("blog-a.example.com") != "box-1" || g.labelOf("blog-b.example.com") != "box-1" || b.State != "terminating" || b.Removal.DrainedAt.IsZero() {
			t.Fatalf("move step: %s %s, box %s", g.labelOf("blog-a.example.com"), g.labelOf("blog-b.example.com"), b.State)
		}
		g.settle(at.Add(10*time.Second), 6, []string{"box-1"}, func() bool { return g.box("box-2").State == "terminated" })
		g.wantDetachedClean("box-2", token)
		logs := captureLog(t)
		g.relabel(at.Add(time.Minute))
		if strings.Contains(logs.String(), " from box-2 to ") {
			t.Fatal("the relabel pass wrote after the move step:", logs)
		}
	})
	t.Run("restart between the moves and the CAS", func(t *testing.T) {
		g, at, token := setup(t)
		if _, err := g.s.store.db.Exec(`CREATE TRIGGER test_fail_drain BEFORE UPDATE ON managed_boxes WHEN NEW.state='terminating'
BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
			t.Fatal(err)
		}
		g.beat("box-1", at)
		_ = g.s.managedFleetsPass(context.Background(), at)
		if g.labelOf("blog-a.example.com") != "box-1" || g.labelOf("blog-b.example.com") != "box-1" || g.box("box-2").State != "ready" {
			t.Fatal("fixture: records not moved, or the CAS landed")
		}
		if _, err := g.s.store.db.Exec(`DROP TRIGGER test_fail_drain`); err != nil {
			t.Fatal(err)
		}
		fresh := restartManagedWorker(t, g.s)
		fresh.managedHold = g.hold
		g.s = fresh
		logs := captureLog(t)
		g.settle(at.Add(time.Minute), 6, []string{"box-1"}, func() bool { return g.box("box-2").State == "terminated" })
		if strings.Contains(logs.String(), " from box-2 to ") {
			t.Fatal("the fresh server wrote a record again:", logs)
		}
		g.wantDetachedClean("box-2", token)
	})
	t.Run("a failed record write holds the detach", func(t *testing.T) {
		g, at, token := setup(t)
		fail := &failPutStore{Store: g.s.cfg.Releases, key: lostRecordKey("blog-b.example.com"), n: 1}
		g.s.cfg.Releases = fail
		g.beat("box-1", at)
		g.pass(at)
		b := g.box("box-2")
		if b.State != "ready" || b.Lost.ConfirmedAt.IsZero() || b.Removal.MoveChecks != 1 || !b.NextCleanupAt.Equal(at.Add(time.Minute)) || g.row("box-2").Status != "active" {
			t.Fatalf("after the failed write: %s %+v next %s", b.State, b.Removal, b.NextCleanupAt)
		}
		g.beat("box-1", at.Add(time.Minute))
		g.pass(at.Add(time.Minute))
		if g.labelOf("blog-b.example.com") != "box-1" || g.box("box-2").State != "terminating" {
			t.Fatal("retry at +1m did not move it")
		}
		g.settle(at.Add(70*time.Second), 6, []string{"box-1"}, func() bool { return g.box("box-2").State == "terminated" })
		g.wantDetachedClean("box-2", token)
	})
}

// TestManagedLostLastBox: a one-box fleet whose only box dies with a
// labelled record has nowhere to move it: the box is confirmed, stops
// counting and is held, show says to add a box; a box added at the limit
// takes the record once it reports, and only then is the dead box
// detached.
func TestManagedLostLastBox(t *testing.T) {
	g := newLostRig(t, 1)
	g.record("blog-1.example.com", "box-1")
	token := g.row("box-1").TokenHash
	T := g.t0
	g.kill("box-1")
	g.sweep("box-1", T)
	g.pass(T)
	g.pass(T.Add(10 * time.Second))
	b := g.box("box-1")
	if b.State != "ready" || b.Lost.ConfirmedAt.IsZero() || b.Lost.NoBox != 1 || b.Removal.MoveChecks != 1 || g.row("box-1").Status != "active" {
		t.Fatalf("held: %s %+v %+v", b.State, b.Lost, b.Removal)
	}
	if g.note("box-1") != fmt.Sprintf(managedNoteLostNoBox, "shop") {
		t.Fatal("show:", g.note("box-1"))
	}
	if !g.canAddOne() {
		t.Fatal("the confirmed box still counts")
	}
	// boxes add --boxes 1 at an account limit of one box.
	g.s.managed.snapshot.Config.AccountLimit = 1
	r := managedReq("shop", "abc")
	r.Kind, r.Boxes, r.RequestID = "add", 1, strings.Repeat("b", 22)
	if _, _, _, err := g.s.reserveManagedFleet(context.Background(), r); err != nil {
		t.Fatal("add at the limit:", err)
	}
	g.bringUp("box-2", T.Add(time.Minute))
	at := g.settle(T.Add(2*time.Minute), 30, []string{"box-2"}, func() bool { return g.box("box-1").State == "terminated" })
	if g.labelOf("blog-1.example.com") != "box-2" {
		t.Fatal("record not moved to the new box", at)
	}
	g.wantDetachedClean("box-1", token)
}

// bringUp takes the reserved box label to ready, as newFleetRig does.
func (g *lostRig) bringUp(label string, at time.Time) {
	g.t.Helper()
	ctx := context.Background()
	g.pass(at)
	b := g.box(label)
	next := b
	next.State, next.EnrolDrainStart = "enrolled", at.UnixNano()
	if ok, err := g.s.store.AdvanceManagedBox(ctx, b, next); err != nil || !ok {
		g.t.Fatalf("enrol %s: %v %v", label, ok, err)
	}
	if err := g.reg.AddManagedFleetBox(registry.FleetBox{Fleet: "shop", Label: label, TokenHash: b.EnrolHash}, at.UnixNano()); err != nil {
		g.t.Fatal(err)
	}
	for i := 1; i <= 4 && g.box(label).State != "ready"; i++ {
		g.beat(label, at)
		g.pass(at.Add(time.Duration(i) * time.Second))
	}
	if b := g.box(label); b.State != "ready" || !b.DrainClearCompleted {
		g.t.Fatalf("%s not ready: %s %+v", label, b.State, b.Checks)
	}
	g.p.SetState(g.box(label).CloudID, compute.StateRunning)
}

// TestManagedLostOperatorConfirm: confirm-gone is a system operator's,
// acts only on a box waiting for one, and only on fresh evidence (exactly
// one Lookup and one heartbeat read per eligible request, none for any
// other); every refusal changes nothing. The box last reported at T and
// is silent at the request, T+30m.
func TestManagedLostOperatorConfirm(t *testing.T) {
	notFound := func(t *testing.T) (*lostRig, time.Time) {
		g := newLostRig(t, 2)
		g.record("blog-2.example.com", "box-2")
		T := g.t0
		g.c.fail(os.ErrNotExist)
		g.sweep("box-2", T)
		g.pass(T)
		if g.box("box-2").Lost.Evidence != managedLostNotFound {
			t.Fatal("fixture")
		}
		g.now = T.Add(30 * time.Minute)
		return g, T
	}
	type snapshot struct {
		launch string
		row    registry.FleetBox
		events int
	}
	snap := func(g *lostRig) snapshot {
		return snapshot{g.box("box-2").storedLaunch, g.row("box-2"), len(operatorEvents(g.t, g.s))}
	}
	notWaiting := fmt.Sprintf(msgManagedConfirmNotWaiting, "shop", "box-2")
	for _, c := range []struct {
		name   string
		setup  func(g *lostRig, T time.Time)
		addr   string
		body   string
		status int
		msg    string
		calls  int // Lookups and heartbeat reads the request makes (each)
	}{
		{"member", nil, "member@example.com", "", http.StatusNotFound, "", 0},
		{"ops owner, not an operator", nil, "ops-owner@example.com", "", http.StatusNotFound, "", 0},
		{"host claim", func(g *lostRig, T time.Time) { g.s.cfg.HostClaim = true }, "", "", http.StatusConflict, errManagedHostClaim.Error(), 0},
		{"box not waiting", nil, "", `{"fleet":"shop","label":"box-1"}`, http.StatusConflict, fmt.Sprintf(msgManagedConfirmNotWaiting, "shop", "box-1"), 0},
		{"no such box", nil, "", `{"fleet":"shop","label":"box-9"}`, http.StatusConflict, fmt.Sprintf(msgManagedConfirmNotWaiting, "shop", "box-9"), 0},
		{"fresh lookup running", func(g *lostRig, T time.Time) { g.c.fail(nil) }, "", "", http.StatusConflict, notWaiting, 1},
		{"fresh lookup terminated, other tags", func(g *lostRig, T time.Time) {
			g.c.fail(nil)
			b := g.box("box-2")
			id := b.Launch.Identity
			id.Label = "box-7"
			g.p.SetIdentity(b.CloudID, id)
			g.kill("box-2")
		}, "", "", http.StatusConflict, notWaiting, 1},
		{"lookup throttled", func(g *lostRig, T time.Time) { g.c.fail(errors.New("RequestLimitExceeded")) }, "", "", http.StatusServiceUnavailable, fmt.Sprintf(msgManagedConfirmUnchecked, "shop", "box-2"), 1},
		{"heartbeat unreadable", func(g *lostRig, T time.Time) {
			key := "fleets/shop/status/boxes/box-2.json"
			_, etag, _ := g.st.Store.Get(context.Background(), key)
			if _, err := g.st.Store.Put(context.Background(), key, []byte("not json"), etag); err != nil {
				t.Fatal(err)
			}
		}, "", "", http.StatusServiceUnavailable, fmt.Sprintf(msgManagedConfirmUnchecked, "shop", "box-2"), 1},
		{"unknown body field", nil, "", `{"fleet":"shop","label":"box-2","force":true}`, http.StatusBadRequest, "invalid managed fleet request", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, T := notFound(t)
			if c.setup != nil {
				c.setup(g, T)
			}
			before := snap(g)
			lookups, beats := g.lookups(), g.beatGets("box-2")
			addr, body := c.addr, c.body
			if addr == "" {
				addr = "operator@example.com"
			}
			if body == "" {
				body = `{"fleet":"shop","label":"box-2"}`
			}
			w := confirmGoneDoor(g.s, addr, body)
			if w.Code != c.status || c.msg != "" && !strings.Contains(w.Body.String(), c.msg) {
				t.Fatalf("got %d %s, want %d %q", w.Code, w.Body, c.status, c.msg)
			}
			if g.lookups()-lookups != c.calls || g.beatGets("box-2")-beats != c.calls {
				t.Fatalf("%d lookups and %d heartbeat reads, want %d each", g.lookups()-lookups, g.beatGets("box-2")-beats, c.calls)
			}
			g.s.cfg.HostClaim = false
			if after := snap(g); after != before {
				t.Fatalf("changed:\n%+v\n%+v", before, after)
			}
		})
	}
	for _, fresh := range []string{"not found", "terminated, matching tags"} {
		t.Run("confirmed on "+fresh, func(t *testing.T) {
			g, T := notFound(t)
			if fresh != "not found" {
				g.c.fail(nil)
				g.kill("box-2")
			}
			token := g.row("box-2").TokenHash
			accepted := g.confirmBody(confirmGoneDoor(g.s, "operator@example.com", `{"fleet":"shop","label":"box-2"}`), "box-2")
			lookups, beats := g.lookups(), g.beatGets("box-2")
			w := confirmGoneDoor(g.s, "operator@example.com", accepted)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), fmt.Sprintf(msgManagedConfirmed, "shop", "box-2")) || g.lookups() != lookups+1 || g.beatGets("box-2") != beats+2 {
				// Two reads of the beat: the door's own, and the fleet's for
				// its saved copies.
				t.Fatal(w.Code, w.Body, g.lookups()-lookups, g.beatGets("box-2")-beats)
			}
			b := g.box("box-2")
			if b.Lost.ConfirmedBy != "operator@example.com" || b.Lost.Evidence != managedLostOperator || !b.TerminationConfirmed {
				t.Fatalf("confirmed: %+v", b.Lost)
			}
			if ev := operatorEvents(t, g.s); len(ev) != 1 || ev[0] != "operator@example.com confirmed shop/box-2 gone (operator)" {
				t.Fatal("audit:", ev)
			}
			note := g.note("box-2")
			if note != fmt.Sprintf(managedNoteLostOperator, "shop") || strings.Contains(note, "operator@") {
				t.Fatal("show:", note)
			}
			g.settle(T.Add(31*time.Minute), 10, []string{"box-1"}, func() bool { return g.box("box-2").State == "terminated" })
			if g.labelOf("blog-2.example.com") != "box-1" {
				t.Fatal("record not moved")
			}
			g.wantDetachedClean("box-2", token)
			if g.note("box-2") != managedNoteRemoved {
				t.Fatal("show after detach:", g.note("box-2"))
			}
		})
	}
	// A heartbeat fresh now: the box is alive whatever the Lookup said (a
	// wrong NotFound). The door clears the stamp under the lock, refuses
	// with C47b (not C47: the clear changed something), and show stops
	// saying C38.
	t.Run("alive box with a wrong NotFound", func(t *testing.T) {
		g, _ := notFound(t)
		g.beat("box-2", g.now.Add(-time.Minute))
		lookups, beats := g.lookups(), g.beatGets("box-2")
		w := g.confirmGone("box-2")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "shop/box-2 is reporting again, so it is not waiting for an operator. it is no longer marked lost") || strings.Contains(w.Body.String(), "nothing changed") || g.lookups() != lookups+1 || g.beatGets("box-2") != beats+1 {
			t.Fatal(w.Code, w.Body)
		}
		if b := g.box("box-2"); b.Lost != nil || b.TerminationConfirmed || g.note("box-2") != "" || len(operatorEvents(t, g.s)) != 0 {
			t.Fatalf("not cleared: %+v, show %q", b.Lost, g.note("box-2"))
		}
	})
	// The stamp changed between the fresh evidence and the lock: refused.
	t.Run("stamp changed before the lock", func(t *testing.T) {
		g, T := notFound(t)
		confirmGoneBeforeLock = func() {
			for _, edit := range []func(*managedBox){
				func(b *managedBox) { b.Lost = nil },
				func(b *managedBox) { b.Lost = &managedLost{Since: T.Add(time.Minute), Evidence: managedLostNotFound} },
			} {
				b := g.box("box-2")
				next := b
				edit(&next)
				if ok, err := g.s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
					t.Fatal("re-stamp:", ok, err)
				}
			}
		}
		t.Cleanup(func() { confirmGoneBeforeLock = nil })
		if w := g.confirmGone("box-2"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), notWaiting) {
			t.Fatal(w.Code, w.Body)
		}
		if b := g.box("box-2"); !b.Lost.ConfirmedAt.IsZero() || b.TerminationConfirmed || len(operatorEvents(t, g.s)) != 0 {
			t.Fatalf("confirmed on a changed stamp: %+v", b.Lost)
		}
	})
}

// TestManagedLostRecoveryThenLoss: a box suspected at T reports at T+1m
// (its lookups had failed, so the stamp stayed), then dies; by the time a
// lookup answers, AWS no longer lists it (NotFound). Its last report is
// newer than the stamp but silent now: the operator can confirm, and the
// confirming write moves the stamp to that report.
func TestManagedLostRecoveryThenLoss(t *testing.T) {
	g := newLostRig(t, 1)
	T := g.t0
	g.c.fail(errors.New("RequestLimitExceeded"))
	g.sweep("box-1", T)
	g.pass(T)
	g.beat("box-1", T.Add(time.Minute))
	g.kill("box-1")
	g.c.fail(os.ErrNotExist)
	g.pass(T.Add(2 * time.Minute))
	if l := g.box("box-1").Lost; l.Evidence != managedLostNotFound || !l.Since.Equal(T) {
		t.Fatalf("fixture: %+v", l)
	}
	g.now = T.Add(2 * time.Hour)
	if w := g.confirmGone("box-1"); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	l := g.box("box-1").Lost
	if l.ConfirmedBy != "operator@example.com" || !l.Since.Equal(T.Add(time.Minute)) || !l.LastSeen.Equal(T.Add(time.Minute)) {
		t.Fatalf("confirmed: %+v", l)
	}
	if !g.canAddOne() {
		t.Fatal("still counts")
	}
}

// TestManagedLostClearKeepsRemovalSchedule: clearing a loss stamp on a box
// whose removal is active keeps the removal's NextCleanupAt, so a pass
// another box causes meanwhile repeats none of the removal's reads.
func TestManagedLostClearKeepsRemovalSchedule(t *testing.T) {
	g := newLostRig(t, 3)
	T := g.t0
	g.sweep("box-2", T)
	g.pass(T)
	g.beat("box-1", T.Add(time.Minute))
	g.beat("box-3", T.Add(time.Minute))
	g.beat("box-2", T.Add(-30*time.Minute))
	g.now = T.Add(time.Minute)
	wantOutcome(t, removeDoor(g.s, "abc", "shop", "box-2", ""), managedRemoveStarted)
	g.pass(T.Add(time.Minute))
	due := g.box("box-2").NextCleanupAt
	if due.IsZero() || g.box("box-2").Lost == nil {
		t.Fatalf("fixture: next %s, %+v", due, g.box("box-2").Lost)
	}
	// box-2 reports again; the relabel pass clears its stamp.
	at := T.Add(80 * time.Second)
	for _, l := range []string{"box-1", "box-2", "box-3"} {
		g.beat(l, at)
	}
	g.relabel(at)
	if b := g.box("box-2"); b.Lost != nil || !b.NextCleanupAt.Equal(due) {
		t.Fatalf("clear: %+v next %s, want %s", b.Lost, b.NextCleanupAt, due)
	}
	// Another box is due (a sweep stamp on box-3): its pass comes before
	// box-2's deadline and must not run box-2's removal step.
	g.sweep("box-3", at)
	inv, beats := g.inventoryLists(), g.beatGets("box-2")
	g.pass(at.Add(5 * time.Second))
	if g.inventoryLists() != inv || g.beatGets("box-2") != beats {
		t.Fatalf("the intervening pass repeated the removal's reads: %d inventory, %d heartbeat", g.inventoryLists()-inv, g.beatGets("box-2")-beats)
	}
	if g.lookups() != 2 {
		t.Fatal("box-3 was not checked in that pass", g.lookups())
	}
}

// TestManagedLostUnmovable: a record the platform cannot move never holds
// the detach (it is left, as a detach on main leaves it), and the dead
// box's own frozen report below the label floor does not pause its moves:
// the movable record moves, the box detaches, show never says C55.
func TestManagedLostUnmovable(t *testing.T) {
	g := newLostRig(t, 2)
	g.record("blog-a.example.com", "box-2")
	g.recordWith("blog-u.example.com", "box-2", func(r *provision.Record) { r.Unit = "blog-u.service" })
	readyBeatIn(t, g.st.Store, managedBox{Fleet: "shop", Label: "box-2"}, status.Box{Label: "box-2", GeneratedAt: g.t0, Metrics: &status.BoxMetrics{Release: "v0.30.0", RootfsReady: true}})
	token := g.row("box-2").TokenHash
	T := g.t0
	g.kill("box-2")
	g.sweep("box-2", T)
	g.pass(T)
	at := g.settle(T.Add(10*time.Second), 1, []string{"box-1"}, func() bool { return false })
	if b := g.box("box-2"); b.State != "terminating" || b.Lost.NoBox != 0 {
		t.Fatalf("move step: %s %+v", b.State, b.Lost)
	}
	if g.note("box-2") == fmt.Sprintf(managedNoteLostNoBox, "shop") {
		t.Fatal("show says C55 for an unmovable record")
	}
	if g.labelOf("blog-a.example.com") != "box-1" || g.labelOf("blog-u.example.com") != "box-2" {
		t.Fatal("records:", g.labelOf("blog-a.example.com"), g.labelOf("blog-u.example.com"))
	}
	g.settle(at, 6, []string{"box-1"}, func() bool { return g.box("box-2").State == "terminated" })
	g.wantDetachedClean("box-2", token)
}

// TestManagedLostFromSweep: the sweep's finding stamps a ready box with no
// loss stamp and no active removal; the exact lookup still decides.
func TestManagedLostFromSweep(t *testing.T) {
	g := newLostRig(t, 1)
	T := g.t0
	g.kill("box-1")
	g.sweep("box-1", T)
	if l := g.box("box-1").Lost; l == nil || !l.Since.Equal(T) || l.Evidence != "" {
		t.Fatalf("stamp: %+v", l)
	}
	if g.lookups() != 0 {
		t.Fatal("the sweep's suspicion looked up")
	}
	g.pass(T.Add(10 * time.Second))
	if l := g.box("box-1").Lost; l.ConfirmedBy != managedLostByConsole {
		t.Fatalf("not confirmed by the lookup: %+v", l)
	}

	// An existing stamp is left as it is; an active removal is not stamped.
	g2 := newLostRig(t, 2)
	g2.sweep("box-2", T)
	before := g2.box("box-2").storedLaunch
	g2.sweep("box-2", T.Add(time.Hour))
	if g2.box("box-2").storedLaunch != before {
		t.Fatal("a second finding changed the stamp")
	}
	d := T.UnixNano()
	if _, err := g2.reg.SetFleetBoxDraining("shop", "box-1", d); err != nil {
		t.Fatal(err)
	}
	unlock := g2.s.lockFleet("shop")
	err := g2.s.beginManagedRemovalHeld(context.Background(), g2.box("box-1"), managedRemovalMember, "member@example.com", d, nil, T)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	g2.sweep("box-1", T)
	if g2.box("box-1").Lost != nil {
		t.Fatal("a box with an active removal was stamped")
	}
	unlock = g2.s.lockFleet("shop")
	err = g2.s.stopManagedRemoval(context.Background(), g2.box("box-1"), managedStopNoReport, T.Add(15*time.Minute))
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	g2.sweep("box-1", T.Add(16*time.Minute))
	if l := g2.box("box-1").Lost; l == nil || !l.Since.Equal(T.Add(16*time.Minute)) {
		t.Fatal("a box whose removal stopped was not stamped", l)
	}
	// Off on a host-claim console.
	g3 := newLostRig(t, 1)
	g3.s.cfg.HostClaim = true
	g3.sweep("box-1", T)
	if g3.box("box-1").Lost != nil {
		t.Fatal("stamped on a host-claim console")
	}
	if err := g3.s.stepManagedLost(context.Background(), g3.box("box-1"), T); !errors.Is(err, errManagedHostClaim) {
		t.Fatal("stepManagedLost on a host-claim console:", err)
	}
	g3.s.cfg.HostClaim = false
	g3.sweep("box-1", T)
	g3.s.cfg.HostClaim = true
	before = g3.box("box-1").storedLaunch
	if err := g3.s.confirmManagedGoneHeld(context.Background(), g3.box("box-1"), managedLostByConsole, T); !errors.Is(err, errManagedHostClaim) {
		t.Fatal("confirmManagedGoneHeld on a host-claim console:", err)
	}
	if g3.box("box-1").storedLaunch != before || g3.row("box-1").DrainingSince != 0 {
		t.Fatal("confirmManagedGoneHeld wrote on a host-claim console")
	}
	confirmed := g3.box("box-1")
	confirmed.Lost.ConfirmedAt, confirmed.TerminationConfirmed, confirmed.Removal = T, true, testRemoval(managedRemovalLost)
	if err := g3.s.stepManagedLostMove(context.Background(), confirmed, T); !errors.Is(err, errManagedHostClaim) {
		t.Fatal("stepManagedLostMove on a host-claim console:", err)
	}
}

// TestManagedLostStoreRules is the store's loss guard.
func TestManagedLostStoreRules(t *testing.T) {
	ctx := context.Background()
	at := time.Unix(500, 0).UTC()
	try := func(state string, setup func(*managedBox), edit func(*managedBox)) error {
		t.Helper()
		db, b := storeBox(t, state, setup)
		next := b
		if b.Lost != nil {
			l := *b.Lost
			next.Lost = &l
		}
		if b.Removal != nil {
			r := *b.Removal
			next.Removal = &r
		}
		edit(&next)
		ok, err := db.AdvanceManagedBox(ctx, b, next)
		if err == nil && !ok {
			t.Fatal("CAS lost on a fresh row")
		}
		return err
	}
	suspected := func(b *managedBox) { b.Lost = &managedLost{Since: at, Evidence: managedLostRunning} }
	confirmed := func(b *managedBox) {
		b.Lost = &managedLost{Since: at, Evidence: managedLostTerminated, ConfirmedBy: managedLostByConsole, ConfirmedAt: at}
		b.Removal = testRemoval(managedRemovalLost)
		b.TerminationConfirmed = true
	}
	for _, c := range []struct {
		name  string
		state string
		setup func(*managedBox)
		edit  func(*managedBox)
		ok    bool
	}{
		{"stamp a ready box", "ready", nil, suspected, true},
		{"stamp a failed box", "failed", nil, suspected, false},
		{"stamp with no time", "ready", nil, func(b *managedBox) { b.Lost = &managedLost{} }, false},
		{"clear an unconfirmed stamp", "ready", suspected, func(b *managedBox) { b.Lost = nil }, true},
		{"move the stamp time", "ready", suspected, func(b *managedBox) { b.Lost.Since = at.Add(time.Second) }, false},
		{"clear a confirmed stamp", "ready", confirmed, func(b *managedBox) { b.Lost = nil }, false},
		{"move the confirmation", "ready", confirmed, func(b *managedBox) { b.Lost.ConfirmedAt = at.Add(time.Second) }, false},
		{"change the confirmer", "ready", confirmed, func(b *managedBox) { b.Lost.ConfirmedBy = "operator@example.com" }, false},
		{"change confirmed evidence", "ready", confirmed, func(b *managedBox) { b.Lost.Evidence = managedLostOperator }, false},
		{"count a confirmed box's records", "ready", confirmed, func(b *managedBox) { b.Lost.NoBox = 2 }, true},
		{"operator evidence with no operator", "ready", suspected, func(b *managedBox) { b.Lost.Evidence = managedLostOperator }, false},
		{"operator confirmation", "ready", suspected, func(b *managedBox) {
			b.Lost.Evidence, b.Lost.ConfirmedBy, b.Lost.ConfirmedAt = managedLostOperator, "operator@example.com", at
			b.Removal, b.TerminationConfirmed = testRemoval(managedRemovalLost), true
		}, true},
		{"confirmer with no confirmation", "ready", suspected, func(b *managedBox) { b.Lost.ConfirmedBy = managedLostByConsole }, false},
		{"terminated on a ready box without a loss", "ready", nil, func(b *managedBox) { b.TerminationConfirmed = true }, false},
		{"terminated on a ready box with an unconfirmed loss", "ready", suspected, func(b *managedBox) { b.TerminationConfirmed = true }, false},
		{"confirmed on a failed box (2b-1)", "failed", nil, func(b *managedBox) { b.TerminationConfirmed = true }, true},
		{"confirmed with evidence running", "ready", suspected, func(b *managedBox) {
			b.Lost.ConfirmedBy, b.Lost.ConfirmedAt = managedLostByConsole, at
			b.Removal, b.TerminationConfirmed = testRemoval(managedRemovalLost), true
		}, false},
		{"an operator confirming with evidence terminated", "ready", suspected, func(b *managedBox) {
			b.Lost.Evidence, b.Lost.ConfirmedBy, b.Lost.ConfirmedAt = managedLostTerminated, "operator@example.com", at
			b.Removal, b.TerminationConfirmed = testRemoval(managedRemovalLost), true
		}, false},
		{"an operator confirmation moves the stamp forward", "ready", suspected, func(b *managedBox) {
			b.Lost.Evidence, b.Lost.ConfirmedBy, b.Lost.ConfirmedAt, b.Lost.Since = managedLostOperator, "operator@example.com", at.Add(time.Hour), at.Add(time.Minute)
			b.Removal, b.TerminationConfirmed = testRemoval(managedRemovalLost), true
		}, true},
		{"an operator confirmation moves the stamp back", "ready", suspected, func(b *managedBox) {
			b.Lost.Evidence, b.Lost.ConfirmedBy, b.Lost.ConfirmedAt, b.Lost.Since = managedLostOperator, "operator@example.com", at.Add(time.Hour), at.Add(-time.Minute)
			b.Removal, b.TerminationConfirmed = testRemoval(managedRemovalLost), true
		}, false},
		{"a console confirmation moves the stamp", "ready", suspected, func(b *managedBox) {
			b.Lost.Evidence, b.Lost.ConfirmedBy, b.Lost.ConfirmedAt, b.Lost.Since = managedLostTerminated, managedLostByConsole, at.Add(time.Hour), at.Add(time.Minute)
			b.Removal, b.TerminationConfirmed = testRemoval(managedRemovalLost), true
		}, false},
	} {
		if err := try(c.state, c.setup, c.edit); (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
	// The prior stamp is read from the stored bytes: an edit through a
	// shared pointer cannot hide a change.
	db, b := storeBox(t, "ready", suspected)
	next := b
	next.Lost.Since = at.Add(time.Minute) // also edits b.Lost
	if _, err := db.AdvanceManagedBox(ctx, b, next); err == nil {
		t.Error("stamp time change through a shared pointer accepted")
	}
}

// TestManagedLostShow: the loss notes, and a confirmed loss over the
// removal's own notes.
func TestManagedLostShow(t *testing.T) {
	at := time.Date(2026, 11, 29, 14, 2, 0, 0, time.UTC)
	seen := at.Add(-25 * time.Minute)
	b := managedBox{Fleet: "shop", Label: "box-2", State: "ready"}
	for _, c := range []struct {
		lost    managedLost
		removal *managedRemoval
		want    string
	}{
		{managedLost{Since: at, LastSeen: seen}, nil, fmt.Sprintf(managedNoteLostChecking, "2026-11-29 13:37")},
		// No heartbeat time (the sweep noticed it): the opening says when
		// the console found it missing; C38 keeps its own opening.
		{managedLost{Since: at}, nil, "found missing at 2026-11-29 14:02 UTC. the console is checking its machine"},
		{managedLost{Since: at, Evidence: managedLostRunning}, nil, "found missing at 2026-11-29 14:02 UTC. its machine is still running. its instances move to the fleet's other boxes. the box is kept"},
		{managedLost{Since: at, Evidence: managedLostStopped}, nil, "found missing at 2026-11-29 14:02 UTC. its machine is stopped. its instances move to the fleet's other boxes. the box is kept"},
		{managedLost{Since: at, Evidence: managedLostNotFound}, nil, fmt.Sprintf(managedNoteLostNotFound, "2026-11-29 14:02")},
		{managedLost{Since: at, LastSeen: seen, Evidence: managedLostShuttingDown}, nil, fmt.Sprintf(managedNoteLostChecking, "2026-11-29 13:37")},
		{managedLost{Since: at, LastSeen: seen, Evidence: managedLostLookupFailed}, nil, fmt.Sprintf(managedNoteLostChecking, "2026-11-29 13:37")},
		{managedLost{Since: at, LastSeen: seen, Evidence: managedLostIdentityMismatch}, nil, fmt.Sprintf(managedNoteLostChecking, "2026-11-29 13:37")},
		{managedLost{Since: at, LastSeen: seen, Evidence: managedLostRunning}, nil, fmt.Sprintf(managedNoteLostRunning, "2026-11-29 13:37")},
		{managedLost{Since: at, LastSeen: seen, Evidence: managedLostStopped}, nil, fmt.Sprintf(managedNoteLostStopped, "2026-11-29 13:37")},
		{managedLost{Since: at, LastSeen: seen, Evidence: managedLostNotFound}, nil, fmt.Sprintf(managedNoteLostNotFound, "2026-11-29 13:37")},
		{managedLost{Since: at, Evidence: managedLostTerminated, ConfirmedBy: managedLostByConsole, ConfirmedAt: at}, testRemoval(managedRemovalLost), fmt.Sprintf(managedNoteLostConfirmed, "shop")},
		{managedLost{Since: at, Evidence: managedLostOperator, ConfirmedBy: "operator@example.com", ConfirmedAt: at}, testRemoval(managedRemovalLost), fmt.Sprintf(managedNoteLostOperator, "shop")},
		{managedLost{Since: at, Evidence: managedLostOperator, ConfirmedBy: "operator@example.com", ConfirmedAt: at, NoBox: 1}, testRemoval(managedRemovalLost), fmt.Sprintf(managedNoteLostNoBox, "shop")},
		// A confirmed loss over a member's or a fleet's removal it resumed.
		{managedLost{Since: at, Evidence: managedLostTerminated, ConfirmedBy: managedLostByConsole, ConfirmedAt: at}, testRemoval(managedRemovalMember), fmt.Sprintf(managedNoteLostConfirmed, "shop")},
		{managedLost{Since: at, Evidence: managedLostTerminated, ConfirmedBy: managedLostByConsole, ConfirmedAt: at}, testRemoval(managedRemovalFleet), fmt.Sprintf(managedNoteLostConfirmed, "shop")},
		// A stopped removal shows the suspicion; an active one its own phase.
		{managedLost{Since: at, LastSeen: seen, Evidence: managedLostRunning}, func() *managedRemoval {
			r := testRemoval(managedRemovalMember)
			r.Stopped = managedStopNoReport
			return r
		}(), fmt.Sprintf(managedNoteLostRunning, "2026-11-29 13:37")},
		{managedLost{Since: at, LastSeen: seen, Evidence: managedLostRunning}, testRemoval(managedRemovalMember), managedNoteMoving},
	} {
		x := b
		l := c.lost
		x.Lost, x.Removal = &l, c.removal
		if got := managedBoxNote(x); got != c.want {
			t.Errorf("%+v %+v: %q, want %q", c.lost, c.removal, got, c.want)
		}
		if strings.Contains(managedBoxNote(x), "operator@") {
			t.Error("show names the operator")
		}
	}
	done := b
	done.State = "terminated"
	done.Lost = &managedLost{Since: at, Evidence: managedLostOperator, ConfirmedBy: "operator@example.com", ConfirmedAt: at}
	done.Removal = testRemoval(managedRemovalMember)
	if got := managedBoxNote(done); got != managedNoteRemoved {
		t.Errorf("terminated with a confirmed loss: %q, want C22", got)
	}
	r := testRemoval(managedRemovalLost)
	r.MoveChecks = len(managedConfirmSteps) + 1
	if got := managedRemovalShow(managedBox{State: "ready", Removal: r}); got != "confirming" {
		t.Errorf("hourly record moves show %q, want confirming", got)
	}
}

func TestManagedLostDelay(t *testing.T) {
	for _, c := range []struct {
		evidence string
		lookups  int
		want     time.Duration
	}{
		{managedLostShuttingDown, 1, 2 * time.Minute},
		{managedLostRunning, 3, 30 * time.Minute},
		{managedLostStopped, 9, 30 * time.Minute},
		{managedLostLookupFailed, 1, 2 * time.Minute},
		{managedLostLookupFailed, 2, 5 * time.Minute},
		{managedLostLookupFailed, 3, 10 * time.Minute},
		{managedLostLookupFailed, 4, time.Hour},
		{managedLostIdentityMismatch, 1, time.Hour},
	} {
		if got := managedLostDelay(c.evidence, c.lookups); got != c.want {
			t.Errorf("%s after %d: %s, want %s", c.evidence, c.lookups, got, c.want)
		}
	}
}

func (g *lostRig) unrecordLost(host string) {
	g.t.Helper()
	if err := g.st.Store.Delete(context.Background(), lostRecordKey(host)); err != nil {
		g.t.Fatal(err)
	}
}
