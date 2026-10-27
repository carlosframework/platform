package activator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// predicateRoutes are the rows every Task 5 reader is asked about: a binary
// instance asleep and awake, a binary sidecar asleep, a resident rootfs
// instance (Hibernate false, nested socket and database) and an unknown
// runtime, which is fixed and inert and so the activator's (Task 2).
func predicateRoutes() map[string]registry.Route {
	nested := func(host string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Status: "ready",
			Socket: "/run/carlos/instances/" + host + "/app.sock", DBPath: "/data/instances/" + host + "/" + host + ".db"}
	}
	binaryAsleep := nested("asleep.example.com")
	binaryAsleep.Hibernate = true
	binaryAwake := nested("awake.example.com")
	resident := nested("shop.example.com")
	resident.Runtime = registry.RuntimeRootfsV1
	unknown := nested("later.example.com")
	unknown.Runtime = "rootfs-v9"
	sidecar := registry.Route{Host: "jobs.example.com", Kind: "sidecar", App: "shop", Account: "bab", Status: "ready",
		Hibernate: true, Socket: "/run/carlos/jobs.example.com.sock", DBPath: "/data/jobs.example.com.db"}
	return map[string]registry.Route{
		"binary hibernating": binaryAsleep,
		"binary awake":       binaryAwake,
		"binary sidecar":     sidecar,
		"resident rootfs":    resident,
		"unknown runtime":    unknown,
	}
}

// TestActivatorManagedIncludesResidentRootfs: ActivatorManaged asks
// Route.ActivatorOwned, so a resident rootfs instance is the activator's
// although it never hibernates. Binary rows answer as on main, and the
// socket, backing and tunnel conditions still hold for a resident.
func TestActivatorManagedIncludesResidentRootfs(t *testing.T) {
	routes := predicateRoutes()
	want := map[string]bool{
		"binary hibernating": true,
		"binary awake":       false,
		"binary sidecar":     false,
		"resident rootfs":    true,
		"unknown runtime":    true,
	}
	for name, rt := range routes {
		if got := ActivatorManaged(rt); got != want[name] {
			t.Errorf("ActivatorManaged(%s) = %v, want %v", name, got, want[name])
		}
	}
	resident := routes["resident rootfs"]
	for name, edit := range map[string]func(*registry.Route){
		"no socket":   func(r *registry.Route) { r.Socket = "" },
		"unit-backed": func(r *registry.Route) { r.Backing = registry.BackingUnit },
		"tunnelled":   func(r *registry.Route) { r.Tunnel = "far" },
	} {
		rt := resident
		edit(&rt)
		if ActivatorManaged(rt) {
			t.Errorf("ActivatorManaged(resident, %s) = true, want false", name)
		}
	}
}

// TestWakeRouteChangedOnRuntime: a wake that began on a binary row and
// finds a rootfs row (or the reverse) is a changed route, even where both
// are ActivatorManaged: the process it would start is another kind.
func TestWakeRouteChangedOnRuntime(t *testing.T) {
	routes := predicateRoutes()
	binary := routes["binary hibernating"]
	rootfs := binary
	rootfs.Runtime, rootfs.Hibernate = registry.RuntimeRootfsV1, false
	if !ActivatorManaged(binary) || !ActivatorManaged(rootfs) {
		t.Fatal("both rows must be ActivatorManaged, or this test proves nothing about the runtime")
	}
	if err := wakeRouteChanged(binary, rootfs, false); err == nil {
		t.Error("wakeRouteChanged(began binary, now rootfs) = nil, want a changed route")
	}
	if err := wakeRouteChanged(rootfs, binary, false); err == nil {
		t.Error("wakeRouteChanged(began rootfs, now binary) = nil, want a changed route")
	}
	unknown := rootfs
	unknown.Runtime = "rootfs-v9"
	if err := wakeRouteChanged(rootfs, unknown, false); err == nil {
		t.Error("wakeRouteChanged(began rootfs-v1, now an unknown runtime) = nil, want a changed route")
	}
	if err := wakeRouteChanged(rootfs, rootfs, false); err != nil {
		t.Errorf("wakeRouteChanged(rootfs, rootfs) = %v, want nil", err)
	}
	if err := wakeRouteChanged(binary, binary, false); err != nil {
		t.Errorf("wakeRouteChanged(binary, binary) = %v, want nil", err)
	}
}

// TestServeGatesFollowActivatorOwned: ServeScheduled's status gate, serve's
// startup wait and serve's per-host gate each ask ActivatorOwned. A
// resident is the activator's at all three; a binary awake row and a
// sidecar are proxied straight, as on main.
func TestServeGatesFollowActivatorOwned(t *testing.T) {
	routes := predicateRoutes()
	owned := map[string]bool{
		"binary hibernating": true,
		"binary awake":       false,
		"binary sidecar":     false,
		"resident rootfs":    true,
		"unknown runtime":    true,
	}
	proxied := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("%s: the proxy was reached", r.Host)
	})
	// woke reports whether a went near a wake for host: a lease taken or
	// an entry made.
	woke := func(a *Service, b *fakeBackend, host string) bool {
		b.mu.Lock()
		acquires := b.acquires
		b.mu.Unlock()
		a.mu.Lock()
		_, entry := a.entries[host]
		a.mu.Unlock()
		return acquires != 0 || entry
	}
	for name, rt := range routes {
		// ServeScheduled: a managed row this box has stopped serving gets
		// the maintenance answer, never a wake.
		a, b, _, _ := testActivator(t, 0)
		moving := rt
		moving.Status = "moving"
		w := httptest.NewRecorder()
		got := a.ServeScheduled(w, httptest.NewRequest(http.MethodGet, "http://"+rt.Host+"/", nil), moving, http.NotFoundHandler())
		if got != owned[name] {
			t.Errorf("ServeScheduled(%s, moving) handled = %v, want %v", name, got, owned[name])
		}
		if owned[name] && (w.Code != http.StatusServiceUnavailable || woke(a, b, rt.Host)) {
			t.Errorf("ServeScheduled(%s, moving) = %d, woke %v; want the maintenance 503 and no wake", name, w.Code, woke(a, b, rt.Host))
		}

		// serve's startup wait: an owned row waits for recovery and, its
		// request gone before recovery finished, is answered without a wake.
		a, b, _, _ = testActivator(t, 0)
		a.Startup = make(chan struct{})
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		req := httptest.NewRequest(http.MethodGet, "http://"+rt.Host+"/", nil).WithContext(ctx)
		got = a.ServeHTTP(httptest.NewRecorder(), req, rt, proxied)
		cancel()
		if got != owned[name] {
			t.Errorf("ServeHTTP(%s, startup pending) handled = %v, want %v", name, got, owned[name])
		}
		if woke(a, b, rt.Host) {
			t.Errorf("ServeHTTP(%s, startup pending) went near a wake before recovery finished", name)
		}

		// Just after recovery, an owned row whose upstream recovery moved
		// is answered as a wake in progress, so the edge routes the retry
		// afresh: the proxy it chose names the old socket.
		a, b, _, reg := testActivator(t, 0)
		a.Routes = reg
		moved := rt
		moved.Socket += ".moved"
		if err := reg.Upsert(moved); err != nil {
			t.Fatal(err)
		}
		recovered := make(chan struct{})
		close(recovered)
		a.Startup = recovered
		w = httptest.NewRecorder()
		got = a.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+rt.Host+"/", nil), rt, proxied)
		if got != owned[name] {
			t.Errorf("ServeHTTP(%s, upstream moved at startup) handled = %v, want %v", name, got, owned[name])
		}
		if owned[name] && (w.Code != http.StatusServiceUnavailable || woke(a, b, rt.Host)) {
			t.Errorf("ServeHTTP(%s, upstream moved at startup) = %d, woke %v; want a 503 and no wake", name, w.Code, woke(a, b, rt.Host))
		}

		// serve's per-host gate: sidecar-marked traffic to an owned row that
		// is not awake is refused here and never wakes it.
		a, b, _, _ = testActivator(t, 0)
		req = httptest.NewRequest(http.MethodGet, "http://"+rt.Host+"/", nil)
		req.Header.Set(SidecarHeader, "1")
		w = httptest.NewRecorder()
		got = a.ServeHTTP(w, req, rt, proxied)
		if got != owned[name] {
			t.Errorf("ServeHTTP(%s, sidecar-marked) handled = %v, want %v", name, got, owned[name])
		}
		if got && w.Code != http.StatusServiceUnavailable {
			t.Errorf("ServeHTTP(%s, sidecar-marked) = %d, want 503", name, w.Code)
		}
		if woke(a, b, rt.Host) {
			t.Errorf("ServeHTTP(%s, sidecar-marked) went near a wake", name)
		}
	}
}
