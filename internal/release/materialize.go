package release

import (
	"context"
	"crypto/ed25519"
	"fmt"

	"github.com/carlosframework/platform/internal/registry"
)

// MaterializeHost stages host's channel head and points its live symlink —
// the cold-wake, on-demand form of the adopt pass (carlos-deploy spec §5).
// It IS the adopt pass, filtered to one host with restart=nil (the host is
// cold; the activator execing it is the "restart"): bake holds, signature
// verification, staging, and the Version stamp are all the pass's own —
// a second staging path is exactly the drift this refuses to create.
//
// Success is judged by the symlink, not the pass error: PassFilter logs
// per-route trouble rather than returning it (only foundation failures — an
// unreadable registry, an unwritable bake clock — come back as errors), and
// "held by a bake window", "nothing promoted for this channel" and "no such
// host" all correctly leave the link absent. A caller about to exec the
// binary needs the link, so an absent link is this function's error.
//
// dataDir is where the bake clock lives (BakeDir; /data in production), so
// the window a cold wake observes is the same one the hourly root pass
// measures — a cold wake must never become a bake bypass by keeping its own
// clock.
func MaterializeHost(ctx context.Context, reg *registry.Registry, s Store, pub ed25519.PublicKey, optDir, dataDir, host string) error {
	only := func(rt registry.Route) bool { return rt.Host == host }
	if err := PassFilter(ctx, reg, s, pub, optDir, nil, only, BakeDir(dataDir)); err != nil {
		return fmt.Errorf("materialize %s: %w", host, err)
	}
	v, err := LiveVersion(optDir, host)
	if err != nil {
		return fmt.Errorf("materialize %s: %w", host, err)
	}
	if v == "" {
		return fmt.Errorf("materialize %s: no adoptable head (nothing promoted for its channel, or the head is bake-held)", host)
	}
	return nil
}
