package edge

// Path routes across boxes (#186, spec §5.3): the one selection entry point.
// Each test builds a box from a registry (routes, path rows) and a home map
// (other boxes' edges files), then asks selectUpstream what a request gets.

import (
	"context"
	"fmt"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

const (
	selFront  = "hub.example.com"
	selTarget = "tenant.example.com"
	selAcct   = "bae"
	selOther  = "baf"
)

// selScene is one box under test: its registry, and the edges files of the
// other boxes its home map reads.
type selScene struct {
	t     *testing.T
	reg   *registry.Registry
	files map[string]map[string]string // box -> host -> entry JSON
	act   Activator
	e     *Edge
	homes *homeMap
}

func newSelScene(t *testing.T) *selScene {
	t.Helper()
	return &selScene{t: t, reg: openReg(t), files: map[string]map[string]string{}}
}

// instance writes a ready instance route of account/app on an address
// nothing listens on.
func (s *selScene) instance(host, account, app string, mods ...func(*registry.Route)) {
	s.t.Helper()
	rt := registry.Route{Host: host, Account: account, App: app, Kind: "instance", Status: "ready", Addr: "127.0.0.1:1"}
	for _, m := range mods {
		m(&rt)
	}
	if err := s.reg.Upsert(rt); err != nil {
		s.t.Fatalf("upsert %s: %v", host, err)
	}
}

// path writes one route_paths row of the claim account/app.
func (s *selScene) path(host, prefix, target, account, app string) {
	s.t.Helper()
	remotePathRow(s.t, s.reg, host, prefix, target, account, app)
}

// publish puts host's entry in box's edges file.
func (s *selScene) publish(box, host, entry string) {
	if s.files[box] == nil {
		s.files[box] = map[string]string{}
	}
	s.files[box][host] = entry
}

// build makes the Edge and arms its home map over the published files.
func (s *selScene) build() *Edge {
	s.t.Helper()
	e, err := New(s.reg, s.act)
	if err != nil {
		s.t.Fatalf("New: %v", err)
	}
	s.t.Cleanup(e.probers.Stop)
	m := newHomeMap(meshTestStore(s.t), "annie")
	for box, hosts := range s.files {
		eip := map[string]string{"betty": "2.2.2.2", "cindy": "3.3.3.3"}[box]
		putPathFile(s.t, m, box, eip, hosts)
	}
	refreshHomeMap(s.t, m)
	e.homes.Store(m)
	s.e, s.homes = e, m
	return e
}

// sel is selectUpstream for GET host+urlPath, with ctx applied.
func (s *selScene) sel(host, urlPath string, ctx ...func(context.Context) context.Context) requestSelection {
	s.t.Helper()
	r := httptest.NewRequest("GET", "http://"+host+"/", nil)
	c := r.Context()
	for _, f := range ctx {
		c = f(c)
	}
	return s.e.selectUpstream(r.WithContext(c), host, urlPath)
}

// replaceHosts publishes a copy of the current table with edit applied to
// its hosts: a fixture no Reload can produce.
func (s *selScene) replaceHosts(edit func(map[string]upstream)) {
	t := s.e.table()
	hosts := maps.Clone(t.hosts)
	edit(hosts)
	s.e.upstreams.Store(&routeTable{hosts: hosts, remote: t.remote})
}

func homeRow(account, app string, front, target bool) string {
	return fmt.Sprintf(`{"role":"home","account":%q,"app":%q,"stamp":7,"incarnation":3,"route_account":%q,"route_app":%q,"path_front":%t,"path_target":%t}`,
		account, app, account, app, front, target)
}

func frontRow(account, app string) string  { return homeRow(account, app, true, false) }
func targetRow(account, app string) string { return homeRow(account, app, false, true) }

func asDoor(c context.Context) context.Context {
	return context.WithValue(c, doorCallerKey{}, doorCaller{Account: selAcct, App: "hub"})
}
func asHop(c context.Context) context.Context { return withHopVerified(c) }
func asDoorHop(c context.Context) context.Context {
	return context.WithValue(withHopVerified(c), hopDoorKey{}, true)
}

// wantLocal: the target's own entry, served here.
func wantLocal(t *testing.T, got requestSelection, routeHost, prefix, target string) {
	t.Helper()
	if !got.OK || !got.LocalTarget || got.Remote != nil || got.Up.route.Host != routeHost || got.Prefix != prefix || got.Target != target {
		t.Fatalf("selection = %s, want the local target %s (prefix %q -> %s)", describeSel(got), routeHost, prefix, target)
	}
}

// wantFront: the front's own entry, as today.
func wantFront(t *testing.T, got requestSelection, routeHost string) {
	t.Helper()
	if !got.OK || got.LocalTarget || got.Remote != nil || got.Up.route.Host != routeHost || got.Up.front != nil {
		t.Fatalf("selection = %s, want the front's entry %s", describeSel(got), routeHost)
	}
}

// wantNone: nothing here (today's backhaul to the host's home).
func wantNone(t *testing.T, got requestSelection) {
	t.Helper()
	if got.OK || got.LocalTarget || got.Remote != nil {
		t.Fatalf("selection = %s, want none", describeSel(got))
	}
}

// wantRemote: the target route on another box.
func wantRemote(t *testing.T, got requestSelection, target, box string) {
	t.Helper()
	if got.Remote == nil || got.OK || got.LocalTarget || got.Remote.Target != target || got.Remote.Route.Box != box || got.Target != target {
		t.Fatalf("selection = %s, want remote %s on %s", describeSel(got), target, box)
	}
}

func describeSel(s requestSelection) string {
	remote := "nil"
	if s.Remote != nil {
		remote = s.Remote.Target + "@" + s.Remote.Route.Box
	}
	return fmt.Sprintf("{OK:%v up:%q local:%v remote:%s prefix:%q target:%q front:%+v}",
		s.OK, s.Up.route.Host, s.LocalTarget, remote, s.Prefix, s.Target, s.Up.front)
}

// ---- case 1: same box ------------------------------------------------------

func TestSelectCase1LocalTarget(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.instance(selTarget, selAcct, "tenant")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.build()
	got := s.sel(selFront, "/acme/x")
	wantLocal(t, got, selTarget, "acme", selTarget)
	if got.Up.front != nil {
		t.Errorf("a same-box target carries a front mark: %+v", got.Up.front)
	}
	// A front route: its target's HA identity (spec §5.7).
	if got.FrontAccount != selAcct || got.haRouteName(selFront) != selTarget {
		t.Errorf("front account %q, HA name %q; want %q, %q", got.FrontAccount, got.haRouteName(selFront), selAcct, selTarget)
	}
	got = s.sel(selFront, "/other")
	wantFront(t, got, selFront)
	if got.Prefix != "" || got.Target != "" {
		t.Errorf("a miss reports prefix %q target %q", got.Prefix, got.Target)
	}
}

// Same-box keeps every route kind: a service target is served, though it is
// not a cross-box target route.
func TestSelectCase1ServiceTarget(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.instance(selTarget, selAcct, "tenant", func(r *registry.Route) { r.Kind = "service" })
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.build()
	wantLocal(t, s.sel(selFront, "/acme"), selTarget, "acme", selTarget)
}

// Plan R2 P1-2: a same-account platform-minted target keeps working.
// Task 9 fix round 1: a platform-alias target IS its instance, so the
// selected entry is the instance's own (never the alias's), Target keeps the
// matched name, and LocalTarget says a target was selected.
func TestSelectCase1PlatformAliasTarget(t *testing.T) {
	s := newSelScene(t)
	const inst, alias = "a.bae.oncarlos.com", "shop.bae.oncarlos.com"
	s.instance(selFront, selAcct, "hub")
	s.instance(inst, selAcct, "shop", func(r *registry.Route) { r.Addr, r.Socket = "", "/s/a.sock" })
	s.instance(alias, selAcct, "shop", func(r *registry.Route) { r.Addr, r.Socket, r.Platform = "", "/s/a.sock", true })
	s.path(selFront, "shop", alias, selAcct, "hub")
	e := s.build()
	if up := e.current()[alias]; !up.platformAlias {
		t.Fatalf("fixture: %s is not a platform alias entry: %+v", alias, up)
	}
	got := s.sel(selFront, "/shop/x")
	wantLocal(t, got, inst, "shop", alias)
	if got.Up.alias || got.Up.platformAlias {
		t.Error("the selected entry is the platform alias's, not its instance's own")
	}
}

// R3 P2-4: the reserved demo apex is never resolved through a parent
// catch-all, by the local map or the remote map.
func TestSelectDemoApexNotViaCatchAll(t *testing.T) {
	t.Setenv("CARLOS_DEMO_DOMAIN", "demos.example.com")
	s := newSelScene(t)
	s.instance("*.example.com", selAcct, "hub")
	s.instance(selTarget, selAcct, "tenant")
	s.path("demos.example.com", "acme", selTarget, selAcct, "hub")
	s.publish("betty", "demos.example.com", frontRow(selAcct, "hub"))
	s.build()
	wantNone(t, s.sel("demos.example.com", "/"))
	wantNone(t, s.sel("demos.example.com", "/acme"))
	wantFront(t, s.sel("shop.example.com", "/"), "*.example.com")
}

// An attached alias is never a path target, whoever's route it names.
func TestSelectCase1AttachedAliasRefused(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.instance("b.example.com", selOther, "shop")
	s.instance("c.example.com", selAcct, "blog")
	upsertAlias(t, s.reg, "balias.example.com", "b.example.com")
	upsertAlias(t, s.reg, "calias.example.com", "c.example.com")
	s.path(selFront, "b", "balias.example.com", selAcct, "hub")
	s.path(selFront, "c", "calias.example.com", selAcct, "hub")
	s.build()
	for _, p := range []string{"/b/x", "/c/x"} {
		got := s.sel(selFront, p)
		wantFront(t, got, selFront)
		if got.Prefix == "" || got.Target == "" {
			t.Errorf("%s: a matched prefix is not reported: %s", p, describeSel(got))
		}
	}
}

func TestSelectCase1OtherAccountRefused(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.instance(selTarget, selOther, "tenant")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.build()
	got := s.sel(selFront, "/acme")
	wantFront(t, got, selFront)
	if got.Prefix != "acme" || got.Target != selTarget {
		t.Errorf("prefix %q target %q, want acme -> %s", got.Prefix, got.Target, selTarget)
	}
}

// A regional name of another account, as a same-box target: refused (the
// regional entry carries its bound route's row, in that account).
func TestSelectCase1RegionalOtherAccountRefused(t *testing.T) {
	s := newSelScene(t)
	const regional, bound = "shop.example.org", "shop-ie.example.net"
	s.instance(selFront, selAcct, "hub")
	s.instance(bound, selOther, "shop", func(r *registry.Route) { r.Addr, r.Socket, r.Provisioned = "", "/s/r.sock", true })
	if err := s.reg.ReplaceRegionalSet(regional, []registry.RegionalDomain{{Host: regional, Target: bound, Account: selOther, App: "shop"}}); err != nil {
		t.Fatal(err)
	}
	s.path(selFront, "reg", regional, selAcct, "hub")
	e := s.build()
	if up := e.current()[regional]; up.regional != regionalServe || up.route.Host != bound {
		t.Fatalf("fixture: %s is not a regional serve entry: %+v", regional, up)
	}
	wantFront(t, s.sel(selFront, "/reg"), selFront)
}

// ---- case 2: the front here, the target elsewhere --------------------------

func TestSelectCase2RemoteTarget(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.publish("betty", selTarget, targetRow(selAcct, "tenant"))
	s.build()
	got := s.sel(selFront, "/acme/api")
	wantRemote(t, got, selTarget, "betty")
	if got.Prefix != "acme" || got.Remote.Route.Dial != "2.2.2.2" || got.Remote.Route.Account != selAcct || got.Up.route.Host != "" {
		t.Errorf("selection = %s, route %+v", describeSel(got), got.Remote.Route)
	}
	wantFront(t, s.sel(selFront, "/"), selFront)
}

func TestSelectCase2TargetOtherAccount(t *testing.T) {
	logs := captureLog(t)
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.publish("betty", selTarget, targetRow(selOther, "tenant"))
	s.build()
	wantFront(t, s.sel(selFront, "/acme"), selFront)
	if out := logs.String(); !strings.Contains(out, selFront) || !strings.Contains(out, selOther) {
		t.Errorf("no log names the host and the target's account; log:\n%s", out)
	}
}

// Review Focus 4: a target route that exists but is not ready on its box
// (published without path_target), or not published at all: today's
// fall-through to the host's own route, not a 502.
func TestSelectCase2TargetNotReady(t *testing.T) {
	logs := captureLog(t)
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.path(selFront, "gone", "gone.example.com", selAcct, "hub")
	s.publish("betty", selTarget, homeRow(selAcct, "tenant", false, false))
	s.build()
	wantFront(t, s.sel(selFront, "/acme"), selFront)
	wantFront(t, s.sel(selFront, "/gone"), selFront)
	if out := logs.String(); !strings.Contains(out, selTarget) {
		t.Errorf("no log names the ineligible target; log:\n%s", out)
	}
}

// A front that is not PathFront (a forward row, a service) never selects
// across boxes, whatever its map says.
func TestSelectCase2ForwardFrontNeverRemote(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.instance("svc.example.com", selAcct, "svc", func(r *registry.Route) { r.Kind = "service" })
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.path("svc.example.com", "acme", selTarget, selAcct, "svc")
	s.publish("betty", selTarget, targetRow(selAcct, "tenant"))
	s.build()
	wantFront(t, s.sel("svc.example.com", "/acme"), "svc.example.com")
	// A forward row's entry may carry a path map (attachPaths, #1722), but
	// it never selects a target on another box: PathFront is false for it.
	s.replaceHosts(func(m map[string]upstream) {
		up := m[selFront]
		up.route.Kind = registry.KindForward
		m[selFront] = up
	})
	wantFront(t, s.sel(selFront, "/acme"), selFront)
}

// ---- case 3: the front elsewhere -------------------------------------------

func TestSelectCase3LocalTarget(t *testing.T) {
	s := newSelScene(t)
	s.instance(selTarget, selAcct, "tenant")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.publish("betty", selFront, frontRow(selAcct, "hub"))
	s.build()
	got := s.sel(selFront, "/acme/api/version")
	wantLocal(t, got, selTarget, "acme", selTarget)
	want := frontMark{Host: selFront, Account: selAcct, App: "hub", Stamp: 7, Incarnation: 3}
	if got.Up.front == nil || *got.Up.front != want {
		t.Errorf("front mark = %+v, want %+v", got.Up.front, want)
	}
	if got.FrontAccount != selAcct || got.haRouteName(selFront) != selTarget {
		t.Errorf("front account %q, HA name %q; want %q, %q", got.FrontAccount, got.haRouteName(selFront), selAcct, selTarget)
	}
}

func TestSelectCase3LocalTargetOtherAccount(t *testing.T) {
	logs := captureLog(t)
	s := newSelScene(t)
	s.instance(selTarget, selOther, "tenant")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.publish("betty", selFront, frontRow(selAcct, "hub"))
	s.build()
	wantNone(t, s.sel(selFront, "/acme"))
	if out := logs.String(); !strings.Contains(out, selFront) || !strings.Contains(out, selTarget) {
		t.Errorf("no log names the host and the refused target; log:\n%s", out)
	}
}

func TestSelectCase3RemoteTargetOtherAccount(t *testing.T) {
	s := newSelScene(t)
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.path(selFront, "ok", "ok.example.com", selAcct, "hub")
	s.publish("betty", selFront, frontRow(selAcct, "hub"))
	s.publish("cindy", selTarget, targetRow(selOther, "tenant"))
	s.publish("cindy", "ok.example.com", targetRow(selAcct, "tenant"))
	s.build()
	wantNone(t, s.sel(selFront, "/acme"))
	wantRemote(t, s.sel(selFront, "/ok"), "ok.example.com", "cindy")
}

// Cross-box targets are PathTarget routes only: a service this box serves is
// not one.
func TestSelectCase3LocalServiceTargetRefused(t *testing.T) {
	s := newSelScene(t)
	s.instance(selTarget, selAcct, "tenant", func(r *registry.Route) { r.Kind = "service" })
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.publish("betty", selFront, frontRow(selAcct, "hub"))
	s.build()
	wantNone(t, s.sel(selFront, "/acme"))
}

// The front check against the home map: the published row must be a front
// route of the remote map's own account and app.
func TestSelectCase3FrontOwnerMismatch(t *testing.T) {
	logs := captureLog(t)
	s := newSelScene(t)
	s.instance(selTarget, selAcct, "tenant")
	for _, f := range []string{"app.example.com", "acct.example.com", "nofront.example.com"} {
		s.path(f, "acme", selTarget, selAcct, "hub")
	}
	s.publish("betty", "app.example.com", frontRow(selAcct, "other"))
	s.publish("betty", "acct.example.com", frontRow(selOther, "hub"))
	s.publish("betty", "nofront.example.com", homeRow(selAcct, "hub", false, true))
	s.build()
	for _, f := range []string{"app.example.com", "acct.example.com", "nofront.example.com", "unpublished.example.com"} {
		wantNone(t, s.sel(f, "/acme"))
	}
	if out := logs.String(); !strings.Contains(out, "app.example.com") {
		t.Errorf("no log names the refused front; log:\n%s", out)
	}
}

func TestSelectCase3PrefixMiss(t *testing.T) {
	s := newSelScene(t)
	s.instance(selTarget, selAcct, "tenant")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.publish("betty", selFront, frontRow(selAcct, "hub"))
	s.build()
	for _, p := range []string{"/zzz", "/", ""} {
		got := s.sel(selFront, p)
		wantNone(t, got)
		if got.Prefix != "" || got.Target != "" {
			t.Errorf("%q: a miss reports prefix %q target %q", p, got.Prefix, got.Target)
		}
	}
}

// A home map that has not completed a hosts read gives no cross-box answer.
func TestSelectCase3HomeMapNotRead(t *testing.T) {
	s := newSelScene(t)
	s.instance(selTarget, selAcct, "tenant")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.publish("betty", selFront, frontRow(selAcct, "hub"))
	s.build()
	wantLocal(t, s.sel(selFront, "/acme"), selTarget, "acme", selTarget)
	s.homes.mu.Lock()
	unread := *s.homes.snap
	unread.read = false
	s.homes.snap = &unread
	s.homes.mu.Unlock()
	wantNone(t, s.sel(selFront, "/acme"))
}

// Review Focus 5: on a host this box does not serve, both spellings select
// as the home box does (cleaned first, then raw; cleaned wins).
func TestSelectBothSpellings(t *testing.T) {
	const t1, t2 = "t1.example.com", "t2.example.com"
	scene := func(frontHere bool) *selScene {
		s := newSelScene(t)
		if frontHere {
			s.instance(selFront, selAcct, "hub")
		} else {
			s.publish("betty", selFront, frontRow(selAcct, "hub"))
		}
		s.instance(t1, selAcct, "t1")
		s.instance(t2, selAcct, "t2")
		s.path(selFront, "paulca", t1, selAcct, "hub")
		s.path(selFront, "bob", t2, selAcct, "hub")
		s.build()
		return s
	}
	home, ingress := scene(true), scene(false)
	for _, c := range []struct{ path, want string }{
		{"/paulca/../bob", t2},   // both name a prefix: the cleaned one wins
		{"/paulca/../carol", t1}, // only the raw form names one
		{"//paulca/x", t1},       // only the cleaned form names one
		{"/bob", t2},
	} {
		h, i := home.sel(selFront, c.path), ingress.sel(selFront, c.path)
		wantLocal(t, h, c.want, h.Prefix, c.want)
		wantLocal(t, i, c.want, h.Prefix, c.want)
		if i.Up.front == nil {
			t.Errorf("%s: the ingress box's case 3 answer has no front mark", c.path)
		}
	}
}

// ---- fronts that never select across ---------------------------------------

// A catch-all is never a front route: its prefix map stays same-box, so a
// name it answers with no remote map of its own keeps the catch-all's entry
// (no log keyed on the requested name). A name with its own remote map is a
// front this box does not serve exactly (spec §5.3, Task 8 review O-I1):
// case 3 runs for it ahead of the catch-all, and a prefix miss keeps the
// catch-all's answer.
func TestSelectWildcardFrontNeverAcross(t *testing.T) {
	logs := captureLog(t)
	s := newSelScene(t)
	s.instance("*.example.com", selAcct, "hub")
	s.instance("t2.example.com", selAcct, "t2")
	s.path("*.example.com", "acme", selTarget, selAcct, "hub")
	s.path("shop.example.com", "acme", "t2.example.com", selAcct, "hub")
	s.publish("betty", selTarget, targetRow(selAcct, "tenant"))
	s.publish("betty", "shop.example.com", frontRow(selAcct, "hub"))
	s.build()
	if s.e.current()["*.example.com"].paths["acme"] != selTarget {
		t.Fatal("fixture: the catch-all has no prefix map")
	}
	wantFront(t, s.sel("cafe.example.com", "/acme"), "*.example.com")
	if strings.Contains(logs.String(), "cafe.example.com") {
		t.Errorf("a log is keyed on the requested name, not the catch-all; log:\n%s", logs.String())
	}
	got := s.sel("shop.example.com", "/acme")
	wantLocal(t, got, "t2.example.com", "acme", "t2.example.com")
	if got.Up.front == nil || got.Up.front.Host != "shop.example.com" {
		t.Fatalf("the shadowed front's case 3 answer has no front mark: %s", describeSel(got))
	}
	wantFront(t, s.sel("shop.example.com", "/other"), "*.example.com")
	// On a verified hop a remote answer for a shadowed front is refused, not
	// the catch-all's entry.
	s.path("shop.example.com", "far", selTarget, selAcct, "hub")
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	wantRemote(t, s.sel("shop.example.com", "/far"), selTarget, "betty")
	wantNone(t, s.sel("shop.example.com", "/far", asHop))
	// A door call and a door hop never take the remote map.
	wantFront(t, s.sel("shop.example.com", "/acme", asDoor), "*.example.com")
	wantFront(t, s.sel("shop.example.com", "/acme", asDoorHop), "*.example.com")
}

func TestSelectAliasFrontNeverAcross(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	upsertAlias(t, s.reg, "www.hub.example.com", selFront)
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.publish("betty", selTarget, targetRow(selAcct, "tenant"))
	s.build()
	wantRemote(t, s.sel(selFront, "/acme"), selTarget, "betty")
	got := s.sel("www.hub.example.com", "/acme")
	wantFront(t, got, selFront)
	if !got.Up.alias {
		t.Error("the alias's own entry was not answered")
	}
	// An alias's prefix selecting a same-box target is not a front route's:
	// HA is judged under the request's own name (review R1 P1-2).
	s.instance("near.example.com", selAcct, "near")
	s.path(selFront, "near", "near.example.com", selAcct, "hub")
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	got = s.sel("www.hub.example.com", "/near")
	wantLocal(t, got, "near.example.com", "near", "near.example.com")
	if got.FrontAccount != "" || got.haRouteName("www.hub.example.com") != "www.hub.example.com" {
		t.Errorf("an alias front: front account %q, HA name %q; want none and the alias", got.FrontAccount, got.haRouteName("www.hub.example.com"))
	}
}

// A forward route is never a target: published (its marks are false) or
// local.
func TestSelectForwardTargetNeverSelected(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.instance("t3.example.com", selAcct, "t3")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.path("away.example.com", "fwd", "t3.example.com", selAcct, "away")
	s.publish("betty", selTarget, homeRow(selAcct, "tenant", false, false))
	s.publish("betty", "away.example.com", frontRow(selAcct, "away"))
	s.build()
	wantFront(t, s.sel(selFront, "/acme"), selFront)
	wantLocal(t, s.sel("away.example.com", "/fwd"), "t3.example.com", "fwd", "t3.example.com")
	s.replaceHosts(func(m map[string]upstream) {
		up := m["t3.example.com"]
		up.route.Kind = registry.KindForward
		m["t3.example.com"] = up
	})
	wantNone(t, s.sel("away.example.com", "/fwd"))
}

// ---- door calls, hops ------------------------------------------------------

// acrossScene: front1 here with a remote target (case 2), front2 elsewhere
// with a local target (case 3) and a remote one.
func acrossScene(t *testing.T) *selScene {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.instance(selTarget, selAcct, "tenant")
	s.path(selFront, "acme", "far.example.com", selAcct, "hub")
	s.path("away.example.com", "acme", selTarget, selAcct, "hub")
	s.path("away.example.com", "far", "far.example.com", selAcct, "hub")
	s.publish("betty", "far.example.com", targetRow(selAcct, "tenant"))
	s.publish("betty", "away.example.com", frontRow(selAcct, "hub"))
	s.build()
	return s
}

func TestSelectDoorNeverAcross(t *testing.T) {
	s := acrossScene(t)
	wantRemote(t, s.sel(selFront, "/acme"), "far.example.com", "betty")
	wantLocal(t, s.sel("away.example.com", "/acme"), selTarget, "acme", selTarget)
	wantRemote(t, s.sel("away.example.com", "/far"), "far.example.com", "betty")

	wantFront(t, s.sel(selFront, "/acme", asDoor), selFront)
	wantNone(t, s.sel("away.example.com", "/acme", asDoor))
	wantNone(t, s.sel("away.example.com", "/far", asDoor))
}

func TestSelectDoorHopIgnoresRemoteMap(t *testing.T) {
	s := acrossScene(t)
	wantLocal(t, s.sel("away.example.com", "/acme", asHop), selTarget, "acme", selTarget)
	wantNone(t, s.sel("away.example.com", "/acme", asDoorHop))
	wantNone(t, s.sel("away.example.com", "/far", asDoorHop))
}

// HA changes neither predicate: an HA target is a target route here and
// across.
func TestSelectHATarget(t *testing.T) {
	s := newSelScene(t)
	s.instance(selTarget, selAcct, "tenant", func(r *registry.Route) { r.HA = true })
	s.path("away.example.com", "acme", selTarget, selAcct, "hub")
	s.path("away.example.com", "far", "far.example.com", selAcct, "hub")
	s.publish("betty", "away.example.com", frontRow(selAcct, "hub"))
	s.publish("cindy", "far.example.com", targetRow(selAcct, "tenant"))
	e := s.build()
	if up, ok := e.current()[selTarget]; !ok || !up.route.HA {
		t.Fatalf("fixture: the HA target is not served here: %+v", up)
	}
	wantLocal(t, s.sel("away.example.com", "/acme"), selTarget, "acme", selTarget)
	wantRemote(t, s.sel("away.example.com", "/far"), "far.example.com", "cindy")
}

// Spec §5.4: on a verified hop a remote answer never stands. The front
// served here answers its own entry.
func TestSelectArrivedHopRemoteServesFront(t *testing.T) {
	s := acrossScene(t)
	got := s.sel(selFront, "/acme", asHop)
	wantFront(t, got, selFront)
	if got.Prefix != "acme" {
		t.Errorf("prefix %q, want acme", got.Prefix)
	}
}

// ...and a front not served here answers nothing (the caller's stale-hop
// refusal).
func TestSelectArrivedHopRemoteNotServed(t *testing.T) {
	s := acrossScene(t)
	wantNone(t, s.sel("away.example.com", "/far", asHop))
}

// A pinned request reads only its pinned entry: no prefix, local or remote,
// selects anything else.
func TestSelectPinnedIgnoresPathMaps(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub", func(r *registry.Route) { r.Addr, r.Socket = "", "/s/hub.sock" })
	s.instance(selTarget, selAcct, "tenant")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.path(selFront, "far", "far.example.com", selAcct, "hub")
	s.publish("betty", "far.example.com", targetRow(selAcct, "tenant"))
	s.build()
	wantLocal(t, s.sel(selFront, "/acme"), selTarget, "acme", selTarget)
	wantRemote(t, s.sel(selFront, "/far"), "far.example.com", "betty")
	pin := func(c context.Context) context.Context {
		return withLinkPin(c, LinkedTarget{Host: selFront, Account: selAcct, App: "hub", PublicHost: "hub.pub.example"})
	}
	for _, p := range []string{"/acme", "/far", "/"} {
		got := s.sel(selFront, p, pin)
		if !got.OK || got.Up.route.Host != selFront || got.Prefix != "" || got.Target != "" || got.Remote != nil || got.LocalTarget {
			t.Errorf("pinned %s: %s, want the pinned entry alone", p, describeSel(got))
		}
	}
}

// ---- the matcher and the compatibility wrapper -----------------------------

// pathMatch reports what it matched, and lookupUpstreamPath answers its
// up/ok.
//
// lookupUpstreamPath is pathMatch's up/ok over the current map: this box's
// local answer for a host and path, for tests. No production code calls it;
// a request selects through selectUpstream, and an upgrade's re-check
// through upgradeSelection.
func (e *Edge) lookupUpstreamPath(host, urlPath string) (upstream, bool) {
	up, ok, _, _, _, _ := e.pathMatch(e.current(), host, urlPath)
	return up, ok
}

func TestPathMatchReportsTheMatch(t *testing.T) {
	s := newSelScene(t)
	s.instance(selFront, selAcct, "hub")
	s.instance(selTarget, selAcct, "tenant")
	s.instance("other.example.com", selOther, "x")
	s.path(selFront, "acme", selTarget, selAcct, "hub")
	s.path(selFront, "far", "far.example.com", selAcct, "hub")
	s.path(selFront, "x", "other.example.com", selAcct, "hub")
	e := s.build()
	for _, c := range []struct {
		path, upHost, prefix, target string
		local                        bool
	}{
		{"/acme/1", selTarget, "acme", selTarget, true},
		{"/far", selFront, "far", "far.example.com", false},
		{"/x", selFront, "x", "other.example.com", false},
		{"/none", selFront, "", "", false},
	} {
		up, ok, prefix, target, local, front := e.pathMatch(e.current(), selFront, c.path)
		if !ok || up.route.Host != c.upHost || prefix != c.prefix || target != c.target || local != c.local || front.route.Host != selFront {
			t.Errorf("pathMatch(%s) = %q %v %q %q %v, want %q %q %q %v", c.path, up.route.Host, ok, prefix, target, local, c.upHost, c.prefix, c.target, c.local)
		}
		lu, lok := e.lookupUpstreamPath(selFront, c.path)
		if lok != ok || lu.route.Host != up.route.Host {
			t.Errorf("lookupUpstreamPath(%s) = %q %v, want pathMatch's %q %v", c.path, lu.route.Host, lok, up.route.Host, ok)
		}
	}
	for _, c := range []struct{ path, prefix string }{
		{"/a/b", "a"},
		{"//a/x", "a"},   // cleaned form only
		{"/a/../z", "a"}, // raw form only
		{"/a/../b", "b"}, // both: the cleaned one wins
		{"/", ""},
		{"/z", ""},
	} {
		prefix, target, ok := matchPrefix(map[string]string{"a": "ta", "b": "tb"}, c.path)
		if c.prefix == "" {
			if ok {
				t.Errorf("matchPrefix(%q) = %q, want a miss", c.path, prefix)
			}
			continue
		}
		if !ok || prefix != c.prefix || target != "t"+c.prefix {
			t.Errorf("matchPrefix(%q) = %q %q %v, want %q", c.path, prefix, target, ok, c.prefix)
		}
	}
}
