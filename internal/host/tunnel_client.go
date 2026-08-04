// The host half of the reverse channel (issue #53 / C6 Step 3): dial OUT to
// the edge, invert the connection, and serve our own local edge routing over
// HTTP/2. Reconnect fast — hq's dual-WAN failover and a Pi's Wi-Fi blip are
// both "the conn died, dial again", and that latency is user-visible.
package host

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/net/http2"
)

// tunnelStateVal is "" (disabled/never started), "connected", or
// "reconnecting" — read by statusLoop's heartbeat probe (probes must fail
// toward honest values; "" means the loop isn't running at all).
var tunnelStateVal atomic.Value

func tunnelState() string {
	if v, ok := tunnelStateVal.Load().(string); ok {
		return v
	}
	return ""
}

const (
	tunnelBackoffFloor = 250 * time.Millisecond
	tunnelBackoffCap   = 2 * time.Second
	// tunnelStableConnected is how long a connection has to have stayed up
	// before its loss resets backoff to the floor. Below this, the
	// disconnect is treated like a dial failure and backoff keeps
	// escalating: the edge's re-register-replaces-the-previous-channel
	// semantics mean two peers sharing a CARLOS_TUNNEL_NAME (a cloned Pi
	// env, the agent started twice, a promote/adopt/restart overlap window)
	// would otherwise evict each other in an unbounded zero-sleep loop.
	tunnelStableConnected = 5 * time.Second
	// tunnelHandshakeTimeout bounds dial+TLS (via net.Dialer /
	// tls.DialWithDialer) and, separately, the /register write+ReadResponse
	// round trip: an edge that accepts the TCP conn and then never answers
	// must not park tunnelLoop forever with no retry and no visible state
	// change.
	tunnelHandshakeTimeout = 10 * time.Second
)

// tunnelLoop dials CARLOS_TUNNEL_URL and serves handler over the inverted
// conn, forever, with jittered capped backoff. Inert unless all three env
// vars are set — the same convention as every other optional agent loop.
func tunnelLoop(handler http.Handler) {
	rawURL := os.Getenv("CARLOS_TUNNEL_URL")
	token := os.Getenv("CARLOS_TUNNEL_TOKEN")
	name := os.Getenv("CARLOS_TUNNEL_NAME")
	if rawURL == "" || token == "" || name == "" {
		if rawURL != "" || token != "" || name != "" {
			log.Printf("agent: tunnel loop disabled: need all of CARLOS_TUNNEL_URL, CARLOS_TUNNEL_TOKEN, CARLOS_TUNNEL_NAME")
		}
		return
	}
	log.Printf("agent: tunnel loop armed (%s as %q)", rawURL, name)
	backoff := tunnelBackoffFloor
	for {
		// Set BEFORE dialing, not only on error: dialTunnel can block for up
		// to tunnelHandshakeTimeout on a black-holed handshake, and a stale
		// "" or "connected" during that window would read to Task 6's
		// heartbeat probe as either "never started" or "healthy" — both
		// wrong while we're actually hung waiting on a dead edge.
		tunnelStateVal.Store("reconnecting")
		conn, err := dialTunnel(rawURL, name, token)
		if err != nil {
			sleep := backoff + rand.N(backoff/2)
			log.Printf("agent: tunnel dial: %v (retry in %s)", err, sleep)
			time.Sleep(sleep)
			if backoff *= 2; backoff > tunnelBackoffCap {
				backoff = tunnelBackoffCap
			}
			continue
		}
		tunnelStateVal.Store("connected")
		log.Printf("agent: tunnel connected as %q", name)
		connectedAt := time.Now()
		serveTunnel(conn, handler) // blocks until the conn dies
		tunnelStateVal.Store("reconnecting")
		log.Printf("agent: tunnel lost — re-dialing")
		// A connection that stayed up a while earns a fast retry (the
		// dual-WAN-failover / Wi-Fi-blip case); one that dies instantly does
		// not — see tunnelStableConnected. Either way we always sleep some
		// amount before redialing: a zero-delay retry is exactly the storm
		// this guards against.
		if time.Since(connectedAt) >= tunnelStableConnected {
			backoff = tunnelBackoffFloor
		} else if backoff *= 2; backoff > tunnelBackoffCap {
			backoff = tunnelBackoffCap
		}
		sleep := backoff + rand.N(backoff/2)
		log.Printf("agent: tunnel retry in %s", sleep)
		time.Sleep(sleep)
	}
}

// bufferedConn replays bytes the handshake's bufio.Reader over-read (the h2
// preface can arrive in the same packet as the 101) before the raw conn.
type bufferedConn struct {
	r io.Reader
	net.Conn
}

func (b bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// dialTunnel performs the registration handshake and returns the raw conn,
// ready to serve h2 on. https URLs use real TLS (the edge's public cert —
// server auth by PKI, client auth by bearer token); http is for tests.
func dialTunnel(rawURL, name, token string) (net.Conn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("tunnel url: %w", err)
	}
	addr := u.Host
	dialer := &net.Dialer{Timeout: tunnelHandshakeTimeout}
	var conn net.Conn
	switch u.Scheme {
	case "https":
		if u.Port() == "" {
			addr = net.JoinHostPort(u.Hostname(), "443")
		}
		// DialWithDialer applies dialer.Timeout to the TCP connect and the
		// TLS handshake as a whole (crypto/tls docs) — a black-holed TLS
		// peer fails the dial instead of hanging it.
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{
			ServerName: u.Hostname(),
			NextProtos: []string{"http/1.1"}, // the handshake is 1.1; h2 starts after the 101
		})
	case "http":
		conn, err = dialer.Dial("tcp", addr)
	default:
		return nil, fmt.Errorf("tunnel url: unsupported scheme %q", u.Scheme)
	}
	if err != nil {
		return nil, err
	}
	// The dial above only bounds TCP connect + TLS handshake; the
	// /register write+read is a separate hang risk (an edge that accepts
	// the conn and then never answers). Bound it too, and clear the
	// deadline before returning success — the live h2 session that follows
	// must not inherit a stale deadline from the handshake.
	if err := conn.SetDeadline(time.Now().Add(tunnelHandshakeTimeout)); err != nil {
		conn.Close()
		return nil, fmt.Errorf("tunnel: set handshake deadline: %w", err)
	}
	req := &http.Request{
		Method: "GET",
		URL:    &url.URL{Path: "/register"},
		Host:   u.Hostname(),
		Header: http.Header{
			"Authorization":      {"Bearer " + token},
			"Carlos-Tunnel-Name": {name},
			"Connection":         {"Upgrade"},
			"Upgrade":            {"carlos-tunnel/1"},
		},
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		return nil, fmt.Errorf("tunnel register: %s", resp.Status)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return nil, fmt.Errorf("tunnel: clear handshake deadline: %w", err)
	}
	if br.Buffered() > 0 {
		return bufferedConn{r: io.MultiReader(br, conn), Conn: conn}, nil
	}
	return conn, nil
}

// serveTunnel serves handler over the inverted conn until it dies.
func serveTunnel(conn net.Conn, handler http.Handler) {
	(&http2.Server{}).ServeConn(conn, &http2.ServeConnOpts{Handler: handler})
}
