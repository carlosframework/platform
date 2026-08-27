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
		return
	}
	freed, errs := release.Collect(optDir, cs)
	for _, e := range errs {
		log.Printf("adopt: gc: %v", e)
	}
	log.Printf("adopt: gc: %d file(s) eligible, %s reclaimed, %d error(s)", len(cs), release.HumanBytes(freed), len(errs))
}
