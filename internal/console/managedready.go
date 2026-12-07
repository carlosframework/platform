package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

type managedExtraChecks interface {
	Checks(context.Context, managedBox) (storage, router managedCheck, err error)
}

// This observation belongs to one worker pass, never a page view or another
// pass. It is loaded lazily so idle and publication-only passes read nothing.
type managedReadinessPass struct {
	loaded bool
	stable *release.SystemPointer
	err    error
}
type managedReadinessPassKey struct{}

func (s *Server) managedStable(ctx context.Context) (*release.SystemPointer, error) {
	if pass, ok := ctx.Value(managedReadinessPassKey{}).(*managedReadinessPass); ok {
		if !pass.loaded {
			pass.stable, pass.err = s.observeSystemPointer(ctx, release.RungStable)
			pass.loaded = true
		}
		return pass.stable, pass.err
	}
	return s.observeSystemPointer(ctx, release.RungStable)
}

func (s *Server) managedHeartbeat(ctx context.Context, fleet, label string) (*status.Box, error) {
	if s.cfg.Releases == nil {
		return nil, errManagedWorker
	}
	raw, _, err := s.cfg.Releases.Get(ctx, "fleets/"+fleet+"/status/boxes/"+label+".json")
	if err != nil {
		return nil, err
	}
	var b status.Box
	if err = json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	// Fleet identity is the authenticated key prefix; Box has no fleet field.
	if b.Label != label {
		return nil, errManagedWorker
	}
	return &b, nil
}

func (s *Server) managedReadiness(ctx context.Context, b managedBox, now time.Time) (map[string]managedCheck, error) {
	checks, _, err := s.observeManagedReadiness(ctx, b, now)
	return checks, err
}

// managedReadinessChecks are the six checks that authorize ready.json.
var managedReadinessChecks = []string{"registered", "version", "rootfs_ready", "owner_record", "storage", "router_probe"}

// managedRootfsBlockedReason is rootfs_ready's pending reason when the
// box's heartbeat names the first box-local rule it fails (rootfs_blocked:
// host.RootfsBoxReady's check word, such as overlap-swaps).
const managedRootfsBlockedReason = "box reports rootfs blocked: %s" // COPY

// managedRootfsBlockedWord is what rootfs_blocked may carry into a reason:
// a check word, lower-case words joined by hyphens. The box writes it, so
// anything else is not repeated to the owner.
var managedRootfsBlockedWord = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// managedRootfsPending is rootfs_ready while the box is not rootfs ready:
// pending, with the box's blocked word when it reports one that is a
// check word, and no reason otherwise.
func managedRootfsPending(word string) managedCheck {
	if len(word) > 64 || !managedRootfsBlockedWord.MatchString(word) {
		return managedCheck{State: "pending"}
	}
	return managedCheck{State: "pending", Reason: fmt.Sprintf(managedRootfsBlockedReason, word)}
}

// managedChecksPass reports whether all six checks in checks pass. Other
// entries, such as a recovery note, neither help nor block.
func managedChecksPass(checks map[string]managedCheck) bool {
	for _, key := range managedReadinessChecks {
		if checks[key].State != "pass" {
			return false
		}
	}
	return true
}

// managedChecksFresh reports whether b's persisted checks all passed in an
// observation completed within managedPublicationFreshFor of now. Only
// managedPublishFresh may call it, with its pre-PUT clock reading.
func managedChecksFresh(b managedBox, now time.Time) bool {
	return !b.ReadinessCheckedAt.IsZero() && !now.Before(b.ReadinessCheckedAt) && now.Sub(b.ReadinessCheckedAt) < managedPublicationFreshFor && managedChecksPass(b.Checks)
}

// COPY: readiness explanations await controller copy review.
func (s *Server) observeManagedReadiness(ctx context.Context, b managedBox, now time.Time) (map[string]managedCheck, string, error) {
	checks := map[string]managedCheck{}
	for _, key := range managedReadinessChecks {
		checks[key] = managedCheck{State: "pending"}
	}
	ctx, cancel := context.WithTimeout(ctx, managedCallTimeout)
	defer cancel()
	// The managed registry reads honour ctx: cancellation or the timeout
	// ends a blocked call (production resolves it through openRegistry).
	reg := s.store.managedRegistry
	if reg == nil {
		return checks, "", errManagedWorker
	}
	fleet, err := reg.GetFleetContext(ctx, b.Fleet)
	if err != nil {
		return checks, "", err
	}
	if fleet == nil || fleet.Account != b.Account || !fleet.Managed {
		return checks, "", nil
	}
	boxes, err := reg.ListFleetBoxesContext(ctx, b.Fleet)
	if err != nil {
		return checks, "", err
	}
	for _, box := range boxes {
		if box.Label == b.Label && box.Status == "active" {
			checks["registered"] = managedCheck{State: "pass"}
		}
	}
	beat, err := s.managedHeartbeat(ctx, b.Fleet, b.Label)
	observed := ""
	if beat != nil && beat.Metrics != nil {
		observed = beat.Metrics.Release
	}
	if err != nil || beat.GeneratedAt.IsZero() || beat.GeneratedAt.After(now.Add(2*time.Minute)) || status.BoxStale(*beat, now, status.SnapshotPeriod) || beat.Metrics == nil {
		checks["version"] = managedCheck{State: "pending", Reason: "waiting for a complete, up-to-date status report from the box"}
		checks["rootfs_ready"] = checks["version"]
		return checks, observed, nil
	}
	stable, err := s.managedStable(ctx)
	if err != nil || stable == nil {
		checks["version"] = managedCheck{State: "pending", Reason: "waiting for a verified stable version"}
	} else if observed != "" && observed == stable.Current.Version {
		checks["version"] = managedCheck{State: "pass"}
	} else {
		checks["version"] = managedCheck{State: "pending", Reason: fmt.Sprintf("waiting for version %s (running %s)", stable.Current.Version, observed)}
	}
	if boxRootfsReady(*beat) {
		checks["rootfs_ready"] = managedCheck{State: "pass"}
	} else {
		checks["rootfs_ready"] = managedRootfsPending(beat.Metrics.RootfsBlocked)
	}
	if s.managedExtra != nil {
		storage, router, err := s.managedExtra.Checks(ctx, b)
		if err == nil {
			checks["storage"], checks["router_probe"] = storage, router
		}
	}
	// A box whose fleet secrets key step failed reports the code: storage
	// fails with its reason whatever the probe says. The heartbeat can only
	// make storage fail, never pass (ledger ruling C4).
	if check, failed := managedKeyFailure(beat.ManagedKey); failed {
		checks["storage"] = check
	}
	for key, check := range checks {
		if key != "owner_record" && check.State != "pass" {
			return checks, observed, nil
		}
	}
	ok, err := fleetOwnerRecorded(ctx, s.cfg.Releases, release.FleetOwnerKey(b.Account, b.Fleet), *fleet)
	switch {
	case errors.Is(err, errFleetOwnerConflict):
		checks["owner_record"] = managedCheck{State: "fail", Reason: "owner record names another account or fleet"}
	case err != nil || !ok:
		checks["owner_record"] = managedCheck{State: "pending", Reason: "waiting for confirmation of the fleet's owner"}
	default:
		checks["owner_record"] = managedCheck{State: "pass"}
	}
	return checks, observed, nil
}

// managedObservation is one completed readiness read. err is the
// observation's own failure: nothing fresh was learned.
type managedObservation struct {
	checks      map[string]managedCheck
	version     string
	err         error
	completedAt time.Time // clock reading right after the last check returned
}

// observeManagedAttempt persists the attempt before reading, so restarts
// retain the per-box budget even if the read fails or the process dies
// during it. It observes outside the fleet lock; the returned box is the
// reloaded, unchanged envelope. An error ends the step.
func (s *Server) observeManagedAttempt(ctx context.Context, b managedBox, now time.Time) (managedBox, managedObservation, error) {
	next := b
	next.LastHeartbeatAt = now
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return b, managedObservation{}, err
	}
	b, err := s.loadManagedBox(ctx, b)
	if err != nil {
		return b, managedObservation{}, err
	}
	var obs managedObservation
	err = s.managedOutsideLock(ctx, b, func(c context.Context) {
		obs.checks, obs.version, obs.err = s.observeManagedReadiness(c, b, now)
		// Date the checks here, before relocking or persisting anything.
		obs.completedAt = s.managedCurrentTime(ctx, now)
	})
	return b, obs, err
}

func (s *Server) checkManagedReadiness(ctx context.Context, b managedBox, now time.Time) error {
	b, obs, err := s.observeManagedAttempt(ctx, b, now)
	if err != nil {
		return err
	}
	if obs.err != nil {
		return obs.err
	}
	checks, version := obs.checks, obs.version
	next := b
	next.Checks = checks
	next.ObservedVersion = version
	all := managedChecksPass(checks)
	if all {
		next.State = "publishing"
		next.ReadyAt = now
	}
	if !all && managedChecksEqual(b.Checks, checks) && b.ObservedVersion == version {
		return nil
	}
	next.ReadinessCheckedAt = obs.completedAt
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	if all {
		b, err = s.loadManagedBox(ctx, b)
		if err != nil {
			return err
		}
		return s.verifyManagedPublication(ctx, b, now)
	}
	return nil
}

// refreshManagedPublication re-runs the six checks for an absent ready
// object whose checks are stale, within the LastHeartbeatAt attempt budget.
// Checks, version and ReadinessCheckedAt are stored together, so a crash or
// a failed read never dates older passes as fresh. ok means the six current
// checks authorize a new create-only PUT; ReadyAt never changes.
func (s *Server) refreshManagedPublication(ctx context.Context, b managedBox, now time.Time) (managedBox, bool, error) {
	at := s.managedCurrentTime(ctx, now)
	if !b.LastHeartbeatAt.IsZero() && at.Before(b.LastHeartbeatAt.Add(time.Minute)) {
		return b, false, nil
	}
	b, obs, err := s.observeManagedAttempt(ctx, b, at)
	if err != nil || obs.err != nil {
		return b, false, err
	}
	next := b
	next.Checks = obs.checks
	for key, check := range b.Checks {
		if _, readiness := obs.checks[key]; !readiness {
			next.Checks[key] = check
		}
	}
	next.ObservedVersion = obs.version
	next.ReadinessCheckedAt = obs.completedAt
	if err = s.saveManagedBox(ctx, b, next, now); err != nil {
		return b, false, err
	}
	b, err = s.loadManagedBox(ctx, b)
	if err != nil {
		return b, false, err
	}
	return b, managedChecksPass(b.Checks), nil
}
