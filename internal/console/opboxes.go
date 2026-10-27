package console

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// Boxes (/fleet/boxes): what /fleet showed before the operator pages, in
// the operator shell, with the background jobs table at the end. The reads
// below are the ones the dashboard shares with it, so both read the same
// way: each a direct read, once per view, with no cache (the operator
// pages are seldom viewed).

// now is the operator pages' clock: opNow, or time.Now when it is nil, so
// a &Server{} literal stays safe. Every operator handler and seam reads
// time through it.
func (s *Server) now() time.Time {
	if s.opNow != nil {
		return s.opNow()
	}
	return time.Now()
}

// opFleetJSON is status/fleet.json, read once. Nil with no error means no
// snapshot has been published yet.
func (s *Server) opFleetJSON(ctx context.Context, p *page) (*status.Fleet, error) {
	return FleetView(ctx, s.cfg.Releases)
}

// opHostRows is every box report, listed and read once, as HostRows'
// rows. complete is false when a listed report could not be read, was
// corrupt or oversized, or the listing was capped
// (status.LoadBoxesComplete, which costs no more requests than
// status.LoadBoxes): the rows are then the reports that were read, and the
// pages say some are missing rather than treat the rest as the whole fleet.
// A deployment with no bucket has no reports and is complete.
func (s *Server) opHostRows(ctx context.Context, p *page) (rows []HostRow, complete bool, err error) {
	if s.cfg.Releases == nil {
		return nil, true, nil
	}
	boxes, complete, err := loadBoxesConcurrently(ctx, s.cfg.Releases)
	if err != nil {
		return nil, false, err
	}
	return hostRowsFrom(boxes, s.now()), complete, nil
}

// opStorePending is the number of pending storage applications, read once
// under storeTimeout, for a store operator. It is nil, nil for anyone else
// and for a deployment with no bucket.
func (s *Server) opStorePending(ctx context.Context, p *page) (*int, error) {
	if p.Op == nil || !p.Op.StoreOperator || s.cfg.Releases == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	applications, err := s.pendingStoreApplications(ctx)
	if err != nil {
		return nil, err
	}
	n := len(applications)
	return &n, nil
}

// handleBoxes serves Boxes, for signed-in operators only, behind
// operatorOnly's 404-to-everyone gate.
func (s *Server) handleBoxes(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	p := s.opPage(addr, raw, "boxes")
	// The page's three bucket reads are independent and run at once:
	// status/fleet.json, the box reports, and (for a store operator) the
	// storage queue. Operator pages are seldom viewed and keep no cache.
	var (
		f                  *status.Fleet
		fleetErr, hostsErr error
		hosts              []HostRow
		complete           bool
		storeN             *int
		storeErr           error
	)
	runConcurrently(
		func() { f, fleetErr = s.opFleetJSON(ctx, &p) },
		func() { hosts, complete, hostsErr = s.opHostRows(ctx, &p) },
		func() {
			if p.Op.StoreOperator {
				storeN, storeErr = s.opStorePending(ctx, &p)
			}
		},
	)
	if fleetErr != nil {
		log.Printf("console: fleet view: %v", fleetErr)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read fleet status. Please try again.")
		return
	}
	// The private host detail is an EXTRA read on a page that already has its
	// answer: a bucket that won't list the boxes costs the operator the
	// per-host block, not the whole page, so this degrades with a log line
	// rather than turning a readable page into a 500. It says so (OPS-154)
	// where the Hosts table would be. A report that could not be read says
	// so too, above the rows that were.
	err := hostsErr
	switch {
	case err != nil:
		log.Printf("console: fleet hosts: %v", err)
		hosts = nil
		p.HostsUnread = opHostsUnread
	case !complete:
		log.Printf("console: fleet hosts: some box reports could not be read")
		p.HostsUnread = opHostsUnread
	}
	// Region labels (spec §5 rows 10, 11): box regions from the cached name
	// map, each app's stored region from SQLite and one registry listing.
	labels := map[string]string{}
	if f != nil {
		for _, b := range f.Boxes {
			if _, name := s.boxRegion(b.Label); name != "" {
				labels[b.Label] = name
			}
		}
	}
	for _, h := range hosts {
		if _, name := s.boxRegion(h.Label); name != "" {
			labels[h.Label] = name
		}
	}
	var appRegions map[string]string
	if f != nil {
		names := make([]string, 0, len(f.Apps))
		for _, a := range f.Apps {
			names = append(names, a.Name)
		}
		appRegions = s.fleetAppRegions(names)
	}
	p.Fleet, p.Hosts, p.BoxRegions, p.FleetAppRegions = f, hosts, labels, appRegions
	if p.Op.StoreOperator {
		if storeErr != nil {
			log.Printf("console: boxes storage queue: %v", storeErr)
		}
		p.StorePending, p.StoreQueueUnknown = storeN, storeN == nil
	}
	p.Jobs = opJobRows(s.jobs.Snapshot())
	s.render(w, http.StatusOK, "ops_boxes", p)
}

// memUsedPercent is the share of a host's memory in use, 0 to 100:
// MemTotalBytes less MemAvailBytes over MemTotalBytes. It is -1 when the
// host did not report both, or reported no total. It is the template func
// memUsedPct.
func memUsedPercent(m *status.BoxMetrics) int {
	if m == nil || m.MemTotalBytes == nil || m.MemAvailBytes == nil || *m.MemTotalBytes <= 0 {
		return -1
	}
	used := *m.MemTotalBytes - *m.MemAvailBytes
	return int(min(max(used*100 / *m.MemTotalBytes, 0), 100))
}

// memUsedBytes is a host's memory in use, MemTotalBytes less MemAvailBytes
// (never below zero), or nil when memUsedPercent has no figure. It is the
// template func memUsed: the Memory column's text is used over total, the
// same fraction its bar draws.
func memUsedBytes(m *status.BoxMetrics) *int64 {
	if memUsedPercent(m) < 0 {
		return nil
	}
	used := max(*m.MemTotalBytes-*m.MemAvailBytes, 0)
	return &used
}
