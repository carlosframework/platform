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
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/version"
)

const (
	copiesStopping = "copies are still stopping on other boxes. wait for that to finish before selecting a release with a local database"
	copiesBounds   = "copies must be a whole number of at least 1"
	copiesCapacity = "%d copies need %d eligible boxes. this fleet has %d"
	copiesRelease  = "more than one copy requires a stateless, always-on release. set --copies 1 before selecting this release"
	copiesFloor    = "copies above 1 need every fleet box and the console on %s or later. update them and try again"
	copiesUnread   = "could not check every instance, release and fleet box, so the copy count was left unchanged. try again"
	copiesManaged  = "more than one copy is available for platform-managed instances on an owned fleet only"
	copiesMoving   = "this instance has an import or move in progress. finish it before changing the copy count"
	copiesOverlap  = "more than one copy needs a release and app policy that let each copy switch builds while its old build keeps serving. change them first"
	// copy SR-4-C85 (#511 drill 1, R19)
	copiesSize = "%d copies need %d boxes with room for size %s. this fleet has %d. choose a smaller size"
	// copy SR-4-C91 (#511 drill 1 round 1, Astra A2)
	copiesServing = "%s serves a copy of %s and has no room for size %s. choose a smaller size or move the instance first"
)

func atReplicaFloor(build string) bool {
	v, ok := release.ParseReleaseVersion(build)
	floor, valid := release.ParseReleaseVersion(release.StatelessReplicasFloor)
	return ok && valid && v.Compare(floor) >= 0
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
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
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
		ref = s.copiesRefusal(ctx, acct, app, *req.Copies, nil)
		if ref == nil && *req.Copies > 1 {
			ref = s.replicaPolicyBarrier(ctx, acct, app)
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
	writeJSON(w, http.StatusOK, map[string]int{"copies": got})
}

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
		if ref := s.demoMutationRefusal(acct, app); ref != nil {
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
	recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct.Sqid, app)
	if err != nil {
		return unread()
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
	if ref := s.copiesSizeRefusal(ctx, acct, app, v, n, recs, rootfs, raising); ref != nil {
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
// judged at its default size. A policy that cannot be read refuses.
func (s *Server) copiesSizeRefusal(ctx context.Context, acct *Account, app string, v fleetView, n int, recs []provision.Record, rootfs, raising bool) *doorRefusal {
	policy, _, err := apppolicy.Get(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, time.Now())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	}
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
		live = append(live, provision.Record{Runtime: runtime})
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
