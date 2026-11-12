package console

// Account subdomains, final review fixes: set's check host comes from
// platform routes too (Astra P2-4), and display reads share a short memo of
// the namespace view (Fable). Neutral names: bab (the ops account), bdq,
// the name harbour, the apps domain oncarlos.com.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestSubdomainSetCheckHostFromPlatformRoute: bdq has no instance records,
// only a platform app URL in the console's registry; set names that URL's
// name host as the check host. A replica and another account's route are
// passed over.
func TestSubdomainSetCheckHostFromPlatformRoute(t *testing.T) {
	fx, operator, _ := sdFixture(t, "code-sd-check-route")
	for _, rt := range []registry.Route{
		{Host: "a.bdq." + nsApps, App: "shop", Account: "bdq", Kind: "service", Status: "ready", Platform: true, Replica: true},
		{Host: "a.bcd." + nsApps, App: "web", Account: "bcd", Kind: "service", Status: "ready", Platform: true},
		{Host: "shop.bdq." + nsApps, App: "shop", Account: "bdq", Kind: "service", Status: "ready", Platform: true},
	} {
		fx.addRoute(t, rt)
	}
	code, _, out := rawReq(t, http.MethodPost, sdURL(fx, "bdq"), operator, `{"name":"harbour"}`)
	var a struct {
		CheckHost string `json:"check_host"`
	}
	if err := json.Unmarshal([]byte(out), &a); err != nil || code != http.StatusOK {
		t.Fatalf("set harbour = %d %s", code, out)
	}
	if want := "shop.harbour." + nsApps; a.CheckHost != want {
		t.Errorf("check_host = %q, want %q", a.CheckHost, want)
	}
}

// TestCanonicalDisplayMemo: display reads within displayNamespaceTTL share
// one claims listing; past it they list again; a set or remove through the
// door drops the memo at once; and a door reads fresh even while the memo
// is warm.
func TestCanonicalDisplayMemo(t *testing.T) {
	fx, c := canonFixture(t)
	clock := &sdClock{now: sdT0}
	fx.srv.subdomainNow = clock.Now
	counter := &nsCountStore{Store: fx.rel}
	fx.srv.cfg.Releases = counter
	fx.srv.claims.Reset()
	fx.srv.resetDisplayNamespaces()

	before := counter.count()
	for _, p := range []string{"/", "/apps/shop/instances", "/"} {
		_, _, body := get(t, c, fx.u(p))
		canonHas(t, p, body, "shop.harbour."+nsApps)
	}
	if got := counter.count() - before; got != 1 {
		t.Errorf("three display reads in the window listed the claims %d times, want 1", got)
	}
	before = counter.count()
	if _, ref := fx.srv.doorNamespaces(context.Background(), "x.bab."+nsApps); ref != nil {
		t.Fatalf("doorNamespaces = %+v", ref)
	}
	if got := counter.count() - before; got != 1 {
		t.Errorf("a door with the memo warm listed the claims %d times, want 1 (fresh)", got)
	}
	clock.Set(sdT0.Add(displayNamespaceTTL))
	before = counter.count()
	get(t, c, fx.u("/"))
	if got := counter.count() - before; got != 1 {
		t.Errorf("a display read past the window listed the claims %d times, want 1", got)
	}

	// Remove and set again through the door, the clock standing still: the
	// next page shows each change at once.
	op := cliToken(t, fx, "paul@keymail.dev", "code-canon-memo-cli")
	if code, _, out := sdReq(t, fx, http.MethodDelete, fx.sqid, op, ""); code != http.StatusOK {
		t.Fatalf("remove = %d %s", code, out)
	}
	_, _, body := get(t, c, fx.u("/apps/shop/instances"))
	canonHas(t, "the instance list after remove", body, `href="https://c1.shop.bab.`+nsApps+`"`)
	canonLacks(t, "the instance list after remove", body, `href="https://c1.shop.harbour.`+nsApps+`"`)
	if code, _, out := sdReq(t, fx, http.MethodPost, fx.sqid, op, `{"name":"harbour"}`); code != http.StatusOK {
		t.Fatalf("set again = %d %s", code, out)
	}
	_, _, body = get(t, c, fx.u("/apps/shop/instances"))
	canonHas(t, "the instance list after set", body, `href="https://c1.shop.harbour.`+nsApps+`"`)
}
