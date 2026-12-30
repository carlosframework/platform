package console

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// testHolder is a managedHolder that counts sends. reply decides each
// answer (default: the box committed this removal's hold); cut, when set,
// runs inside the call (a test cancels the pass there to model a console
// that died between the send and its reply CAS).
type testHolder struct {
	mu    sync.Mutex
	calls int
	ids   []string
	reply func(b managedBox) (string, bool)
	cut   func()
}

func (h *testHolder) SendHold(ctx context.Context, b managedBox, now time.Time) (string, bool) {
	h.mu.Lock()
	h.calls++
	h.ids = append(h.ids, b.Removal.HoldID)
	reply, cut := h.reply, h.cut
	h.mu.Unlock()
	if cut != nil {
		cut()
	}
	if reply == nil {
		return b.Removal.HoldID, true
	}
	return reply(b)
}
func (h *testHolder) sends() int          { h.mu.Lock(); defer h.mu.Unlock(); return h.calls }
func holdNever(managedBox) (string, bool) { return "", false }

// removalStore counts the release store's reads per key and can fail the
// listing of any key with a given prefix.
type removalStore struct {
	release.Store
	mu       sync.Mutex
	gets     map[string]int
	lists    map[string]int
	failList string
	// onGet and onList, when set, run inside each Get and List before the
	// read.
	onGet  func(key string)
	onList func(key string)
}

func (s *removalStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets[key]++
	onGet := s.onGet
	s.mu.Unlock()
	if onGet != nil {
		onGet(key)
	}
	return s.Store.Get(ctx, key)
}
func (s *removalStore) List(ctx context.Context, key string) ([]string, error) {
	s.mu.Lock()
	s.lists[key]++
	fail := s.failList != "" && strings.HasPrefix(key, s.failList)
	onList := s.onList
	s.mu.Unlock()
	if onList != nil {
		onList(key)
	}
	if fail {
		return nil, errors.New("unavailable")
	}
	return s.Store.List(ctx, key)
}
func (s *removalStore) ListDirs(ctx context.Context, key string) ([]string, error) {
	s.mu.Lock()
	s.lists[key]++
	s.mu.Unlock()
	return s.Store.ListDirs(ctx, key)
}
func (s *removalStore) total() (gets, lists int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.gets {
		gets += n
	}
	for _, n := range s.lists {
		lists += n
	}
	return
}

// removalRig is one ready managed box of fleet shop (account abc, sqid
// abc), drained since drain and stamped for a member removal at t0, with
// a counting holder, a counting store and app blog placed on the fleet.
type removalRig struct {
	t      *testing.T
	s      *Server
	p      *compute.Fake
	b      managedBox
	t0     time.Time
	drain  int64
	hold   *testHolder
	st     *removalStore
	reg    *registry.Registry
	token  string
	beatAt string
}

func newReadyRig(t *testing.T) *removalRig {
	t.Helper()
	s, b, now := readyFixture(t)
	for i := 0; i < 3 && b.State != "ready"; i++ {
		b = workerStep(t, s, now.Add(time.Duration(i)*time.Second))
	}
	if b.State != "ready" || b.CloudID == "" {
		t.Fatalf("fixture not ready: %s %q", b.State, b.CloudID)
	}
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := s.store.CreateAccount(42, "abc", "shop", "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.CreateAppIn(42, "blog", "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SetAppPlacement(42, "blog", registry.PlacementTarget(b.Fleet)); err != nil {
		t.Fatal(err)
	}
	g := &removalRig{t: t, s: s, p: s.cfg.ManagedCompute.(*compute.Fake), b: b, t0: now.Add(time.Minute), reg: reg, hold: &testHolder{}}
	g.p.SetState(b.CloudID, compute.StateRunning) // a ready box's machine runs
	g.beatAt = "fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json"
	// A record of blog on another box: the inventory has something to read.
	g.record("blog-9.example.com", func(r *provision.Record) { r.FleetBox = "box-9" })
	g.st = &removalStore{Store: s.cfg.Releases, gets: map[string]int{}, lists: map[string]int{}}
	s.cfg.Releases = g.st
	s.managedHold = g.hold
	g.token = g.row().TokenHash
	return g
}

// newRemovalRig is newReadyRig with the box drained and its member removal
// begun at t0.
func newRemovalRig(t *testing.T) *removalRig {
	t.Helper()
	g := newReadyRig(t)
	g.drain = g.t0.UnixNano()
	if _, err := g.reg.SetFleetBoxDraining(g.b.Fleet, g.b.Label, g.drain); err != nil {
		t.Fatal(err)
	}
	g.begin(g.t0)
	return g
}

func (g *removalRig) begin(at time.Time) {
	g.t.Helper()
	unlock := g.s.lockFleet(g.b.Fleet)
	err := g.s.beginManagedRemovalHeld(context.Background(), g.box(), managedRemovalMember, "member@example.com", g.drain, nil, at)
	unlock()
	if err != nil {
		g.t.Fatal(err)
	}
}

func (g *removalRig) box() managedBox { g.t.Helper(); return workerBox(g.t, g.s) }

func (g *removalRig) row() registry.FleetBox {
	g.t.Helper()
	rows, err := g.reg.ListFleetBoxes(g.b.Fleet)
	if err != nil {
		g.t.Fatal(err)
	}
	for _, r := range rows {
		if r.Label == g.b.Label {
			return r
		}
	}
	g.t.Fatal("no registry row")
	return registry.FleetBox{}
}

func (g *removalRig) record(host string, mut func(*provision.Record)) {
	g.t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.TrimSuffix(host, ".example.com"), App: "blog", Account: "abc",
		Region: registry.PlacementTarget(g.b.Fleet), Channel: "edge", CreatedAt: time.Now().UTC()}
	mut(&rec)
	// Written as raw bytes: CreateRecord fences replica assignments, and a
	// record the replica reconcile left behind is exactly what is tested.
	raw, err := json.Marshal(rec)
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err = g.s.cfg.Releases.Put(context.Background(), provision.RecordsPrefix("abc", "blog")+host+".json", raw, ""); err != nil {
		g.t.Fatal(err)
	}
}

// unrecord deletes blog's record at host.
func (g *removalRig) unrecord(host string) {
	g.t.Helper()
	if err := g.s.cfg.Releases.Delete(context.Background(), provision.RecordsPrefix("abc", "blog")+host+".json"); err != nil {
		g.t.Fatal(err)
	}
}

// beat writes the box's heartbeat (not counted): hold id, held_active (nil
// when active < 0) and the registry counts.
func (g *removalRig) beat(hold string, active, resident, hibernating, sidecars int) {
	g.t.Helper()
	b := status.Box{Label: g.b.Label, GeneratedAt: time.Now().UTC(), ManagedHold: hold, Sidecars: sidecars,
		Routes: status.RouteCounts{Resident: resident, Hibernating: hibernating}}
	if active >= 0 {
		b.ManagedHeldActive = &active
	}
	readyBeatIn(g.t, g.st.Store, g.b, b)
}

func (g *removalRig) step(at time.Time) managedBox {
	g.t.Helper()
	return workerStep(g.t, g.s, at)
}

func (g *removalRig) hid() string { g.t.Helper(); return g.box().Removal.HoldID }

func (g *removalRig) beats() int { g.st.mu.Lock(); defer g.st.mu.Unlock(); return g.st.gets[g.beatAt] }

func (g *removalRig) inventoryReads() int {
	g.st.mu.Lock()
	defer g.st.mu.Unlock()
	return g.st.lists[provision.RecordsPrefix("abc", "blog")]
}

// wantKept: nothing was terminated or revoked and the box still counts.
func (g *removalRig) wantKept() {
	g.t.Helper()
	c := g.p.Calls()
	if c["Find"] != 0 || c["Lookup"] != 0 || c["Terminate"] != 0 {
		g.t.Fatal("provider calls", c)
	}
	if row := g.row(); row.Status != "active" || row.DrainingSince != g.drain || row.TokenHash != g.token {
		g.t.Fatalf("registry row changed: %+v", row)
	}
	if managedHeld(g.t, g.s) != 1 {
		g.t.Fatal("quota released")
	}
}

func intp(n int) *int { return &n }

func TestManagedPresentPredicate(t *testing.T) {
	enrol := managedBox{Label: "box-2", EnrolDrainStart: 5}
	removing := managedBox{Label: "box-2", Removal: &managedRemoval{Reason: managedRemovalMember, DrainStart: 9}}
	settled := managedBox{Label: "box-2"}
	row := func(status string, since int64) registry.FleetBox {
		return registry.FleetBox{Label: "box-2", Status: status, DrainingSince: since}
	}
	for _, c := range []struct {
		name string
		b    managedBox
		row  registry.FleetBox
		want bool
	}{
		{"enrol drain", enrol, row("active", 5), true},
		{"removal drain", removing, row("active", 9), true},
		{"ready, enrol drain cleared, no removal", settled, row("active", 0), false},
		{"ready, enrol drain cleared, foreign drain", settled, row("active", 7), false},
		{"detached", removing, row("detached", 9), false},
		{"removal drain differs", removing, row("active", 8), false},
		{"another label", removing, registry.FleetBox{Label: "box-3", Status: "active", DrainingSince: 9}, false},
	} {
		if got := managedPresent(c.b, c.row); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestManagedConfirmDelay(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, time.Hour, time.Hour}
	for i, d := range want {
		if got := managedConfirmDelay(i); got != d {
			t.Errorf("check %d: %v, want %v", i, got, d)
		}
	}
}

// storeBox is one managed row in state, with edit applied, written straight
// to SQL (the store's own guard is what is under test).
func storeBox(t *testing.T, state string, edit func(*managedBox)) (*Store, managedBox) {
	t.Helper()
	db, _ := managedDB(t)
	r := managedReq("shop", "a")
	r.Boxes = 1
	_, bs, _, err := reserveTest(db, r, validManagedConfig())
	if err != nil {
		t.Fatal(err)
	}
	b := bs[0]
	b.State = state
	if state != "reserved" {
		b.LaunchStartedAt, b.CloudID = b.CreatedAt, "i-0123"
	}
	if state == "publishing" || state == "ready" {
		b.ReadyAt = b.CreatedAt
	}
	if edit != nil {
		edit(&b)
	}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.db.Exec(`UPDATE managed_boxes SET state=?,cloud_id=?,launch=? WHERE fleet=? AND label=?`, b.State, b.CloudID, data, b.Fleet, b.Label); err != nil {
		t.Fatal(err)
	}
	got, err := managedLoadBoxes(context.Background(), db.db, `WHERE fleet=? AND label=?`, b.Fleet, b.Label)
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	return db, got[0]
}

const testHoldID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testRemoval(reason string) *managedRemoval {
	r := &managedRemoval{Reason: reason, RequestedAt: time.Unix(100, 0).UTC(), By: "member@example.com", DrainStart: 77, WaitUntil: time.Unix(1000, 0).UTC()}
	if reason != managedRemovalLost {
		r.HoldID = testHoldID
	}
	return r
}

func TestManagedReadyLeavesOnlyByRemoval(t *testing.T) {
	at := time.Unix(500, 0).UTC()
	// The CAS clock reads at, before testRemoval's WaitUntil.
	ctx := withManagedCASClock(context.Background(), func() time.Time { return at })
	try := func(state string, setup func(*managedBox), edit func(*managedBox)) error {
		t.Helper()
		db, b := storeBox(t, state, setup)
		next := b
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
	refused := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	accepted := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	stamp := func(reason string) func(*managedBox) {
		return func(b *managedBox) { b.Removal = testRemoval(reason) }
	}
	drained := func(b *managedBox) {
		b.State = "terminating"
		b.Removal.DrainedAt = at
		if b.Removal.Reason == managedRemovalLost {
			b.Lost = &managedLost{Since: at, ConfirmedAt: at, ConfirmedBy: "console", Evidence: "terminated"}
		} else {
			b.Removal.HoldCommittedAt = at
		}
	}
	refused("ready->terminating, no removal", try("ready", nil, func(b *managedBox) { b.State = "terminating" }))
	for _, reason := range []string{managedRemovalMember, managedRemovalFleet, managedRemovalLost} {
		refused("ready->terminating, not drained, "+reason, try("ready", stamp(reason), func(b *managedBox) { b.State = "terminating" }))
		accepted("ready->terminating, drained, "+reason, try("ready", stamp(reason), drained))
		refused("ready->failed, drained, "+reason, try("ready", stamp(reason), func(b *managedBox) { drained(b); b.State = "failed" }))
	}
	refused("ready->failed", try("ready", nil, func(b *managedBox) { b.State = "failed" }))
	refused("publishing gains a removal", try("publishing", nil, func(b *managedBox) { b.Removal = testRemoval(managedRemovalMember) }))
	refused("publishing->ready with a removal", try("publishing", nil, func(b *managedBox) { b.State = "ready"; b.Removal = testRemoval(managedRemovalMember) }))
	accepted("ready gains a member removal", try("ready", nil, func(b *managedBox) { b.Removal = testRemoval(managedRemovalMember) }))
	refused("drain start changed", try("ready", stamp(managedRemovalMember), func(b *managedBox) { b.Removal.DrainStart = 78 }))
	refused("reason changed", try("ready", stamp(managedRemovalMember), func(b *managedBox) { b.Removal.Reason = managedRemovalFleet }))
	refused("by changed", try("ready", stamp(managedRemovalMember), func(b *managedBox) { b.Removal.By = "other@example.com" }))
	refused("removal cleared", try("ready", stamp(managedRemovalMember), func(b *managedBox) { b.Removal = nil }))
	refused("removal cleared on terminated", try("terminated", stamp(managedRemovalMember), func(b *managedBox) { b.Removal = nil }))
	early := func(b *managedBox) {
		b.Removal = &managedRemoval{Reason: managedRemovalMember, RequestedAt: at, By: "member@example.com"}
	}
	refused("drain-0 removal on launching, staying launching", try("launching", nil, early))
	accepted("drain-0 removal on launching, to failed", try("launching", nil, func(b *managedBox) { early(b); b.State = "failed" }))
	refused("drain-0 removal on reserved, staying reserved", try("reserved", nil, early))
	accepted("drain-0 removal on reserved, to terminated", try("reserved", nil, func(b *managedBox) { early(b); b.State = "terminated" }))
	refused("drain-0 removal on ready", try("ready", nil, early))
	refused("drain-0 removal with a hold id", try("launching", nil, func(b *managedBox) { early(b); b.Removal.HoldID = testHoldID; b.State = "failed" }))
	refused("drain-0 removal on a failed row", try("failed", nil, early))
	for _, reason := range []string{managedRemovalMember, managedRemovalFleet} {
		refused("drained without a hold commit, "+reason, try("ready", stamp(reason), func(b *managedBox) { b.State = "terminating"; b.Removal.DrainedAt = at }))
		refused("drained before the hold commit, "+reason, try("ready", stamp(reason), func(b *managedBox) {
			b.State, b.Removal.DrainedAt, b.Removal.HoldCommittedAt = "terminating", at, at.Add(time.Second)
		}))
		accepted("drained with a confirmed loss, "+reason, try("ready", stamp(reason), func(b *managedBox) {
			b.State, b.Removal.DrainedAt = "terminating", at
			b.Lost = &managedLost{Since: at, ConfirmedAt: at, ConfirmedBy: "console", Evidence: "terminated"}
		}))
		for _, id := range []string{"", "abc", strings.ToUpper(testHoldID), testHoldID + "0"} {
			refused("hold id "+id+", "+reason, try("ready", nil, func(b *managedBox) { b.Removal = testRemoval(reason); b.Removal.HoldID = id }))
		}
	}
	accepted("lost removal without a hold id", try("ready", nil, func(b *managedBox) { b.Removal = testRemoval(managedRemovalLost) }))
	refused("lost removal with a hold id", try("ready", nil, func(b *managedBox) { b.Removal = testRemoval(managedRemovalLost); b.Removal.HoldID = testHoldID }))
	refused("hold id changed", try("ready", stamp(managedRemovalMember), func(b *managedBox) { b.Removal.HoldID = strings.Repeat("f", 64) }))
	committed := func(b *managedBox) { b.Removal = testRemoval(managedRemovalMember); b.Removal.HoldCommittedAt = at }
	refused("hold commit changed", try("ready", committed, func(b *managedBox) { b.Removal.HoldCommittedAt = at.Add(time.Minute) }))
	refused("hold commit cleared", try("ready", committed, func(b *managedBox) { b.Removal.HoldCommittedAt = time.Time{} }))
	accepted("hold commit set from zero", try("ready", stamp(managedRemovalMember), func(b *managedBox) { b.Removal.HoldCommittedAt = at }))
	refused("drain time changed", try("terminating", func(b *managedBox) { committed(b); b.Removal.DrainedAt = at },
		func(b *managedBox) { b.Removal.DrainedAt = at.Add(time.Minute) }))

	// The hold proves a drain only before WaitUntil on the CAS's own clock
	// (Astra branch r1 P1-1); a confirmed loss needs no deadline.
	wait := testRemoval(managedRemovalMember).WaitUntil
	for _, reason := range []string{managedRemovalMember, managedRemovalFleet} {
		for name, clock := range map[string]func() time.Time{
			"no clock":            nil,
			"clock at the wait":   func() time.Time { return wait },
			"clock past the wait": func() time.Time { return wait.Add(time.Nanosecond) },
		} {
			c := context.Background()
			if clock != nil {
				c = withManagedCASClock(c, clock)
			}
			db, b := storeBox(t, "ready", stamp(reason))
			next := b
			r := *b.Removal
			next.Removal = &r
			drained(&next)
			if ok, err := db.AdvanceManagedBox(c, b, next); err == nil || ok {
				t.Errorf("drained by the hold, %s, %s: accepted", name, reason)
			}
			if got, _ := managedLoadBoxes(context.Background(), db.db, `WHERE fleet=? AND label=?`, b.Fleet, b.Label); len(got) != 1 || got[0].State != "ready" {
				t.Errorf("drained by the hold, %s, %s: row changed", name, reason)
			}
			late := withManagedCASClock(context.Background(), func() time.Time { return wait.Add(time.Hour) })
			db, b = storeBox(t, "ready", stamp(reason))
			next = b
			r = *b.Removal
			next.Removal = &r
			next.State, next.Removal.DrainedAt = "terminating", at
			next.Lost = &managedLost{Since: at, ConfirmedAt: at, ConfirmedBy: "console", Evidence: "terminated"}
			if ok, err := db.AdvanceManagedBox(late, b, next); err != nil || !ok {
				t.Errorf("drained by a confirmed loss past the wait, %s: %v %v", reason, ok, err)
			}
		}
	}

	// The guard reads the prior removal from the stored bytes: an edit
	// through a shared pointer cannot hide a change.
	db, b := storeBox(t, "ready", stamp(managedRemovalMember))
	next := b
	next.Removal.Reason = managedRemovalFleet // also edits b.Removal
	if _, err := db.AdvanceManagedBox(ctx, b, next); err == nil {
		t.Error("reason change through a shared pointer accepted")
	}
}

// TestManagedRemovalWaitsForZero: the box drains only on a heartbeat with
// this removal's hold id, held_active 0 and every registry count 0; then
// cleanup revokes, finds and terminates once with the persisted identity.
func TestManagedRemovalWaitsForZero(t *testing.T) {
	g := newRemovalRig(t)
	h := g.hid()
	if b := g.step(g.t0); b.State != "ready" || b.Removal.HoldCommittedAt.IsZero() || g.hold.sends() != 1 {
		t.Fatalf("first pass: %s %+v, %d sends", b.State, b.Removal, g.hold.sends())
	}
	g.beat(h, 0, 0, 0, 0)
	b := g.step(g.t0.Add(time.Minute))
	if b.State != "terminating" || b.Removal.DrainedAt.IsZero() || !b.NextCleanupAt.IsZero() || g.p.Calls()["Terminate"] != 0 {
		t.Fatalf("drained pass: %s %+v", b.State, b.Removal)
	}
	b = g.step(g.t0.Add(time.Minute))
	if c := g.p.Calls(); c["Find"] != 1 || c["Terminate"] != 1 {
		t.Fatal("cleanup calls", c)
	}
	if !b.TokenRevoked || g.row().TokenHash == g.token || b.TerminateAttemptCloudID != b.CloudID || b.TerminateSentAt.IsZero() {
		t.Fatalf("cleanup: %+v row %+v", b, g.row())
	}
	if got, err := g.p.Lookup(context.Background(), b.Region, b.CloudID); err != nil || got.State != compute.StateTerminated || got.Identity != b.Launch.Identity {
		t.Fatal("terminated machine", got, err)
	}
	if g.hold.sends() != 1 {
		t.Fatal("hold re-sent after the commit", g.hold.sends())
	}

	for _, c := range []struct {
		name                                 string
		active, resident, hibernating, sides int
	}{
		{"resident", 0, 1, 0, 0},
		{"hibernating", 0, 0, 1, 0},
		{"sidecar", 0, 0, 0, 1},
		{"held_active (a unit whose row is gone)", 1, 0, 0, 0},
		{"no held_active", -1, 0, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRemovalRig(t)
			g.step(g.t0)
			g.beat(g.hid(), c.active, c.resident, c.hibernating, c.sides)
			for i := 1; i <= 5; i++ {
				if b := g.step(g.t0.Add(time.Duration(i) * time.Minute)); b.State != "ready" || !b.Removal.DrainedAt.IsZero() {
					t.Fatalf("drained on %s", c.name)
				}
			}
			g.wantKept()
		})
	}
	for _, c := range []struct {
		name string
		mut  func(*provision.Record)
	}{
		{"labelled", func(r *provision.Record) { r.FleetBox = "box-1" }},
		{"replica boxes", func(r *provision.Record) {
			r.ReplicaAssignment = &replicas.Assignment{Desired: 2, Boxes: []string{"box-1", "box-9"}}
		}},
		{"replica retiring", func(r *provision.Record) {
			r.ReplicaAssignment = &replicas.Assignment{Desired: 1, Boxes: []string{"box-9"}, Retiring: []string{"box-1"}}
		}},
	} {
		t.Run("record "+c.name, func(t *testing.T) {
			g := newReadyRig(t)
			g.record("blog-1.example.com", c.mut)
			g.drain = g.t0.UnixNano()
			if _, err := g.reg.SetFleetBoxDraining(g.b.Fleet, g.b.Label, g.drain); err != nil {
				t.Fatal(err)
			}
			g.begin(g.t0)
			g.beat(g.hid(), 0, 0, 0, 0)
			var b managedBox
			for i := 0; i <= 15; i++ {
				b = g.step(g.t0.Add(time.Duration(i) * time.Minute))
			}
			if b.State != "ready" || b.Removal.Stopped != managedStopInstancesRunning || g.hold.sends() != 0 || g.beats() != 0 {
				t.Fatalf("%s: %s %+v, %d sends, %d heartbeat GETs", c.name, b.State, b.Removal, g.hold.sends(), g.beats())
			}
			g.wantKept()
		})
	}
}

// TestManagedRemovalNeedsHoldReport: only a heartbeat carrying this
// removal's hold id reports; the reply alone never drains.
func TestManagedRemovalNeedsHoldReport(t *testing.T) {
	t.Run("snapshot from before the commit", func(t *testing.T) {
		g := newRemovalRig(t)
		g.beat("", 0, 0, 0, 0)
		for i := 0; i <= 5; i++ {
			if b := g.step(g.t0.Add(time.Duration(i) * time.Minute)); b.State != "ready" || b.Removal.HoldCommittedAt.IsZero() {
				t.Fatalf("pass %d: %s %+v", i, b.State, b.Removal)
			}
		}
		g.wantKept()
	})
	t.Run("another removal's id", func(t *testing.T) {
		var w strings.Builder
		logOut(t, &w)
		g := newRemovalRig(t)
		other := strings.Repeat("e", 64)
		g.beat(other, 0, 0, 0, 0)
		for i := 0; i <= 5; i++ {
			if b := g.step(g.t0.Add(time.Duration(i) * time.Minute)); b.State != "ready" {
				t.Fatalf("drained on another id")
			}
		}
		if !strings.Contains(w.String(), "the box reports hold "+other+", not this removal's "+g.hid()) {
			t.Fatal("no O19", w.String())
		}
		g.wantKept()
	})
	t.Run("counts 1 then 0", func(t *testing.T) {
		g := newRemovalRig(t)
		g.beat(g.hid(), 0, 1, 0, 0)
		if b := g.step(g.t0); b.State != "ready" {
			t.Fatal("drained with a resident route")
		}
		g.beat(g.hid(), 0, 0, 0, 0)
		if b := g.step(g.t0.Add(time.Minute)); b.State != "terminating" {
			t.Fatal("not drained on the zero report", b.State)
		}
	})
	t.Run("heartbeat before any reply", func(t *testing.T) {
		var w strings.Builder
		logOut(t, &w)
		g := newRemovalRig(t)
		g.hold.reply = holdNever
		g.beat(g.hid(), 0, 0, 0, 0)
		b := g.step(g.t0)
		if b.State != "terminating" || !b.Removal.HoldCommittedAt.Equal(g.t0) {
			t.Fatalf("%s %+v", b.State, b.Removal)
		}
		if !strings.Contains(w.String(), "the box committed hold "+b.Removal.HoldID) {
			t.Fatal("no O18", w.String())
		}
	})
}

// TestManagedRemovalHoldUnconfirmed: a box that never commits (its branch
// answers 404, as an older release, or root refuses) stops at the cap
// hold_unconfirmed after one send a minute, with nothing terminated.
func TestManagedRemovalHoldUnconfirmed(t *testing.T) {
	for _, code := range []int{404, 503} {
		t.Run(statusName(code), func(t *testing.T) {
			g := newRemovalRig(t)
			hub := newHoldHub(t, g.s)
			hub.mode = holdAnswerStatus(code)
			snd := hub.sender(g.s)
			sends := 0
			g.s.managedHold = holderFunc(func(ctx context.Context, b managedBox, now time.Time) (string, bool) {
				sends++
				return snd.SendHold(ctx, b, now)
			})
			g.beat("", -1, 0, 0, 0)
			var b managedBox
			for i := 0; i <= 15*6; i++ {
				b = g.step(g.t0.Add(time.Duration(i) * 10 * time.Second))
			}
			if b.Removal.Stopped != managedStopHoldUnconfirmed || !b.Removal.HoldCommittedAt.IsZero() || sends != 15 || int(hub.calls.Load()) != sends || b.Removal.HoldSends != sends {
				t.Fatalf("%+v, %d sends, %d at the hub", b.Removal, sends, hub.calls.Load())
			}
			g.wantKept()
		})
	}
}

type holderFunc func(ctx context.Context, b managedBox, now time.Time) (string, bool)

func (f holderFunc) SendHold(ctx context.Context, b managedBox, now time.Time) (string, bool) {
	return f(ctx, b, now)
}

// TestManagedRemovalHoldPersisted: the attempt is durable before the send,
// so restarts never send sooner than a minute after the last attempt.
func TestManagedRemovalHoldPersisted(t *testing.T) {
	restart := func(g *removalRig) {
		g.s = restartManagedWorker(g.t, g.s)
		g.s.managedHold = g.hold
	}
	cutStep := func(g *removalRig, at time.Time, deliver bool) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		g.hold.cut = cancel
		if !deliver {
			g.hold.reply = func(managedBox) (string, bool) { return "", false }
		}
		_ = g.s.stepManagedBox(ctx, g.box(), at)
		g.hold.cut, g.hold.reply = nil, nil
	}
	for _, deliver := range []bool{false, true} {
		g := newRemovalRig(t)
		h := g.hid()
		cutStep(g, g.t0, deliver)
		restart(g)
		b := g.box()
		if b.Removal.HoldSends != 1 || !b.Removal.HoldSentAt.Equal(g.t0) || !b.Removal.HoldCommittedAt.IsZero() || g.hold.sends() != 1 {
			t.Fatalf("after the cut (delivered %v): %+v", deliver, b.Removal)
		}
		g.step(g.t0.Add(59 * time.Second))
		if g.hold.sends() != 1 {
			t.Fatal("re-sent sooner than a minute")
		}
		b = g.step(g.t0.Add(time.Minute))
		if g.hold.sends() != 2 || g.hold.ids[1] != h || b.Removal.HoldSends != 2 || b.Removal.HoldCommittedAt.IsZero() {
			t.Fatalf("resend: %d %v %+v", g.hold.sends(), g.hold.ids, b.Removal)
		}
		restart(g)
		for i := 2; i < 6; i++ {
			g.step(g.t0.Add(time.Duration(i) * time.Minute))
		}
		if g.hold.sends() != 2 {
			t.Fatal("sent after the commit", g.hold.sends())
		}
		g.beat(h, 0, 0, 0, 0)
		if b = g.step(g.t0.Add(6 * time.Minute)); b.State != "terminating" {
			t.Fatal("not drained after a restart", b.State)
		}
	}

	g := newRemovalRig(t)
	for i := 0; i <= 15*6; i++ {
		cutStep(g, g.t0.Add(time.Duration(i)*10*time.Second), true)
		restart(g)
	}
	if b := g.box(); g.hold.sends() > 15 || b.Removal.HoldSends != g.hold.sends() {
		t.Fatalf("a cut every pass: %d sends, HoldSends %d", g.hold.sends(), b.Removal.HoldSends)
	}

	g = newRemovalRig(t)
	b := g.box()
	failing := &failUpdates{sqlHandle: g.s.store.db}
	g.s.store.db = failing
	if err := g.s.stepManagedBox(context.Background(), b, g.t0); err == nil || g.hold.sends() != 0 || failing.failed == 0 {
		t.Fatalf("attempt CAS failed: %v, %d sends", err, g.hold.sends())
	}
}

// failUpdates fails every UPDATE of managed_boxes.
type failUpdates struct {
	sqlHandle
	failed int
}

func (f *failUpdates) ExecContext(ctx context.Context, q string, a ...any) (sql.Result, error) {
	if strings.HasPrefix(q, "UPDATE managed_boxes") {
		f.failed++
		return nil, errors.New("injected")
	}
	return f.sqlHandle.ExecContext(ctx, q, a...)
}

// TestManagedRemovalRerunSameHold: a re-run after a stop keeps the hold id
// and any recorded commit, and once committed only reads heartbeats.
func TestManagedRemovalRerunSameHold(t *testing.T) {
	g := newRemovalRig(t)
	h := g.hid()
	g.hold.reply = holdNever
	var b managedBox
	for i := 0; i <= 15; i++ {
		b = g.step(g.t0.Add(time.Duration(i) * time.Minute))
	}
	if b.Removal.Stopped != managedStopHoldUnconfirmed {
		t.Fatal(b.Removal)
	}
	rerun := g.t0.Add(20 * time.Minute)
	g.begin(rerun)
	b = g.box()
	if r := b.Removal; r.HoldID != h || r.Stopped != "" || !r.StoppedAt.IsZero() || !r.WaitUntil.Equal(rerun.Add(managedRemovalWait)) || r.DrainStart != g.drain {
		t.Fatalf("re-run: %+v", r)
	}
	g.hold.reply = nil
	for i := 0; i <= 15; i++ {
		b = g.step(rerun.Add(time.Duration(i) * time.Minute))
	}
	committed := b.Removal.HoldCommittedAt
	if b.Removal.Stopped != managedStopNoReport || committed.IsZero() || g.hold.ids[len(g.hold.ids)-1] != h {
		t.Fatalf("second run: %+v", b.Removal)
	}
	sends, beats := g.hold.sends(), g.beats()
	third := rerun.Add(20 * time.Minute)
	g.begin(third)
	for i := 0; i <= 15; i++ {
		b = g.step(third.Add(time.Duration(i) * time.Minute))
	}
	if b.Removal.HoldID != h || !b.Removal.HoldCommittedAt.Equal(committed) || g.hold.sends() != sends || g.beats() <= beats || b.Removal.Stopped != managedStopNoReport {
		t.Fatalf("third run: %+v, sends %d->%d, beats %d->%d", b.Removal, sends, g.hold.sends(), beats, g.beats())
	}
	g.wantKept()
}

// TestManagedRemovalResetsSchedule: a removal (or a re-run) clears an
// earlier schedule, so the next pass runs the removal step.
func TestManagedRemovalResetsSchedule(t *testing.T) {
	g := newReadyRig(t)
	b := workerAdvance(t, g.s, g.box(), func(b *managedBox) { b.NextCleanupAt = g.t0.Add(30 * time.Minute) })
	g.drain = g.t0.UnixNano()
	if _, err := g.reg.SetFleetBoxDraining(b.Fleet, b.Label, g.drain); err != nil {
		t.Fatal(err)
	}
	g.begin(g.t0)
	if b = g.box(); !b.NextCleanupAt.IsZero() {
		t.Fatal("schedule kept", b.NextCleanupAt)
	}
	g.hold.reply = holdNever // uncommitted, so a re-run sends again
	managedWokenPass(t, g.s, g.t0)
	if g.hold.sends() != 1 {
		t.Fatal("removal step did not run", g.hold.sends())
	}
	for i := 1; i <= 15; i++ {
		g.step(g.t0.Add(time.Duration(i) * time.Minute))
	}
	b = workerAdvance(t, g.s, g.box(), func(b *managedBox) { b.NextCleanupAt = g.t0.Add(time.Hour) })
	if b.Removal.Stopped == "" {
		t.Fatal("not stopped")
	}
	sends := g.hold.sends()
	g.begin(g.t0.Add(20 * time.Minute))
	if b = g.box(); !b.NextCleanupAt.IsZero() {
		t.Fatal("re-run kept the schedule")
	}
	managedWokenPass(t, g.s, g.t0.Add(20*time.Minute))
	if g.hold.sends() != sends+1 {
		t.Fatal("re-run step did not run")
	}
}

// TestManagedRemovalStopsAtCap: every way of not draining stops at the cap
// with its reason, terminates nothing, and then costs nothing.
func TestManagedRemovalStopsAtCap(t *testing.T) {
	for _, c := range []struct {
		name, want string
		setup      func(g *removalRig)
	}{
		{"resident 2", managedStopInstancesRunning, func(g *removalRig) { g.beat(g.hid(), 0, 2, 0, 0) }},
		{"held_active 1", managedStopInstancesRunning, func(g *removalRig) { g.beat(g.hid(), 1, 0, 0, 0) }},
		{"record names the box", managedStopInstancesRunning, func(g *removalRig) {
			g.record("blog-1.example.com", func(r *provision.Record) { r.FleetBox = g.b.Label })
		}},
		{"committed, no report", managedStopNoReport, func(g *removalRig) { g.beat("", 0, 0, 0, 0) }},
		{"never committed", managedStopHoldUnconfirmed, func(g *removalRig) { g.hold.reply = holdNever; g.beat("", 0, 0, 0, 0) }},
		{"inventory incomplete", managedStopInventoryIncomplete, func(g *removalRig) { g.st.failList = provision.RecordsPrefix("abc", "blog") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			var w strings.Builder
			logOut(t, &w)
			g := newRemovalRig(t)
			c.setup(g)
			for i := 0; i <= 15*6; i++ {
				managedWokenPass(t, g.s, g.t0.Add(time.Duration(i)*10*time.Second))
			}
			b := g.box()
			if b.State != "ready" || b.Removal.Stopped != c.want || b.Removal.StoppedAt.IsZero() {
				t.Fatalf("%s %+v", b.State, b.Removal)
			}
			if !strings.Contains(w.String(), "stopped after 15 minutes: "+c.want) {
				t.Fatal("no O02", w.String())
			}
			g.wantKept()
			if _, work, err := g.s.store.ManagedWork(context.Background()); err != nil || len(work) != 0 {
				t.Fatal("a stopped removal is still worker work", len(work), err)
			}
			sends, calls := g.hold.sends(), g.p.Calls()
			gets, lists := g.st.total()
			for i := 0; i < 100; i++ {
				managedWokenPass(t, g.s, g.t0.Add(16*time.Minute+time.Duration(i)*time.Minute))
			}
			g2, l2 := g.st.total()
			if g.hold.sends() != sends || g2 != gets || l2 != lists || !equalCalls(calls, g.p.Calls()) {
				t.Fatal("a stopped removal kept working", g.hold.sends()-sends, g2-gets, l2-lists, g.p.Calls())
			}
			g.wantKept()
		})
	}
}

// TestManagedRemovalEvidenceAfterCap: qualifying evidence that first
// arrives during a call crossing WaitUntil never drains the box (Astra
// branch r1 P1-1). The pass starts five seconds before the deadline and
// the clock moves ten seconds during the hold send, or during the
// heartbeat read; the run stops and nothing is found or terminated.
func TestManagedRemovalEvidenceAfterCap(t *testing.T) {
	for _, during := range []string{"hold send", "heartbeat read"} {
		t.Run(during, func(t *testing.T) {
			g := newRemovalRig(t)
			h := g.hid()
			start := g.t0.Add(managedRemovalWait - 5*time.Second)
			cross := func() { g.at(start.Add(10 * time.Second)) }
			if during == "hold send" {
				g.hold.cut = func() { cross(); g.beat(h, 0, 0, 0, 0) }
			} else {
				// The hold committed on an earlier pass; the qualifying
				// report is read by a call that ends past the deadline.
				g.at(g.t0)
				if b := g.step(g.t0); b.Removal.HoldCommittedAt.IsZero() || g.hold.sends() != 1 {
					t.Fatalf("first pass: %+v", b.Removal)
				}
				g.beat(h, 0, 0, 0, 0)
				g.st.mu.Lock()
				g.st.onGet = func(key string) {
					if key == g.beatAt {
						cross()
					}
				}
				g.st.mu.Unlock()
			}
			g.at(start)
			b := g.step(start)
			if b.State != "ready" || b.Removal.Stopped != managedStopNoReport || !b.Removal.DrainedAt.IsZero() || b.Removal.HoldCommittedAt.IsZero() {
				t.Fatalf("%s %+v", b.State, b.Removal)
			}
			g.wantKept()
			for i := 0; i < 5; i++ {
				managedWokenPass(t, g.s, start.Add(time.Duration(i+1)*time.Minute))
			}
			if b = g.box(); b.State != "ready" || !b.Removal.DrainedAt.IsZero() {
				t.Fatalf("after the stop: %s %+v", b.State, b.Removal)
			}
			g.wantKept()
		})
	}
}

// TestManagedRemovalNoHoldAfterCap (Fable branch r2 P3-1): the deadline
// check before the hold send reads the clock afresh, so an inventory read
// that crosses WaitUntil sends no hold; the run stops unconfirmed.
func TestManagedRemovalNoHoldAfterCap(t *testing.T) {
	g := newRemovalRig(t)
	start := g.t0.Add(managedRemovalWait - 5*time.Second)
	prefix := provision.RecordsPrefix("abc", "blog")
	g.st.mu.Lock()
	g.st.onList = func(key string) {
		if key == prefix {
			g.at(start.Add(10 * time.Second))
		}
	}
	g.st.mu.Unlock()
	g.at(start)
	b := g.step(start)
	if g.hold.sends() != 0 || b.State != "ready" || b.Removal.Stopped != managedStopHoldUnconfirmed || !b.Removal.HoldSentAt.IsZero() {
		t.Fatalf("%d sends, %s %+v", g.hold.sends(), b.State, b.Removal)
	}
	g.wantKept()
}

func equalCalls(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestManagedRemovalRegistryMismatch: a drained removal whose drain is no
// longer on its registry row holds before anything is revoked or found; a
// removal from before enrolment keeps the failed box's cleanup.
func TestManagedRemovalRegistryMismatch(t *testing.T) {
	g := newRemovalRig(t)
	g.beat(g.hid(), 0, 0, 0, 0)
	if b := g.step(g.t0); b.State != "terminating" {
		t.Fatal(b.State)
	}
	if _, err := g.reg.ClearFleetBoxDraining(g.b.Fleet, g.b.Label, g.drain); err != nil {
		t.Fatal(err)
	}
	if _, err := g.reg.SetFleetBoxDraining(g.b.Fleet, g.b.Label, g.drain+1); err != nil {
		t.Fatal(err)
	}
	b := g.step(g.t0)
	if b.RecoveryReason != "managed_registry_mismatch" || b.TokenRevoked || g.row().TokenHash != g.token || b.NextCleanupAt.IsZero() {
		t.Fatalf("%+v", b)
	}
	if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 {
		t.Fatal(c)
	}

	s, p, _, now := managedWorkerFixture(t)
	b = workerStep(t, s, now)
	if b.CloudID == "" {
		t.Fatal("no cloud id", b.State)
	}
	b = workerAdvance(t, s, b, func(b *managedBox) {
		b.State, b.LastError = "failed", "managed_removed"
		b.Removal = &managedRemoval{Reason: managedRemovalMember, RequestedAt: now, By: "member@example.com"}
	})
	b = workerStep(t, s, now.Add(time.Second))
	if c := p.Calls(); c["Find"] != 1 || c["Terminate"] != 1 || b.RecoveryReason == "managed_registry_mismatch" || !b.TokenRevoked {
		t.Fatalf("drain-0 removal: %v %+v", c, b)
	}
}

// TestManagedRemovalHostClaim: a host-claim console runs no removal step
// and sends no hold.
func TestManagedRemovalHostClaim(t *testing.T) {
	g := newRemovalRig(t)
	g.s.cfg.HostClaim = true
	if err := g.s.stepManagedBox(context.Background(), g.box(), g.t0); !errors.Is(err, errManagedHostClaim) {
		t.Fatal(err)
	}
	if err := g.s.RunManagedFleetsPass(context.Background(), g.t0); !errors.Is(err, errManagedHostClaim) {
		t.Fatal(err)
	}
	unlock := g.s.lockFleet(g.b.Fleet)
	err := g.s.beginManagedRemovalHeld(context.Background(), g.box(), managedRemovalMember, "member@example.com", g.drain, nil, g.t0)
	unlock()
	if !errors.Is(err, errManagedHostClaim) {
		t.Fatal(err)
	}
	if g.hold.sends() != 0 || g.beats() != 0 || g.inventoryReads() != 0 {
		t.Fatal("host-claim console worked", g.hold.sends(), g.beats(), g.inventoryReads())
	}
}

// TestManagedFinishOpWithRemoval: a removed box is neither ready nor
// failed for its operation.
func TestManagedFinishOpWithRemoval(t *testing.T) {
	remove := func(t *testing.T, s *Server, b managedBox, now time.Time) {
		t.Helper()
		next := b
		next.State, next.LastError, next.NextCleanupAt = "failed", "managed_removed", time.Time{}
		next.Removal = &managedRemoval{Reason: managedRemovalMember, RequestedAt: now, By: "member@example.com"}
		if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	op := func(t *testing.T, s *Server) managedOp {
		t.Helper()
		ops, _, err := s.store.ManagedFleet(context.Background(), "abc", "production")
		if err != nil || len(ops) != 1 {
			t.Fatal(ops, err)
		}
		return ops[0]
	}
	s, _, now := managedE2E(t, 3)
	e2ePass(t, s, now)
	for _, b := range e2eBoxes(t, s) {
		if b.Label == "box-3" {
			remove(t, s, b, now)
			continue
		}
		e2eEnrol(t, s, b)
	}
	if o := op(t, s); o.State != "open" {
		t.Fatal("closed while siblings join", o)
	}
	e2eReady(t, s, now.Add(time.Minute))
	if o := op(t, s); o.State != "done" || o.Error != "" {
		t.Fatalf("one removed: %+v", o)
	}

	s, _, now = managedE2E(t, 3)
	e2ePass(t, s, now)
	for _, b := range e2eBoxes(t, s) {
		remove(t, s, b, now)
	}
	managedWokenPass(t, s, now.Add(time.Second))
	if o := op(t, s); o.State != "done" || o.Error != "" {
		t.Fatalf("every box removed: %+v", o)
	}
}

// TestManagedRemovalIdempotentBegin: beginning an active removal changes
// nothing; a ready box with a stopped removal re-runs only with its own
// drain start.
func TestManagedRemovalIdempotentBegin(t *testing.T) {
	g := newRemovalRig(t)
	before := g.box()
	g.begin(g.t0.Add(time.Minute))
	if after := g.box(); after.storedLaunch != before.storedLaunch {
		t.Fatal("active removal rewritten")
	}
	g.hold.reply = holdNever
	for i := 0; i <= 15; i++ {
		g.step(g.t0.Add(time.Duration(i) * time.Minute))
	}
	unlock := g.s.lockFleet(g.b.Fleet)
	err := g.s.beginManagedRemovalHeld(context.Background(), g.box(), managedRemovalMember, "member@example.com", g.drain+1, nil, g.t0.Add(time.Hour))
	unlock()
	if !errors.Is(err, errManagedRemoveDrain) {
		t.Fatal(err)
	}
}

// managedTestDrained moves a ready box to terminating the one way the store
// allows: a member removal whose hold committed and that drained at at.
// Write it with workerDrain, whose CAS clock reads at.
func managedTestDrained(b *managedBox, at time.Time) {
	b.Removal = &managedRemoval{Reason: managedRemovalMember, RequestedAt: at, By: "member@example.com", DrainStart: at.UnixNano(),
		WaitUntil: at.Add(managedRemovalWait), HoldID: testHoldID, HoldCommittedAt: at, DrainedAt: at}
	b.State = "terminating"
}

// workerDrain writes managedTestDrained(b, at) straight to the store, as
// the worker's settle would: the store guard reads its deadline clock from
// the CAS context (saveManagedBox installs managedCurrentTime in
// production), so the fixture gives it the fixture's own time, at.
func workerDrain(t *testing.T, s *Server, b managedBox, at time.Time) managedBox {
	t.Helper()
	next := b
	managedTestDrained(&next, at)
	ctx := withManagedCASClock(context.Background(), func() time.Time { return at })
	if ok, err := s.store.AdvanceManagedBox(ctx, b, next); err != nil || !ok {
		t.Fatalf("drain: %v %v", ok, err)
	}
	return workerBox(t, s)
}

// ---- the member door (managed fleets 2c-lite Task 5) ----

// removeDoor calls the remove door as member@example.com of account abc's
// fleet with label; body "" is the CLI's empty object.
func removeDoor(s *Server, account, fleet, label, body string) *httptest.ResponseRecorder {
	if body == "" {
		body = "{}"
	}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("account", account)
	r.SetPathValue("fleet", fleet)
	r.SetPathValue("label", label)
	r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "member@example.com"}))
	w := httptest.NewRecorder()
	s.handleAPIManagedBoxRemove(w, r)
	return w
}

// removeDoorMember makes s's door callable: CLI limits and a member of
// account abc (created when absent).
func removeDoorMember(t *testing.T, s *Server) {
	t.Helper()
	s.cli = newCLILimits()
	if acct, err := s.store.AccountBySqid("abc"); err != nil || acct == nil {
		if err := s.store.CreateAccount(42, "abc", "shop", "owner@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.store.AddMember(42, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// wantOutcome asserts a 200 with outcome.
func wantOutcome(t *testing.T, w *httptest.ResponseRecorder, outcome managedRemoveOutcome) {
	t.Helper()
	var out struct {
		Outcome string `json:"outcome"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Outcome != string(outcome) {
		t.Fatalf("want 200 %s, got %d %s", outcome, w.Code, w.Body)
	}
}

// wantRemoveRefusal asserts status with exactly msg as the error.
func wantRemoveRefusal(t *testing.T, w *httptest.ResponseRecorder, status int, msg string) {
	t.Helper()
	var out struct {
		Error string `json:"error"`
	}
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Error != msg {
		t.Fatalf("want %d %q, got %d %s", status, msg, w.Code, w.Body)
	}
}

// doorRig is a ready rig whose door is callable at t0.
func doorRig(t *testing.T) *removalRig {
	t.Helper()
	g := newReadyRig(t)
	removeDoorMember(t, g.s)
	at := g.t0
	g.s.managedClock = func() time.Time { return at }
	return g
}

// at sets the door's clock.
func (g *removalRig) at(now time.Time) { g.s.managedClock = func() time.Time { return now } }

func (g *removalRig) remove() *httptest.ResponseRecorder {
	return removeDoor(g.s, "abc", g.b.Fleet, g.b.Label, "")
}

func removalEvents(t *testing.T, s *Server) []string {
	t.Helper()
	evs, err := s.store.Events(42, "shop", 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		if e.Action == "fleet-remove-box" {
			out = append(out, e.Detail)
		}
	}
	return out
}

// TestManagedBoxRemoveDoor walks the door over every box state.
func TestManagedBoxRemoveDoor(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		g := doorRig(t)
		wantOutcome(t, g.remove(), managedRemoveStarted)
		row, b := g.row(), g.box()
		r := b.Removal
		if row.DrainingSince == 0 || r == nil || r.DrainStart != row.DrainingSince || r.Reason != managedRemovalMember || r.By != "member@example.com" ||
			!r.WaitUntil.Equal(g.t0.Add(managedRemovalWait)) || r.HoldID == "" || b.State != "ready" || !b.DrainClearCompleted {
			t.Fatalf("stamp: row %+v removal %+v", row, r)
		}
		if ev := removalEvents(t, g.s); len(ev) != 1 || ev[0] != "began removing shop/"+g.b.Label+" (cli)" {
			t.Fatal("audit", ev)
		}
		if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 {
			t.Fatal("the door called the provider", c)
		}
		// Removing again while it runs changes nothing.
		before := g.box().storedLaunch
		wantOutcome(t, g.remove(), managedRemoveAlreadyRemoving)
		if g.box().storedLaunch != before || g.row().DrainingSince != row.DrainingSince || len(removalEvents(t, g.s)) != 1 {
			t.Fatal("already removing changed something")
		}
	})
	t.Run("enrolled", func(t *testing.T) {
		s, b, now := readyFixture(t)
		removeDoorMember(t, s)
		s.managedClock = func() time.Time { return now }
		p := s.cfg.ManagedCompute.(*compute.Fake)
		p.SetState(b.CloudID, compute.StateRunning)
		reg, _ := registry.Open(s.cfg.Registry)
		t.Cleanup(func() { reg.Close() })
		token := managedRegRow(t, reg, b).TokenHash
		wantOutcome(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), managedRemoveStarted)
		b = workerBox(t, s)
		if b.State != "failed" || b.LastError != "managed_removed" || b.Removal == nil || b.Removal.DrainStart != 0 || b.Removal.HoldID != "" || b.Removal.By != "member@example.com" {
			t.Fatalf("enrolled removal: %+v %+v", b, b.Removal)
		}
		b = workerStep(t, s, now.Add(time.Second))
		if row := managedRegRow(t, reg, b); row.TokenHash == token || p.Calls()["Terminate"] != 1 || b.State != "terminating" {
			t.Fatalf("cleanup: %+v %v %s", row, p.Calls(), b.State)
		}
		b = removalSettle(t, s, now.Add(2*time.Second))
		if row := managedRegRow(t, reg, b); b.State != "terminated" || row.Status != "detached" || p.Calls()["Terminate"] != 1 {
			t.Fatalf("settled: %s %+v %v", b.State, row, p.Calls())
		}
		wantOutcome(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), managedRemoveAlreadyRemoved)
	})
	for _, lose := range []bool{false, true} {
		t.Run(fmt.Sprintf("before-enrolment-lost-reply-%v", lose), func(t *testing.T) {
			s, p, _, now := managedWorkerFixture(t)
			removeDoorMember(t, s)
			s.managedClock = func() time.Time { return now }
			p.LoseLaunchResponse = lose
			b := workerStep(t, s, now)
			if lose && (b.State != "launching" || b.CloudID != "") || !lose && b.CloudID == "" {
				t.Fatalf("fixture: %s %q", b.State, b.CloudID)
			}
			p.LoseLaunchResponse = false
			writes := boxWrites(t, s)
			wantOutcome(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), managedRemoveStarted)
			b = workerBox(t, s)
			if n := writes(); n != 1 || b.State != "failed" || b.Removal == nil || b.Removal.DrainStart != 0 {
				t.Fatalf("one write: %d %+v", n, b)
			}
			b = removalSettle(t, s, now.Add(time.Second))
			if c := p.Calls(); b.State != "terminated" || c["Terminate"] != 1 || c["Find"] == 0 || b.RecoveryReason == "managed_registry_mismatch" || b.LastError == "managed_registry_mismatch" {
				t.Fatalf("cleanup: %s %v %+v", b.State, c, b)
			}
		})
	}
	t.Run("reserved", func(t *testing.T) {
		s, p, b, now := managedWorkerFixture(t)
		removeDoorMember(t, s)
		s.managedClock = func() time.Time { return now }
		wantOutcome(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), managedRemoveStarted)
		b = workerBox(t, s)
		if c := p.Calls(); b.State != "terminated" || b.Removal == nil || c["Launch"] != 0 || c["Find"] != 0 || c["Terminate"] != 0 {
			t.Fatalf("reserved: %+v %v", b, p.Calls())
		}
		if got := managedBoxNote(b); got != "removed before its machine launched. the box is detached" {
			t.Fatalf("reserved note: %q", got)
		}
		wantOutcome(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), managedRemoveAlreadyRemoved)
	})
	t.Run("publishing", func(t *testing.T) {
		s, b, now := readyFixture(t)
		removeDoorMember(t, s)
		b = workerAdvance(t, s, b, func(b *managedBox) { b.State, b.ReadyAt = "publishing", now })
		wantRemoveRefusal(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), http.StatusConflict, fmt.Sprintf("%s/%s is publishing its ready record. try again in a minute. nothing changed", b.Fleet, b.Label))
		if after := workerBox(t, s); after.storedLaunch != b.storedLaunch {
			t.Fatal("publishing box changed")
		}
	})
	t.Run("failed-and-terminating", func(t *testing.T) {
		s, b, now := readyFixture(t)
		removeDoorMember(t, s)
		failed := workerAdvance(t, s, b, func(b *managedBox) { b.State, b.LastError = "failed", "managed_readiness_timeout" })
		wantOutcome(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), managedRemoveAlreadyRemoving)
		workerAdvance(t, s, failed, func(b *managedBox) { b.State, b.TerminateAttemptedAt = "terminating", now })
		wantOutcome(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), managedRemoveAlreadyRemoving)
		if workerBox(t, s).Removal != nil {
			t.Fatal("a failed box gained a removal")
		}
	})
	t.Run("refusals", func(t *testing.T) {
		g := doorRig(t)
		wantRemoveRefusal(t, removeDoor(g.s, "abc", g.b.Fleet, "box-77", ""), http.StatusNotFound, "no such box")
		if w := removeDoor(g.s, "other", g.b.Fleet, g.b.Label, ""); w.Code != http.StatusNotFound {
			t.Fatal("other account", w.Code, w.Body)
		}
		if err := g.reg.UpsertFleet(registry.Fleet{Name: "theirs", Account: "zzzz", Managed: true}); err != nil {
			t.Fatal(err)
		}
		if w := removeDoor(g.s, "abc", "theirs", "box-1", ""); w.Code != http.StatusNotFound {
			t.Fatal("another account's fleet", w.Code, w.Body)
		}
		if err := g.reg.UpsertFleet(registry.Fleet{Name: "own", Account: "abc"}); err != nil {
			t.Fatal(err)
		}
		wantRemoveRefusal(t, removeDoor(g.s, "abc", "own", "box-1", ""), http.StatusConflict, msgManagedRemoveBYO)
		before := g.box().storedLaunch
		for _, body := range []string{`{"label":"x"}`, `null`, `[]`, `[{}]`, `1`, `"x"`, `true`, `{}{}`, `{} null`, `{"":0}`} {
			if w := removeDoor(g.s, "abc", g.b.Fleet, g.b.Label, body); w.Code != http.StatusBadRequest {
				t.Fatalf("body %s: %d %s", body, w.Code, w.Body)
			}
			if g.box().storedLaunch != before || g.row().DrainingSince != 0 {
				t.Fatalf("body %s drained or stamped the box", body)
			}
		}
		if err := g.reg.SetFleetBoxStatus(g.b.Fleet, g.b.Label, "detached"); err != nil {
			t.Fatal(err)
		}
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf("%s/%s is detached. there is nothing to remove", g.b.Fleet, g.b.Label))
		if g.box().storedLaunch != before || g.row().DrainingSince != 0 {
			t.Fatal("detached box changed")
		}
		g.s.cli.write = newRateLimiter(1, time.Hour)
		g.remove()
		wantRemoveRefusal(t, g.remove(), http.StatusTooManyRequests, "too many requests. wait a minute and try again")
	})
	t.Run("host-claim", func(t *testing.T) {
		g := doorRig(t)
		g.s.cfg.HostClaim = true
		before := g.box().storedLaunch
		spy := &countUpdates{sqlHandle: g.s.store.db, managed: true}
		g.s.store.db = spy
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, "carlos fleets boxes remove is not available on this console")
		g.s.store.db = spy.sqlHandle
		if spy.n != 0 || spy.reads != 0 || g.box().storedLaunch != before || g.row().DrainingSince != 0 || g.inventoryReads() != 0 {
			t.Fatalf("host-claim console touched the box: %d writes %d reads", spy.n, spy.reads)
		}
		unlock := g.s.lockFleet(g.b.Fleet)
		f, _ := g.reg.GetFleet(g.b.Fleet)
		_, _, err := g.s.removeManagedBoxHeld(context.Background(), f, g.b.Label, "member@example.com", managedRemovalMember, nil, nil, g.t0)
		unlock()
		if !errors.Is(err, errManagedRemoveHostClaim) {
			t.Fatal(err)
		}
	})
	t.Run("stuck", func(t *testing.T) {
		g := doorRig(t)
		g.record("blog-1.example.com", func(r *provision.Record) { r.FleetBox = g.b.Label })
		before := g.box().storedLaunch
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf("cannot remove %s/%s. no other box can take the instances of blog yet. nothing changed", g.b.Fleet, g.b.Label))
		if g.row().DrainingSince != 0 || g.box().Removal != nil || g.box().storedLaunch != before || len(removalEvents(t, g.s)) != 0 {
			t.Fatal("stuck apps changed the box")
		}
	})
}

// boxWrites counts, from now on, the UPDATEs of managed_boxes (a trigger:
// the managed store refuses a wrapped handle).
func boxWrites(t *testing.T, s *Server) func() int {
	t.Helper()
	for _, q := range []string{`CREATE TABLE IF NOT EXISTS test_box_writes(n INTEGER)`, `DELETE FROM test_box_writes`, `INSERT INTO test_box_writes VALUES(0)`,
		`CREATE TRIGGER IF NOT EXISTS test_box_writes AFTER UPDATE ON managed_boxes BEGIN UPDATE test_box_writes SET n=n+1; END`} {
		if _, err := s.store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return func() int {
		var n int
		if err := s.store.db.QueryRow(`SELECT n FROM test_box_writes`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
}

// failStamp makes every write of a removal onto a row that had none fail
// (the drain commits, the stamp does not) until the returned func runs.
func failStamp(t *testing.T, s *Server) (restore func()) {
	t.Helper()
	if _, err := s.store.db.Exec(`CREATE TRIGGER test_fail_stamp BEFORE UPDATE ON managed_boxes
WHEN json_extract(CAST(NEW.launch AS TEXT),'$.removal') IS NOT NULL AND json_extract(CAST(OLD.launch AS TEXT),'$.removal') IS NULL
BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := s.store.db.Exec(`DROP TRIGGER test_fail_stamp`); err != nil {
			t.Fatal(err)
		}
	}
}

// countUpdates counts UPDATEs of managed_boxes (and, with managed, every
// read naming the table).
type countUpdates struct {
	sqlHandle
	n, reads int
	managed  bool
}

func (c *countUpdates) ExecContext(ctx context.Context, q string, a ...any) (sql.Result, error) {
	if strings.HasPrefix(q, "UPDATE managed_boxes") {
		c.n++
	}
	return c.sqlHandle.ExecContext(ctx, q, a...)
}
func (c *countUpdates) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	if c.managed && strings.Contains(q, "managed_boxes") {
		c.reads++
	}
	return c.sqlHandle.QueryContext(ctx, q, a...)
}

// managedRegRow is b's registry row.
func managedRegRow(t *testing.T, reg *registry.Registry, b managedBox) registry.FleetBox {
	t.Helper()
	rows, err := reg.ListFleetBoxes(b.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Label == b.Label {
			return r
		}
	}
	t.Fatal("no registry row")
	return registry.FleetBox{}
}

// removalSettle steps the one box every simulated minute until it is
// terminated or an hour has passed, and returns it.
func removalSettle(t *testing.T, s *Server, from time.Time) managedBox {
	t.Helper()
	b := workerBox(t, s)
	for i := 0; i < 60 && b.State != "terminated"; i++ {
		b = workerStep(t, s, from.Add(time.Duration(i)*time.Minute))
	}
	return b
}

// TestManagedBoxRemoveLastBox: on a one-box fleet the drain's own rules
// decide; nothing is stamped when an app has nowhere to go.
func TestManagedBoxRemoveLastBox(t *testing.T) {
	g := doorRig(t)
	g.record("blog-1.example.com", func(r *provision.Record) { r.FleetBox = "" })
	wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf("cannot remove %s/%s. no other box can take the instances of blog yet. nothing changed", g.b.Fleet, g.b.Label))
	if g.row().DrainingSince != 0 || g.box().Removal != nil {
		t.Fatal("changed")
	}
	g.unrecord("blog-1.example.com")
	wantOutcome(t, g.remove(), managedRemoveStarted)
}

// TestManagedBoxRemoveIdempotentAfterDrain is Review Focus 2: the drain
// committed and the stamp did not (a console that died between them).
// The box stays ready and draining with no removal; a re-run adopts the
// first drain start, drains nothing twice and terminates nothing.
func TestManagedBoxRemoveIdempotentAfterDrain(t *testing.T) {
	g := doorRig(t)
	restore := failStamp(t, g.s)
	wantRemoveRefusal(t, g.remove(), http.StatusServiceUnavailable, "could not start the removal. try again")
	restore()
	first := g.row().DrainingSince
	if first == 0 || g.box().Removal != nil || g.box().State != "ready" {
		t.Fatalf("after the failed stamp: drain %d, %+v", first, g.box())
	}
	// A worker pass meanwhile neither clears the drain nor terminates.
	g.step(g.t0.Add(30 * time.Second))
	if g.row().DrainingSince != first || g.p.Calls()["Terminate"] != 0 {
		t.Fatal("the worker cleared the member's drain or terminated", g.row(), g.p.Calls())
	}
	g.s = restartManagedWorker(t, g.s)
	g.s.managedHold = g.hold
	removeDoorMember(t, g.s)
	g.at(g.t0.Add(time.Minute))
	wantOutcome(t, g.remove(), managedRemoveStarted)
	b := g.box()
	if b.Removal == nil || b.Removal.DrainStart != first || g.row().DrainingSince != first || !b.Removal.WaitUntil.Equal(g.t0.Add(time.Minute+managedRemovalWait)) {
		t.Fatalf("re-run: drain %d, removal %+v", g.row().DrainingSince, b.Removal)
	}
	if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 {
		t.Fatal("provider calls", c)
	}
}

// TestManagedBoxRemoveRerunAfterStop: a stopped removal re-runs through
// the door with its drain, hold id and recorded commit kept, a fresh
// wait and the worker woken; the stop log says what still ran.
func TestManagedBoxRemoveRerunAfterStop(t *testing.T) {
	for _, stop := range []string{managedStopHoldUnconfirmed, managedStopInstancesRunning} {
		t.Run(stop, func(t *testing.T) {
			logs := captureLog(t)
			g := doorRig(t)
			wantOutcome(t, g.remove(), managedRemoveStarted)
			first := g.box().Removal
			if stop == managedStopHoldUnconfirmed {
				g.hold.reply = holdNever
			} else {
				g.beat(first.HoldID, 1, 0, 0, 0)
			}
			var b managedBox
			for i := 0; i <= 15; i++ {
				b = g.step(g.t0.Add(time.Duration(i) * time.Minute))
			}
			if b.Removal.Stopped != stop {
				t.Fatalf("stopped %q, want %q", b.Removal.Stopped, stop)
			}
			if stop == managedStopInstancesRunning && !strings.Contains(logs.String(), "stopped after 15 minutes: instances_running (records naming the box: 0; last report: held_active 1, registry 0)") {
				t.Fatalf("stop log lacks the counts:\n%s", logs)
			}
			committed := b.Removal.HoldCommittedAt
			g.s.managedWorker.mu.Lock()
			gen := g.s.managedWorker.generation
			g.s.managedWorker.mu.Unlock()
			rerun := g.t0.Add(20 * time.Minute)
			g.at(rerun)
			wantOutcome(t, g.remove(), managedRemoveStarted)
			r := g.box().Removal
			if r.Stopped != "" || !r.StoppedAt.IsZero() || !r.WaitUntil.Equal(rerun.Add(managedRemovalWait)) || r.DrainStart != first.DrainStart ||
				r.HoldID != first.HoldID || !r.HoldCommittedAt.Equal(committed) || r.LastReport != nil || r.RunningReported || g.row().DrainingSince != first.DrainStart {
				t.Fatalf("re-run: %+v", r)
			}
			g.s.managedWorker.mu.Lock()
			woken := g.s.managedWorker.generation > gen
			g.s.managedWorker.mu.Unlock()
			if !woken {
				t.Fatal("worker not woken")
			}
			g.wantKeptDrain(first.DrainStart)
		})
	}
}

// wantKeptDrain: nothing was terminated or revoked, the drain is the
// removal's own and the box still counts.
func (g *removalRig) wantKeptDrain(drain int64) {
	g.t.Helper()
	g.drain = drain
	g.wantKept()
}

// TestManagedBoxRemoveFreshlyReady: a box whose enrolment drain is still
// set (the worker has not cleared it yet) is drained by the door, which
// saves the row first; the stamp lands on the reloaded row.
func TestManagedBoxRemoveFreshlyReady(t *testing.T) {
	g := doorRig(t)
	b := g.box()
	if b.EnrolDrainStart == 0 {
		t.Fatal("fixture has no enrolment drain")
	}
	if b.DrainClearCompleted {
		b = workerAdvance(t, g.s, b, func(b *managedBox) { b.DrainClearCompleted = false })
		if _, err := g.reg.SetFleetBoxDraining(b.Fleet, b.Label, b.EnrolDrainStart); err != nil {
			t.Fatal(err)
		}
	}
	if row := g.row(); row.DrainingSince != b.EnrolDrainStart {
		t.Fatalf("fixture: row %+v", row)
	}
	wantOutcome(t, g.remove(), managedRemoveStarted)
	b = g.box()
	row := g.row()
	if !b.DrainClearCompleted || b.Removal == nil || row.DrainingSince == b.EnrolDrainStart || b.Removal.DrainStart != row.DrainingSince {
		t.Fatalf("freshly ready: row %+v box %+v", row, b.Removal)
	}
}

// TestFleetDrainKeepsRemovalDrain: no drain door clears a removal's
// drain (Fable P3-5: the box would sit in terminating on
// managed_registry_mismatch with no re-run path). The hard case is a
// removal that adopted the enrolment drain's own start before the clear
// ran (Fable P2-1): carlos fleets drain, and a remove re-run, on that box
// keep it.
func TestFleetDrainKeepsRemovalDrain(t *testing.T) {
	g := doorRig(t)
	b := g.box()
	enrol := b.EnrolDrainStart
	if b.DrainClearCompleted {
		b = workerAdvance(t, g.s, b, func(b *managedBox) { b.DrainClearCompleted = false })
	}
	if _, err := g.reg.SetFleetBoxDraining(b.Fleet, b.Label, enrol); err != nil || g.row().DrainingSince != enrol {
		t.Fatal(err, g.row())
	}
	g.drain = enrol
	g.begin(g.t0)
	// A row written before the begin write owned the drain.
	workerAdvance(t, g.s, g.box(), func(b *managedBox) { b.DrainClearCompleted = false })
	if _, err := g.s.drainBox(context.Background(), b.Fleet, b.Label, nil); err != nil {
		t.Fatal(err)
	}
	if g.row().DrainingSince != enrol {
		t.Fatal("carlos fleets drain cleared the removal's drain", g.row())
	}
	g.hold.reply = holdNever
	for i := 0; i <= 15; i++ {
		g.step(g.t0.Add(time.Duration(i) * time.Minute))
	}
	if g.box().Removal.Stopped == "" {
		t.Fatal("not stopped")
	}
	g.at(g.t0.Add(20 * time.Minute))
	wantOutcome(t, g.remove(), managedRemoveStarted)
	if r := g.box().Removal; g.row().DrainingSince != enrol || r.DrainStart != enrol || r.Stopped != "" {
		t.Fatal("the re-run cleared or replaced the removal's drain", g.row(), r)
	}
}

// ---- the fleet door (managed fleets 2c-lite Task 6) ----

// fleetRig is managed fleet shop of account abc (id 42, sqid abc) with n
// ready boxes, its operation closed, a member door, a counting holder and
// app blog created but not placed.
type fleetRig struct {
	t    *testing.T
	s    *Server
	p    *compute.Fake
	reg  *registry.Registry
	now  time.Time
	hold *testHolder
}

func newFleetRig(t *testing.T, n int) *fleetRig {
	t.Helper()
	ctx := context.Background()
	s, _ := managedPreparationFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	r := managedReq("shop", "abc")
	r.Boxes = n
	op, bs, _, err := s.reserveManagedFleet(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.prepareManagedFleet(ctx, op, bs); err != nil {
		t.Fatal(err)
	}
	now := bs[0].CreatedAt.Add(time.Second)
	g := &fleetRig{t: t, s: s, p: s.cfg.ManagedCompute.(*compute.Fake), now: now, hold: &testHolder{}}
	if g.reg, err = registry.Open(s.cfg.Registry); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.reg.Close() })
	g.pass(now)
	if s.cfg.Key == nil {
		pub, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		s.cfg.Key, s.cfg.ReleasePub = priv, pub
	}
	readyStable(t, s, "v0.34.0")
	for _, b := range g.boxes() {
		next := b
		next.State, next.EnrolDrainStart = "enrolled", 123
		if ok, err := s.store.AdvanceManagedBox(ctx, b, next); err != nil || !ok {
			t.Fatalf("enrol %s: %v %v", b.Label, ok, err)
		}
		if err := g.reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, 123); err != nil {
			t.Fatal(err)
		}
		readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
	}
	s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}
	for i := 1; i <= 3; i++ {
		g.pass(now.Add(time.Duration(i) * time.Second))
	}
	for _, b := range g.boxes() {
		if b.State != "ready" || b.CloudID == "" {
			t.Fatalf("fixture: %s %s %q", b.Label, b.State, b.CloudID)
		}
		g.p.SetState(b.CloudID, compute.StateRunning)
	}
	ops, _, _ := s.store.ManagedFleet(ctx, "abc", "shop")
	if len(ops) != 1 || ops[0].State == "open" {
		t.Fatalf("fixture operation: %+v", ops)
	}
	removeDoorMember(t, s)
	if _, err := s.store.CreateAppIn(42, "blog", "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	s.managedHold = g.hold
	g.now = now.Add(time.Minute)
	g.s.managedClock = func() time.Time { return g.now }
	return g
}

// setState forces box label's state, column and launch blob alike (a
// state the store's own transitions would not take from ready).
func (g *fleetRig) setState(label, state string) {
	g.t.Helper()
	if _, err := g.s.store.db.Exec(`UPDATE managed_boxes SET state=?, launch=CAST(json_set(CAST(launch AS TEXT),'$.State',?) AS BLOB) WHERE fleet='shop' AND label=?`, state, state, label); err != nil {
		g.t.Fatal(err)
	}
}

func (g *fleetRig) pass(at time.Time) {
	g.t.Helper()
	if err := g.s.managedFleetsPass(context.Background(), at); err != nil {
		g.t.Fatal(err)
	}
}

func (g *fleetRig) boxes() []managedBox {
	g.t.Helper()
	_, bs, err := g.s.store.ManagedFleet(context.Background(), "abc", "shop")
	if err != nil {
		g.t.Fatal(err)
	}
	return bs
}

// fleetRemoveDoor calls the fleet remove door as member@example.com; body
// "" is the CLI's empty object.
func fleetRemoveDoor(s *Server, account, fleet, body string) *httptest.ResponseRecorder {
	if body == "" {
		body = "{}"
	}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("account", account)
	r.SetPathValue("fleet", fleet)
	r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "member@example.com"}))
	w := httptest.NewRecorder()
	s.handleAPIManagedFleetRemove(w, r)
	return w
}

func (g *fleetRig) remove() *httptest.ResponseRecorder {
	return fleetRemoveDoor(g.s, "abc", "shop", "")
}

// wantStarted asserts a 200 with started n.
func wantStarted(t *testing.T, w *httptest.ResponseRecorder, n int) {
	t.Helper()
	var out struct {
		Started *int `json:"started"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Started == nil || *out.Started != n {
		t.Fatalf("want 200 started %d, got %d %s", n, w.Code, w.Body)
	}
}

func (g *fleetRig) accepted() bool {
	g.t.Helper()
	on, err := g.s.store.ManagedFleetRemovalAccepted(context.Background(), "shop")
	if err != nil {
		g.t.Fatal(err)
	}
	return on
}

func (g *fleetRig) gate() bool {
	g.t.Helper()
	on, err := g.s.store.ManagedFleetRemoving(context.Background(), "shop")
	if err != nil {
		g.t.Fatal(err)
	}
	return on
}

// fleetState is everything a refused fleet removal must leave as it was.
type fleetState struct {
	launches map[string]string
	rows     map[string]registry.FleetBox
	gate     bool
	events   int
}

func (g *fleetRig) state() fleetState {
	g.t.Helper()
	st := fleetState{launches: map[string]string{}, rows: map[string]registry.FleetBox{}, gate: g.gate(), events: len(fleetRemoveEvents(g.t, g.s))}
	for _, b := range g.boxes() {
		st.launches[b.Label] = b.State + " " + b.storedLaunch
	}
	rows, err := g.reg.ListFleetBoxes("shop")
	if err != nil {
		g.t.Fatal(err)
	}
	for _, r := range rows {
		st.rows[r.Label] = r
	}
	return st
}

// wantUnchanged: no box stamped, drained or revoked, the gate as it was,
// no provider call and no audit line.
func (g *fleetRig) wantUnchanged(before fleetState) {
	g.t.Helper()
	after := g.state()
	if !reflect.DeepEqual(before, after) {
		g.t.Fatalf("changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 || c["Lookup"] != 0 {
		g.t.Fatal("provider calls", c)
	}
}

func fleetRemoveEvents(t *testing.T, s *Server) []string {
	t.Helper()
	evs, err := s.store.Events(42, "shop", 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		if e.Action == "fleet-remove" {
			out = append(out, e.Detail)
		}
	}
	return out
}

// routePlace gives app a route placing it on shop from an older build
// (no placement column): outside the column gate.
func (g *fleetRig) routePlace(app, host string) {
	g.t.Helper()
	if err := g.reg.Upsert(registry.Route{Host: host, Kind: "instance", App: app, Account: "abc", Region: "fleet/shop"}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *fleetRig) unroute(host string) {
	g.t.Helper()
	if err := g.reg.Delete(host); err != nil {
		g.t.Fatal(err)
	}
}

// beatHeld writes, for every ready box with a removal, the heartbeat its
// hold waits for: this removal's hold id and nothing running.
func (g *fleetRig) beatHeld() {
	g.t.Helper()
	for _, b := range g.boxes() {
		if b.State == "ready" && b.Removal != nil && b.Removal.HoldID != "" {
			zero := 0
			readyBeatIn(g.t, g.s.cfg.Releases, b, status.Box{Label: b.Label, GeneratedAt: time.Now().UTC(), ManagedHold: b.Removal.HoldID, ManagedHeldActive: &zero})
		}
	}
}

// drive runs one worker pass a minute from at (heartbeats first) until
// done or n passes; it returns the next pass's time.
func (g *fleetRig) drive(at time.Time, n int, done func([]managedBox) bool) time.Time {
	g.t.Helper()
	for i := 0; i < n && !done(g.boxes()); i++ {
		g.beatHeld()
		g.pass(at)
		at = at.Add(time.Minute)
	}
	return at
}

func allTerminated(bs []managedBox) bool {
	for _, b := range bs {
		if b.State != "terminated" {
			return false
		}
	}
	return true
}

func (g *fleetRig) account() *Account {
	g.t.Helper()
	acct, err := g.s.store.AccountBySqid("abc")
	if err != nil || acct == nil {
		g.t.Fatal("account", err)
	}
	return acct
}

func (g *fleetRig) placement(app string) string {
	g.t.Helper()
	p, err := g.s.store.AppPlacement(42, app)
	if err != nil {
		g.t.Fatal(err)
	}
	return p
}

// TestManagedFleetRemoveDoor walks the fleet door's refusals (each leaves
// everything as it was) and its starts.
func TestManagedFleetRemoveDoor(t *testing.T) {
	refusals := []struct {
		name   string
		setup  func(g *fleetRig)
		status int
		msg    string
	}{
		{"placed-by-column", func(g *fleetRig) {
			if err := g.s.store.SetAppPlacement(42, "blog", "fleet/shop"); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, "cannot remove fleet shop while apps are placed on it: blog. move them with carlos apps place, then try again. nothing changed"},
		{"placed-by-route-only", func(g *fleetRig) { g.routePlace("blog", "blog.example.com") },
			http.StatusConflict, "cannot remove fleet shop while apps are placed on it: blog. move them with carlos apps place, then try again. nothing changed"},
		{"trashed-app-still-placed", func(g *fleetRig) {
			if err := g.s.store.SetAppPlacement(42, "blog", "fleet/shop"); err != nil {
				t.Fatal(err)
			}
			if err := g.s.store.TrashAppRow(42, "blog", time.Now()); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, "cannot remove fleet shop while apps are placed on it: blog. move them with carlos apps place, then try again. nothing changed"},
		{"operation-open", func(g *fleetRig) {
			if _, err := g.s.store.db.Exec(`UPDATE managed_ops SET state='open' WHERE fleet='shop'`); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, "fleet shop has an operation in progress. wait for it to finish with carlos fleets show shop, then try again. nothing changed"},
		{"publishing-box", func(g *fleetRig) {
			g.setState("box-2", "publishing")
		}, http.StatusConflict, "shop/box-2 is publishing its ready record. try again in a minute. nothing changed"},
		{"host-claim", func(g *fleetRig) { g.s.cfg.HostClaim = true }, http.StatusConflict, "carlos fleets remove is not available on this console"},
	}
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			g := newFleetRig(t, 3)
			c.setup(g)
			before := g.state()
			wantRemoveRefusal(t, g.remove(), c.status, c.msg)
			g.wantUnchanged(before)
			if g.gate() {
				t.Fatal("gate left set")
			}
		})
	}
	t.Run("byo-other-account-rate-body", func(t *testing.T) {
		g := newFleetRig(t, 1)
		before := g.state()
		if err := g.reg.UpsertFleet(registry.Fleet{Name: "own", Account: "abc"}); err != nil {
			t.Fatal(err)
		}
		wantRemoveRefusal(t, fleetRemoveDoor(g.s, "abc", "own", ""), http.StatusConflict, "carlos fleets remove works on managed fleets only. for your own boxes use carlos fleets drain, then carlos fleets detach-box --terminated")
		if w := fleetRemoveDoor(g.s, "other", "shop", ""); w.Code != http.StatusNotFound {
			t.Fatal("other account", w.Code, w.Body)
		}
		if err := g.reg.UpsertFleet(registry.Fleet{Name: "theirs", Account: "zzzz", Managed: true}); err != nil {
			t.Fatal(err)
		}
		if w := fleetRemoveDoor(g.s, "abc", "theirs", ""); w.Code != http.StatusNotFound {
			t.Fatal("another account's fleet", w.Code, w.Body)
		}
		for _, body := range []string{`{"fleet":"x"}`, `null`, `[]`, `1`, `{}{}`} {
			if w := fleetRemoveDoor(g.s, "abc", "shop", body); w.Code != http.StatusBadRequest {
				t.Fatalf("body %s: %d %s", body, w.Code, w.Body)
			}
		}
		g.wantUnchanged(before)
		g.s.cli.write = newRateLimiter(1, time.Hour)
		fleetRemoveDoor(g.s, "abc", "shop", `null`) // spends the one write, removes nothing
		wantRemoveRefusal(t, g.remove(), http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		g.wantUnchanged(before)
	})
	t.Run("three-ready", func(t *testing.T) {
		g := newFleetRig(t, 3)
		wantStarted(t, g.remove(), 3)
		if !g.gate() {
			t.Fatal("gate not set")
		}
		for _, b := range g.boxes() {
			row := managedRegRow(t, g.reg, b)
			r := b.Removal
			if b.State != "ready" || r == nil || r.Reason != managedRemovalFleet || r.By != "member@example.com" || r.DrainStart == 0 || r.DrainStart != row.DrainingSince || r.HoldID == "" {
				t.Fatalf("%s: %+v %+v", b.Label, r, row)
			}
		}
		if ev := fleetRemoveEvents(t, g.s); len(ev) != 1 || ev[0] != "began removing fleet shop (cli)" {
			t.Fatal("audit", ev)
		}
		if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 {
			t.Fatal("the door called the provider", c)
		}
		// A second request while the removal runs begins nothing new.
		before := g.state()
		wantStarted(t, g.remove(), 3)
		if after := g.state(); !reflect.DeepEqual(before.launches, after.launches) || !reflect.DeepEqual(before.rows, after.rows) {
			t.Fatal("a second request changed the boxes")
		}
		if ev := fleetRemoveEvents(t, g.s); len(ev) != 1 {
			t.Fatal("a retry audited another beginning", ev)
		}
	})
	t.Run("joining-box", func(t *testing.T) {
		g := newFleetRig(t, 2)
		// A box that is still joining while no operation is open: its
		// operation closed (a later box) and this one has not reported.
		b := g.boxes()[1]
		g.setState(b.Label, "enrolled")
		wantStarted(t, g.remove(), 2)
		bs := g.boxes()
		if bs[0].State != "ready" || bs[0].Removal == nil || bs[1].State != "failed" || bs[1].LastError != "managed_removed" || bs[1].Removal == nil || bs[1].Removal.Reason != managedRemovalFleet {
			t.Fatalf("boxes: %+v %+v", bs[0], bs[1])
		}
	})
	t.Run("zero-boxes", func(t *testing.T) {
		g := newFleetRig(t, 1)
		g.setState("box-1", "terminated")
		before := g.state()
		wantStarted(t, g.remove(), 0)
		g.wantUnchanged(before)
	})
}

// TestManagedFleetRemoveKeepsRecords: a whole fleet removed keeps the
// registry fleet row, the fleet owner record and the storage row; no
// storage or provider call beyond Find, Terminate and their confirmations;
// show prints C33.
func TestManagedFleetRemoveKeepsRecords(t *testing.T) {
	g := newFleetRig(t, 2)
	spy := &managedStorageSpy{Fake: g.s.cfg.ManagedStorage.(*fleetstore.Fake)}
	g.s.cfg.ManagedStorage = spy
	launches := g.p.Calls()["Launch"]
	ownerKey := release.FleetOwnerKey("abc", "shop")
	if f, err := g.reg.GetFleet("shop"); err != nil || f == nil {
		t.Fatal("fleet", err)
	} else if err := g.s.writeFleetOwner(context.Background(), *f); err != nil {
		t.Fatal(err)
	}
	owner, _, err := g.s.cfg.Releases.Get(context.Background(), ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	wantStarted(t, g.remove(), 2)
	g.drive(g.now, 90, allTerminated)
	if !allTerminated(g.boxes()) {
		t.Fatalf("not removed: %+v", g.boxes())
	}
	if c := g.p.Calls(); c["Terminate"] != 2 || c["Launch"] != launches {
		t.Fatal("provider calls", c)
	}
	if spy.ensures != 0 || spy.rotations != 0 {
		t.Fatalf("storage calls: %d ensures, %d rotations", spy.ensures, spy.rotations)
	}
	if f, err := g.reg.GetFleet("shop"); err != nil || f == nil || !f.Managed {
		t.Fatal("registry fleet row", f, err)
	}
	if after, _, err := g.s.cfg.Releases.Get(context.Background(), ownerKey); err != nil || string(after) != string(owner) {
		t.Fatal("fleet owner record", err)
	}
	var bucket string
	if err := g.s.store.db.QueryRow(`SELECT bucket FROM managed_fleet_storage WHERE fleet='shop'`).Scan(&bucket); err != nil || bucket == "" {
		t.Fatal("storage row", bucket, err)
	}
	if g.gate() {
		t.Fatal("gate still set after the last box")
	}
	out, err := g.s.managedFleetView(context.Background(), "abc", "shop", nil)
	if err != nil || out.Note != "no boxes. add one with carlos fleets boxes add --boxes 1 shop" {
		t.Fatalf("show: %q %v", out.Note, err)
	}
}

// TestManagedFleetRemoveAppPlacedMidway: an app placed through its routes
// alone (outside the column gate) after the stamps stops every waiting
// box's removal with apps_placed and terminates nothing; show says C26.
func TestManagedFleetRemoveAppPlacedMidway(t *testing.T) {
	g := newFleetRig(t, 2)
	g.hold.reply = holdNever
	wantStarted(t, g.remove(), 2)
	g.routePlace("blog", "blog.example.com")
	g.pass(g.now)
	for _, b := range g.boxes() {
		if b.State != "ready" || b.Removal == nil || b.Removal.Stopped != managedStopAppsPlaced {
			t.Fatalf("%s: %s %+v", b.Label, b.State, b.Removal)
		}
	}
	if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 {
		t.Fatal("provider calls", c)
	}
	out, err := g.s.managedFleetView(context.Background(), "abc", "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range out.Boxes {
		if b.Note != "removal stopped. an app was placed on shop while it was being removed, so no machine was terminated. move the app with carlos apps place, then run carlos fleets remove shop again" {
			t.Fatalf("%s note %q", b.Label, b.Note)
		}
	}
	if !g.gate() {
		t.Fatal("a stopped removal cleared the gate")
	}
}

// TestManagedFleetRemoveGate is Review Focus 5. After the worker's
// terminating CAS for box-1 and before its cleanup pass, every placement
// write refuses on the fleet: the place door (C53, no column or record
// stamped), apps create --place (created unplaced), the backfill
// (skipped), boxes add (C53). A route-only placement holds cleanup before
// Find; once it is gone, box-1 is terminated once. After the last box the
// gate is clear and the place door succeeds.
func TestManagedFleetRemoveGate(t *testing.T) {
	ctx := context.Background()
	g := newFleetRig(t, 2)
	rec := provision.Record{Schema: 1, Host: "blog-1.example.com", Slug: "blog-1", App: "blog", Account: "abc", Channel: "edge", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(ctx, g.s.cfg.Releases, rec); err != nil {
		t.Fatal(err)
	}
	wantStarted(t, g.remove(), 2)
	at := g.drive(g.now, 15, func(bs []managedBox) bool { return bs[0].State == "terminating" })
	b1 := g.boxes()[0]
	if b1.State != "terminating" || !b1.TerminateAttemptedAt.IsZero() || g.p.Calls()["Find"] != 0 {
		t.Fatalf("not at the hook: %s %v", b1.State, g.p.Calls())
	}
	acct := g.account()
	if status, msg := g.s.placeAppTarget(ctx, acct, "blog", "fleet/shop"); status != http.StatusConflict || msg != "fleet shop is being removed. wait until carlos fleets show shop lists only terminated boxes, then try again. nothing changed" {
		t.Fatalf("place door: %d %q", status, msg)
	}
	if got, err := provision.GetRecord(ctx, g.s.cfg.Releases, "abc", "blog", rec.Host); err != nil || got.Region != "" || g.placement("blog") != "" {
		t.Fatalf("place stamped: %+v %v column %q", got, err, g.placement("blog"))
	}
	if outcome, placed, _ := g.s.claimApp(ctx, acct, "news", "member@example.com", "fleet/shop", false, regionReq{}); outcome != claimOK || placed != "" || g.placement("news") != "" {
		t.Fatalf("create --place: %v %q column %q", outcome, placed, g.placement("news"))
	}
	add := managedReq("shop", "abc")
	add.Kind, add.Boxes, add.RequestID = "add", 1, strings.Repeat("b", 22)
	var refusal *managedStoreError
	if _, _, _, err := g.s.reserveManagedFleet(ctx, add); !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Reason != "fleet shop is being removed. wait until carlos fleets show shop lists only terminated boxes, then try again. nothing changed" {
		t.Fatalf("boxes add: %v", err)
	}
	if ops, bs, _ := g.s.store.ManagedFleet(ctx, "abc", "shop"); len(ops) != 1 || len(bs) != 2 {
		t.Fatalf("boxes add left an operation or box: %d ops %d boxes", len(ops), len(bs))
	}
	// The backfill: a legacy route says fleet/shop, the column is empty.
	if _, err := g.s.store.CreateAppIn(42, "legacy", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	g.routePlace("legacy", "legacy.example.com")
	reg, err := openRegistry(g.s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	if target, err := g.s.backfillApp(ctx, reg, *acct, "legacy"); err != nil || target != "" || g.placement("legacy") != "" {
		t.Fatalf("backfill: %q %v column %q", target, err, g.placement("legacy"))
	}
	// That route is a placement outside the gate: cleanup holds before Find,
	// on one placed-apps read and no store call (box-1's pass, counted).
	logs := captureLog(t)
	st := &removalStore{Store: g.s.cfg.Releases, gets: map[string]int{}, lists: map[string]int{}}
	g.s.cfg.Releases = st
	spy := &placedReads{sqlHandle: g.s.store.db}
	g.s.store.db = spy
	err = g.s.stepManagedBox(ctx, b1, at)
	g.s.store.db = spy.sqlHandle
	g.s.cfg.Releases = st.Store
	if gets, lists := st.total(); err != nil || spy.n != 1 || gets != 0 || lists != 0 {
		t.Fatalf("hold pass: %v, %d placed-apps reads, %d gets %d lists", err, spy.n, gets, lists)
	}
	g.pass(at)
	b1 = g.boxes()[0]
	if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 || b1.RecoveryReason != "managed_apps_placed" || !b1.NextCleanupAt.Equal(at.Add(time.Hour)) {
		t.Fatalf("cleanup did not hold: %v %q %v", c, b1.RecoveryReason, b1.NextCleanupAt)
	}
	if !strings.Contains(logs.String(), "console: managed remove shop/box-1: an app is placed on fleet shop; holding before terminate") {
		t.Fatalf("no O16:\n%s", logs)
	}
	g.unroute("legacy.example.com")
	g.drive(at.Add(time.Hour), 90, allTerminated)
	if !allTerminated(g.boxes()) || g.p.Calls()["Terminate"] != 2 {
		t.Fatalf("not removed once each: %v", g.p.Calls())
	}
	if g.gate() {
		t.Fatal("gate still set")
	}
	if status, msg := g.s.placeAppTarget(ctx, acct, "blog", "fleet/shop"); status != 0 || g.placement("blog") != "fleet/shop" {
		t.Fatalf("place after removal: %d %q", status, msg)
	}
}

// TestManagedFleetRemoveGateWrites: the claim placement write and the demo
// reservation refuse a fleet whose gate is set, in their own UPDATE.
func TestManagedFleetRemoveGateWrites(t *testing.T) {
	t.Run("claim", func(t *testing.T) {
		g := newFleetRig(t, 1)
		if err := g.s.store.migrateClaimAppIdentity(); err != nil {
			t.Fatal(err)
		}
		if _, err := g.s.store.db.Exec(`UPDATE apps SET app_id='id-1', claim_op='op-1' WHERE account_id=42 AND app='blog'`); err != nil {
			t.Fatal(err)
		}
		if _, err := g.s.store.SetManagedFleetRemoving(context.Background(), "shop", true); err != nil {
			t.Fatal(err)
		}
		if err := g.s.store.SetClaimAppPlacement(42, "blog", "id-1", "op-1", "fleet/shop"); !errors.Is(err, hostops.ErrPending) || g.placement("blog") != "" {
			t.Fatalf("claim write: %v %q", err, g.placement("blog"))
		}
		if _, err := g.s.store.SetManagedFleetRemoving(context.Background(), "shop", false); err != nil {
			t.Fatal(err)
		}
		if err := g.s.store.SetClaimAppPlacement(42, "blog", "id-1", "op-1", "fleet/shop"); err != nil || g.placement("blog") != "fleet/shop" {
			t.Fatalf("claim write after: %v %q", err, g.placement("blog"))
		}
	})
	t.Run("demo", func(t *testing.T) {
		s := demoTestServer(t)
		in := demoTestAdmission(t, s.cfg.Demo)
		if _, err := s.store.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,removing) VALUES(?,?,?,?,1)`, in.Fleet, in.AccountSqid, "demo-bucket", "eu-west-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.ReserveDemo(t.Context(), in); !errors.Is(err, errManagedFleetRemoving) {
			t.Fatalf("demo create: %v", err)
		}
		var n int
		if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_apps`).Scan(&n); err != nil || n != 0 {
			t.Fatal("demo reserved", n, err)
		}
		if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET removing=0`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.ReserveDemo(t.Context(), in); err != nil {
			t.Fatalf("demo create after: %v", err)
		}
	})
}

// TestManagedFleetRemovePlacedBeforeGate: a placement that commits after
// the door's first checks and before the gate is seen by the read after
// the gate: C27, the gate cleared again, no box drained or stamped.
func TestManagedFleetRemovePlacedBeforeGate(t *testing.T) {
	g := newFleetRig(t, 2)
	before := g.state()
	fleetRemoveBeforeGate = func() {
		if err := g.s.store.SetAppPlacement(42, "blog", "fleet/shop"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { fleetRemoveBeforeGate = nil })
	wantRemoveRefusal(t, g.remove(), http.StatusConflict, "cannot remove fleet shop while apps are placed on it: blog. move them with carlos apps place, then try again. nothing changed")
	g.wantUnchanged(before)
}

// TestManagedFleetRemoveRerun: a console that stopped after the gate was
// set and before any stamp leaves the fleet refusing placement; carlos
// fleets remove again stamps every live box.
func TestManagedFleetRemoveRerun(t *testing.T) {
	ctx := context.Background()
	g := newFleetRig(t, 2)
	restore := failStamp(t, g.s)
	wantRemoveRefusal(t, g.remove(), http.StatusServiceUnavailable, "could not start the removal. try again")
	restore()
	// The request accepted the removal before it touched a box, so the
	// gate stays though it stamped nothing (Paul 2026-11-30); a re-run
	// resumes. A console that died there keeps it the same way:
	if !g.gate() || !g.accepted() {
		t.Fatal("a removal accepted before its first box lost its gate")
	}
	if _, err := g.s.store.SetManagedFleetRemoving(ctx, "shop", true); err != nil {
		t.Fatal(err)
	}
	g = restartFleetRig(t, g)
	for _, b := range g.boxes() {
		if b.Removal != nil {
			t.Fatalf("%s stamped", b.Label)
		}
	}
	if status, _ := g.s.placeAppTarget(ctx, g.account(), "blog", "fleet/shop"); status != http.StatusConflict || g.placement("blog") != "" {
		t.Fatal("placement admitted while the gate is set", status)
	}
	wantStarted(t, g.remove(), 2)
	for _, b := range g.boxes() {
		if b.Removal == nil || b.Removal.Reason != managedRemovalFleet {
			t.Fatalf("%s not stamped: %+v", b.Label, b.Removal)
		}
	}
	if !g.gate() {
		t.Fatal("gate")
	}
}

// restartFleetRig is g on a fresh Server over the same store, registry
// and bucket (a console restart).
func restartFleetRig(t *testing.T, g *fleetRig) *fleetRig {
	t.Helper()
	s := restartManagedWorker(t, g.s)
	s.cli = newCLILimits()
	s.managed.watch, s.managed.snapshot, s.managed.read = g.s.managed.watch, g.s.managed.snapshot, g.s.managed.read
	s.managedExtra = g.s.managedExtra
	s.managedHold = g.hold
	s.managedClock = func() time.Time { return g.now }
	g.s = s
	return g
}

// TestManagedFleetRemoveGateClearAtomic: the gate clears in the same
// transaction that terminates the fleet's last live box. A failure between
// the two writes rolls both back; the next pass completes both, and then
// boxes add and placement succeed.
func TestManagedFleetRemoveGateClearAtomic(t *testing.T) {
	ctx := context.Background()
	g := newFleetRig(t, 1)
	wantStarted(t, g.remove(), 1)
	fail := true
	managedGateClearHook = func() error {
		if fail {
			return errors.New("injected")
		}
		return nil
	}
	t.Cleanup(func() { managedGateClearHook = nil })
	// Every pass fails at the boundary once the machine is confirmed gone:
	// the terminating write and the gate clear roll back together.
	at := g.now
	failed := 0
	for i := 0; i < 30 && failed < 2; i++ {
		g.beatHeld()
		if err := g.s.managedFleetsPass(ctx, at); err != nil {
			failed++
		}
		at = at.Add(time.Minute)
	}
	b := g.boxes()[0]
	if failed != 2 || b.State == "terminated" || !b.TerminationConfirmed || !g.gate() {
		t.Fatalf("half written: %d failed passes, %s confirmed %v gate %v", failed, b.State, b.TerminationConfirmed, g.gate())
	}
	fail = false
	g = restartFleetRig(t, g)
	g.drive(at.Add(time.Hour), 5, allTerminated)
	if !allTerminated(g.boxes()) || g.gate() {
		t.Fatalf("after restart: %+v gate %v", g.boxes(), g.gate())
	}
	if status, msg := g.s.placeAppTarget(ctx, g.account(), "blog", "fleet/shop"); status != 0 {
		t.Fatalf("place: %d %q", status, msg)
	}
	add := managedReq("shop", "abc")
	add.Kind, add.Boxes, add.RequestID = "add", 1, strings.Repeat("c", 22)
	if _, bs, _, err := g.s.reserveManagedFleet(ctx, add); err != nil || len(bs) != 1 {
		t.Fatalf("boxes add: %v %d", err, len(bs))
	}
}

// TestPlacementWritesCarryGate scans the console's Go source: every SQL
// UPDATE of apps that sets placement carries the fleet-removal gate in its
// own statement, so a new placement entry point cannot skip it.
func TestPlacementWritesCarryGate(t *testing.T) {
	const gate = "AND NOT EXISTS (SELECT 1 FROM managed_fleet_storage WHERE removing=1 AND 'fleet/'||fleet=?)"
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	update := regexp.MustCompile(`(?is)\bUPDATE\s+apps\s+SET\s+(.*?)\s+WHERE\b`)
	setsPlacement := regexp.MustCompile(`(?i)(^|[\s,])placement\s*=`)
	space := regexp.MustCompile(`\s+`)
	found := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			sqlText, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			sqlText = space.ReplaceAllString(sqlText, " ")
			for _, m := range update.FindAllStringSubmatch(sqlText, -1) {
				if !setsPlacement.MatchString(m[1]) {
					continue
				}
				found++
				if !strings.Contains(sqlText, gate) {
					t.Errorf("%s: a placement UPDATE without the fleet-removal gate: %s", fset.Position(lit.Pos()), sqlText)
				}
			}
			return true
		})
	}
	if found < 4 {
		t.Fatalf("found %d placement UPDATEs, want at least the four known (two in store.go, the claim and the demo)", found)
	}
}

// TestPlacementGateUnderClaimSQL: on a gated store (a host-claim console)
// the gated placement UPDATE runs inside an app's claim view: its read of
// the fleet-removal gate is allowed, and a set gate still refuses it.
func TestPlacementGateUnderClaimSQL(t *testing.T) {
	s := openGatedStore(t)
	seedGateApp(t, s)
	if _, err := s.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,removing) VALUES('gone','acct7','b','eu-west-1',1)`); err != nil {
		t.Fatal(err)
	}
	err := s.withClaimSQL(gateCtx(t), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		if err := v.claimRawSetAppPlacement(gateAcct, "blog", "fleet/gone"); !errors.Is(err, errAppPlacementUnwritten) {
			t.Errorf("gated fleet: %v", err)
		}
		if err := v.claimRawSetAppPlacement(gateAcct, "blog", "fleet/shop"); err != nil {
			t.Errorf("open fleet: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := countWhere(t, s, "apps", "app = 'blog' AND placement = 'fleet/shop'"); n != 1 {
		t.Fatalf("placement rows = %d", n)
	}
}

// placedReads counts AppsPlacedOn's query (the placed-apps read).
type placedReads struct {
	sqlHandle
	n int
}

func (p *placedReads) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	if strings.Contains(q, "FROM apps JOIN accounts") && strings.Contains(q, "apps.placement = ?") {
		p.n++
	}
	return p.sqlHandle.QueryContext(ctx, q, a...)
}

// TestManagedFleetRemoveCoversEveryBox is Astra P1-1: while the fleet's
// gate is set, every box of it re-checks the placed apps before Find,
// whatever its own removal's reason: a member removal begun first, a
// stopped member removal the fleet request resumed, a failed box with no
// stamp. A route-only placement after the terminating CAS holds each with
// zero Find and Terminate; each keeps its own removal identity.
func TestManagedFleetRemoveCoversEveryBox(t *testing.T) {
	ctx := context.Background()
	terminating := func(bs []managedBox) bool { return bs[0].State == "terminating" }
	holds := func(t *testing.T, g *fleetRig, at time.Time, label string) {
		t.Helper()
		g.routePlace("blog", "blog.example.com")
		for _, b := range g.boxes() {
			if b.Label != label {
				continue
			}
			if err := g.s.stepManagedBox(ctx, b, at); err != nil {
				t.Fatal(err)
			}
		}
		var b managedBox
		for _, x := range g.boxes() {
			if x.Label == label {
				b = x
			}
		}
		if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 || b.RecoveryReason != "managed_apps_placed" {
			t.Fatalf("%s did not hold: %v %q %s", label, c, b.RecoveryReason, b.State)
		}
	}
	t.Run("member-removal-first", func(t *testing.T) {
		g := newFleetRig(t, 2)
		wantOutcome(t, removeDoor(g.s, "abc", "shop", "box-1", ""), managedRemoveStarted)
		wantStarted(t, g.remove(), 2)
		if ev := fleetRemoveEvents(t, g.s); len(ev) != 1 {
			t.Fatal("audit", ev)
		}
		at := g.drive(g.now, 15, terminating)
		b := g.boxes()[0]
		if b.State != "terminating" || b.Removal.Reason != managedRemovalMember {
			t.Fatalf("box-1: %s %+v", b.State, b.Removal)
		}
		holds(t, g, at, "box-1")
	})
	t.Run("resumed-stopped-member-removal", func(t *testing.T) {
		g := newFleetRig(t, 2)
		g.hold.reply = holdNever
		wantOutcome(t, removeDoor(g.s, "abc", "shop", "box-1", ""), managedRemoveStarted)
		// The box never confirms its hold (no reply, no heartbeat carrying
		// it): the removal stops at its cap.
		at := g.now
		for i := 0; i < 17 && g.boxes()[0].Removal.Stopped == ""; i++ {
			g.pass(at)
			at = at.Add(time.Minute)
		}
		if r := g.boxes()[0].Removal; r.Stopped != managedStopHoldUnconfirmed {
			t.Fatalf("not stopped: %+v", r)
		}
		g.hold.reply = nil
		g.now = at
		wantStarted(t, g.remove(), 2)
		if ev := fleetRemoveEvents(t, g.s); len(ev) != 1 {
			t.Fatal("a resumed removal is a beginning", ev)
		}
		b := g.boxes()[0]
		if b.Removal.Stopped != "" || b.Removal.Reason != managedRemovalMember {
			t.Fatalf("box-1 resumed: %+v", b.Removal)
		}
		at = g.drive(at, 15, terminating)
		holds(t, g, at, "box-1")
	})
	t.Run("failed-box-no-stamp", func(t *testing.T) {
		g := newFleetRig(t, 2)
		g.setState("box-2", "failed")
		wantStarted(t, g.remove(), 2)
		if b := g.boxes()[1]; b.State != "failed" || b.Removal != nil {
			t.Fatalf("box-2: %s %+v", b.State, b.Removal)
		}
		holds(t, g, g.now, "box-2")
	})
}

// TestManagedFleetRemoveClearFails is Astra P2-2: a refusal whose gate
// cannot be cleared again answers the generic failure, never C27's
// "nothing changed".
// TestManagedFleetRemoveAcceptedGate (Astra branch r1 P2-1, r2 P1-1 and
// P1-2, Fable r2 P3-2 and P3-3; Paul 2026-11-30): the gate is accepted
// before any box is touched and is then cleared only by the last box's
// terminating write. A gate never accepted is provisional: every refusal
// or failure before acceptance clears it, including one left by a console
// that died between setting it and accepting. A failed read clears
// nothing, and per-box removal reasons decide nothing.
func TestManagedFleetRemoveAcceptedGate(t *testing.T) {
	ctx := context.Background()
	// crashed is the fleet as a console that died between setting the gate
	// and accepting left it; place puts blog on the fleet first.
	crashed := func(t *testing.T, place bool) *fleetRig {
		g := newFleetRig(t, 2)
		if place {
			if err := g.s.store.SetAppPlacement(42, "blog", "fleet/shop"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := g.s.store.SetManagedFleetRemoving(ctx, "shop", true); err != nil {
			t.Fatal(err)
		}
		return restartFleetRig(t, g)
	}
	wantNoStamps := func(t *testing.T, g *fleetRig) {
		t.Helper()
		for _, b := range g.boxes() {
			if b.Removal != nil {
				t.Fatalf("%s stamped", b.Label)
			}
		}
	}
	wantGate := func(t *testing.T, g *fleetRig, gate, accepted bool) {
		t.Helper()
		if g.gate() != gate || g.accepted() != accepted {
			t.Fatalf("gate %v accepted %v, want %v %v", g.gate(), g.accepted(), gate, accepted)
		}
	}
	// cancelledRetry runs the fleet door's core with a context cancelled
	// once the placed-apps check passed, so the boxes' second read fails.
	cancelledRetry := func(t *testing.T, g *fleetRig) error {
		t.Helper()
		c, cancel := context.WithCancel(ctx)
		defer cancel()
		fleetRemoveAfterApps = cancel
		defer func() { fleetRemoveAfterApps = nil }()
		f, err := g.reg.GetFleet("shop")
		if err != nil {
			t.Fatal(err)
		}
		unlock := g.s.lockFleet("shop")
		defer unlock()
		_, _, err = g.s.removeManagedFleetCounted(c, f, "member@example.com", g.now)
		if err == nil {
			t.Fatal("the cancelled read succeeded")
		}
		return err
	}
	t.Run("provisional, apps placed", func(t *testing.T) {
		g := crashed(t, true)
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf(msgManagedFleetRemoveApps, "shop", "blog"))
		wantGate(t, g, false, false)
		wantNoStamps(t, g)
		if c := g.p.Calls(); c["Find"] != 0 || c["Terminate"] != 0 {
			t.Fatal("provider calls", c)
		}
	})
	t.Run("provisional, operation open", func(t *testing.T) {
		g := crashed(t, false)
		if _, err := g.s.store.db.Exec(`UPDATE managed_ops SET state='open' WHERE fleet='shop'`); err != nil {
			t.Fatal(err)
		}
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf(msgManagedFleetRemoveOpen, "shop", "shop"))
		wantGate(t, g, false, false)
		wantNoStamps(t, g)
	})
	t.Run("provisional, publishing box", func(t *testing.T) {
		g := crashed(t, false)
		g.setState("box-2", "publishing")
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf(msgManagedRemovePublishing, "shop", "box-2"))
		wantGate(t, g, false, false)
	})
	// Astra r3 P2-1: a failed read never clears, even a provisional gate;
	// the next run that reads and refuses on the merits clears it.
	t.Run("provisional, read fails, then a refusal", func(t *testing.T) {
		g := newFleetRig(t, 2)
		cancelledRetry(t, g)
		wantGate(t, g, true, false)
		wantNoStamps(t, g)
		g = restartFleetRig(t, g)
		g.routePlace("blog", "blog-1.example.com")
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf(msgManagedFleetRemoveApps, "shop", "blog"))
		wantGate(t, g, false, false)
		wantNoStamps(t, g)
	})
	// Astra r2 P1-1: a failed read after the apps check never clears an
	// accepted gate.
	t.Run("accepted, read fails", func(t *testing.T) {
		g := newFleetRig(t, 2)
		wantStarted(t, g.remove(), 2)
		g = restartFleetRig(t, g)
		cancelledRetry(t, g)
		wantGate(t, g, true, true)
	})
	// Astra r2 P1-2: every live box under a member removal, accepted by a
	// fleet removal; after a restart a legacy route placement refuses the
	// retry with C27 and the gate stays.
	t.Run("accepted over member removals", func(t *testing.T) {
		g := newFleetRig(t, 2)
		for _, label := range []string{"box-1", "box-2"} {
			wantOutcome(t, removeDoor(g.s, "abc", "shop", label, ""), managedRemoveStarted)
		}
		wantStarted(t, g.remove(), 2)
		wantGate(t, g, true, true)
		g = restartFleetRig(t, g)
		g.routePlace("blog", "blog-1.example.com")
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf(msgManagedFleetRemoveApps, "shop", "blog"))
		wantGate(t, g, true, true)
		for _, b := range g.boxes() {
			if b.Removal == nil || b.Removal.Reason != managedRemovalMember {
				t.Fatalf("%s: %+v", b.Label, b.Removal)
			}
		}
	})
	// Fable r2 P3-2: an accepted removal whose boxes were all failed or
	// terminating stamped nothing and still keeps its gate.
	t.Run("accepted over failed and terminating boxes", func(t *testing.T) {
		g := newFleetRig(t, 2)
		g.setState("box-1", "failed")
		g.setState("box-2", "terminating")
		wantStarted(t, g.remove(), 2)
		wantGate(t, g, true, true)
		wantNoStamps(t, g)
		g.routePlace("blog", "blog-1.example.com")
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf(msgManagedFleetRemoveApps, "shop", "blog"))
		wantGate(t, g, true, true)
	})
	t.Run("accepted, first stamp fails", func(t *testing.T) {
		g := newFleetRig(t, 2)
		restore := failStamp(t, g.s)
		wantRemoveRefusal(t, g.remove(), http.StatusServiceUnavailable, msgManagedRemoveFailed)
		restore()
		wantGate(t, g, true, true)
		wantNoStamps(t, g)
		wantStarted(t, g.remove(), 2)
		wantGate(t, g, true, true)
	})
	t.Run("accepted, fleet stamps", func(t *testing.T) {
		g := newFleetRig(t, 2)
		wantStarted(t, g.remove(), 2)
		g = restartFleetRig(t, g)
		g.routePlace("blog", "blog-1.example.com")
		wantRemoveRefusal(t, g.remove(), http.StatusConflict, fmt.Sprintf(msgManagedFleetRemoveApps, "shop", "blog"))
		wantGate(t, g, true, true)
		for _, b := range g.boxes() {
			if b.Removal == nil || b.Removal.Reason != managedRemovalFleet {
				t.Fatalf("%s: %+v", b.Label, b.Removal)
			}
		}
	})
}

func TestManagedFleetRemoveClearFails(t *testing.T) {
	g := newFleetRig(t, 1)
	if err := g.s.store.SetAppPlacement(42, "blog", "fleet/shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.store.db.Exec(`CREATE TRIGGER test_fail_clear BEFORE UPDATE ON managed_fleet_storage
WHEN OLD.removing=1 AND NEW.removing=0 BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	wantRemoveRefusal(t, g.remove(), http.StatusServiceUnavailable, "could not start the removal. try again")
	if !g.gate() {
		t.Fatal("gate")
	}
	for _, b := range g.boxes() {
		if b.Removal != nil {
			t.Fatalf("%s stamped", b.Label)
		}
	}
}

// statementCount counts every statement through the store's handle; after
// is run (on the inner handle) right after the first UPDATE of apps.
type statementCount struct {
	sqlHandle
	n     int
	after func(sqlHandle)
}

func (c *statementCount) Exec(q string, a ...any) (sql.Result, error) {
	c.n++
	r, err := c.sqlHandle.Exec(q, a...)
	if strings.HasPrefix(q, "UPDATE apps") && c.after != nil {
		c.after(c.sqlHandle)
		c.after = nil
	}
	return r, err
}
func (c *statementCount) ExecContext(ctx context.Context, q string, a ...any) (sql.Result, error) {
	c.n++
	return c.sqlHandle.ExecContext(ctx, q, a...)
}
func (c *statementCount) QueryRow(q string, a ...any) *sql.Row {
	c.n++
	return c.sqlHandle.QueryRow(q, a...)
}
func (c *statementCount) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	c.n++
	return c.sqlHandle.QueryRowContext(ctx, q, a...)
}
func (c *statementCount) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	c.n++
	return c.sqlHandle.QueryContext(ctx, q, a...)
}

// TestCreatePlacementUnwritten is Astra P2-1: apps create --place's write
// is refused by the gate in its one UPDATE, and stays a refusal when the
// gate clears right after it; it makes no second statement.
func TestCreatePlacementUnwritten(t *testing.T) {
	g := newFleetRig(t, 1)
	if _, err := g.s.store.SetManagedFleetRemoving(context.Background(), "shop", true); err != nil {
		t.Fatal(err)
	}
	spy := &statementCount{sqlHandle: g.s.store.db, after: func(h sqlHandle) {
		if _, err := h.Exec(`UPDATE managed_fleet_storage SET removing=0 WHERE fleet='shop'`); err != nil {
			t.Error(err)
		}
	}}
	g.s.store.db = spy
	err := g.s.store.claimRawSetAppPlacement(42, "blog", "fleet/shop")
	g.s.store.db = spy.sqlHandle
	if !errors.Is(err, errAppPlacementUnwritten) || spy.n != 1 || g.gate() || g.placement("blog") != "" {
		t.Fatalf("write: %v, %d statements, gate %v, column %q", err, spy.n, g.gate(), g.placement("blog"))
	}
	if err := g.s.store.claimRawSetAppPlacement(42, "blog", "fleet/shop"); err != nil || g.placement("blog") != "fleet/shop" {
		t.Fatalf("open fleet: %v %q", err, g.placement("blog"))
	}
}

// failGateRead fails the place door's gate read.
type failGateRead struct{ sqlHandle }

func (f *failGateRead) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	if strings.HasPrefix(q, "SELECT removing FROM managed_fleet_storage") {
		return f.sqlHandle.QueryRowContext(ctx, `SELECT removing FROM no_such_table`)
	}
	return f.sqlHandle.QueryRowContext(ctx, q, a...)
}

// TestPlaceGateReadFails is Astra P2-3: a place refused by the gate whose
// gate read then fails answers the placement failure, not the
// incarnation-changed copy.
func TestPlaceGateReadFails(t *testing.T) {
	g := newFleetRig(t, 1)
	if _, err := g.s.store.SetManagedFleetRemoving(context.Background(), "shop", true); err != nil {
		t.Fatal(err)
	}
	logs := captureLog(t)
	spy := &failGateRead{sqlHandle: g.s.store.db}
	g.s.store.db = spy
	status, msg := g.s.placeAppTarget(context.Background(), g.account(), "blog", "fleet/shop")
	g.s.store.db = spy.sqlHandle
	if status != http.StatusInternalServerError || msg != "could not record placement — try again" || g.placement("blog") != "" {
		t.Fatalf("place: %d %q column %q", status, msg, g.placement("blog"))
	}
	if !strings.Contains(logs.String(), "console: place abc/blog: read the removal gate of fleet shop:") {
		t.Fatalf("no log:\n%s", logs)
	}
}

// beatSaves is a report with nothing running that names the instances with
// an unfinished last save; nil is a box from before the report.
func (g *removalRig) beatSaves(saves *status.OpenSaves) {
	g.t.Helper()
	zero := 0
	readyBeatIn(g.t, g.st.Store, g.b, status.Box{Label: g.b.Label, GeneratedAt: time.Now().UTC(), ManagedHold: g.hid(),
		ManagedHeldActive: &zero, ManagedOpenSaves: saves})
}

func openSaves(at time.Time, hosts ...string) *status.OpenSaves {
	o := &status.OpenSaves{Instances: map[string]time.Time{}}
	for _, h := range hosts {
		o.Instances[h] = at
	}
	return o
}

// steps runs the worker each minute for the whole wait from from.
func (g *removalRig) steps(from time.Time) (b managedBox) {
	g.t.Helper()
	for i := 0; i <= 15; i++ {
		b = g.step(from.Add(time.Duration(i) * time.Minute))
	}
	return b
}

// removeLosing is a member's request to remove the box, accepting lost.
func (g *removalRig) removeLosing(lost acceptedUnsaved, at time.Time) error {
	g.t.Helper()
	f, err := g.reg.GetFleet(g.b.Fleet)
	if err != nil {
		g.t.Fatal(err)
	}
	unlock := g.s.lockFleet(g.b.Fleet)
	defer unlock()
	_, stuck, err := g.s.removeManagedBoxHeld(context.Background(), f, g.b.Label, "member@example.com", managedRemovalMember, nil, lost, at)
	if len(stuck) > 0 {
		g.t.Fatal("stuck", stuck)
	}
	return err
}

// TestManagedRemovalWaitsForOpenSaves: a box whose apps have all stopped but
// that may hold an instance's last changes alone keeps its machine (#457).
func TestManagedRemovalWaitsForOpenSaves(t *testing.T) {
	g := newRemovalRig(t)
	opened := g.t0.Add(-time.Hour)
	g.step(g.t0)
	g.beatSaves(openSaves(opened, "a.example.com"))
	if b := g.step(g.t0.Add(time.Minute)); b.State != "ready" || !b.Removal.DrainedAt.IsZero() {
		t.Fatalf("drained over an unfinished save: %s %+v", b.State, b.Removal)
	}
	g.beatSaves(&status.OpenSaves{Unread: true})
	if b := g.step(g.t0.Add(2 * time.Minute)); b.State != "ready" {
		t.Fatalf("drained on a box that could not read its saves: %+v", b.Removal)
	}
	g.beatSaves(nil)
	if b := g.step(g.t0.Add(3 * time.Minute)); b.State != "ready" {
		t.Fatalf("drained on a box that stopped speaking of saves: %+v", b.Removal)
	}
	g.wantKept()
	g.beatSaves(openSaves(opened))
	if b := g.step(g.t0.Add(4 * time.Minute)); b.State != "terminating" {
		t.Fatalf("saved: %s %+v", b.State, b.Removal)
	}
}

// TestManagedRemovalStoppedOverOpenSaves: the stop names the instances, a
// re-run asks about the ones still open, and only accepting exactly those
// ends the machine.
func TestManagedRemovalStoppedOverOpenSaves(t *testing.T) {
	logs := captureLog(t)
	g := newRemovalRig(t)
	opened := g.t0.Add(-time.Hour)
	g.beatSaves(openSaves(opened, "a.example.com", "b.example.com"))
	b := g.steps(g.t0)
	if b.State != "ready" || b.Removal.Stopped != managedStopSavesOpen {
		t.Fatalf("at the cap: %s %+v", b.State, b.Removal)
	}
	if !strings.Contains(logs.String(), "stopped after 15 minutes: saves_open (records naming the box: 0; last report: held_active 0, registry 0, running 0, open saves 2)") {
		t.Fatalf("the log does not say why:\n%s", logs)
	}
	if note := managedBoxNote(b); !strings.Contains(note, "a.example.com, b.example.com") {
		t.Fatalf("show says %q", note)
	}

	// b finished since; a's agent has restarted, which changes nothing.
	again := g.t0.Add(time.Hour)
	g.beatSaves(openSaves(opened, "a.example.com"))
	var refused *openSavesError
	if err := g.removeLosing(nil, again); !errors.As(err, &refused) || len(refused.Instances) != 1 || refused.Instances[0].Host != "a.example.com" || !refused.Instances[0].CreatedAt.Equal(opened) {
		t.Fatalf("the re-run: %v %+v", err, refused)
	}
	if g.box().Removal.Stopped != managedStopSavesOpen {
		t.Fatal("a refused re-run changed the removal")
	}
	other := acceptedUnsaved{{Host: "a.example.com", CreatedAt: opened.Add(time.Second)}}
	if err := g.removeLosing(other, again); !errors.As(err, &refused) {
		t.Fatalf("accepting another start's changes: %v", err)
	}
	g.wantKept()
	if err := g.removeLosing(refused.Instances, again); err != nil {
		t.Fatal(err)
	}
	// A save that opens after the acceptance is not covered by it.
	g.beatSaves(openSaves(opened.Add(time.Minute), "a.example.com"))
	if b = g.step(again); b.State != "ready" {
		t.Fatalf("a later save of the same host was lost: %+v", b.Removal)
	}
	g.beatSaves(openSaves(opened, "a.example.com"))
	if b = g.step(again.Add(time.Minute)); b.State != "terminating" {
		t.Fatalf("accepted: %s %+v", b.State, b.Removal)
	}
}

// TestManagedRemovalOverARunningWorker: a process only the agent sees keeps
// the machine, and nothing it holds can be accepted as lost while it runs.
func TestManagedRemovalOverARunningWorker(t *testing.T) {
	g := newRemovalRig(t)
	saves := openSaves(g.t0, "a.example.com")
	saves.Running = 1
	g.beatSaves(saves)
	if b := g.steps(g.t0); b.State != "ready" || b.Removal.Stopped != managedStopInstancesRunning {
		t.Fatalf("at the cap: %s %+v", b.State, b.Removal)
	}
	// Stopped once over its save alone, then seen running again.
	again := g.t0.Add(time.Hour)
	g.begin(again)
	saves.Running = 0
	g.beatSaves(saves)
	if b := g.steps(again); b.Removal.Stopped != managedStopSavesOpen {
		t.Fatalf("at the second cap: %+v", b.Removal)
	}
	saves.Running = 1
	g.beatSaves(saves)
	last := again.Add(time.Hour)
	if err := g.removeLosing(acceptedUnsaved{{Host: "a.example.com", CreatedAt: g.t0}}, last); err != nil {
		t.Fatal(err)
	}
	if b := g.step(last); b.State != "ready" || len(b.Removal.LostSaves) != 0 {
		t.Fatalf("accepted over a running worker: %s %+v", b.State, b.Removal)
	}
	g.wantKept()
}

// TestManagedRemovalUnreadThenSilent: a box that could not read its saves and
// then stops speaking of them, as after a rollback, has reported nothing.
func TestManagedRemovalUnreadThenSilent(t *testing.T) {
	g := newRemovalRig(t)
	g.step(g.t0)
	g.beatSaves(&status.OpenSaves{Unread: true})
	g.step(g.t0.Add(time.Minute))
	g.beatSaves(nil)
	if b := g.step(g.t0.Add(2 * time.Minute)); b.State != "ready" {
		t.Fatalf("%s %+v", b.State, b.Removal)
	}
	g.wantKept()
}

// TestManagedRemovalSavesFirstReadAtTheCap: a report read too late to count
// still tells that the box speaks of saves, so a re-run that finds it silent
// does not take that as none.
func TestManagedRemovalSavesFirstReadAtTheCap(t *testing.T) {
	g := newRemovalRig(t)
	g.at(g.t0)
	g.step(g.t0)
	g.beatSaves(openSaves(g.t0, "a.example.com"))
	start := g.t0.Add(managedRemovalWait - 5*time.Second)
	g.st.mu.Lock()
	g.st.onGet = func(key string) {
		if key == g.beatAt {
			g.at(start.Add(10 * time.Second))
		}
	}
	g.st.mu.Unlock()
	g.at(start)
	if b := g.step(start); b.Removal.Stopped != managedStopNoReport {
		t.Fatalf("%s %+v", b.State, b.Removal)
	}
	g.st.mu.Lock()
	g.st.onGet = nil
	g.st.mu.Unlock()
	g.beatSaves(nil)
	again := g.t0.Add(time.Hour)
	g.at(again)
	if err := g.removeLosing(nil, again); err != nil {
		t.Fatal(err)
	}
	if b := g.step(again); b.State != "ready" {
		t.Fatalf("%s %+v", b.State, b.Removal)
	}
	g.wantKept()
}

// TestManagedRemovalReRunOnceSaved: a re-run asks nothing when the saves have
// finished since.
func TestManagedRemovalReRunOnceSaved(t *testing.T) {
	g := newRemovalRig(t)
	g.beatSaves(openSaves(g.t0, "a.example.com"))
	g.steps(g.t0)
	g.beatSaves(openSaves(g.t0))
	again := g.t0.Add(time.Hour)
	if err := g.removeLosing(nil, again); err != nil {
		t.Fatal(err)
	}
	if b := g.step(again); b.State != "terminating" {
		t.Fatalf("%s %+v", b.State, b.Removal)
	}
}

// TestManagedRemovalOlderBoxReportsNoSaves: a box from before the report
// says nothing about saves and is removed as before.
func TestManagedRemovalOlderBoxReportsNoSaves(t *testing.T) {
	g := newRemovalRig(t)
	g.step(g.t0)
	g.beatSaves(nil)
	if b := g.step(g.t0.Add(time.Minute)); b.State != "terminating" {
		t.Fatalf("%s %+v", b.State, b.Removal)
	}
}
