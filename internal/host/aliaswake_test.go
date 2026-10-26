package host

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// #338 follow-up, production-wired: a real edge over a real activator and
// registry. A platform alias (the domains pass's apex mint, which shares
// its instance's socket) wakes the sleeping instance through the instance's
// own wake path: one wake, keyed on the instance's host, under the
// instance's fence. Another account's alias on the same socket never wakes
// it.
func TestPlatformAliasWakesItsSleepingInstance(t *testing.T) {
	const host = "shop-a.bab.oncarlos.com"
	reg, inst, svc, _ := wakeFixture(t, host, time.Hour, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "awake")
	})
	for _, rt := range []registry.Route{
		{Host: "shop.bab.oncarlos.com", Kind: "instance", Account: "bab", App: "app", Platform: true, Status: "ready", Socket: inst.socket},
		{Host: "shop.xyz.oncarlos.com", Kind: "instance", Account: "xyz", App: "app", Platform: true, Status: "ready", Socket: inst.socket},
		{Host: "blog.bab.oncarlos.com", Kind: "instance", Account: "bab", App: "blog", Platform: true, Status: "ready", Socket: inst.socket},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	e, err := edge.New(reg, svc)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(e)
	defer server.Close()
	client := &http.Client{Timeout: 10 * time.Second}
	get := func(host string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(http.MethodGet, server.URL+"/", nil)
		r.Host = host
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// Another account's alias, and another app's, on the instance's
	// socket: neither wakes it.
	for _, other := range []string{"shop.xyz.oncarlos.com", "blog.bab.oncarlos.com"} {
		if code, _ := get(other); code == http.StatusOK {
			t.Errorf("%s answered 200", other)
		}
		if inst.running() || svc.Owns(host) || inst.startCount() != 0 {
			t.Fatalf("%s woke another tenant's instance", other)
		}
	}

	// The instance's fence holds for its alias as it does for its host.
	gen := uint64(7)
	fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Nothing was running, so the stop is unproven; the fence is installed.
	if _, err := svc.FenceAndStopIfUnfenced(fctx, host, gen); err != nil && !errors.Is(err, activator.ErrStopUnproven) {
		t.Fatal(err)
	}
	ownCode, _ := get(host)
	aliasCode, _ := get("shop.bab.oncarlos.com")
	if aliasCode != ownCode || ownCode == http.StatusOK || inst.startCount() != 0 {
		t.Fatalf("under the fence: host %d, alias %d, starts %d", ownCode, aliasCode, inst.startCount())
	}
	if !svc.LiftFence(host, gen) {
		t.Fatal("fence not lifted")
	}

	// The alias wakes the sleeping instance, once, keyed on its host.
	if code, body := get("shop.bab.oncarlos.com"); code != http.StatusOK || body != "awake" {
		t.Fatalf("alias: %d %q, want 200 awake", code, body)
	}
	if !svc.Owns(host) || inst.startCount() != 1 {
		t.Fatalf("after the alias: owns %v, starts %d", svc.Owns(host), inst.startCount())
	}
	// The instance's own host and the alias share that one wake.
	if code, body := get(host); code != http.StatusOK || body != "awake" {
		t.Fatalf("host: %d %q", code, body)
	}
	if code, _ := get("shop.bab.oncarlos.com"); code != http.StatusOK || inst.startCount() != 1 {
		t.Fatalf("second alias request: %d, starts %d", code, inst.startCount())
	}
	// The app sees the name the browser asked for.
	served := inst.served()
	if len(served) == 0 || served[0].Host != "shop.bab.oncarlos.com" {
		t.Errorf("first request reached the app with Host %v", served)
	}
	// With the instance awake, another tenant's alias on its socket still
	// never reaches it: the edge does not serve it at all.
	before := len(inst.served())
	for _, other := range []string{"shop.xyz.oncarlos.com", "blog.bab.oncarlos.com"} {
		if code, _ := get(other); code == http.StatusOK {
			t.Errorf("%s answered 200 with the instance awake", other)
		}
	}
	if len(inst.served()) != before {
		t.Errorf("another tenant's alias reached the awake instance")
	}

	// The instance leaves "ready" (a move sets "moving" before it
	// quiesces): its alias is not served, even with the socket still live.
	// Never a direct proxy around the instance's own status.
	if err := reg.SetStatus(host, "moving"); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	before = len(inst.served())
	if code, _ := get("shop.bab.oncarlos.com"); code == http.StatusOK || len(inst.served()) != before {
		t.Errorf("alias of a moving instance answered %d and reached it", code)
	}
}

// The alias's own prefix map, through the real edge and activator: a
// matched prefix reaches its target, the default wakes the instance.
func TestPlatformAliasPrefixMapWakesTheInstanceByDefault(t *testing.T) {
	const host = "shop-a.bab.oncarlos.com"
	reg, inst, svc, _ := wakeFixture(t, host, time.Hour, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "awake")
	})
	docs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "docs") }))
	defer docs.Close()
	for _, rt := range []registry.Route{
		{Host: "shop.bab.oncarlos.com", Kind: "instance", Account: "bab", App: "app", Platform: true, Status: "ready", Socket: inst.socket},
		{Host: "docs.bab.oncarlos.com", Kind: "service", Account: "bab", App: "docs", Status: "ready", Addr: docs.Listener.Addr().String()},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.UpsertPath(registry.RoutePath{Host: "shop.bab.oncarlos.com", Prefix: "docs", Target: "docs.bab.oncarlos.com"}); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, svc)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(e)
	defer server.Close()
	get := func(path string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(http.MethodGet, server.URL+path, nil)
		r.Host = "shop.bab.oncarlos.com"
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("/docs/intro"); code != http.StatusOK || body != "docs" || inst.startCount() != 0 {
		t.Fatalf("matched prefix: %d %q, starts %d", code, body, inst.startCount())
	}
	if code, body := get("/elsewhere"); code != http.StatusOK || body != "awake" || inst.startCount() != 1 {
		t.Fatalf("unmatched path: %d %q, starts %d", code, body, inst.startCount())
	}
}
