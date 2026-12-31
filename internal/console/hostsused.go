package console

import (
	"context"
	"errors"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/objstore"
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
	// forgets counts the writes of the mode whose outcome is unknown, and
	// the restarts tests make: a first read begun before one is never
	// installed after it (lockHosts).
	forgets uint64
	// verified is the start-up check's result (hostsTripwire): until it
	// has passed, an active history admits no data-kind create and keeps
	// the region switch off.
	verified bool
	// latched is a breach this process found and could not yet write: the
	// reason, held as invalidated whatever the store says, until the write
	// lands (invalidateHosts).
	latched string
	// done is closed when this start's check (StartHostsCheck) stops
	// running: an attempt finished, or its context ended.
	done chan struct{}
	// request, listing and wait are the check's timing, for tests: each
	// single-object request's deadline (0 is hostsCheckRequest), each
	// listing's (0 is hostsCheckListing), and the wait between attempts
	// (nil is a timer). None is reset by reset.
	request time.Duration
	listing time.Duration
	wait    func(context.Context, time.Duration) bool
}

// reset forgets the state, so the next caller reads the store again: a
// console start, as far as the history goes (tests use it to restart).
func (h *hostsHistory) reset() {
	h.mu.Lock()
	h.forgetLocked()
	h.verified = false
	h.mu.Unlock()
}

// forgetLocked drops the held state, so the next caller reads the store
// again. The caller holds h.mu.
func (h *hostsHistory) forgetLocked() {
	h.state, h.etag = provision.HostsState{}, ""
	h.forgets++
}

// lockHosts takes s.hosts.mu with the state read. On an error the lock is
// not held. A failed read is not held either: the next caller reads again,
// and refuses meanwhile. A console with no control store writes no records
// and reads incomplete.
//
// This first read is made without the lock (#1952): a bucket that does not
// answer it costs each caller its own deadline, and nobody waits on
// another's. Callers that arrive before the state is held may each read it.
// (The writers that must read and write under one hold, admitManagedHistory
// and persistInvalidation, still do.)
func (s *Server) lockHosts(ctx context.Context) error {
	return s.lockHostsFrom(ctx, s.cfg.Releases)
}

// lockHostsFrom is lockHosts over store, for the start-up check, which
// holds the store it started with (StartHostsCheck).
func (s *Server) lockHostsFrom(ctx context.Context, store release.Store) error {
	for {
		s.hosts.mu.Lock()
		if s.hosts.state.Mode != "" {
			return nil
		}
		if store == nil {
			s.hosts.state = provision.HostsState{Mode: provision.HostsModeIncomplete}
			return nil
		}
		forgets := s.hosts.forgets
		s.hosts.mu.Unlock()
		st, etag, err := provision.ReadHostsState(ctx, store)
		if err != nil {
			return err
		}
		s.hosts.mu.Lock()
		if s.hosts.state.Mode == "" && s.hosts.forgets == forgets {
			s.holdHostsLocked(st, etag)
		}
		if s.hosts.state.Mode != "" {
			return nil
		}
		s.hosts.mu.Unlock() // dropped while this read was out: read again
	}
}

// holdHostsLocked holds a state just read. The caller holds s.hosts.mu.
func (s *Server) holdHostsLocked(st provision.HostsState, etag string) {
	if s.hosts.latched != "" && st.Mode == provision.HostsModeActive {
		// A breach this process found and has not yet written: the
		// store's active is stale.
		st = provision.HostsState{Mode: provision.HostsModeInvalidated, Reason: s.hosts.latched, Closed: st.Closed}
	}
	s.hosts.state, s.hosts.etag = st, etag
}

// hostsMode is the history mode, read the first time it is needed.
func (s *Server) hostsMode(ctx context.Context) (string, error) {
	st, err := s.hostsState(ctx)
	return st.Mode, err
}

// hostsModeFrom is hostsMode over store, the read under the check's
// request deadline.
func (s *Server) hostsModeFrom(ctx context.Context, store release.Store) (string, error) {
	rctx, cancel := context.WithTimeout(ctx, s.hostsCheckTimeout())
	defer cancel()
	if err := s.lockHostsFrom(rctx, store); err != nil {
		return "", err
	}
	defer s.hosts.mu.Unlock()
	return s.hosts.state.Mode, nil
}

// hostsState is a copy of the whole state, read the first time it is needed.
func (s *Server) hostsState(ctx context.Context) (provision.HostsState, error) {
	if err := s.lockHosts(ctx); err != nil {
		return provision.HostsState{}, err
	}
	defer s.hosts.mu.Unlock()
	return s.hosts.state, nil
}

// hostsStanding is the mode and whether it can be relied on yet, from one
// hold of the lock. pending is an active history whose start-up check has
// not passed: its marks may not cover what they claim to.
func (s *Server) hostsStanding(ctx context.Context) (mode string, pending bool, err error) {
	if err := s.lockHosts(ctx); err != nil {
		return "", false, err
	}
	defer s.hosts.mu.Unlock()
	return s.hosts.state.Mode, s.hosts.state.Mode == provision.HostsModeActive && !s.hosts.verified, nil
}

// StartHostsCheck reads the history's state at console start and, when it
// is active, runs the start-up check (spec §4) under work: the console's
// worker context, which a stop cancels. It returns a channel closed when
// the check stops running, for the stop to join (cmd/console starts it
// with workers.Spawn).
//
// It waits for the check's first attempt only until start is done (main
// gives the start 2 s, #1948); an attempt still running then goes on, so a slow
// listing costs the time it takes and creates are admitted the moment it
// finishes (#1789). On that expiry it returns at once, without the
// history's lock, which the attempt may hold through a request. Until the
// check has passed, data-kind creates are refused (S5) and the region
// switch stays off; an attempt that fails is tried again with backoff
// (runHostsCheck). With app regions switched on and the history not
// active, it says once that they stay off.
//
// The check reads and writes only the store it starts with, cfg.Releases
// now: cmd/console starts it after ConfigureClaimRuntime has installed the
// claim boundary there, and the check never reads the field again.
func (s *Server) StartHostsCheck(work, start context.Context) <-chan struct{} {
	store := s.cfg.Releases
	first := make(chan error, 1)
	done := make(chan struct{})
	s.hosts.mu.Lock()
	s.hosts.done = done
	s.hosts.mu.Unlock()
	go func() {
		defer close(done)
		s.runHostsCheck(work, store, first)
	}()
	select {
	case <-first:
	case <-start.Done():
		log.Printf("console: hosts used: the start-up check is still running (data-kind creates are refused until it passes)")
		return done
	}
	st, _ := s.hostsCached()
	if s.cfg.AppRegions && s.cfg.HomeRegion != "" && st.Mode != provision.HostsModeActive {
		log.Printf("console: %s", msgAppRegionsWaitForHistory)
	}
	return done
}

// LoadHostsMode is StartHostsCheck with one context for both: the check
// runs under ctx, and the start waits for its first attempt until ctx is
// done.
func (s *Server) LoadHostsMode(ctx context.Context) {
	s.StartHostsCheck(ctx, ctx)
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
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostsInvalidated}
	}
	if st.Mode != provision.HostsModeActive {
		return nil
	}
	if fleet, ok := registry.FleetPlacement(region); ok {
		if slices.Contains(st.Closed, "fleet:"+fleet) || !slices.Contains(st.Examined, "fleet:"+fleet) {
			return &doorRefusal{Status: http.StatusConflict, Msg: msgHostsTargetUnexamined("fleet " + fleet)}
		}
		return nil
	}
	if !regionExamined(st, region) {
		return &doorRefusal{Status: http.StatusConflict, Msg: msgHostsTargetUnexamined(s.placeOf(region, s.candsOrHome(ctx)))}
	}
	return nil
}

// hostsCoverageRefusal is the rest of S4 once active: the region's or
// fleet's targets now are all ones activation scanned (a fleet's or
// region's target set is fixed once recorded). A box added to a fleet
// since is refused at its own door (addFleetBoxRecorded); a box that joins
// a region does so from infra, so a create there is refused here until
// the history is completed again, unless the HA capacity observation
// proved it a group member (provenGroupTarget; its data bucket is still
// checked). Targets that cannot be read refuse (S5).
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
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostsInvalidated}
		}
	} else {
		if s.cfg.Releases == nil {
			return nil
		}
		snap, err := readEdgesSnapshot(ctx, s.cfg.Releases)
		if err != nil || !snap.Complete {
			log.Printf("console: hosts used: read the edges files to check region %q's targets: %v (complete %v)", region, err, snap.Complete)
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostsInvalidated}
		}
		now, recorded = rosterRegions(snap)["region:"+region], st.RegionTargets
		place = snapshotPlaceName(snap, region, s.homeRegionOut(region))
		now = slices.DeleteFunc(now, func(t string) bool { return s.provenGroupTarget(snap, region, t) })
	}
	for _, t := range now {
		if !slices.Contains(recorded, t) {
			if place == "" {
				place = "the home region"
			}
			log.Printf("console: hosts used: %s on %q was not scanned when the history was completed", t, region)
			return &doorRefusal{Status: http.StatusConflict, Msg: msgHostsTargetUnexamined(place)}
		}
	}
	return nil
}

// provenGroupTarget reports whether t is the box: target of a box the
// current HA capacity observation proved its region's group launched
// (provenGroupMember): such a box is not a target the history waits for
// (Paul's ruling on #421, 2026-11-06). Every replacement mints a new
// reference, and a group box starts from the launch template with a fresh
// disk, is never restored onto (durability §3.1 item 3), and holds only
// copies of state in its region's data bucket, which stays a target
// checked here. No observation, or one that is stale, proves nothing. Every
// file in snap naming the box must be the box's own (its key and box_id
// are its reference), so another file cannot hide behind a proven name.
func (s *Server) provenGroupTarget(snap edgesSnapshot, region, t string) bool {
	ref, ok := strings.CutPrefix(t, "box:")
	if !ok || !edgesfile.IsGroupReference(ref) {
		return false
	}
	for _, f := range snap.Files {
		if f.Box == ref && (f.Key != edgesfile.Key(ref) || f.BoxID != ref) {
			return false
		}
	}
	obs, ok := s.HACapacity()
	return ok && obs.provenGroupMember(region, ref)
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

const msgFleetBoxNotAdded = "could not add the box — try again"

// addFleetBoxRecorded is the add-box door's write, with the history's
// fleet rules around it. Once the history is active:
//
//   - A fleet the history recorded (examined or closed) takes no new or
//     reactivated box (N9, Paul's ruling on #404). Growing it means
//     invalidating the history, adding the box, and completing the
//     history again. The one exception is below.
//   - A fleet the history has not recorded was created since activation
//     (activation records every fleet on its roster, and refuses a
//     roster that changed under it). No box of it existed before, so
//     none can hold its old data, and no record can be placed on it
//     until it is recorded (S4). Its first add-box records it (#519),
//     naming the box: the fleet is examined, its targets its bucket, its
//     boxes so far and this one, and the label is its first box
//     (HostsState.FirstBox). Its next add-box is N9 like any other.
//     A bucket a closed fleet also uses was never scanned: the box is
//     added and the fleet left unrecorded, as before #519, to be
//     completed offline.
//
// The invariant (Paul's ruling on Astra r2, 2026-11-02): the mode is
// written before the box is added, and a box is never detached here.
// Two stores are written, the mode and the registry, and the mode write
// can err and still land, even after a read that says it has not. So a
// failure to read the mode or the fleet's targets, or to write the mode,
// answers 503 and leaves the registry as it was; a mode write that errs
// also forgets the held state, so the next caller reads the store. A
// recorded fleet's add-box of its first-box label, while no box of that
// label is active, completes the enrollment: the label's target is already
// recorded. Whatever failed, the same add-box again finishes it
// (TestNewFleetEnrollmentSimulation). A registry add that fails answers
// its error: if it landed with the reply lost, the box is active and
// recorded, and rotate-token gives it a token.
//
// It all runs under the lock every admission takes, so two add-boxes on a
// new fleet cannot both record it. A mode that cannot be read refuses.
// err is AddFleetBox's, for the door to tell a duplicate from a failure.
//
// What examining at the first box takes on trust (#519, Paul's ruling
// 2026-11-02 on Astra r1, P1 1): the console never reads a fleet's bucket
// or boxes, so storage the owner names is examined as new, as anything
// they copy into an examined fleet's storage later would be. The first
// box's label stays completable after a detach, on the same terms. A
// registry restored to a snapshot from before activation is outside it.
func (s *Server) addFleetBoxRecorded(ctx context.Context, reg consoleRegistry, fl registry.Fleet, box registry.FleetBox) (*doorRefusal, error) {
	if err := s.lockHosts(ctx); err != nil {
		log.Printf("console: hosts used: read the mode to add a box to fleet %s: %v", fl.Name, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgFleetBoxNotAdded}, nil
	}
	defer s.hosts.mu.Unlock()
	st, key := s.hosts.state, "fleet:"+fl.Name
	if st.Mode != provision.HostsModeActive {
		return nil, reg.AddFleetBox(box)
	}
	boxes, err := reg.ListFleetBoxes(fl.Name)
	if err != nil {
		log.Printf("console: hosts used: list fleet %s's boxes: %v", fl.Name, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgFleetBoxNotAdded}, nil
	}
	active := slices.ContainsFunc(boxes, func(b registry.FleetBox) bool { return b.Label == box.Label && b.Status == "active" })
	if slices.Contains(st.Examined, key) || slices.Contains(st.Closed, key) {
		if !slices.Contains(st.Closed, key) && st.FirstBox[key] == box.Label && !active {
			return nil, reg.AddFleetBox(box)
		}
		return &doorRefusal{Status: http.StatusConflict, Msg: msgFleetInventoried(fl.Name)}, nil
	}
	for _, c := range st.Closed {
		if ts, ok := st.FleetTargets[c]; !ok || (fl.Bucket != "" && slices.Contains(ts, "bucket:"+fl.Bucket)) {
			log.Printf("console: hosts used: fleet %s is left unrecorded: its bucket may be %s's, which was closed, not scanned", fl.Name, c)
			return nil, reg.AddFleetBox(box)
		}
	}
	if active {
		return nil, reg.AddFleetBox(box) // the duplicate answer, with nothing written
	}
	targets, err := rosterFleet(reg, fl)
	if err != nil {
		log.Printf("console: hosts used: record new fleet %s: read its targets: %v", fl.Name, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgFleetBoxNotAdded}, nil
	}
	next := st
	next.Examined = sortedUnique(append(slices.Clone(st.Examined), key))
	next.FleetTargets = maps.Clone(st.FleetTargets)
	if next.FleetTargets == nil {
		next.FleetTargets = map[string][]string{}
	}
	next.FleetTargets[key] = sortedUnique(append(targets, "box:fleet/"+fl.Name+"/"+box.Label))
	next.FirstBox = maps.Clone(st.FirstBox)
	if next.FirstBox == nil {
		next.FirstBox = map[string]string{}
	}
	next.FirstBox[key] = box.Label
	etag, err := provision.WriteHostsState(ctx, s.cfg.Releases, next, s.hosts.etag)
	if err != nil {
		// It may land yet: read the store next time, never this guess.
		log.Printf("console: hosts used: record new fleet %s: write the mode: %v (no box added; the next caller reads the mode again)", fl.Name, err)
		s.hosts.forgetLocked()
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgFleetBoxNotAdded}, nil
	}
	s.hosts.state, s.hosts.etag = next, etag
	log.Printf("console: hosts used: fleet %s recorded at its first box %s, targets %v", fl.Name, box.Label, next.FleetTargets[key])
	return nil, reg.AddFleetBox(box)
}

// admitDataCreate is a data-kind create door's admission: S5 once
// invalidated, and S5 while an active history's start-up check has not
// passed. An unreadable mode refuses with S2 for host, as the mark would.
func (s *Server) admitDataCreate(ctx context.Context, host string) *doorRefusal {
	if err := s.lockHosts(ctx); err != nil {
		log.Printf("console: hosts used: read the mode to admit a create of %s: %v", host, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostUnchecked(host)}
	}
	defer s.hosts.mu.Unlock()
	switch {
	case s.hosts.state.Mode == provision.HostsModeInvalidated,
		s.hosts.state.Mode == provision.HostsModeActive && !s.hosts.verified:
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostsInvalidated}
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
	return s.invalidateHostsIn(ctx, s.cfg.Releases, reason)
}

// invalidateHostsIn is invalidateHosts through store: the start-up check
// passes the store it was started with, so it never reads cfg.Releases
// (#1789). The mode's read and write each have the check's request
// deadline (hostsCheckTimeout), so the lock is never held on a request
// that has stopped answering; a write that times out is latched like any
// other failure.
func (s *Server) invalidateHostsIn(ctx context.Context, store release.Store, reason string) error {
	rctx, cancel := context.WithTimeout(ctx, s.hostsCheckTimeout())
	err := s.lockHostsFrom(rctx, store)
	cancel()
	if err != nil {
		// The mode could not be read: the breach is still a breach.
		s.latchLocked(reason)
		go s.persistInvalidation(context.WithoutCancel(ctx), store, reason)
		s.pageInvalidation(ctx, reason)
		return nil
	}
	if s.hosts.state.Mode != provision.HostsModeActive {
		s.hosts.mu.Unlock()
		return errHostsNotActive
	}
	next := s.hosts.state
	next.Mode, next.Reason, next.At = provision.HostsModeInvalidated, reason, time.Now().UTC()
	wctx, wcancel := context.WithTimeout(ctx, s.hostsCheckTimeout())
	etag, err := provision.WriteHostsState(wctx, store, next, s.hosts.etag)
	wcancel()
	if err == nil {
		s.hosts.state, s.hosts.etag, s.hosts.latched = next, etag, ""
	} else {
		s.hosts.latched = reason
		s.hosts.state = next
		s.hosts.etag = ""
		log.Printf("console: hosts used: write the invalidation: %v (new instances stay refused here; writing it again every %s)", err, hostsInvalidateRetry)
		// Detached, as before #1789 (ruling U6): the retry is not the
		// start-up check's worker, so a stop neither cancels nor joins it,
		// and it may make one more write before the process exits.
		go s.persistInvalidation(context.WithoutCancel(ctx), store, reason)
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

// persistInvalidation writes a latched breach through store until the
// store holds it, or holds anything but active. Each read and write has the
// check's request deadline. It runs detached (context.WithoutCancel), as on
// main before #1789: it outlives a console stop until the process exits.
// It only runs after a breach whose write failed.
func (s *Server) persistInvalidation(ctx context.Context, store release.Store, reason string) {
	for {
		time.Sleep(hostsInvalidateRetry)
		s.hosts.mu.Lock()
		if s.hosts.latched == "" {
			s.hosts.mu.Unlock()
			return
		}
		rctx, cancel := context.WithTimeout(ctx, s.hostsCheckTimeout())
		st, etag, err := provision.ReadHostsState(rctx, store)
		cancel()
		if err == nil && st.Mode != provision.HostsModeActive {
			s.hosts.latched = ""
			s.hosts.state, s.hosts.etag = st, etag
			s.hosts.mu.Unlock()
			return
		}
		if err == nil {
			next := st
			next.Mode, next.Reason, next.At = provision.HostsModeInvalidated, reason, time.Now().UTC()
			wctx, wcancel := context.WithTimeout(ctx, s.hostsCheckTimeout())
			tag, werr := provision.WriteHostsState(wctx, store, next, etag)
			wcancel()
			if werr == nil {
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

// markObservation is what one mark step saw: its result, whether
// MarkHostUsed wrote the mark (fresh), and whether the mode it read was
// active. The two observations are the restore origin's evidence
// (restore_origin.go); result alone decides the create, as it always has.
type markObservation struct {
	result        markResult
	fresh, active bool
}

// markHost is the mark step: the mode, then the create-only mark. A refusal
// is the door's answer (and a zero observation); otherwise it reports
// whether the create may go on, and what it observed. A conflict once
// active is the caller's to judge (markForCreate, markBeforeCreate).
func (s *Server) markHost(ctx context.Context, u provision.HostUse) (markObservation, *doorRefusal) {
	mode, err := s.hostsMode(ctx)
	if err != nil {
		log.Printf("console: hosts used: read the mode for %s: %v", u.Host, err)
		return markObservation{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostUnchecked(u.Host)}
	}
	if mode == provision.HostsModeInvalidated {
		return markObservation{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostsInvalidated}
	}
	if u.At.IsZero() {
		u.At = time.Now().UTC()
	}
	if a, ok := ctx.Value(importAdmissionKey{}).(importAdmission); ok && a.rec.Host == u.Host && mode == provision.HostsModeActive {
		return s.markImport(ctx, u, a)
	}
	fresh, err := provision.MarkHostUsed(ctx, s.cfg.Releases, u)
	if err != nil {
		log.Printf("console: hosts used: mark %s: %v", u.Host, err)
		return markObservation{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostUnchecked(u.Host)}
	}
	obs := markObservation{result: markConflict, fresh: fresh, active: mode == provision.HostsModeActive}
	if fresh || mode != provision.HostsModeActive {
		obs.result = markPass
	}
	return obs, nil
}

// markForCreate marks u.Host for a create whose door has already settled
// that no record of its own stands under the key (the lifetime create's
// step 2). A mark already there refuses once the history is active (S1),
// whoever wrote it: an earlier record's, or a concurrent create's. It hands
// back what the mark step observed, for the restore origin.
func (s *Server) markForCreate(ctx context.Context, u provision.HostUse) (markObservation, *doorRefusal) {
	obs, ref := s.markHost(ctx, u)
	if ref != nil {
		return markObservation{}, ref
	}
	if obs.result == markConflict {
		return markObservation{}, &doorRefusal{Status: http.StatusConflict, Msg: msgHostUsed(u.Host)}
	}
	return obs, nil
}

// markBeforeCreate is the mark for a create-only writer that has not read
// its own key (lifetimes off, sidecars). On a conflict once active it reads
// the key: a record there is this create's own duplicate, answered as the
// write would (release.ErrCASConflict), so a create retried after its record
// landed gets the door's ordinary answer and not S1. Anything else is S1. A
// failed read refuses (S2). The read costs nothing until a mark conflicts.
func (s *Server) markBeforeCreate(ctx context.Context, u provision.HostUse, key string) error {
	obs, ref := s.markHost(ctx, u)
	if ref != nil {
		return &hostsUsedError{*ref}
	}
	if obs.result != markConflict {
		return nil
	}
	_, _, err := s.cfg.Releases.Get(ctx, key)
	switch {
	case err == nil:
		return release.ErrCASConflict
	case errors.Is(err, os.ErrNotExist):
		return &hostsUsedError{doorRefusal{Status: http.StatusConflict, Msg: msgHostUsed(u.Host)}}
	}
	log.Printf("console: hosts used: read %s after a conflicting mark: %v", key, err)
	return &hostsUsedError{doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgHostUnchecked(u.Host)}}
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
func (s *Server) createRecordMarked(ctx context.Context, rec provision.Record) (*provision.Record, error) {
	trace := objstore.TraceFrom(ctx) // a private create's timing (#1653 Step 0)
	defer trace.Step("record")()
	defer s.lockApp(rec.Account, rec.App)() // record writes hold the app lock (recordlock.go)
	defer s.lockHostname(rec.Host)()
	out, err := s.createRecordMarkedLocked(ctx, rec)
	trace.Fail("record", err)
	return out, err
}

// createRecordMarkedLocked shares admission under the app and hostname locks.
func (s *Server) createRecordMarkedLocked(ctx context.Context, rec provision.Record) (*provision.Record, error) {
	defer s.copiesCreateNameLock(ctx)()
	if err := refuseReservedEnding(rec); err != nil {
		return nil, err
	}
	if err := s.demoRecordReservation(ctx, rec); err != nil {
		return nil, err
	}
	unlockFloor, err := s.copiesCreateCheck(ctx, &rec)
	if err != nil {
		return nil, err
	}
	defer unlockFloor()
	// The serving judgement (ruled 2026-11-14), under the app lock, before
	// the write: a switched app's instance serves a declared build and
	// binds an environment holding its From.
	if ref := s.judgeServing(ctx, rec.Account, rec.App, servingChange{record: &rec}); ref != nil {
		return nil, &statelessSelectionError{ref}
	}
	// The regional recheck (spec §6.3): a regional claim written since the
	// door's first check refuses the create before anything is marked.
	if err := s.regionalRecheck(ctx, rec); err != nil {
		return nil, err
	}
	// The first-kind boundary (rootfs.go): under the lock, before the mark.
	if err := s.firstKindRecheck(ctx, rec); err != nil {
		return nil, err
	}
	// The owned-environment boundary (teamenv.go): under the lock, the
	// environment the record binds is still one the door's scope may.
	if err := s.ownedBindingRecheck(ctx, rec); err != nil {
		return nil, err
	}
	// An app with a process size (#1743, apiprocesssize.go): under the app
	// lock, on the record about to be written, which it may label. An app
	// with none reads one row and goes on.
	if ref := s.sizedCreateRecord(ctx, &rec); ref != nil {
		return nil, &hostsUsedError{*ref}
	}
	if rec.DataKind() {
		if ref := s.gateDataCreate(ctx, rec.Host, rec.Region); ref != nil {
			return nil, &hostsUsedError{*ref}
		}
		if err := s.markBeforeCreate(ctx, recordUse(rec), provision.RecordKey(rec.Account, rec.App, rec.Host)); err != nil {
			return nil, err
		}
	}
	if err := provision.CreateRecord(ctx, s.cfg.Releases, rec); err != nil {
		return nil, err
	}
	s.publishedImageKeysLocked(ctx, rec.Account, rec.App, rec.Host) // under the app lock (spec §5)
	instanceCreateStage(instanceCreateAfterRecordWrite, rec.Host)   // still under both locks
	return &rec, nil
}

// createSidecarMarked is the sidecar door's create: a sidecar is always a
// data kind, admitted (gateDataCreate) and marked at its host, then
// provision.CreateSidecarRecord.
func (s *Server) createSidecarMarked(ctx context.Context, rec provision.SidecarRecord, manifestETag string) error {
	defer s.lockApp(rec.Account, rec.App)() // record writes hold the app lock (recordlock.go)
	if ref := s.recheckSidecarHAManifest(ctx, rec, manifestETag); ref != nil {
		return &hostsUsedError{*ref}
	}
	defer s.copiesCreateNameLock(ctx)()
	if ref := s.copiesSidecarRefusal(ctx, rec.Account, rec.App); ref != nil {
		return &hostsUsedError{*ref}
	}
	if ref := s.gateDataCreate(ctx, rec.Host, rec.Region); ref != nil {
		return &hostsUsedError{*ref}
	}
	u := provision.HostUse{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: "sidecar", Source: "create"}
	if err := s.markBeforeCreate(ctx, u, provision.SidecarRecordKey(rec.Account, rec.App, rec.Name)); err != nil {
		return err
	}
	return provision.CreateSidecarRecord(ctx, s.cfg.Releases, rec)
}
