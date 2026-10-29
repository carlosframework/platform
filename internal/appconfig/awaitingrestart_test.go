package appconfig

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// addrRoute is the shape this whole feature is about: an instance carlos
// proxies to over TCP and neither spawns nor owns — the one SyncExec writes
// a file for and deliberately never bounces.
func addrRoute(host, app, acct, env string) registry.Route {
	return registry.Route{
		Host: host, Kind: "instance", App: app, Account: acct,
		Status: "ready", Addr: "127.0.0.1:8080", Environment: env,
	}
}

// TestAwaitingRestartNamesOptedInAddrRoute is the base case, and the one
// the notice exists for: config written, file delivered, process none the
// wiser.
func TestAwaitingRestartNamesOptedInAddrRoute(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "")}
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", []string{"CLIENT_ID"})
	if len(got.Hosts) != 1 || got.Hosts[0].Host != "connect.example.com" {
		t.Fatalf("Hosts = %+v, want just connect.example.com", got.Hosts)
	}
	if got.Hosts[0].Unit != "" {
		t.Fatalf("Unit = %q, want empty for a route carlos cannot restart", got.Hosts[0].Unit)
	}
	if len(got.Unresolved) != 0 {
		t.Fatalf("Unresolved = %v, want none", got.Unresolved)
	}
}

// TestAwaitingRestartSkipsUnoptedAndSocketRoutes pins the two shapes that
// must never appear in the notice, for opposite reasons: an un-opted addr
// route never gets a file at all, and a socket route gets one AND gets
// bounced, so telling someone to restart it by hand would be noise.
func TestAwaitingRestartSkipsUnoptedAndSocketRoutes(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	socket := registry.Route{
		Host: "sock.example.com", Kind: "instance", App: "relay", Account: "bab",
		Status: "ready", Socket: "/run/carlos/sock.sock",
	}
	unit := registry.Route{
		Host: "unit.example.com", Kind: "instance", App: "relay", Account: "bab",
		Status: "ready", Addr: "127.0.0.1:9090", Backing: registry.BackingUnit,
	}
	got := AwaitingRestart(ctx, s, []registry.Route{socket, unit}, "bab", "relay", "", []string{"K"})
	if !got.Empty() {
		t.Fatalf("got %+v, want nothing: a socket route is bounced and a unit route is the root pass's", got)
	}

	// The same addr route, with the app never opted in: no file was ever
	// written for it, so there is nothing to restart over — but the write
	// still reached nothing here, which Undelivered now says.
	ctx2, s2, _, _, _, _ := execKit(t)
	got = AwaitingRestart(ctx2, s2, []registry.Route{addrRoute("connect.example.com", "relay", "bab", "")},
		"bab", "relay", "", []string{"K"})
	if len(got.Hosts) != 0 || len(got.Undelivered) != 1 || got.Undelivered[0] != "connect.example.com" {
		t.Fatalf("got %+v, want no Hosts and connect.example.com in Undelivered for an app that never opted in", got)
	}
}

// TestAwaitingRestartLeavesStampedRoutesToTheRootPass: a stamped route is
// the root pass's (spec §3.1); it is delivered and restarted there, so it
// is never a host the notice tells someone to restart by hand.
func TestAwaitingRestartLeavesStampedRoutesToTheRootPass(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	rt := addrRoute("console.example.com", "relay", "bab", "")
	rt.Unit = "console.service"
	got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "relay", "", nil)
	if len(got.Hosts) != 0 {
		t.Fatalf("Hosts = %+v, want none for a stamped route", got.Hosts)
	}
}

// TestAwaitingRestartDefaultWriteReachesBoundRoute: a named bundle is an
// overlay ON the default, not a replacement for it, so a default-bundle
// write does reach a route bound to an environment — for any key that
// environment does not itself state.
func TestAwaitingRestartDefaultWriteReachesBoundRoute(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	if _, err := ApplyEnvironment(ctx, s, "bab", "relay", "prod",
		map[string]Var{"OWN_KEY": {Kind: "env", Value: "v"}}, nil); err != nil {
		t.Fatalf("ApplyEnvironment: %v", err)
	}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "prod")}

	// A key the bound bundle does NOT state: the merge changes, the file
	// changes, the process is behind.
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", []string{"OTHER_KEY"})
	if len(got.Hosts) != 1 {
		t.Fatalf("Hosts = %+v, want the bound route for an unshadowed key", got.Hosts)
	}

	// A key it DOES state: the overlay wins, the merged manifest is
	// byte-identical, syncExecHost writes nothing. Naming the route here
	// would send someone to restart a process for a value it was never
	// going to see.
	got = AwaitingRestart(ctx, s, routes, "bab", "relay", "", []string{"OWN_KEY"})
	if !got.Empty() {
		t.Fatalf("got %+v, want nothing: OWN_KEY is shadowed by the bound bundle", got)
	}

	// Mixed: one shadowed, one not — still affected.
	got = AwaitingRestart(ctx, s, routes, "bab", "relay", "", []string{"OWN_KEY", "OTHER_KEY"})
	if len(got.Hosts) != 1 {
		t.Fatalf("Hosts = %+v, want the route when any key is unshadowed", got.Hosts)
	}
}

// TestAwaitingRestartNamedWriteOnlyReachesItsOwnRoutes: the other
// direction. A write to one environment must not name routes bound to
// another, or to none.
func TestAwaitingRestartNamedWriteOnlyReachesItsOwnRoutes(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	for _, env := range []string{"prod", "staging"} {
		if _, err := ApplyEnvironment(ctx, s, "bab", "relay", env,
			map[string]Var{"K": {Kind: "env", Value: env}}, nil); err != nil {
			t.Fatalf("ApplyEnvironment(%s): %v", env, err)
		}
	}
	routes := []registry.Route{
		addrRoute("prod.example.com", "relay", "bab", "prod"),
		addrRoute("staging.example.com", "relay", "bab", "staging"),
		addrRoute("plain.example.com", "relay", "bab", ""),
	}
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "prod", []string{"K"})
	if len(got.Hosts) != 1 || got.Hosts[0].Host != "prod.example.com" {
		t.Fatalf("Hosts = %+v, want only prod.example.com", got.Hosts)
	}
}

// TestAwaitingRestartOtherAppsAndAccounts is the tenant boundary: routes
// belong to one app of one account, and a notice that leaked a neighbour's
// hostname would be a disclosure, not a nicety.
func TestAwaitingRestartOtherAppsAndAccounts(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	for _, app := range []string{"relay", "other"} {
		if err := SetExecDelivery(ctx, s, "bab", app, ExecDeliveryFile); err != nil {
			t.Fatalf("SetExecDelivery(%s): %v", app, err)
		}
	}
	if err := SetExecDelivery(ctx, s, "zzz", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery(zzz): %v", err)
	}
	routes := []registry.Route{
		addrRoute("mine.example.com", "relay", "bab", ""),
		addrRoute("otherapp.example.com", "other", "bab", ""),
		addrRoute("otheracct.example.com", "relay", "zzz", ""),
	}
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", nil)
	if len(got.Hosts) != 1 || got.Hosts[0].Host != "mine.example.com" {
		t.Fatalf("Hosts = %+v, want only this account's route for this app", got.Hosts)
	}
}

// TestAwaitingRestartUnresolvedOnMissingBoundBundle: a route bound to a
// bundle that does not exist resolves to an ERROR, not to the app default —
// LoadMerged refuses it and SyncExec leaves the file exactly as it was.
// Nothing was delivered, so "delivered" would be a lie; but the route is
// not fine either, so it is not a skip.
func TestAwaitingRestartUnresolvedOnMissingBoundBundle(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "ghost")}
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", nil)
	if len(got.Hosts) != 0 {
		t.Fatalf("Hosts = %+v, want none: nothing was delivered", got.Hosts)
	}
	if len(got.Unresolved) != 1 || got.Unresolved[0] != "connect.example.com" {
		t.Fatalf("Unresolved = %v, want connect.example.com", got.Unresolved)
	}
}

// TestAwaitingRestartUnresolvedOnFetchFailure is the same distinction for a
// transient blip. A read that failed is not a determination either way, and
// reporting it as "nothing to restart" would be discussion #16's own bug
// reappearing inside its fix.
func TestAwaitingRestartUnresolvedOnFetchFailure(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	blip := &failingKeyStore{Store: s, failKey: Key("bab", "relay"), err: errors.New("503 slow down")}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "")}
	got := AwaitingRestart(ctx, blip, routes, "bab", "relay", "", nil)
	if len(got.Hosts) != 0 {
		t.Fatalf("Hosts = %+v, want none when the bundle would not read", got.Hosts)
	}
	if len(got.Unresolved) != 1 || got.Unresolved[0] != "connect.example.com" {
		t.Fatalf("Unresolved = %v, want connect.example.com", got.Unresolved)
	}
}

// TestAwaitingRestartUnknownExecDeliveryIsOff pins the additive-discipline
// case: a value a NEWER carlos wrote decides "not opted in" here, exactly as
// it does in SyncExec, so the notice and the sweep agree about who gets a
// file even across versions.
func TestAwaitingRestartUnknownExecDeliveryIsOff(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	// Written straight to the bucket rather than through a setter: the
	// setters refuse this value by design, and the case being pinned is a
	// manifest a FUTURE carlos wrote that this binary has to read without
	// choking on.
	raw, err := json.Marshal(&Manifest{Schema: 1, ExecDelivery: "socket-someday"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := s.Put(ctx, Key("bab", "relay"), raw, ""); err != nil {
		t.Fatalf("Put: %v", err)
	}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "")}
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", nil)
	if len(got.Hosts) != 0 || len(got.Undelivered) != 1 || got.Undelivered[0] != "connect.example.com" {
		t.Fatalf("got %+v, want no Hosts and connect.example.com in Undelivered for an exec_delivery value this binary does not understand", got)
	}
}

// TestAwaitingRestartInstanceOverlayShadowsADefaultWrite: the third layer
// shadows a default-bundle write the same way a named bundle does, and for
// the same reason. The merged manifest does not move, so syncExecHost's
// bytes.Equal writes nothing and there is no file for anyone to restart over.
func TestAwaitingRestartInstanceOverlayShadowsADefaultWrite(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	if _, _, err := ApplyInstance(ctx, s, "bab", "relay", "connect.example.com",
		map[string]Var{"OWN_KEY": {Kind: "env", Value: "instance"}}, nil); err != nil {
		t.Fatalf("ApplyInstance: %v", err)
	}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "")}

	if got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", []string{"OWN_KEY"}); !got.Empty() {
		t.Fatalf("got %+v, want nothing: OWN_KEY is shadowed by this instance's own layer", got)
	}
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", []string{"OTHER_KEY"})
	if len(got.Hosts) != 1 || got.Hosts[0].Host != "connect.example.com" {
		t.Fatalf("Hosts = %+v, want the route for a key its overlay does not state", got.Hosts)
	}
	got = AwaitingRestart(ctx, s, routes, "bab", "relay", "", []string{"OWN_KEY", "OTHER_KEY"})
	if len(got.Hosts) != 1 {
		t.Fatalf("Hosts = %+v, want the route when any key is unshadowed", got.Hosts)
	}
}

// TestAwaitingRestartInstanceOverlayShadowsANamedBundleWrite is the case
// that did not exist before the third layer: a write to the route's OWN
// bound bundle used to be unshadowable, because nothing sat above it.
// Something does now.
func TestAwaitingRestartInstanceOverlayShadowsANamedBundleWrite(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	if _, err := ApplyEnvironment(ctx, s, "bab", "relay", "prod",
		map[string]Var{"K": {Kind: "env", Value: "environment"}}, nil); err != nil {
		t.Fatalf("ApplyEnvironment: %v", err)
	}
	if _, _, err := ApplyInstance(ctx, s, "bab", "relay", "connect.example.com",
		map[string]Var{"K": {Kind: "env", Value: "instance"}}, nil); err != nil {
		t.Fatalf("ApplyInstance: %v", err)
	}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "prod")}

	if got := AwaitingRestart(ctx, s, routes, "bab", "relay", "prod", []string{"K"}); !got.Empty() {
		t.Fatalf("got %+v, want nothing: K is shadowed by this instance's own layer", got)
	}
	if got := AwaitingRestart(ctx, s, routes, "bab", "relay", "prod", []string{"OTHER"}); len(got.Hosts) != 1 {
		t.Fatalf("Hosts = %+v, want the route for an unshadowed key", got.Hosts)
	}
}

// TestAwaitingRestartUnresolvedWhenTheOverlayCannotBeRead: a read this
// function could not make is not a determination, on this layer as on the
// other two — the route is named as unresolved rather than reported either
// way.
func TestAwaitingRestartUnresolvedWhenTheOverlayCannotBeRead(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	if _, _, err := ApplyInstance(ctx, s, "bab", "relay", "connect.example.com",
		map[string]Var{"OWN_KEY": {Kind: "env", Value: "instance"}}, nil); err != nil {
		t.Fatalf("ApplyInstance: %v", err)
	}
	blip := &failingKeyStore{Store: s, failKey: InstanceConfigKey("bab", "relay", "connect.example.com"),
		err: errors.New("s3: transient 503 SlowDown")}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "")}
	got := AwaitingRestart(ctx, blip, routes, "bab", "relay", "", []string{"OWN_KEY"})
	if len(got.Hosts) != 0 || len(got.Unresolved) != 1 || got.Unresolved[0] != "connect.example.com" {
		t.Fatalf("got %+v, want the host as unresolved and nothing claimed either way", got)
	}
}

// TestAwaitingRestartEmptyKeysNeverConsultsTheOverlay pins that an empty
// keys (a write with no vars, e.g. flipping exec_delivery on) never asks the
// instance layer anything: there is nothing for it to shadow, per keys' own
// doc comment, so a blip reading it must not downgrade a route this call was
// certain about into Unresolved over a question it was never going to ask.
func TestAwaitingRestartEmptyKeysNeverConsultsTheOverlay(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	if _, _, err := ApplyInstance(ctx, s, "bab", "relay", "connect.example.com",
		map[string]Var{"OWN_KEY": {Kind: "env", Value: "instance"}}, nil); err != nil {
		t.Fatalf("ApplyInstance: %v", err)
	}
	blip := &failingKeyStore{Store: s, failKey: InstanceConfigKey("bab", "relay", "connect.example.com"),
		err: errors.New("s3: transient 503 SlowDown")}
	routes := []registry.Route{addrRoute("connect.example.com", "relay", "bab", "")}
	got := AwaitingRestart(ctx, blip, routes, "bab", "relay", "", nil)
	if len(got.Hosts) != 1 || got.Hosts[0].Host != "connect.example.com" || len(got.Unresolved) != 0 {
		t.Fatalf("got %+v, want the route named in Hosts: an unreadable overlay is irrelevant when keys is empty", got)
	}
}

// TestAwaitingRestartSorted pins determinism: registry order is not stable,
// and a notice whose lines reshuffle between identical runs is one people
// stop reading.
func TestAwaitingRestartSorted(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetExecDelivery(ctx, s, "bab", "relay", ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
	routes := []registry.Route{
		addrRoute("zebra.example.com", "relay", "bab", ""),
		addrRoute("alpha.example.com", "relay", "bab", ""),
		addrRoute("middle.example.com", "relay", "bab", ""),
	}
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", nil)
	want := []string{"alpha.example.com", "middle.example.com", "zebra.example.com"}
	if len(got.Hosts) != len(want) {
		t.Fatalf("Hosts = %+v, want %d", got.Hosts, len(want))
	}
	for i, w := range want {
		if got.Hosts[i].Host != w {
			t.Fatalf("Hosts[%d] = %q, want %q", i, got.Hosts[i].Host, w)
		}
	}
}

func TestAwaitingRestartListsUnoptedAddrRouteAsUndelivered(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	routes := []registry.Route{addrRoute("plain.example.com", "relay", "bab", "")}
	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "", []string{"K"})
	if len(got.Undelivered) != 1 || got.Undelivered[0] != "plain.example.com" {
		t.Fatalf("Undelivered = %v, want [plain.example.com]", got.Undelivered)
	}
	if len(got.Hosts) != 0 || got.Empty() {
		t.Fatalf("Hosts = %v, Empty = %v", got.Hosts, got.Empty())
	}
}

func TestAwaitingRestartStampedRouteWithMissingBundleIsUnresolved(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	rt := addrRoute("relay.example.com", "relay", "bab", "missing")
	rt.Unit = "relay.service"
	got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "relay", "", []string{"K"})
	if len(got.Unresolved) != 1 || got.Unresolved[0] != "relay.example.com" {
		t.Fatalf("Unresolved = %v, want the stamped route with a missing bound bundle", got.Unresolved)
	}
	if len(got.Hosts) != 0 || len(got.Undelivered) != 0 || len(got.Blocked) != 0 {
		t.Fatalf("stamped route leaked into another set: %+v", got)
	}
}

func TestAwaitingRestartHealthyStampedRouteIsListedNowhere(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	rt := addrRoute("relay.example.com", "relay", "bab", "")
	rt.Unit = "relay.service"
	got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "relay", "", []string{"K"})
	if !got.Empty() {
		t.Fatalf("healthy stamped route must be silent, got %+v", got)
	}
}

func TestAwaitingRestartBlockedStamps(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	sock := addrRoute("sock.example.com", "relay", "bab", "")
	sock.Unit, sock.Addr, sock.Socket = "sock.service", "", "/run/x.sock"
	tmpl := addrRoute("tmpl.example.com", "relay", "bab", "")
	tmpl.Unit = "carlos-app@.service"
	a := addrRoute("a.example.com", "relay", "bab", "")
	a.Unit = "shared.service"
	// The duplicate is another ACCOUNT's route: it blocks a but is not disclosed.
	other := addrRoute("other.example.com", "relay", "bae", "")
	other.Unit = "shared.service"
	got := AwaitingRestart(ctx, s, []registry.Route{sock, tmpl, a, other}, "bab", "relay", "", []string{"K"})
	byHost := map[string]string{}
	for _, b := range got.Blocked {
		byHost[b.Host] = b.Reason
	}
	if len(byHost) != 3 {
		t.Fatalf("Blocked = %+v, want sock, tmpl and a", got.Blocked)
	}
	if !strings.Contains(byHost["sock.example.com"], "socket") ||
		!strings.Contains(byHost["tmpl.example.com"], "template") ||
		!strings.Contains(byHost["a.example.com"], "shared.service") {
		t.Fatalf("reasons = %v", byHost)
	}
	if _, leaked := byHost["other.example.com"]; leaked {
		t.Fatal("another account's route must not be disclosed")
	}
	if strings.Contains(byHost["a.example.com"], "other.example.com") {
		t.Fatal("the reason must not name another account's host")
	}
	if got.Empty() {
		t.Fatal("Blocked must count as something to say")
	}
}

// TestAwaitingRestartBlockedStampsAreNarrowedToTheWrittenEnvironment pins
// spec §3.4's "the same environment and account narrowing applies as for
// Hosts": a write to one environment's bundle must not report a blocked
// stamped route bound to a DIFFERENT environment (or unbound), since that
// write never reached it.
func TestAwaitingRestartBlockedStampsAreNarrowedToTheWrittenEnvironment(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	prod := addrRoute("prod.example.com", "relay", "bab", "prod")
	prod.Unit, prod.Addr, prod.Socket = "prod.service", "", "/run/prod.sock"
	staging := addrRoute("staging.example.com", "relay", "bab", "staging")
	staging.Unit, staging.Addr, staging.Socket = "staging.service", "", "/run/staging.sock"
	routes := []registry.Route{prod, staging}

	got := AwaitingRestart(ctx, s, routes, "bab", "relay", "staging", nil)
	if len(got.Blocked) != 1 || got.Blocked[0].Host != "staging.example.com" {
		t.Fatalf("Blocked = %+v, want only staging.example.com for a write to staging", got.Blocked)
	}

	got = AwaitingRestart(ctx, s, routes, "bab", "relay", "", nil)
	if len(got.Blocked) != 2 {
		t.Fatalf("Blocked = %+v, want both prod and staging for a default-bundle write", got.Blocked)
	}
}

// Review round 1 P2-4: delivery and its notices share one classification.
// A unit-backed row carrying its derived stamp is delivered on the
// carlos-app@ path (stampedForDelivery), so the socket and name rails do
// not report it blocked, and it does not count toward another route's
// duplicate-unit refusal.
func TestAwaitingRestartUnitBackedStampIsNeitherBlockedNorADuplicate(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	unitBacked := registry.Route{Host: "km.example.com", Kind: "instance", App: "relay", Account: "bab", Status: "ready",
		Backing: registry.BackingUnit, Socket: "/run/carlos/apps/km.example.com.sock", Unit: "carlos-app@km.example.com.service"}
	twin := unitBacked
	twin.Host, twin.Socket, twin.Backing, twin.Addr = "twin.example.com", "", "", "127.0.0.1:1"
	twin.Unit = "shared.service"
	shadow := unitBacked
	shadow.Host, shadow.Unit = "shadow.example.com", "shared.service"
	got := AwaitingRestart(ctx, s, []registry.Route{unitBacked, twin, shadow}, "bab", "relay", "", []string{"K"})
	if len(got.Blocked) != 0 {
		t.Fatalf("Blocked = %+v, want none: a unit-backed stamp is not the by-unit path's and must not count as its duplicate", got.Blocked)
	}
}

// Review round 1 P2-5: a blocked stamped route bound to an OWNED
// environment is reported only by a write that reaches it, never by a
// default-bundle write.
func TestAwaitingRestartBlockedStampRespectsAnOwnedEnvironment(t *testing.T) {
	ctx, s, _ := ownedWorld(t)
	rt := registry.Route{Host: "one.docs.example", Kind: "instance", App: "docs", Account: "bab", Status: "ready",
		Socket: "/run/one.sock", Environment: "team", Unit: "docs.service"}
	if got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "docs", "", []string{"OWNER_CANARY"}); !got.Empty() {
		t.Fatalf("a default-bundle write reported a route on an owned environment: %+v", got)
	}
	got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "docs", "team", []string{"TEAM_ONLY"})
	if len(got.Blocked) != 1 || got.Blocked[0].Host != "one.docs.example" || !strings.Contains(got.Blocked[0].Reason, "socket") {
		t.Fatalf("the owned bundle's own write must report the blocked stamp: %+v", got)
	}
}

// Review round 1 P2-6: the root pass loads a stamped route's instance
// overlay and refuses delivery when it will not read, so the notice must
// not call such a route healthy.
func TestAwaitingRestartStampedRouteWithACorruptOverlayIsUnresolved(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	rt := addrRoute("relay.example.com", "relay", "bab", "")
	rt.Unit = "relay.service"
	if got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "relay", "", nil); !got.Empty() {
		t.Fatalf("healthy stamped route must be silent, got %+v", got)
	}
	if _, err := s.Put(ctx, InstancesConfigPrefix("bab", "relay")+"relay.example.com.json", []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "relay", "", nil)
	if len(got.Unresolved) != 1 || got.Unresolved[0] != "relay.example.com" || len(got.Blocked) != 0 || len(got.Hosts) != 0 {
		t.Fatalf("a stamped route with a corrupt overlay must be Unresolved, got %+v", got)
	}
}

// Round 2 P2-5: a stamped route on a named environment that sets
// exec_delivery explicitly still needs the default bundle, which delivery
// reads; a corrupt default is Unresolved, not silence.
func TestAwaitingRestartStampedRouteNeedsTheDefaultBundleWhateverTheOptIn(t *testing.T) {
	ctx, s, _, _, _, _ := execKit(t)
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyEnvironment(ctx, s, "bab", "relay", "staging", map[string]Var{"S": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := SetExecDeliveryAt(ctx, s, "bab", "relay", "staging", ExecDeliveryFile); err != nil {
		t.Fatal(err)
	}
	rt := addrRoute("relay.example.com", "relay", "bab", "staging")
	rt.Unit = "relay.service"
	if got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "relay", "staging", []string{"S"}); !got.Empty() {
		t.Fatalf("healthy: %+v", got)
	}
	_, etag, err := s.Get(ctx, Key("bab", "relay"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, Key("bab", "relay"), []byte("{"), etag); err != nil {
		t.Fatal(err)
	}
	got := AwaitingRestart(ctx, s, []registry.Route{rt}, "bab", "relay", "staging", []string{"S"})
	if len(got.Unresolved) != 1 || got.Unresolved[0] != "relay.example.com" {
		t.Fatalf("a corrupt default bundle must be Unresolved for a stamped route, got %+v", got)
	}
}
