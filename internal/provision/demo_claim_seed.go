package provision

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

func (s *SeedSource) DemoClaim() bool { return s != nil && s.Kind == seeds.KindDemoClaim }

func validateDemoClaimSeed(rec Record) error {
	s := rec.Seed
	if s == nil {
		return nil
	}
	if !s.DemoClaim() {
		if s.ClaimID != "" {
			return fmt.Errorf("%w: claim id on another seed kind", ErrSeedConflict)
		}
		return nil
	}
	if !seeds.ValidID(s.ID) || !demobuild.ValidJobID(s.ClaimID) || s.From != "" || s.TXID != "" || s.Replaces != "" ||
		rec.Demo != nil || rec.DemoClaim != nil || rec.HA || rec.Runtime != "" || rec.KindOrDefault() != "instance" || !rec.DerivesPaths() {
		return fmt.Errorf("%w: invalid fresh claim seed", ErrSeedConflict)
	}
	if s.State != seeds.StateCommitted {
		_, fleet := registry.FleetPlacement(rec.Region)
		if fleet || !rec.HibernateOrDefault() || rec.Unit != "" || rec.Role != "" || len(rec.Replicas) != 0 || rec.Pool != "" || rec.FleetBox != "" || rec.ReplicaAssignment != nil || rec.Move != nil || rec.ActiveRun.Open() || rec.Interactive != nil {
			return fmt.Errorf("%w: unsupported claim placement", ErrSeedConflict)
		}
	}
	switch s.State {
	case seeds.StateReserving:
		if s.SHA256 != "" || s.Bytes != 0 || s.VerifyHash != "" {
			return fmt.Errorf("%w: reserving claim has snapshot", ErrSeedConflict)
		}
	case seeds.StateReady, seeds.StatePlaced, seeds.StateCommitted:
		if !demobuild.ValidDigest(s.SHA256) || s.Bytes <= 0 || s.Bytes > 268435456 || !demobuild.ValidDigest(s.VerifyHash) {
			return fmt.Errorf("%w: invalid claim snapshot", ErrSeedConflict)
		}
	case seeds.StateAborted, seeds.StateRolledBack:
	default:
		return fmt.Errorf("%w: invalid claim state", ErrSeedConflict)
	}
	return nil
}

func SeedPublishDemoClaim(id, claimID, sha string, bytes int64, verifyHash string) func(*Record) error {
	return func(rec *Record) error {
		if err := seedIn(rec, id, seeds.KindDemoClaim, seeds.StateReserving); err != nil {
			return err
		}
		if rec.Seed.ClaimID != claimID {
			return ErrSeedConflict
		}
		next := *rec
		next.Seed = cloneSeed(rec.Seed)
		next.Seed.State, next.Seed.SHA256, next.Seed.Bytes, next.Seed.VerifyHash = seeds.StateReady, sha, bytes, verifyHash
		if err := validateDemoClaimSeed(next); err != nil {
			return err
		}
		rec.Seed = next.Seed
		return nil
	}
}
func SeedCommitDemoClaim(id, claimID string) func(*Record) error {
	return func(rec *Record) error {
		if err := seedIn(rec, id, seeds.KindDemoClaim, seeds.StatePlaced); err != nil {
			return err
		}
		if rec.Seed.ClaimID != claimID {
			return ErrSeedConflict
		}
		if err := validateDemoClaimSeed(*rec); err != nil {
			return err
		}
		rec.Seed.State = seeds.StateCommitted
		return nil
	}
}

func demoClaimSeedRow(rec Record, row registry.Route) bool {
	src, err := seeds.ParseRowSeed(row.SeedSource)
	return err == nil && src != nil && src.Kind == seeds.KindDemoClaim && src.ID == rec.Seed.ID && src.ClaimID == rec.Seed.ClaimID &&
		row.Host == rec.Host && row.Account == rec.Account && row.App == rec.App && row.Kind == "instance" && row.Provisioned &&
		row.Incarnation == rec.Incarnation && row.ServingSeq == rec.MoveSeq && row.Runtime == "" && !row.IsDemo() && !row.HA && row.Unit == "" && row.Backing == "" && row.Tunnel == "" && row.Addr == "" && row.Addrs == ""
}

func demoClaimSeedGate(rec Record) string {
	if rec.Seed.State == seeds.StateCommitted {
		return ""
	}
	if rec.Seed.State == seeds.StateReady || rec.Seed.State == seeds.StatePlaced {
		return rec.Seed.VerifyHash
	}
	return registry.ImportGateClosed
}

// abortDemoClaimSeed closes the durable row before fencing it. No legacy
// route or swap journal participates. A missing marker never authorizes data
// removal; even that case requires a proven stop before acknowledging cleanup.
func abortDemoClaimSeed(ctx context.Context, store release.Store, reg *registry.Registry, cfg ReconcileConfig, rec Record, row *registry.Route) {
	if cfg.DryRun || !rollbackArmed(cfg.Seeds) || cfg.ClaimEnabled {
		return
	}
	fail := func(err error) { log.Printf("provision: claim seed %s abort deferred: %v", rec.Seed.ID, err) }
	if row != nil {
		if !NestedPaths(cfg.DataDir, *row) {
			return
		}
		if !demoClaimSeedRow(rec, *row) {
			return
		}
		if err := reg.CompareSeedGate(*row, SeedColumn(rec), registry.ImportGateClosed); err != nil {
			fail(err)
			return
		}
	}
	h := cfg.Seeds
	gen, err := h.NextFenceGen()
	if err != nil || gen == 0 {
		return
	}
	proceed, err := h.FenceForRollback(ctx, rec.Host, gen)
	defer h.LiftFence(rec.Host, gen)
	if err != nil || !proceed {
		return
	}
	current, err := reg.Get(rec.Host)
	if err != nil {
		fail(err)
		return
	}
	if current != nil && (!demoClaimSeedRow(rec, *current) || current.ImportGate != registry.ImportGateClosed) {
		return
	}
	// Re-read authority after stop. A retry never acts on a changed lifetime,
	// operation or seed, even if a former pass had already closed its row.
	fresh, err := GetRecord(ctx, store, rec.Account, rec.App, rec.Host)
	if err != nil || fresh.Incarnation != rec.Incarnation || fresh.Seed == nil || fresh.Seed.ClaimID != rec.Seed.ClaimID || fresh.Seed.ID != rec.Seed.ID || (fresh.Seed.State != seeds.StateAborted && fresh.Seed.State != seeds.StateRolledBack) {
		return
	}
	db := NestedDBPath(cfg.DataDir, rec.Host)
	marker, err := h.LocalSeedID(db)
	if err != nil {
		fail(err)
		return
	}
	if marker == rec.Seed.ID {
		if err = h.RemoveLocal(registry.Route{Host: rec.Host, Kind: "instance", DBPath: db}); err != nil {
			fail(err)
			return
		}
	}
	if err = cfg.Seeds.Data.Delete(ctx, seeds.SnapshotKey(rec.Host, rec.Seed.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fail(err)
		return
	}
	if fresh.Seed.State == seeds.StateRolledBack {
		if current != nil {
			_, _ = reg.DeleteSeedRoute(*current)
		}
		return
	}
	_, err = SetRecordSeed(ctx, store, rec.Account, rec.App, rec.Host, func(r *Record) error {
		if r.Incarnation != rec.Incarnation || r.Seed == nil || r.Seed.ClaimID != rec.Seed.ClaimID {
			return ErrSeedConflict
		}
		return SeedRolledBack(rec.Seed.ID)(r)
	})
	if err != nil {
		fail(err)
		return
	}
	if current != nil {
		_, err = reg.DeleteSeedRoute(*current)
		if err != nil {
			fail(err)
		}
	}
}

// removeDemoClaimOrphan is the removal path for an uncommitted seed whose
// record disappeared. Keep the closed route until stop and local cleanup
// finish, so a crash cannot turn its database into another app's warm data.
func removeDemoClaimOrphan(ctx context.Context, store release.Store, reg *registry.Registry, cfg ReconcileConfig, row registry.Route) (bool, error) {
	src, err := seeds.ParseRowSeed(row.SeedSource)
	if err != nil {
		return false, err
	}
	if src == nil || src.Kind != seeds.KindDemoClaim || src.State == seeds.StateCommitted {
		return false, nil
	}
	if cfg.ClaimEnabled || row.HoldOp != "" || !rollbackArmed(cfg.Seeds) || !NestedPaths(cfg.DataDir, row) || row.DBPath != NestedDBPath(cfg.DataDir, row.Host) {
		return true, ErrSeedConflict
	}
	if err = reg.CompareSeedGate(row, row.SeedSource, registry.ImportGateClosed); err != nil {
		return true, err
	}
	row.ImportGate = registry.ImportGateClosed
	h := cfg.Seeds
	gen, err := h.NextFenceGen()
	if err != nil {
		return true, err
	}
	if gen == 0 {
		return true, ErrSeedConflict
	}
	ok, err := h.FenceForRollback(ctx, row.Host, gen)
	defer h.LiftFence(row.Host, gen)
	if err != nil {
		return true, err
	}
	if !ok {
		return true, ErrSeedConflict
	}
	current, err := reg.Get(row.Host)
	if err != nil {
		return true, err
	}
	if current == nil {
		return true, nil
	}
	if *current != row {
		return true, ErrSeedConflict
	}
	// The scan can predate a new record. Read fresh authority after the stop.
	rec, _, _, err := GetRecordRaw(ctx, freshStore(store), row.Account, row.App, row.Host)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, err
	}
	if err == nil && !rec.Retired {
		return true, ErrSeedConflict
	}
	if rec != nil && (rec.Incarnation != row.Incarnation || !rec.Seed.DemoClaim() || rec.Seed.ID != src.ID || rec.Seed.ClaimID != src.ClaimID) {
		return true, ErrSeedConflict
	}
	marker, err := h.LocalSeedID(row.DBPath)
	if err != nil {
		return true, err
	}
	if marker == src.ID {
		if err = h.RemoveLocal(row); err != nil {
			return true, err
		}
	}
	deleted, err := reg.DeleteSeedRoute(row)
	if err != nil {
		return true, err
	}
	if !deleted {
		return true, ErrSeedConflict
	}
	return true, nil
}
