package host

import (
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// versionSweepGraceEnv overrides release.DefaultSweepGrace, as a Go duration.
// An escape hatch for a box that ships far faster than the fleet (or an
// operator who wants a longer rollback window on one), not something any unit
// sets: the default is the fleet's answer.
const versionSweepGraceEnv = "CARLOS_VERSIONS_GRACE"

func versionSweepGrace(getenv func(string) string) time.Duration {
	raw := getenv(versionSweepGraceEnv)
	if raw == "" {
		return release.DefaultSweepGrace
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		log.Printf("adopt: %s=%q is not a non-negative duration — sweeping with the default %s", versionSweepGraceEnv, raw, release.DefaultSweepGrace)
		return release.DefaultSweepGrace
	}
	return d
}

// routeLister is what the sweep needs of the registry: the rows, unfiltered.
// Deliberately NOT release.Adoptable or any awake/canary/TTL filter — those
// answer "should this route move to a new version", and the question here is
// "is this version still spoken for", which a hibernating route, an expired
// canary and a route mid-rollback all answer yes to.
type routeLister interface {
	List() ([]registry.Route, error)
}

// sweepStagedVersions evicts the staged version trees nothing on this box
// still names (discussion #111).
//
// genPath is the generations file (release.GenerationsPath of the data dir).
//
// It never fails the pass. Every failure path here declines to delete and
// returns: an unreadable live dir, an unlistable registry or an incomplete
// generations file means the pin set is incomplete, and an incomplete pin set is how a running app loses its
// binary. Freeing disk an hour later is cheap; deleting a live version is not.
func sweepStagedVersions(reg routeLister, optDir, genPath string, grace time.Duration, now time.Time) {
	pinned, err := release.LivePins(optDir)
	if err != nil {
		log.Printf("adopt: staged-version sweep skipped: %v", err)
		return
	}
	live := len(pinned)
	routes, err := reg.List()
	if err != nil {
		log.Printf("adopt: staged-version sweep skipped: list routes: %v", err)
		return
	}
	for _, r := range routes {
		// PrevVersion is a pin with no grace attached: it is the rollback
		// target, and a rollback is wanted precisely when a box has been
		// running the new build long enough for the grace to have expired.
		if r.Version != "" {
			pinned[r.Version] = true
		}
		if r.PrevVersion != "" {
			pinned[r.PrevVersion] = true
		}
		// GoodVersion likewise (spec §8.5): it is what a failed first wake
		// falls back to, however long ago it last served.
		if r.GoodVersion != "" {
			pinned[r.GoodVersion] = true
		}
	}
	// Every live or pending generation the agent published (spec §8.5,
	// ruling R19 item 1): a worker's captured build stays pinned after the
	// live link and the row have both moved on. Neither file present is no
	// generations; a file that does not read or whose publication did not
	// finish is an incomplete pin set.
	gens, err := release.GenerationVersions(genPath, optDir)
	if err != nil {
		log.Printf("adopt: staged-version sweep skipped: generations: %v", err)
		return
	}
	for v := range gens {
		pinned[v] = true
	}
	res, err := release.SweepStaged(optDir, pinned, grace, now)
	if err != nil {
		log.Printf("adopt: staged-version sweep: %v", err)
		return
	}
	for _, e := range res.Errs {
		log.Printf("adopt: staged-version sweep: %v", e)
	}
	if len(res.Removed) == 0 {
		// One line an hour on a box with nothing to do is worth having: it is
		// the difference between "the sweep found nothing" and "the sweep is
		// not running", which is the question the next full disk will ask.
		log.Printf("adopt: staged-version sweep: %d staged, %d pinned (%d live), %d within the %s grace, none removed",
			res.Scanned, res.Pinned, live, res.Young, grace)
		return
	}
	log.Printf("adopt: staged-version sweep: removed %d of %d staged versions (%d bytes), %d pinned (%d live), %d within the %s grace: %v",
		len(res.Removed), res.Scanned, res.Bytes, res.Pinned, live, res.Young, grace, res.Removed)
}

// sweepStagedVersionsPass is the RunAdopt entry point: the grace from the
// environment, the clock from the wall.
func sweepStagedVersionsPass(reg routeLister) {
	sweepStagedVersions(reg, release.OptDir(), release.GenerationsPath(dataDir()), versionSweepGrace(os.Getenv), time.Now())
}
