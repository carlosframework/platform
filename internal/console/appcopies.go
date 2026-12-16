package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/version"
)

const (
	copiesStopping = "copies are still stopping on other boxes. wait for that to finish before selecting a release with a local database"
	// copiesUnlabelledGrowth (#1008): host, fleet. It points at carlos
	// instances label (fleet record labels C40), replacing SR-4-C96.
	copiesUnlabelledGrowth = "%s is not tied to a box of fleet %s, so a second box would stop it. tie it first with carlos instances label, then add the box" // approved copy (C40), Luna review by Paul's delegation 2026-11-14
	// copiesUnlabelled (#1008): host, fleet. It points at carlos instances
	// label (fleet record labels C41), replacing SR-4-C95.
	copiesUnlabelled = "%s is not tied to one box of fleet %s, and that fleet has more than one box. tie it first with carlos instances label, then try again" // approved copy (C41), Luna review by Paul's delegation 2026-11-14
	copiesBounds     = "copies must be a whole number of at least 1"
	copiesCapacity   = "%d copies need %d eligible boxes. this fleet has %d"
	copiesRelease    = "more than one copy requires a stateless, always-on release. set --copies 1 before selecting this release"
	copiesFloor      = "copies above 1 need every fleet box and the console on %s or later. update them and try again"
	// copiesNotRelease (#1060): floor, the console's build. copy SR-6-C03
	copiesNotRelease = "copies above 1 need the console on release %s or later. this console runs %s, which is not a release version"
	copiesUnread     = "could not check every instance, release and fleet box, so the copy count was left unchanged. try again"
	copiesManaged    = "more than one copy is available for platform-managed instances on an owned fleet only"
	copiesMoving     = "this instance has an import or move in progress. finish it before changing the copy count"
	copiesOverlap    = "more than one copy needs a release and app policy that let each copy switch builds while its old build keeps serving. change them first"
	// copy SR-4-C85 (#511 drill 1, R19)
	copiesSize = "%d copies need %d boxes with room for size %s. this fleet has %d. choose a smaller size"
	// copy SR-4-C91 (#511 drill 1 round 1, Astra A2)
	copiesServing = "%s serves a copy of %s and has no room for size %s. choose a smaller size or move the instance first"
)

func atReplicaFloor(build string) bool {
	return atReleaseFloor(build, release.StatelessReplicasFloor)
}

// atFleetSizesFloor: build is a release at release.FleetSizesFloor or
// later (#892 S2 P3).
func atFleetSizesFloor(build string) bool {
	return atReleaseFloor(build, release.FleetSizesFloor)
}

// atProcessSizesFloor: build is a release at release.ProcessSizesFloor or
// later (#1743, spec §6.8).
func atProcessSizesFloor(build string) bool {
	return atReleaseFloor(build, release.ProcessSizesFloor)
}

// atReleaseFloor: build is a release at floor or later. A build that is
// not a release version is below every floor.
func atReleaseFloor(build, floor string) bool {
	v, ok := release.ParseReleaseVersion(build)
	f, valid := release.ParseReleaseVersion(floor)
	return ok && valid && v.Compare(f) >= 0
}

// replicasActive is count admission's floor: the console and every box of
// a fleet read whole at StatelessReplicasFloor, each box fresh and with no
// automatic rollback below the floor left to it (RollbackAtReplicaFloor;
// R16 and its amendment: only an unfinished apply restores carlos.prev).
func (v *fleetView) replicasActive(consoleRelease string) bool {
	if v == nil || !v.Complete || !atReplicaFloor(consoleRelease) {
		return false
	}
	for _, b := range v.Boxes {
		if !b.Fresh || !b.AtReplicaFloor || !b.RollbackAtReplicaFloor {
			return false
		}
	}
	return true
}

// replicaEligible is shared by count admission and copy placement.
func (v *fleetView) replicaEligible(b fleetBoxView, rootfs bool) bool {
	return b.AtReplicaFloor && b.destinationFor(rootfs)
}

func (s *Server) handleAPICopies(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, apiSwapLimited)
		return
	}
	var req struct {
		Copies  *int   `json:"copies"`
		Message string `json:"message,omitempty"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF || req.Copies == nil || *req.Copies < 1 {
		jsonError(w, http.StatusBadRequest, copiesBounds)
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, copiesUnread)
		return
	}
	// Registered before the app lock's unlock, so it runs after it: the
	// kick's placement only tryLocks the app (#1061). The fleet is the one
	// copiesRefusal admitted the count against (copiesFleetKey), so the
	// kick reads nothing on the request goroutine. A count of 1 is admitted
	// without reading the placement, so lowering to 1 is not kicked; the
	// FleetRelabel pass retires the extra copies.
	written, fleet := false, ""
	defer func() {
		if written && fleet != "" {
			s.kickReplicaPlacement(fleet)
		}
	}()
	// The sign-in shape lock, shared, before the app lock and held through
	// the write: a protected app has one copy (spec §4).
	_, unhold, ok := s.signinDoorJSON(w, r, acct, app)
	if !ok {
		return
	}
	defer unhold()
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, copiesFleetKey{}, &fleet)
	// The existing app lock covers validation and publication. SetCopies joins
	// the claim mutation through ctx and does not acquire this mutex itself.
	ctx, unlock, lockRef := s.beginCopiesMutation(ctx, acct, app)
	if lockRef != nil {
		jsonError(w, lockRef.Status, lockRef.Msg)
		return
	}
	defer unlock()
	var ref *doorRefusal
	var got int
	err := s.claimAppMutation(ctx, acct, app, "copies", func(ctx context.Context) error {
		if *req.Copies > 1 {
			// The stateless replicas floor (replicafloor.go): from the
			// barrier through the config write under replicaFloorMu, so a
			// system publication below the floor and these copies cannot
			// both pass.
			defer s.lockReplicaFloor()()
		}
		// One read of the app's policy for every fleet-size gate below.
		ctx = withAppPolicyMemo(ctx)
		ref = s.copiesRefusal(ctx, acct, app, *req.Copies, nil)
		if ref == nil && *req.Copies > 1 {
			ref = s.replicaPolicyBarrier(ctx, acct, app, release.StatelessReplicasFloor)
		}
		if ref == nil && *req.Copies > 1 {
			ref = s.copiesFleetSizesBarrier(ctx, acct, app)
		}
		if ref == nil && *req.Copies > 1 {
			ref = s.copiesBaselineRefusal(ctx, acct, app)
		}
		if ref != nil {
			return &statelessSelectionError{ref}
		}
		if err := s.store.markReplicaApp(ctx, acct.ID, app, true); err != nil {
			return err
		}
		var err error
		got, err = appconfig.SetCopies(ctx, s.cfg.Releases, acct.Sqid, app, *req.Copies)
		return err
	})
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if err != nil {
		s.configStoreError(w, "api copies", err)
		return
	}
	s.auditActivity(acct, app, addr, Activity{Action: "copies", TargetType: "app", Target: app, Message: message, Detail: fmt.Sprintf("%s: %d copies requested for each instance", app, got)})
	s.bumpSerial(ctx)
	written = true
	writeJSON(w, http.StatusOK, map[string]int{"copies": got})
}

// copiesFleetKey carries a *string through copiesRefusal: set, the fleet
// a count above 1 was admitted against is written there for the copies
// door's placement kick.
type copiesFleetKey struct{}

// copiesRefusal runs under the app mutation boundary. A nil target admits
// a count against the complete inventory. A canonical target checks a
// publication for an explicitly configured app, including removal at count 1.
func (s *Server) copiesRefusal(ctx context.Context, acct *Account, app string, n int, target *release.Manifest) *doorRefusal {
	refuse := func(msg string) *doorRefusal { return &doorRefusal{Status: http.StatusConflict, Msg: msg} }
	unread := func() *doorRefusal { return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread} }
	if n < 1 {
		return &doorRefusal{Status: http.StatusBadRequest, Msg: copiesBounds}
	}
	if n > 1 {
		if ref := s.demoMutationRefusal(ctx, acct, app); ref != nil {
			return ref
		}
		if s.cfg.Demo.Account != "" && acct.Sqid == s.cfg.Demo.Account {
			return refuse(copiesManaged)
		}
	}
	if target != nil {
		if n > 1 {
			if !safeCopiesTarget(target) {
				return refuse(copiesRelease)
			}
			if release.NormalizeDemand(target.Swap) == release.DemandHold {
				return refuse(copiesOverlap)
			}
			if target.Kind != "" && target.Kind != "binary" && target.Kind != release.KindRootfs {
				return refuse(copiesManaged)
			}
		} else if !safeCopiesTarget(target) {
			recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct.Sqid, app)
			if err != nil {
				return unread()
			}
			for _, rec := range recs {
				if a := rec.ReplicaAssignment; a != nil {
					return refuse(copiesStopping)
				}
			}
		}
		return nil
	}
	if n == 1 {
		return nil
	}
	if s.cfg.Releases == nil {
		return unread()
	}
	if memoOf(ctx, "copies-config:"+acct.Sqid+"/"+app) == nil {
		ctx = withWriteMemo(ctx)
	}
	placed, err := s.store.AppPlacement(acct.ID, app)
	if err != nil {
		return unread()
	}
	fleet, ok := registry.FleetPlacement(placed)
	if !ok || (s.cfg.Demo.Fleet != "" && fleet == s.cfg.Demo.Fleet) {
		return refuse(copiesManaged)
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return unread()
	}
	own, err := ownsFleet(reg, acct, placed)
	if err != nil {
		return unread()
	}
	if !own {
		return refuse(copiesManaged)
	}
	if out, ok := ctx.Value(copiesFleetKey{}).(*string); ok && out != nil {
		*out = fleet
	}
	recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct.Sqid, app)
	if err != nil {
		return unread()
	}
	if ref := unlabelledFleetRecordRefusal(reg, recs); ref != nil {
		return ref
	}
	// A durable create allocation may publish its body during recovery.
	// Do not admit a larger count while that record is still pending.
	allocations, err := s.store.PendingLifetimesForApp(acct.Sqid, app)
	if err != nil || len(allocations) != 0 {
		return unread()
	}
	sidecars, err := provision.ListSidecarRecordsStrict(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return unread()
	}
	if len(sidecars) > 0 {
		return refuse(copiesManaged)
	}
	cfg, err := s.copiesDefault(ctx, acct.Sqid, app)
	if err != nil {
		return unread()
	}
	if appconfig.PolicyOf(&cfg.manifest).Swap != appconfig.SwapOverlap {
		return refuse(copiesOverlap)
	}
	check := func(m *release.Manifest) *doorRefusal {
		if m == nil {
			return unread()
		}
		if !m.Stateless || m.Hibernate {
			return refuse(copiesRelease)
		}
		if m.Kind != "binary" && m.Kind != release.KindRootfs && m.Kind != "" {
			return refuse(copiesManaged)
		}
		if release.NormalizeDemand(m.Swap) == release.DemandHold {
			return refuse(copiesOverlap)
		}
		return nil
	}
	rootfs, _ := ctx.Value(copiesRootfsCreateKey{}).(bool)
	for _, rec := range recs {
		if rec.Retired {
			continue
		}
		if rec.Move != nil || rec.Seed.BlocksRun() {
			return refuse(copiesMoving)
		}
		if rec.Demo != nil || rec.Region != placed || rec.Pool != "" || rec.HA || rec.Role != "" || len(rec.Replicas) > 0 || !rec.DerivesPaths() {
			return refuse(copiesManaged)
		}
		if rec.Runtime != provision.RuntimeRootfsV1 && (rec.Hibernate == nil || *rec.Hibernate) {
			return refuse(copiesRelease)
		}
		rootfs = rootfs || rec.Runtime == provision.RuntimeRootfsV1
	}
	v, err := s.loadFleetViewRequiredAt(ctx, fleet, time.Now(), true)
	if err != nil || !v.Complete {
		return unread()
	}
	build := s.consoleBuild
	if build == "" {
		build = version.Build
	}
	if !v.replicasActive(build) {
		// A console build that is not a release stays below the floor
		// (#1060); the refusal says so rather than ask for an update.
		if release.NotReleaseBuild(build) {
			return refuse(fmt.Sprintf(copiesNotRelease, release.StatelessReplicasFloor, build))
		}
		return refuse(fmt.Sprintf(copiesFloor, release.StatelessReplicasFloor))
	}
	available := 0
	for _, b := range v.Boxes {
		if v.replicaEligible(b, rootfs) {
			available++
		}
	}
	if n > available {
		return refuse(fmt.Sprintf(copiesCapacity, n, n, available))
	}
	// The same predicate placement uses (replicaCandidates), at each
	// instance's effective size, its policy default included (#511 drill
	// 1, R19): a count placement could not place is refused here, rather
	// than accepted and then left unplaced.
	// The serving-box check applies only when the count is raised (round
	// 2): lowering it never needs a box to take a copy.
	raising := n > appconfig.CopiesOf(&cfg.manifest)
	if ref := s.copiesSizeRefusal(ctx, acct, app, fleet, v, n, recs, rootfs, raising); ref != nil {
		return ref
	}
	// Reuse the heartbeat read already memoized by loadFleetView. Only this
	// fleet's current roster can supply evidence about an instance's build.
	beats, complete, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+fleet+"/")
	if err != nil || !complete {
		return unread()
	}
	versions := map[string]*release.Manifest{}
	verify := func(ver string) *doorRefusal {
		if ver == "" {
			return unread()
		}
		m, ok := versions[ver]
		if !ok {
			var err error
			m, err = release.AuthorizedManifest(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, ver)
			if err != nil {
				return unread()
			}
			versions[ver] = m
		}
		return check(m)
	}
	for _, rec := range recs {
		if rec.Retired {
			continue
		}
		var reported bool
		for _, b := range beats {
			roster := false
			for _, box := range v.Boxes {
				if box.Label == b.Label && (rec.FleetBox == "" || rec.FleetBox == b.Label) {
					roster = true
					break
				}
			}
			if !roster {
				continue
			}
			j := joinBoxes([]status.Box{b}, time.Now())
			r := j.rollout(rec.Host, acct.Sqid, app)
			if r == nil || r.refused || !r.at.After(rec.CreatedAt) || r.Serving == "" {
				continue
			}
			reported = true
			for _, ver := range []string{r.Serving, r.Installed, r.AttemptBuild} {
				if ver != "" {
					if ref := verify(ver); ref != nil {
						return ref
					}
				}
			}
			if u := j.update(rec.Host, acct.Sqid, app); u != nil && u.Desired != "" {
				if ref := verify(u.Desired); ref != nil {
					return ref
				}
			}
		}
		if !reported {
			return unread()
		}
		head, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, rec.Channel)
		if err != nil || head == nil {
			return unread()
		}
		if ref := verify(head.Version); ref != nil {
			return ref
		}
		if rec.Pin != "" {
			if ref := verify(rec.Pin); ref != nil {
				return ref
			}
		}
	}
	return nil
}

// copiesSizeRefusal refuses n copies when fewer than n of the fleet's
// boxes are eligible for some live instance at its effective size
// (apppolicy.Policy.SizeFor, standard when none), by placement's own
// predicate (replicaCandidates). An app with no live instance yet is
// judged at its default size. A policy that cannot be read refuses. A box
// the app's destination gate refuses (appDestinationRefusal, #892 S2 P7:
// the app's largest fleet size) is not eligible either. fleet is the
// fleet, one acct owns, that v views.
func (s *Server) copiesSizeRefusal(ctx context.Context, acct *Account, app, fleet string, v fleetView, n int, recs []provision.Record, rootfs, raising bool) *doorRefusal {
	// One policy read for the whole door (#892): the published policy
	// below and every fleet-size gate share appFleetSizeAnswerOf's memo.
	gate := withAppPolicyMemo(ctx)
	policy, ref := s.copiesPublishedPolicy(gate, acct, app)
	if ref != nil {
		return ref
	}
	need, ref := s.appFleetRequirement(gate, acct, app)
	if ref != nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	}
	// A process size needs the console at release.ProcessSizesFloor, and
	// that refusal (PZ-12) is this door's answer: left to the boxes below,
	// a console under the floor would refuse every one of them and the
	// door would count none with room.
	if len(need.workers) > 0 && !s.processSizesConsoleAtFloor() {
		_, refusal := need.floor()
		return &doorRefusal{Status: http.StatusConflict, Msg: refusal}
	}
	// Web's fleet size only: a process size is judged box by box
	// (DestRefused, below) and at the copies door's own barrier
	// (copiesFleetSizesBarrier). Box by box is whole because the
	// process-size door refuses while any record of the app is neither
	// labelled nor assigned (PZ-32), and a create keeps it so
	// (sizedCreate).
	fleetSized := need.ok
	// A fleet size needs every box of the fleet, each a possible
	// destination, and the console at FleetSizesFloor (#892 S2 P3).
	if fleetSized {
		boxes := make([]sizeBox, 0, len(v.Boxes))
		for _, b := range v.Boxes {
			boxes = append(boxes, b.sizeBox(fleet))
		}
		if ref := s.fleetSizesFloorRefusal(boxes); ref != nil {
			return ref
		}
	}
	v.DestRefused = s.appDestinationsRefused(gate, acct, app, fleet, v.Boxes)
	live := make([]provision.Record, 0, len(recs))
	for _, rec := range recs {
		if !rec.Retired {
			live = append(live, rec)
		}
	}
	if len(live) == 0 {
		runtime := ""
		if rootfs {
			runtime = provision.RuntimeRootfsV1
		}
		live = append(live, provision.Record{Account: acct.Sqid, App: app, Runtime: runtime})
	}
	// A raise above 1 at a fleet size needs room for two copies on each
	// eligible box (#892), judged before the count.
	if ref := s.copiesOverlapRefusal(gate, acct, app, fleet, v, n, live, policy, raising); ref != nil {
		return ref
	}
	for _, rec := range live {
		size := replicaSizeName(policy.SizeFor(rec.Host, rec.CreatedAt))
		candidates, err := replicaCandidates(rec, v, n, size)
		if err != nil {
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
		}
		fit := 0
		eligible := map[string]bool{}
		for _, c := range candidates {
			if c.Eligible {
				fit++
				eligible[c.Label] = true
			}
		}
		if fit < n {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(copiesSize, n, n, size, fit)}
		}
		// Raising copies keeps the serving box (round 1, Astra A2): one
		// that cannot hold the size is refused here, never retired.
		// Lowering is never refused by it (round 2).
		if !raising {
			continue
		}
		for _, box := range replicaServingBoxes(rec, v) {
			if !eligible[box] {
				return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(copiesServing, box, rec.Host, size)}
			}
		}
	}
	return nil
}

// statelessPublicationRefusal is the check every door that selects a
// stateless build for an app's instances asks (promote, new canary,
// rollback, fast-track, instance create): the runtime floor, then
// unlabelledFleetRefusal (#1008). Hibernating stateless builds included:
// their wake needs the coordinator too.
func (s *Server) statelessPublicationRefusal(ctx context.Context, sqid, app, channel string, m *release.Manifest, fleet *fleetView, box string) *doorRefusal {
	if ref := s.statelessRuntimeRefusal(ctx, channel, m, fleet, box); ref != nil {
		return ref
	}
	if m == nil || !m.Stateless {
		return nil
	}
	return s.unlabelledFleetRefusal(ctx, sqid, app)
}

// unlabelledFleetRefusal refuses a release without a local database, or
// more than one copy, for an app with a live instance whose record is
// placed on a fleet but tied to no box (no fleet_box, no replica
// assignment) while that fleet has more than one active box (#1008). Every
// box of the fleet serves such a record (provision ownsRecord), and the
// console's coordinator door accepts it only on a one-box fleet
// (replicaFleetRecord's sole-box rule), refusing every box otherwise: a
// stateless build of it could never wake. Refused here, before anything is
// published, rather than left to fail at the next wake.
func (s *Server) unlabelledFleetRefusal(ctx context.Context, sqid, app string) *doorRefusal {
	recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), sqid, app)
	if err != nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	}
	if !anyUnlabelledFleetRecord(recs) {
		return nil
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	}
	return unlabelledFleetRecordRefusal(reg, recs)
}

func anyUnlabelledFleetRecord(recs []provision.Record) bool {
	for _, rec := range recs {
		if _, onFleet := registry.FleetPlacement(rec.Region); onFleet && !rec.Retired && rec.FleetBox == "" && rec.ReplicaAssignment == nil {
			return true
		}
	}
	return false
}

// unlabelledFleetRecordRefusal is unlabelledFleetRefusal's judgment over
// records already read. A fleet whose boxes can't be read answers 503.
func unlabelledFleetRecordRefusal(reg consoleRegistry, recs []provision.Record) *doorRefusal {
	active := map[string]int{}
	for _, rec := range recs {
		fleet, onFleet := registry.FleetPlacement(rec.Region)
		if !onFleet || rec.Retired || rec.FleetBox != "" || rec.ReplicaAssignment != nil {
			continue
		}
		n, seen := active[fleet]
		if !seen {
			boxes, err := reg.ListFleetBoxes(fleet)
			if err != nil {
				return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
			}
			for _, box := range boxes {
				if box.Status == "active" {
					n++
				}
			}
			active[fleet] = n
		}
		if n > 1 {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(copiesUnlabelled, rec.Host, fleet)}
		}
	}
	return nil
}

// fleetGrowthRefusal refuses adding or reactivating label on fleet when that
// would take the fleet from at most one active box to more than one while
// an unlabelled instance of the fleet runs a stateless build (#1008): the
// coordinator door accepts such a record only on a one-box fleet, so the
// growth alone would cut it off. Reads it can't finish answer 503.
func (s *Server) fleetGrowthRefusal(ctx context.Context, reg consoleRegistry, acct *Account, fleet, label string) *doorRefusal {
	return s.fleetGrowthBy(ctx, reg, acct, fleet, label, 1)
}

// fleetGrowthBy is fleetGrowthRefusal for adding boxes boxes at once (a
// managed fleet's add, judged at reservation so nothing is provisioned).
// label, when set, is the one box being added: already active, it is not
// growth.
func (s *Server) fleetGrowthBy(ctx context.Context, reg consoleRegistry, acct *Account, fleet, label string, boxes int) *doorRefusal {
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgFleetBoxNotAdded}
	listed, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return unread
	}
	active := 0
	for _, b := range listed {
		if b.Status == "active" {
			if label != "" && b.Label == label {
				return nil // already active: not growth (the door answers the duplicate)
			}
			active++
		}
	}
	if boxes < 1 || active+boxes <= 1 {
		return nil
	}
	if s.cfg.Releases == nil {
		return unread
	}
	apps, err := s.store.AppsIn(acct.ID)
	if err != nil {
		return unread
	}
	for _, app := range apps {
		recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct.Sqid, app)
		if err != nil {
			return unread
		}
		for _, rec := range recs {
			if rec.Retired || rec.Region != "fleet/"+fleet || rec.FleetBox != "" || rec.ReplicaAssignment != nil {
				continue
			}
			stateless, err := s.channelHeadStateless(ctx, acct.Sqid, app, rec.Channel)
			if err != nil {
				return unread
			}
			if stateless {
				return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(copiesUnlabelledGrowth, rec.Host, fleet)}
			}
		}
	}
	return nil
}

// channelHeadStateless reports whether channel's current build declares no
// local database. No channel, or an empty one, is false; a read that
// fails is an error, never false.
func (s *Server) channelHeadStateless(ctx context.Context, sqid, app, channel string) (bool, error) {
	if channel == "" {
		return false, nil
	}
	ptr, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app, channel)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if ptr == nil || ptr.Version == "" {
		return false, nil
	}
	m, err := release.GetManifest(ctx, s.cfg.Releases, sqid, app, ptr.Version)
	if err != nil {
		return false, err
	}
	return m != nil && m.Stateless, nil
}
