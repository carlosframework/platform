package edge

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// The disabled page (plans 4d). Neutral fixtures: app shop, an instance at
// shop.apps.example with the custom alias shop.example.com.
const (
	disabledHost  = "shop.apps.example"
	disabledAlias = "shop.example.com"
)

type disabledScene struct {
	e       *Edge
	act     *fakeActivator
	backend *gateBackend
}

func newDisabledScene(t *testing.T, listed ...string) *disabledScene {
	t.Helper()
	srv, backend := newGateBackend(t, "app", "")
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: disabledHost, Kind: "instance", Addr: srv.Listener.Addr().String(),
		Status: "ready", App: "shop", Account: "bab", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	upsertAlias(t, reg, disabledAlias, disabledHost)
	act := &fakeActivator{}
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	if listed != nil {
		set := map[string]bool{}
		for _, h := range listed {
			set[h] = true
		}
		e.SetPlanDisabledFor(func(rt registry.Route, host string) bool { return set[rt.Host] || set[host] })
	}
	return &disabledScene{e: e, act: act, backend: backend}
}

func wantDisabledPage(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Retry-After") != "" || rec.Header().Get(answerHeader) != "plan-disabled" || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("%s: %d cache %q retry %q type %q, want the disabled page's 503", what, rec.Code,
			rec.Header().Get("Cache-Control"), rec.Header().Get("Retry-After"), rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	if !strings.Contains(body, disabledHeading) || !strings.Contains(body, `<meta name="robots" content="noindex">`) {
		t.Fatalf("%s: body lacks the heading or noindex:\n%s", what, body)
	}
}

func TestDisabledHostGetsThePage(t *testing.T) {
	t.Parallel()
	s := newDisabledScene(t, disabledHost)
	wantDisabledPage(t, gateDo(s.e, http.MethodGet, disabledHost, "/", ""), "GET")
	if n, _ := s.backend.seen(); n != 0 || s.act.served != 0 {
		t.Fatalf("upstream saw %d, activator served %d; want neither", n, s.act.served)
	}
	head := gateDo(s.e, http.MethodHead, disabledHost, "/", "")
	if head.Code != http.StatusServiceUnavailable || head.Body.Len() != 0 {
		t.Fatalf("HEAD: %d with %d body bytes", head.Code, head.Body.Len())
	}
}

func TestDisabledAliasOnly(t *testing.T) {
	t.Parallel()
	s := newDisabledScene(t, disabledAlias)
	wantDisabledPage(t, gateDo(s.e, http.MethodGet, disabledAlias, "/", ""), "the alias")
	rec := gateDo(s.e, http.MethodGet, disabledHost, "/", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "app" {
		t.Fatalf("the platform host: %d %q, want it served", rec.Code, rec.Body.String())
	}
}

func TestDisabledPageEchoesNothing(t *testing.T) {
	t.Parallel()
	s := newDisabledScene(t, disabledHost)
	plain := gateDo(s.e, http.MethodGet, disabledHost, "/", "").Body.String()
	req := httptest.NewRequest(http.MethodGet, "http://"+disabledHost+"/%3Cscript%3Ealert(1)%3C/script%3E?x=%22evil%22", nil)
	req.Host = disabledHost
	req.Header.Set("X-Evil", "<b>evil</b>")
	req.Header.Set("Referer", "https://evil.example/<i>")
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)
	if rec.Body.String() != plain || plain != string(disabledPage) {
		t.Fatalf("the page varies with the request:\n%s\n---\n%s", rec.Body.String(), plain)
	}
}

func TestNoDisabledHookUnchanged(t *testing.T) {
	t.Parallel()
	s := newDisabledScene(t)
	rec := gateDo(s.e, http.MethodGet, disabledAlias, "/", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "app" {
		t.Fatalf("no hook: %d %q", rec.Code, rec.Body.String())
	}
	s.e.SetPlanDisabledFor(func(registry.Route, string) bool { return false })
	if rec := gateDo(s.e, http.MethodGet, disabledHost, "/", ""); rec.Code != http.StatusOK {
		t.Fatalf("a hook answering false: %d", rec.Code)
	}
}

// TestDisabledCatchAllLogsOncePerRoute: the throttled log line is keyed on
// the route a request resolved to, never on the request's host. Under a
// turned-off catch-all every invented label is answered with the page, and
// all of them share one throttle entry, so a stranger cannot grow the map
// (or the journal) one subdomain at a time.
func TestDisabledCatchAllLogsOncePerRoute(t *testing.T) {
	t.Parallel()
	const catchAll = "*.lapsed.example"
	srv, backend := newGateBackend(t, "app", "")
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: catchAll, Kind: "instance", Addr: srv.Listener.Addr().String(),
		Status: "ready", App: "shop", Account: "bab"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, &fakeActivator{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.SetPlanDisabledFor(func(rt registry.Route, _ string) bool { return rt.Host == catchAll })

	const n = 50
	for i := range n {
		host := fmt.Sprintf("invented-%d.lapsed.example", i)
		wantDisabledPage(t, gateDo(e, http.MethodGet, host, "/", ""), host)
	}
	if seen, _ := backend.seen(); seen != 0 {
		t.Fatalf("upstream saw %d requests, want none", seen)
	}
	e.logMu.Lock()
	defer e.logMu.Unlock()
	if len(e.logN) != 1 || e.logN["plan-disabled "+catchAll] != n {
		t.Fatalf("throttle map %v, want one entry for %s counting %d", e.logN, catchAll, n)
	}
}
