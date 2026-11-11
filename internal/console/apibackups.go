// The backups door (member backups spec 2026-11-11 §1): what the console
// knows about one instance's copy, for `carlos instances backups`.

package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"

	"github.com/carlosframework/platform/internal/provision"
)

// handleAPIInstanceBackups answers GET .../instances/{host}/backups with
// backupsFor's view of the record. The instance family's order: the gate
// (principal first, then budget and bucket), then the byte-identical 404
// for a host that is badly shaped or names no record. It reads metadata
// only, so, like the other GET doors, it writes no activity row.
func (s *Server) handleAPIInstanceBackups(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	host := r.PathValue("host")
	// Shape-checked before the key builder, as the instance GET does it:
	// {host} arrives percent-decoded.
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("console: api instances backups %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return
	}
	// The read has its own deadline (backupsDeadline), so it runs on the
	// request's context, not the record read's shorter one.
	writeJSON(w, http.StatusOK, s.backupsFor(r.Context(), *rec))
}
