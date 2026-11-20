package activator

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
)

// File seeds on a customer-fleet box (fleet seeded create design §3.5,
// §3.6). Placement is seededRestore's, with three rules of its own, each
// for a seed that is not yet placed:
//
//   - staging is never read. Anything under moves/<host>/ refuses the
//     wake before the replica question is asked, and the retry restore
//     runs with staging promotion off (R3-2);
//   - a replica under the host's prefix is restored only when the seed
//     marker beside the database names this seed. Any other replica was
//     not made by this seed and is never restored (R2-2);
//   - a failure that a retry cannot fix is reported to the console, which
//     aborts the seed. The hostname is then held until the box's rollback
//     proves nothing of it is left (provision.rollbackFleetFileSeed).
//
// Once placed, the row's wakes are ordinary restores.

// fleetFileSeed reports a file seed this customer-fleet box has still to
// place: the one case the rules above are for. A region box, a --from seed,
// an import and a placed seed all answer false, and behave as before.
func (b *ExecBackend) fleetFileSeed(src *seeds.RowSeed) bool {
	return b.CustomerFleet && src != nil && src.Kind == seeds.KindFile && src.State != seeds.StatePlaced
}

// seedCopyExists is FS-40: the member's sentence for a fleet seed file
// refused because a copy this seed did not make is in the fleet's storage.
func seedCopyExists(host string, err error) error {
	return &SeedPlacementError{Sentence: fmt.Sprintf("%s could not start from its seed: a copy of data already exists for this hostname.", host),
		Err: err, code: provision.SeedCodeCopyExists}
}

// stagingEmpty is the staging probe, over b.Mirror.List (which lists the
// prefix whole): true only for a listing that answered and found nothing.
// A box with no bucket reader cannot answer, which is an error and never
// "empty".
func (b *ExecBackend) stagingEmpty(ctx context.Context, host string) (bool, error) {
	if b.Mirror == nil {
		return false, errors.New("this box has no reader for its bucket's staging prefix")
	}
	staged, err := b.Mirror.List(ctx, b.Cfg.Bucket, MovesPrefix(host))
	if err != nil {
		return false, err
	}
	return len(staged) == 0, nil
}

// fleetSeedStagingRefusal is the staging rule, asked before the replica
// question: nil only when moves/<host>/ was listed and is empty. Objects
// there are a copy this seed did not make (reported, FS-40). A listing
// that fails is not an answer: the wake fails, nothing is reported, and the
// next wake asks again (plan decision D7).
func (b *ExecBackend) fleetSeedStagingRefusal(ctx context.Context, host string) error {
	empty, err := b.stagingEmpty(ctx, host)
	if err != nil {
		return fmt.Errorf("seed fallback for %s: cannot tell whether a staged copy of it exists: %w", host, err)
	}
	if !empty {
		return seedCopyExists(host, fmt.Errorf("objects under %s", MovesPrefix(host)))
	}
	return nil
}

// fleetSeedNotOwn is the refusal for a host that has a replica this seed
// cannot be shown to have made. The admission rule is seededRestore's, run
// there under the start rule: the replica is this seed's only when its own
// earlier placement is still at dbPath, which is the database there
// together with the <db>.seed marker naming the seed (seedPlacedAt). Both,
// because the marker is written before the database is renamed into place:
// a marker alone is a placement that never finished, which uploaded
// nothing, so a replica beside it is not this seed's. No marker, another
// seed's, a marker with no database, or either one unreadable (cause) does
// not prove it: reported, FS-40, and nothing is restored.
func fleetSeedNotOwn(host, dbPath string, cause error) error {
	if cause != nil {
		return seedCopyExists(host, fmt.Errorf("the seed's placement at %s cannot be read: %w", dbPath, cause))
	}
	return seedCopyExists(host, fmt.Errorf("the host has a replica, and %s is not this seed's placed database with its marker", dbPath))
}

// reportSeedFailure tells the console of a failure no retry can fix, for a
// fleet file seed: a snapshot that does not match its record, one that is
// not a database, or a copy that already exists. Every other failure
// carries no code and is reported to nobody: the wake fails and the next
// one tries again. The report is best effort. A door that cannot be
// reached leaves the seed ready, the wake still fails, and the next wake
// finds the same failure and reports it again.
func (b *ExecBackend) reportSeedFailure(ctx context.Context, rt registry.Route, src *seeds.RowSeed, err error) {
	var spe *SeedPlacementError
	if !b.fleetFileSeed(src) || !errors.As(err, &spe) || spe.code == "" {
		return
	}
	if b.OnSeedFailed == nil {
		log.Printf("activator: %s: seed %s failed for good (%s), and this box has no door to report it to", rt.Host, src.ID, spe.code)
		return
	}
	if rerr := b.OnSeedFailed(ctx, rt.Account, rt.App, rt.Host, src.ID, spe.code); rerr != nil {
		log.Printf("activator: %s: seed %s failed for good (%s); not reported yet: %v", rt.Host, src.ID, spe.code, rerr)
	}
}
