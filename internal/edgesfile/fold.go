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
//
// LIMITATION, and the reason for the log line below: that join reads both
// halves out of the ONE store it is handed, but the two halves are written
// through different ones. Edges files go through openDeployStore
// (CARLOS_DEPLOYMENT_BUCKET, unprefixed); box snapshots go through
// openStatusStore, which honours CARLOS_STATUS_BUCKET and rebases everything
// under CARLOS_STATUS_PREFIX. They are the same store by DEFAULT, not by
// guarantee — README.md's fleet section suggests a separate status bucket
// outright — and on a deployment that splits them nothing here can see the
// other half, so every edges file is dropped as unproven and the answer is
// the env list. That degradation is SAFE (env-only is exactly the
// pre-fold behaviour) but it is INVISIBLE, which is the failure class this
// whole rule exists to avoid. So when files were found and none of them
// joined, say so — configuration is the likely cause and no test can catch
// it.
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
	joined := 0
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
		joined++
		add(f.EIP)
	}
	// Files exist and not one of them proved live. A single retired box is
	// the ordinary reading of a partial miss, but a TOTAL miss usually is
	// not: either every box in the deployment went dark at once, or the two
	// halves of the join are looking at different buckets (see the doc
	// comment), or the box names on the two sides have drifted apart. All
	// three are silent otherwise — the answer is simply the env list, with
	// no error to return and nothing red anywhere. This line is the
	// tripwire. Nothing is logged when there are no files at all: a
	// deployment that has not published any is an ordinary state, not a
	// fault.
	if len(keys) > 0 && joined == 0 {
		log.Printf("edgesfile: %d edges file(s) under %s but no fresh box snapshot matched any of them — edge set is the configured list only (are edges and status in different buckets? see CARLOS_STATUS_BUCKET/CARLOS_STATUS_PREFIX)", len(keys), Prefix)
	}
	return out
}
