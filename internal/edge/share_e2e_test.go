package edge

// Public shares (spec 2026-11-28-public-share-design.md §2.1, plan Task 6):
// a share is a link to the hub, and its home is internal/share's Handler
// behind the real tunnelclient.Loop, with no CARLOS box at all. The hub is
// unchanged; this proves it serves such a home: a request and an upgrade
// reach the share's loopback target, and a client's own Carlos-Link-App is
// scrubbed so the request still reaches only the share's target.

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/share"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// shareTarget is a loopback server: GET answers its path, and an Upgrade:
// websocket request is hijacked, answered 101, then echoed byte for byte.
type shareTarget struct {
	mu   sync.Mutex
	link []string // every Carlos-Link-App it saw (it must see none)
}

func (s *shareTarget) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.link = append(s.link, strings.Join(r.Header.Values(tunnelclient.LinkAppHeader), ","))
	s.mu.Unlock()
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		rw.Flush()
		io.Copy(conn, rw)
		return
	}
	io.WriteString(w, "target:"+r.URL.Path)
}

func TestShareHomeServesThroughTheHub(t *testing.T) {
	s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
	tgt := &shareTarget{}
	backend := httptest.NewServer(tgt)
	t.Cleanup(backend.Close)
	target, err := share.ParseTarget(strings.TrimPrefix(backend.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(startFakeRemoteHost(t, s.url, linkTestName, linkTestTok, share.Handler("shop", target, t.Logf)))
	waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", 5*time.Second)

	resp, body := linkDo(t, s.url, linkTestHost, "/hello", map[string]string{tunnelclient.LinkAppHeader: "other"})
	if resp.StatusCode != http.StatusOK || body != "target:/hello" {
		t.Fatalf("GET through the hub = %d %q", resp.StatusCode, body)
	}
	tgt.mu.Lock()
	seen := append([]string(nil), tgt.link...)
	tgt.mu.Unlock()
	if len(seen) != 1 || seen[0] != "" {
		t.Fatalf("the target saw Carlos-Link-App %q, want none", seen)
	}

	// An upgrade through the hub reaches the target and echoes.
	u, err := url.Parse(s.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(conn, "GET /cable HTTP/1.1\r\nHost: "+linkTestHost+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	br := bufio.NewReader(conn)
	up, err := http.ReadResponse(br, nil)
	if err != nil || up.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade through the hub = %v %v", up, err)
	}
	io.WriteString(conn, "ping")
	got := make([]byte, 4)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "ping" {
		t.Fatalf("echo = %q %v", got, err)
	}
}
