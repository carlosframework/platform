//go:build linux

package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// holdRootDoor is the root door's hold half over a fake managed root:
// real CommitHold semantics, counted, with a refusal injectable.
type holdRootDoor struct {
	*fakeRootDoor
	holds, states atomic.Int64
	wires         [][]byte
	fail          error
	stateID       string
	stateActive   int
	stateErr      error
	onState       func()
}

func (d *holdRootDoor) ManagedHold(_ context.Context, wire []byte) (string, error) {
	d.holds.Add(1)
	d.wires = append(d.wires, append([]byte(nil), wire...))
	if d.fail != nil {
		return "", d.fail
	}
	return d.m.CommitHold(wire)
}

func (d *holdRootDoor) ManagedHoldState(context.Context) (string, int, error) {
	d.states.Add(1)
	if d.onState != nil {
		d.onState()
	}
	return d.stateID, d.stateActive, d.stateErr
}

// TestManagedHoldResponder (managed fleets 2c-lite Task 1, rule 21): the
// prober relays a hold naming this box, unchanged, to root's door and
// answers with the identity and root's id (the first hold's); a hold for
// another fleet, label or op never reaches root; root's refusal is an
// error with no reply.
func TestManagedHoldResponder(t *testing.T) {
	f := newJoinFixture(t)
	door := &holdRootDoor{fakeRootDoor: f.door}
	j := newManagedJoinAt(context.Background(), f.m.Root, door, f.logf)
	p := managedProberFor(j)
	if p == nil || p.hold != managedHoldDoor(door) {
		t.Fatalf("prober %+v has no hold door", p)
	}
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	wire := f.m.HoldWire(t, first)
	reply, err := p.Hold(context.Background(), wire)
	want := managedboot.HoldReply{Fleet: f.m.ID.Fleet, Label: f.m.ID.Label, Op: f.m.ID.Op, HoldID: first}
	if err != nil || reply != want || len(door.wires) != 1 || string(door.wires[0]) != string(wire) {
		t.Fatalf("hold: %+v %v, door saw %d wires", reply, err, len(door.wires))
	}
	if reply, err := p.Hold(context.Background(), f.m.HoldWire(t, second)); err != nil || reply.HoldID != first {
		t.Fatalf("second hold: %+v %v, want the first id", reply, err)
	}
	calls := door.holds.Load()
	for name, edit := range map[string]func(r *managedboot.HoldRecord){
		"fleet": func(r *managedboot.HoldRecord) { r.Fleet = "other" },
		"label": func(r *managedboot.HoldRecord) { r.Label = "box-9" },
		"op":    func(r *managedboot.HoldRecord) { r.Op = strings.Repeat("e", 32) },
	} {
		r := managedboot.HoldRecord{Schema: 1, Kind: managedboot.HoldKind, Fleet: f.m.ID.Fleet, Label: f.m.ID.Label, Op: f.m.ID.Op,
			HoldID: first, DrainStart: 1, IssuedAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
		edit(&r)
		w, err := managedboot.SignHold(f.m.Key, r)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Hold(context.Background(), w); !errors.Is(err, edge.ErrManagedProbeNotMine) {
			t.Errorf("another %s: %v", name, err)
		}
	}
	if _, err := p.Hold(context.Background(), []byte(`{}`)); !errors.Is(err, edge.ErrManagedProbeNotMine) {
		t.Errorf("garbage: %v", err)
	}
	if door.holds.Load() != calls {
		t.Fatal("a hold naming another box reached root")
	}
	door.fail = fmt.Errorf("%w: a required drop-in is not current", managedboot.ErrAdmissionRefused)
	if reply, err := p.Hold(context.Background(), wire); err == nil || reply != (managedboot.HoldReply{}) {
		t.Fatalf("root refusal: %+v %v", reply, err)
	}
}

// heartbeatBox runs one status tick and returns the written snapshot.
func heartbeatBox(t *testing.T, reg *registry.Registry) (status.Box, string) {
	t.Helper()
	store := release.NewDirStore(t.TempDir())
	if err := statusTick(context.Background(), store, reg, status.Probes{MachineID: "m"}, false, "box-1"); err != nil {
		t.Fatal(err)
	}
	raw, _, err := store.Get(context.Background(), "status/boxes/box-1.json")
	if err != nil {
		t.Fatal(err)
	}
	var box status.Box
	if err := json.Unmarshal(raw, &box); err != nil {
		t.Fatal(err)
	}
	return box, string(raw)
}

// TestStatusTickManagedHold: the heartbeat carries root's hold id and
// held_active, read before the routes in the same tick; a door error or
// no hold leaves both out; a BYO box asks no door and its snapshot has
// neither key.
func TestStatusTickManagedHold(t *testing.T) {
	door := &holdRootDoor{}
	prevDoor := managedHoldDoorFor
	managedHoldDoorFor = func() managedHoldDoor { return door }
	t.Cleanup(func() { managedHoldDoorFor = prevDoor })

	// BYO first: this test machine's / is not a managed box.
	if _, managed, _ := managedIdentityAt("/"); managed {
		t.Fatal("the test machine's / is a managed box")
	}
	reg := openTestRegistry(t)
	_, raw := heartbeatBox(t, reg)
	if door.states.Load() != 0 || strings.Contains(raw, "managed_hold") || strings.Contains(raw, "managed_held_active") {
		t.Fatalf("BYO: %d door calls, snapshot %s", door.states.Load(), raw)
	}

	stubManagedIdentity(t, "/")
	hold := strings.Repeat("c", 64)
	door.stateID, door.stateActive = hold, 2
	// The order witness: the door's answer adds a route, which the same
	// tick's route counts include only if root was asked first.
	door.onState = func() {
		if err := reg.Upsert(registry.Route{Host: "late.example.com", Kind: "service", Addr: "127.0.0.1:9", Status: "ready"}); err != nil {
			t.Error(err)
		}
	}
	box, raw := heartbeatBox(t, reg)
	if box.ManagedHold != hold || box.ManagedHeldActive == nil || *box.ManagedHeldActive != 2 {
		t.Fatalf("held: %s", raw)
	}
	if n := box.Routes.Static + box.Routes.Resident + box.Routes.Hibernating; n != 1 {
		t.Fatalf("route counts %+v: the routes were read before root's hold", box.Routes)
	}
	door.onState = nil
	door.stateActive = 0
	if box, raw := heartbeatBox(t, reg); box.ManagedHold != hold || box.ManagedHeldActive == nil || *box.ManagedHeldActive != 0 || !strings.Contains(raw, `"managed_held_active"`) {
		t.Fatalf("held_active 0: %s", raw)
	}
	for name, set := range map[string]func(){
		"door error": func() { door.stateErr = errors.New("instance control socket: connection refused") },
		"no count": func() {
			door.stateErr = errors.New("instance control: root reported a hold with no count of running workload units")
		},
		"not held": func() { door.stateID, door.stateErr = "", nil },
	} {
		door.stateID, door.stateErr = hold, nil
		set()
		if _, raw := heartbeatBox(t, reg); strings.Contains(raw, "managed_hold") || strings.Contains(raw, "managed_held_active") {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// TestAdmissionDropInHeld (host half): managed boot writes the
// two-condition drop-in for every gated unit and none for a maintenance
// unit; a box carrying the old one-line drop-in gets the new one at its
// next unit publication, with a reload; the hold's required set is the
// workload templates and the declared named units, and an unreadable
// declaration is an error.
func TestAdmissionDropInHeld(t *testing.T) {
	tree, etc := managedTree(t)
	unitDir := filepath.Join(etc, "systemd/system")
	own, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	gated, err := managedboot.GatedUnits(own, []string{"shop-api.service"})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range gated {
		b, err := os.ReadFile(filepath.Join(unitDir, u+".d", managedboot.AdmissionDropInName))
		if err != nil || string(b) != managedboot.AdmissionDropIn {
			t.Errorf("%s: %q %v", u, b, err)
		}
	}
	for _, u := range managedboot.MaintenanceUnits {
		if _, err := os.Lstat(filepath.Join(unitDir, u+".d", managedboot.AdmissionDropInName)); err == nil {
			t.Errorf("maintenance unit %s carries the admission drop-in", u)
		}
	}
	if err := managedboot.AdmissionDropInsCurrent(tree.root, managedboot.RootOwner{UID: os.Getuid(), GID: os.Getgid()}, gated); err != nil {
		t.Fatalf("after managed boot: %v", err)
	}

	// A box adopted onto this release still carries the one-line drop-in.
	old := "[Unit]\nConditionPathExists=" + managedboot.AdmittedMarker + "\n"
	p := filepath.Join(unitDir, "carlos-instance@.service.d", managedboot.AdmissionDropInName)
	if err := os.WriteFile(p, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	reloads := 0
	if _, err := managedGateUnits(tree.root, own, nil, func() error { reloads++; return nil }); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != managedboot.AdmissionDropIn || reloads != 1 {
		t.Fatalf("after publication: %q, %d reloads", b, reloads)
	}

	required, err := managedHoldRequired(tree.root)
	if err != nil {
		t.Fatal(err)
	}
	want := append(slices.Clone(managedboot.WorkloadUnits), "shop-api.service")
	slices.Sort(want)
	if !slices.Equal(required, want) {
		t.Fatalf("required %v, want %v", required, want)
	}
	if err := os.Chmod(filepath.Join(etc, "carlos/named-units.json"), 0o666); err != nil {
		t.Fatal(err)
	}
	if got, err := managedHoldRequired(tree.root); err == nil {
		t.Fatalf("an unreadable declaration gave %v", got)
	}
}
