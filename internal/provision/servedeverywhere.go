package provision

import "github.com/carlosframework/platform/internal/registry"

// ServedEverywhere reports whether every platform box serves rec's class:
// everywhereClass, exported so the region labels and the reconciler answer
// from one predicate (region labels spec §3.1). It answers the class
// question only. A fleet placement or a pool is the caller's to apply
// first, as inScope does.
func ServedEverywhere(rec Record) bool { return everywhereClass(rec) }

// RouteServedEverywhere is everywhereRoute: the same question asked of a
// registry row that has no record in hand.
func RouteServedEverywhere(rt registry.Route) bool { return everywhereRoute(rt) }
