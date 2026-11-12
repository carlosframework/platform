package edge

import (
	"net/http"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// ManyCopies reports whether rt, as this box holds it, is a replica set
// with more than one copy: another box's copy can serve what this one
// refuses (#511 R27, review round 3). Only then may an outside stop of the
// app refuse a request (the stoppedOutside argument of RefuseBeforeApp,
// and the dial hold's early end); a single-copy row keeps waiting for the
// activator to restart its app. The box's drain applies to every row.
func ManyCopies(rt registry.Route) bool {
	return rt.FleetBoxes != "" && rt.Copies > 1 && rt.ValidReplicaProjection()
}

// RefuseBeforeApp is #511 R27's one rule. It refuses r's fleet tunnel
// stream unprocessed (RST_STREAM REFUSED_STREAM, tunnelclient.Refuse),
// instead of answering it, when the box's shutdown has begun (its tunnel
// drain) or stoppedOutside (the host's app last ended without the
// activator asking it to: systemd's shutdown, a hand stop, a crash). The
// hub then sends the request to another copy whatever its method (R26).
//
// A caller calls it only for a request no app has read: one that failed
// before it was written to the app's socket. Exactly three places do: the
// edge's admission refusal (admissionRefuses), the activator's refusals in
// serve before its proxy runs (serveWakeErrorBeforeApp), and the app
// socket proxy's error for a request it never got onto a connection to
// the app (refuseUnreachedApp). After a true answer the caller writes
// nothing and returns. It answers false, and the caller answers as before,
// for a client that has gone, off a fleet tunnel stream, when something
// was already written, or when neither condition holds.
func RefuseBeforeApp(r *http.Request, stoppedOutside bool) bool {
	if r.Context().Err() != nil {
		return false
	}
	if !tunnelclient.Draining(r.Context()) && !stoppedOutside {
		return false
	}
	return tunnelclient.Refuse(r)
}
