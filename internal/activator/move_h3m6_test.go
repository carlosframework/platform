package activator

// Hunt H3-M6, the move route (Fable round 1 P1 candidate, Astra P1-2):
// shopapp creates acme.example.com in a region whose bucket is clean,
// never wakes it, and moves it to the region where titogo's deleted
// record of the same host left its replica. This witness runs the box
// half of a legacy move as it runs in production: the source round mirrors
// the source's own prefix into the target's moves/<host>/ (movespass.go
// legacyMoveRound, lease.MirrorPrefix), and the target's first wake is
// Restore. A never-woken host has nothing in the source prefix, so the
// round stages nothing, the promotion has nothing to promote, and the wake
// restores the target's own prefix: titogo's database. The console's move
// doors refuse such a move (hunt H3-M6, internal/console/moveleftovers.go);
// the box cannot tell whose the prefix is.

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

func TestH3M6MoveOfANeverWokenHostLandsOnTheTargetsLeftover(t *testing.T) {
	ctx := context.Background()
	b := testExecBackend(t) // the target box
	f := newFakeMirrorStore()
	b.Mirror = f
	host := "acme.example.com"
	const sourceBucket = "source-region-data"

	// titogo's deleted record left its replica in the target's bucket.
	leftover := b.Cfg.hibernatePrefix(host) + "/ltx/0/0000000000000001-0000000000000001.ltx"
	f.put(b.Cfg.Bucket, leftover, "titogo")

	// The source's round for shopapp's never-woken host: nothing to copy.
	round, err := lease.MirrorPrefix(ctx, f, sourceBucket, HibernatePrefix("", host), b.Cfg.Bucket, MovesPrefix(host), lease.Receipts{})
	if err != nil {
		t.Fatal(err)
	}
	if round.Changed != 0 {
		t.Fatalf("the round staged %d objects for a host that never woke", round.Changed)
	}

	var restoredFrom []string
	setKnob(t, &restoreReplica, func(_ context.Context, dbPath, bucket, prefix, _ string) (bool, error) {
		objs, _ := f.List(context.Background(), bucket, prefix)
		if len(objs) == 0 {
			return false, nil
		}
		restoredFrom = append(restoredFrom, bucket+"/"+prefix)
		return true, writeMinimalSQLite(dbPath)
	})
	// shopapp's record, landed: its first wake on the target.
	rt := registry.Route{Host: host, Kind: "instance", Account: "acct", App: "shopapp", Socket: filepath.Join(t.TempDir(), "i.sock")}
	fresh, err := b.Restore(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if fresh || len(restoredFrom) != 1 || restoredFrom[0] != b.Cfg.Bucket+"/"+b.Cfg.hibernatePrefix(host) {
		t.Fatalf("fresh %v, restored from %v", fresh, restoredFrom)
	}
	if own, _ := f.List(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host)); own[leftover].ETag != "titogo" {
		t.Fatalf("own prefix = %v", own)
	}
	// Witnessed: shopapp's first wake restored titogo's replica. This is
	// the box behaving as designed for a host with no owner stamp
	// (docs/superpowers/notes/2026-11-30-h3-m6-box-owner-binding.md).
}
