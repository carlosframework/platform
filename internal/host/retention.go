// Ambient release retention, the box half (issue #136, spec
// 2026-08-10-releases-retention-design.md §6): for each app this box has
// routes for, read the app's retention record from the bucket and delete
// what release.PruneEligible says is safe — protecting, on top of the
// bucket-derived safety list, the versions THIS box's registry still
// records as adopted, previous or good (the fallback). Boxes race each other harmlessly: every
// delete is idempotent by store contract.
//
// Hosted-apps-only is a ruling, not an accident: an app with routes on no
// box has nothing at stake, and whole-app trash→purge owns its end of life.
package host

import (
	"context"
	"crypto/ed25519"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// retentionPass runs one enforcement sweep. Per-app isolation: one app's
// error is logged and skipped, never allowed to stop another app's
// enforcement; a partial delete leaves the remainder for the next tick.
func retentionPass(ctx context.Context, store release.Store, pub ed25519.PublicKey, reg *registry.Registry) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	type appKey struct{ acct, app string }
	pins := map[appKey]map[string]bool{}
	for _, rt := range routes {
		if rt.App == "" {
			continue
		}
		k := appKey{release.RouteAccount(rt), rt.App}
		if pins[k] == nil {
			pins[k] = map[string]bool{}
		}
		if rt.Version != "" {
			pins[k][rt.Version] = true
		}
		if rt.PrevVersion != "" {
			pins[k][rt.PrevVersion] = true
		}
		// The good build is a planned wake's fallback (zero-downtime spec
		// §8.5), and it can be neither Version nor PrevVersion once two
		// releases have failed in a row. Pruned, the fallback has no artifact
		// exactly when a failed release needs it (zdd-readiness Task 13,
		// Astra R1 T12). Pinned whatever CARLOS_SWAP says, the plan's
		// authorized flag-off exception: keeping one more version is the
		// cheap side of the trade.
		if rt.GoodVersion != "" {
			pins[k][rt.GoodVersion] = true
		}
	}
	for k, protected := range pins {
		ret, err := release.GetRetention(ctx, store, k.acct, k.app)
		if err != nil {
			log.Printf("agent: retention %s/%s: %v", k.acct, k.app, err)
			continue
		}
		if ret == nil {
			continue
		}
		eligible, err := release.PruneEligible(ctx, store, pub, k.acct, k.app, ret.Keep, time.Now(), protected)
		if err != nil {
			log.Printf("agent: retention %s/%s: %v", k.acct, k.app, err)
			continue
		}
		if len(eligible) == 0 {
			continue
		}
		deleted := 0
		for _, v := range eligible {
			if err := release.DeleteVersion(ctx, store, k.acct, k.app, v); err != nil {
				log.Printf("agent: retention %s/%s: delete %s: %v", k.acct, k.app, v, err)
				break
			}
			deleted++
		}
		log.Printf("agent: retention: pruned %d of %d eligible versions for %s/%s (keep %d)",
			deleted, len(eligible), k.acct, k.app, ret.Keep)
	}
	return nil
}
