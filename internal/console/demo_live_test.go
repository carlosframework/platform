package console

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"github.com/carlosframework/platform/internal/demo"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// A local process stands in for root's arm64 launcher on this amd64 test host.
// Requests still cross the real hub, tunnel, fleet edge and generation proxy.
type demoLiveProcess struct{ socket, version string }

func (p *demoLiveProcess) ServeHTTP(w http.ResponseWriter, r *http.Request, _ registry.Route, h http.Handler) bool {
	h.ServeHTTP(w, r)
	return true
}
func (*demoLiveProcess) RetireExcept(map[string]bool) {}
func (*demoLiveProcess) AdmitHeldLeg(context.Context, registry.Route) (edge.HeldLeg, error) {
	return nil, errors.New("no held streams")
}
func (*demoLiveProcess) HeldAdmissible(string) bool        { return false }
func (*demoLiveProcess) SetHeldWakeHook(func(string))      {}
func (*demoLiveProcess) GenerationsOn() bool               { return true }
func (p *demoLiveProcess) AppSocket(string) (string, bool) { return p.socket, true }
func (p *demoLiveProcess) ServingGen(string) (edge.GenInfo, bool) {
	return edge.GenInfo{Socket: p.socket, N: 1, Build: p.version}, true
}
func (*demoLiveProcess) CacheGen(string) (uint64, bool)    { return 1, true }
func (*demoLiveProcess) OnGenRetired(func(string, string)) {}

func TestDemoUsesRealReleasePathGET(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	t.Setenv("CARLOS_DEMO_EDGE_PROTECTIONS", "1")
	t.Setenv("CARLOS_DEMO_DOMAIN", s.cfg.Demo.Domain)
	t.Setenv("CARLOS_DEMO_ACCOUNT", s.cfg.Demo.Account)
	t.Setenv("CARLOS_DEMO_FLEET", s.cfg.Demo.Fleet)
	t.Setenv("CARLOS_TUNNEL_HOST", "127.0.0.1")
	t.Setenv("CARLOS_FLEET", "")
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	pointer, err := release.Channel(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, j.Account, j.App, "edge")
	if err != nil {
		t.Fatal(err)
	}
	m, raw, err := release.GetManifestRaw(t.Context(), s.cfg.Releases, j.Account, j.App, pointer.Version)
	if err != nil {
		t.Fatal(err)
	}
	artifact := m.Artifacts["linux-arm64"]
	bytes, _, err := s.cfg.Releases.Get(t.Context(), release.ArtifactKey(j.Account, j.App, pointer.Version, artifact.File))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bytes)
	if hex.EncodeToString(sum[:]) != artifact.SHA256 {
		t.Fatal("download differs from canonical manifest")
	}
	opt := t.TempDir()
	if err = release.StageArtifact(opt, j.Account, pointer.Version, j.App, bytes); err != nil {
		t.Fatal(err)
	}
	if err = release.StageManifest(opt, j.Account, pointer.Version, j.App, raw); err != nil {
		t.Fatal(err)
	}
	staged, _ := release.RetainedStagedOn("linux-arm64", opt, j.Account, j.App, pointer.Version)
	if staged == nil || staged.Digest != out.BinarySHA256 {
		t.Fatalf("staged digest: %+v", staged)
	}
	if err = release.PointLive(context.Background(), nil, opt, j.Host, j.Account, pointer.Version, j.App); err != nil {
		t.Fatal(err)
	}
	version, err := release.LiveVersion(opt, j.Host)
	if err != nil {
		t.Fatal(err)
	}
	hubReg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer hubReg.Close()
	boxReg, err := registry.Open(filepath.Join(t.TempDir(), "box.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer boxReg.Close()
	hubCfg := provision.ReconcileConfig{Region: "home", DataDir: t.TempDir(), FleetOwners: func() (map[string]string, error) { return map[string]string{j.Fleet: j.Account}, nil }}
	if err = provision.Reconcile(t.Context(), s.cfg.Releases, hubReg, hubCfg); err != nil {
		t.Fatal(err)
	}
	policies := provision.NewPolicyCache(nil)
	if err = provision.Reconcile(t.Context(), s.cfg.Releases, boxReg, provision.ReconcileConfig{Region: "fleet/" + j.Fleet, FleetBox: j.Box, DataDir: t.TempDir(), ReleasePub: s.cfg.ReleasePub, Policies: policies}); err != nil {
		t.Fatal(err)
	}
	for _, reg := range []*registry.Registry{hubReg, boxReg} {
		row, err := reg.Get(j.Host)
		if err != nil || row == nil || row.DemoID != d.ID {
			t.Fatalf("descriptor: %+v %v", row, err)
		}
	}
	local, err := boxReg.Get(j.Host)
	if err != nil {
		t.Fatal(err)
	}
	if err = policies.AssertDemoRoute(s.cfg.Demo, *local, false, time.Now()); err != nil {
		t.Fatalf("agent policy gate: %v", err)
	}
	if err = domains.Reconcile(t.Context(), s.cfg.Releases, boxReg, domains.Config{AppsDomain: "apps.example.com"}); err != nil {
		t.Fatal(err)
	}
	if row, err := boxReg.Get(j.App + "." + j.Account + ".apps.example.com"); err != nil || row != nil {
		t.Fatalf("ordinary canonical alias minted: %+v %v", row, err)
	}
	dir, err := os.MkdirTemp(os.Getenv("TMPDIR"), "demo-live-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	db, err := sql.Open("sqlite", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TABLE state(value INTEGER); INSERT INTO state VALUES(42)`); err != nil {
		t.Fatal(err)
	}
	process := &demoLiveProcess{socket: filepath.Join(dir, "app.sock"), version: version}
	listener, err := net.Listen("unix", process.socket)
	if err != nil {
		t.Fatal(err)
	}
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Host != j.Host || r.URL.Path != "/" {
			http.Error(w, "unexpected request", 400)
			return
		}
		var value int
		if err := db.QueryRow(`SELECT value FROM state`).Scan(&value); err != nil {
			http.Error(w, "database error", 500)
			return
		}
		if value != 42 {
			http.Error(w, "database changed", 500)
			return
		}
		w.Write([]byte("shop"))
	})}
	served := make(chan struct{})
	go func() { defer close(served); _ = app.Serve(listener) }()
	defer func() { app.Close(); <-served }()
	box, err := edge.New(boxReg, process)
	if err != nil {
		t.Fatal(err)
	}
	// This release-path fixture supplies an already-admitted resident. The
	// serving-stream and durable counter contracts have separate witnesses.
	counter := new(demoLiveCounter)
	box.SetDemoBoxLabel(j.Box)
	box.SetDemoTraffic(counter, func(rt registry.Route, now time.Time) bool {
		return rt.DemoID == d.ID && rt.DemoLifetime == j.Lifetime && rt.DemoExpiresAt > now.Unix()
	})
	hub, err := edge.New(hubReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	tunnels := edge.NewTunnelHub("127.0.0.1", nil)
	hub.EnableTunnels(tunnels)
	if err = hub.Reload(); err != nil {
		t.Fatal(err)
	}
	httpHub := httptest.NewServer(hub)
	defer httpHub.Close()
	tlsHub := httptest.NewTLSServer(hub)
	defer tlsHub.Close()
	ctx, cancel := context.WithCancel(t.Context())
	joined := make(chan struct{})
	connected := make(chan struct{}, 1)
	go func() {
		defer close(joined)
		tunnelclient.Loop(ctx, tunnelclient.Config{URL: httpHub.URL, Name: j.Fleet + "/" + j.Box, Token: "worker-token", Handler: box, OnState: func(state string) {
			if state == tunnelclient.StateConnected {
				select {
				case connected <- struct{}{}:
				default:
				}
			}
		}, Logf: func(string, ...any) {}})
	}()
	defer func() { cancel(); <-joined }()
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("fleet tunnel did not connect")
	}
	// The client reports connected after the 101, before the hub necessarily
	// publishes its HTTP/2 channel. Wait for the state the GET actually uses.
	registered, stopWaiting := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopWaiting()
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for tunnels.State(j.Fleet+"/"+j.Box) != "connected" {
		select {
		case <-registered.Done():
			t.Fatal("fleet tunnel did not register at the hub")
		case <-poll.C:
		}
	}
	transport := tlsHub.Client().Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.TLSClientConfig.ServerName = "example.com" // httptest certificate, HTTP Host remains the exact demo host
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, tlsHub.Listener.Addr().String())
	}
	s.demoTransport = transport
	if ok, err := s.demoReady(t.Context(), d, version); err != nil || !ok {
		t.Fatalf("exact demo GET not live: %v %v", ok, err)
	}
	if counter.requests.Load() != 1 {
		t.Fatal("readiness did not cross resident admission")
	}
	if ok, err := s.demoReady(t.Context(), d, "v0.0.0-demo.2"); err != nil || ok {
		t.Fatalf("wrong version ready: %v %v", ok, err)
	}
	if err = s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "published" {
		t.Fatalf("publication not completed: %s %v", row.State, err)
	}
	if _, err = os.Stat(out.BinaryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("terminal spool not removed: %v", err)
	}
	status := httptest.NewRequest("GET", "/api/demo/jobs/"+j.ID, nil)
	status.RemoteAddr = "192.0.2.1:1000"
	status.SetPathValue("jobID", j.ID)
	w := httptest.NewRecorder()
	s.handleDemoStatus(w, status)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"live"`) || !strings.Contains(w.Body.String(), j.Host) {
		t.Fatalf("live status: %d %s", w.Code, w.Body.String())
	}
	// A failed update retains the signed current pointer and local SQLite value.
	current, err := s.store.demoByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.enqueueDemo(t.Context(), current, demoJobSource())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.pickupDemo(t.Context(), next.ID, next.Attempt, next.Fleet, next.Box); err != nil {
		t.Fatal(err)
	}
	nextRow, err := s.readDemoJob(t.Context(), next.ID)
	if err != nil {
		t.Fatal(err)
	}
	empty := sha256.Sum256(nil)
	failed := demobuild.Result{JobID: next.ID, Attempt: next.Attempt, SourceSHA256: next.SourceSHA256, BundleSHA256: next.BundleSHA256, BinarySHA256: hex.EncodeToString(empty[:]), Diagnostics: []demobuild.Diagnostic{{File: "main.go", Line: 1, Message: "invalid source"}}}
	if err = s.storeDemoResult(t.Context(), nextRow.Job, failed, nil); err != nil {
		t.Fatal(err)
	}
	after, err := release.Channel(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, j.Account, j.App, "edge")
	if err != nil || after.Version != version {
		t.Fatalf("failed build changed current version: %+v %v", after, err)
	}
	var value int
	if err = db.QueryRow(`SELECT value FROM state`).Scan(&value); err != nil || value != 42 {
		t.Fatalf("failed build changed database: %d %v", value, err)
	}
	if ok, err := s.demoReady(t.Context(), d, version); err != nil || !ok {
		t.Fatalf("previous version stopped: %v %v", ok, err)
	}
}

func TestDemoPublishReadinessRefusesRedirectAndErrors(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	for _, code := range []int{200, 204, 301, 302, 404, 500} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			count := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count++
				w.Header().Set("Location", "https://example.com/escape")
				w.Header().Set("X-Carlos-Version", "v0.0.0-demo.1")
				w.WriteHeader(code)
			}))
			defer server.Close()
			transport := server.Client().Transport.(*http.Transport).Clone()
			defer transport.CloseIdleConnections()
			transport.TLSClientConfig.ServerName = "example.com" // httptest certificate, HTTP Host remains the exact demo host
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
			}
			s.demoTransport = transport
			ready, err := s.demoReady(t.Context(), d, "v0.0.0-demo.1")
			if err != nil || ready != (code >= 200 && code < 300) || count != 1 {
				t.Fatalf("readiness=%v err=%v GETs=%d", ready, err, count)
			}
		})
	}
}

type demoLiveCounter struct{ requests atomic.Int64 }

func (c *demoLiveCounter) Admit(context.Context, demo.TrafficIdentity) error {
	c.requests.Add(1)
	return nil
}
func (c *demoLiveCounter) DebitBytes(_ context.Context, _ demo.TrafficIdentity, n int64) (int64, error) {
	return n, nil
}
