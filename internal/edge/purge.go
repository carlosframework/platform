package edge

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
)

// PurgeListener is a per-instance, local-only channel for invalidating
// that instance's cache entries right after a write — see
// docs/superpowers/specs/2026-08-02-edge-cache-before-wake-design.md §3-4.
// It is deliberately NOT reachable over the network: an externally
// reachable purge endpoint would let anyone manufacture wake storms by
// force-purging popular pages, exactly what this feature exists to
// prevent.
type PurgeListener struct {
	ln  net.Listener
	srv *http.Server
}

type purgeRequest struct {
	Path  string `json:"path"`
	Query string `json:"query"`
}

// listenMu guards the umask-wrapped net.Listen call in ListenPurge. Since
// syscall.Umask is process-wide and not per-goroutine, concurrent ListenPurge
// calls (e.g., in carlos agent spawning multiple instances) must serialize
// around the umask change to avoid race windows where the socket is created
// world-connectable before being chmod'd to 0600.
var listenMu sync.Mutex

// ListenPurge binds socketPath (removing any stale file left behind by a
// crashed previous instance) and serves purge requests scoped to host.
//
// What that scoping actually guarantees: host is fixed here, at
// construction, and never taken from the request — purgeRequest carries
// only Path and Query, never a host — so no request body, however
// malicious or malformed, can make this listener purge any host other than
// the one it was built for. That closes a confused-deputy purge: an
// attacker (or a bug) cannot use one instance's control channel to reach
// into another host's cache entries THROUGH this listener.
//
// What it does NOT guarantee: that only the instance this listener was
// created for can ever reach it. Every exec-backed instance on a box runs
// as the SAME uid as the agent itself (they're its children, spawned by
// plain exec.Command with no uid change — see backend_exec.go), and the
// control socket path is deterministic (rt.Socket + ".control" —
// backend_exec.go), so a compromised or buggy exec-backed sibling can
// compute another host's control socket path and dial it directly, then
// issue it a purge for ITS host (never a third host — the guarantee above
// still holds inside that listener). The 0600 socket mode (see the umask
// dance below) keeps other UNIX users on the box out; it does nothing
// against a same-uid sibling, because same-uid processes can always open
// each other's 0600 sockets. Worst case from that gap: a misbehaving
// instance forces a sibling to re-fetch from ITS OWN backend on its next
// request — bounded by the same TTL ceiling (DefaultCacheMaxTTL) that
// already caps a lost purge, and it can never expose one host's cached
// response body to another, since each listener only ever touches the one
// host's cache keys it was built for.
//
// Unit-backed tenants (carlos-app@<host>.service, backend_unit.go) do NOT
// share this gap, or any control socket at all, because they don't share a
// uid with anything: DynamicUser=yes mints a fresh, unpredictable uid on
// every unit start, with no SupplementaryGroups — never the agent's uid,
// never another tenant's. That's the opposite problem from the one above:
// a DynamicUser tenant can't reach a same-uid sibling's control socket
// because it can't reach ANY control socket, including one built for
// itself. Unit-backed tenants have no purge listener wired up yet as a
// result (see backend_unit.go); their cached routes rely on the TTL
// ceiling alone until that gets its own design.
func ListenPurge(socketPath, host string, cache *Cache) (*PurgeListener, error) {
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	// Create the socket with umask 0177 to prevent a world-connectable race window.
	// syscall.Umask is process-wide, so we serialize around it with listenMu
	// to protect against concurrent ListenPurge calls (e.g., in carlos agent
	// spawning multiple instances).
	listenMu.Lock()
	prevUmask := syscall.Umask(0177)
	ln, err := net.Listen("unix", socketPath)
	syscall.Umask(prevUmask)
	listenMu.Unlock()

	if err != nil {
		return nil, err
	}

	// Defensive chmod as backstop (no longer load-bearing, but kept for defense-in-depth).
	if err := os.Chmod(socketPath, 0600); err != nil {
		ln.Close()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /purge", func(w http.ResponseWriter, r *http.Request) {
		var req purgeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		cache.PurgeURL(host, req.Path, req.Query)
		w.WriteHeader(http.StatusOK)
	})

	srv := &http.Server{Handler: mux}
	p := &PurgeListener{ln: ln, srv: srv}
	// Close (below) closes p.ln directly, not through srv — so the error
	// Serve returns here is whatever a closed-listener Accept produces, not
	// necessarily http.ErrServerClosed. Either way it's expected and unused.
	go srv.Serve(ln) //nolint:errcheck
	return p, nil
}

// Close stops accepting purge requests, removes the socket file, and tears
// down any connection already accepted before this call — in that order,
// and both steps matter independently:
//
//  1. p.ln.Close() first, deterministically unlinking the socket file and
//     ending Accept regardless of whether the Serve goroutine ListenPurge
//     started has ever been scheduled. p.srv.Close() alone can't be trusted
//     for this: net/http's Server only closes listeners its own Serve call
//     has already registered (in an internal map populated by Serve itself,
//     on entry — see trackListener in net/http/server.go), and a Close
//     arriving before that goroutine runs loses the race and finds nothing
//     registered — Serve then proceeds to Accept on a listener nobody asked
//     it to stop, and the socket file is never unlinked. Closing the raw
//     net.Listener sidesteps the tracking map entirely.
//  2. p.srv.Close() second, to tear down connections ALREADY accepted
//     before step 1 — closing only the listener stops new Accepts but does
//     nothing to a connection already handed off to its own handler
//     goroutine, which keeps right on serving requests over a still-open
//     keep-alive connection. A client that pooled such a connection could
//     otherwise keep issuing purges indefinitely after Close returned.
//     Calling srv.Close() after p.ln is already closed is harmless: closing
//     an already-closed (or never-registered) listener a second time is a
//     no-op error internally, swallowed here, while every connection
//     srv independently tracks in its own connection map — unrelated to
//     listener registration — still gets closed as intended.
//
// The returned error is p.ln's — the unlink guarantee callers actually
// depend on; srv.Close()'s error, if any, is dropped. Calling Close a
// second time (nobody does today) returns "use of closed network
// connection" from the second p.ln.Close().
func (p *PurgeListener) Close() error {
	err := p.ln.Close()
	p.srv.Close()
	return err
}
