package activator

import (
	"log"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// workerLimits is what a sidecar's row says about when the sweep stops it.
type workerLimits struct {
	idle   time.Duration // 0 = fall back to cfg.Idle
	maxRun time.Duration // 0 = no ceiling
}

func workerLimitsOf(rt registry.Route) workerLimits {
	return workerLimits{
		idle:   time.Duration(rt.IdleSeconds) * time.Second,
		maxRun: time.Duration(rt.MaxRunSeconds) * time.Second,
	}
}

// followWorkerLimitsLocked gives each running always-on worker the ceilings
// its row states now. The entry copies them when it is made, and an always-on
// worker's entry outlives every child: reaching max_run recycles the child on
// the SAME entry. Without this, a ceiling changed on the manifest reached the
// row and never the worker, which went on being recycled at the old one until
// something else stopped it or the agent restarted.
//
// A hibernating worker needs no such arm: its ceilings stop the entry, and
// its next wake makes a new one from the row. It must not be given one either:
// rows are read before a.mu is taken, so a row can be the always-on one a
// newer, hibernating entry has replaced, and no later sweep would read that
// host again to put it right.
//
// rows is this sweep's AlwaysOnWorkers read, nil when that failed, which
// leaves every worker with what it has. The caller holds a.mu.
func (a *Service) followWorkerLimitsLocked(rows []registry.Route) {
	for _, rt := range rows {
		e := a.entries[rt.Host]
		if e == nil || !e.worker || e.route.Hibernate {
			continue
		}
		now := workerLimitsOf(rt)
		if e.workerLimits == now {
			continue
		}
		log.Printf("activator: always-on sidecar %s: idle %s -> %s, max_run %s -> %s (its record changed)",
			e.host, e.workerLimits.idle, now.idle, e.workerLimits.maxRun, now.maxRun)
		e.workerLimits = now
	}
}
