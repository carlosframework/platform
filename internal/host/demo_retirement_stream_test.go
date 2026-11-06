package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/provision"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/net/websocket"
)

type retirementReadStore struct {
	release.Store
	reads atomic.Int32
}

func (s *retirementReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.reads.Add(1)
	return s.Store.Get(ctx, key)
}

func TestDemoRetirementStreamFailureIsolation(t *testing.T) {
	for _, ready := range []bool{false, true} {
		t.Run(fmt.Sprint(ready), func(t *testing.T) { testDemoRetirementStream(t, ready, false, false) })
	}
}
func TestDemoRetirementSlowStream(t *testing.T) { testDemoRetirementStream(t, true, true, false) }
func TestDemoServingStreamRefusalStillRetires(t *testing.T) {
	testDemoRetirementStream(t, true, false, true)
}
func testDemoRetirementStream(t *testing.T, builderReady, slow, refusedControl bool, movedFault ...string) {
	t.Setenv("CARLOS_DEMO_ACCOUNT", "shop")
	t.Setenv("CARLOS_DEMO_FLEET", "demo")
	t.Setenv("CARLOS_DEMO_DOMAIN", "example.com")

	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	store := &retirementReadStore{Store: release.NewDirStore(t.TempDir())}
	cfg := demo.Config{EdgeProtections: true, Account: "shop", Fleet: "demo", Domain: "example.com", BuildConcurrency: 1}
	var wires [][]byte
	var ids []string
	retirementCount := 2
	if slow {
		retirementCount = demobuild.QueueLimit + 5
	}
	for range retirementCount {
		id, _ := demo.NewIdentity(rand.Reader)
		d := demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: time.Now().Add(-time.Hour).Unix()}
		r := demobuild.Retirement{Demo: d, Account: "shop", App: id.App, Fleet: "demo", Box: "box", Tombstone: d.ExpiresAt}
		wire, err := demobuild.SignRetirement(key, r)
		if err != nil {
			t.Fatal(err)
		}
		wires = append(wires, wire)
		ids = append(ids, id.ID)
		if _, err := store.Put(t.Context(), release.AppPrefix("shop", id.App)+"demo-retire.json", wire, ""); err != nil {
			t.Fatal(err)
		}
		if err := release.TrashApp(t.Context(), store, "shop", id.App, "expiry", time.Unix(d.ExpiresAt, 0)); err != nil {
			t.Fatal(err)
		}
		if err := reg.Upsert(registry.Route{Host: d.Host, Kind: "instance", Hibernate: true, Provisioned: true, Socket: provision.NestedSocket(d.Host), Account: "shop", App: id.App, Region: "fleet/demo", Assigned: time.Now().UTC().Format(time.RFC3339Nano), FleetBox: "box", DemoID: d.ID, DemoHost: d.Host, DemoLifetime: d.Lifetime, DemoExpiresAt: d.ExpiresAt}); err != nil {
			t.Fatal(err)
		}
	}
	act := activator.New(activator.Config{}, nil, nil)
	defer act.Shutdown(context.Background())
	front, err := edge.New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	releasePurge := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(releasePurge) })
	var failed, completed atomic.Int32
	completedRetirement := make(chan struct{}, retirementCount)
	reached := make(chan struct{}, retirementCount*2)
	traffic, err := openDemoTraffic(filepath.Join(t.TempDir(), "demo-traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer traffic.Close()
	front.SetDemoTraffic(traffic, func(registry.Route, time.Time) bool { return false })
	w := &demoWorker{traffic: traffic, stopTraffic: front.StopDemoTraffic, reg: reg, store: store, data: release.NewDirStore(t.TempDir()), cfg: cfg, pub: pub, box: "box", credentials: func() (string, string, bool) { return "demo/box", "token", true },
		purge: func(ctx context.Context, in instancectl.DemoPurgeRequest) error {
			row, err := reg.Get(in.Demo.Host)
			if err != nil || row == nil || !registry.IsHold(row.Status) {
				t.Errorf("root called before hold: %+v %v", row, err)
				return demo.ErrPolicy
			}
			if err := front.Reload(); err != nil {
				t.Error(err)
				return err
			}
			if front.Allowed(row.Host) {
				t.Error("expired route served while cleanup pending")
			}
			req := httptest.NewRequest("GET", "http://"+row.Host+"/", nil)
			out := httptest.NewRecorder()
			if !act.ServeHTTP(out, req, *row, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("expired route reached app") })) || out.Code != 503 {
				t.Errorf("activator accepted expired route: %d", out.Code)
			}
			if slow {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) <= 30*time.Second {
					t.Error("retirement budget does not exceed root wait")
				}
				select {
				case <-releasePurge:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if in.Demo.ID == ids[0] {
				failed.Add(1)
				return errors.New("cgroup populated")
			}
			return nil
		},
		acknowledge: func(context.Context, []byte) error { return nil }, complete: func(context.Context, []byte) error { completed.Add(1); completedRetirement <- struct{}{}; return nil }, notify: func() { reached <- struct{}{} }}
	w.readiness = func(ctx context.Context) (demobuild.WorkerReady, error) {
		if !builderReady {
			<-ctx.Done()
			return demobuild.WorkerReady{}, ctx.Err()
		}
		return demobuild.WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", Slots: 1, BundleSHA256: strings.Repeat("b", 64)}, nil
	}
	if builderReady {
		w.ready, _ = w.readiness(t.Context())
	}
	jobID, _ := demobuild.NewJobID()
	jobDemo, _ := demo.NewIdentity(rand.Reader)
	jobWire, err := demobuild.SignJob(key, demobuild.Job{ID: jobID, DemoID: jobDemo.ID, Account: "shop", App: jobDemo.App, Host: jobDemo.Name + ".example.com", Lifetime: "life", Fleet: "demo", Box: "box", SourceSHA256: strings.Repeat("a", 64), BundleSHA256: strings.Repeat("b", 64), Generation: 1, Attempt: 1, Deadline: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	picked := make(chan struct{}, 2)
	w.pickup = func(context.Context, demobuild.Job) ([]byte, error) {
		picked <- struct{}{}
		return nil, errors.New("stop at pickup")
	}
	var moved []byte
	if len(movedFault) > 0 {
		prior, _ := democlaim.SignMoved(key, []democlaim.Moved{{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "shop.example.com", TargetHost: "shop.bab.apps.example.com", ExpiresAt: time.Now().Add(time.Hour).Unix()}})
		if err := reg.CompareDemoMoved(nil, prior); err != nil {
			t.Fatal(err)
		}
		defer func() {
			got, err := reg.DemoMoved()
			if err != nil || !bytes.Equal(got, prior) {
				t.Error("moved fault replaced prior mapping", err)
			}
		}()
		moved = []byte(`{}`)
		if movedFault[0] == "monotonic" {
			moved, _ = democlaim.SignMoved(key, []democlaim.Moved{})
		}
	}
	server := httptest.NewServer(interactive.NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		var ready demobuild.WorkerReady
		if websocket.JSON.Receive(ws, &ready) != nil {
			return
		}
		if builderReady {
			for !ready.Valid() {
				if websocket.JSON.Receive(ws, &ready) != nil {
					return
				}
			}
		}
		if len(moved) > 0 {
			_ = websocket.JSON.Send(ws, demobuild.StreamMessage{Moved: moved})
		}
		if refusedControl {
			// A rejected envelope and a missing initialized counter must not
			// prevent the same message's retirement or later stream work.
			for _, control := range []demo.ServingControl{
				{Revision: 1, Probe: 0},
				{Revision: 1, Probe: ready.ServingProbe, ValidUntil: time.Now().Add(30 * time.Second).Unix(), Enabled: true, Demos: []demo.ServingDemo{{Identity: demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}, Caps: demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}, ExpiresAt: time.Now().Add(time.Hour).Unix()}}},
			} {
				if websocket.JSON.Send(ws, demobuild.StreamMessage{Serving: &control, Retirement: wires[1]}) != nil {
					return
				}
			}
		}
		if err := websocket.JSON.Send(ws, demobuild.StreamMessage{Serving: &demo.ServingControl{Enabled: true, Revision: 2, Probe: ready.ServingProbe, ValidUntil: time.Now().Add(30 * time.Second).Unix(), Demos: []demo.ServingDemo{{Identity: demo.TrafficIdentity{ID: jobDemo.ID, Host: jobDemo.Name + ".example.com", Lifetime: "life"}, Caps: demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}, ExpiresAt: time.Now().Add(time.Hour).Unix(), Initialize: true}}}}); err != nil {
			return
		}
		for range 3 {
			for _, wire := range wires {
				if websocket.JSON.Send(ws, demobuild.StreamMessage{Retirement: wire}) != nil {
					return
				}
			}
		}
		_ = websocket.JSON.Send(ws, demobuild.StreamMessage{Reconcile: true, Job: jobWire})
		var b []byte
		_ = websocket.Message.Receive(ws, &b)
	}))
	defer server.Close()
	w.base = server.URL
	// Reconnect uses the same backoff state and must not re-read either receipt.
	for attempt := 0; attempt < 2; attempt++ {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- w.Connect(ctx) }()
		if slow && attempt == 0 {
			select {
			case <-picked:
			case <-time.After(15 * time.Second):
				t.Error("slow retirement blocked job pickup")
			}
			releaseOnce.Do(func() { close(releasePurge) })
		}
		// One hold + removal notification for the healthy demo, one for the failed
		// demo, and the final stream hint on the first connection.
		want := 1
		if attempt == 0 {
			want = retirementCount * 2
		}
		for range want {
			select {
			case <-reached:
			case err := <-done:
				cancel()
				t.Fatalf("stream stopped at failed retirement: %v", err)
			case <-time.After(15 * time.Second):
				cancel()
				<-done
				t.Fatal("stream did not pass failed retirement")
			}
		}
		if builderReady && !(slow && attempt == 0) {
			select {
			case <-picked:
			case <-time.After(time.Second):
				t.Error("failed retirement blocked build pickup")
			}
		}
		if attempt == 0 {
			for range retirementCount - 1 {
				select {
				case <-completedRetirement:
				case <-time.After(5 * time.Second):
					cancel()
					<-done
					t.Fatal("counter purge did not complete")
				}
			}
		}
		cancel()
		<-done
		if w.buildReady().Valid() {
			t.Fatal("readiness retained after disconnect")
		}
	}
	if !builderReady && len(picked) != 0 {
		t.Fatal("unready worker picked a build")
	}
	if failed.Load() != 1 || completed.Load() != int32(retirementCount-1) {
		t.Fatalf("failed=%d completed=%d", failed.Load(), completed.Load())
	}
	if store.reads.Load() != int32(retirementCount*2) {
		t.Fatalf("receipt/tombstone re-read inside backoff: %d", store.reads.Load())
	}
	w.notify = nil
	// Advance the delivery clock across each retry boundary without sleeping.
	for i, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		next := w.retirements[ids[0]].next
		before := store.reads.Load()
		w.deliverDemoRetirement(t.Context(), wires[0], next.Add(-time.Nanosecond))
		if store.reads.Load() != before {
			t.Fatal("bucket read before backoff")
		}
		w.deliverDemoRetirement(t.Context(), wires[0], next)
		if store.reads.Load() != before+2 || failed.Load() != int32(i+2) || w.retirements[ids[0]].delay != want {
			t.Fatalf("backoff step %d: reads=%d failed=%d retry=%+v", i, store.reads.Load(), failed.Load(), w.retirements[ids[0]])
		}
	}
}

func TestDemoConnectClearsReadiness(t *testing.T) {
	ready := demobuild.WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", Slots: 1, BundleSHA256: strings.Repeat("b", 64)}
	first := make(chan demobuild.WorkerReady, 1)
	server := httptest.NewServer(interactive.NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		var got demobuild.WorkerReady
		if websocket.JSON.Receive(ws, &got) == nil {
			first <- got
		}
	}))
	defer server.Close()
	w := &demoWorker{base: server.URL, box: "box", ready: ready, cfg: demo.Config{Fleet: "demo", BuildConcurrency: 1}, credentials: func() (string, string, bool) { return "demo/box", "token", true }, readiness: func(ctx context.Context) (demobuild.WorkerReady, error) {
		<-ctx.Done()
		return demobuild.WorkerReady{}, ctx.Err()
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_ = w.Connect(ctx)
	select {
	case got := <-first:
		if got.Valid() {
			t.Error("stale readiness advertised before probe")
		}
	default:
		t.Fatal("no heartbeat")
	}
	if w.buildReady().Valid() {
		t.Error("readiness retained after disconnect")
	}
	w.ready = ready
	w.credentials = func() (string, string, bool) { return "", "", false }
	_ = w.Connect(ctx)
	if w.buildReady().Valid() {
		t.Error("failed dial retained readiness")
	}
}

func TestDemoMovedFaultStillServesAndRetires(t *testing.T) {
	for _, fault := range []string{"signature", "monotonic"} {
		t.Run(fault, func(t *testing.T) {
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			testDemoRetirementStream(t, true, false, false, fault)
			if n := strings.Count(logs.String(), "agent: demo moved: "); n != 1 {
				t.Fatalf("repeated fault across reconnect logged %d times, want 1", n)
			}
		})
	}
}
