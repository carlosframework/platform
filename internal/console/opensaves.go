package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// A managed box says which instances' last changes may be on its own disk
// alone (status.Box.ManagedOpenSaves), and no removal ends its machine while
// one is (managedHoldReport). Most finish by themselves. For one that never
// will, a removal that stopped over them names them when it is asked for
// again, and goes on only once the request carries every one of those back.

// codeOpenSaves is the 409's code.
const codeOpenSaves = "unsaved_changes"

// openSavesError is the remove door's refusal over open saves.
type openSavesError struct{ Instances []unsavedInstance }

// Error is what a carlos command from before the question prints.
func (e *openSavesError) Error() string {
	return fmt.Sprintf("nothing changed. the last changes of %s may not be saved. update the carlos command, then run this again to see the choices", firstHosts(unsavedHosts(e.Instances)))
}

// writeOpenSaves answers err if it is the refusal, and reports whether it
// did.
func writeOpenSaves(w http.ResponseWriter, err error) bool {
	var e *openSavesError
	if !errors.As(err, &e) {
		return false
	}
	writeJSON(w, http.StatusConflict, map[string]any{"error": e.Error(), "code": codeOpenSaves, "instances": e.Instances})
	return true
}

// openSavesGate is asked before a removal of b stopped over open saves runs
// again. It answers the ones accepted, to be kept on the removal, or the
// refusal naming every one still open. The box's report now is what counts:
// saves that have finished since are not asked about. With no report to read
// the last one stands. Only a member is asked; a fleet's removal has nobody
// to ask box by box, so it waits again.
func (s *Server) openSavesGate(ctx context.Context, b managedBox, reason string, accepted acceptedUnsaved) (map[string]time.Time, error) {
	r := b.Removal
	if r == nil || r.Stopped != managedStopSavesOpen || r.LastReport == nil || reason != managedRemovalMember {
		return nil, nil
	}
	open := r.LastReport.OpenSaves
	beat, err := s.managedHeartbeat(ctx, b.Fleet, b.Label)
	if err != nil {
		log.Printf("console: managed remove %s/%s: open saves: %v", b.Fleet, b.Label, err)
	} else if counts, ok := managedHoldReport(r, beat); ok {
		if counts.HeldActive+counts.Registry+counts.Running > 0 {
			return nil, nil // it can still write: nothing to accept yet
		}
		open = counts.OpenSaves
	}
	if len(open) == 0 {
		return nil, nil
	}
	e := &openSavesError{}
	asked := false
	apps := s.openSaveApps(ctx, b.Fleet)
	for _, host := range slices.Sorted(maps.Keys(open)) {
		u := unsavedInstance{Host: host, App: apps[host], CreatedAt: open[host]}
		e.Instances = append(e.Instances, u)
		asked = asked || !slices.ContainsFunc(accepted, func(a unsavedInstance) bool { return a.Host == host && a.CreatedAt.Equal(u.CreatedAt) })
	}
	if asked {
		return nil, e
	}
	log.Printf("console: managed remove %s/%s: losing the last changes of %s was accepted", b.Fleet, b.Label, strings.Join(slices.Sorted(maps.Keys(open)), ", "))
	return open, nil
}

// openSaveApps is each of fleet's instances' app, for the question's list
// only: a record that cannot be read leaves its app unsaid.
func (s *Server) openSaveApps(ctx context.Context, fleet string) map[string]string {
	apps := map[string]string{}
	recs, _, _, err := s.fleetInventoryFor(ctx, fleet)
	if err != nil {
		log.Printf("console: fleet %s: open saves: records: %v", fleet, err)
	}
	for _, rec := range recs {
		apps[rec.Host] = rec.App
	}
	return apps
}
