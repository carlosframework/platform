package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// holderRefusingName points every forward dial at a server for betty's edge
// that fails the TLS handshake for name: with an alert ("alert"), or by
// presenting the certificate of another name ("wrong-cert"). Every other
// name gets betty's own certificate. It counts the dials.
func holderRefusingName(t *testing.T, x *fwScene, name, mode string) *atomic.Int64 {
	t.Helper()
	server := httptest.NewUnstartedServer(x.b.edge)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if hello.ServerName == name {
			if mode == "alert" {
				return nil, errors.New("no certificate for this name")
			}
			other := *hello
			other.ServerName = fwHost
			hello = &other
		}
		return x.b.live.Load().getCert(hello)
	}}
	server.StartTLS()
	var dials atomic.Int64
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		dials.Add(1)
		var d net.Dialer
		return d.DialContext(ctx, network, server.Listener.Addr().String())
	}
	t.Cleanup(func() {
		forwardDial = old
		x.a.edge.forwardTransports.Range(func(_, v any) bool {
			v.(*http.Transport).CloseIdleConnections()
			return true
		})
		server.Close()
	})
	return &dials
}

// TestForwardHANameRefusalIsNotUnreachable: a holder that is connected to
// but refuses the request's name in the TLS handshake (an alert, or a
// certificate that does not verify for the name) answers that request with
// its own 503, and is noted as a name refusal, never as unreachable; the
// next request for another name forwards to the same holder at once.
func TestForwardHANameRefusalIsNotUnreachable(t *testing.T) {
	for _, mode := range []string{"alert", "wrong-cert"} {
		t.Run(mode, func(t *testing.T) {
			x := newFwScene(t, fwOpts{})
			dials := holderRefusingName(t, x, fwAssetHost, mode)
			resp, body := x.fetch(t, fwAssetHost, "/")
			if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "10" ||
				resp.Header.Get("X-Carlos-Answer") != "holder-name-refused" {
				t.Fatalf("refused name: %d Retry-After %q answer %q %q, want the name-refused 503",
					resp.StatusCode, resp.Header.Get("Retry-After"), resp.Header.Get("X-Carlos-Answer"), body)
			}
			x.wantNote(t, fwNote{fwAssetHost, ForwardResult{Outcome: ForwardNameRefused, Ref: "betty"}})
			resp, body = x.fetch(t, fwHost, "/next")
			if resp.StatusCode != http.StatusOK || body != "betty|"+fwHost+"|/next" {
				t.Fatalf("the other name after a refusal: %d %q, want betty's 200", resp.StatusCode, body)
			}
			if n := dials.Load(); n != 2 {
				t.Fatalf("dials = %d, want 2 (one per name, nothing standing)", n)
			}
		})
	}
}

// TestForwardHAHandshakeStallStaysUnreachable: a holder that accepts the
// connection and then never completes the handshake (a stopped box) is
// still unreachable.
func TestForwardHAHandshakeStallStaysUnreachable(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	fwDialTo(t, l.Addr().String())
	resp, _ := x.fetch(t, fwHost, "/")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("X-Carlos-Answer") != "holder-unreachable" {
		t.Fatalf("stalled handshake: %d %q, want the unreachable 503", resp.StatusCode, resp.Header.Get("X-Carlos-Answer"))
	}
	x.wantNote(t, fwNote{fwHost, ForwardResult{Outcome: ForwardUnreachable, Ref: "betty"}})
}
