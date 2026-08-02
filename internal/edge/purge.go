package edge

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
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

// ListenPurge binds socketPath (removing any stale file left behind by a
// crashed previous instance) and serves purge requests scoped to host —
// host is fixed here, never taken from the request, so a compromised or
// buggy instance can only ever purge its own cache entries.
func ListenPurge(socketPath, host string, cache *Cache) (*PurgeListener, error) {
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, err
	}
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
	go srv.Serve(ln) //nolint:errcheck // Close() below triggers the expected ErrServerClosed
	return p, nil
}

func (p *PurgeListener) Close() error {
	return p.srv.Close()
}
