// The agent's wiring for the host half of the reverse channel (issue #53 / C6
// Step 3). The dial/serve/backoff machinery itself lives in
// internal/tunnelclient — a leaf package, so the edge's acceptance test can
// drive the SAME loop this agent runs (internal/host imports internal/edge,
// so the edge tests can never import this package). What is left here is the
// part that is genuinely agent-shaped: reading the env, and publishing the
// state the status heartbeat reports.
package host

import (
	"context"
	"log"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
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

// tunnelLoop dials CARLOS_TUNNEL_URL and serves handler over the inverted
// conn, forever, with jittered capped backoff. Inert unless all three env
// vars are set — the same convention as every other optional agent loop.
func tunnelLoop(handler http.Handler, drain <-chan struct{}) {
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
	// context.Background(): the agent's tunnel runs for the life of the
	// process and is torn down with it. The ctx exists for callers that need
	// to stop the loop deterministically (the edge's e2e), not for this one.
	tunnelclient.Loop(context.Background(), tunnelclient.Config{
		URL:     rawURL,
		Name:    name,
		Token:   token,
		Handler: fleetChannelHandler(name, handler),
		Drain:   tunnelDrainFor(name, drain),
		OnState: func(s string) { tunnelStateVal.Store(s) },
		// The "agent: " prefix is what operators grep the journal for, so it
		// is preserved here rather than baked into the leaf package.
		Logf: func(format string, args ...any) { log.Printf("agent: "+format, args...) },
	})
}

// tunnelDrainFor is the drain a channel named name follows (#511 R24): a
// fleet box's channel ("<fleet>/<label>", the hub's dynamic credentials)
// drains when the edge begins its graceful shutdown, so the hub retries
// the box's new requests on another copy instead of meeting its shutdown
// answers. A static channel (no "/", a `carlos route -tunnel` binding)
// keeps today's behaviour: it serves until the process exits. A link's
// home channel ("link:<id>/home", outside the fleet name alphabet) runs
// its own loop (link_client.go) and is refused here too.
func tunnelDrainFor(name string, drain <-chan struct{}) <-chan struct{} {
	if !fleetChannelName(name) {
		return nil
	}
	return drain
}

// fleetChannelName reports whether name is a fleet box's hub channel,
// "<fleet>/<label>"; a static channel or a link's home channel is not.
func fleetChannelName(name string) bool {
	fleet, label, ok := strings.Cut(name, "/")
	return ok && registry.ValidTunnelName(fleet) && registry.ValidTunnelName(label)
}

// fleetChannelHandler marks a fleet box's hub channel (the shape
// tunnelDrainFor drains) so the edge can tell a hub forward from a static
// channel's request (edge.MarkFleetChannel); any other channel is served
// unchanged.
func fleetChannelHandler(name string, h http.Handler) http.Handler {
	if !fleetChannelName(name) {
		return h
	}
	return edge.MarkFleetChannel(h)
}
