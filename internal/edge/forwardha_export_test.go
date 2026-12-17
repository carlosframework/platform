package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/registry"
)

// The forward scene (forwardha_test.go) for forwardha_wiring_test.go, the
// guard test that drives the real activator through the real edge. It must
// be package edge_test, because the activator imports this package; these
// names exist only in this package's test build.

// HAForwardHost is the born-HA host both boxes of the scene serve.
const HAForwardHost = fwHost
const HAForwardOtherHost = fwAssetHost

// HAForwardHolder is the holder box's ref in the scene.
const HAForwardHolder = "betty"

// HAForwardScene is a forward scene whose forwarding box (annie) runs act,
// with every forward dial counted at the dial seam.
type HAForwardScene struct {
	x     *fwScene
	dials atomic.Int64
	stall atomic.Bool
}

// NewHAForwardScene is newFwScene with act as annie's activator.
func NewHAForwardScene(t *testing.T, act Activator) *HAForwardScene {
	t.Helper()
	s := &HAForwardScene{x: newFwScene(t, fwOpts{aAct: act})}
	addr := s.x.b.tlsAddr
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		s.dials.Add(1)
		if s.stall.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	t.Cleanup(func() { forwardDial = old })
	return s
}

// Dials is the number of forward dials to the holder so far.
func (s *HAForwardScene) Dials() int64 { return s.dials.Load() }

// Get is one visitor GET of path on HAForwardHost through annie.
func (s *HAForwardScene) Get(path string) (status int, retryAfter, body string, err error) {
	return s.GetContext(context.Background(), path)
}

func (s *HAForwardScene) GetContext(ctx context.Context, path string) (status int, retryAfter, body string, err error) {
	return s.GetHostContext(ctx, fwHost, path)
}

func (s *HAForwardScene) GetHostContext(ctx context.Context, host, path string) (status int, retryAfter, body string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		return 0, "", "", err
	}
	resp, err := s.x.a.client.Do(req)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Retry-After"), string(b), err
}

// HolderDown is the holder box gone: its door's listener closed and its
// connections cut, and annie's idle forward connections dropped. With
// blackholed, a dial to it also stalls until its deadline, as a dial to a
// terminated box's address does, rather than being refused at once.
func (s *HAForwardScene) HolderDown(blackholed bool) {
	s.stall.Store(blackholed)
	s.x.b.door.Listener.Close()
	s.x.b.door.CloseClientConnections()
	s.x.a.edge.forwardTransports.Range(func(_, v any) bool {
		v.(*http.Transport).CloseIdleConnections()
		return true
	})
}

func (s *HAForwardScene) EnablePlacement(t *testing.T, otherHosts ...string) {
	t.Helper()
	var hosts []string
	for _, host := range append([]string{fwHost}, otherHosts...) {
		hosts = append(hosts, fmt.Sprintf(`%q:{"role":"home","account":"abc","app":"shop"}`, host))
	}
	s.x.a.homes.privateDial = true
	for _, ref := range []string{"annie", "betty"} {
		putJSON(t, s.x.seed, "control/edges/"+ref+".json", fmt.Sprintf(
			`{"v":1,"box":%q,"eip":"127.0.0.1","region":"ie","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","capabilities":["region-ha-1"],"hibernation_configured":true,"served_pools":[""],"headroom":{"mem_free_mib":50,"mem_total_mib":100,"disk_free_mib":50,"disk_total_mib":100},"hosts":{%s}}`,
			ref, time.Now().UTC().Format(time.RFC3339Nano), strings.Join(hosts, ",")))
	}
	s.x.converge(t)
}

func (s *HAForwardScene) PausePeer(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		s.dials.Add(1)
		var d net.Dialer
		return d.DialContext(ctx, network, l.Addr().String())
	}
	t.Cleanup(func() { forwardDial = old })
}

// HoldDial controls the real forward transport's connect boundary.
func (s *HAForwardScene) HoldDial(t *testing.T, mode string) (<-chan struct{}, func()) {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	var startOnce, releaseOnce sync.Once
	resume := func() { releaseOnce.Do(func() { close(release) }) }
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		s.dials.Add(1)
		startOnce.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		switch mode {
		case "connect":
			return nil, errors.New("connection refused")
		case "tls":
			a, b := net.Pipe()
			b.Close()
			return a, nil
		}
		var d net.Dialer
		return d.DialContext(ctx, network, s.x.b.tlsAddr)
	}
	t.Cleanup(func() { resume(); forwardDial = old })
	return started, resume
}

func (s *HAForwardScene) PlacementDecision(t *testing.T) ForwardDecision {
	t.Helper()
	rt, err := s.x.a.reg.Get(fwHost)
	if err != nil || rt == nil {
		t.Fatal("route", err)
	}
	return s.x.a.edge.act.(HAForwarder).ForwardTarget(t.Context(), *rt, func() boxchoice.WakeSnapshot { return s.x.a.homes.wakeSnapshot(*rt, time.Now()) })
}

// ShortenSecondDialWait leaves the first connect held while a real waiter expires.
func (s *HAForwardScene) ShortenSecondDialWait(t *testing.T) (queuedDone, firstDone <-chan struct{}) {
	t.Helper()
	dial, ok := s.x.a.homes.boxInView(HAForwardHolder, time.Now())
	if !ok {
		t.Fatal("peer not in view")
	}
	tr := s.x.a.edge.forwardTransport(dial)
	original := tr.DialTLSContext
	var calls atomic.Int64
	done, first := make(chan struct{}), make(chan struct{})
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch calls.Add(1) {
		case 1:
			defer close(first)
		case 2:
			ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			defer close(done)
			return original(ctx, network, addr)
		}
		return original(ctx, network, addr)
	}
	return done, first
}

func (s *HAForwardScene) CloseIdleForwards() {
	s.x.a.edge.forwardTransports.Range(func(_, v any) bool {
		v.(*http.Transport).CloseIdleConnections()
		return true
	})
}

// HoldBadHostHandshake serves the healthy host's certificate for the other host.
func (s *HAForwardScene) HoldBadHostHandshake(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	var startOnce, releaseOnce sync.Once
	resume := func() { releaseOnce.Do(func() { close(release) }) }
	server := httptest.NewUnstartedServer(s.x.b.edge)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if hello.ServerName == HAForwardOtherHost {
			startOnce.Do(func() { close(started) })
			select {
			case <-release:
			case <-hello.Context().Done():
				return nil, hello.Context().Err()
			}
			copy := *hello
			copy.ServerName = HAForwardHost
			hello = &copy
		}
		return s.x.b.live.Load().getCert(hello)
	}}
	server.StartTLS()
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		s.dials.Add(1)
		var d net.Dialer
		return d.DialContext(ctx, network, server.Listener.Addr().String())
	}
	t.Cleanup(func() { resume(); s.CloseIdleForwards(); server.Close(); forwardDial = old })
	return started, resume
}

// RefuseOtherHostHandshake is the holder refusing HAForwardOtherHost in the
// TLS handshake, with an alert, while it serves every other name.
func (s *HAForwardScene) RefuseOtherHostHandshake(t *testing.T) {
	t.Helper()
	server := httptest.NewUnstartedServer(s.x.b.edge)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if hello.ServerName == HAForwardOtherHost {
			return nil, errors.New("no certificate for this name")
		}
		return s.x.b.live.Load().getCert(hello)
	}}
	server.StartTLS()
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		s.dials.Add(1)
		var d net.Dialer
		return d.DialContext(ctx, network, server.Listener.Addr().String())
	}
	t.Cleanup(func() { s.CloseIdleForwards(); server.Close(); forwardDial = old })
}

func (s *HAForwardScene) Ingress(t *testing.T, lookup func(string) (registry.Route, bool), mode string) {
	t.Helper()
	s.x.a.edge.SetHAIngressLookup(lookup)
	br, _ := s.x.b.reg.Get(fwHost)
	br.Account = "bab"
	br.Pool = "ha"
	if err := s.x.b.reg.Upsert(*br); err != nil {
		t.Fatal(err)
	}
	if err := s.x.b.edge.Reload(); err != nil {
		t.Fatal(err)
	}
	rt, err := s.x.a.reg.Get(fwHost)
	if err != nil {
		t.Fatal(err)
	}
	if mode == "withdrawn" {
		rt.Pool, rt.Account, rt.App, rt.Kind, rt.Status = "ha", "bab", "shop", "instance", "ready"
		rt.Provisioned, rt.Hibernate = true, true
		if err := s.x.a.reg.Upsert(*rt); err != nil {
			t.Fatal(err)
		}
		expected, err := s.x.a.reg.Get(fwHost)
		if err != nil {
			t.Fatal(err)
		}
		if deleted, err := s.x.a.reg.DeleteWithdrawnRoute(t.Context(), *expected); err != nil || !deleted {
			t.Fatalf("withdrawal deletion: %v %v", deleted, err)
		}
	} else if mode == "missing" {
		if err := s.x.a.reg.Delete(fwHost); err != nil {
			t.Fatal(err)
		}
	} else if rt != nil {
		rt.Pool = "ha"
		rt.HA = true
		rt.Account = "bab"
		if mode == "stale legacy" {
			if err := s.x.a.reg.Delete(fwHost); err != nil {
				t.Fatal(err)
			}
			rt.HA = false
			rt.Pool = ""
		}
		if err := s.x.a.reg.Upsert(*rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.x.a.edge.Reload(); err != nil {
		t.Fatal(err)
	}
}

func (s *HAForwardScene) IngressPools(t *testing.T, mode string) {
	t.Helper()
	s.x.a.homes.privateDial = true
	for _, ref := range []string{"annie", "betty"} {
		pools := `["ha"]`
		if ref == "annie" || mode == "no peer" {
			pools = `[""]`
		}
		gen := time.Now().UTC().Format(time.RFC3339Nano)
		if mode == "stale" {
			gen = time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
		}
		free := 50
		if mode == "low peer" {
			free = 0
		}
		putJSON(t, s.x.seed, "control/edges/"+ref+".json", fmt.Sprintf(`{"v":1,"box":%q,"eip":"127.0.0.1","region":"ie","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","capabilities":["region-ha-1"],"hibernation_configured":true,"served_pools":%s,"headroom":{"mem_free_mib":%d,"mem_total_mib":100,"disk_free_mib":50,"disk_total_mib":100},"hosts":{%q:{"role":"home","account":"bab","app":"shop"}}}`, ref, gen, pools, free, fwHost))
	}
	s.x.converge(t)
	if mode == "no key" {
		s.x.a.homes.keyCurrent = nil
		s.x.a.homes.keyNext = nil
	}
	if mode == "off" {
		s.x.a.homes.privateDial = false
	}
}

func (s *HAForwardScene) IngressRequest(t *testing.T, method, host, path, body string, hopped bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "https://"+host+path, strings.NewReader(body))
	if hopped {
		r = r.WithContext(context.WithValue(r.Context(), hopVerifiedKey{}, true))
	}
	w := httptest.NewRecorder()
	s.x.a.edge.ServeHTTP(w, r)
	return w
}

func (s *HAForwardScene) IngressCounts() (int64, int64) {
	return s.x.aApp.n.Load(), s.x.bApp.n.Load()
}

func (s *HAForwardScene) SetIngressReceiver(t *testing.T, act Activator) {
	s.x.b.edge.act = act
	if err := s.x.b.edge.Reload(); err != nil {
		t.Fatal(err)
	}
}

// SpyGeo makes every lookup on the ingress (annie) a hit for country and on
// the holder (betty) a hit for "XX", and returns their lookup counts: the
// geo answer's provenance across the HA ingress (geoanswer.go, #962).
func (s *HAForwardScene) SpyGeo(country string) func() (ingress, holder int64) {
	a, b := spyGeo(s.x.a.edge, country), spyGeo(s.x.b.edge, "XX")
	return func() (int64, int64) { return a.Load(), b.Load() }
}

// IngressGeo is IngressRequest for a GET of the geo path from a visitor's
// address, with the response's status, body and Cache-Control.
func (s *HAForwardScene) IngressGeo(t *testing.T, host, from string) (int, string, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "https://"+host+GeoPath, nil)
	r.RemoteAddr = net.JoinHostPort(from, "4444")
	w := httptest.NewRecorder()
	s.x.a.edge.ServeHTTP(w, r)
	return w.Code, w.Body.String(), w.Header().Get("Cache-Control")
}
