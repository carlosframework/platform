package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

type replicaTunnelWorld struct {
	e                *edge.Edge
	hub              *edge.TunnelHub
	reg              *registry.Registry
	store            *budgetStore
	rt               registry.Route
	url              string
	probes, requests [2]atomic.Int32
	stops            [2]func()
}

func replicaHostWait(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

func replicaTunnelFixture(t *testing.T) *replicaTunnelWorld {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	w := &replicaTunnelWorld{reg: reg, store: &budgetStore{Store: release.NewDirStore(t.TempDir())}, rt: registry.Route{Host: "shop.example.com", Kind: registry.KindForward, Account: "bah", App: "shop", Slug: "shop", Region: "fleet/home", Stateless: true, FleetBoxes: `["box-a","box-b"]`, Copies: 2, ReplicaRevision: 7, ReplicaIncarnation: "life"}}
	if err = reg.UpsertFleet(registry.Fleet{Name: "home", Account: "bah", Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	for _, box := range []string{"box-a", "box-b"} {
		hash := sha256.Sum256([]byte(box + "-token"))
		if err = reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: box, TokenHash: hex.EncodeToString(hash[:]), Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	w.e, err = edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(w.e)
	w.url = srv.URL
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	t.Setenv("CARLOS_TUNNEL_HOST", u.Hostname())
	t.Setenv("CARLOS_FLEET", "")
	w.hub = edge.NewTunnelHub(u.Hostname(), nil)
	w.e.EnableTunnels(w.hub)
	if err = reg.PutForward(w.rt); err != nil {
		t.Fatal(err)
	}
	w.e.EnableStatic(w.store, nil, t.TempDir())
	if err = w.e.Reload(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, stop := range w.stops {
			if stop != nil {
				stop()
			}
		}
		if _, err := reg.DeleteForward(w.rt.Host); err != nil {
			t.Error(err)
		}
		if err := w.e.Reload(); err != nil {
			t.Error(err)
		}
	})
	w.start(t, 0, "boot-a")
	w.start(t, 1, "boot-b")
	return w
}

func (w *replicaTunnelWorld) start(t *testing.T, i int, boot string) {
	t.Helper()
	box := []string{"box-a", "box-b"}[i]
	app := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.requests[i].Add(1)
		rw.Header().Set("X-App-Box", box)
		fmt.Fprint(rw, box)
	})
	handler := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__carlos/replica-probe" {
			if !tunnelclient.FromTunnel(r.Context()) || r.Header.Get(tunnelclient.ReplicaProbeHeader) != "1" {
				http.NotFound(rw, r)
				return
			}
			w.probes[i].Add(1)
			json.NewEncoder(rw).Encode(replicas.Copy{Host: w.rt.Host, Account: w.rt.Account, App: w.rt.App, Fleet: "home", Box: box, Incarnation: w.rt.ReplicaIncarnation, AssignmentRevision: w.rt.ReplicaRevision, BootID: boot, Generation: 1, Version: "v1", Digest: strings.Repeat("a", 64), State: "running", Healthy: true, WorkersDeclared: 2, WorkersRunning: i + 1})
			return
		}
		app.ServeHTTP(rw, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tunnelclient.Loop(ctx, tunnelclient.Config{URL: w.url, Name: "home/" + box, Token: box + "-token", Handler: handler, Logf: func(string, ...any) {}})
	}()
	var once sync.Once
	w.stops[i] = func() {
		once.Do(func() {
			cancel()
			w.hub.CloseChannel("home/" + box)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("tunnel did not stop")
			}
		})
	}
	replicaHostWait(t, "connected "+box, func() bool { return w.hub.State("home/"+box) == "connected" })
}

func (w *replicaTunnelWorld) ready(t *testing.T, n int) {
	t.Helper()
	replicaHostWait(t, "healthy copy set", func() bool {
		count := 0
		for _, c := range w.e.ReplicaSnapshots()[w.rt.Host].Copies {
			if c.Healthy {
				count++
			}
		}
		return count == n
	})
}
func (w *replicaTunnelWorld) get(t *testing.T) string {
	t.Helper()
	req, err := http.NewRequest("GET", w.url+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = w.rt.Host
	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("forward: %d %q %v", res.StatusCode, body, err)
	}
	if res.Header.Get("X-App-Box") != string(body) {
		t.Fatal("wrong app response")
	}
	return string(body)
}

func TestReplicaTwoBoxTunnelFailover(t *testing.T) {
	w := replicaTunnelFixture(t)
	calls := w.store.count(func() {
		w.ready(t, 2)
		for i := 0; i < 100; i++ {
			w.get(t)
		}
		if a, b := w.requests[0].Load(), w.requests[1].Load(); a != 50 || b != 50 {
			t.Fatalf("unbalanced %d/%d", a, b)
		}
		snapshot := w.e.ReplicaSnapshots()[w.rt.Host]
		if len(snapshot.Copies) != 2 || snapshot.Copies[0].WorkersRunning != 1 || snapshot.Copies[1].WorkersRunning != 2 || snapshot.Copies[0].WorkersDeclared != 2 {
			t.Fatalf("worker metadata: %+v", snapshot)
		}
		w.stops[0]()
		for i := 0; i < 30; i++ {
			if box := w.get(t); box != "box-b" {
				t.Fatalf("lost-box request reached %s", box)
			}
		}
		w.ready(t, 1)
		before := w.probes[0].Load()
		w.start(t, 0, "boot-a-return")
		// A new tunnel must earn new health even though its assignment is unchanged.
		for _, c := range w.e.ReplicaSnapshots()[w.rt.Host].Copies {
			if c.Box == "box-a" && c.Healthy {
				t.Fatal("reconnected copy inherited health")
			}
		}
		w.ready(t, 2)
		if w.probes[0].Load()-before < 2 {
			t.Fatal("readmission without two probes")
		}
		a, b := w.requests[0].Load(), w.requests[1].Load()
		for i := 0; i < 100; i++ {
			w.get(t)
		}
		if w.requests[0].Load()-a != 50 || w.requests[1].Load()-b != 50 {
			t.Fatal("return did not rebalance")
		}
	})
	if len(calls) != 0 {
		t.Fatalf("probes/forwarding touched bucket:%s", showCalls(calls))
	}
}

func TestReplicaReloadAndBindingRace(t *testing.T) {
	w := replicaTunnelFixture(t)
	w.ready(t, 2)
	ctx := context.Background()
	raw, _ := json.Marshal(FleetBinding{Host: w.rt.Host, Fleet: "home", Box: "box-a"})
	if _, err := w.store.Put(ctx, fleetBindingKey("home", w.rt.Host), raw, ""); err != nil {
		t.Fatal(err)
	}
	next := w.rt
	next.FleetBoxes = `["box-b"]`
	next.ReplicaRevision++
	if err := w.reg.PutForward(next); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ReconcileFleetBindings(ctx, w.store, w.reg); err != nil {
				t.Error(err)
			}
			if err := w.e.Reload(); err != nil {
				t.Error(err)
			}
		}()
	}
	w.stops[0]()
	w.start(t, 0, "removed-reconnect")
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("binding/reload deadlock")
	}
	got, err := w.reg.Get(w.rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	if got.FleetBoxes != next.FleetBoxes || got.FleetBox != "" || got.FleetLabel != "" || got.ReplicaRevision != next.ReplicaRevision {
		t.Fatalf("legacy binding overwrote set: %+v", got)
	}
	probesBefore := w.probes[0].Load()
	survivorProbes := w.probes[1].Load()
	before := w.requests[0].Load()
	for i := 0; i < 20; i++ {
		if box := w.get(t); box != "box-b" {
			t.Fatalf("removed member dispatched: %s", box)
		}
	}
	if w.requests[0].Load() != before {
		t.Fatal("removed member dialled")
	}
	replicaHostWait(t, "surviving probe cycles after shrink", func() bool { return w.probes[1].Load() >= survivorProbes+3 })
	if got := w.probes[0].Load(); got != probesBefore {
		t.Fatalf("removed box probed after shrink: %d -> %d", probesBefore, got)
	}
	snap := w.e.ReplicaSnapshots()[w.rt.Host]
	if len(snap.Copies) != 1 || snap.Copies[0].Box != "box-b" {
		t.Fatalf("removed probe retained: %+v", snap)
	}
}
