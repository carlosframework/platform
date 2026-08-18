// The box half of a sidecar wake request: when a sidecar's wake object
// (release.SidecarWakeKey) MOVES, wake exactly that sidecar. Pull-based like
// the restart signal it is modelled on (restart.go) — no push channel, no
// box access, and the box need not even be reachable from anywhere for this
// to work.
//
// It exists because a sidecar has no socket and nothing dials it: an
// instance wakes on its next inbound request, but a hibernating sidecar has
// no "next request" to wake on, so waking one from outside the box needs an
// explicit signal a pull-based box can notice on its own.
package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// sidecarsServed maps every sidecar route this box serves to the (account,
// app, name) triple its wake object lives at — name comes from Slug, the
// field a sidecar route carries its short name on (registry.Route's own
// doc comment; provision's reconciler stamps it from the sidecar record).
// A sidecar route with no Slug cannot be resolved to a wake key and is
// skipped: it has nothing this pass can act on.
func sidecarsServed(routes []registry.Route) map[[3]string]registry.Route {
	out := make(map[[3]string]registry.Route)
	for _, rt := range routes {
		if !rt.IsSidecar() || rt.Slug == "" {
			continue
		}
		out[[3]string{release.RouteAccount(rt), rt.App, rt.Slug}] = rt
	}
	return out
}

// sidecarWakePass is sidecar-wake's counterpart to restartGenPass
// (restart.go): read the wake-object etag of every sidecar this box serves
// and, for each one that MOVED, call wake with that sidecar's route.
//
//   - First sight of a sidecar records silently and wakes nothing. A box
//     (or an agent process) that has just started must not wake every
//     sidecar it serves because it has never seen these etags before — that
//     is the seed-don't-replay rule the serial watcher already applies
//     (agent.go's fastTick), and it is the whole safety property of this
//     feature. Without it, an agent restart would replay every wake this
//     app's sidecars have ever received — a thundering herd on boot, and
//     for a hibernating fleet a real cost, not a cosmetic one.
//   - An unchanged etag does nothing.
//   - Absent that stays absent does nothing, forever: a sidecar nobody has
//     ever woken this way has no object and never will until someone asks.
//   - Any movement wakes: the etag changed, or absent -> present (the
//     sidecar's first ever wake request).
//   - A wake object naming a sidecar this box does not serve is never even
//     read: the pass only ever builds keys from sidecarsServed, which comes
//     from THIS box's own route table. Such an object, however it moves in
//     the bucket, produces neither a wake nor an error here — it is simply
//     never asked about.
//   - A read error for one sidecar leaves its cache entry untouched and the
//     rest of the pass keeps going; the error comes back for the caller to
//     aggregate into its own log line, same discipline as restartGenPass.
//   - A sidecar route that vanishes from the route set loses its cache
//     entry: a re-added sidecar is a first sight again, which is right,
//     because a route that has just been (re-)minted is starting fresh
//     anyway.
//
// The cache is mutated in place and is expected to live for the process
// lifetime, exactly like restartGenPass's — there is nowhere else to
// remember what "changed" means between two requests that may be days
// apart. wake may be nil (no activator armed on this box): a working no-op.
func sidecarWakePass(ctx context.Context, routes []registry.Route, store release.Store, cache map[[3]string]string, wake func(rt registry.Route) error) (woken []string, readErrs []error) {
	served := sidecarsServed(routes)
	live := make(map[[3]string]bool, len(served))
	for k, rt := range served {
		live[k] = true
		_, etag, err := store.Get(ctx, release.SidecarWakeKey(k[0], k[1], k[2]))
		switch {
		case errors.Is(err, os.ErrNotExist):
			etag = genAbsent
		case err != nil:
			readErrs = append(readErrs, fmt.Errorf("%s/%s/%s: %w", k[0], k[1], k[2], err))
			continue // cache entry untouched: unknown this tick, not changed
		}
		prev, seen := cache[k]
		cache[k] = etag
		if !seen || prev == etag {
			continue
		}
		if wake == nil {
			continue
		}
		if err := wake(rt); err != nil {
			log.Printf("agent: sidecar wake requested: wake %s: %v", rt.Host, err)
			continue
		}
		woken = append(woken, rt.Host)
		log.Printf("agent: sidecar wake requested: woke %s", rt.Host)
	}
	for k := range cache {
		if !live[k] {
			delete(cache, k)
		}
	}
	return woken, readErrs
}
