package tunnelclient

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// TestFleetTunnelKeepsHTTPS (v0.35.0 regression): a request that reaches a
// box over its TLS tunnel is an https request on the box, on a fleet
// tunnel (Drain set, served through refusingConn) exactly as on a static
// one. The box's edge derives X-Forwarded-Proto from r.TLS
// (httputil.ProxyRequest.SetXForwarded), and x/net's server sets r.TLS only
// when the conn it serves exposes ConnectionState. v0.35.0's refusingConn
// hid it, so every fleet app saw X-Forwarded-Proto: http, and a Rails app
// with force_ssl answered every request with a 301 to its own URL.
//
// The app here is that app: it redirects unless X-Forwarded-Proto is
// https, behind a ReverseProxy whose Rewrite calls SetXForwarded, as the
// box's edge does (setForwarded, internal/edge/homemap.go).
func TestFleetTunnelKeepsHTTPS(t *testing.T) {
	for _, tc := range []struct {
		name  string
		drain bool
	}{{"static tunnel", false}, {"fleet tunnel", true}} {
		t.Run(tc.name, func(t *testing.T) {
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Forwarded-Proto") != "https" {
					http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusMovedPermanently)
					return
				}
				io.WriteString(w, "secure")
			}))
			defer app.Close()
			appURL, _ := url.Parse(app.URL)
			edge := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(appURL)
				pr.Out.Host = pr.In.Host
				pr.SetXForwarded()
			}}
			sawTLS := make(chan bool, 1)
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case sawTLS <- r.TLS != nil:
				default:
				}
				edge.ServeHTTP(w, r)
			})

			//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
			conns := make(chan *http2.ClientConn, 1)
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, bufrw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack: %v", err)
					return
				}
				fmt.Fprintf(bufrw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: carlos-tunnel/1\r\nConnection: Upgrade\r\n\r\n")
				bufrw.Flush()
				//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
				cc, err := (&http2.Transport{}).NewClientConn(conn)
				if err != nil {
					t.Errorf("h2 client: %v", err)
					return
				}
				conns <- cc
			}))
			defer hub.Close()
			roots := hub.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			old := dialRootCAs
			dialRootCAs = roots
			t.Cleanup(func() { dialRootCAs = old })

			var drain chan struct{}
			if tc.drain {
				drain = make(chan struct{})
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				Loop(ctx, Config{URL: hub.URL, Name: "pi/box-1", Token: "t", Handler: handler, Drain: drain, Logf: t.Logf})
			}()
			defer func() { cancel(); <-done }()
			//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
			var cc *http2.ClientConn
			select {
			case cc = <-conns:
			case <-time.After(5 * time.Second):
				t.Fatal("the box never connected")
			}
			defer cc.Close()

			req, _ := http.NewRequest("GET", "https://shop.example.com/sign_in", nil)
			resp, err := cc.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if !<-sawTLS {
				t.Error("the box saw the tunnelled request without TLS")
			}
			if resp.StatusCode != http.StatusOK || string(body) != "secure" {
				t.Fatalf("got %d %q (location %q), want 200 \"secure\": the app saw the request as http", resp.StatusCode, body, resp.Header.Get("Location"))
			}
		})
	}
}

// TestWrappedConnsKeepTLSState: each conn the tunnel wraps around its TLS
// conn (the handshake's over-read replay, the fleet refusal) still exposes
// that conn's state, and a plain conn's wrapper does not claim one (x/net
// would reject a zero state as TLS below 1.2).
func TestWrappedConnsKeepTLSState(t *testing.T) {
	type stater interface{ ConnectionState() tls.ConnectionState }
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	tc := tls.Client(a, &tls.Config{InsecureSkipVerify: true})
	for name, c := range map[string]net.Conn{
		"buffered":          withTLSState(bufferedConn{r: tc, Conn: tc}, tc),
		"refusing":          servedConn(newRefusingConn(tc)),
		"refusing+buffered": servedConn(newRefusingConn(withTLSState(bufferedConn{r: tc, Conn: tc}, tc))),
	} {
		if _, ok := c.(stater); !ok {
			t.Errorf("%s: TLS state hidden", name)
		}
	}
	for name, c := range map[string]net.Conn{
		"buffered": withTLSState(bufferedConn{r: a, Conn: a}, a),
		"refusing": servedConn(newRefusingConn(a)),
	} {
		if _, ok := c.(stater); ok {
			t.Errorf("%s: a plain conn claims TLS state", name)
		}
	}
}
