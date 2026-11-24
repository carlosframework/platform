package main

import (
	"io"
	"log"
	"net"
	"net/http"

	"github.com/carlosframework/platform/internal/consolefleet"
)

// The console's fleet socket (hub console spec §5,
// docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md):
// a second listener at consolefleet.Socket, in the runtime directory root's
// drop-in gives console.service, through which the hub's edge hands this
// console fleet boxes' replica and seeds calls. Only root can create the
// directory and only this unit's user can place a socket in it, so the edge
// can send the boxes' bearer tokens there without trusting a route record.

// attachWithFleetSocket is stop.attach for the console's server, with the
// fleet socket: the server is guarded first (guardFleetSocket), then
// attached, then the socket is opened when its directory is the console's
// and handed to stop to serve beside the TCP listener.
func attachWithFleetSocket(stop *consoleStop, srv *http.Server) {
	guardFleetSocket(srv)
	stop.attach(srv)
	if fl := openFleetSocket(consolefleet.Dir, consolefleet.Socket, log.Printf); fl != nil {
		stop.also = append(stop.also, fl)
	}
}

// guardFleetSocket makes srv safe to serve the fleet socket from as well as
// TCP: the handler answers only box doors on a unix listener
// (fleetSocketOnly), and net/http's own answer to "OPTIONS *", which runs
// before any handler, is turned off and given back to TCP alone (task 5
// review R1 P2).
func guardFleetSocket(srv *http.Server) {
	srv.DisableGeneralOptionsHandler = true
	srv.Handler = fleetSocketOnly(srv.Handler)
}

// fleetSocketOnly answers a request that arrived on a unix listener (the
// fleet socket) only when it is one of the box doors, and 404s the rest:
// the socket is the boxes' way in, never a second door to the console's
// pages or API.
func fleetSocketOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		la, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
		onSocket := la != nil && la.Network() == "unix"
		if onSocket && !consolefleet.BoxDoor(r) {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodOptions && r.RequestURI == "*" {
			// What net/http answers on TCP when its general OPTIONS
			// handler is on (globalOptionsHandler): an empty 200.
			w.Header().Set("Content-Length", "0")
			if r.ContentLength != 0 {
				_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 4<<10))
			}
			return
		}
		h.ServeHTTP(w, r)
	})
}
