package edge

import (
	"context"
	"net/http"
)

type fleetChannelKey struct{}

// MarkFleetChannel wraps the handler a fleet box serves its hub channel
// with ("<fleet>/<label>", internal/host tunnelLoop). The box sets it from
// its own configuration, never from anything a request carries, so a
// request bearing it was forwarded by the hub on a row that sends the host
// to this box. A static `carlos route -tunnel` channel and a link's home
// channel are not wrapped.
func MarkFleetChannel(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), fleetChannelKey{}, true)))
	})
}

// fleetDelivered reports whether the hub delivered r over this fleet box's
// channel: the fleet channel's mark and the tunnel client's own mark, so a
// request reaching the wrapped handler any other way does not count.
func fleetDelivered(r *http.Request) bool {
	v, _ := r.Context().Value(fleetChannelKey{}).(bool)
	return v && fromTunnel(r.Context()) && !linkedRequest(r.Context())
}

// fleetUnrouted answers a hub-forwarded request for a host this box neither
// routes nor backhauls: during a drain or detach the record is relabelled
// here before this box's next reconcile mints the route (#1008 witness,
// finding 2). A 503 with Retry-After: 2 instead of a 404 a client may cache.
// A host under a platform domain keeps the pending page, which already
// answers 503 and retries for the visitor. Only the fleet channel's
// requests get here, so a stranger asking for the same host still gets the
// unchanged unknownHost answer, as with the stale-hop refusal. The log key
// is fixed: the host is remote input and must not grow the throttle map.
func (e *Edge) fleetUnrouted(w http.ResponseWriter, r *http.Request, host string) bool {
	if !fleetDelivered(r) || e.underPlatformDomain(host) {
		return false
	}
	e.logThrottled("fleet-unrouted", "a hub-forwarded host this box does not route yet answered 503 (latest "+host+")")
	Unavailable(w, "fleet-unrouted", "not served here", 2)
	return true
}
