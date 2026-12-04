package host

import (
	"context"
	"crypto/ed25519"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// isCanaryRoute reports whether rt follows a canary/* channel — the same
// two-segment convention bake.go's DefaultHolds wildcard matches (a bare
// "canary" with no slash is NOT covered, same as bake.go: it falls through
// to the unknown-channel default there, so it shouldn't fast-poll here
// either).
func isCanaryRoute(rt registry.Route) bool {
	return strings.HasPrefix(rt.Channel, "canary/")
}

// countExpiredCanaries counts routes (this box's own, platform aliases
// excluded — same convention as CollectBox) on a canary/* channel whose
// pointer has passed release.CanaryTTL, for the fleet status page's §5
// count (internal/status Probes.ExpiredCanaries). A canary route whose
// pointer can't be resolved at all — store unavailable, pubkey unusable, or
// the specific channel won't verify — nils the WHOLE count rather than
// undercounting: "we couldn't check" and "there are none" are different
// claims, and this function only ever makes the second one when it's sure.
// No canary routes at all is a confident, known 0 — it needs no store to
// answer "none" about routes that don't exist.
//
// Pointers are resolved at most once per distinct (account, app, channel)
// among the routes given (the local `cache` map below), mirroring adopt.go's
// Pass — this function is called once per 5-minute status tick
// (statusLoop), so N routes on this box following the same canary channel
// cost exactly ONE release.Channel() store read for that tick, not N
// (2026-08-03 review: confirmed and pinned by
// TestCountExpiredCanariesReadsEachChannelOnce). The cache is local to one
// call/one tick — nothing persists across ticks, which is fine at a
// 5-minute cadence.
func countExpiredCanaries(ctx context.Context, routes []registry.Route, store release.Store, pub ed25519.PublicKey, now time.Time) *int {
	type key struct{ acct, app, channel string }
	cache := map[key]*release.ChannelPointer{}
	n := 0
	for _, rt := range routes {
		// A forward row keeps Channel for display only; the fleet box runs
		// the canary and counts it (fleet public routes spec §4.15).
		if rt.Platform || rt.IsForward() || !isCanaryRoute(rt) {
			continue
		}
		if store == nil || len(pub) != ed25519.PublicKeySize {
			return nil // a canary route exists but nothing here can resolve its pointer
		}
		k := key{release.RouteAccount(rt), rt.App, rt.Channel}
		ptr, cached := cache[k]
		if !cached {
			p, err := release.Channel(ctx, store, pub, k.acct, k.app, k.channel)
			if err != nil {
				return nil // this route's own pointer won't verify — unknown, not zero
			}
			ptr = p
			cache[k] = ptr
		}
		if release.CanaryExpired(ptr, now) {
			n++
		}
	}
	return &n
}
