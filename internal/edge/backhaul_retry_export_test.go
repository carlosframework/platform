package edge

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// FailBackhaulDial leaves the real transport and its trace events in place.
// The dial seam sends the attempt to a closed loopback listener.
func (s *BackhaulHolderScene) FailBackhaulDial(t *testing.T, holder bool) *atomic.Int64 {
	t.Helper()
	ip := "127.0.0.1"
	if holder {
		ip = "127.0.0.2"
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	tr := s.sender.edge.backhaulTransport(ip)
	tr.CloseIdleConnections()
	calls := new(atomic.Int64)
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		calls.Add(1)
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	return calls
}

func (s *BackhaulHolderScene) EchoHolder(t *testing.T) {
	t.Helper()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		fmt.Fprintf(w, "%s|%s", r.Method, b)
	}))
	t.Cleanup(app.Close)
	if err := s.holder.reg.Upsert(registry.Route{Host: HAForwardHost, Kind: "service", Addr: app.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := s.holder.edge.Reload(); err != nil {
		t.Fatal(err)
	}
}

type backhaulBrokenWrite struct{ net.Conn }

func (c backhaulBrokenWrite) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func (s *BackhaulHolderScene) FailBackhaulAfterConnect(t *testing.T) *atomic.Int64 {
	t.Helper()
	tr := s.sender.edge.backhaulTransport("127.0.0.1")
	tr.CloseIdleConnections()
	calls := new(atomic.Int64)
	tr.DialTLSContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		calls.Add(1)
		d := tls.Dialer{Config: &tls.Config{ServerName: HAForwardHost, RootCAs: backhaulRootCAs, MinVersion: tls.VersionTLS12}}
		c, err := d.DialContext(ctx, network, s.first.tlsAddr)
		if err != nil {
			return nil, err
		}
		return backhaulBrokenWrite{c}, nil
	}
	return calls
}

func (s *BackhaulHolderScene) ExpireBackhaulSuspects() {
	m := s.sender.homes
	m.mu.Lock()
	defer m.mu.Unlock()
	for ref := range m.backhaulSuspects {
		m.backhaulSuspects[ref] = time.Now().Add(-time.Nanosecond)
	}
}

func (s *BackhaulHolderScene) FirstTLSFailure() {
	tr := s.sender.edge.backhaulTransport("127.0.0.1")
	tr.CloseIdleConnections()
	tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
}

func (s *BackhaulHolderScene) RetryHolderClaim(t *testing.T, field string, value any) {
	t.Helper()
	data, _, err := s.store.Get(t.Context(), "control/edges/betty.json")
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	claim := f["hosts"].(map[string]any)[HAForwardHost].(map[string]any)
	claim[field] = value
	s.HolderFile(t, "hosts", map[string]any{HAForwardHost: claim})
}

type backhaulBrokenRead struct {
	net.Conn
	wrote chan struct{}
	once  sync.Once
	bytes *atomic.Int64
}

func (c *backhaulBrokenRead) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.bytes.Add(int64(n))
	c.once.Do(func() { close(c.wrote) })
	return n, err
}
func (c *backhaulBrokenRead) Read([]byte) (int, error) {
	<-c.wrote
	return 0, io.ErrUnexpectedEOF
}
func (s *BackhaulHolderScene) FailBackhaulAfterWrite(t *testing.T) (*atomic.Int64, *atomic.Int64) {
	t.Helper()
	tr := s.sender.edge.backhaulTransport("127.0.0.1")
	tr.CloseIdleConnections()
	calls, written := new(atomic.Int64), new(atomic.Int64)
	tr.DialTLSContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		calls.Add(1)
		d := tls.Dialer{Config: &tls.Config{ServerName: HAForwardHost, RootCAs: backhaulRootCAs, MinVersion: tls.VersionTLS12}}
		c, err := d.DialContext(ctx, network, s.first.tlsAddr)
		if err != nil {
			return nil, err
		}
		return &backhaulBrokenRead{Conn: c, wrote: make(chan struct{}), bytes: written}, nil
	}
	return calls, written
}

// SetBackhaulHoldFor sets the sender hold's bound (backhaul_hold.go) for
// one test; 0 turns the hold off, for a test of what follows a refused
// destination with no hold.
func SetBackhaulHoldFor(t *testing.T, d time.Duration) { setBackhaulHoldFor(t, d) }

// BackhaulSuspect reports whether the sender holds the box at ip suspect.
func (s *BackhaulHolderScene) BackhaulSuspect(ref string) bool {
	return s.sender.homes.backhaulSuspect(ref, time.Now())
}
