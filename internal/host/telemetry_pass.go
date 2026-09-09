// The analytics switch pass (spec 2026-09-07 §3.3): resolve
// telemetry.json app → account → default for every (account, app) this
// box serves and hand the edge a fresh switch map. Rides the serial-
// triggered full pass and the five-minute instances loop, so a console
// write lands within seconds and the hourly floor stands underneath.
package host

import (
	"context"
	"log"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

var analyticsSink atomic.Pointer[func(map[string]bool)]

// setAnalyticsSink registers where a resolved switch map goes (the edge's
// SetAnalyticsOn), the way setUpstreamSource publishes the prober table.
func setAnalyticsSink(fn func(map[string]bool)) { analyticsSink.Store(&fn) }

// telemetrySwitches resolves the count switch for each distinct
// (account, app) among the box's routes. Status routes carry no app and
// are skipped. One Resolve (two Gets) per pair; a pair that fails to
// resolve is left OFF and logged — off is the safe side of this switch.
func telemetrySwitches(ctx context.Context, s release.Store, reg *registry.Registry) (map[string]bool, error) {
	routes, err := reg.List()
	if err != nil {
		return nil, err
	}
	on := map[string]bool{}
	seen := map[string]bool{}
	for _, rt := range routes {
		if rt.Kind == "status" || rt.App == "" {
			continue
		}
		sqid := release.RouteAccount(rt)
		key := sqid + "/" + rt.App
		if seen[key] {
			continue
		}
		seen[key] = true
		res, err := telemetry.Resolve(ctx, s, sqid, rt.App)
		if err != nil {
			log.Printf("agent: telemetry resolve %s: %v (analytics stays off)", key, err)
			continue
		}
		if res.Count == telemetry.CountEdge {
			on[key] = true
		}
	}
	return on, nil
}

// telemetryPass resolves and pushes; errors are one log line each.
func telemetryPass(ctx context.Context, s release.Store, reg *registry.Registry) {
	sink := analyticsSink.Load()
	if sink == nil {
		return
	}
	on, err := telemetrySwitches(ctx, s, reg)
	if err != nil {
		log.Printf("agent: telemetry pass: %v", err)
		return
	}
	(*sink)(on)
}
