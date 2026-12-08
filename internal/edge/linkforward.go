package edge

import (
	"errors"
	"log"
	"net/http"
	"net/http/httputil"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/clientip"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// Linked deployments (spec 2026-11-10-linked-deployments-design.md §6.2-
// §6.4): a link-placed forward row ("link/<id>") is served on the hub down
// its link's own channel, "link:<id>/home" (registry.LinkChannelName), which
// the home deployment dials with its link credential. FleetArmVerdict judges
// the row at Reload (ArmLink); only the dial happens per request.

// errLinkDark is the sentinel linkProxy's Transport returns when the link's
// channel has no live connection. Its ErrorHandler answers the offline page
// (linkoffline.go).
var errLinkDark = errors.New("edge: link has no connected home")

// linkProxy reverse-proxies a link-placed forward row over the link's
// channel, resolved per request as fleetProxy resolves a fleet's, so a home
// that redials between two requests is picked up with no Reload. The
// rewrite is the shared tunnelRewrite (public host, forwarding metadata,
// purge and tunnel markers scrubbed, Carlos-Link-App among them), then
// Carlos-Link-App is set to app, the publication's name on this side: the
// one value the home maps to its own app. No connected home answers the
// offline page; every other failure is fleetProxy's.
func linkProxy(linkID, app string, hub *TunnelHub) *httputil.ReverseProxy {
	name := registry.LinkChannelName(linkID)
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			tunnelRewrite(pr)
			pr.Out.Header.Set(tunnelclient.LinkAppHeader, app)
			// A link carries no address claim, the CDN pair included: the
			// home answers it as a linked request (ServeLinked), which keeps
			// none (#1791).
			clientip.Strip(pr.Out.Header, false)
		},
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if !hub.linkLive(name) {
				return nil, errLinkDark
			}
			return hub.transportFor(name).RoundTrip(req)
		}),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errLinkDark) {
				noteCause(r, apperr.CauseFleetDark)
				serveLinkOffline(w, r)
				return
			}
			if tunnelUpgradeError(w, r, err, hub) {
				return
			}
			noteCause(r, tunnelCause(r, err))
			log.Printf("edge: link %s proxy error: %v", linkID, err)
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}
