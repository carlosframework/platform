package provision

import (
	"log"

	"github.com/carlosframework/platform/internal/registry"
)

// The Reconcile scan's selection (S3 polling part 4, spec §3.1). A pass with
// ReconcileConfig.JudgeSelected judges only the records this box can act on,
// decided from the listing's bodies and keys and this box's local state
// before any slot is read; the rest are neither judged nor acted on, and are
// kept out of every set the scan builds (recs, observed, stale, protect,
// unread), as an out-of-scope record is today after the scope test. The
// consumers of those sets, and the rule that covers each, are listed in
// docs/superpowers/notes/s3-polling-4-consumers.md.

// scanLocal is the box's local state a filtered scan selects by, read before
// the scan: the hosts of its registry rows (rule 2) and of its import
// journals (rule 6). rescan marks the snapshot pass's live re-scan, which
// also judges every key the pass's own scan did not skip (skipped holds
// those it did): the bucket's walk re-decides what that scan decided, so
// its sets are exact wherever the pass's were (the report's apps above
// all: every key of an app the pass's scan holds an in-scope record of),
// whatever local state changed since (a journal the pass retired, a row it
// removed). Rule 7'.
type scanLocal struct {
	rows, journals map[string]bool
	rescan         bool
	skipped        map[string]bool
}

// selects reports whether this pass filters: JudgeSelected, no HA ingress
// from the scan (rule 8: ingress completeness is a whole-set decision), and
// a judge (a pass with none reads no slot, so there is nothing to save).
func (cfg ReconcileConfig) selects() bool {
	return cfg.JudgeSelected && cfg.HAIngress == nil && cfg.Judge != nil
}

// reconcileSelector is the scan's Selector: a key is judged when any of
// these holds, each from the listing and local:
//
//  1. its body is in scope for this box (inScope, as the scope test asks);
//  2. its host has a row in this box's registry;
//  3. its host is named by two or more listed keys;
//  4. on the hub (FleetOwners set), its body is fleet-placed;
//  5. its host is replica-watched (ReplicaWatched);
//  6. its host is named by an import journal, route row or not;
//  7. its app has a key selected by 1-6 (or, on the re-scan, by 7').
//
// A key whose body did not read or decode is judged whatever this says
// (selectJudged). Nil, judging every key exactly as today, unless the pass
// selects.
func (cfg ReconcileConfig) reconcileSelector(local scanLocal) Selector {
	if !cfg.selects() {
		return nil
	}
	return func(listed []ListedRecord) map[string]bool {
		keysAt := make(map[string]int, len(listed))
		for _, lr := range listed {
			keysAt[lr.Host]++
		}
		apps := map[string]bool{}
		for _, lr := range listed {
			if (local.rescan && !local.skipped[lr.Key]) || cfg.selectsListed(lr, local, keysAt) {
				apps[lr.Account+"/"+lr.App] = true
			}
		}
		chosen := make(map[string]bool, len(listed))
		for _, lr := range listed {
			if apps[lr.Account+"/"+lr.App] {
				chosen[lr.Key] = true
			}
		}
		return chosen
	}
}

// selectsListed is rules 1-6 for one listed key.
func (cfg ReconcileConfig) selectsListed(lr ListedRecord, local scanLocal, keysAt map[string]int) bool {
	switch {
	case local.rows[lr.Host], local.journals[lr.Host], keysAt[lr.Host] > 1:
		return true
	case cfg.ReplicaWatched != nil && cfg.ReplicaWatched(lr.Host):
		return true
	case lr.Rec == nil:
		return false // judged anyway (selectJudged); it selects no app
	case cfg.inScope(lr.Rec.Region, lr.Rec.Pool, everywhereClass(*lr.Rec)):
		return true
	}
	if cfg.FleetOwners != nil {
		if _, onFleet := registry.FleetPlacement(lr.Rec.Region); onFleet {
			return true
		}
	}
	return false
}

// passSelector reads scanLocal from reg and returns the scan's selector, or
// nil (a full pass) when this pass does not select or the registry cannot be
// read: a box that cannot tell which hosts it holds judges everything.
// prior is nil for the pass's own scan; for the live re-scan it is that
// scan's Coverage (rule 7').
func (cfg ReconcileConfig) passSelector(reg *registry.Registry, prior *Coverage) Selector {
	if !cfg.selects() || reg == nil {
		return nil
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("provision: judging every record this pass: list routes: %v", err)
		return nil
	}
	journals, err := reg.ImportJournals()
	if err != nil {
		log.Printf("provision: judging every record this pass: the import journal could not be read: %v", err)
		return nil
	}
	local := scanLocal{rows: make(map[string]bool, len(routes)), journals: make(map[string]bool, len(journals))}
	if prior != nil {
		local.rescan, local.skipped = true, prior.Skipped
	}
	for _, rt := range routes {
		local.rows[rt.Host] = true
	}
	for _, j := range journals {
		local.journals[j.Host] = true
	}
	return cfg.reconcileSelector(local)
}
