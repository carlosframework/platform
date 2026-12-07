package edge

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

var wakeNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
var wakeRoute = registry.Route{Host: "shop.example.com", Account: release.OpsAccount, App: "shop", HA: true}

func wakeFile(ref string) map[string]any {
	return map[string]any{
		"v": 1, "box": ref, "box_id": "i-" + ref, "eip": "203.0.113.10",
		"region": "ie", "placement": "hapair", "data_bucket": "data", "secrets_key_fp": "fp",
		"generation": wakeNow.Format(time.RFC3339Nano), "capabilities": []string{boxchoice.Capability},
		"hibernation_configured": true, "serves_shared_pool": false, "served_pools": []string{""},
		"hosts":    map[string]any{wakeRoute.Host: map[string]any{"role": "home", "account": wakeRoute.Account, "app": wakeRoute.App}},
		"headroom": map[string]any{"mem_free_mib": 50, "mem_total_mib": 100, "disk_free_mib": 50, "disk_total_mib": 100, "awake": 2, "apps": map[string]any{release.OpsAccount + "/shop": 2}},
	}
}

func wakeBody(t *testing.T, f map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wakeMap(t *testing.T, files ...map[string]any) *homeMap {
	t.Helper()
	m := newHomeMap(nil, "self")
	m.privateDial = true
	m.keyCurrent = []byte("cached-key")
	snap := &homeSnapshot{files: map[string]edgesFileView{}, read: true}
	for i, f := range files {
		// A body is read only under its own box's key (hunt H3-M4).
		key := fmt.Sprintf("control/edges/%d.json", i)
		if box, ok := f["box"].(string); ok && box != "" {
			key = edgesfile.Key(box)
		}
		parsed, err := parseEdgesFile(key, wakeBody(t, f))
		if err != nil {
			t.Fatal(err)
		}
		snap.files[key] = parsed
	}
	snap.hosts, _ = foldHomes(snap.files, m.self, m.privateDial)
	m.snap = snap
	return m
}

func wakeRefs(s boxchoice.WakeSnapshot) []string {
	refs := []string{}
	for _, c := range s.Serving {
		refs = append(refs, c.BoxID)
	}
	return refs
}

func wantWakeRefs(t *testing.T, m *homeMap, want ...string) boxchoice.WakeSnapshot {
	t.Helper()
	s := m.wakeSnapshot(wakeRoute, wakeNow)
	if !s.Enabled || !s.Usable || s.Self != "self" || s.Region != "ie" {
		t.Fatalf("unusable snapshot: %+v", s)
	}
	if got := wakeRefs(s); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs %v, want %v", got, want)
	}
	return s
}

func TestWakeSnapshotCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"store", "data_bucket", "other"}, {"empty-store", "data_bucket", ""}, {"key", "secrets_key_fp", "other"}, {"empty-key", "secrets_key_fp", ""},
		{"region", "region", "uk"}, {"placement", "placement", "other"}, {"capability", "capabilities", []string{}},
		{"config", "hibernation_configured", false}, {"dial", "eip", ""}, {"draining", "draining", true}, {"drained", "drained", true}, {"role", "role", "booting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := wakeFile("peer")
			peer[tc.field] = tc.value
			wantWakeRefs(t, wakeMap(t, wakeFile("self"), peer), "self")
		})
	}
	wantWakeRefs(t, wakeMap(t, wakeFile("self"), wakeFile("peer")), "peer", "self")
	for _, field := range []string{"data_bucket", "secrets_key_fp", "region", "generation", "capabilities", "hibernation_configured"} {
		t.Run("own-missing-"+field, func(t *testing.T) {
			own := wakeFile("self")
			delete(own, field)
			if s := wakeMap(t, own, wakeFile("peer")).wakeSnapshot(wakeRoute, wakeNow); s.Usable {
				t.Fatalf("missing %s usable: %+v", field, s)
			}
		})
	}
	m := wakeMap(t, wakeFile("self"))
	m.privateDial = false
	if s := m.wakeSnapshot(wakeRoute, wakeNow); s.Enabled {
		t.Fatal("switch off enabled placement")
	}
	if s := wakeMap(t, wakeFile("peer")).wakeSnapshot(wakeRoute, wakeNow); s.Usable {
		t.Fatal("missing own file usable")
	}
	var nilMap *homeMap
	if s := nilMap.wakeSnapshot(wakeRoute, wakeNow); s.Usable {
		t.Fatal("nil map usable")
	}
}

// TestWakeSnapshotHomePlacement pins the home region: its boxes run with
// CARLOS_REGION unset, so their files omit "placement". That is a placement
// scope of its own, matched exactly, not missing identity.
func TestWakeSnapshotHomePlacement(t *testing.T) {
	home := func(ref string) map[string]any {
		f := wakeFile(ref)
		delete(f, "placement")
		return f
	}
	explicitEmpty := home("peer")
	explicitEmpty["placement"] = ""
	wantWakeRefs(t, wakeMap(t, home("self"), home("peer")), "peer", "self")
	wantWakeRefs(t, wakeMap(t, home("self"), explicitEmpty), "peer", "self")
	// A placed box and a home box are different scopes, in both directions.
	wantWakeRefs(t, wakeMap(t, home("self"), wakeFile("peer")), "self")
	placedSelf := wakeMap(t, wakeFile("self"), home("peer"))
	if s := placedSelf.wakeSnapshot(wakeRoute, wakeNow); !s.Usable || !reflect.DeepEqual(wakeRefs(s), []string{"self"}) {
		t.Fatalf("placed self took a home peer: %+v", s)
	}
	// Everything else still declines toward Base for a home box.
	for _, field := range []string{"data_bucket", "secrets_key_fp", "region", "capabilities"} {
		own := home("self")
		delete(own, field)
		if s := wakeMap(t, own, home("peer")).wakeSnapshot(wakeRoute, wakeNow); s.Usable {
			t.Fatalf("home box missing %s usable: %+v", field, s)
		}
	}
	// An explicit null is malformed, not the home scope: own null is
	// unusable but keeps its safety denial, a null peer is excluded.
	nullSelf := home("self")
	nullSelf["placement"] = nil
	nullSelf["draining"] = true
	if s := wakeMap(t, nullSelf, home("peer")).wakeSnapshot(wakeRoute, wakeNow); s.Usable || !s.LocalDenied {
		t.Fatalf("own null placement: %+v", s)
	}
	nullPeer := home("peer")
	nullPeer["placement"] = nil
	wantWakeRefs(t, wakeMap(t, home("self"), nullPeer), "self")
	// The holder decoder still reads a null placement as before.
	if _, err := parseEdgesFile(edgesfile.Key("peer"), wakeBody(t, nullPeer)); err != nil {
		t.Fatalf("holder decoder refused null placement: %v", err)
	}
}

func TestWakeSnapshotRequiresSigningKey(t *testing.T) {
	for _, key := range [][]byte{nil, {}, []byte("cached-key")} {
		m := wakeMap(t, wakeFile("self"), wakeFile("peer"))
		m.keyCurrent = key
		want := []string{"self"}
		if len(key) > 0 {
			want = []string{"peer", "self"}
		}
		s := wantWakeRefs(t, m, want...)
		if len(key) == 0 {
			c, ok := boxchoice.ChooseColdWake(wakeRoute.Host, release.OpsAccount+"/shop", "", s, wakeNow)
			if !ok || c.Ref != "self" {
				t.Fatalf("no key prevented local HA choice: %+v %v", c, ok)
			}
		}
	}
	m := wakeMap(t, wakeFile("self"), wakeFile("peer"))
	m.keyCurrent = nil
	m.keyNext = []byte("next-key")
	wantWakeRefs(t, m, "peer", "self")
}

func TestWakeSnapshotRequiresThePrimaryHost(t *testing.T) {
	for _, tc := range []struct {
		name         string
		host         map[string]any
		nameOverride string
	}{
		{"primary", map[string]any{"role": "home", "account": release.OpsAccount, "app": "shop"}, ""},
		{"no-primary", nil, ""}, {"alias", map[string]any{"role": "home", "account": release.OpsAccount, "app": "shop", "alias": true}, ""},
		{"cert", map[string]any{"role": "wildcard", "account": release.OpsAccount, "app": "shop"}, ""},
		{"wildcard", map[string]any{"role": "home", "account": release.OpsAccount, "app": "shop", "wildcard": true}, ""},
		{"pattern", map[string]any{"role": "home", "account": release.OpsAccount, "app": "shop"}, "*.example.com"},
		{"replica", map[string]any{"role": "home", "account": release.OpsAccount, "app": "shop", "replica": true}, ""},
		{"account", map[string]any{"role": "home", "account": "other", "app": "shop"}, ""},
		{"app", map[string]any{"role": "home", "account": release.OpsAccount, "app": "other"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := wakeFile("peer")
			hosts := map[string]any{}
			name := wakeRoute.Host
			if tc.nameOverride != "" {
				name = tc.nameOverride
			}
			if tc.host != nil {
				hosts[name] = tc.host
			}
			peer["hosts"] = hosts
			want := []string{"self"}
			if tc.name == "primary" {
				want = []string{"peer", "self"}
			}
			wantWakeRefs(t, wakeMap(t, wakeFile("self"), peer), want...)
		})
	}
}

func TestWakeSnapshotSelfAdoptsBeforePublication(t *testing.T) {
	own, peer := wakeFile("self"), wakeFile("peer")
	own["hosts"] = map[string]any{}
	peer["hosts"] = map[string]any{}
	m := wakeMap(t, own, peer)
	wantWakeRefs(t, m, "self")
	rt := wakeRoute
	rt.Host = "SHOP.EXAMPLE.COM.:443"
	rt.Account = "legacy-account"
	peer = wakeFile("peer")
	m = wakeMap(t, own, peer)
	if s := m.wakeSnapshot(rt, wakeNow); !reflect.DeepEqual(wakeRefs(s), []string{"peer", "self"}) {
		t.Fatalf("canonical route: %+v", s)
	}
}

func TestWakeSnapshotUsesBoxReference(t *testing.T) {
	peer := wakeFile("peer")
	peer["headroom"].(map[string]any)["mem_free_mib"] = 90
	m := wakeMap(t, wakeFile("self"), peer)
	s := wantWakeRefs(t, m, "peer", "self")
	c, ok := boxchoice.ChooseColdWake(wakeRoute.Host, release.OpsAccount+"/shop", "peer", s, wakeNow)
	if !ok || c.Ref != "peer" || s.Running["peer"].Apps[release.OpsAccount+"/shop"] != 2 {
		t.Fatalf("wrong box reference: %+v %+v", c, s)
	}
	if _, ok := m.boxInView(c.Ref, wakeNow); !ok {
		t.Fatal("choice fails holder view")
	}
	if _, ok := s.Running["i-peer"]; ok {
		t.Fatal("load keyed by cloud id")
	}
}

func TestWakeSnapshotFreshness(t *testing.T) {
	for _, tc := range []struct {
		name  string
		gen   any
		fresh bool
	}{
		{"past-boundary", wakeNow.Add(-15 * time.Minute).Format(time.RFC3339Nano), true},
		{"past-outside", wakeNow.Add(-15*time.Minute - time.Nanosecond).Format(time.RFC3339Nano), false},
		{"future-boundary", wakeNow.Add(time.Minute).Format(time.RFC3339Nano), true},
		{"future-outside", wakeNow.Add(time.Minute + time.Nanosecond).Format(time.RFC3339Nano), false},
		{"bad", "yesterday", false}, {"absent", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			own := wakeFile("self")
			if tc.gen == nil {
				delete(own, "generation")
			} else {
				own["generation"] = tc.gen
			}
			if s := wakeMap(t, own).wakeSnapshot(wakeRoute, wakeNow); s.Usable != tc.fresh {
				t.Fatalf("own usable=%v want %v", s.Usable, tc.fresh)
			}
			peer := wakeFile("peer")
			if tc.gen == nil {
				delete(peer, "generation")
			} else {
				peer["generation"] = tc.gen
			}
			want := []string{"self"}
			if tc.fresh {
				want = []string{"peer", "self"}
			}
			wantWakeRefs(t, wakeMap(t, wakeFile("self"), peer), want...)
		})
	}
	for _, tc := range []struct {
		field string
		value any
	}{{"role", "drain"}, {"role", "platform"}, {"role", 42}, {"role", nil}, {"draining", true}, {"draining", "bad"}, {"drained", true}, {"drained", []string{}}} {
		t.Run(fmt.Sprintf("denied-%s-%v", tc.field, tc.value), func(t *testing.T) {
			own := wakeFile("self")
			own[tc.field] = tc.value
			own["generation"] = wakeNow.Add(-time.Hour).Format(time.RFC3339)
			s := wakeMap(t, own, wakeFile("peer")).wakeSnapshot(wakeRoute, wakeNow)
			if !s.LocalDenied || s.Usable {
				t.Fatalf("stale safety fields lost: %+v", s)
			}
		})
	}
	own := wakeFile("self")
	own["role"] = "platform"
	s := wantWakeRefs(t, wakeMap(t, own, wakeFile("peer")), "peer")
	if !s.LocalDenied {
		t.Fatal("non-serving self not denied")
	}
	// A failed refresh carries the original generation, not the refresh time.
	store := meshTestStore(t)
	own = wakeFile("self")
	own["generation"] = wakeNow.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	putJSON(t, store, "control/edges/self.json", string(wakeBody(t, own)))
	m := newHomeMap(store, "self")
	m.privateDial = true
	refreshHomeMap(t, m)
	putJSON(t, store, "control/edges/self.json", `{"v":1,"generation":"new",`)
	refreshHomeMap(t, m)
	if m.partialPolls != 1 {
		t.Fatal("malformed file was not carried forward")
	}
	if s := m.wakeSnapshot(wakeRoute, wakeNow.Add(time.Nanosecond)); s.Usable {
		t.Fatal("carry-forward refreshed generation")
	}
}

func TestWakeSnapshotMalformedAdditionsPreserveHolder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"generation", func(f map[string]any) { f["generation"] = 42 }},
		{"capabilities", func(f map[string]any) { f["capabilities"] = true }},
		{"null-capability", func(f map[string]any) { f["capabilities"] = []any{nil, boxchoice.Capability} }},
		{"config", func(f map[string]any) { f["hibernation_configured"] = "yes" }},
		{"draining", func(f map[string]any) { f["draining"] = "no" }},
		{"role", func(f map[string]any) { f["role"] = false }},
		{"drained", func(f map[string]any) { f["drained"] = 42 }},
		{"headroom", func(f map[string]any) { f["headroom"] = true }},
		{"mem-free", func(f map[string]any) { f["headroom"].(map[string]any)["mem_free_mib"] = "lots" }},
		{"mem-total", func(f map[string]any) { f["headroom"].(map[string]any)["mem_total_mib"] = true }},
		{"disk-free", func(f map[string]any) { f["headroom"].(map[string]any)["disk_free_mib"] = []int{} }},
		{"disk-total", func(f map[string]any) { f["headroom"].(map[string]any)["disk_total_mib"] = nil }},
		{"awake", func(f map[string]any) { f["headroom"].(map[string]any)["awake"] = "two" }},
		{"replica", func(f map[string]any) {
			f["hosts"].(map[string]any)[wakeRoute.Host].(map[string]any)["replica"] = "false"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := wakeFile("peer")
			tc.mutate(peer)
			m := wakeMap(t, wakeFile("self"), peer)
			wantWakeRefs(t, m, "self")
			if _, ok := m.boxInView("peer", wakeNow); !ok {
				t.Fatal("malformed addition removed holder")
			}
			addr, box, ok := m.Home(wakeRoute.Host)
			if tc.name == "drained" {
				if !ok || addr != "" || box != "" {
					t.Fatal("malformed safety field must hold the name without a dial target")
				}
			} else if !ok || addr == "" {
				t.Fatal("malformed addition removed folded home")
			}
		})
	}
	for _, apps := range []any{"bad", map[string]any{release.OpsAccount + "/shop": "bad"}, map[string]any{release.OpsAccount + "/shop": nil, release.OpsAccount + "/other": 3}, nil} {
		peer := wakeFile("peer")
		peer["headroom"].(map[string]any)["apps"] = apps
		s := wantWakeRefs(t, wakeMap(t, wakeFile("self"), peer), "peer", "self")
		if len(s.Running["peer"].Apps) != 0 || len(boxchoice.Placeable(s.Serving, nil, wakeNow)) != 2 {
			t.Fatalf("bad apps invalidates core: %+v", s)
		}
	}
	// Existing holder identity fields remain strict.
	for _, field := range []string{"box", "region", "data_bucket", "secrets_key_fp"} {
		f := wakeFile("peer")
		f[field] = true
		if _, err := parseEdgesFile("peer", wakeBody(t, f)); err == nil {
			t.Fatalf("relaxed holder decoder for %s", field)
		}
	}
}

func TestWakeSnapshotHeadroomAndApps(t *testing.T) {
	peer := wakeFile("peer")
	delete(peer, "headroom")
	m := wakeMap(t, wakeFile("self"), peer)
	s := wantWakeRefs(t, m, "peer", "self")
	if c := boxchoice.Placeable(s.Serving, nil, wakeNow); len(c) != 1 || c[0].BoxID != "self" {
		t.Fatalf("missing headroom eligible: %+v", c)
	}
	peer = wakeFile("peer")
	peer["headroom"].(map[string]any)["apps"] = map[string]any{release.OpsAccount + "/shop": -2, release.OpsAccount + "/other": 3}
	m = wakeMap(t, wakeFile("self"), peer)
	s = wantWakeRefs(t, m, "peer", "self")
	if s.Running["peer"].Apps[release.OpsAccount+"/shop"] != 0 || s.Running["peer"].Apps[release.OpsAccount+"/other"] != 3 {
		t.Fatalf("negative spread: %+v", s.Running)
	}
	s.Running["peer"].Apps[release.OpsAccount+"/other"] = 99
	delete(s.Running, "self")
	s.Serving[0].MemFreeMiB = 999
	next := m.wakeSnapshot(wakeRoute, wakeNow)
	if next.Running["peer"].Apps[release.OpsAccount+"/other"] != 3 || next.Serving[0].MemFreeMiB != 50 || len(next.Running) != 2 {
		t.Fatal("projection mutated immutable fold")
	}
}

type wakeNoIOStore struct {
	release.Store
	calls int
}

func (s *wakeNoIOStore) Get(context.Context, string) ([]byte, string, error) {
	s.calls++
	return nil, "", fmt.Errorf("unexpected GET")
}
func (s *wakeNoIOStore) List(context.Context, string) ([]string, error) {
	s.calls++
	return nil, fmt.Errorf("unexpected LIST")
}
func (s *wakeNoIOStore) ListDirs(context.Context, string) ([]string, error) {
	s.calls++
	return nil, fmt.Errorf("unexpected ListDirs")
}
func (s *wakeNoIOStore) Put(context.Context, string, []byte, string) (string, error) {
	s.calls++
	return "", fmt.Errorf("unexpected PUT")
}
func (s *wakeNoIOStore) Delete(context.Context, string) error {
	s.calls++
	return fmt.Errorf("unexpected DELETE")
}
func TestWakeSnapshotNoIO(t *testing.T) {
	m := wakeMap(t, wakeFile("self"), wakeFile("peer"))
	store := &wakeNoIOStore{}
	m.s = store
	for i := 0; i < 100; i++ {
		wantWakeRefs(t, m, "peer", "self")
	}
	if store.calls != 0 {
		t.Fatalf("projection made %d store calls", store.calls)
	}
}

func TestWakePlacementFiltersEveryPool(t *testing.T) {
	for _, sidecar := range []bool{false, true} {
		for _, pool := range []string{"", "ha"} {
			for _, evidence := range []any{nil, "absent", "bad", []string{}, []string{""}, []string{"ha"}, []any{"ha", nil}} {
				own, peer := wakeFile("self"), wakeFile("peer")
				own["served_pools"], peer["served_pools"] = evidence, evidence
				if text, ok := evidence.(string); ok && text == "absent" {
					delete(own, "served_pools")
					delete(peer, "served_pools")
				}
				rt := wakeRoute
				rt.Pool = pool
				placement := ""
				if sidecar {
					rt.Host = provision.SidecarHost("bot", rt.App, rt.Account)
					rt.Kind = provision.SidecarKind
					rt.Provisioned = true
					rt.Region = "hapair"
					placement = provision.PlacementAny
				}
				s := wakeMap(t, own, peer).dutySnapshot(rt, wakeNow, placement)
				valid := false
				if pools, ok := evidence.([]string); ok {
					for _, p := range pools {
						valid = valid || p == pool
					}
				}
				if s.LocalDenied == valid || (len(s.Serving) > 0) != valid {
					t.Fatalf("sidecar=%v pool=%q evidence=%v snapshot=%+v", sidecar, pool, evidence, s)
				}
			}
		}
	}
}

// #1767: a candidate says whether its box publishes
// refuses-generations-lock-1.
func TestWakeSnapshotRefusesGenerationsLock(t *testing.T) {
	peer := wakeFile("peer")
	peer["capabilities"] = []string{boxchoice.Capability, boxchoice.RefusesGenerationsLockCapability}
	s := wantWakeRefs(t, wakeMap(t, wakeFile("self"), peer), "peer", "self")
	got := map[string]bool{}
	for _, c := range s.Serving {
		got[c.BoxID] = c.RefusesGenerationsLock
	}
	if !got["peer"] || got["self"] {
		t.Fatalf("RefusesGenerationsLock %v, want peer only", got)
	}
}
