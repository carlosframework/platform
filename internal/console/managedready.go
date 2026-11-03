package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// COPY: readiness explanations await controller copy review.
func (s *Server) observeManagedReadiness(ctx context.Context, b managedBox, now time.Time) (map[string]managedCheck, string, error) {
	checks := map[string]managedCheck{}
	for _, key := range []string{"registered", "version", "rootfs_ready", "owner_record", "storage", "router_probe"} {
		checks[key] = managedCheck{State: "pending"}
	}
	ctx, cancel := context.WithTimeout(ctx, managedCallTimeout)
	defer cancel()
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return checks, "", err
	}
	fleet, err := reg.GetFleet(b.Fleet)
	if err != nil {
		return checks, "", err
	}
	if fleet == nil || fleet.Account != b.Account || !fleet.Managed {
		return checks, "", nil
	}
	boxes, err := reg.ListFleetBoxes(b.Fleet)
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
	}
	if s.managedExtra != nil {
		storage, router, err := s.managedExtra.Checks(ctx, b)
		if err == nil {
			checks["storage"], checks["router_probe"] = storage, router
		}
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

func (s *Server) checkManagedReadiness(ctx context.Context, b managedBox, now time.Time) error {
	// Persist the attempt before reading: restarts retain the per-box budget,
	// even if the store call fails or the process dies during observation.
	next := b
	next.LastHeartbeatAt = now
	if err := s.saveManagedBox(ctx, b, next, now); err != nil {
		return err
	}
	b, err := s.loadManagedBox(ctx, b)
	if err != nil {
		return err
	}
	checks, version, err := s.observeManagedReadiness(ctx, b, now)
	if err != nil {
		return err
	}
	next = b
	next.Checks = checks
	next.ObservedVersion = version
	all := true
	for _, check := range checks {
		all = all && check.State == "pass"
	}
	if all {
		next.State = "publishing"
		next.ReadyAt = now
	}
	if !all && managedChecksEqual(b.Checks, checks) && b.ObservedVersion == version {
		return nil
	}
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
