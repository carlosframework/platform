// The box-side release GC leg (issue #221, spec
// 2026-08-22-release-gc-design.md §5): collect the on-box version store of
// staged binaries nothing references.
//
// This runs in the ROOT carlos adopt pass, not in the agent, and the reason is
// permissions rather than taste: carlos-edge.service runs ProtectSystem=strict
// with ReadWritePaths=/data /run/carlos, so the agent process cannot unlink
// under /opt/carlos at all — the same constraint that makes release staging
// relay to carlos-stage.path. That is why this cannot sit beside
// retentionPass, its conceptual sibling, which sweeps the BUCKET from inside
// that sandbox.
//
// Never fatal, by design: a box that cannot collect must still converge.
package host

import (
	"log"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// gcThisPass is the activation matrix of a destructive feature, extracted so
// a test can hold it still (spec §9): ONLY the full adopt pass sweeps — the
// hourly carlos-adopt.timer and the serial-driven carlos-adopt.path. The
// three restricted modes each exist because a narrow trigger must not run
// unrelated convergence work, and a disk sweep is the most unrelated work
// there is: -stage-only sits on a cold wake's critical path, -config-only is
// a per-write config trigger, -restart-only is a process-cycle request.
// (RunAdopt returns early for -config-only and -restart-only before its GC
// line, but this helper answers for the whole matrix so the guard is a
// tested decision rather than an artifact of control flow.)
func gcThisPass(configOnly, stageOnly, restartOnly bool) bool {
	return !configOnly && !stageOnly && !restartOnly
}

func gcPass(reg *registry.Registry, optDir string, grace time.Duration) {
	routes, err := reg.List()
	if err != nil {
		log.Printf("adopt: gc: list routes: %v", err)
		return
	}
	// Named, never silent: a live link with no binary behind it is a route
	// that cannot start, and this sweep is the one pass positioned to see it.
	if dangling, err := release.DanglingLiveLinks(optDir); err != nil {
		log.Printf("adopt: gc: %v", err)
	} else {
		for _, l := range dangling {
			log.Printf("adopt: gc: live link %s points at a binary that is gone", l)
		}
	}
	cs, err := release.GCEligible(optDir, routes, time.Now(), grace)
	if err != nil {
		log.Printf("adopt: gc: %v", err)
		return
	}
	if len(cs) == 0 {
		// Unconditional summary even when there is nothing to do: "ran,
		// found nothing" and "never ran" must not read identically in the
		// journal of a box an operator is watching fill up.
		log.Printf("adopt: gc: nothing eligible under %s", optDir)
		return
	}
	freed, errs := release.Collect(optDir, cs)
	for _, e := range errs {
		log.Printf("adopt: gc: %v", e)
	}
	log.Printf("adopt: gc: %d file(s) eligible, %s reclaimed, %d error(s)", len(cs), release.HumanBytes(freed), len(errs))
}
