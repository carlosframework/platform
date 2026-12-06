package appconfig

import (
	"context"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// routeOverlays is one SyncExec pass's instance layer (senders design §6.2),
// resolved per route after the group base. Same loader, same cost, same
// failure contract as the unit pass's: one listing per app, a Get only for a
// host it named, and an unresolved overlay leaves the file exactly as it is.
//
// With WithOverlayIndex (the change index armed), an app's host set may come
// from the index instead of a listing (spec §3.2). Such an answer only
// certifies "nothing to do": the route's write path stops at its first
// mutation (errOverlayUnconfirmed), and the route is resolved again from a
// live listing before anything is done for it.
type routeOverlays struct {
	ctx  context.Context
	s    release.Store
	ix   *OverlayIndex
	load func(acct, app, host string) (*Manifest, string, bool, error)
	// confirmFailed holds the apps whose confirming listing failed this
	// pass: their other routes that would change are left as they are
	// without listing again, as a cached listing failure is today.
	confirmFailed map[[2]string]bool
	// said: one line per app when the LISTING fails, not one per route:
	// every route of that app fails identically and for the same reason,
	// since the loader caches that failure per (account, app),
	// independent of Environment, which is why this is keyed on the app and
	// not the group. A per-host Get or parse failure is a DIFFERENT claim:
	// two routes can have two separately corrupt overlay objects, each
	// wrong for its own reason, so that case is never folded in here; see
	// report.
	said map[[2]string]bool
}

// newRouteOverlays starts a pass's instance layer over ix. full is a pass
// over the complete route set (no WithRouteFilter); routes are every route
// on the box. A full pass first drops from ix the apps no route names any
// more (OverlayIndex.retain); a filtered one never evicts.
func newRouteOverlays(ctx context.Context, s release.Store, ix *OverlayIndex, routes []registry.Route, full bool) *routeOverlays {
	if full && ix != nil {
		apps := map[[2]string]bool{}
		for _, rt := range routes {
			apps[[2]string{release.RouteAccount(rt), rt.App}] = true
		}
		ix.retain(apps)
	}
	return &routeOverlays{
		ctx:           ctx,
		s:             s,
		ix:            ix,
		load:          indexedOverlayLoader(ctx, s, ix),
		confirmFailed: map[[2]string]bool{},
		said:          map[[2]string]bool{},
	}
}

// report names a route's unresolved overlay; the caller leaves its file as
// it is.
func (ro *routeOverlays) report(acct, app, host string, err error) {
	var listErr *instanceOverlayListErr
	if !errors.As(err, &listErr) {
		// A per-host Get or parse failure, unlike the listing below, is
		// specific to THIS route: the listing already succeeded (it named
		// this host), so another route of the same app can have a perfectly
		// good overlay, or a failure of its own for a different reason.
		// Folding this into the app-level line would leave that route's
		// stale config file invisible, so it is reported every time.
		fmt.Printf("  %s: instance config unresolved, config file left as-is: %v\n", host, err)
		return
	}
	// Said ONCE per (account, app), not once per route: the listing this
	// failed on is cached per app inside the loader, so every route of the
	// app, across every environment it is bound to, fails identically and
	// for the same reason; a line each would bury the cause under its own
	// repetitions on a box with many routes.
	ak := [2]string{acct, app}
	if ro.said[ak] {
		return
	}
	ro.said[ak] = true
	// host anchors the line to a real route (the first one this pass
	// happened to reach), matching sync.go's own wording, so an operator
	// scanning the log has a hostname to grep for: every other route of
	// this app is silently covered by the same line.
	fmt.Printf("  %s/%s: instance config unresolved (seen at %s), config files left as-is: %v\n", acct, app, host, err)
}

// gate makes cb's write path stop at its first mutation when the route's
// overlay answer is unconfirmed. The cache certifies only "unchanged" (spec
// §3.2, A1), and that is enforced where the file is touched: with a cached
// answer the write path returns errOverlayUnconfirmed in place of its first
// write, replace or removal, so nothing (file, restart, ack) follows from the
// cache. The route is then confirmed against a live listing (confirm) and
// resolved again from it. A route that renders unchanged never gets that
// far, which is what the live listing would have done unless an overlay was
// created with its bump lost: that one is delivered at the gate's max age.
func (ro *routeOverlays) gate(cb *Callbacks, unconfirmed bool) {
	if unconfirmed {
		cb.beforeMutate = func() error { return errOverlayUnconfirmed }
	}
}

// confirm lists the app live after a route's write path stopped on a cached
// answer. True: resolve the route again, from the confirmed listing. False:
// the listing failed (now or earlier this pass) and the route's file is left
// as it is.
func (ro *routeOverlays) confirm(acct, app, host string) bool {
	ak := [2]string{acct, app}
	if ro.confirmFailed[ak] {
		fmt.Printf("  %s: overlay listing failed; leaving the file\n", host)
		return false
	}
	if err := ro.ix.Confirm(ro.ctx, ro.s, acct, app); err != nil {
		ro.confirmFailed[ak] = true
		fmt.Printf("  %s: overlay listing failed; leaving the file\n", host)
		fmt.Printf("  %s/%s: instance config listing failed: %v\n", acct, app, err)
		return false
	}
	return true
}
