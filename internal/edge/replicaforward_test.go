package edge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

func replicaRoutingFixture(t *testing.T, handler http.HandlerFunc) (*Edge, registry.Route, *replicaTestClock) {
	t.Helper()
	hub, _, rt := replicaProxyFixture(t, handler, handler)
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: rt.Account, Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_TUNNEL_HOST", "tunnel.example.com")
	t.Setenv("CARLOS_FLEET", "")
	e.EnableTunnels(hub)
	clock := newReplicaTestClock()
	e.replicaProbes = newReplicaProber(hub, func(_ context.Context, channel, host string) (replicas.Copy, error) {
		row, err := reg.Get(host)
		if err != nil {
			return replicas.Copy{}, err
		}
		return replicaTestCopy(*row, strings.TrimPrefix(channel, "pi/")), nil
	}, clock)
	t.Cleanup(e.stopReplicaProbes)
	t.Cleanup(e.probers.Stop)
	rt.Status = "ready"
	return e, rt, clock
}

func replicaRoutingGet(e *Edge, host string) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := httptest.NewRequest("GET", "https://"+host+"/", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w
}

func TestLegacyFleetRoutingUnchanged(t *testing.T) {
	var dials atomic.Int32
	e, set, _ := replicaRoutingFixture(t, func(w http.ResponseWriter, r *http.Request) { dials.Add(1); w.Write([]byte("fallback")) })
	legacy := set
	legacy.Host = "legacy.example.com"
	legacy.FleetBoxes = ""
	legacy.Copies = 0
	legacy.ReplicaRevision = 0
	legacy.ReplicaIncarnation = ""
	legacy.Stateless = false
	labelled := legacy
	labelled.Host = "labelled.example.com"
	labelled.Kind = registry.KindForward
	labelled.FleetBox = "missing"
	labelled.FleetLabel = "missing"
	set.FleetBoxes = `["missing"]`
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { dials.Add(1); w.Write([]byte("address fallback")) }))
	t.Cleanup(trap.Close)
	set.Addr = strings.TrimPrefix(trap.URL, "http://")
	set.Health = `{"path":"/"}`
	for _, rt := range []registry.Route{legacy, labelled, set} {
		put := e.reg.Upsert
		if rt.IsForward() {
			put = e.reg.PutForward
		}
		if err := put(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if w := replicaRoutingGet(e, legacy.Host); w.Code != 200 || w.Body.String() != "fallback" {
		t.Fatalf("legacy fallback: %d %s", w.Code, w.Body)
	}
	if w := replicaRoutingGet(e, labelled.Host); w.Code != 503 || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("labelled dark: %d %s", w.Code, w.Body)
	}
	before := dials.Load()
	if w := replicaRoutingGet(e, set.Host); w.Code != 503 || w.Body.String() != replicaUnavailable+"\n" || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("set fell back: %d %s", w.Code, w.Body)
	}
	if dials.Load() != before {
		t.Fatal("set dialled unassigned fallback")
	}
	if len(e.probers.State()) != 0 {
		t.Fatal("set used address health")
	}
}

func TestReplicaAliasesPreserveSetAuthority(t *testing.T) {
	var dials atomic.Int32
	e, source, clock := replicaRoutingFixture(t, func(w http.ResponseWriter, r *http.Request) { dials.Add(1); w.Write([]byte("set")) })
	source.Socket = "/unreachable/shop.sock"
	platform := registry.Route{Host: "platform.example.com", Kind: "instance", Status: "ready", Platform: true, Account: source.Account, App: source.App, Socket: source.Socket}
	wrong := source
	wrong.Host = "wrong.example.com"
	wrong.Account = "bah"
	wrong.Socket = "/unreachable/wrong.sock"
	sidecar := source
	sidecar.Host = "sidecar.example.com"
	sidecar.Kind = "sidecar"
	conflict := platform
	conflict.Host = "conflict.example.com"
	conflict.Account = "bah"
	forward := source
	forward.Host = "forward.example.com"
	forward.Kind = registry.KindForward
	forward.Socket = ""
	for _, row := range []registry.Route{source, platform, wrong, sidecar, conflict, forward} {
		put := e.reg.Upsert
		if row.IsForward() {
			put = e.reg.PutForward
		}
		if err := put(row); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []registry.RouteAlias{{Alias: "custom.example.com", Host: source.Host}, {Alias: "*.shops.example.com", Host: source.Host}, {Alias: "wrong-alias.example.com", Host: wrong.Host}, {Alias: "sidecar-alias.example.com", Host: sidecar.Host}} {
		a.App = source.App
		if err := e.reg.UpsertAlias(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if len(e.ReplicaSnapshots()) != 2 {
		t.Fatalf("validated source and forward sets missing: %+v", e.ReplicaSnapshots())
	}
	replicaSettled(t, clock, 4)
	clock.advance(time.Second)
	replicaSettled(t, clock, 8)
	var sourceSet, aliasSet string
	for _, host := range []string{source.Host, platform.Host, "custom.example.com", "branch.shops.example.com", forward.Host} {
		w := replicaRoutingGet(e, host)
		if w.Code != 200 || w.Body.String() != "set" {
			t.Fatalf("%s: %d %s", host, w.Code, w.Body)
		}
		up, ok := e.lookupUpstream(host)
		if !ok || up.route.Account != source.Account || up.hibernating || !up.viaTunnel {
			t.Fatalf("alias tenancy %s: %+v", host, up)
		}
		if host == source.Host {
			sourceSet = up.route.FleetBoxes
		} else if host != forward.Host {
			if up.route.Host != source.Host {
				t.Fatalf("alias %s uses probe key %s, want %s", host, up.route.Host, source.Host)
			}
			aliasSet = up.route.FleetBoxes
		}
		if sourceSet != "" && aliasSet != "" && sourceSet != aliasSet {
			t.Fatal("alias changed set")
		}
	}
	before := dials.Load()
	for _, host := range []string{wrong.Host, "wrong-alias.example.com", conflict.Host} {
		if w := replicaRoutingGet(e, host); w.Code == 200 || e.Allowed(host) {
			t.Fatalf("refused owner served %s", host)
		}
	}
	wrongOwnerDials := dials.Load() - before
	before = dials.Load()
	for _, host := range []string{sidecar.Host, "sidecar-alias.example.com"} {
		if w := replicaRoutingGet(e, host); w.Code == 200 || e.Allowed(host) {
			t.Fatalf("sidecar served %s", host)
		}
	}
	sidecarDials := dials.Load() - before
	// TestReplicaAliasesPreserveSetAuthority
	if sourceSet != aliasSet || wrongOwnerDials != 0 || sidecarDials != 0 {
		t.Fatal("alias or dispatch escaped set authority")
	}
	// The same verdict also controls edges-file and alias-parent consumers.
	rows, _ := e.reg.List()
	verdict := FleetArmVerdict(rows, ForwardOwners{Fleets: map[string]string{"pi": source.Account}}, true, true)
	for _, host := range []string{source.Host, platform.Host, forward.Host} {
		if verdict.Served[host].Account != source.Account {
			t.Fatalf("verdict lost %s", host)
		}
	}
	t.Setenv("CARLOS_FLEET", "pi")
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if w := replicaRoutingGet(e, forward.Host); w.Code == 200 || e.Allowed(forward.Host) {
		t.Fatal("non-hub forward served")
	}
	t.Setenv("CARLOS_FLEET", "")
	// PutForward refuses backend columns; inject one as an on-disk corruption.
	corruptRow(t, e.reg.Path(), forward.Host, "addr", "127.0.0.1:1")
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if w := replicaRoutingGet(e, forward.Host); w.Code == 200 || e.Allowed(forward.Host) {
		t.Fatal("forbidden forward column served")
	}
}

func TestReplicaReloadAndBindingRace(t *testing.T) {
	e, rt, clock := replicaRoutingFixture(t, func(http.ResponseWriter, *http.Request) {})
	if err := e.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	p := e.replicaProbes
	p.mu.Lock()
	removed, survivor := p.jobs[replicaSlot{rt.Host, "box-00"}], p.jobs[replicaSlot{rt.Host, "box-01"}]
	p.mu.Unlock()
	if removed == nil || survivor == nil {
		t.Fatal("Reload did not create probe jobs")
	}
	replicaSettled(t, clock, 2)
	clock.advance(time.Second)
	replicaSettled(t, clock, 4)
	rt.FleetBoxes = `["box-01"]`
	rt.ReplicaRevision++
	if err := e.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	// The work takes seconds of CPU under -race, so a busy machine needs far
	// longer than an idle one (#2001): only a real deadlock reaches this.
	const stuck = time.Minute
	const reloads = 8
	reloadErrs := make(chan error, reloads) // not t.Error: one may outlast a failed test
	var wg sync.WaitGroup
	for i := 0; i < reloads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reloadErrs <- e.Reload()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			e.tunnels.CloseChannel("pi/box-00")
			replicaConnect(e.tunnels, "pi/box-00")
		}
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(stuck):
		t.Fatal("Reload deadlock")
	}
	for i := 0; i < reloads; i++ {
		if err := <-reloadErrs; err != nil {
			t.Error(err)
		}
	}
	select {
	case <-removed.done:
	case <-time.After(stuck):
		t.Fatal("removed job leaked")
	}
	p.mu.Lock()
	same := p.jobs[replicaSlot{rt.Host, "box-01"}] == survivor
	n := len(p.jobs)
	p.mu.Unlock()
	if !same || n != 1 {
		t.Fatalf("survivor restarted or removed job kept: %v %d", same, n)
	}
	live := p.Live(rt.Host)
	if len(live) != 1 || live[0].Box != "box-01" {
		t.Fatalf("revision filtered survivor or removed box live: %+v", live)
	}
	rt.ReplicaIncarnation = "next-life"
	if err := e.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if len(p.Live(rt.Host)) != 0 {
		t.Fatal("old lifetime health survived")
	}
	select {
	case <-survivor.done:
	case <-time.After(stuck):
		t.Fatal("old lifetime job leaked")
	}
	e.stopReplicaProbes()
	if !reflect.DeepEqual(e.ReplicaSnapshots(), map[string]replicas.Snapshot{}) {
		t.Fatal("shutdown retained jobs")
	}
}

func TestReplicaStatusExcludesUpstreams(t *testing.T) {
	e, rt, _ := replicaRoutingFixture(t, func(http.ResponseWriter, *http.Request) {})
	if err := e.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if len(e.ReplicaSnapshots()[rt.Host].Copies) != 2 {
		t.Fatal("missing copy observations")
	}
	if states := e.UpstreamStates(); len(states) != 0 {
		t.Fatalf("replica copies exposed as tenant upstreams: %+v", states[rt.Host])
	}
}

func TestReplicaStructuralRefusal(t *testing.T) {
	_, rt := replicaHubFixture(t, 2)
	rt.Status = "ready"
	for _, tc := range []struct {
		name   string
		mutate func(*registry.Route)
	}{
		{"projection", func(r *registry.Route) { r.Stateless = false }},
		{"account", func(r *registry.Route) { r.Account = "" }},
		{"app", func(r *registry.Route) { r.App = "" }},
		{"platform", func(r *registry.Route) { r.Platform = true }},
		{"ha", func(r *registry.Route) { r.HA = true }},
		{"hibernate", func(r *registry.Route) { r.Hibernate = true }},
		{"tunnel", func(r *registry.Route) { r.Tunnel = "t1" }},
		{"kind", func(r *registry.Route) { r.Kind = "static" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := rt
			tc.mutate(&bad)
			verdict := FleetArmVerdict([]registry.Route{bad}, ForwardOwners{Fleets: map[string]string{"pi": rt.Account}}, true, true)
			reason, refused := verdict.Refused[bad.Host]
			if !refused || reason == "" || reason == replicaUnavailable || len(verdict.Arm) != 0 || len(verdict.Served) != 0 {
				t.Fatalf("structural refusal misreported as health: %+v", verdict)
			}
		})
	}
}
