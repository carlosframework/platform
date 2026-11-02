package domains_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// apexActivator is an instant wake that proxies straight through, and
// records which hosts it was asked to serve.
type apexActivator struct{ served []string }

func (a *apexActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	a.served = append(a.served, rt.Host)
	proxy.ServeHTTP(w, r)
	return true
}

func (a *apexActivator) RetireExcept(map[string]bool) {}
func (a *apexActivator) AdmitHeldLeg(context.Context, registry.Route) (edge.HeldLeg, error) {
	return nil, errors.New("asleep")
}
func (a *apexActivator) HeldAdmissible(string) bool   { return false }
func (a *apexActivator) SetHeldWakeHook(func(string)) {}

// TestPlatformApexOfRootfsIsAnAlias: the platform apex minted from a
// resident rootfs instance copies its upstream and nothing of its runtime,
// so it is a plain socket route, not ActivatorOwned. Since #338's alias
// wake (a55f0f23) the edge serves the alias through its instance's own
// entry: the activator is handed the resident's own host, never the apex,
// so it never owns one process under two hosts.
func TestPlatformApexOfRootfsIsAnAlias(t *testing.T) {
	dir, err := os.MkdirTemp("", "ap")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "app.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		if errors.Is(err, syscall.EPERM) || strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("unix-socket listeners not permitted in this environment: %v", err)
		}
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "resident")
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	src := registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop", Account: "bab", Status: "ready",
		Runtime: registry.RuntimeRootfsV1, Socket: sock, DBPath: filepath.Join(dir, "shop.example.com.db"), Provisioned: true}
	if !src.ActivatorOwned() {
		t.Fatal("the resident source is not ActivatorOwned")
	}
	apex := domains.MintedRoute("shop.bab.example.com", "shop", "bab", src)
	if apex.Runtime != "" || apex.Hibernate || apex.ActivatorOwned() {
		t.Fatalf("apex = runtime %q hibernate %v owned %v, want a plain alias of the resident's socket", apex.Runtime, apex.Hibernate, apex.ActivatorOwned())
	}
	if apex.Socket != src.Socket {
		t.Fatalf("apex socket %q, want the resident's %q", apex.Socket, src.Socket)
	}

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	for _, rt := range []registry.Route{src, apex} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("upsert %s: %v", rt.Host, err)
		}
	}
	act := &apexActivator{}
	e, err := edge.New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+apex.Host+"/", nil))
	if rec.Body.String() != "resident" {
		t.Fatalf("apex answered %d %q, want the resident's socket", rec.Code, rec.Body.String())
	}
	if len(act.served) != 1 || act.served[0] != src.Host {
		t.Fatalf("the activator was handed %v for the apex, want only the resident's own host %s", act.served, src.Host)
	}
}
