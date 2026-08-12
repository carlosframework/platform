package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func snapTestRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestSnapshotPassWritesCurrentSidecarAndGeneration(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)
	at := time.Date(2026, 8, 12, 3, 0, 0, 0, time.UTC)

	var lastFP string
	if err := registrySnapshotPass(ctx, s, reg, "box1", at, &lastFP); err != nil {
		t.Fatal(err)
	}

	raw, _, err := s.Get(ctx, snapshotKey)
	if err != nil {
		t.Fatalf("current snapshot missing: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("current snapshot is empty")
	}

	metaRaw, _, err := s.Get(ctx, snapshotMetaKey)
	if err != nil {
		t.Fatalf("sidecar missing: %v", err)
	}
	var meta snapshotMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.V != 1 || meta.Box != "box1" || meta.Fingerprint == "" || meta.Bytes != len(raw) {
		t.Fatalf("sidecar = %+v (snapshot %d bytes)", meta, len(raw))
	}
	if lastFP != meta.Fingerprint {
		t.Fatalf("lastFP %q not updated to %q", lastFP, meta.Fingerprint)
	}

	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 1 || gens[0] != snapshotGenPrefix+"20260812T030000Z.db" {
		t.Fatalf("generations = %v", gens)
	}
}

func TestSnapshotPassSkipsWhenFingerprintUnchanged(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)
	at := time.Date(2026, 8, 12, 3, 0, 0, 0, time.UTC)

	var lastFP string
	if err := registrySnapshotPass(ctx, s, reg, "box1", at, &lastFP); err != nil {
		t.Fatal(err)
	}
	if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(5*time.Minute), &lastFP); err != nil {
		t.Fatal(err)
	}
	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 1 {
		t.Fatalf("unchanged registry grew generations: %v", gens)
	}

	// A registry change makes the next pass write again.
	if err := reg.Upsert(registry.Route{Host: "b.example.com", Kind: "service", Addr: "10.0.0.2:3000", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(10*time.Minute), &lastFP); err != nil {
		t.Fatal(err)
	}
	gens, err = s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 2 {
		t.Fatalf("changed registry did not write a new generation: %v", gens)
	}

	// A caps grant touches no edge-reload column, so registry.Fingerprint
	// sits still for it — which is why this pass gates on
	// SnapshotFingerprint instead. Caps and unit stamps are exactly the
	// box-scoped rows only the snapshot can rebuild; if they did not trigger
	// a pass, the standby would restore a registry missing them.
	if err := reg.SetCaps("a.example.com", "", "net_bind_service"); err != nil {
		t.Fatal(err)
	}
	if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(15*time.Minute), &lastFP); err != nil {
		t.Fatal(err)
	}
	gens, err = s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 3 {
		t.Fatalf("caps-only change did not snapshot: generations = %v (want 3) — a caps grant would never reach the bucket", gens)
	}

	// Same for a console unit stamp.
	if err := reg.SetUnit("a.example.com", "console.service"); err != nil {
		t.Fatal(err)
	}
	if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(20*time.Minute), &lastFP); err != nil {
		t.Fatal(err)
	}
	gens, err = s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 4 {
		t.Fatalf("unit-only change did not snapshot: generations = %v (want 4)", gens)
	}
}

// The sidecar's fingerprint field must be the digest the pass actually gates
// on, or seedSnapshotFingerprint would seed lastFP with a value the next
// pass can never match and every restart would re-snapshot.
func TestSnapshotSidecarCarriesSnapshotFingerprint(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)

	var lastFP string
	if err := registrySnapshotPass(ctx, s, reg, "box1", time.Date(2026, 8, 12, 3, 0, 0, 0, time.UTC), &lastFP); err != nil {
		t.Fatal(err)
	}
	want, err := reg.SnapshotFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	metaRaw, _, err := s.Get(ctx, snapshotMetaKey)
	if err != nil {
		t.Fatal(err)
	}
	var meta snapshotMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Fingerprint != want {
		t.Fatalf("sidecar fingerprint = %q, want SnapshotFingerprint %q", meta.Fingerprint, want)
	}
}

// readSnapshotMeta is what makes the foreign-box overwrite loud (the
// cold-standby clobber the runbook's step 0 exists to prevent). It must
// report the prior writer's box, and must degrade to nil rather than
// erroring when there is no sidecar at all.
func TestReadSnapshotMetaReportsPriorWriter(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)
	at := time.Date(2026, 8, 12, 3, 0, 0, 0, time.UTC)

	if got := readSnapshotMeta(ctx, s); got != nil {
		t.Fatalf("readSnapshotMeta with no sidecar = %+v, want nil", got)
	}

	var lastFP string
	if err := registrySnapshotPass(ctx, s, reg, "dead-box", at, &lastFP); err != nil {
		t.Fatal(err)
	}
	got := readSnapshotMeta(ctx, s)
	if got == nil || got.Box != "dead-box" {
		t.Fatalf("readSnapshotMeta = %+v, want Box \"dead-box\"", got)
	}

	// The standby case: a different box overwrites. The pass does NOT refuse
	// it (a legitimate promotion is indistinguishable) — it logs — so the
	// write must still land, now naming the standby.
	if err := reg.Upsert(registry.Route{Host: "c.example.com", Kind: "service", Addr: "10.0.0.3:3000", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := registrySnapshotPass(ctx, s, reg, "standby-box", at.Add(5*time.Minute), &lastFP); err != nil {
		t.Fatal(err)
	}
	got = readSnapshotMeta(ctx, s)
	if got == nil || got.Box != "standby-box" {
		t.Fatalf("after a standby write readSnapshotMeta = %+v, want Box \"standby-box\"", got)
	}
}

func TestSnapshotPassPrunesGenerationsBeyondKeep(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)
	at := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)

	var lastFP string
	for i := 0; i < snapshotKeep+3; i++ {
		// Change the registry each round so no pass skips.
		if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Version: string(rune('a' + i))}); err != nil {
			t.Fatal(err)
		}
		if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(time.Duration(i)*5*time.Minute), &lastFP); err != nil {
			t.Fatal(err)
		}
	}
	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != snapshotKeep {
		t.Fatalf("kept %d generations, want %d: %v", len(gens), snapshotKeep, gens)
	}
	// The survivors must be the newest ones: the earliest kept stamp is round 3's.
	if gens[0] != snapshotGenPrefix+"20260812T001500Z.db" {
		t.Fatalf("oldest kept generation = %q, want the round-3 stamp", gens[0])
	}
}

func TestSeedSnapshotFingerprintEmptyWhenNoSidecar(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	if got := seedSnapshotFingerprint(context.Background(), s); got != "" {
		t.Fatalf("seedSnapshotFingerprint = %q, want empty with no sidecar written yet", got)
	}
}

// TestSeedSnapshotFingerprintMatchingSidecarSkipsFirstPass proves the
// registrySnapshotLoop wiring this backs: reading lastFP from the bucket
// sidecar at loop start (rather than starting it empty in memory) makes the
// very first pass after a restart a no-op when the registry has not changed
// since the last snapshot — the crash-loop case addition 1 of the Task 2
// review exists to fix.
func TestSeedSnapshotFingerprintMatchingSidecarSkipsFirstPass(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)
	at := time.Date(2026, 8, 12, 3, 0, 0, 0, time.UTC)

	// A prior process ran a pass and wrote the sidecar, then exited (or
	// crashed) — its in-memory lastFP is gone.
	var priorFP string
	if err := registrySnapshotPass(ctx, s, reg, "box1", at, &priorFP); err != nil {
		t.Fatal(err)
	}

	// A fresh process seeds lastFP from the bucket instead of starting empty.
	seeded := seedSnapshotFingerprint(ctx, s)
	if seeded == "" || seeded != priorFP {
		t.Fatalf("seeded fingerprint = %q, want %q", seeded, priorFP)
	}

	lastFP := seeded
	if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(5*time.Minute), &lastFP); err != nil {
		t.Fatal(err)
	}
	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 1 {
		t.Fatalf("seeded lastFP did not skip the unchanged registry: generations = %v (want 1, no new write)", gens)
	}
}
