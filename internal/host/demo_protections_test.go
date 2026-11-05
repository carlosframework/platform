package host

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// The console integration test starts this test binary on the development
// machine. Only root compilation, launch and deletion are substituted. The
// worker, authenticated stream, counters and edge are the production code.
func TestDemoProtectionsWorkerProcess(t *testing.T) {
	path := os.Getenv("CARLOS_DEMO_TEST_WORKER")
	if path == "" {
		t.Skip("subprocess helper for console protection integration")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Config                                                 demo.Config
		Pub                                                    ed25519.PublicKey
		Base, Registry, Traffic, Store, Data, Process, Address string
		Hubs                                                   []string
		Binaries                                               []string
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(c.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	traffic, err := openDemoTraffic(c.Traffic)
	if err != nil {
		t.Fatal(err)
	}
	defer traffic.Close()
	process := &demoProtectionProcess{path: c.Process}
	front, err := edge.New(reg, process)
	if err != nil {
		t.Fatal(err)
	}
	store := &demoProtectionStore{Store: release.NewDirStore(c.Store)}
	w := &demoWorker{cfg: c.Config, pub: c.Pub, box: "box", base: c.Base, reg: reg, traffic: traffic, store: store, data: release.NewDirStore(c.Data), http: &http.Client{Timeout: 15 * time.Second}, credentials: func() (string, string, bool) { return c.Config.Fleet + "/box", "worker-token", true }}
	w.stopTraffic = front.StopDemoTraffic
	w.serving.cancel = front.CancelDemoResponses
	front.SetDemoBoxLabel("box")
	front.SetDemoTraffic(traffic, w.demoServingAllowed, w.demoServingGate())
	w.notify = func() {
		if err := front.Reload(); err != nil {
			t.Error(err)
		}
	}
	w.pickup = w.pickupHTTP
	w.acknowledge = w.acknowledgeDemoHTTP
	w.complete = func(ctx context.Context, wire []byte) error { return w.acknowledgeDemoPhaseHTTP(ctx, wire, true) }
	w.readiness = func(context.Context) (demobuild.WorkerReady, error) {
		return demobuild.WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", Slots: 1, BundleSHA256: strings.Repeat("a", 64)}, nil
	}
	w.build = func(ctx context.Context, wire []byte, src io.Reader) (demobuild.BuildOutput, error) {
		j, err := demobuild.VerifyJob(c.Pub, wire, time.Now())
		if err != nil {
			return demobuild.BuildOutput{}, err
		}
		lock, err := demobuild.DefaultLock()
		if err != nil {
			return demobuild.BuildOutput{}, err
		}
		source, _, err := demobuild.ValidateSource(src, lock)
		if err != nil || source.SHA256 != j.SourceSHA256 {
			return demobuild.BuildOutput{}, errors.New("source mismatch")
		}
		if j.Generation < 1 || j.Generation > uint64(len(c.Binaries)) {
			return demobuild.BuildOutput{}, errors.New("unexpected generation")
		}
		b, err := os.ReadFile(c.Binaries[j.Generation-1])
		return demobuild.BuildOutput{Binary: b}, err
	}
	// The parent stops the fixture before allowing purge. Root's own deletion
	// and cgroup checks remain covered by the separate kernel witness.
	w.purge = func(ctx context.Context, in instancectl.DemoPurgeRequest) error {
		if _, err := os.Stat(filepath.Join(c.Data, "allow-purge")); err != nil {
			return err
		}
		row, err := reg.Get(in.Demo.Host)
		if err != nil || row == nil || !registry.IsHold(row.Status) {
			return errors.New("purge before hold")
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(filepath.Join(c.Data, "shop.db") + suffix); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = w.Connect(ctx) }()
	defer func() { cancel(); <-done }()
	var connected atomic.Int32
	for _, base := range c.Hubs {
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			tunnelclient.Loop(ctx, tunnelclient.Config{URL: base, Name: c.Config.Fleet + "/box", Token: "worker-token", Handler: front, OnState: func(state string) {
				if state == tunnelclient.StateConnected {
					connected.Add(1)
				}
			}, Logf: func(string, ...any) {}})
		}()
		defer func() { cancel(); <-finished }()
	}
	admin := httptest.NewServer(http.HandlerFunc(func(dst http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reload":
			w.notify()
			dst.WriteHeader(204)
		case "/state":
			w.serving.mu.Lock()
			ack := w.serving.ack
			w.serving.mu.Unlock()
			var requests, bodyBytes int64
			if err := traffic.db.QueryRowContext(r.Context(), `SELECT coalesce(sum(requests),0),coalesce(sum(body_bytes),0) FROM demo_traffic`).Scan(&requests, &bodyBytes); err != nil {
				http.Error(dst, err.Error(), 503)
				return
			}
			_ = json.NewEncoder(dst).Encode(map[string]any{"requests": requests, "bytes": bodyBytes, "ack": ack, "tunnels": connected.Load(), "store_calls": store.calls.Load()})
		default:
			http.NotFound(dst, r)
		}
	}))
	defer admin.Close()
	if err = os.WriteFile(c.Address, []byte(admin.URL), 0600); err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
}

type demoProtectionProcess struct{ path string }

func (p *demoProtectionProcess) ServeHTTP(w http.ResponseWriter, r *http.Request, _ registry.Route, h http.Handler) bool {
	h.ServeHTTP(w, r)
	return true
}
func (*demoProtectionProcess) RetireExcept(map[string]bool) {}
func (*demoProtectionProcess) AdmitHeldLeg(context.Context, registry.Route) (edge.HeldLeg, error) {
	return nil, errors.New("no held streams")
}
func (*demoProtectionProcess) HeldAdmissible(string) bool   { return false }
func (*demoProtectionProcess) SetHeldWakeHook(func(string)) {}
func (*demoProtectionProcess) GenerationsOn() bool          { return true }
func (p *demoProtectionProcess) AppSocket(host string) (string, bool) {
	g, ok := p.ServingGen(host)
	return g.Socket, ok
}
func (p *demoProtectionProcess) ServingGen(string) (edge.GenInfo, bool) {
	var g edge.GenInfo
	b, err := os.ReadFile(p.path)
	if err != nil {
		return g, false
	}
	err = json.Unmarshal(b, &g)
	return g, err == nil
}
func (p *demoProtectionProcess) CacheGen(host string) (uint64, bool) {
	g, ok := p.ServingGen(host)
	return g.N, ok
}
func (*demoProtectionProcess) OnGenRetired(func(string, string)) {}

// Count every release-store operation, including streaming source reads.
type demoProtectionStore struct {
	release.Store
	calls atomic.Int64
}

func (s *demoProtectionStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.calls.Add(1)
	return s.Store.Get(ctx, key)
}
func (s *demoProtectionStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	s.calls.Add(1)
	return release.OpenObjectStreaming(ctx, s.Store, key)
}
func (s *demoProtectionStore) Put(ctx context.Context, key string, b []byte, tag string) (string, error) {
	s.calls.Add(1)
	return s.Store.Put(ctx, key, b, tag)
}
func (s *demoProtectionStore) Delete(ctx context.Context, key string) error {
	s.calls.Add(1)
	return s.Store.Delete(ctx, key)
}
func (s *demoProtectionStore) List(ctx context.Context, key string) ([]string, error) {
	s.calls.Add(1)
	return s.Store.List(ctx, key)
}
func (s *demoProtectionStore) ListDirs(ctx context.Context, key string) ([]string, error) {
	s.calls.Add(1)
	return s.Store.ListDirs(ctx, key)
}
