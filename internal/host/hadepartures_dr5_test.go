package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/steering"
)

// dr5Rig is dev rehearsal N6 (2026-11-08) on the production wiring of
// newG3Departure: the whole group (members A and B) is terminated and both
// departures are enrolled at T. Self is a fixed box with no named pools.
// A was the last releaser of the pool "ha" hosts; B released the one
// shared-pool host. Inventory rounds run only when the scan requests them,
// through the real inventoryNudger on the fake clock, and each walk takes
// 20 s. Steps run every 30 s, and a record is rewritten every 30 s.
type dr5Rig struct {
	*g3Departure
	b          hadeparture.Box
	bID        string
	bEdgesKey  string
	haHosts    []string
	locks      map[string][]byte
	nudger     *inventoryNudger
	deferredAt time.Time
	deferredFn func()
	walkFrom   time.Time
	walkDone   time.Time
	unserved   int
	logs       []string
	// fixedDeparture: the fixed box's own departure keeps its edges file
	// (never deleted automatically) and reports that on every step.
	fixedDeparture bool
	view           hadeparture.DepartureView
}

const (
	dr5Walk  = 20 * time.Second
	dr5Bound = 3 * time.Minute
)

type dr5Options struct {
	heldUntil      time.Duration // >0: the first "ha" lock is held by A until T+heldUntil
	livePeer       string        // "": none; "serves": served_pools ["ha"]; "unknown": served_pools missing
	incompleteView bool
	otherPlacement bool // A also released a pool "ha" host placed in another region
	fixedPeer      bool // a fixed box serving "ha" whose earlier incarnation departed
	fillers        int  // shared-pool hosts with unrelated locks: forces multi-page walks
	haLast         bool // "ha" hosts sort after the fillers (read on a walk's last page)
}

func newDR5Rig(t *testing.T, o dr5Options) *dr5Rig {
	t.Helper()
	x := &dr5Rig{g3Departure: newG3Departure(t, 1), locks: map[string][]byte{}}
	a := &x.a
	ctx := t.Context()
	x.c.cfg.Logf = func(f string, args ...any) {
		line := fmt.Sprintf(f, args...)
		x.logs = append(x.logs, line)
		if strings.HasPrefix(line, "ha_departure_unserved ") {
			x.unserved++
		}
	}
	// Member B: identity, member-shaped edges file, status snapshot.
	x.b = hadeparture.Box{Account: a.Self.Account, InstanceID: "i-4123456789abcdef0", Scope: a.Self.Scope}
	x.b.Ref = groupReferenceOf(x.b.Account, x.b.InstanceID)
	_, raw := x.signer.Record(t, x.b.Ref, x.b.Account, x.b.Scope.CloudRegion, x.b.InstanceID)
	if _, err := x.store.Put(ctx, boxid.Key(x.b.Ref), raw, ""); err != nil {
		t.Fatal(err)
	}
	x.bEdgesKey = "control/edges/" + x.b.Ref + ".json"
	bTag, err := x.store.Put(ctx, x.bEdgesKey, dr5MemberEdges(x.b), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{x.dead.Ref, x.b.Ref} {
		if _, err = x.store.Put(ctx, "status/boxes/"+ref+".json", []byte(`{"v":1}`), ""); err != nil {
			t.Fatal(err)
		}
	}
	// Republish A's edges file in member shape (pool "ha" only, not the
	// shared pool), as members publish it. The scan rebinds the new ETag.
	if x.edgesTag, err = x.store.Put(ctx, x.edgesKey, dr5MemberEdges(x.dead), x.edgesTag); err != nil {
		t.Fatal(err)
	}
	obs, err := x.c.cfg.Identities.Observe(ctx, hadeparture.BoxObservation{Known: true, Box: x.b, EdgesKey: x.bEdgesKey, EdgesETag: bTag})
	if err != nil {
		t.Fatal(err)
	}
	x.b = obs.Box
	if err = x.c.Enqueue(ctx, obs); err != nil {
		t.Fatal(err)
	}
	x.bID = departureID(x.c.cfg.DeploymentBucket, obs.Box)
	// B's own termination message, with its own receipt, through the
	// production receive handler (A's came through the queue at start).
	x.queue.mu.Lock()
	x.queue.extra = map[string]bool{"receipt-b": true}
	x.queue.mu.Unlock()
	if err = x.c.record(ctx, hadeparture.Message{ID: "event-b", Receipt: "receipt-b", Body: terminationHint(x.b.InstanceID)}); err != nil {
		t.Fatal(err)
	}
	// The shared-pool host (record 0) was released by B: self adopts it.
	x.putMarker(t, x.records[0].Host, x.b, 3)
	// Pool "ha" hosts released by A, as N6 found them.
	n := 2
	if o.otherPlacement {
		n = 3
	}
	for i := range n {
		name := fmt.Sprintf("dr5-ha-%d.example.com", i)
		if o.haLast {
			name = fmt.Sprintf("zzz-ha-%d.example.com", i)
		}
		rec := provision.Record{Schema: 1, Account: "bab", App: "shop", Host: name, Channel: "stable", Pool: "ha", HA: true, CreatedAt: x.start.Add(-time.Hour)}
		if i == 2 {
			rec.Region = "elsewhere"
		}
		if err = provision.CreateRecord(ctx, x.store, rec); err != nil {
			t.Fatal(err)
		}
		x.records = append(x.records, rec)
		x.haHosts = append(x.haHosts, rec.Host)
		if i == 0 && o.heldUntil > 0 {
			x.putHeld(t, rec.Host, x.dead, 6, x.start.Add(o.heldUntil))
			continue
		}
		x.putMarker(t, rec.Host, x.dead, int64(4+i))
	}
	// Fillers sort after the "ha" hosts; each lock read counts toward a
	// pass's page, so the walks take several passes.
	for i := range o.fillers {
		rec := provision.Record{Schema: 1, Account: "bab", App: "shop", Host: fmt.Sprintf("zz-fill-%03d.example.com", i), Channel: "stable", HA: true, CreatedAt: x.start.Add(-time.Hour)}
		if err = provision.CreateRecord(ctx, x.store, rec); err != nil {
			t.Fatal(err)
		}
		x.records = append(x.records, rec)
		raw, _ := json.Marshal(hafresh.Lock{Generation: 1, Owner: "pid-4242", ExpiresAt: x.start.Add(time.Hour)})
		x.fx.PutLock(activator.HibernatePrefix(x.a.Backend.Cfg.Prefix, rec.Host), raw)
	}
	// A churn target outside this placement, written every 30 s.
	churn := provision.Record{Schema: 1, Account: "bab", App: "shop", Host: "dr5-churn.example.com", Channel: "stable", Region: "elsewhere", CreatedAt: x.start.Add(-time.Hour)}
	if err = provision.CreateRecord(ctx, x.store, churn); err != nil {
		t.Fatal(err)
	}
	x.records = append(x.records, churn)
	x.reconcile(t)
	// The departure view the edge folds from the edges files.
	view := hadeparture.DepartureView{Complete: !o.incompleteView, Self: hadeparture.BoxObservation{Known: true, Box: a.Self, EdgesKey: "control/edges/" + a.Self.Ref + ".json", ServedPools: hadeparture.EncodePools([]string{""}), PoolsKnown: true}}
	for _, m := range []hadeparture.Box{x.dead, x.b} {
		view.Peers = append(view.Peers, hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: m.Ref, Scope: m.Scope}, ServedPools: hadeparture.EncodePools([]string{"ha"}), PoolsKnown: true})
	}
	switch o.livePeer {
	case "serves":
		view.Peers = append(view.Peers, hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: x.peer.Ref, Scope: x.peer.Scope}, ServedPools: hadeparture.EncodePools([]string{"ha"}), PoolsKnown: true})
	case "unknown":
		view.Peers = append(view.Peers, hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: x.peer.Ref, Scope: x.peer.Scope}})
	}
	if o.fixedPeer {
		x.fixedDeparture = true
		// A fixed box bound in CARLOS_HA_FIXED_BOX_IDENTITIES has a proven,
		// enrolled departure; its reference now publishes a replacement that
		// serves "ha". The old proof says nothing about the replacement.
		fixed := hadeparture.Box{Ref: "fixedha", InstanceID: "i-5123456789abcdef0", Account: a.Self.Account, Scope: a.Self.Scope}
		x.c.cfg.Identities.Fixed[fixed.Ref] = fixed.InstanceID
		_, rec := x.signer.Record(t, fixed.Ref, fixed.Account, fixed.Scope.CloudRegion, fixed.InstanceID)
		if _, e := x.store.Put(ctx, boxid.Key(fixed.Ref), rec, ""); e != nil {
			t.Fatal(e)
		}
		fTag, e := x.store.Put(ctx, "control/edges/"+fixed.Ref+".json", dr5MemberEdges(fixed), "")
		if e != nil {
			t.Fatal(e)
		}
		fobs, e := x.c.cfg.Identities.Observe(ctx, hadeparture.BoxObservation{Known: true, Box: fixed, EdgesKey: "control/edges/" + fixed.Ref + ".json", EdgesETag: fTag})
		if e != nil {
			t.Fatal(e)
		}
		if e = x.c.Enqueue(ctx, fobs); e != nil {
			t.Fatal(e)
		}
		view.Peers = append(view.Peers, hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: fixed.Ref, Scope: fixed.Scope}, ServedPools: hadeparture.EncodePools([]string{"ha"}), PoolsKnown: true})
	}
	x.view = view
	if err = x.c.Tick(ctx, view); err != nil {
		t.Fatal(err)
	}
	// Inventory rounds only on request, through the production nudger. The
	// nudger's clock runs 1 ms ahead: in production the request follows the
	// observation it carries by the pass's own I/O.
	x.nudger = newInventoryNudger(func() time.Time { return x.now.Add(time.Millisecond) })
	x.nudger.after = func(d time.Duration, f func()) { x.deferredAt, x.deferredFn = x.now.Add(d), f }
	x.c.cfg.RequestInventory = func(_ context.Context, observed time.Time) { x.nudger.request(observed) }
	for _, h := range x.haHosts {
		x.locks[h] = x.lockBody(t, h)
	}
	return x
}

func dr5MemberEdges(b hadeparture.Box) []byte {
	raw, _ := json.Marshal(edgesFile{V: 1, Box: b.Ref, BoxID: b.Ref, Region: b.Scope.CloudRegion, Placement: b.Scope.Placement, DataBucket: b.Scope.DataBucket, SecretsKeyFP: b.Scope.SecretsKeyFP, EIP: "192.0.2.9", ServesSharedPool: false, NamedPools: []string{"ha"}, ServedPools: edgesfile.PoolEvidence(`["ha"]`)})
	return raw
}

func (x *dr5Rig) putMarker(t *testing.T, host string, b hadeparture.Box, gen int64) {
	t.Helper()
	rec := x.record(t, host)
	entry, _ := provision.LifetimeEntryOf(rec)
	raw, _ := hafresh.MarkerBody(gen, hafresh.Marker{V: 1, Box: b.Ref, IID: b.InstanceID, Lifetime: entry.ID})
	x.fx.PutLock(activator.HibernatePrefix(x.a.Backend.Cfg.Prefix, host), raw)
}

func (x *dr5Rig) putHeld(t *testing.T, host string, b hadeparture.Box, gen int64, expiry time.Time) {
	t.Helper()
	raw, _ := json.Marshal(hafresh.Lock{Generation: gen, Owner: hafresh.OwnerFor(hafresh.Self{Ref: b.Ref, IID: b.InstanceID}, 1, true), ExpiresAt: expiry})
	x.fx.PutLock(activator.HibernatePrefix(x.a.Backend.Cfg.Prefix, host), raw)
}

func (x *dr5Rig) record(t *testing.T, host string) provision.Record {
	t.Helper()
	for _, r := range x.records {
		if r.Host == host {
			return r
		}
	}
	rec, _, err := provision.FindRecordByHost(t.Context(), x.store, host)
	if err != nil {
		t.Fatal(err)
	}
	return *rec
}

func (x *dr5Rig) lockBody(t *testing.T, host string) []byte {
	t.Helper()
	r, err := defaultDepartureReaderFor(t, x)
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.ReadLock(t.Context(), x.a.Self.Scope.DataBucket, activator.HibernatePrefix(x.a.Backend.Cfg.Prefix, host))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v.Lock)
	return append(raw, []byte(v.ETag)...)
}

func defaultDepartureReaderFor(t *testing.T, x *dr5Rig) (DepartureLockReader, error) {
	return x.c.cfg.NewReader(t.Context(), x.a.Self.Scope.CloudRegion)
}

// round is one inventory round whose walk began at from.
func (x *dr5Rig) round(t *testing.T, from time.Time) {
	t.Helper()
	cfg := provision.ReconcileConfig{DataDir: x.a.Backend.DataDir, Departures: x.a.Inventory.Begin(from.String(), from, from, true), Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
	if err := provision.Reconcile(t.Context(), x.store, x.a.Registry, cfg); err != nil {
		t.Fatal(err)
	}
	if err := provision.ReconcileSidecars(t.Context(), x.store, x.a.Registry, cfg); err != nil {
		t.Fatal(err)
	}
}

func (x *dr5Rig) churn(t *testing.T, n int) {
	t.Helper()
	rec := &x.records[len(x.records)-1]
	rec.Channel = fmt.Sprintf("churn-%d", n)
	key := provision.RecordKey(rec.Account, rec.App, rec.Host)
	_, tag, err := x.store.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rec)
	if _, err = x.store.Put(t.Context(), key, raw, tag); err != nil {
		t.Fatal(err)
	}
}

func (x *dr5Rig) phase(t *testing.T, id string) string {
	t.Helper()
	d, err := x.a.Registry.Departure(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d.Phase
}

// run drives the box for limit after T and returns each departure's
// completion offset (0 = not complete).
func (x *dr5Rig) run(t *testing.T, limit time.Duration, each func(at time.Duration)) (time.Duration, time.Duration) {
	t.Helper()
	var doneA, doneB time.Duration
	churns := 0
	for x.now = x.start; !x.now.After(x.start.Add(limit)); x.now = x.now.Add(time.Second) {
		at := x.now.Sub(x.start)
		if x.deferredFn != nil && !x.now.Before(x.deferredAt) {
			f := x.deferredFn
			x.deferredFn = nil
			f()
		}
		select {
		case <-x.nudger.wake:
			if x.walkDone.IsZero() && x.nudger.begin() {
				x.walkFrom, x.walkDone = x.now, x.now.Add(dr5Walk)
			}
		default:
		}
		// Index-driven publication with churn: a regular round every 60 s,
		// besides the rounds the scan requests.
		if x.walkDone.IsZero() && at%(60*time.Second) == 40*time.Second {
			x.walkFrom, x.walkDone = x.now, x.now.Add(dr5Walk)
		}
		if !x.walkDone.IsZero() && !x.now.Before(x.walkDone) {
			x.round(t, x.walkFrom)
			x.walkDone = time.Time{}
		}
		if at%(30*time.Second) == 15*time.Second {
			churns++
			x.churn(t, churns)
		}
		// Steps start just after T, the first one after enrollment.
		if at%(30*time.Second) == 2*time.Second {
			if err := x.c.step(t.Context()); err != nil && !errors.Is(err, errDeparturePending) && !(x.fixedDeparture && errors.Is(err, errDepartureIdentity)) {
				t.Fatalf("step at T+%s: %v", at, err)
			}
			if doneA == 0 && x.phase(t, x.id) == "complete" {
				doneA = at
			}
			if doneB == 0 && x.phase(t, x.bID) == "complete" {
				doneB = at
			}
			complete := 0
			for _, d := range []time.Duration{doneA, doneB} {
				if d != 0 {
					complete++
				}
			}
			x.queue.mu.Lock()
			ackA, ackB := x.queue.deleted[x.queue.queue], x.queue.deleted["receipt-b"]
			x.queue.mu.Unlock()
			if (ackA > 0) != (doneA != 0) || (ackB > 0) != (doneB != 0) || ackA > 1 || ackB > 1 {
				t.Fatalf("T+%s: acks A=%d B=%d for completions A=%s B=%s", at, ackA, ackB, doneA, doneB)
			}
		}
		if each != nil {
			each(at)
		}
	}
	return doneA, doneB
}

func (x *dr5Rig) gone(t *testing.T, key string) bool {
	t.Helper()
	_, _, err := x.store.Get(t.Context(), key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return errors.Is(err, os.ErrNotExist)
}

func (x *dr5Rig) assertUntouched(t *testing.T) {
	t.Helper()
	for _, h := range x.haHosts[:min(2, len(x.haHosts))] {
		if got := x.lockBody(t, h); !bytes.Equal(got, x.locks[h]) {
			t.Fatalf("lock of %s changed:\n%s\n%s", h, x.locks[h], got)
		}
		rec := x.record(t, h)
		entry, _ := provision.LifetimeEntryOf(rec)
		for _, id := range []string{x.id, x.bID} {
			if _, adopted, err := x.a.Registry.HAAdoption(t.Context(), h, entry.ID, id); err != nil || adopted {
				t.Fatalf("pool ha host %s imported (departure %s): %v", h, id, err)
			}
		}
	}
}

func TestDepartureDR5WholeGroupGone(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    dr5Options
	}{
		{"n6", dr5Options{}},
		{"held_lock_expiry", dr5Options{heldUntil: 100 * time.Second}},
		{"multipage", dr5Options{fillers: 140}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newDR5Rig(t, tc.o)
			// Steering as the housekeeper sees it before the departures.
			before := x.edgesBodies(t)
			r53 := &dr5Route53{}
			routes := []registry.Route{{Host: "shop.apps.example.com", Steering: "latency"}}
			if err := steering.ConvergeDeployment(t.Context(), r53, "Z1", routes, before, "apps.example.com"); err != nil {
				t.Fatal(err)
			}
			zone := r53.snapshot()
			doneA, doneB := x.run(t, 5*time.Minute, func(at time.Duration) {
				// The first step reobserves both departures: one waiting for
				// inventory does not hold the other (Astra DR-5 R1 P2).
				if at == 2*time.Second {
					for _, id := range []string{x.id, x.bID} {
						if d, e := x.a.Registry.Departure(t.Context(), id); e != nil || d.LastError != "inventory" {
							t.Fatalf("departure %s not scanned in the first step: %+v %v", id, d, e)
						}
					}
				}
				if tc.o.heldUntil > 0 && at < tc.o.heldUntil && x.phase(t, x.id) == "complete" {
					t.Fatalf("A finished at T+%s before its held lock expired at T+%s", at, tc.o.heldUntil)
				}
			})
			t.Logf("A complete at T+%s, B complete at T+%s, unserved lines %d", doneA, doneB, x.unserved)
			if doneA == 0 || doneA > dr5Bound || doneB == 0 || doneB > dr5Bound {
				t.Fatalf("departures not finished within %s of proof: A=%s B=%s logs=%q", dr5Bound, doneA, doneB, x.logs)
			}
			for _, key := range []string{x.edgesKey, x.bEdgesKey, "status/boxes/" + x.dead.Ref + ".json", "status/boxes/" + x.b.Ref + ".json"} {
				if !x.gone(t, key) {
					t.Fatalf("%s left behind", key)
				}
			}
			if x.pages != 0 {
				t.Fatalf("paged %d times", x.pages)
			}
			if x.unserved < 2 {
				t.Fatalf("unserved hosts not logged: %d", x.unserved)
			}
			x.assertUntouched(t)
			// The shared-pool host B released was imported here.
			entry, _ := provision.LifetimeEntryOf(x.records[0])
			if _, adopted, err := x.a.Registry.HAAdoption(t.Context(), x.records[0].Host, entry.ID, x.bID); err != nil || !adopted {
				t.Fatalf("shared-pool host not adopted: %v", err)
			}
			// Route 53 steering is unchanged once both members are gone.
			r53.changes = 0
			if err := steering.ConvergeDeployment(t.Context(), r53, "Z1", routes, x.edgesBodies(t), "apps.example.com"); err != nil {
				t.Fatal(err)
			}
			if r53.changes != 0 || r53.snapshot() != zone {
				t.Fatalf("steering changed: %d change batches\nbefore %s\nafter  %s", r53.changes, zone, r53.snapshot())
			}
		})
	}
}

func TestDepartureDR5StaysBlocked(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    dr5Options
	}{
		{"live_peer_serves_pool", dr5Options{livePeer: "serves"}},
		{"peer_served_pools_missing", dr5Options{livePeer: "unknown"}},
		{"incomplete_view", dr5Options{incompleteView: true}},
		{"other_placement", dr5Options{otherPlacement: true}},
		{"fixed_ref_replacement_serves_pool", dr5Options{fixedPeer: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newDR5Rig(t, tc.o)
			doneA, doneB := x.run(t, 5*time.Minute, nil)
			if doneA != 0 {
				t.Fatalf("A finished at T+%s with a possible adopter", doneA)
			}
			if doneB == 0 {
				t.Fatal("B (nothing unserved) did not finish")
			}
			if x.gone(t, x.edgesKey) || x.gone(t, "status/boxes/"+x.dead.Ref+".json") {
				t.Fatal("A's files retired while blocked")
			}
			if x.pages == 0 {
				t.Fatal("blocked departure did not page")
			}
			x.assertUntouched(t)
		})
	}
}

// edgesBodies lists the edges files as the housekeeper loads them, plus
// self's own (armed: shared pool, an EIP, an AWS region).
func (x *dr5Rig) edgesBodies(t *testing.T) [][]byte {
	t.Helper()
	self, _ := json.Marshal(map[string]any{"v": 1, "box": x.a.Self.Ref, "eip": "192.0.2.1", "region": x.a.Self.Scope.CloudRegion, "serves_shared_pool": true})
	out := [][]byte{self}
	for _, key := range []string{x.edgesKey, x.bEdgesKey} {
		raw, _, err := x.store.Get(t.Context(), key)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, raw)
	}
	return out
}

// dr5Route53 is a minimal zone: record sets keyed by name and set id, and
// health checks with tags.
type dr5Route53 struct {
	records map[string]r53types.ResourceRecordSet
	checks  []r53types.HealthCheck
	tags    map[string][]r53types.Tag
	changes int
}

func (f *dr5Route53) snapshot() string {
	keys := make([]string, 0, len(f.records))
	for k, rr := range f.records {
		raw, _ := json.Marshal(rr)
		keys = append(keys, k+"="+string(raw))
	}
	slices.Sort(keys)
	return strings.Join(keys, "\n")
}

func (f *dr5Route53) ListResourceRecordSets(context.Context, *route53.ListResourceRecordSetsInput, ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error) {
	out := &route53.ListResourceRecordSetsOutput{}
	keys := make([]string, 0, len(f.records))
	for k := range f.records {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		out.ResourceRecordSets = append(out.ResourceRecordSets, f.records[k])
	}
	return out, nil
}

func (f *dr5Route53) ChangeResourceRecordSets(_ context.Context, in *route53.ChangeResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error) {
	f.changes++
	if f.records == nil {
		f.records = map[string]r53types.ResourceRecordSet{}
	}
	for _, c := range in.ChangeBatch.Changes {
		rr := *c.ResourceRecordSet
		key := aws.ToString(rr.Name) + "|" + string(rr.Type) + "|" + aws.ToString(rr.SetIdentifier)
		switch c.Action {
		case r53types.ChangeActionDelete:
			delete(f.records, key)
		default:
			f.records[key] = rr
		}
	}
	return &route53.ChangeResourceRecordSetsOutput{}, nil
}

func (f *dr5Route53) ListHealthChecks(context.Context, *route53.ListHealthChecksInput, ...func(*route53.Options)) (*route53.ListHealthChecksOutput, error) {
	return &route53.ListHealthChecksOutput{HealthChecks: f.checks}, nil
}

func (f *dr5Route53) ListTagsForResources(_ context.Context, in *route53.ListTagsForResourcesInput, _ ...func(*route53.Options)) (*route53.ListTagsForResourcesOutput, error) {
	out := &route53.ListTagsForResourcesOutput{}
	for _, id := range in.ResourceIds {
		out.ResourceTagSets = append(out.ResourceTagSets, r53types.ResourceTagSet{ResourceId: aws.String(id), ResourceType: in.ResourceType, Tags: f.tags[id]})
	}
	return out, nil
}

func (f *dr5Route53) CreateHealthCheck(_ context.Context, in *route53.CreateHealthCheckInput, _ ...func(*route53.Options)) (*route53.CreateHealthCheckOutput, error) {
	f.changes++
	hc := r53types.HealthCheck{Id: aws.String(fmt.Sprintf("hc-%d", len(f.checks)+1)), CallerReference: in.CallerReference, HealthCheckConfig: in.HealthCheckConfig}
	f.checks = append(f.checks, hc)
	return &route53.CreateHealthCheckOutput{HealthCheck: &hc}, nil
}

func (f *dr5Route53) DeleteHealthCheck(_ context.Context, in *route53.DeleteHealthCheckInput, _ ...func(*route53.Options)) (*route53.DeleteHealthCheckOutput, error) {
	f.changes++
	for i, hc := range f.checks {
		if aws.ToString(hc.Id) == aws.ToString(in.HealthCheckId) {
			f.checks = append(f.checks[:i], f.checks[i+1:]...)
			break
		}
	}
	return &route53.DeleteHealthCheckOutput{}, nil
}

func (f *dr5Route53) ChangeTagsForResource(_ context.Context, in *route53.ChangeTagsForResourceInput, _ ...func(*route53.Options)) (*route53.ChangeTagsForResourceOutput, error) {
	f.changes++
	if f.tags == nil {
		f.tags = map[string][]r53types.Tag{}
	}
	f.tags[aws.ToString(in.ResourceId)] = append(f.tags[aws.ToString(in.ResourceId)], in.AddTags...)
	return &route53.ChangeTagsForResourceOutput{}, nil
}

// A lock that changes during A's rescan, after its host was recorded
// unserved and before the rescan reads it again: an advancing successor
// supersedes it as today; a non-advancing rewrite keeps the departure
// blocked (Astra DR-5 R2/R3 P2).
func TestDepartureDR5SuccessorDuringRescan(t *testing.T) {
	for _, tc := range []struct {
		name    string
		gen     int64
		advance bool
	}{
		{"advancing_successor", 9, true},
		{"same_generation", 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Fillers fill the first page; the "ha" hosts are read on the
			// last page of each walk.
			x := newDR5Rig(t, dr5Options{fillers: 140, haLast: true})
			host := x.haHosts[1]
			changed := false
			doneA, doneB := x.run(t, 5*time.Minute, func(at time.Duration) {
				if changed {
					return
				}
				scan, e := x.a.Registry.DepartureScan(t.Context(), x.id)
				if e != nil {
					t.Fatal(e)
				}
				_, visited := scan.Visited[host]
				if !scan.Rescan || len(scan.Visited) == 0 || visited || x.phase(t, x.id) != "scanning" {
					return
				}
				if scan.Hosts[host].Result != departureUnserved {
					t.Fatalf("rescan began without the host recorded unserved: %+v", scan.Hosts[host])
				}
				x.putHeld(t, host, x.peer, tc.gen, x.now.Add(time.Hour))
				changed = true
			})
			if !changed {
				t.Fatal("never observed the rescan between pages before the host's read")
			}
			if doneB == 0 {
				t.Fatal("B did not finish")
			}
			if tc.advance {
				if doneA == 0 || doneA > dr5Bound {
					t.Fatalf("A not finished within %s after a valid successor: %s", dr5Bound, doneA)
				}
				scan, e := x.a.Registry.DepartureScan(t.Context(), x.id)
				if e != nil || scan.Hosts[host].Result != "superseded" {
					t.Fatalf("successor not recorded: %+v %v", scan.Hosts[host], e)
				}
				return
			}
			if doneA != 0 {
				t.Fatalf("A finished at T+%s after a non-advancing rewrite", doneA)
			}
		})
	}
}

// dr5HookedStore runs hook once on the first Get of key: here, the
// finalize's edges read, the last remote step before the gate.
type dr5HookedStore struct {
	release.Store
	key  string
	hook func()
}

func (s *dr5HookedStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key && s.hook != nil {
		h := s.hook
		s.hook = nil
		h()
	}
	return s.Store.Get(ctx, key)
}
func (s *dr5HookedStore) DeleteRevision(ctx context.Context, key, etag string) error {
	return s.Store.(release.IndexedDeleter).DeleteRevision(ctx, key, etag)
}
func (s *dr5HookedStore) IndexDeletion(ctx context.Context, key string) error {
	return s.Store.(release.IndexedDeleter).IndexDeletion(ctx, key)
}

// The finalization gate sits after the finalize's edges read: a pool
// server the view gains while that read is in flight keeps A blocked
// (8a3d302 option A). Moving the gate earlier fails this test.
func TestDepartureDR5GateAfterEdgesRead(t *testing.T) {
	x := newDR5Rig(t, dr5Options{})
	fired := false
	hooked := &dr5HookedStore{Store: x.store, key: x.edgesKey, hook: func() {
		v := x.view
		v.Peers = append(slices.Clone(v.Peers), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: x.peer.Ref, Scope: x.peer.Scope}, ServedPools: hadeparture.EncodePools([]string{"ha"}), PoolsKnown: true})
		if e := x.c.Tick(t.Context(), v); e != nil {
			t.Fatal(e)
		}
		fired = true
	}}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return hooked, nil }
	doneA, doneB := x.run(t, 5*time.Minute, nil)
	if !fired {
		t.Fatal("the finalize never read A's edges file")
	}
	if doneA != 0 || x.gone(t, x.edgesKey) {
		t.Fatalf("A finished at T+%s although a pool server appeared before the delete", doneA)
	}
	if doneB == 0 {
		t.Fatal("B did not finish")
	}
	if !slices.ContainsFunc(x.logs, func(l string) bool { return strings.HasPrefix(l, "ha_departure_unserved_revoked ") }) {
		t.Fatal("gate did not log the revocation")
	}
	x.assertUntouched(t)
}

// A fixed departing reference is never proof that its pool lost a server:
// a replacement may publish under it (Astra DR-5 R1 P1).
func TestDepartureDR5FixedRefsNeverProven(t *testing.T) {
	x := newDR5Rig(t, dr5Options{})
	memo := map[string]bool{}
	fixed := registry.HADeparture{Departure: hadeparture.Departure{Box: hadeparture.Box{Ref: "fixedha", InstanceID: "i-5123456789abcdef0", Account: x.a.Self.Account, Scope: x.a.Self.Scope}}}
	if x.c.provenDeparted(t.Context(), fixed, "fixedha", memo) {
		t.Fatal("fixed departing reference counted as proven")
	}
	group := x.row(t)
	if !x.c.provenDeparted(t.Context(), group, x.dead.Ref, map[string]bool{}) {
		t.Fatal("departing group reference not proven")
	}
	if !x.c.provenDeparted(t.Context(), group, x.b.Ref, map[string]bool{}) {
		t.Fatal("enrolled group peer not proven")
	}
	if x.c.provenDeparted(t.Context(), group, x.peer.Ref, map[string]bool{}) {
		t.Fatal("live group peer counted as proven")
	}
}

// A server of the pool appears after a host was recorded unserved but
// before the rescan's last page: completion must not use the stale
// discharge (Astra DR-5 R2 P1).
func TestDepartureDR5ServerAppearsBetweenRescanPages(t *testing.T) {
	x := newDR5Rig(t, dr5Options{fillers: 140})
	added := false
	addedAt := time.Duration(0)
	doneA, doneB := x.run(t, 5*time.Minute, func(at time.Duration) {
		if added {
			return
		}
		scan, e := x.a.Registry.DepartureScan(t.Context(), x.id)
		if e != nil {
			t.Fatal(e)
		}
		_, visited := scan.Visited[x.haHosts[1]]
		if !scan.Rescan || !visited || scan.Hosts[x.haHosts[1]].Result != departureUnserved || x.phase(t, x.id) != "scanning" {
			return
		}
		if len(scan.Visited) >= len(x.records) {
			t.Fatalf("rescan fit in one page (%d visits); the fixture needs more fillers", len(scan.Visited))
		}
		v := x.view
		v.Peers = append(slices.Clone(v.Peers), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: x.peer.Ref, Scope: x.peer.Scope}, ServedPools: hadeparture.EncodePools([]string{"ha"}), PoolsKnown: true})
		if e = x.c.Tick(t.Context(), v); e != nil {
			t.Fatal(e)
		}
		added, addedAt = true, at
	})
	if !added {
		t.Fatal("never observed a rescan between pages with the host unserved")
	}
	t.Logf("peer added at T+%s; A done %s; B done %s", addedAt, doneA, doneB)
	if doneA != 0 {
		t.Fatalf("A finished at T+%s on a stale unserved discharge", doneA)
	}
	if x.gone(t, x.edgesKey) {
		t.Fatal("A's edges file deleted")
	}
	if doneB == 0 {
		t.Fatal("B did not finish")
	}
	x.assertUntouched(t)
}
