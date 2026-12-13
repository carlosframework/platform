package appconfig

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// reachWorld is one app (bab/relay) with every layer the classifier reads:
// a default bundle stating SHARED (opted in to exec_delivery or not), an
// unowned "prod" bundle stating PROD_KEY, an owned "team" bundle stating
// TEAM_ONLY, and an instance overlay stating INST_KEY for each host in
// overlays. "ghost" is an environment with no bundle.
func reachWorld(t *testing.T, optIn bool, overlays ...string) (context.Context, release.Store) {
	t.Helper()
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"SHARED": "d"}); err != nil {
		t.Fatal(err)
	}
	if optIn {
		if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ApplyEnvironment(ctx, s, "bab", "relay", "prod", map[string]Var{"PROD_KEY": {Kind: "env", Value: "p"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "relay", "team", "alta", map[string]Var{"TEAM_ONLY": {Kind: "env", Value: "y"}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, h := range overlays {
		if _, _, err := ApplyInstance(ctx, s, "bab", "relay", h, map[string]Var{"INST_KEY": {Kind: "env", Value: "i"}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, s
}

// reachRoute builds a ready bab/relay route of one shape. "blocked" is a
// stamped route the shape rail refuses (a socket upstream).
func reachRoute(shape, host, env string) registry.Route {
	rt := registry.Route{Host: host, Kind: "instance", App: "relay", Account: "bab", Status: "ready", Environment: env}
	switch shape {
	case "unit":
		rt.Addr, rt.Backing = "127.0.0.1:9001", registry.BackingUnit
	case "stamped":
		rt.Addr, rt.Unit = "127.0.0.1:9002", "u-"+strings.SplitN(host, ".", 2)[0]+".service"
	case "blocked":
		rt.Socket, rt.Unit = "/run/"+host+".sock", "b-"+strings.SplitN(host, ".", 2)[0]+".service"
	case "socket":
		rt.Socket = "/run/" + host + ".sock"
	case "sidecar":
		rt.Kind = "sidecar"
	case "addr":
		rt.Addr = "127.0.0.1:9003"
	case "sidecar+addr": // overlapping predicates: sidecar and addr
		rt.Kind, rt.Addr = "sidecar", "127.0.0.1:9004"
	case "sidecar+addrs":
		rt.Kind, rt.Addrs = "sidecar", "127.0.0.1:9005"
	case "unit+stamp": // unit-backed and stamped: stays on carlos-app@
		rt.Addr, rt.Backing, rt.Unit = "127.0.0.1:9006", registry.BackingUnit, "w-"+strings.SplitN(host, ".", 2)[0]+".service"
	default:
		panic(shape)
	}
	return rt
}

// reachWhere names the one list host is in ("" for none) and fails the test
// when it is in more than one.
func reachWhere(t *testing.T, w WriteReach, host string) (string, ReachHost) {
	t.Helper()
	var at []string
	var got ReachHost
	for name, l := range map[string][]ReachHost{"self": w.Self, "carloku": w.Carloku, "yours": w.Yours, "starting": w.Starting, "unresolved": w.Unresolved} {
		for _, h := range l {
			if h.Host == host {
				at, got = append(at, name), h
			}
		}
	}
	for _, b := range w.Blocked {
		if b.Host == host {
			at = append(at, "blocked")
		}
	}
	for name, l := range map[string][]string{"unseen": w.Unseen, "undelivered": w.Undelivered} {
		for _, h := range l {
			if h == host {
				at = append(at, name)
			}
		}
	}
	if len(at) > 1 {
		t.Fatalf("%s is in %v, want at most one list: %+v", host, at, w)
	}
	if len(at) == 0 {
		return "", got
	}
	return at[0], got
}

func TestClassifyWriteTable(t *testing.T) {
	const h = "aa.example.com"
	asleep := map[string]HostFact{h: {Asleep: true}}
	awake := map[string]HostFact{h: {}}
	managed := map[string]HostFact{h: {Managed: true}}
	notReady := func(rt registry.Route) registry.Route { rt.Status = "starting"; return rt }
	cases := []struct {
		name     string
		optIn    bool
		overlay  bool
		failKey  string // a key the store will not read
		route    *registry.Route
		record   *ReachRecord
		hosts    map[string]HostFact
		envName  string
		keys     []string
		want     string
		how      ReachHow
		why      ReachWhy
		wantUnit string
	}{
		{name: "unit route updates itself", route: ptr(reachRoute("unit", h, "")), keys: []string{"SHARED"}, want: "self"},
		{name: "unit route asleep", route: ptr(reachRoute("unit", h, "")), hosts: asleep, keys: []string{"SHARED"}, want: "starting", why: ReachWhyAsleep},
		{name: "socket unreported", route: ptr(reachRoute("socket", h, "")), keys: []string{"SHARED"}, want: "self"},
		{name: "socket reported awake", route: ptr(reachRoute("socket", h, "")), hosts: awake, keys: []string{"SHARED"}, want: "self"},
		{name: "socket asleep", route: ptr(reachRoute("socket", h, "")), hosts: asleep, keys: []string{"SHARED"}, want: "starting", why: ReachWhyAsleep},
		// Not ready: its shape's pass delivers once it is (coordinator
		// ruling); addr stays out, as the notice has always had it.
		{name: "unit not ready", route: ptr(notReady(reachRoute("unit", h, ""))), keys: []string{"SHARED"}, want: "starting", why: ReachWhyNotRunning},
		{name: "stamped not ready", route: ptr(notReady(reachRoute("stamped", h, ""))), hosts: asleep, keys: []string{"SHARED"}, want: "starting", why: ReachWhyNotRunning, wantUnit: "u-aa.service"},
		{name: "socket not ready", route: ptr(notReady(reachRoute("socket", h, ""))), keys: []string{"SHARED"}, want: "starting", why: ReachWhyNotRunning},
		{name: "socket not ready and asleep", route: ptr(notReady(reachRoute("socket", h, ""))), hosts: asleep, keys: []string{"SHARED"}, want: "starting", why: ReachWhyAsleep},
		{name: "sidecar not ready, managed", route: ptr(notReady(reachRoute("sidecar", h, ""))), hosts: managed, keys: []string{"SHARED"}, want: "starting", why: ReachWhyNotRunning},
		{name: "sidecar not ready, unreported", route: ptr(notReady(reachRoute("sidecar", h, ""))), keys: []string{"SHARED"}, want: "starting", why: ReachWhyNotRunning},
		{name: "addr not ready is never starting", optIn: true, route: ptr(notReady(reachRoute("addr", h, ""))), keys: []string{"SHARED"}, want: ""},
		{name: "not ready, shadowed", route: ptr(notReady(reachRoute("socket", h, "prod"))), keys: []string{"PROD_KEY"}, want: ""},
		{name: "not ready, missing bound bundle", route: ptr(notReady(reachRoute("stamped", h, "ghost"))), keys: []string{"SHARED"}, want: "unresolved", why: ReachWhyNotRunning, wantUnit: "u-aa.service"},
		{name: "not ready, other environment", route: ptr(notReady(reachRoute("socket", h, "prod"))), envName: "team", keys: []string{"TEAM_ONLY"}, want: ""},
		{name: "not ready, owned env, default write", route: ptr(notReady(reachRoute("unit", h, "team"))), keys: []string{"SHARED"}, want: ""},
		{name: "sidecar managed", route: ptr(reachRoute("sidecar", h, "")), hosts: managed, keys: []string{"SHARED"}, want: "self"},
		{name: "sidecar unreported", route: ptr(reachRoute("sidecar", h, "")), keys: []string{"SHARED"}, want: "yours", how: ReachHowSidecar},
		{name: "sidecar unmanaged asleep", route: ptr(reachRoute("sidecar", h, "")), hosts: asleep, keys: []string{"SHARED"}, want: "starting", why: ReachWhyAsleep},
		{name: "addr opted in", optIn: true, route: ptr(reachRoute("addr", h, "")), keys: []string{"SHARED"}, want: "yours", how: ReachHowAddr},
		{name: "addr opted in and asleep stays yours", optIn: true, route: ptr(reachRoute("addr", h, "")), hosts: asleep, keys: []string{"SHARED"}, want: "yours", how: ReachHowAddr},
		{name: "addr not opted in", route: ptr(reachRoute("addr", h, "")), keys: []string{"SHARED"}, want: "undelivered"},
		{name: "stamped updates itself", route: ptr(reachRoute("stamped", h, "")), keys: []string{"SHARED"}, want: "self", wantUnit: "u-aa.service"},
		{name: "stamped asleep is never starting", route: ptr(reachRoute("stamped", h, "")), hosts: asleep, keys: []string{"SHARED"}, want: "self", wantUnit: "u-aa.service"},
		{name: "stamped blocked", route: ptr(reachRoute("blocked", h, "")), keys: []string{"SHARED"}, want: "blocked"},
		{name: "bound route, default write", route: ptr(reachRoute("socket", h, "prod")), keys: []string{"SHARED"}, want: "self"},
		{name: "bound route, shadowed default write", route: ptr(reachRoute("socket", h, "prod")), keys: []string{"PROD_KEY"}, want: ""},
		{name: "bound addr, shadowed default write", optIn: true, route: ptr(reachRoute("addr", h, "prod")), keys: []string{"PROD_KEY"}, want: ""},
		{name: "bound route, its own write", route: ptr(reachRoute("socket", h, "prod")), envName: "prod", keys: []string{"PROD_KEY"}, want: "self"},
		{name: "unbound route, named write", route: ptr(reachRoute("socket", h, "")), envName: "prod", keys: []string{"PROD_KEY"}, want: ""},
		{name: "owned env, default write", route: ptr(reachRoute("socket", h, "team")), keys: []string{"SHARED"}, want: ""},
		{name: "owned env, its own write", route: ptr(reachRoute("socket", h, "team")), envName: "team", keys: []string{"TEAM_ONLY"}, want: "self"},
		{name: "owned env addr is standalone", optIn: true, route: ptr(reachRoute("addr", h, "team")), envName: "team", keys: []string{"TEAM_ONLY"}, want: "undelivered"},
		{name: "missing bound bundle", route: ptr(reachRoute("socket", h, "ghost")), keys: []string{"SHARED"}, want: "unresolved"},
		{name: "unreadable bound bundle", route: ptr(reachRoute("unit", h, "prod")), failKey: EnvironmentKey("bab", "relay", "prod"), keys: []string{"SHARED"}, want: "unresolved"},
		{name: "unreadable default bundle", route: ptr(reachRoute("socket", h, "")), failKey: Key("bab", "relay"), keys: []string{"SHARED"}, want: "unresolved"},
		{name: "overlay shadows", overlay: true, route: ptr(reachRoute("socket", h, "")), keys: []string{"INST_KEY"}, want: ""},
		{name: "overlay unreadable", overlay: true, route: ptr(reachRoute("sidecar", h, "")), failKey: InstanceConfigKey("bab", "relay", h), keys: []string{"INST_KEY"}, want: "unresolved"},
		{name: "addr, empty keys never reads the overlay", optIn: true, overlay: true, route: ptr(reachRoute("addr", h, "")), failKey: InstanceConfigKey("bab", "relay", h), want: "yours", how: ReachHowAddr},
		{name: "other app", route: ptr(func() registry.Route { r := reachRoute("socket", h, ""); r.App = "other"; return r }()), keys: []string{"SHARED"}, want: ""},
		{name: "other account", route: ptr(func() registry.Route { r := reachRoute("socket", h, ""); r.Account = "zed"; return r }()), keys: []string{"SHARED"}, want: ""},
		{name: "record only", record: &ReachRecord{Host: h}, keys: []string{"SHARED"}, want: "unseen"},
		{name: "record only, bound, shadowed", record: &ReachRecord{Host: h, Environment: "prod"}, keys: []string{"PROD_KEY"}, want: ""},
		{name: "record only, owned env, default write", record: &ReachRecord{Host: h, Environment: "team"}, keys: []string{"SHARED"}, want: ""},
		{name: "record only, other environment", record: &ReachRecord{Host: h}, envName: "prod", keys: []string{"PROD_KEY"}, want: ""},
		{name: "record only, overlay shadows", overlay: true, record: &ReachRecord{Host: h}, keys: []string{"INST_KEY"}, want: ""},
		{name: "record only, unreadable overlay is unseen", overlay: true, record: &ReachRecord{Host: h}, failKey: InstanceConfigKey("bab", "relay", h), keys: []string{"INST_KEY"}, want: "unseen"},
		{name: "record only, unreadable env is unseen", record: &ReachRecord{Host: h, Environment: "team"}, failKey: EnvironmentKey("bab", "relay", "team"), keys: []string{"SHARED"}, want: "unseen"},
		{name: "record only, unreadable env under a shadowing overlay is unseen", overlay: true, record: &ReachRecord{Host: h, Environment: "prod"}, failKey: EnvironmentKey("bab", "relay", "prod"), keys: []string{"INST_KEY"}, want: "unseen"},
		{name: "record of a local route is the route's", route: ptr(reachRoute("socket", h, "")), record: &ReachRecord{Host: h}, keys: []string{"SHARED"}, want: "self"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var overlays []string
			if tc.overlay {
				overlays = []string{h}
			}
			ctx, s := reachWorld(t, tc.optIn, overlays...)
			if tc.failKey != "" {
				s = &failingKeyStore{Store: s, failKey: tc.failKey, err: errors.New("503 slow down")}
			}
			var routes []registry.Route
			if tc.route != nil {
				routes = append(routes, *tc.route)
			}
			facts := ReachFacts{Hosts: tc.hosts, RecordsComplete: true}
			if tc.record != nil {
				facts.Records = append(facts.Records, *tc.record)
			}
			w := ClassifyWrite(ctx, s, routes, facts, "bab", "relay", tc.envName, tc.keys)
			got, rh := reachWhere(t, w, h)
			if got != tc.want || rh.How != tc.how || rh.Why != tc.why {
				t.Fatalf("%s in %q how=%q why=%q, want %q how=%q why=%q: %+v", h, got, rh.How, rh.Why, tc.want, tc.how, tc.why, w)
			}
			if tc.wantUnit != "" && rh.Unit != tc.wantUnit {
				t.Fatalf("Unit = %q, want %q", rh.Unit, tc.wantUnit)
			}
			if len(w.Carloku) != 0 || !w.RecordsComplete {
				t.Fatalf("Carloku = %v, RecordsComplete = %v", w.Carloku, w.RecordsComplete)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// reachCase is one generated combination over the table's axes.
type reachCase struct {
	optIn   bool
	failKey string
	routes  []registry.Route
	facts   ReachFacts
	envName string
	keys    []string
}

var (
	reachPool = func() []string {
		var p []string
		for i := range 24 {
			p = append(p, fmt.Sprintf("h%02d.example.com", i))
		}
		return p
	}()
	reachOverlays = reachPool[:8] // these hosts have an INST_KEY overlay
	reachShapes   = []string{"unit", "stamped", "blocked", "socket", "sidecar", "addr", "sidecar+addr", "sidecar+addrs", "unit+stamp"}
	reachEnvs     = []string{"", "", "prod", "team", "ghost"}
	reachKeySet   = []string{"SHARED", "PROD_KEY", "INST_KEY", "TEAM_ONLY"}
)

func genReachCase(r *rand.Rand) reachCase {
	c := reachCase{optIn: r.IntN(2) == 0, facts: ReachFacts{RecordsComplete: r.IntN(2) == 0}}
	switch r.IntN(5) {
	case 0:
		c.failKey = Key("bab", "relay")
	case 1:
		c.failKey = EnvironmentKey("bab", "relay", []string{"prod", "team"}[r.IntN(2)])
	case 2:
		c.failKey = InstanceConfigKey("bab", "relay", reachOverlays[r.IntN(len(reachOverlays))])
	}
	c.envName = []string{"", "", "prod", "team"}[r.IntN(4)]
	for _, k := range reachKeySet {
		if r.IntN(3) == 0 {
			c.keys = append(c.keys, k)
		}
	}
	hosts := slices.Clone(reachPool)
	r.Shuffle(len(hosts), func(i, j int) { hosts[i], hosts[j] = hosts[j], hosts[i] })
	n := r.IntN(10)
	for _, h := range hosts[:n] {
		rt := reachRoute(reachShapes[r.IntN(len(reachShapes))], h, reachEnvs[r.IntN(len(reachEnvs))])
		switch r.IntN(8) {
		case 0:
			rt.Status = "starting"
		case 1:
			rt.App = "other"
		case 2:
			rt.Account = "zed"
		case 3:
			rt.Platform = true
		}
		c.routes = append(c.routes, rt)
	}
	// Some routes collide with another app's "<host>.config" route.
	for _, rt := range slices.Clone(c.routes) {
		if r.IntN(6) == 0 {
			c.routes = append(c.routes, registry.Route{Host: rt.Host + ".config", Kind: "instance", App: "other", Account: "bab", Status: "ready", Socket: "/run/" + rt.Host + ".c.sock"})
		}
	}
	for _, h := range hosts[n : n+r.IntN(6)] {
		c.facts.Records = append(c.facts.Records, ReachRecord{Host: h, Environment: reachEnvs[r.IntN(len(reachEnvs))]})
	}
	// Some records name local hosts too: a record and a route of one host.
	for _, rt := range c.routes {
		if r.IntN(4) == 0 {
			c.facts.Records = append(c.facts.Records, ReachRecord{Host: rt.Host, Environment: rt.Environment})
		}
	}
	c.facts.Hosts = map[string]HostFact{}
	for _, h := range hosts[:n+3] {
		if f := r.IntN(4); f > 0 {
			c.facts.Hosts[h] = HostFact{Managed: f&1 == 1, Asleep: f&2 == 2}
		}
	}
	if r.IntN(6) == 0 {
		c.facts.Hosts = nil
	}
	return c
}

// reachOracleShadowed is the shadowing test from the world's known content:
// which of keys some layer above the written bundle states for a host bound
// to env.
func reachOracleShadowed(keys []string, envName, env, host string) bool {
	if len(keys) == 0 {
		return false
	}
	stated := map[string]bool{}
	if slices.Contains(reachOverlays, host) {
		stated["INST_KEY"] = true
	}
	if envName == "" && env == "prod" {
		stated["PROD_KEY"] = true
	}
	if envName == "" && env == "team" {
		stated["TEAM_ONLY"] = true
	}
	for _, k := range keys {
		if !stated[k] {
			return false
		}
	}
	return true
}

// reachInScope: the write reaches a host bound to env (narrowing and the
// owned environment's boundary, decided only when the bundle reads).
func reachInScope(c reachCase, env string) bool {
	if c.envName != "" && env != c.envName {
		return false
	}
	ownedReadable := c.failKey != EnvironmentKey("bab", "relay", "team")
	return !(c.envName == "" && env == "team" && ownedReadable)
}

func reachCandidate(rt registry.Route) bool {
	return unitDelivered(rt) || execSyncable(rt) || execSidecarCandidate(rt) || execAddrCandidate(rt)
}

// reachReached: a ready candidate, or a not-ready route a ready copy of
// which is a candidate whose delivery shape is not addr.
func reachReached(rt registry.Route) bool {
	if rt.Status == "" || rt.Status == "ready" {
		return reachCandidate(rt)
	}
	ready := rt
	ready.Status = "ready"
	shape, ok := reachShape(ready)
	return ok && shape != ReachShapeAddr
}

func TestClassifyWriteProperty(t *testing.T) {
	ctx := context.Background()
	worlds := map[bool]release.Store{}
	for _, on := range []bool{true, false} {
		_, worlds[on] = reachWorld(t, on, reachOverlays...)
	}
	r := rand.New(rand.NewPCG(20261108, 3))
	for i := range 2000 {
		c := genReachCase(r)
		s := worlds[c.optIn]
		if c.failKey != "" {
			s = &failingKeyStore{Store: s, failKey: c.failKey, err: errors.New("503 slow down")}
		}
		w := ClassifyWrite(ctx, s, c.routes, c.facts, "bab", "relay", c.envName, c.keys)
		if len(w.Carloku) != 0 {
			t.Fatalf("case %d: Carloku = %v, want always empty", i, w.Carloku)
		}
		if w.RecordsComplete != c.facts.RecordsComplete {
			t.Fatalf("case %d: RecordsComplete not carried", i)
		}
		local := map[string]bool{}
		for _, rt := range c.routes {
			local[rt.Host] = true
			at, _ := reachWhere(t, w, rt.Host) // fails on two lists
			ours := rt.App == "relay" && release.RouteAccount(rt) == "bab"
			reached := ours && reachReached(rt) && reachInScope(c, rt.Environment)
			switch {
			case !reached && at != "":
				t.Fatalf("case %d: %+v is not reached by this write, but is in %q", i, rt, at)
			case reached && at == "unseen":
				t.Fatalf("case %d: local route %s in Unseen", i, rt.Host)
			case reached && at == "" && !reachOracleShadowed(c.keys, c.envName, rt.Environment, rt.Host):
				t.Fatalf("case %d: reached, unshadowed %+v is in no list: %+v", i, rt, w)
			}
		}
		seenRec := map[string]bool{}
		for _, rec := range c.facts.Records {
			if local[rec.Host] || seenRec[rec.Host] {
				continue
			}
			seenRec[rec.Host] = true
			at, _ := reachWhere(t, w, rec.Host)
			reached := reachInScope(c, rec.Environment)
			switch {
			case at != "" && at != "unseen":
				t.Fatalf("case %d: record-only %s in %q", i, rec.Host, at)
			case !reached && at != "":
				t.Fatalf("case %d: record %+v not reached, but Unseen", i, rec)
			case reached && at == "" && !reachOracleShadowed(c.keys, c.envName, rec.Environment, rec.Host):
				t.Fatalf("case %d: reached, unshadowed record %+v dropped: %+v", i, rec, w)
			}
		}
		for _, h := range w.Unseen {
			if local[h] || !seenRec[h] {
				t.Fatalf("case %d: Unseen %s is local or no record's", i, h)
			}
		}
	}
}

// TestClassifySelfMatchesDelivery: bucket 1 holds iff delivery restarts the
// route. First as the predicate identity over generated routes whose layers
// all read and whose write shadows nothing; then by running the real Sync and
// SyncExec passes over one route per locally runnable shape, recording
// restarts.
func TestClassifySelfMatchesDelivery(t *testing.T) {
	ctx := context.Background()
	worlds := map[bool]release.Store{}
	for _, on := range []bool{true, false} {
		_, worlds[on] = reachWorld(t, on, reachOverlays...)
	}
	r := rand.New(rand.NewPCG(20261108, 7))
	for i := range 2000 {
		c := genReachCase(r)
		c.failKey, c.keys = "", nil
		w := ClassifyWrite(ctx, worlds[c.optIn], c.routes, c.facts, "bab", "relay", c.envName, c.keys)
		hostSet := routeHostSet(c.routes)
		blocked := map[string]bool{}
		for _, b := range BlockedStamps(c.routes, "bab", "relay", c.envName) {
			blocked[b.Host] = true
		}
		for _, rt := range c.routes {
			if rt.App != "relay" || release.RouteAccount(rt) != "bab" || !reachInScope(c, rt.Environment) || rt.Environment == "ghost" {
				continue
			}
			at, _ := reachWhere(t, w, rt.Host)
			fact := c.facts.Hosts[rt.Host]
			ready := rt
			ready.Status = "ready"
			if (execSyncable(ready) || execSidecarCandidate(ready) || execAddrCandidate(ready)) && configNameCollides(hostSet, rt.Host) {
				// SyncExec refuses it: nothing delivered, nothing restarted.
				// An addr route not opted in gets no file to refuse.
				if at != "unresolved" && !(at == "undelivered" && execAddrCandidate(rt)) && !(at == "" && reachShapeIsAddr(ready)) {
					t.Fatalf("case %d: colliding %s in %q, want unresolved", i, rt.Host, at)
				}
				continue
			}
			if rt.Status != "" && rt.Status != "ready" {
				// Delivered by no pass now; its shape's pass once ready.
				if want := reachReached(rt); want != (at == "starting") {
					t.Fatalf("case %d: not-ready %+v in %q, want starting = %v", i, rt, at, want)
				}
				continue
			}
			if execSidecarCandidate(rt) && !fact.Managed && fact.Asleep {
				// The one Starting that is not a Self overridden: an
				// unmanaged sidecar nobody restarts, asleep, which reads the
				// file when it is next started.
				if at != "starting" {
					t.Fatalf("case %d: asleep unmanaged sidecar %s in %q, want starting", i, rt.Host, at)
				}
				continue
			}
			got := at == "self" || at == "starting"
			want := (unitDelivered(rt) && !blocked[rt.Host]) || execSyncable(rt) || (execSidecarCandidate(rt) && fact.Managed)
			if got != want {
				t.Fatalf("case %d: %+v in %q; delivery restarts it = %v", i, rt, at, want)
			}
		}
	}

	// The passes themselves. Converge once, change SHARED, classify the
	// change, run the passes again and compare who they restarted.
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"SHARED": "one"}); err != nil {
		t.Fatal(err)
	}
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatal(err)
	}
	routes := []registry.Route{
		reachRoute("unit", "un.example.com", ""),
		reachRoute("socket", "so.example.com", ""),
		reachRoute("sidecar", "si.example.com", ""),
		reachRoute("addr", "ad.example.com", ""),
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	envDir := t.TempDir()
	var restarted []string
	record := func(h string) error { restarted = append(restarted, h); return nil }
	pass := func() {
		t.Helper()
		if err := Sync(ctx, reg, s, testKeys(t, pk, nil), envDir, record, nil); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if err := SyncExec(ctx, reg, s, testKeys(t, pk, nil), dd, record, "", nil); err != nil {
			t.Fatalf("SyncExec: %v", err)
		}
	}
	pass()
	restarted = nil
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"SHARED": "two"}); err != nil {
		t.Fatal(err)
	}
	w := ClassifyWrite(ctx, s, routes, ReachFacts{}, "bab", "relay", "", []string{"SHARED"})
	pass()
	var self, yours []string
	for _, h := range w.Self {
		self = append(self, h.Host)
	}
	for _, h := range w.Yours {
		yours = append(yours, h.Host)
	}
	slices.Sort(restarted)
	if !slices.Equal(self, restarted) {
		t.Fatalf("Self = %v, the passes restarted %v", self, restarted)
	}
	if want := []string{"ad.example.com", "si.example.com"}; !slices.Equal(yours, want) {
		t.Fatalf("Yours = %v, want %v (written, restarted by nobody here)", yours, want)
	}
}

func TestClassifySidecarByMode(t *testing.T) {
	const h = "bot.example.com"
	ctx, s := reachWorld(t, false)
	routes := []registry.Route{reachRoute("sidecar", h, "")}
	for _, tc := range []struct {
		name  string
		hosts map[string]HostFact
		want  string
	}{
		{"managed", map[string]HostFact{h: {Managed: true}}, "self"},
		{"unmanaged fact", map[string]HostFact{h: {}}, "yours"},
		{"no fact for the host", map[string]HostFact{"other.example.com": {Managed: true}}, "yours"},
		{"no reports at all", nil, "yours"},
	} {
		w := ClassifyWrite(ctx, s, routes, ReachFacts{Hosts: tc.hosts}, "bab", "relay", "", []string{"SHARED"})
		at, rh := reachWhere(t, w, h)
		if at != tc.want {
			t.Fatalf("%s: in %q, want %q", tc.name, at, tc.want)
		}
		if at == "yours" && rh.How != ReachHowSidecar {
			t.Fatalf("%s: How = %q, want %q", tc.name, rh.How, ReachHowSidecar)
		}
	}
}

func TestClassifyNoAbsenceClaims(t *testing.T) {
	ctx, s := reachWorld(t, true)
	recs := []ReachRecord{{Host: "b.example.com"}, {Host: "a.example.com"}}
	w := ClassifyWrite(ctx, s, nil, ReachFacts{Records: recs}, "bab", "relay", "", []string{"SHARED"})
	if !slices.Equal(w.Unseen, []string{"a.example.com", "b.example.com"}) {
		t.Fatalf("Unseen = %v, want both records, sorted", w.Unseen)
	}
	for _, complete := range []bool{true, false} {
		w = ClassifyWrite(ctx, s, nil, ReachFacts{RecordsComplete: complete}, "bab", "relay", "", []string{"SHARED"})
		if len(w.Self)+len(w.Carloku)+len(w.Yours)+len(w.Starting)+len(w.Unseen)+len(w.Blocked)+len(w.Unresolved)+len(w.Undelivered) != 0 {
			t.Fatalf("empty routes and records listed something: %+v", w)
		}
		if w.RecordsComplete != complete {
			t.Fatalf("RecordsComplete = %v, want %v", w.RecordsComplete, complete)
		}
	}
}

// TestClassifyNotReadyLeavesThePendingProjectionAlone: a not-ready route
// the notice never named stays out of it, Unresolved included.
func TestClassifyNotReadyLeavesThePendingProjectionAlone(t *testing.T) {
	ctx, s := reachWorld(t, true)
	var routes []registry.Route
	for i, shape := range []string{"unit", "stamped", "socket", "sidecar", "addr"} {
		for _, env := range []string{"", "ghost"} {
			rt := reachRoute(shape, fmt.Sprintf("n%d%s.example.com", i, env), env)
			rt.Status = "starting"
			routes = append(routes, rt)
		}
	}
	w := ClassifyWrite(ctx, s, routes, ReachFacts{}, "bab", "relay", "", []string{"SHARED"})
	if len(w.Starting) != 4 || len(w.Unresolved) != 4 {
		t.Fatalf("Starting = %v, Unresolved = %v, want four each (no addr)", w.Starting, w.Unresolved)
	}
	if p := w.Pending(); !p.Empty() {
		t.Fatalf("Pending = %+v, want empty", p)
	}
}

// legacyAwaitingRestart is AwaitingRestart exactly as it stood before the
// classifier (20d3367b^), kept here as the oracle the projection is
// compared against over generated inputs.
func legacyAwaitingRestart(ctx context.Context, s release.Store, routes []registry.Route, acct, app, envName string, keys []string) RestartPending {
	var out RestartPending
	// The door-side rails over the full box list; a blocked host is
	// reported only once the loop below has established that this write
	// reaches it (environment narrowing, and an owned environment's
	// standalone boundary; review round 1 P2-5).
	blocked := map[string]string{}
	for _, b := range BlockedStamps(routes, acct, app, envName) {
		blocked[b.Host] = b.Reason
	}
	// The instance layer, through the same loader the sweeps use, so this
	// notice and the pass that writes the files agree about what sits above
	// a bundle. One listing for the app, then a Get per route that has an
	// overlay; both live for one call, like the caches below.
	overlayFor := instanceOverlayLoader(ctx, s)
	// Both caches exist for the same reason SyncExec's do: a box with many
	// TCP-addr routes on one bundle must not cost more than one read for
	// it. Unlike SyncExec's, they live for one call.
	var (
		defM     *Manifest
		defFound bool
		defErr   error
		defDone  bool
	)
	loadDefault := func() (*Manifest, bool, error) {
		if !defDone {
			defM, defFound, defErr = getIfExists(ctx, s, acct, app)
			defDone = true
		}
		return defM, defFound, defErr
	}
	type envRes struct {
		m     *Manifest
		found bool
		err   error
	}
	envBundles := map[string]envRes{}
	loadEnv := func(env string) envRes {
		if e, done := envBundles[env]; done {
			return e
		}
		m, found, err := getIfExistsAt(ctx, s, EnvironmentKey(acct, app, env))
		e := envRes{m: m, found: found, err: err}
		envBundles[env] = e
		return e
	}
	for _, rt := range routes {
		stamped := stampedForDelivery(rt)
		if (!execAddrCandidate(rt) && !stamped) || rt.App != app || release.RouteAccount(rt) != acct {
			continue
		}
		// Which routes a write REACHES. A named bundle is read by the
		// routes bound to it and by nothing else. The default bundle is
		// read by every route of the app, bound or not, because a named
		// bundle is an overlay ON it (environments.go, LoadMerged) rather
		// than a replacement for it.
		if envName != "" && rt.Environment != envName {
			continue
		}
		eb := envRes{}
		def := loadDefault
		if rt.Environment != "" {
			eb = loadEnv(rt.Environment)
			// An OWNED environment is standalone (team-scoped credentials
			// §3): a default-bundle write reaches none of its routes, and
			// its opt-in never inherits the default bundle's. Decided
			// before the blocked notice, which is about routes the write
			// reaches; a bundle that cannot be read decides nothing here.
			if eb.err == nil && eb.found && eb.m.Owned() {
				if envName == "" {
					continue
				}
				def = standaloneDefault
			}
		}
		// Blocked is decided before bundle resolution (spec §3.4): a route
		// the root pass will refuse is reported as blocked, not as healthy
		// and not as unresolved.
		if reason, bad := blocked[rt.Host]; bad {
			out.Blocked = append(out.Blocked, BlockedHost{Host: rt.Host, Reason: reason})
			continue
		}
		if rt.Environment != "" {
			if eb.err != nil {
				out.Unresolved = append(out.Unresolved, rt.Host)
				continue
			}
			// A route bound to a bundle that does not exist resolves to an
			// ERROR, not to the app default: LoadMerged refuses it, and
			// SyncExec leaves the route's file exactly as it was. Nothing
			// was delivered, so "delivered" would be a lie — but neither
			// is this route fine, so it is not a skip either.
			if !eb.found {
				out.Unresolved = append(out.Unresolved, rt.Host)
				continue
			}
		}
		v, err := resolveExecDelivery(eb.m, eb.found, def)
		if err != nil {
			out.Unresolved = append(out.Unresolved, rt.Host)
			continue
		}
		// A stamped route is delivered and restarted by the root pass within
		// seconds of this write; it has nothing to be told about unless a
		// layer it is rendered from would not resolve. The bundles were
		// checked above; the instance overlay is checked here, because the
		// root pass loads it for a stamped route and refuses delivery when
		// it will not read (sync.go; review round 1 P2-6).
		if stamped {
			// The default bundle is required by delivery whatever the
			// exec-delivery opt-in says (round 2 P2-5: resolveExecDelivery
			// returns before reading it when the environment sets
			// exec_delivery explicitly); only an owned environment stands
			// alone without it.
			if def != nil && !(eb.found && eb.m != nil && eb.m.Owned()) {
				if _, _, defErr := loadDefault(); defErr != nil {
					out.Unresolved = append(out.Unresolved, rt.Host)
					continue
				}
			}
			if _, _, instErr := overlayFor(acct, app, rt.Host); instErr != nil {
				out.Unresolved = append(out.Unresolved, rt.Host)
			}
			continue
		}
		// Not opted in — including the Unknown case, which decides "off" —
		// means no pass delivers a file to this route: this write reached
		// nothing here. Say so (spec §3.4, codex R1-9: "this write", not
		// "no file" — an opted-out route may hold a file from before).
		if !v.On {
			out.Undelivered = append(out.Undelivered, rt.Host)
			continue
		}
		// The shadowing test, and the reason keys is a parameter: where every
		// touched key is shadowed, the merged manifest is byte-identical,
		// syncExecHost's bytes.Equal writes nothing, and naming the route
		// would send someone to restart a process for a value it was never
		// going to see. An empty keys disables this whole test (nothing to
		// shadow — see keys' own doc comment), so the instance layer is
		// consulted only when it could actually change the verdict: a route
		// whose overlay is unreadable must not be downgraded to Unresolved
		// over a call that was never going to ask it anything.
		if len(keys) > 0 {
			// Which layers sit ABOVE the bundle that was written, for this
			// route. A write cannot change what a route resolves to for a
			// key some higher layer states, and the third layer sits above
			// both of the other two.
			inst, _, instErr := overlayFor(acct, app, rt.Host)
			if instErr != nil {
				out.Unresolved = append(out.Unresolved, rt.Host)
				continue
			}
			var above []*Manifest
			if envName == "" && rt.Environment != "" {
				above = append(above, eb.m)
			}
			above = append(above, inst)
			if allShadowed(keys, above...) {
				continue
			}
		}
		out.Hosts = append(out.Hosts, RestartHost{Host: rt.Host, Unit: rt.Unit})
	}
	// Sorted so a caller's output — and any test pinning it — is stable
	// across passes, where registry order is not. Same discipline as
	// ExecConfigApps'.
	sort.Slice(out.Hosts, func(i, j int) bool { return out.Hosts[i].Host < out.Hosts[j].Host })
	sort.Slice(out.Blocked, func(i, j int) bool { return out.Blocked[i].Host < out.Blocked[j].Host })
	sort.Strings(out.Unresolved)
	sort.Strings(out.Undelivered)
	return out
}

// TestClassifyPendingMatchesTheLegacyNotice: over generated inputs,
// overlapping shapes and failing reads included, Pending is the old notice.
func TestClassifyPendingMatchesTheLegacyNotice(t *testing.T) {
	ctx := context.Background()
	worlds := map[bool]release.Store{}
	for _, on := range []bool{true, false} {
		_, worlds[on] = reachWorld(t, on, reachOverlays...)
	}
	r := rand.New(rand.NewPCG(20261108, 11))
	for i := range 2000 {
		c := genReachCase(r)
		s := worlds[c.optIn]
		if c.failKey != "" {
			s = &failingKeyStore{Store: s, failKey: c.failKey, err: errors.New("503 slow down")}
		}
		got := ClassifyWrite(ctx, s, c.routes, c.facts, "bab", "relay", c.envName, c.keys).Pending()
		want := legacyAwaitingRestart(ctx, s, c.routes, "bab", "relay", c.envName, c.keys)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d: Pending = %+v, the legacy notice = %+v\nroutes %+v", i, got, want, c.routes)
		}
	}
}

// TestClassifySidecarWithAnAddrKeepsTheLegacyNotice (Astra P2-3): a sidecar
// row carrying Addr or Addrs is a sidecar for delivery and an addr route
// for the notice, as it always was.
func TestClassifySidecarWithAnAddrKeepsTheLegacyNotice(t *testing.T) {
	for _, tc := range []struct {
		name    string
		optIn   bool
		env     string
		failKey string
		pending RestartPending
		want    string
	}{
		{name: "opted in", optIn: true, pending: RestartPending{Hosts: []RestartHost{{Host: "bot.example.com"}}}, want: "yours"},
		{name: "opted out", pending: RestartPending{Undelivered: []string{"bot.example.com"}}, want: "yours"},
		{name: "missing bound bundle", optIn: true, env: "ghost", pending: RestartPending{Unresolved: []string{"bot.example.com"}}, want: "unresolved"},
		{name: "default unreadable", optIn: true, failKey: Key("bab", "relay"), pending: RestartPending{Unresolved: []string{"bot.example.com"}}, want: "unresolved"},
	} {
		for _, field := range []string{"Addr", "Addrs"} {
			t.Run(tc.name+"/"+field, func(t *testing.T) {
				ctx, s := reachWorld(t, tc.optIn)
				if tc.failKey != "" {
					s = &failingKeyStore{Store: s, failKey: tc.failKey, err: errors.New("503 slow down")}
				}
				rt := reachRoute("sidecar", "bot.example.com", tc.env)
				if field == "Addr" {
					rt.Addr = "127.0.0.1:9003"
				} else {
					rt.Addrs = "127.0.0.1:9003"
				}
				w := ClassifyWrite(ctx, s, []registry.Route{rt}, ReachFacts{}, "bab", "relay", "", []string{"SHARED"})
				if got := w.Pending(); !reflect.DeepEqual(got, tc.pending) {
					t.Fatalf("Pending = %+v, want %+v", got, tc.pending)
				}
				if at, rh := reachWhere(t, w, rt.Host); at != tc.want || rh.Shape != ReachShapeSidecar {
					t.Fatalf("classified %q shape %q, want %q as a sidecar", at, rh.Shape, tc.want)
				}
			})
		}
	}
}

// TestClassifyOwnedEnvironmentNeedsTheDefaultRead (Astra P2-1): both passes
// read the default bundle before an owned one, so when it will not read the
// route is Unresolved, not Self; the passes restart nothing.
func TestClassifyOwnedEnvironmentNeedsTheDefaultRead(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"SHARED": "d"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "relay", "team", "alta", map[string]Var{"TEAM_ONLY": {Kind: "env", Value: "one"}}, nil); err != nil {
		t.Fatal(err)
	}
	routes := []registry.Route{reachRoute("unit", "un.example.com", "team"), reachRoute("socket", "so.example.com", "team"), reachRoute("stamped", "st.example.com", "team")}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	envDir := t.TempDir()
	var restarted []string
	record := func(h string) error { restarted = append(restarted, h); return nil }
	pass := func(st release.Store) {
		t.Helper()
		if err := Sync(ctx, reg, st, testKeys(t, pk, nil), envDir, record, nil); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if err := SyncExec(ctx, reg, st, testKeys(t, pk, nil), dd, record, "", nil); err != nil {
			t.Fatalf("SyncExec: %v", err)
		}
	}
	pass(s)
	restarted = nil
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "relay", "team", "alta", map[string]Var{"TEAM_ONLY": {Kind: "env", Value: "two"}}, nil); err != nil {
		t.Fatal(err)
	}
	blip := &failingKeyStore{Store: s, failKey: Key("bab", "relay"), err: errors.New("503 slow down")}
	w := ClassifyWrite(ctx, blip, routes, ReachFacts{}, "bab", "relay", "team", []string{"TEAM_ONLY"})
	for _, rt := range routes {
		if at, _ := reachWhere(t, w, rt.Host); at != "unresolved" {
			t.Fatalf("%s in %q, want unresolved: %+v", rt.Host, at, w)
		}
	}
	// The notice keeps its old answer: a stamped route on an owned
	// environment stands alone there.
	if p, want := w.Pending(), legacyAwaitingRestart(ctx, blip, routes, "bab", "relay", "team", []string{"TEAM_ONLY"}); !reflect.DeepEqual(p, want) {
		t.Fatalf("Pending = %+v, legacy = %+v", p, want)
	}
	pass(blip)
	if len(restarted) != 0 {
		t.Fatalf("the passes restarted %v with the default bundle unreadable", restarted)
	}
}

// TestClassifyConfigNameCollision (Astra P2-2): the registry fixture of
// TestSyncExecRefusesConfigNamespaceCollision, plus a managed sidecar in
// the same position. SyncExec refuses both, so both are Unresolved, and the
// pass neither bounces them nor reports their delivery.
func TestClassifyConfigNameCollision(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"X": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := SetEnv(ctx, s, "bab", "titogo", map[string]string{"Y": "2"}); err != nil {
		t.Fatal(err)
	}
	routes := []registry.Route{
		{Host: "x", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/x.sock"},
		{Host: "x.config", Kind: "instance", App: "titogo", Account: "bab", Status: "ready", Socket: "/run/carlos/xc.sock"},
		{Host: "y", Kind: "sidecar", App: "eleven", Account: "bab", Status: "ready"},
		{Host: "y.config", Kind: "instance", App: "titogo", Account: "bab", Status: "ready", Socket: "/run/carlos/yc.sock"},
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	w := ClassifyWrite(ctx, s, routes, ReachFacts{Hosts: map[string]HostFact{"y": {Managed: true}}}, "bab", "eleven", "", []string{"X"})
	for _, h := range []string{"x", "y"} {
		if at, _ := reachWhere(t, w, h); at != "unresolved" {
			t.Fatalf("%s in %q, want unresolved: %+v", h, at, w)
		}
	}
	if at, _ := reachWhere(t, w, "x.config"); at != "" {
		t.Fatalf("another app's host x.config is in %q", at)
	}
	var bounced, delivered []string
	cb := Callbacks{
		Restart:   func(h string) error { bounced = append(bounced, h); return nil },
		Managed:   func(rt registry.Route) bool { return rt.Host == "y" },
		Unmanaged: func(h string) error { bounced = append(bounced, h); return nil },
		Delivered: func(h, _ string) { delivered = append(delivered, h) },
	}
	if err := SyncExecWithCallbacks(ctx, reg, s, testKeys(t, pk, nil), dd, "", cb); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	for _, h := range []string{"x", "y"} {
		if slices.Contains(bounced, h) || slices.Contains(delivered, h) {
			t.Fatalf("bounced %v, delivered %v: %s was refused, not delivered", bounced, delivered, h)
		}
	}
	// The control: the same pass did deliver the routes nothing collides
	// with, so the absence above is the guard's and not a dead fixture.
	if !slices.Contains(delivered, "x.config") && !slices.Contains(bounced, "x.config") {
		t.Fatalf("x.config neither bounced nor delivered (bounced %v, delivered %v): the fixture proves nothing", bounced, delivered)
	}
}

func reachShapeIsAddr(rt registry.Route) bool {
	shape, ok := reachShape(rt)
	return ok && shape == ReachShapeAddr
}
