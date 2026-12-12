package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/version"
)

// The marker is discovery, never desired-count authority. Persist it before
// publishing config so a crash before the first assignment remains retryable.
func (s *Store) markReplicaApp(ctx context.Context, account int64, app string, enabled bool) error {
	return s.withAutoAppSQL(ctx, account, app, "sql.MarkReplicaApp", func(st *Store) error {
		_, err := st.db.ExecContext(ctx, `UPDATE apps SET copies_configured = ?, copies_dirty = ? WHERE account_id = ? AND app = ? AND deleted_at = 0`, enabled, enabled, account, app)
		return err
	})
}

func (s *Store) settleReplicaApp(ctx context.Context, account int64, app string, configured bool) error {
	return s.withAutoAppSQL(ctx, account, app, "sql.MarkReplicaApp", func(st *Store) error {
		_, err := st.db.ExecContext(ctx, `UPDATE apps SET copies_configured = ?, copies_dirty = 0 WHERE account_id = ? AND app = ? AND deleted_at = 0`, configured, account, app)
		return err
	})
}

func (s *Server) replicaFleetState(ctx context.Context, fleet string) (map[AppRef]bool, map[AppRef]bool, error) {
	rows, err := s.store.db.QueryContext(ctx, `SELECT a.sqid,p.app,p.copies_dirty FROM apps p JOIN accounts a ON a.id=p.account_id WHERE p.placement=? AND p.deleted_at=0 AND (p.copies_configured=1 OR p.copies_dirty=1)`, registry.PlacementTarget(fleet))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	apps, dirty := map[AppRef]bool{}, map[AppRef]bool{}
	for rows.Next() {
		var app AppRef
		var changed bool
		if err := rows.Scan(&app.Sqid, &app.App, &changed); err != nil {
			return nil, nil, err
		}
		apps[app], dirty[app] = true, changed
	}
	return apps, dirty, rows.Err()
}

func (s *Server) replicaFleetApps(ctx context.Context, fleet string) (map[AppRef]bool, error) {
	apps, _, err := s.replicaFleetState(ctx, fleet)
	return apps, err
}

func replicaRecordKey(rec provision.Record) string {
	return provision.RecordKey(rec.Account, rec.App, rec.Host)
}

func (s *Server) replicaBuild() string {
	if s.consoleBuild != "" {
		return s.consoleBuild
	}
	return version.Build
}

// Unknown versions pause membership edits. A known but stale member can be
// removed without requiring all other boxes to be fresh (count admission does).
func (s *Server) replicaViewReady(v fleetView, n int) bool {
	if !v.Complete || v.HasSidecars || !v.DeploymentCurrent {
		return false
	}
	floor := atStatelessRuntimeFloor
	if n > 1 {
		floor = atReplicaFloor
	}
	if !floor(s.replicaBuild()) {
		return false
	}
	for _, b := range v.Boxes {
		if !floor(b.Release) {
			return false
		}
	}
	return true
}

func (s *Server) replicaNext(rec provision.Record, v fleetView, n int) (replicas.Assignment, error) {
	if !s.replicaViewReady(v, n) {
		return replicas.Assignment{}, replicas.ErrFenced
	}
	m := v.ReplicaManifests[replicaRecordKey(rec)]
	if !movable(rec, m) {
		return replicas.Assignment{}, replicas.ErrInvalid
	}
	if _, err := provision.WithReplicaAssignmentManifest(context.Background(), rec, m); err != nil {
		return replicas.Assignment{}, err
	}
	current := replicas.Assignment{Desired: n}
	if rec.ReplicaAssignment != nil {
		current = *rec.ReplicaAssignment
		current.Desired = n
	} else if rec.FleetBox != "" {
		current.Boxes = []string{rec.FleetBox}
	}
	candidates, err := replicaCandidates(rec, v, n, v.ReplicaSizes[replicaRecordKey(rec)])
	if err != nil {
		return replicas.Assignment{}, err
	}
	// A box in maintenance (#1900): its copy is retired with no replacement
	// elsewhere, one copy of an app at a time, and a record it took a copy
	// from gets one back on that box only (maintenanceCandidates).
	mp := maintenancePlacementFor(rec, current, v, n, candidates)
	for i := range candidates {
		if mp.pin != "" && candidates[i].Label == mp.pin {
			candidates[i].Eligible = true
		}
		if mp.restrict && !slices.Contains(mp.allowed, candidates[i].Label) {
			candidates[i].Eligible = false
		}
	}
	if mp.release && v.MaintenanceReleased != nil {
		v.MaintenanceReleased[replicaRecordKey(rec)] = true
	}
	place := current
	if mp.capDesired > 0 && mp.capDesired < place.Desired {
		place.Desired = mp.capDesired
	}
	next, err := replicas.Place(place, candidates)
	if err == nil {
		next.Desired = current.Desired
	}
	if err != nil {
		return next, err
	}
	// Placement never removes a running copy because it cannot place
	// (#511 drill 1, R19): a box that is up but no longer eligible (its
	// size, its floor) is not retired while the result falls short of the
	// count. The record keeps its FleetBox or its assignment as it is, and
	// the pass reports the placement blocked. A draining box still leaves:
	// the operator asked for that. Raising or keeping the count never
	// retires a serving box either, even when other boxes could take the
	// count (round 1, Astra A2): Place keeps every eligible current box,
	// and an ineligible one blocks rather than leave before a replacement
	// serves. Only lowering the count retires up boxes.
	if len(next.Boxes) < n || n >= len(current.Boxes) {
		for _, box := range current.Boxes {
			if next.Contains(box) {
				continue
			}
			for _, b := range v.Boxes {
				if b.Label == box && b.Fresh && !b.Draining {
					return replicas.Assignment{}, fmt.Errorf(replicaPlacementBlocked, box, n)
				}
			}
		}
	}
	// Keep an eligible coordinator when reducing the deterministic prefix.
	if c := rec.Coordinator; c != nil && slices.Contains(current.Boxes, c.Box) && !next.Contains(c.Box) {
		for _, candidate := range candidates {
			if candidate.Label == c.Box && candidate.Eligible && len(next.Boxes) > 0 {
				removed := next.Boxes[len(next.Boxes)-1]
				next.Boxes[len(next.Boxes)-1] = c.Box
				next.Retiring = slices.DeleteFunc(next.Retiring, func(b string) bool { return b == c.Box })
				next.Retiring = append(next.Retiring, removed)
				slices.Sort(next.Boxes)
				slices.Sort(next.Retiring)
			}
		}
	}

	return next, nil
}

// replicaSizeName is the size a copy is placed at: the policy's size for
// the instance (apppolicy.Policy.SizeFor), standard when it names none.
// The copies door and placement share it (#511 drill 1, R19).
func replicaSizeName(sizeName string) string {
	if sizeName == "" {
		return "standard"
	}
	return sizeName
}

func replicaCandidates(rec provision.Record, v fleetView, n int, sizeName string) ([]replicas.Candidate, error) {
	sizeName = replicaSizeName(sizeName)
	size, ok := cgroup.SizeByName(sizeName)
	if !ok {
		return nil, replicas.ErrInvalid
	}
	candidates := make([]replicas.Candidate, 0, len(v.Boxes))
	for _, b := range v.Boxes {
		eligible := v.replicaEligible(b, rec.Runtime == provision.RuntimeRootfsV1)
		if n == 1 {
			eligible = atStatelessRuntimeFloor(b.Release) && b.destinationFor(rec.Runtime == provision.RuntimeRootfsV1)
		}
		// The one fit predicate (sizeFits) at the instance's own size, and
		// the app's destination gate (DestRefused, #892 S2 P7). The size is
		// never lowered to fit.
		eligible = eligible && sizeFits(b.TotalMiB, size) && !v.DestRefused[b.Label]
		candidates = append(candidates, replicas.Candidate{Label: b.Label, Load: v.Load[b.Label], Eligible: eligible})
	}
	return candidates, nil
}

// replicaPlacementBlocked is placement's report when it would retire a
// running copy only because that box cannot hold it. copy SR-4-C86
const replicaPlacementBlocked = "placement blocked: %[1]s has no room left for this instance's copies (%[2]d asked), so its copy there keeps running where it is"

// replicaServingBoxes are the boxes serving rec's copies now: its FleetBox
// before any assignment, else the assignment's members that are up (fresh)
// and not draining in v.
func replicaServingBoxes(rec provision.Record, v fleetView) []string {
	if rec.ReplicaAssignment == nil {
		if rec.FleetBox == "" {
			return nil
		}
		return []string{rec.FleetBox}
	}
	var out []string
	for _, box := range rec.ReplicaAssignment.Boxes {
		for _, b := range v.Boxes {
			if b.Label == box && b.Fresh && !b.Draining {
				out = append(out, box)
			}
		}
	}
	return out
}

type replicaActionKind uint8

const (
	replicaNone replicaActionKind = iota
	replicaSet
	replicaClear
	replicaHalt
)

type replicaPlacementAction struct {
	kind replicaActionKind
	next replicas.Assignment
}

func replicaMemberLost(rec provision.Record, v fleetView) bool {
	if rec.ReplicaAssignment == nil {
		return false
	}
	for _, box := range rec.ReplicaAssignment.Boxes {
		fresh := false
		for _, member := range v.Boxes {
			if member.Label == box && member.Fresh {
				fresh = true
				break
			}
		}
		if !fresh {
			return true
		}
	}
	return false
}

// One decision per record, after fresh publication evidence and before its CAS.
func (s *Server) replicaAction(rec provision.Record, v fleetView, n int) (replicaPlacementAction, error) {
	if n == 1 && rec.ReplicaAssignment == nil {
		return replicaPlacementAction{}, nil
	}
	if !s.replicaViewReady(v, n) {
		return replicaPlacementAction{}, replicas.ErrFenced
	}
	if _, err := provision.WithReplicaAssignmentManifest(context.Background(), rec, v.ReplicaManifests[replicaRecordKey(rec)]); err != nil {
		return replicaPlacementAction{}, err
	}
	if provision.ReplicaSwapFrozen(&rec) {
		if rec.ReplicaAssignment == nil || !replicaMemberLost(rec, v) {
			return replicaPlacementAction{}, nil
		}
		return replicaPlacementAction{kind: replicaHalt, next: *rec.ReplicaAssignment}, nil
	}
	next, err := s.replicaNext(rec, v, n)
	if err != nil {
		return replicaPlacementAction{}, err
	}
	if old := rec.ReplicaAssignment; old != nil && old.Desired == next.Desired && slices.Equal(old.Boxes, next.Boxes) && slices.Equal(old.Retiring, next.Retiring) {
		if n == 1 && len(old.Boxes) == 1 && len(old.Retiring) == 0 {
			return replicaPlacementAction{replicaClear, next}, nil
		}
		return replicaPlacementAction{}, nil
	}
	return replicaPlacementAction{replicaSet, next}, nil
}

func (s *Server) applyReplicaAction(ctx context.Context, rec provision.Record, v fleetView, action replicaPlacementAction) (*provision.Record, error) {
	if action.kind == replicaNone {
		return &rec, nil
	}
	ctx, err := provision.WithReplicaAssignmentManifest(ctx, rec, v.ReplicaManifests[replicaRecordKey(rec)])
	if err != nil {
		return nil, err
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		return nil, err
	}
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
	want := replicas.Expect{Incarnation: inc, Region: rec.Region, RecordSeq: rec.RecordSeq, Revision: action.next.Revision}
	switch action.kind {
	case replicaHalt:
		return provision.HaltRecordReplicaDeploy(ctx, s.cfg.Releases, id, want, rec.ReplicaDeploy.Revision)
	case replicaClear:
		return provision.ClearRecordReplicaAssignment(ctx, s.cfg.Releases, id, want)
	case replicaSet:
		fleet, _ := registry.FleetPlacement(rec.Region)
		reg, err := s.openPassRegistry()
		if err != nil {
			return nil, err
		}
		for _, box := range action.next.Boxes {
			if err := reg.MarkFleetBoxLabelled(fleet, box, time.Now().UnixNano()); err != nil {
				return nil, err
			}
		}
		// Maintenance (#1900): a copy taken off the box in maintenance is
		// owed before the assignment that takes it is written, so a crash
		// between the two leaves a debt, never an untracked short record.
		m, key := v.Maintenance, replicaRecordKey(rec)
		taking := m != nil && m.Phase == maintenanceStarted && rec.ReplicaAssignment != nil &&
			rec.ReplicaAssignment.Contains(m.Label) && !action.next.Contains(m.Label)
		if taking {
			got, err := s.store.addFleetMaintenanceOwed(ctx, fleet, m.Label, key)
			if err != nil {
				return nil, err
			}
			m.Owed = got.Owed
			log.Printf("console: fleet maintenance %s/%s: stopping the copy of %s there", fleet, m.Label, rec.Host)
		}
		out, err := provision.SetRecordReplicaAssignment(ctx, s.cfg.Releases, id, want, action.next)
		if err == nil && m != nil && m.Phase == maintenanceEnding && m.owes(key) && action.next.Contains(m.Label) {
			if got, derr := s.store.dropFleetMaintenanceOwed(ctx, fleet, m.Label, key); derr != nil {
				log.Printf("console: fleet maintenance %s/%s: %s is back; save owed copies: %v", fleet, m.Label, rec.Host, derr)
			} else {
				m.Owed = got.Owed
			}
			log.Printf("console: fleet maintenance %s/%s: the copy of %s is back there", fleet, m.Label, rec.Host)
		}
		return out, err
	default:
		return nil, replicas.ErrInvalid
	}
}

// Caller holds fleet and app publication exclusion. P15 bounds additions by
// the current count; a decrease retains retirement obligations until proof.
func (s *Server) placeReplicaRecord(ctx context.Context, rec provision.Record, v fleetView, n int) error {
	action, err := s.replicaAction(rec, v, n)
	if err != nil {
		return err
	}
	_, err = s.applyReplicaAction(ctx, rec, v, action)
	return err
}

type replicaPlacementObservation struct {
	stamp, size string
	desired     int
}
type replicaPlacementCache struct {
	records map[string]replicaPlacementObservation
	apps    map[AppRef]int
}

func replicaStamp(rec provision.Record, v fleetView) string {
	raw, _ := json.Marshal(rec)
	return v.RecordETags[replicaRecordKey(rec)] + string(raw)
}

// P17: only inventory changes, dirty count edits or a possible membership
// change need publication evidence. This check performs no store read.
func replicaMayChange(rec provision.Record, v fleetView, old replicaPlacementObservation) bool {
	if old.stamp == "" || old.stamp != replicaStamp(rec, v) {
		return true
	}
	a := rec.ReplicaAssignment
	if a == nil {
		return false
	}
	if provision.ReplicaSwapFrozen(&rec) {
		return replicaMemberLost(rec, v)
	}
	if a.Desired != old.desired {
		return true
	}
	if old.desired == 1 && len(a.Boxes) == 1 && len(a.Retiring) == 0 {
		c := rec.Coordinator
		return c == nil || c.Box == a.Boxes[0] || !time.Now().Before(c.ExpiresAt)
	}
	candidates, err := replicaCandidates(rec, v, old.desired, old.size)
	if err != nil {
		return true
	}
	eligible := map[string]bool{}
	spare := false
	for _, c := range candidates {
		eligible[c.Label] = c.Eligible
		spare = spare || (c.Eligible && !a.Contains(c.Label) && !slices.Contains(a.Retiring, c.Label))
	}
	for _, box := range a.Boxes {
		if !eligible[box] {
			return true
		}
	}
	return len(a.Boxes) < old.desired && spare
}

func replicaLoad(v fleetView, rec provision.Record, delta int) {
	if rec.ReplicaAssignment != nil {
		for _, box := range rec.ReplicaAssignment.Boxes {
			v.Load[box] += delta
		}
	} else if rec.FleetBox != "" {
		v.Load[rec.FleetBox] += delta
	}
}

// The fleet lock protects the observation cache. Each app holds its own
// nonblocking publication locks; a busy or broken app never blocks its peers.
func (s *Server) reconcileReplicaFleet(ctx context.Context, fleet string, v fleetView, now time.Time) error {
	if s.cfg.Demo.Fleet != "" && fleet == s.cfg.Demo.Fleet {
		return nil
	}
	if !v.Complete || v.HasSidecars || len(v.ReplicaApps) == 0 {
		return nil
	}
	// The maintenance row is read here, under the fleet lock, so every
	// caller (the pass, a kick, the drain, maintenance end) places from
	// the store's answer, never a copy it carried (#1900). An unreadable
	// row places nothing.
	m, err := s.store.fleetMaintenance(ctx, fleet)
	if err != nil {
		return fmt.Errorf("fleet maintenance: %w", err)
	}
	v.Maintenance, v.CopyHealthy, v.MaintenanceReleased = m, nil, map[string]bool{}
	s.maintenanceCopyHealth(ctx, &v)
	defer func() {
		// Owed records the box cannot take back are not owed any more.
		if m == nil || len(v.MaintenanceReleased) == 0 {
			return
		}
		var keys []string
		for key := range v.MaintenanceReleased {
			keys = append(keys, key)
		}
		if _, err := s.store.dropFleetMaintenanceOwed(ctx, fleet, m.Label, keys...); err != nil {
			log.Printf("console: fleet maintenance %s/%s: release owed copies: %v", fleet, m.Label, err)
		} else {
			log.Printf("console: fleet maintenance %s/%s: the box cannot take back %v; placed as usual", fleet, m.Label, keys)
		}
	}()
	value, _ := s.replicaPlacements.LoadOrStore(fleet, &replicaPlacementCache{records: map[string]replicaPlacementObservation{}, apps: map[AppRef]int{}})
	cache := value.(*replicaPlacementCache)
	apps := make([]AppRef, 0, len(v.ReplicaApps))
	for a := range v.ReplicaApps {
		apps = append(apps, a)
	}
	sort.Slice(apps, func(i, j int) bool {
		if apps[i].Sqid != apps[j].Sqid {
			return apps[i].Sqid < apps[j].Sqid
		}
		return apps[i].App < apps[j].App
	})
	ctx = withWriteMemo(ctx)
	v.ReplicaManifests = map[string]*release.Manifest{}
	v.ReplicaSizes = map[string]string{}
	var errs []error
	changed := false
	for _, a := range apps {
		moved, err := s.reconcileReplicaApp(ctx, fleet, a, v, cache, now)
		changed = changed || moved
		if err != nil {
			errs = append(errs, fmt.Errorf("%s/%s: %w", a.Sqid, a.App, err))
		}
	}
	if changed {
		s.bumpSerial(ctx)
	}
	// A removed record must be treated as new if it appears again.
	present := map[string]bool{}
	for _, rec := range v.Records {
		present[replicaRecordKey(rec)] = true
	}
	for key := range cache.records {
		if !present[key] {
			delete(cache.records, key)
		}
	}
	return errors.Join(errs...)
}

// replicaKickTimeout bounds one copies-door placement kick run: the fleet
// lock wait, the fleet view read and the assignment writes. A run that
// cannot take the fleet lock in time gives up; the next pass places.
const replicaKickTimeout = 2 * time.Minute

// replicaKickRetry is how often a kick run retries a busy fleet lock.
const replicaKickRetry = 100 * time.Millisecond

// replicaKickState is one fleet's kick: at most one run in flight (the
// state exists only while it is), and at most one rerun owed by kicks that
// arrived after the run read its view.
type replicaKickState struct {
	dirty bool
}

// kickReplicaPlacement places a fleet's copies now rather than at the
// next FleetRelabel pass, up to fleetRelabelInterval away (#1061). The
// copies door calls it after it has answered and released the app lock:
// reconcileReplicaApp only tryLocks the app, so a kick under the door's
// lock would do nothing. It takes the fleet the door already resolved and
// touches no database or bucket itself, so it never delays the answer. It
// hands the fleet's work to one background run, coalesced per fleet: a
// kick while that fleet's run is in flight only marks it dirty, and the
// run goes round once more if a kick came after it read its view. So a
// burst of writes behind a slow pass or drain holds at most one goroutine
// per fleet. Each run does only what the worker's pass does for one fleet
// (fleetRelabelPass: off on a host-claim console, one admitted unit of
// record work, the fleet lock, a fresh view, reconcileReplicaFleet and its
// serial bump), waits for the fleet lock no longer than
// replicaKickTimeout, and logs its errors; a run that fails, gives up or
// finds the app busy leaves the work to the next pass. replicaKicks lets
// a test wait for the runs.
func (s *Server) kickReplicaPlacement(fleet string) {
	if fleet == "" || s.replicaKickOff || s.cfg.HostClaim || s.cfg.Releases == nil || s.cfg.Registry == "" {
		return
	}
	s.replicaKickMu.Lock()
	if s.replicaKickFleets == nil {
		s.replicaKickFleets = map[string]*replicaKickState{}
	}
	st := s.replicaKickFleets[fleet]
	if st != nil {
		st.dirty = true
		s.replicaKickMu.Unlock()
		return
	}
	st = &replicaKickState{}
	s.replicaKickFleets[fleet] = st
	s.replicaKicks.Add(1)
	s.replicaKickMu.Unlock()
	if s.replicaKickHook != nil {
		s.replicaKickHook(fleet, "start")
	}
	go func() {
		defer s.replicaKicks.Done()
		for {
			ran := s.replicaKickRun(fleet, st)
			s.replicaKickMu.Lock()
			if ran && st.dirty {
				st.dirty = false
				s.replicaKickMu.Unlock()
				continue
			}
			delete(s.replicaKickFleets, fleet)
			s.replicaKickMu.Unlock()
			return
		}
	}()
}

// replicaKickRun is one kick run for fleet; false when it could not take
// the fleet lock in time (the next pass places, and owed reruns drop).
func (s *Server) replicaKickRun(fleet string, st *replicaKickState) bool {
	ctx, cancel := context.WithTimeout(context.Background(), replicaKickTimeout)
	defer cancel()
	ran := true
	s.lifetimesIteration(ctx, "replica placement kick", true, false, func(ctx context.Context) {
		ran = s.replicaPlacementKick(ctx, fleet, st)
	})
	return ran
}

// replicaPlacementKick is fleetRelabelPass's placement step for one fleet,
// as of the moment it holds the fleet lock. Kicks before that moment are
// covered by the view it reads, so it clears the fleet's dirty mark there.
func (s *Server) replicaPlacementKick(ctx context.Context, fleet string, st *replicaKickState) bool {
	ctx = withWriteMemo(ctx)
	unlock, ok := s.tryLockFleetUntil(ctx, fleet)
	if !ok {
		log.Printf("console: replica placement kick %s: fleet busy past %s (the relabel worker places it)", fleet, replicaKickTimeout)
		return false
	}
	defer unlock()
	s.replicaKickMu.Lock()
	st.dirty = false
	s.replicaKickMu.Unlock()
	if s.replicaKickHook != nil {
		s.replicaKickHook(fleet, "view")
	}
	now := time.Now()
	v, err := s.loadFleetViewAt(ctx, fleet, now)
	if err != nil {
		log.Printf("console: replica placement kick %s: view: %v (the relabel worker places it)", fleet, err)
		return true
	}
	if err := s.reconcileReplicaFleet(ctx, fleet, v, now); err != nil {
		log.Printf("console: replica placement kick %s: %v (the relabel worker retries)", fleet, err)
	}
	if s.replicaKickHook != nil {
		s.replicaKickHook(fleet, "reconcile")
	}
	return true
}

// tryLockFleetUntil takes lockFleet's mutex, retrying a busy one every
// replicaKickRetry until ctx ends.
func (s *Server) tryLockFleetUntil(ctx context.Context, fleet string) (func(), bool) {
	m, _ := s.fleetLocks.LoadOrStore(fleet, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	t := time.NewTicker(replicaKickRetry)
	defer t.Stop()
	for !mu.TryLock() {
		select {
		case <-ctx.Done():
			return nil, false
		case <-t.C:
		}
	}
	return mu.Unlock, true
}

func (s *Server) reconcileReplicaApp(ctx context.Context, fleet string, app AppRef, v fleetView, cache *replicaPlacementCache, now time.Time) (bool, error) {
	unlock, ok := s.appLocks.tryLock(app.Sqid + "/" + app.App)
	if !ok {
		return false, nil
	}
	defer unlock()
	acct, err := s.store.AccountBySqid(app.Sqid)
	if err != nil {
		return false, err
	}
	if acct == nil {
		return false, replicas.ErrFenced
	}
	nameLock := s.store.AppPolicyLock(acct.ID, app.App)
	if !nameLock.TryLock() {
		return false, nil
	}
	defer nameLock.Unlock()
	reg, err := s.openPassRegistry()
	if err != nil {
		return false, err
	}
	placed, err := s.store.AppPlacement(acct.ID, app.App)
	if err != nil {
		return false, err
	}
	own, err := ownsFleet(reg, acct, registry.PlacementTarget(fleet))
	if err != nil {
		return false, err
	}
	if !own || placed != registry.PlacementTarget(fleet) {
		return false, replicas.ErrFenced
	}
	indices := []int{}
	needs := map[int]bool{}
	dirty := v.ReplicaDirty[app]
	mayWrite := dirty || cache.apps[app] == 0
	for i, rec := range v.Records {
		if rec.Account != app.Sqid || rec.App != app.App {
			continue
		}
		indices = append(indices, i)
		needs[i] = dirty || replicaMayChange(rec, v, cache.records[replicaRecordKey(rec)])
		mayWrite = mayWrite || needs[i]
	}
	if !mayWrite {
		return false, nil
	}
	sort.Slice(indices, func(i, j int) bool {
		return replicaRecordKey(v.Records[indices[i]]) < replicaRecordKey(v.Records[indices[j]])
	})
	cfg, err := s.copiesDefault(ctx, app.Sqid, app.App)
	if err != nil {
		return false, err
	}
	n := appconfig.CopiesOf(&cfg.manifest)
	if n < 1 {
		return false, replicas.ErrInvalid
	}
	assigned := false
	for _, i := range indices {
		assigned = assigned || v.Records[i].ReplicaAssignment != nil
	}
	if n == 1 && !assigned {
		delete(v.ReplicaApps, app)
		cache.apps[app] = n
		return false, s.store.settleReplicaApp(ctx, acct.ID, app.App, false)
	}
	if !s.replicaViewReady(v, n) {
		return false, nil
	}
	policy, _, err := apppolicy.Get(ctx, s.cfg.Releases, s.cfg.ReleasePub, app.Sqid, app.App, now)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	var errs []error
	changed := false
	destJudged := false
	for _, i := range indices {
		rec := v.Records[i]
		if !needs[i] || (n == 1 && rec.ReplicaAssignment == nil) {
			continue
		}
		key := replicaRecordKey(rec)
		m, err := s.replicaSelected(ctx, rec)
		if err != nil {
			delete(cache.records, key)
			errs = append(errs, fmt.Errorf("%s: %w", rec.Host, err))
			continue
		}
		v.ReplicaManifests[key] = m
		if policy != nil {
			v.ReplicaSizes[key] = policy.SizeFor(rec.Host, rec.CreatedAt)
		}
		if !destJudged {
			// Every box of the fleet, judged once for the app (P7), from the
			// policy apppolicy.Get above read and the recorded row: no
			// second store request.
			v.DestRefused = s.appDestinationsRefused(s.withAppPolicyPublished(ctx, acct, app.App, policy), acct, app.App, fleet, v.Boxes)
			destJudged = true
		}
		action, err := s.replicaAction(rec, v, n)
		if err == nil {
			var result *provision.Record
			result, err = s.applyReplicaAction(ctx, rec, v, action)
			if err == nil {
				if action.kind == replicaSet || action.kind == replicaClear {
					replicaLoad(v, rec, -1)
					replicaLoad(v, *result, 1)
				}
				v.Records[i] = *result
				changed = changed || action.kind != replicaNone
			}
		}
		if err != nil {
			delete(cache.records, key)
			errs = append(errs, fmt.Errorf("%s: %w", rec.Host, err))
			continue
		}
		if action.kind == replicaNone {
			cache.records[key] = replicaPlacementObservation{replicaStamp(rec, v), v.ReplicaSizes[key], n}
		} else {
			delete(cache.records, key)
		}
	}
	if len(errs) == 0 {
		assigned = false
		for _, i := range indices {
			assigned = assigned || v.Records[i].ReplicaAssignment != nil
		}
		if err := s.store.settleReplicaApp(ctx, acct.ID, app.App, n > 1 || assigned); err != nil {
			return changed, err
		}
		cache.apps[app] = n
		if n == 1 && !assigned {
			delete(v.ReplicaApps, app)
		}
	}
	return changed, errors.Join(errs...)
}

func (s *Server) replicaSelected(ctx context.Context, rec provision.Record) (*release.Manifest, error) {
	return memoize(ctx, "replica-selected:"+rec.Account+"/"+rec.App+"/"+rec.Channel+"/"+rec.Pin, func() (*release.Manifest, error) {
		ver := rec.Pin
		if ver == "" {
			head, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, rec.Account, rec.App, rec.Channel)
			if err != nil {
				return nil, err
			}
			if head == nil {
				return nil, replicas.ErrFenced
			}
			ver = head.Version
		}
		return memoize(ctx, "replica-manifest:"+release.ManifestKey(rec.Account, rec.App, ver), func() (*release.Manifest, error) {
			return release.AuthorizedManifest(ctx, s.cfg.Releases, s.cfg.ReleasePub, rec.Account, rec.App, ver)
		})
	})
}

// SR-2-C10, approved copy. Availability counts distinct eligible survivors,
// never the requested count or a duplicated member.
func (s *Server) replicaDetachWarnings(ctx context.Context, fleet, label string) []string {
	apps, err := s.replicaFleetApps(ctx, fleet)
	if err != nil || len(apps) == 0 {
		return nil
	}
	v, err := s.loadFleetView(ctx, fleet)
	if err != nil || !v.Complete {
		return nil
	}
	warnings := []string{}
	for _, rec := range v.Records {
		a := rec.ReplicaAssignment
		if a == nil || !a.Contains(label) {
			continue
		}
		available := 0
		for _, box := range v.Boxes {
			if box.Label != label && a.Contains(box.Label) && v.replicaEligible(box, rec.Runtime == provision.RuntimeRootfsV1) {
				available++
			}
		}
		if available < a.Desired {
			warnings = append(warnings, fmt.Sprintf("detaching %s leaves %d of %d copies available. the requested count stays %d", label, available, a.Desired, a.Desired))
		}
	}
	return slices.Compact(warnings)
}
