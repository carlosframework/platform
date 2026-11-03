package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The hostname history in the serving console (nearest-region never-reuse,
// spec docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md).
//
// Every data-kind create writer marks its hostname (provision.MarkHostUsed)
// after every other check of its door and immediately before the call that
// persists the record: the create-only record write with lifetimes off and
// for sidecars, BeginAllocation with lifetimes on. Exempt kinds (static,
// service) never mark. Until the history is active a mark already there
// passes; once active it refuses the create (S1). A store that cannot be
// read or written refuses in every mode (S2).
//
// The history is made active, and invalidated by an operator, only offline,
// with the console stopped (hostsused_activate.go, Paul's cut on #404). The
// serving console reads the mode once at start and runs the start-up check
// (hostsused_tripwire.go) before it serves a data-kind create; it can move
// an active history to invalidated itself (a record the history does not
// cover, an unmarked allocation in recovery), never the other way.

// The approved strings (docs/superpowers/notes/copy/nearest-region-never-reuse.md and -b.md).
func msgHostUsed(host string) string { // S1
	return host + " is in use or has held an app's data before, so it can't be created. Choose another address."
}

func msgHostUnchecked(host string) string { // S2
	return "Could not check whether " + host + " is free. Try again."
}

const (
	msgHostsInvalidated = "New instances can't be created right now. Try again later." // S5
	msgPlacementFixed   = "An app's placement can't be changed once it exists."        // S3
)

// msgHostsTargetUnexamined is S4: target is a region's place name, or
// "fleet <name>".
func msgHostsTargetUnexamined(target string) string {
	return "New instances can't be created on " + target + " yet. Choose another region."
}

// msgFleetInventoried is N9: an add-box (or reactivation) on a fleet the
// history recorded, once active.
func msgFleetInventoried(fleet string) string {
	return "Fleet " + fleet + " can't take another box yet. Ask the platform's operator to add the box."
}

// D1-D3, the operator log line and the pages.
const msgAppRegionsWaitForHistory = "app regions are off until the hostname history is complete"

func msgHostsPageUncovered(key string) string {
	return "the hostname history is invalidated: " + key + " is a record the history does not cover"
}

func msgHostsPagePendingCreate(host string) string {
	return "the hostname history is invalidated: a pending create for " + host + " would publish a record the history does not cover"
}

// hostsHistory is the process's copy of control/hosts-used/@mode. One
// console process serves a deployment, and nothing else changes the mode
// while it runs: activation and operator invalidation need it stopped.
type hostsHistory struct {
	mu    sync.Mutex
	state provision.HostsState // Mode "" until read
	etag  string
	// verified is the start-up check's result (hostsTripwire): until it
	// has passed, an active history admits no data-kind create and keeps
	// the region switch off.
	verified bool
	// latched is a breach this process found and could not yet write: the
	// reason, held as invalidated whatever the store says, until the write
	// lands (invalidateHosts).
	latched string
}

// reset forgets the state, so the next caller reads the store again: a
// console start, as far as the history goes (tests use it to restart).
func (h *hostsHistory) reset() {
	h.mu.Lock()
	h.state, h.etag, h.verified = provision.HostsState{}, "", false
	h.mu.Unlock()
}

// loadHostsLocked reads the state if it has not been read. A failed read is
// not held: the next caller reads again, and refuses meanwhile. A console
// with no control store writes no records and reads incomplete. The caller
// holds s.hosts.mu.
func (s *Server) loadHostsLocked(ctx context.Context) error {
	if s.hosts.state.Mode != "" {
		return nil
	}
	if s.cfg.Releases == nil {
		s.hosts.state = provision.HostsState{Mode: provision.HostsModeIncomplete}
		return nil
	}
	st, etag, err := provision.ReadHostsState(ctx, s.cfg.Releases)
	if err != nil {
		return err
	}
	if s.hosts.latched != "" && st.Mode == provision.HostsModeActive {
		// A breach this process found and has not yet written: the
		// store's active is stale.
		st = provision.HostsState{Mode: provision.HostsModeInvalidated, Reason: s.hosts.latched, Closed: st.Closed}
	}
	s.hosts.state, s.hosts.etag = st, etag
	return nil
}

// hostsMode is the history mode, read the first time it is needed.
func (s *Server) hostsMode(ctx context.Context) (string, error) {
	st, err := s.hostsState(ctx)
	return st.Mode, err
}

// hostsState is a copy of the whole state, read the first time it is needed.
func (s *Server) hostsState(ctx context.Context) (provision.HostsState, error) {
	s.hosts.mu.Lock()
	defer s.hosts.mu.Unlock()
	if err := s.loadHostsLocked(ctx); err != nil {
		return provision.HostsState{}, err
	}
	return s.hosts.state, nil
}

// LoadHostsMode reads the history's state at console start and, when it is
// active, runs the start-up check before the console serves (spec §4). A
// check that cannot finish keeps data-kind creates refused and the region
// switch off, and runs again in the background until it does. With app
// regions switched on and the history not active, it says once that they
// stay off.
func (s *Server) LoadHostsMode(ctx context.Context) {
	mode, err := s.hostsMode(ctx)
	if err != nil {
		log.Printf("console: hosts used: read the mode at start: %v (data-kind creates are refused until it reads)", err)
		go s.RunHostsTripwire(context.WithoutCancel(ctx))
		return
	}
	if mode == provision.HostsModeActive {
		if err := s.hostsTripwire(ctx); err != nil {
			log.Printf("console: hosts used: the start-up check could not finish: %v (data-kind creates are refused until it does; it runs again in the background)", err)
			go s.RunHostsTripwire(context.WithoutCancel(ctx))
		}
		mode, _ = s.hostsMode(ctx)
	}
	if s.cfg.AppRegions && s.cfg.HomeRegion != "" && mode != provision.HostsModeActive {
		log.Printf("console: %s", msgAppRegionsWaitForHistory)
	}
}

// hostsCached is the held state and the check's result, without a read.
// For callers with no request to fail (appRegionsOn, the region
// candidates), which read unknown as not active.
func (s *Server) hostsCached() (provision.HostsState, bool) {
	s.hosts.mu.Lock()
	defer s.hosts.mu.Unlock()
	return s.hosts.state, s.hosts.verified
}

// hostsActive reports whether the held mode is active and the start-up
// check has passed: the condition for the region switch.
func (s *Server) hostsActive() bool {
	st, verified := s.hostsCached()
	return st.Mode == provision.HostsModeActive && verified
}

// regionExamined reports whether a data-kind create may be placed in the
// record-vocabulary region code once active: the home ("") always, any
// other region only if activation examined it.
func regionExamined(st provision.HostsState, code string) bool {
	return code == "" || slices.Contains(st.Examined, "region:"+code)
}

// hostsTargetRefusal is S4 (spec §3): once the history is active, a
// data-kind create placed on a region or fleet activation did not examine,
// or on a closed fleet, is refused. Pools are not a separate target: their
// boxes are on the roster through their edges files. Before activation, and
// for exempt kinds (the caller's check), nothing is refused. A mode that
// cannot be read refuses (S5). It reads only the held state: the doors call
// it early, before anything is provisioned; gateDataCreate adds the
// coverage check before the mark.
func (s *Server) hostsTargetRefusal(ctx context.Context, region string) *doorRefusal {
	st, err := s.hostsState(ctx)
	if err != nil {
		log.Printf("console: hosts used: read the mode to place a create on %q: %v", region, err)
		return &doorRefusal{http.StatusServiceUnavailable, msgHostsInvalidated}
	}
	if st.Mode != provision.HostsModeActive {
		return nil
	}
	if fleet, ok := registry.FleetPlacement(region); ok {
		if slices.Contains(st.Closed, "fleet:"+fleet) || !slices.Contains(st.Examined, "fleet:"+fleet) {
			return &doorRefusal{http.StatusConflict, msgHostsTargetUnexamined("fleet " + fleet)}
		}
		return nil
	}
	if !regionExamined(st, region) {
		return &doorRefusal{http.StatusConflict, msgHostsTargetUnexamined(s.placeOf(region, s.candsOrHome(ctx)))}
	}
	return nil
}

// hostsCoverageRefusal is the rest of S4 once active: the region's or
// fleet's targets now are all ones activation scanned (a fleet's or
// region's target set is fixed once recorded). A box added to a fleet
// since is refused at its own door (fleetGrowthRefusal); a box that joins
// a region does so from infra, so a create there is refused here until
// the history is completed again. Targets that cannot be read refuse (S5).
// It reads the edges files (one snapshot, which also names the place), or
// the registry for a fleet, once per data-kind create while the history is
// active.
func (s *Server) hostsCoverageRefusal(ctx context.Context, region string) *doorRefusal {
	st, err := s.hostsState(ctx)
	if err != nil || st.Mode != provision.HostsModeActive {
		return nil // hostsTargetRefusal has refused an unreadable mode
	}
	var now, recorded []string
	place := ""
	if fleet, ok := registry.FleetPlacement(region); ok {
		place = "fleet " + fleet
		recorded = st.FleetTargets["fleet:"+fleet]
		reg, err := openRegistry(s.cfg.Registry)
		var fl *registry.Fleet
		if err == nil {
			fl, err = reg.GetFleet(fleet)
		}
		if err == nil && fl != nil {
			now, err = rosterFleet(reg, *fl)
		}
		if err != nil || fl == nil {
			log.Printf("console: hosts used: read fleet %s's targets: %v", fleet, err)
			return &doorRefusal{http.StatusServiceUnavailable, msgHostsInvalidated}
		}
	} else {
		if s.cfg.Releases == nil {
			return nil
		}
		snap, err := readEdgesSnapshot(ctx, s.cfg.Releases)
		if err != nil || !snap.Complete {
			log.Printf("console: hosts used: read the edges files to check region %q's targets: %v (complete %v)", region, err, snap.Complete)
			return &doorRefusal{http.StatusServiceUnavailable, msgHostsInvalidated}
		}
		now, recorded = rosterRegions(snap)["region:"+region], st.RegionTargets
		place = snapshotPlaceName(snap, region, s.homeRegionOut(region))
	}
	for _, t := range now {
		if !slices.Contains(recorded, t) {
			if place == "" {
				place = "the home region"
			}
			log.Printf("console: hosts used: %s on %q was not scanned when the history was completed", t, region)
			return &doorRefusal{http.StatusConflict, msgHostsTargetUnexamined(place)}
		}
	}
	return nil
}

// snapshotPlaceName is a region's place name from the snapshot already
// read (placeOf's rule: the AWS region its boxes publish, else fallback),
// so the refusal costs no second read.
func snapshotPlaceName(snap edgesSnapshot, code, fallback string) string {
	regions := map[string]int{}
	for _, f := range snap.Files {
		if f.Placement == code && f.Region != "" {
			regions[f.Region]++
		}
	}
	return geo.PlaceName(majority(code, regions), fallback)
}

// gateDataCreate is every data-kind create's whole admission, at the one
// place each create writer passes before its mark (createRecordMarked,
// createSidecarMarked, the lifetime create): S5 (admitDataCreate), then S4
// (hostsTargetRefusal and hostsCoverageRefusal). The instance and sidecar
// doors also refuse early, before provisioning; the seed and import doors
// rely on this.
func (s *Server) gateDataCreate(ctx context.Context, host, region string) *doorRefusal {
	if ref := s.admitDataCreate(ctx, host); ref != nil {
		return ref
	}
	if ref := s.hostsTargetRefusal(ctx, region); ref != nil {
		return ref
	}
	return s.hostsCoverageRefusal(ctx, region)
}

// fleetGrowthRefusal is the add-box door's check (Paul's ruling on #404):
// once the history is active, a fleet activation recorded (examined or
// closed) takes no new or reactivated box. Growing it means invalidating
// the history, adding the box, and completing the history again. A mode
// that cannot be read refuses.
func (s *Server) fleetGrowthRefusal(ctx context.Context, fleet string) *doorRefusal {
	st, err := s.hostsState(ctx)
	if err != nil {
		log.Printf("console: hosts used: read the mode to add a box to fleet %s: %v", fleet, err)
		return &doorRefusal{http.StatusServiceUnavailable, "could not add the box — try again"}
	}
	if st.Mode == provision.HostsModeActive && (slices.Contains(st.Examined, "fleet:"+fleet) || slices.Contains(st.Closed, "fleet:"+fleet)) {
		return &doorRefusal{http.StatusConflict, msgFleetInventoried(fleet)}
	}
	return nil
}

// admitDataCreate is a data-kind create door's admission: S5 once
// invalidated, and S5 while an active history's start-up check has not
// passed. An unreadable mode refuses with S2 for host, as the mark would.
func (s *Server) admitDataCreate(ctx context.Context, host string) *doorRefusal {
	s.hosts.mu.Lock()
	defer s.hosts.mu.Unlock()
	if err := s.loadHostsLocked(ctx); err != nil {
		log.Printf("console: hosts used: read the mode to admit a create of %s: %v", host, err)
		return &doorRefusal{http.StatusServiceUnavailable, msgHostUnchecked(host)}
	}
	switch {
	case s.hosts.state.Mode == provision.HostsModeInvalidated,
		s.hosts.state.Mode == provision.HostsModeActive && !s.hosts.verified:
		return &doorRefusal{http.StatusServiceUnavailable, msgHostsInvalidated}
	}
	return nil
}

// hostsInvalidateRetry is how long a breach's unwritten invalidation waits
// before it is written again.
var hostsInvalidateRetry = 30 * time.Second

var errHostsNotActive = errors.New("console: hosts used: the history is not active")

// invalidateHosts moves an active history to invalidated (spec §4) when
// this process finds a breach. Under the lock every admission takes, it
// writes the mode; a write that fails latches invalidated in the process
// before the lock is released, so no later create is admitted, and the
// write is retried until it lands. Then it pages, whether or not the write
// landed.
func (s *Server) invalidateHosts(ctx context.Context, reason string) error {
	s.hosts.mu.Lock()
	if err := s.loadHostsLocked(ctx); err != nil || s.hosts.state.Mode != provision.HostsModeActive {
		if err == nil {
			err = errHostsNotActive
		}
		s.hosts.mu.Unlock()
		if !errors.Is(err, errHostsNotActive) {
			// The mode could not be read: the breach is still a breach.
			s.latchLocked(reason)
			go s.persistInvalidation(context.WithoutCancel(ctx), reason)
			s.pageInvalidation(ctx, reason)
			return nil
		}
		return err
	}
	next := provision.HostsState{Mode: provision.HostsModeInvalidated, Reason: reason, Closed: s.hosts.state.Closed,
		Examined: s.hosts.state.Examined, FleetTargets: s.hosts.state.FleetTargets, RegionTargets: s.hosts.state.RegionTargets,
		At: time.Now().UTC()}
	etag, err := provision.WriteHostsState(ctx, s.cfg.Releases, next, s.hosts.etag)
	if err == nil {
		s.hosts.state, s.hosts.etag, s.hosts.latched = next, etag, ""
	} else {
		s.hosts.latched = reason
		s.hosts.state = next
		s.hosts.etag = ""
		log.Printf("console: hosts used: write the invalidation: %v (new instances stay refused here; writing it again every %s)", err, hostsInvalidateRetry)
		go s.persistInvalidation(context.WithoutCancel(ctx), reason)
	}
	s.hosts.mu.Unlock()
	s.pageInvalidation(ctx, reason)
	return nil
}

// latchLocked takes the lock and latches reason.
func (s *Server) latchLocked(reason string) {
	s.hosts.mu.Lock()
	s.hosts.latched = reason
	s.hosts.state = provision.HostsState{Mode: provision.HostsModeInvalidated, Reason: reason}
	s.hosts.etag = ""
	s.hosts.mu.Unlock()
}

func (s *Server) pageInvalidation(ctx context.Context, reason string) {
	log.Printf("console: %s", reason)
	if err := alerting.Page(ctx, alerting.LevelIncident, reason, reason); err != nil {
		log.Printf("console: hosts used: page the invalidation: %v", err)
	}
}

// persistInvalidation writes a latched breach until the store holds it, or
// holds anything but active.
func (s *Server) persistInvalidation(ctx context.Context, reason string) {
	for {
		time.Sleep(hostsInvalidateRetry)
		s.hosts.mu.Lock()
		if s.hosts.latched == "" {
			s.hosts.mu.Unlock()
			return
		}
		st, etag, err := provision.ReadHostsState(ctx, s.cfg.Releases)
		if err == nil && st.Mode != provision.HostsModeActive {
			s.hosts.latched = ""
			s.hosts.state, s.hosts.etag = st, etag
			s.hosts.mu.Unlock()
			return
		}
		if err == nil {
			next := st
			next.Mode, next.Reason, next.At = provision.HostsModeInvalidated, reason, time.Now().UTC()
			if tag, werr := provision.WriteHostsState(ctx, s.cfg.Releases, next, etag); werr == nil {
				s.hosts.latched = ""
				s.hosts.state, s.hosts.etag = next, tag
				s.hosts.mu.Unlock()
				return
			}
		}
		s.hosts.mu.Unlock()
	}
}

// recoveryMark is lifetime recovery's mark step (spec §2), before it
// publishes an allocation: once the history is active (or invalidated) the
// hostname must already be marked, and an absent mark invalidates the
// history and leaves the allocation pending; before that it marks
// create-only, a mark already there passing. It answers whether the
// allocation may publish.
func (s *Server) recoveryMark(ctx context.Context, a Allocation) bool {
	mode, err := s.hostsMode(ctx)
	if err != nil {
		log.Printf("console: lifetimes: allocation %s of %s: read the hostname history's mode: %v (pending)", a.OpID, a.Host, err)
		return false
	}
	switch mode {
	case provision.HostsModeActive, provision.HostsModeInvalidated:
		used, err := provision.HostIsUsed(ctx, s.cfg.Releases, a.Host)
		if err != nil {
			log.Printf("console: lifetimes: allocation %s of %s: read its mark: %v (pending)", a.OpID, a.Host, err)
			return false
		}
		if used {
			return true
		}
		if mode == provision.HostsModeActive {
			if err := s.invalidateHosts(ctx, msgHostsPagePendingCreate(a.Host)); err != nil {
				log.Printf("console: lifetimes: allocation %s of %s: invalidate the hostname history: %v", a.OpID, a.Host, err)
			}
		}
		return false
	}
	if _, err := provision.MarkHostUsed(ctx, s.cfg.Releases, provision.HostUse{Host: a.Host, Account: a.Account, App: a.App,
		Kind: "instance", Source: "recovery", At: time.Now().UTC()}); err != nil {
		log.Printf("console: lifetimes: allocation %s of %s: mark its hostname: %v (pending)", a.OpID, a.Host, err)
		return false
	}
	return true
}

// hostsUsedError carries a mark refusal out of a create core that answers
// errors (createRecordWithLifetimeLocked, createRecordMarked);
// lifetimeCreateRefusal turns it back into its door refusal.
type hostsUsedError struct{ ref doorRefusal }

func (e *hostsUsedError) Error() string { return "console: hosts used: " + e.ref.Msg }

// markResult is what one mark found.
type markResult int

const (
	markPass     markResult = iota + 1 // marked: fresh, or already there before the history is active
	markConflict                       // a mark was there already, and the history is active
)

// markHost is the mark step: the mode, then the create-only mark. A refusal
// is the door's answer; otherwise it reports whether the create may go on.
// A conflict once active is the caller's to judge (markForCreate,
// markBeforeCreate).
func (s *Server) markHost(ctx context.Context, u provision.HostUse) (markResult, *doorRefusal) {
	mode, err := s.hostsMode(ctx)
	if err != nil {
		log.Printf("console: hosts used: read the mode for %s: %v", u.Host, err)
		return 0, &doorRefusal{http.StatusServiceUnavailable, msgHostUnchecked(u.Host)}
	}
	if mode == provision.HostsModeInvalidated {
		return 0, &doorRefusal{http.StatusServiceUnavailable, msgHostsInvalidated}
	}
	if u.At.IsZero() {
		u.At = time.Now().UTC()
	}
	fresh, err := provision.MarkHostUsed(ctx, s.cfg.Releases, u)
	if err != nil {
		log.Printf("console: hosts used: mark %s: %v", u.Host, err)
		return 0, &doorRefusal{http.StatusServiceUnavailable, msgHostUnchecked(u.Host)}
	}
	if fresh || mode != provision.HostsModeActive {
		return markPass, nil
	}
	return markConflict, nil
}

// markForCreate marks u.Host for a create whose door has already settled
// that no record of its own stands under the key (the lifetime create's
// step 2). A mark already there refuses once the history is active (S1),
// whoever wrote it: an earlier record's, or a concurrent create's.
func (s *Server) markForCreate(ctx context.Context, u provision.HostUse) *doorRefusal {
	res, ref := s.markHost(ctx, u)
	if ref != nil {
		return ref
	}
	if res == markConflict {
		return &doorRefusal{http.StatusConflict, msgHostUsed(u.Host)}
	}
	return nil
}

// markBeforeCreate is the mark for a create-only writer that has not read
// its own key (lifetimes off, sidecars). On a conflict once active it reads
// the key: a record there is this create's own duplicate, answered as the
// write would (release.ErrCASConflict), so a create retried after its record
// landed gets the door's ordinary answer and not S1. Anything else is S1. A
// failed read refuses (S2). The read costs nothing until a mark conflicts.
func (s *Server) markBeforeCreate(ctx context.Context, u provision.HostUse, key string) error {
	res, ref := s.markHost(ctx, u)
	if ref != nil {
		return &hostsUsedError{*ref}
	}
	if res != markConflict {
		return nil
	}
	_, _, err := s.cfg.Releases.Get(ctx, key)
	switch {
	case err == nil:
		return release.ErrCASConflict
	case errors.Is(err, os.ErrNotExist):
		return &hostsUsedError{doorRefusal{http.StatusConflict, msgHostUsed(u.Host)}}
	}
	log.Printf("console: hosts used: read %s after a conflicting mark: %v", key, err)
	return &hostsUsedError{doorRefusal{http.StatusServiceUnavailable, msgHostUnchecked(u.Host)}}
}

// recordUse is the mark a data-kind instance record's create writes.
func recordUse(rec provision.Record) provision.HostUse {
	return provision.HostUse{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: rec.KindOrDefault(), Source: "create"}
}

// createRecordMarked is the lifetimes-off create of an instance record
// (the instance, seed and import doors): for a data kind, its admission
// (gateDataCreate) and its mark, then provision.CreateRecord. Exempt kinds
// write as before. It holds the app lock, as the lifetime create does, so
// carlos apps place's check of the app's records holds through its writes
// (placeAppTarget), and then the hostname exclusion (the lock table's order,
// lifetimes.go), so the regional recheck (#447) and the write are one hold
// against a placements PUT.
func (s *Server) createRecordMarked(ctx context.Context, rec provision.Record) error {
	defer s.lockApp(rec.Account, rec.App)() // record writes hold the app lock (recordlock.go)
	defer s.lockHostname(rec.Host)()
	return s.createRecordMarkedLocked(ctx, rec)
}

// createRecordMarkedLocked shares the ordinary create checks under both locks.
func (s *Server) createRecordMarkedLocked(ctx context.Context, rec provision.Record) error {
	if err := s.demoRecordReservation(ctx, rec); err != nil {
		return err
	}
	// The regional recheck (spec §6.3): a regional claim written since the
	// door's first check refuses the create before anything is marked.
	if err := s.regionalRecheck(ctx, rec); err != nil {
		return err
	}
	// The first-kind boundary (rootfs.go): under the lock, before the mark.
	if err := s.firstKindRecheck(ctx, rec); err != nil {
		return err
	}
	// The owned-environment boundary (teamenv.go): under the lock, the
	// environment the record binds is still one the door's scope may.
	if err := s.ownedBindingRecheck(ctx, rec); err != nil {
		return err
	}
	if rec.DataKind() {
		if ref := s.gateDataCreate(ctx, rec.Host, rec.Region); ref != nil {
			return &hostsUsedError{*ref}
		}
		if err := s.markBeforeCreate(ctx, recordUse(rec), provision.RecordKey(rec.Account, rec.App, rec.Host)); err != nil {
			return err
		}
	}
	if err := provision.CreateRecord(ctx, s.cfg.Releases, rec); err != nil {
		return err
	}
	instanceCreateStage(instanceCreateAfterRecordWrite, rec.Host) // still under both locks
	return nil
}

// createSidecarMarked is the sidecar door's create: a sidecar is always a
// data kind, admitted (gateDataCreate) and marked at its host, then
// provision.CreateSidecarRecord.
func (s *Server) createSidecarMarked(ctx context.Context, rec provision.SidecarRecord) error {
	defer s.lockApp(rec.Account, rec.App)() // record writes hold the app lock (recordlock.go)
	if ref := s.gateDataCreate(ctx, rec.Host, rec.Region); ref != nil {
		return &hostsUsedError{*ref}
	}
	u := provision.HostUse{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: "sidecar", Source: "create"}
	if err := s.markBeforeCreate(ctx, u, provision.SidecarRecordKey(rec.Account, rec.App, rec.Name)); err != nil {
		return err
	}
	return provision.CreateSidecarRecord(ctx, s.cfg.Releases, rec)
}
