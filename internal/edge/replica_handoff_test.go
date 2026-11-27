package edge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// handoffFixture is a hub with two connected fleet boxes, box-00 and
// box-01, each answering with its own name, and a replica prober whose
// probe of a box passes only once that box has the set's row (ready), as a
// real box's replica-probe endpoint does only after its own registry
// reload.
type handoffFixture struct {
	e     *Edge
	clock *replicaTestClock
	mu    sync.Mutex
	ready map[string]bool
}

func (f *handoffFixture) setReady(box string, ready bool) {
	f.mu.Lock()
	f.ready[box] = ready
	f.mu.Unlock()
}

func newHandoffFixture(t *testing.T) *handoffFixture {
	t.Helper()
	answer := func(box string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, box) }
	}
	hub, _, _ := replicaProxyFixture(t, answer("box-00"), answer("box-01"))
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: "bab", Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_TUNNEL_HOST", "tunnel.example.com")
	t.Setenv("CARLOS_FLEET", "")
	e.EnableTunnels(hub)
	f := &handoffFixture{e: e, clock: newReplicaTestClock(), ready: map[string]bool{}}
	e.replicaProbes = newReplicaProber(hub, func(_ context.Context, channel, host string) (replicas.Copy, error) {
		box := strings.TrimPrefix(channel, "pi/")
		f.mu.Lock()
		ok := f.ready[box]
		f.mu.Unlock()
		if !ok {
			return replicas.Copy{}, errors.New(replicaFailed)
		}
		row, err := reg.Get(host)
		if err != nil {
			return replicas.Copy{}, err
		}
		return replicaTestCopy(*row, box), nil
	}, f.clock)
	t.Cleanup(e.stopReplicaProbes)
	t.Cleanup(e.probers.Stop)
	return f
}

// get sends one GET through the hub's front door and returns the status and
// which box answered.
func (f *handoffFixture) get(t *testing.T) (int, string) {
	t.Helper()
	w := replicaRoutingGet(f.e, "shop.example.com")
	return w.Code, w.Body.String()
}

// TestReplicaCopiesRaiseKeepsServingCopy is R23's witness: copies 1 -> 2
// through the hub's real route rewrite (PutForward, the registry writer the
// provision pass's "forward ...: rewritten" calls, then Reload), with zero
// 503s across the conversion. Drill 3 saw 9 s of hub 503s here: the new
// set's copies start unhealthy, and box-1's probe passes only once box-1
// has reloaded its own registry, while the copy itself never stopped.
//
// The old forward row stays authoritative until a copy of the set has
// passed its health check; from then on the set is, even when every copy
// later fails (no fallback back to the old row).
func TestReplicaCopiesRaiseKeepsServingCopy(t *testing.T) {
	f := newHandoffFixture(t)
	single := registry.Route{Host: "shop.example.com", Kind: registry.KindForward, Region: "fleet/pi", Account: "bab", App: "shop", FleetLabel: "box-00", Stateless: true}
	if err := f.e.reg.PutForward(single); err != nil {
		t.Fatal(err)
	}
	if err := f.e.Reload(); err != nil {
		t.Fatal(err)
	}
	if code, box := f.get(t); code != 200 || box != "box-00" {
		t.Fatalf("copies 1: %d %q", code, box)
	}

	// The raise: the hub's row becomes the set. Neither box has the set's
	// row yet, so no copy's probe passes.
	set := single
	set.FleetLabel = ""
	set.FleetBoxes, set.Copies, set.ReplicaRevision, set.ReplicaIncarnation = `["box-00","box-01"]`, 2, 1, "life"
	if err := f.e.reg.PutForward(set); err != nil {
		t.Fatal(err)
	}
	if err := f.e.Reload(); err != nil {
		t.Fatal(err)
	}
	var fives int
	check := func(when string) {
		t.Helper()
		code, box := f.get(t)
		if code == http.StatusServiceUnavailable {
			fives++
		}
		if code != 200 || box != "box-00" {
			t.Errorf("%s: %d %q, want the serving copy on box-00", when, code, box)
		}
	}
	check("right after the rewrite")
	replicaSettled(t, f.clock, 2)
	// About drill 3's 9 s of failing probes, with an unrelated reload in
	// the middle: the handoff is carried from map to map.
	for i := 0; i < 9; i++ {
		f.clock.advance(time.Second)
		replicaSettled(t, f.clock, 4+2*i)
		check("while the set's probes fail")
		if i == 4 {
			if err := f.e.Reload(); err != nil {
				t.Fatal(err)
			}
		}
	}
	// box-00 reloads its registry: its copy passes twice and the set takes
	// over.
	f.setReady("box-00", true)
	f.clock.advance(time.Second)
	replicaSettled(t, f.clock, 22)
	check("one passing probe")
	f.clock.advance(time.Second)
	replicaSettled(t, f.clock, 24)
	check("the set's first healthy copy")
	// TestReplicaCopiesRaiseKeepsServingCopy
	if fives != 0 {
		t.Fatalf("%d hub 503s across the conversion", fives)
	}
	if up, _ := f.e.lookupUpstream("shop.example.com"); up.tenancy.Arm != ArmReplica || !f.e.replicaProbes.Risen("shop.example.com", "life") {
		t.Fatalf("the set is not authoritative: %+v", up.tenancy)
	}

	// box-01 joins: both copies serve.
	f.setReady("box-01", true)
	f.clock.advance(time.Second)
	replicaSettled(t, f.clock, 26)
	f.clock.advance(time.Second)
	replicaSettled(t, f.clock, 28)
	seen := map[string]bool{}
	for i := 0; i < 4; i++ {
		code, box := f.get(t)
		if code != 200 {
			t.Fatalf("2 of 2: %d %q", code, box)
		}
		seen[box] = true
	}
	if !seen["box-00"] || !seen["box-01"] {
		t.Fatalf("both copies did not serve: %v", seen)
	}

	// Every copy fails: the set answers, not the replaced row, and a reload
	// does not bring the row back.
	f.setReady("box-00", false)
	f.setReady("box-01", false)
	for n := 30; n <= 32; n += 2 {
		f.clock.advance(time.Second)
		replicaSettled(t, f.clock, n)
	}
	if err := f.e.Reload(); err != nil {
		t.Fatal(err)
	}
	w := replicaRoutingGet(f.e, "shop.example.com")
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != replicaUnavailable+"\n" {
		t.Fatalf("the replaced forward row came back after the set had risen: %d %q", w.Code, w.Body)
	}
}

// TestReplicaHandoffOnlyForTheServingBox: the replaced row hands off only
// to its own box, and only when the set keeps that box; a set without it,
// a set in another lifetime, or a host whose previous entry was not a
// fleet forward row gets no handoff (the set answers from the start).
func TestReplicaHandoffOnlyForTheServingBox(t *testing.T) {
	served := FleetServed{Account: "bab", App: "shop", Fleet: "pi"}
	set := registry.Route{Host: "shop.example.com", Kind: registry.KindForward, Region: "fleet/pi", Account: "bab", App: "shop", Stateless: true,
		FleetBoxes: `["box-00","box-01"]`, Copies: 2, ReplicaRevision: 1, ReplicaIncarnation: "life"}
	forward := upstream{route: registry.Route{Host: set.Host, Kind: registry.KindForward, FleetLabel: "box-00", FleetBox: "box-00"}, tenancy: tenancy{Arm: ArmForward, Account: "bab", App: "shop", Fleet: "pi"}}
	p := newReplicaProber(nil, nil, newReplicaTestClock())
	if h := replicaHandoffFor(set, served, forward, true, p); h == nil || h.box != "box-00" || h.fleet != "pi" || h.incarnation != "life" {
		t.Fatalf("forward row to set: %+v", h)
	}
	other := forward
	other.route.FleetLabel, other.route.FleetBox = "box-09", "box-09"
	wrongApp := forward
	wrongApp.tenancy.App = "another"
	alias := forward
	alias.route.Host = "elsewhere.example.com"
	local := forward
	local.tenancy = tenancy{}
	carried := upstream{route: set, tenancy: tenancy{Arm: ArmReplica, Account: "bab", App: "shop", Fleet: "pi"}, handoff: &replicaHandoff{fleet: "pi", box: "box-00", incarnation: "old-life"}}
	for name, prev := range map[string]upstream{"box not in the set": other, "another app": wrongApp, "an alias entry": alias, "not a fleet row": local, "another lifetime": carried} {
		if h := replicaHandoffFor(set, served, prev, true, p); h != nil {
			t.Fatalf("%s: handed off to %+v", name, h)
		}
	}
	if h := replicaHandoffFor(set, served, forward, false, p); h != nil {
		t.Fatal("no previous entry handed off")
	}
	carried.handoff.incarnation = "life"
	if h := replicaHandoffFor(set, served, carried, true, p); h == nil || h.box != "box-00" {
		t.Fatalf("handoff not carried: %+v", h)
	}
	// A channel the handoff names that is not connected answers as an
	// empty set does.
	tr := &replicaTransport{host: set.Host, fleet: "pi", p: p, hub: NewTunnelHub("tunnel.example.com", nil), handoff: &replicaHandoff{fleet: "pi", box: "box-00", incarnation: "life"}}
	if _, err := tr.RoundTrip(httptest.NewRequest("GET", "https://shop.example.com/", nil)); err != errReplicaUnavailable {
		t.Fatalf("disconnected handoff box: %v", err)
	}
}

// replicaTransportOf is the replica transport Reload installed for host.
func replicaTransportOf(t *testing.T, e *Edge, host string) *replicaTransport {
	t.Helper()
	up, ok := e.lookupUpstream(host)
	if !ok {
		t.Fatalf("%s has no upstream", host)
	}
	h := up.proxy
	if b, ok := h.(replicaBodyProxy); ok {
		h = b.next
	}
	var rp *httputil.ReverseProxy
	switch p := h.(type) {
	case assetScrubbedProxy:
		rp = p.proxy
	case *httputil.ReverseProxy:
		rp = p
	}
	tr, ok := rp.Transport.(*replicaTransport)
	if rp == nil || !ok {
		t.Fatalf("%s is not served by a replica transport: %T", host, up.proxy)
	}
	return tr
}

// TestReplicaFirstRiseAtSelection is R25's witness: the set's first copy
// rises at the latest point that can matter, right after the transport has
// read the prober (afterSelect), with the handoff still in place. The
// request is served (by the replaced row's box, which the one snapshot
// chose), never 503: before R25 the transport read Live, then Risen, under
// two locks, and a first rise between them answered "no healthy copy" with
// a healthy copy up. The next request is the set's.
func TestReplicaFirstRiseAtSelection(t *testing.T) {
	f := newHandoffFixture(t)
	single := registry.Route{Host: "shop.example.com", Kind: registry.KindForward, Region: "fleet/pi", Account: "bab", App: "shop", FleetLabel: "box-00", Stateless: true}
	if err := f.e.reg.PutForward(single); err != nil {
		t.Fatal(err)
	}
	if err := f.e.Reload(); err != nil {
		t.Fatal(err)
	}
	set := single
	set.FleetLabel = ""
	set.FleetBoxes, set.Copies, set.ReplicaRevision, set.ReplicaIncarnation = `["box-00","box-01"]`, 2, 1, "life"
	if err := f.e.reg.PutForward(set); err != nil {
		t.Fatal(err)
	}
	if err := f.e.Reload(); err != nil {
		t.Fatal(err)
	}
	replicaSettled(t, f.clock, 2)
	tr := replicaTransportOf(t, f.e, set.Host)
	var once sync.Once
	rose := false
	tr.afterSelect = func() {
		once.Do(func() {
			f.setReady("box-00", true)
			f.clock.advance(time.Second)
			replicaSettled(t, f.clock, 4)
			f.clock.advance(time.Second)
			replicaSettled(t, f.clock, 6)
			rose = f.e.replicaProbes.Risen(set.Host, "life") && len(f.e.replicaProbes.Live(set.Host)) == 1
		})
	}
	// TestReplicaFirstRiseAtSelection
	if code, box := f.get(t); code != 200 || box != "box-00" || !rose {
		t.Fatalf("a first rise right after selection: %d %q (rose %v), want the serving copy", code, box, rose)
	}
	if code, box := f.get(t); code != 200 || box != "box-00" {
		t.Fatalf("after the rise: %d %q, want the set's live copy", code, box)
	}
}
