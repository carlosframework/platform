// The mixed-version barrier for owned environments (team-scoped credentials
// §3, the belt beside schema 2's braces): the console refuses to create an
// instance in an owned environment, or to rebind one into it, unless every
// fresh box of the placement — and, for a rebind, the box the instance is
// hosted on — runs at least release.TeamEnvironmentFloor. A box from before
// it folds the default bundle into every bound route's render, which is the
// hole the standalone render closes. Modelled on rootfsReadyRefusal
// (RFS-4-C139/C140): a release that is missing or does not parse counts as
// below, stale boxes are not candidates, and unreadable evidence is 503.
package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The refusals, one row each (TSC-C01 to C04).
const (
	// teamFleetBelowFloorMsg is TSC-C01, filled with the fleet's name, the
	// floor, the first fresh box below it (by label) and the release it
	// runs, and the floor again.
	teamFleetBelowFloorMsg = "fleet %s has a box on a platform release older than v%s (%s runs %s). every box of the fleet needs v%s or later before an instance can be bound to a team environment"
	// teamRegionBelowFloorMsg is TSC-C02, filled with the region's name,
	// the floor, the box and its release, the region's name again and the
	// floor again.
	teamRegionBelowFloorMsg = "%s has a box on a platform release older than v%s (%s runs %s). every box in %s needs v%s or later before an instance can be bound to a team environment"
	// teamHostBelowFloorMsg is TSC-C03, filled with the instance's host, the
	// box hosting it, the floor, the release that box runs, the floor again
	// and the host again.
	teamHostBelowFloorMsg = "%s runs on %s, a box on a platform release older than v%s (it runs %s). that box needs v%s or later before %s can be bound to a team environment"
	// teamFloorUnreadableMsg is TSC-C04.
	teamFloorUnreadableMsg = "could not check which boxes can run a team environment. try again"
	// teamFloorNoReleaseWord is how a fresh box that names no release is
	// named in C01 to C03: it counts as below the floor.
	teamFloorNoReleaseWord = "no release"
)

// boxAtTeamFloor reports whether a box's heartbeat names a platform release
// that parses at or above release.TeamEnvironmentFloor. Missing or
// unparseable is false.
func boxAtTeamFloor(b status.Box) bool {
	if b.Metrics == nil {
		return false
	}
	v, ok := release.ParseReleaseVersion(b.Metrics.Release)
	return ok && v.Compare(release.TeamEnvironmentFloor) >= 0
}

// boxReleaseWord is a box's release as a refusal names it.
func boxReleaseWord(b status.Box) string {
	if b.Metrics == nil || b.Metrics.Release == "" {
		return teamFloorNoReleaseWord
	}
	return b.Metrics.Release
}

// teamFloorCandidates is the fresh boxes of a placement (a fleet's active
// boxes, or the platform's boxes in region), as rootfsReadyRefusal
// gathers them. ok is false when the evidence could not be read whole.
func (s *Server) teamFloorCandidates(ctx context.Context, reg consoleRegistry, placed, region string) ([]status.Box, bool) {
	now := time.Now()
	var hbs []status.Box
	if fleet, ok := registry.FleetPlacement(placed); ok {
		regBoxes, err := reg.ListFleetBoxes(fleet)
		if err != nil {
			log.Printf("console: team floor: list fleet %s's boxes: %v", fleet, err)
			return nil, false
		}
		active := map[string]bool{}
		for _, b := range regBoxes {
			if b.Status == "active" {
				active[b.Label] = true
			}
		}
		all, complete, err := status.LoadBoxesComplete(ctx, release.NewPrefixStore(s.cfg.Releases, "fleets/"+fleet+"/"))
		if err != nil || !complete {
			log.Printf("console: team floor: load fleet %s's heartbeats: complete %v, %v", fleet, complete, err)
			return nil, false
		}
		for _, b := range all {
			if active[b.Label] {
				hbs = append(hbs, b)
			}
		}
	} else {
		all, complete, err := status.LoadBoxesComplete(ctx, s.cfg.Releases)
		if err != nil || !complete {
			log.Printf("console: team floor: load the platform's heartbeats: complete %v, %v", complete, err)
			return nil, false
		}
		for _, b := range all {
			if s.homeRegionIn(b.Region) == region {
				hbs = append(hbs, b)
			}
		}
	}
	var fresh []status.Box
	for _, b := range hbs {
		if !status.BoxStale(b, now, status.SnapshotPeriod) {
			fresh = append(fresh, b)
		}
	}
	return fresh, true
}

// teamFloorRefusal is the barrier for one placement: nil when every fresh
// candidate is at the floor (a placement with no fresh candidate admits:
// there is nothing below the floor to render, and schema 2 keeps an old
// box that appears later from rendering the bundle at all). hosting, when
// not "", is the host the instance is served from (a rebind), and a fresh
// candidate of that label below the floor is named with C03 ahead of the
// placement's C01 or C02.
func (s *Server) teamFloorRefusal(ctx context.Context, reg consoleRegistry, placed, region, host, hosting string) *doorRefusal {
	if s.cfg.Releases == nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: teamFloorUnreadableMsg}
	}
	fresh, ok := s.teamFloorCandidates(ctx, reg, placed, region)
	if !ok {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: teamFloorUnreadableMsg}
	}
	floor := release.TeamEnvironmentFloor.String()
	var old *status.Box
	for i := range fresh {
		b := fresh[i]
		if boxAtTeamFloor(b) {
			continue
		}
		if hosting != "" && b.Label == hosting {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(teamHostBelowFloorMsg, host, b.Label, floor, boxReleaseWord(b), floor, host)}
		}
		if old == nil || b.Label < old.Label {
			old = &fresh[i]
		}
	}
	if old == nil {
		return nil
	}
	if fleet, ok := registry.FleetPlacement(placed); ok {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(teamFleetBelowFloorMsg, fleet, floor, old.Label, boxReleaseWord(*old), floor)}
	}
	name := s.rootfsRegionName(ctx, region)
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(teamRegionBelowFloorMsg, name, floor, old.Label, boxReleaseWord(*old), name, floor)}
}

// hostingBoxOf is the box label an instance is served from, as the edges
// files report it (loadEdgesJoin): "" when no box reports it, in which case
// the placement's candidates alone decide.
func (s *Server) hostingBoxOf(ctx context.Context, host string) string {
	if served := loadEdgesJoin(ctx, s.cfg.Releases)[host]; len(served) > 0 {
		return served[0].Box
	}
	return ""
}
