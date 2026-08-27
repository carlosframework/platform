package release

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"os"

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
// And judged by a link that RESOLVES, not merely one that exists. The caller
// is ExecBackend.ensureLiveLink, which reaches this hook whenever os.Stat of
// the link fails — and os.Stat FOLLOWS symlinks, so "link present, staged
// version gone" (a GC/rollback race, an operator's /opt cleanup, a partially
// restored volume) arrives here exactly like "link absent". The pass REPAIRS
// that state (issue #221 final review, 1b): adoptHost's cur == ver path stats
// the link and, when the target is gone, re-stages the same version through
// ensureStaged and re-points — so a cold wake over a dangling link normally
// heals itself right here. The stat below is the check that the repair
// actually landed: it can still fail (bucket unreachable, or the version
// pruned from the bucket by #136 retention), and then the dangling link is
// reported as the error it is, naming the missing target — never as success
// the caller would answer by exec'ing a path that does not resolve.
//
// dataDir is where the bake clock lives (BakeDir; /data in production), so
// the window a cold wake observes is the same one the hourly root pass
// measures — a cold wake must never become a bake bypass by keeping its own
// clock.
//
// opts are appended to the internal pass's options — the caller's chance to
// carry OnStageBlocked, so a cold wake on a hardened box relays its blocked
// stage to the root pass instead of just erroring (the agent's
// materializeHook does exactly this). BakeDir is always set first and is not
// the caller's to override.
func MaterializeHost(ctx context.Context, reg *registry.Registry, s Store, pub ed25519.PublicKey, optDir, dataDir, host string, opts ...PassOption) error {
	only := func(rt registry.Route) bool { return rt.Host == host }
	if err := PassFilter(ctx, reg, s, pub, optDir, nil, only, append([]PassOption{BakeDir(dataDir)}, opts...)...); err != nil {
		return fmt.Errorf("materialize %s: %w", host, err)
	}
	link := LiveLink(optDir, host)
	target, err := os.Readlink(link)
	switch {
	case err != nil && os.IsNotExist(err):
		return fmt.Errorf("materialize %s: no adoptable head (nothing promoted for its channel, or the head is bake-held)", host)
	case err != nil:
		return fmt.Errorf("materialize %s: read live link %s: %w", host, link, err)
	}
	// The link is there; stat FOLLOWS it, so this is the question the caller
	// actually has — is there a binary at the end of it?
	if _, err := os.Stat(link); err != nil {
		return fmt.Errorf("materialize %s: live link %s points at %s, which does not resolve (%v) — the staged version was removed and the pass could not re-stage it (see its log; is the version still in the bucket?); re-promote the channel", host, link, target, err)
	}
	return nil
}
