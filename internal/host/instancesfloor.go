package host

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// stageTimes times a pass's stages for one slow-pass line, the way the fast
// loop's pass set does (passLegs.run): each mark closes a stage, and line
// speaks only when the whole pass took longer than slowLegAfter.
type stageTimes struct {
	now        func() time.Time
	start, cur time.Time
	took       []string
}

func newStageTimes(now func() time.Time) *stageTimes {
	t := now()
	return &stageTimes{now: now, start: t, cur: t}
}

// mark closes the stage that began at the last mark (or the start).
func (s *stageTimes) mark(name string) {
	t := s.now()
	s.took = append(s.took, fmt.Sprintf("%s %s", name, t.Sub(s.cur).Round(100*time.Millisecond)))
	s.cur = t
}

// line is the journal line for a pass named what, and whether it is slow
// enough to log.
func (s *stageTimes) line(what string) (string, bool) {
	d := s.now().Sub(s.start)
	if d <= slowLegAfter {
		return "", false
	}
	return fmt.Sprintf("agent: %s took %s (%s)", what, d.Round(100*time.Millisecond), strings.Join(s.took, ", ")), true
}

// instancesFloorPass is one pass of the 5-minute instances floor
// (instancesLoop), with its stages timed. A pass slower than slowLegAfter
// logs one line naming each stage, like the fast loop's serial pass: the
// floor runs the same reconcile and moves pass on every box, and before
// #1682 its time was in no journal (on Tito's fleet, ~55 s every five
// minutes, holding reconcileMu in front of the fast loop's passes).
func instancesFloorPass(ctx context.Context, store release.Store, reg *registry.Registry, cfg provision.ReconcileConfig,
	bs *buildStates, backfill func(context.Context) error, hub bool) {
	st := newStageTimes(time.Now)
	defer func() {
		if line, slow := st.line("instances floor stages"); slow {
			log.Print(line)
		}
	}()
	if err := backfill(ctx); err != nil {
		log.Printf("agent: claim backfill: %v", err)
	}
	st.mark("backfill")
	if err := reconcileSerialized(ctx, store, reg, cfg); err != nil {
		log.Printf("agent: instances pass: %v", err)
	}
	st.mark("reconcile")
	// The plans snapshot, then runs and console sessions, as in the pass
	// set (#1682 M2): plans publishes the disabled-host snapshot the
	// activator checks before a wake; nothing after them is theirs to wait
	// for.
	plansPass(ctx, store, reg, os.Getenv)
	st.mark("plans")
	runRunsPass(ctx)
	st.mark("runs")
	runInteractivePass(ctx)
	st.mark("interactive")
	// Every reconcile refreshes the build-state copies (settings spec
	// §4.2), this 5-minute one too: the fast leg runs only on a serial
	// move.
	if bs != nil {
		bs.refreshAll(ctx)
		st.mark("build states")
	}
	edgeRulesPass(ctx, store, reg)
	st.mark("edge rules")
	telemetryPass(ctx, store, reg)
	st.mark("telemetry")
	runMovesPass(ctx, store)
	st.mark("moves")
	if err := aliasPassReporting(ctx, store, reg, &aliasClaimCache, boxAssetAuthority, cfg.Region); err != nil {
		log.Printf("agent: instances alias pass: %v", err)
	}
	st.mark("aliases")
	if hub {
		if err := ReconcileFleetBindings(ctx, store, reg); err != nil {
			log.Printf("agent: fleet bindings reconcile: %v", err)
		}
		st.mark("fleet bindings")
	}
}
