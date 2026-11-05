package edge

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/crypto/acme/autocert"
)

// DemoAPITestIngress owns two public ingresses and a separate console home.
// Package globals used by backhaul TLS are restored by cleanup; no parallel use.
type DemoAPITestIngress struct {
	t            *testing.T
	releases     release.Store
	ca           *e2eCA
	edges        [3]atomic.Pointer[Edge]
	regs         [3]*registry.Registry
	servers      [3]*httptest.Server
	consoleRoute registry.Route
	pub          ed25519.PublicKey
	key          []byte
	homeCalls    atomic.Int64
}

func NewDemoAPITestIngress(t *testing.T, consoleHandler http.Handler, releases release.Store) *DemoAPITestIngress {
	t.Helper()
	demoAPISettings(t)
	s := &DemoAPITestIngress{t: t, releases: releases, ca: newE2ECA(t)}
	if err := mintMeshKey(t.Context(), releases); err != nil {
		t.Fatal(err)
	}
	var err error
	s.key, _, err = loadMeshKeys(t.Context(), releases)
	if err != nil {
		t.Fatal(err)
	}
	priv, pub := testKeys(t)
	s.pub = pub
	shipSite(t, releases, "shop", "v1", map[string]string{
		"start.html": "<h1>Start</h1>", "start.md": "# Start\n", "index.html": "home",
		"_headers":   "/*\n  Cache-Control: public, max-age=3600\n",
		"_redirects": "/start /start.html 200\n/api/demo/* /start 302\n",
	})
	if err := release.Promote(t.Context(), releases, priv, release.OpsAccount, "shop", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(consoleHandler)
	t.Cleanup(backend.Close)
	s.consoleRoute = registry.Route{Host: demoAPIConsole, Kind: "instance", App: "console", Unit: "console.service", Addr: backend.Listener.Addr().String(), Status: "ready", Version: "v1"}
	for _, host := range []string{demoAPISite, demoAPIConsole} {
		s.ca.publish(t, releases, host)
	}
	for i := range s.edges {
		s.regs[i] = openReg(t)
		if err := s.regs[i].Upsert(registry.Route{Host: demoAPISite, Kind: "static", App: "shop", Channel: "canary/x", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		if i != 1 {
			if err := s.regs[i].Upsert(s.consoleRoute); err != nil {
				t.Fatal(err)
			}
		}
		e := s.boot(i)
		mirror := e.newCertMirror(autocert.DirCache(t.TempDir()))
		if err := mirror.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if i == 2 {
				s.homeCalls.Add(1)
			}
			s.edges[i].Load().ServeHTTP(w, r)
		}))
		server.EnableHTTP2 = true
		server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: mirror.wrapGetCertificate(func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return nil, errors.New("test certificate missing")
		})}
		server.StartTLS()
		t.Cleanup(server.Close)
		s.servers[i] = server
	}
	_, port, err := net.SplitHostPort(s.servers[2].Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	oldPort, oldCAs := backhaulPort, backhaulRootCAs
	backhaulPort, backhaulRootCAs = port, s.ca.pool
	t.Cleanup(func() { backhaulPort, backhaulRootCAs = oldPort, oldCAs })
	s.SetHome(true)
	return s
}

func (s *DemoAPITestIngress) boot(i int) *Edge {
	s.t.Helper()
	e, err := New(s.regs[i], nil)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(e.probers.Stop)
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	e.EnableStatic(s.releases, s.pub, filepath.Join(s.t.TempDir(), "static"))
	if e.staticLock != nil {
		s.t.Cleanup(func() { e.staticLock.Close() })
	}
	WithBoxLabel([]string{"local", "remote", "home"}[i])(e)
	e.ArmHomeMap()
	if err := e.Reload(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() {
		e.backhaulTransports.Range(func(_, v any) bool { v.(*http.Transport).CloseIdleConnections(); return true })
	})
	s.edges[i].Store(e)
	return e
}

func (s *DemoAPITestIngress) Client(ingress int, sourceAddr string) (*http.Client, string) {
	return s.ClientProtocol(ingress, sourceAddr, false)
}
func (s *DemoAPITestIngress) ClientProtocol(ingress int, sourceAddr string, h2 bool) (*http.Client, string) {
	s.t.Helper()
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(sourceAddr)}, Timeout: 5 * time.Second}
	tr := &http.Transport{ForceAttemptHTTP2: h2, DisableCompression: true, ExpectContinueTimeout: time.Second,
		TLSClientConfig: &tls.Config{RootCAs: s.ca.pool, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != demoAPISite+":443" {
				return nil, errors.New("client permits only the site origin")
			}
			return dialer.DialContext(ctx, network, s.servers[ingress].Listener.Addr().String())
		},
	}
	s.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, "https://" + demoAPISite
}

func (s *DemoAPITestIngress) VerifyRequest(r *http.Request) bool {
	xff := r.Header.Values("X-Forwarded-For")
	return r.Host == demoAPIConsole && len(xff) == 1 && edgeproof.Verify(s.key, nil, r.Host, xff[0], r.Header.Get(edgeproof.Header), time.Now())
}
func (s *DemoAPITestIngress) SetKey(i int, key []byte) {
	m := s.edges[i].Load().homes.Load()
	m.keyMu.Lock()
	m.keyCurrent, m.keyNext = key, nil
	m.keyMu.Unlock()
}
func (s *DemoAPITestIngress) RestoreKey(i int) { s.SetKey(i, s.key) }
func (s *DemoAPITestIngress) SetHome(present bool) {
	body := `{"v":1,"box":"home","eip":"127.0.0.1","hosts":{}}`
	if present {
		body = `{"v":1,"box":"home","eip":"127.0.0.1","hosts":{"console.example.com":{"role":"home"}}}`
	}
	putJSON(s.t, s.releases, "control/edges/home.json", body)
	for i := range s.edges {
		refreshHomeMap(s.t, s.edges[i].Load().homes.Load())
	}
}
func (s *DemoAPITestIngress) ConsoleRoute(i int, present bool) {
	var err error
	if present {
		err = s.regs[i].Upsert(s.consoleRoute)
	} else {
		err = s.regs[i].Delete(demoAPIConsole)
	}
	if err != nil {
		s.t.Fatal(err)
	}
	s.Reload(i)
}
func (s *DemoAPITestIngress) Reload(i int) {
	if err := s.edges[i].Load().Reload(); err != nil {
		s.t.Fatal(err)
	}
}
func (s *DemoAPITestIngress) Disable(i int) {
	s.t.Setenv("CARLOS_DEMO_API_ORIGIN", "")
	s.t.Setenv("CARLOS_DEMO_API_CONSOLE_ORIGIN", "")
	s.boot(i)
}
func (s *DemoAPITestIngress) SecondHop(r *http.Request) {
	r.Header.Set(hopHeader, "1")
	r.Header.Set(hopAuthHeader, signHop(s.key, demoAPISite, time.Now()))
	r.Header.Set("X-Forwarded-For", "127.0.0.2")
}
func (s *DemoAPITestIngress) HomeCalls() int64 { return s.homeCalls.Load() }
