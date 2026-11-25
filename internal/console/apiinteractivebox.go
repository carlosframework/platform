// The console's box door (rootfs apps spec §5.10/C9, Plan 6 Task 11): GET
// /api/box/interactive/{id}, a WebSocket. The box that owns a session's
// instance dials it from the session's grant (Task 12) and the console
// splices it to the waiting CLI (interactivehub.go).
//
// GATE: the box authenticates with the session's own token
// (X-Carlos-Session-Token, the grant's bearer, checked against the hash the
// hub keeps, in constant time) and, for an instance placed on a fleet, with
// a fleet identity of that fleet: the store door's two headers,
// "Authorization: Bearer <token>" and "Carlos-Tunnel-Name: <fleet>/<label>",
// of an active box of the fleet the session's record names, in a fleet the
// session's account owns (fleetIdentityOK). Every refusal is the same
// http.NotFound, so the door says nothing about which ids exist, which are
// ended, or whose they are; a second attach to a live session is 409.
//
// LIFETIMES (PF-4): the door reads and writes no instance record. It checks
// the hub, the token and the registry, against the fleet Task 10 stored on
// the hub session at admission, so lifetimesExempt names its prefix and the
// box's leg, open as long as the session, holds no unit. The session's end
// is Task 10's end step, in its own unit.
package console

import (
	"crypto/subtle"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/registry"
)

// boxLabelShape bounds a platform box's X-Carlos-Box header, which is used
// only in the End and the audit row: anything else is dropped.
var boxLabelShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// handleBoxInteractive is the box door. Before the upgrade, in order: a
// host-claim console (409 RFS-6-C35); an id that is not a session id, not
// active in this console's hub (reserved, ended, pending, pruned or
// unknown), a wrong session token, or a fleet session without its fleet's
// identity (404, all the same); a session a box already took (409). Then
// the WebSocket, handed to the waiting session, which splices it.
func (s *Server) handleBoxInteractive(w http.ResponseWriter, r *http.Request) {
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimInteractiveUnsupportedMsg)
		return
	}
	h := s.interactive
	id := r.PathValue("id")
	if !interactive.ValidID(id) {
		http.NotFound(w, r)
		return
	}
	sess := h.activeSession(id)
	if sess == nil || !interactive.TokenMatches(r.Header.Get(interactive.HeaderToken), sess.tokenHash) {
		http.NotFound(w, r)
		return
	}
	label := ""
	if sess.fleet != "" {
		name := r.Header.Get("Carlos-Tunnel-Name")
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		reg, err := h.registry(s.cfg.Registry)
		if !bearer || err != nil || !fleetIdentityOK(reg, name, token, sess.fleet, sess.acct) {
			http.NotFound(w, r)
			return
		}
		_, label, _ = strings.Cut(name, "/")
	} else if b := r.Header.Get("X-Carlos-Box"); boxLabelShape.MatchString(b) {
		label = b
	}
	if !h.claimAttach(id) {
		// Either a box already took it (409), or the session ended since the
		// lookup above (404, as any ended id).
		if h.activeSession(id) == nil {
			http.NotFound(w, r)
			return
		}
		http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
		return
	}
	box := &boxConn{box: label, done: make(chan struct{})}
	upgraded := false
	interactive.NewServer(func(ws *websocket.Conn) {
		upgraded = true
		// The hijacked connection keeps the server's ReadTimeout deadlines;
		// the splice sets the leg's own.
		_ = ws.SetDeadline(time.Time{})
		box.ws = ws
		if h.beforeHandoff != nil {
			h.beforeHandoff(id)
		}
		select {
		case sess.attach <- box:
			<-box.done
		case <-sess.over:
			// The session ended before it took the box: nothing was sent.
		}
	}).ServeHTTP(w, r)
	if !upgraded {
		// The handshake refused (no subprotocol, not an upgrade): the
		// session is free for its box.
		h.releaseAttach(id)
	}
}

// fleetIdentityOK reports whether name and token are a fleet identity the
// box door accepts for a session on wantFleet of wantAccount (PF-16): name
// is "<fleet>/<label>" with fleet wantFleet; the fleets table says
// wantFleet belongs to wantAccount (FleetOwners, the hub's rule from fleet
// public routes; an error reading it refuses); the box is registered and
// active; and the sha256 hex of token is its TokenHash (mintFleetToken's
// convention), compared in constant time. A link's channel name
// (registry.LinkOfChannel, linked deployments spec §6.2) is refused first,
// before anything is read: a link credential is never a fleet identity.
func fleetIdentityOK(reg consoleRegistry, name, token, wantFleet, wantAccount string) bool {
	ok, err := fleetIdentityCheck(reg, name, token, wantFleet, wantAccount)
	return ok && err == nil
}

// fleetIdentityCheck is fleetIdentityOK's predicate with the registry's
// failures kept apart: (false, nil) is a mismatch, and a non-nil error
// means the evidence could not be read (FleetOwners or the box listing
// failed), so nothing was decided. fleetIdentityOK folds both into false.
// A link's channel name is a mismatch, refused before anything is read.
func fleetIdentityCheck(reg consoleRegistry, name, token, wantFleet, wantAccount string) (bool, error) {
	if _, isLink := registry.LinkOfChannel(name); isLink {
		return false, nil
	}
	fleet, label, ok := strings.Cut(name, "/")
	if !ok || fleet != wantFleet || !registry.ValidTunnelName(label) || token == "" || wantAccount == "" {
		return false, nil
	}
	owners, err := reg.FleetOwners()
	if err != nil {
		return false, err
	}
	if owners[wantFleet] != wantAccount {
		return false, nil
	}
	box, err := findFleetBox(reg, fleet, label)
	if err != nil {
		return false, err
	}
	if box == nil || box.Status != "active" {
		return false, nil
	}
	return subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(box.TokenHash)) == 1, nil
}
