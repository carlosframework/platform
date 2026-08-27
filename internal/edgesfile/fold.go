package edgesfile

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// EdgeIPs is the deployment's live edge address set: every EIP published by a
// box whose STATUS SNAPSHOT is still fresh, unioned with env (the operator's
// PLATFORM_EDGE_IPS).
//
// The union is the whole failure story. Nothing here deletes anything, so the
// fold can only WIDEN what counts as "pointing at us" — which means a short
// fold, an unreadable store, or a deployment with no snapshots at all
// degrades to exactly the pre-fold behaviour (env only) and never below it.
// Contrast internal/steering, which fails CLOSED on a short fold because a
// short fold THERE deletes DNS records.
//
// Liveness is the status snapshot, never the edges file's own Generation:
// Generation moves only when the file is WRITTEN, and the writer's change
// gate exists precisely so an unchanged file is never republished — so a
// healthy box's Generation is arbitrarily old and would fail any age bound.
// statusTick's WriteBox is unconditional every tick, so BoxStale is a real
// liveness signal. Without one, a retired box's lingering edges file would
// keep a DEAD customer domain reading "pointing" forever.
func EdgeIPs(ctx context.Context, s release.Store, env []string, now time.Time) []string {
	out := append([]string(nil), env...)
	add := func(ip string) {
		if ip != "" && !slices.Contains(out, ip) {
			out = append(out, ip)
		}
	}
	if s == nil {
		return out
	}
	live := map[string]bool{}
	boxes, err := status.LoadBoxes(ctx, s)
	if err != nil {
		log.Printf("edgesfile: could not load box snapshots (%v) — edge set falls back to the configured list", err)
		return out
	}
	for _, b := range boxes {
		if !status.BoxStale(b, now, status.SnapshotPeriod) {
			live[b.Label] = true
		}
	}
	keys, err := s.List(ctx, Prefix)
	if err != nil {
		log.Printf("edgesfile: could not list %s (%v) — edge set falls back to the configured list", Prefix, err)
		return out
	}
	for _, key := range keys {
		body, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("edgesfile: %s: %v", key, err)
			continue
		}
		f, err := Parse(body)
		if err != nil {
			log.Printf("edgesfile: %s: %v", key, err)
			continue
		}
		if !live[f.Box] {
			continue // no fresh snapshot: not evidence of a live edge
		}
		add(f.EIP)
	}
	return out
}
