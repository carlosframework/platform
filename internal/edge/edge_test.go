package edge

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func openReg(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	return reg
}

// hostEchoBackend is an upstream that records the Host header it saw and
// answers a fixed body — enough to prove both routing and Host preservation.
func hostEchoBackend(t *testing.T, body string) (*httptest.Server, *string) {
	t.Helper()
	seenHost := new(string)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seenHost = r.Host
		io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts, seenHost
}

// getHost GETs the edge server with an explicit Host header, the way a real
// client reaches a routed hostname.
func getHost(t *testing.T, edgeURL, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", edgeURL+"/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s (host %s): %v", edgeURL, host, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(b)
}

func TestRoutesHostToTCPUpstream(t *testing.T) {
	backend, seenHost := hostEchoBackend(t, "hello from backend")
	addr := backend.Listener.Addr().String()

	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "app.example.com", Kind: "service", Addr: addr, Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	code, body := getHost(t, srv.URL, "app.example.com")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if body != "hello from backend" {
		t.Fatalf("body = %q, want backend body", body)
	}
	if *seenHost != "app.example.com" {
		t.Fatalf("backend saw Host %q, want app.example.com (inbound Host must be preserved)", *seenHost)
	}
	if !e.Allowed("app.example.com") {
		t.Fatalf("Allowed(app.example.com) = false, want true")
	}
}

func TestSkipsNotReadyRoutes(t *testing.T) {
	backend, _ := hostEchoBackend(t, "should never be reached")
	addr := backend.Listener.Addr().String()

	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "pending.example.com", Kind: "service", Addr: addr, Status: "pending"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	code, _ := getHost(t, srv.URL, "pending.example.com")
	if code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for a not-ready route", code)
	}
	// Allowed feeds the autocert HostPolicy: a not-ready route must not mint
	// a certificate either.
	if e.Allowed("pending.example.com") {
		t.Fatalf("Allowed(pending.example.com) = true, want false")
	}
}

func TestReloadPicksUpNewRoute(t *testing.T) {
	backend, _ := hostEchoBackend(t, "late arrival")
	addr := backend.Listener.Addr().String()

	reg := openReg(t)
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	if code, _ := getHost(t, srv.URL, "new.example.com"); code != http.StatusNotFound {
		t.Fatalf("pre-reload status = %d, want 404", code)
	}

	// Write via a SECOND handle on the same file — the cross-process shape
	// (`carlos add` while the edge runs) that exposed the stale-WAL quirk.
	reg2, err := registry.Open(reg.Path())
	if err != nil {
		t.Fatalf("open second handle: %v", err)
	}
	if err := reg2.Upsert(registry.Route{Host: "new.example.com", Kind: "service", Addr: addr, Status: "ready"}); err != nil {
		t.Fatalf("upsert via second handle: %v", err)
	}

	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	code, body := getHost(t, srv.URL, "new.example.com")
	if code != http.StatusOK || body != "late arrival" {
		t.Fatalf("post-reload = %d %q, want 200 %q", code, body, "late arrival")
	}
}

func TestUnixSocketUpstream(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "u.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		// Sandboxed environments block unix-socket listeners (EPERM); that is
		// an environment limit, not an edge bug.
		if errors.Is(err, syscall.EPERM) || strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("unix-socket listeners not permitted in this environment: %v", err)
		}
		t.Fatalf("listen unix: %v", err)
	}
	seenHost := new(string)
	backend := &httptest.Server{
		Listener: ln,
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*seenHost = r.Host
			io.WriteString(w, "over the socket")
		})},
	}
	backend.Start()
	defer backend.Close()

	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "sock.example.com", Kind: "instance", Socket: sock, Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	code, body := getHost(t, srv.URL, "sock.example.com")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if body != "over the socket" {
		t.Fatalf("body = %q, want socket backend body", body)
	}
	if *seenHost != "sock.example.com" {
		t.Fatalf("backend saw Host %q, want sock.example.com", *seenHost)
	}
}

func TestFirstFingerprintObservationReloads(t *testing.T) {
	backend, _ := hostEchoBackend(t, "seen on first poll")
	addr := backend.Listener.Addr().String()

	// Snapshot BEFORE the route exists: New's startup reload sees zero routes.
	reg := openReg(t)
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	// The route lands after the startup reload but before the watcher starts —
	// exactly the write a baseline-only first tick would silently absorb.
	reg2, err := registry.Open(reg.Path())
	if err != nil {
		t.Fatalf("open second handle: %v", err)
	}
	if err := reg2.Upsert(registry.Route{Host: "first.example.com", Kind: "service", Addr: addr, Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	stop := make(chan struct{})
	defer close(stop)
	go e.Watch(stop)

	// No second write: the FIRST observed fingerprint alone must reload.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if code, body := getHost(t, srv.URL, "first.example.com"); code == http.StatusOK {
			if body != "seen on first poll" {
				t.Fatalf("body = %q, want backend body", body)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("route never served: first fingerprint observation was baselined away instead of reloading")
}

// fakeActivator records the hibernation hook's calls.
type fakeActivator struct {
	served  int
	retired []map[string]bool
}

func (f *fakeActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	f.served++
	proxy.ServeHTTP(w, r) // "wake" is instant; proxy straight through
	return true
}

func (f *fakeActivator) RetireExcept(keep map[string]bool) {
	f.retired = append(f.retired, keep)
}

func TestHibernatingRouteGoesThroughActivator(t *testing.T) {
	backend, _ := hostEchoBackend(t, "woken")
	addr := backend.Listener.Addr().String()

	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "hib.example.com", Kind: "instance", Addr: addr, Status: "ready", Hibernate: true}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	act := &fakeActivator{}
	e, err := New(reg, act)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	code, body := getHost(t, srv.URL, "hib.example.com")
	if code != http.StatusOK || body != "woken" {
		t.Fatalf("got %d %q, want 200 woken", code, body)
	}
	if act.served != 1 {
		t.Fatalf("activator ServeHTTP called %d times, want 1", act.served)
	}
	// Reload reconciles the activator with the new route set.
	if len(act.retired) == 0 {
		t.Fatalf("RetireExcept never called on reload")
	}
	last := act.retired[len(act.retired)-1]
	if !last["hib.example.com"] {
		t.Fatalf("RetireExcept keep-set %v missing hib.example.com", last)
	}
}
