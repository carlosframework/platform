package edge

// Tunnel WebSockets (#471) Task 4, fix round 1 (Astra P1): a registration
// that authenticated before a revoking Reload must not publish its channel
// after it. TunnelHub.ServeHTTP re-checks a dynamic channel's credentials
// under h.mu, the lock SetDynamicAuth replaces the set under, at the moment
// it publishes the connection. The interleaving is driven by the afterAuth
// seam, never by a sleep.

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

func TestRegistrationRacingARevocationIsNotPublished(t *testing.T) {
	const (
		host = "shop.example.com"
		name = "away/box-2"
	)
	for _, tc := range []struct {
		desc    string
		revoke  func(t *testing.T, reg *registry.Registry)
		refused bool
	}{
		// Control: nothing changes while the registration is paused, and the
		// same schedule publishes the channel.
		{"unchanged", func(*testing.T, *registry.Registry) {}, false},
		{"detached", func(t *testing.T, reg *registry.Registry) {
			if err := reg.SetFleetBoxStatus("away", "box-2", "detached"); err != nil {
				t.Fatal(err)
			}
			auth, err := reg.FleetChannelAuth()
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := auth[name]; ok {
				t.Fatalf("read back: %s still has a credential", name)
			}
		}, true},
		{"rotated", func(t *testing.T, reg *registry.Registry) {
			hash := sha256Hex("box-2-token-rotated")
			if err := reg.SetFleetBoxToken("away", "box-2", hash); err != nil {
				t.Fatal(err)
			}
			auth, err := reg.FleetChannelAuth()
			if err != nil {
				t.Fatal(err)
			}
			if auth[name] != hash {
				t.Fatalf("read back: %s hash %q, want the rotated one", name, auth[name])
			}
		}, true},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			// box-2 (fleet away) is active in the registry and not connected;
			// the fixture's box-1 Loop keeps fleet home's channel up.
			hubURL, hub, _ := forwardHubAndBox(t, []registry.Route{forwardRow(host, "away", fwdOwner)}, nil, namedHandler("box-1"))
			paused, resume := make(chan struct{}), make(chan struct{})
			var once sync.Once
			hub.tunnels.afterAuth = func(n string) {
				if n == name {
					once.Do(func() {
						close(paused)
						<-resume
					})
				}
			}
			resumed := false
			t.Cleanup(func() {
				if !resumed {
					close(resume)
				}
			})

			// box-2 registers by hand with its current token.
			u, err := url.Parse(hubURL)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := net.Dial("tcp", u.Host)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close() })
			req := tunnelReq(name, fwdBox2Tok)
			req.Host = hub.tunnels.Host()
			req.Header.Set(tunnelclient.CapsHeader, tunnelclient.CapUpgrade)
			if err := req.Write(conn); err != nil {
				t.Fatal(err)
			}
			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, req)
			if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("registration = %v, %v; want 101", resp, err)
			}
			served := make(chan struct{})
			go func() {
				// The hub writes the h2 preface straight after the 101, so br may
				// already hold it: the box serves what br over-read first.
				tunnelclient.ServeWith(&readerConn{Conn: conn, r: io.MultiReader(br, conn)}, namedHandler("box-2"), tunnelclient.DefaultLimits)
				close(served)
			}()
			select {
			case <-paused:
			case <-time.After(5 * time.Second):
				t.Fatal("the registration did not reach the publish point within 5 s")
			}

			// The revocation and the Reload that applies it, to completion.
			tc.revoke(t, hub.reg)
			if err := hub.Reload(); err != nil {
				t.Fatal(err)
			}
			resumed = true
			close(resume)

			if !tc.refused {
				waitForTunnelState(t, hub.tunnels, name, "connected", e2eReconnectBound)
				if resp, body := fwdDo(t, hubURL, "GET", host, "/", "", nil); resp.StatusCode != 200 || string(body) != "box-2" {
					t.Fatalf("control: %s answered %d %q, want 200 from box-2", host, resp.StatusCode, body)
				}
				return
			}
			// The box's connection is closed: its server returns.
			select {
			case <-served:
			case <-time.After(2 * time.Second):
				t.Fatalf("2 s after resuming, %s's connection is still open", name)
			}
			if ch := hub.tunnels.channel(name); ch != nil {
				t.Fatalf("%s's channel was published after its credential was %s", name, tc.desc)
			}
			if st := hub.tunnels.State(name); st == "connected" {
				t.Fatalf("%s state %q after its credential was %s", name, st, tc.desc)
			}
			if resp, body := fwdDo(t, hubURL, "GET", host, "/", "", nil); string(body) == "box-2" {
				t.Fatalf("%s answered %d from box-2 after its credential was %s", host, resp.StatusCode, tc.desc)
			}
		})
	}
}
