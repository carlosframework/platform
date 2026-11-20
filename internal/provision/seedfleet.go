package provision

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
)

// The fleet seeds door's vocabulary (fleet seeded create design §3.5,
// §3.6): the three operations a fleet box reports, the reason codes it
// sends with failed, and where a held copy is. A box sends codes, never
// text a member reads (plan decisions D4, D12).
const (
	FleetSeedPlaced     = "placed"
	FleetSeedFailed     = "failed"
	FleetSeedRolledBack = "rolledback"

	SeedCodeMismatch      = "mismatch"
	SeedCodeNotADatabase  = "not-a-database"
	SeedCodeCopyExists    = "copy-exists"
	SeedCodeCopyInStorage = "copy-in-storage"

	SeedHeldReplica = "replica"
	SeedHeldStaging = "staging"
	SeedHeldBoth    = "both"
)

// ErrFleetSeedNotAccepted is the console's door answering that its record
// says otherwise (HTTP 409): another seed id, or a state the transition
// does not start from. The report was heard and changed nothing. Asking
// again will not change it, and the next pass decides from the record.
var ErrFleetSeedNotAccepted = errors.New("the console's record says otherwise")

// FleetSeedHooks is what a customer-fleet box needs to finish a file seed
// (design §3.6). A fleet box cannot write records, so every transition it
// makes is reported to the console's door.
type FleetSeedHooks struct {
	// Report sends placed, failed or rolledback to the console door. code
	// is "" except with failed, and held is "" except with code
	// copy-in-storage (decision D12). nil is the door applying it, or
	// having applied it before. ErrFleetSeedNotAccepted is the door
	// refusing it against its record.
	Report func(ctx context.Context, acct, app, host, id, op, code, held string) error
	// ListPrefix lists every key under prefix in the fleet's own bucket,
	// exhaustively (release.Store.List, which paginates). An error is "not
	// proven", whatever keys came with it.
	ListPrefix func(ctx context.Context, prefix string) ([]string, error)
	// ReplicaPrefix is the box's replica key prefix (the activator's
	// cfg.Prefix).
	ReplicaPrefix string
}

// FleetSeedReplicaPrefix and FleetSeedStagingPrefix are the two prefixes a
// host can be restored from, each ending in a slash so a host whose name
// only begins with this one is not listed: the activator's
// HibernatePrefix(prefix, host) + "/" and MovesPrefix(host). They are
// spelled here because this package cannot import the activator;
// TestFleetRollbackPrefixesAreTheActivators pins them to it.
func FleetSeedReplicaPrefix(prefix, host string) string { return path.Join(prefix, host) + "/" }
func FleetSeedStagingPrefix(host string) string         { return "moves/" + host + "/" }

// fleetFileSeed reports a file seed on a customer-fleet box: the one case
// whose abort is finished by rollbackFleetFileSeed and nothing else.
func fleetFileSeed(cfg ReconcileConfig, rec Record) bool {
	_, onFleet := registry.FleetPlacement(cfg.Region)
	return onFleet && rec.Seed != nil && rec.Seed.Kind == seeds.KindFile
}

// seedMintRefusal is seedAction's layout question for a ready seed with no
// row: "" to mint, or why not. Every seed mints nested and never flat, on a
// customer fleet as anywhere (design §2 ruling 3, as changed after Task
// 10's review round 3: see rollbackFleetFileSeed's threat model). A layout
// that cannot be read mints nothing. A file seed on a customer-fleet box
// also needs the box to be able to report it: without the fleet hooks
// nothing could ever record it placed or roll it back.
func seedMintRefusal(rec Record, cfg ReconcileConfig, nested func() (bool, error)) string {
	ok, err := nested()
	if err != nil {
		return fmt.Sprintf("this box's layout could not be read (%v)", err)
	}
	if !ok {
		return "this box does not mint nested"
	}
	if fleetFileSeed(cfg, rec) && !fleetRollbackArmed(cfg.Seeds) {
		return "this fleet box cannot report a seed file's progress"
	}
	return ""
}

// fleetRollbackArmed reports the rollback's box hooks and all three fleet
// hooks.
func fleetRollbackArmed(h *SeedHooks) bool {
	return rollbackArmed(h) && h.Fleet != nil && h.Fleet.Report != nil && h.Fleet.ListPrefix != nil
}

// SeedLocalName selects, among the entries of a database's directory, what
// could stand in for a seed's database named base: the database, its WAL
// and SHM, its <db>.seed marker, litestream's metadata, and any fetch temp
// of this database (".seed-<base>-sd_….tmp…", any seed id). legacyTemps also
// selects the old-style ".seed-sd_*.tmp" names, which name no instance, so
// it is only for a nested directory, which holds one. It is the one list
// of those names: the activator's purge and the fleet rollback's proof
// both hand it to instancefs.PurgeProven.
func SeedLocalName(base string, legacyTemps bool) func(name string) bool {
	return func(n string) bool {
		switch n {
		case base, base + "-wal", base + "-shm", base + ".seed", base + "-litestream", ".activator-" + base + "-litestream":
			return true
		}
		// "-sd_" and not just "-": a seed id starts sd_, and no host name
		// holds an underscore, so in a flat directory this never selects
		// the temp of a host whose name begins "<base>-".
		if strings.HasPrefix(n, ".seed-"+base+"-sd_") && strings.Contains(n, ".tmp") {
			return true
		}
		return legacyTemps && strings.HasPrefix(n, ".seed-sd_") && strings.Contains(n, ".tmp")
	}
}

// fleetSeedPurge is the local half of the fleet rollback's proof. A seam
// for the tests.
var fleetSeedPurge = instancefs.PurgeProven

// fleetSeedPurgeProven purges one supported location of host's seed data
// and proves it empty, in one call that holds its directories throughout
// (instancefs.PurgeProven): nil only when the storage that was at the
// location holds none of the seed's names and the path still names it.
// nested is the nested location, which holds one instance.
func fleetSeedPurgeProven(dataDir, dbPath string, nested bool) error {
	rel, err := filepath.Rel(dataDir, filepath.Dir(dbPath))
	if err != nil {
		return err
	}
	return fleetSeedPurge(dataDir, rel, SeedLocalName(filepath.Base(dbPath), nested))
}

// rollbackFleetFileSeed is design §3.6 steps 1 to 4 for an aborted file seed
// on a customer-fleet box, and the only code that may report rolledback. It
// runs on a pass that found no row for the host (retireAbortedSeedRow
// removes one first).
//
// The invariant: the hostname is released only when this box has proved
// that nothing of the seed is left. It reports rolledback only after, under
// one fence, with the host still rowless:
//
//   - both supported local locations, nested and flat, were purged and
//     proved empty (fleetSeedPurgeProven). Each is one call that opens the
//     data directory and the location once, with no symlink followed, and
//     holds both: it lists, removes and checks through those descriptors
//     and then confirms the path still names the same directory. So the
//     proof covers the storage that held the seed, and a component swapped
//     for a link, or renamed aside with an empty directory put in its
//     place, is "not proven", never "empty" (review rounds 1 and 2). No
//     path is reopened, and the path-based RemoveLocal hook is not used
//     here. Both locations, whatever the layout reader
//     says now: the layout intent can change between retirement and
//     rollback, and layout migration moves only rows that still exist, so
//     the current layout is no evidence of where the seed's data is (plan
//     R2-1, decision D5). Unlike the region rule, the purge does not ask
//     the marker;
//   - an exhaustive listing found no object under the host's replica prefix
//     or its staging prefix. Never lease.HasReplica: that answers only for
//     a head or root-layout files, and misses a generation left behind
//     once its head is gone (R3-1).
//
// The threat model, and the limit Paul accepted on 2026-11-20 after Task
// 10's review round 4.
//
// What separates a seed's data from the rest of the box is not a uid. Every
// instance on a box runs as the same user, nested ones too
// (carlos-instance@.service, User=carlos). A nested instance is kept to its
// own directory by its unit's mount namespace, and this rollback's fence is
// for one host: it stops this host and nothing else. So during the cleanup
// other processes of that uid may be running on the box and able to reach
// the seed's storage:
//
//   - a flat app that is still awake on a box that is partly migrated
//     (internal/layout/pass.go defers moving an awake host), which runs in
//     no such namespace;
//   - the layout pass itself, which with a flat intent moves a host's
//     files, an interrupted placement's database included, back into the
//     shared flat directory (internal/layout/plan.go).
//
// Nested-only placement (seedMintRefusal, the activator's seededRestore)
// and the descriptor-holding purge (instancefs.PurgeProven) narrow this.
// They do not close it. The accepted limit:
//
//   - The cleanup proof trusts every process on the fleet's own boxes not
//     to move seed data aside while the cleanup runs.
//   - On a customer fleet all such processes are the fleet owner's own:
//     their apps, on their boxes. Root and the box agent are trusted, and
//     are the ones making the proof.
//   - If one does move the data aside, the hostname can be freed while the
//     abandoned bytes stay orphaned on that box. They are never restored: a
//     later placement purges only its own names and reads only its own
//     snapshot, and a replica is restored only with the marker that names
//     the seed. They are never visible to another account: they are on the
//     owner's box, under the owner's own data directory.
//
// So the flat location is still purged and proved here, and PurgeProven
// still holds its descriptors and checks identity. Both are defence in
// depth and guard a box whose layout changed; the invariant is as strong as
// the trust above, and no stronger.
//
// Anything else is "not proven": a hook missing, a fence that does not
// proceed, a row that appeared, a purge or a stat that fails, a listing
// error. It logs and returns, the record stays aborted and holds the
// hostname, and the next pass asks again. Objects found are reported as
// failed with copy-in-storage and where they are (decisions D6, D12), which
// keeps the seed aborted and tells the member why. It writes no record and
// deletes no snapshot: both are the console's, after the door.
func rollbackFleetFileSeed(ctx context.Context, reg *registry.Registry, cfg ReconcileConfig, rec Record) {
	host, id := rec.Host, rec.Seed.ID
	held := func(format string, a ...any) {
		log.Printf("provision: %s: aborted seed %s keeps its hostname: %s", host, id, fmt.Sprintf(format, a...))
	}
	h := cfg.Seeds
	switch {
	case !fleetFileSeed(cfg, rec) || rec.Seed.State != seeds.StateAborted:
		held("it is not an aborted seed file on a fleet box")
		return
	case !cfg.ownsRecord(rec):
		held("its record is another box's")
		return
	case !fleetRollbackArmed(h):
		held("this box cannot fence, list its bucket or reach the console's door")
		return
	}
	// The host names both local paths and both prefixes.
	if err := seeds.Check(host, id); err != nil {
		held("its host or seed id is not one: %v", err)
		return
	}
	gen, err := h.NextFenceGen()
	if err == nil && gen == 0 {
		err = errors.New("the generation source answered 0")
	}
	if err != nil {
		held("no fence generation: %v", err)
		return
	}
	proceed, err := h.FenceForRollback(ctx, host, gen)
	defer h.LiftFence(host, gen) // a hook that failed may have fenced first
	if err != nil || !proceed {
		held("the host is not fenced and stopped yet (%v)", err)
		return
	}
	// Everything below runs under the fence.
	row, err := reg.Get(host)
	if err != nil {
		held("the route could not be read: %v", err)
		return
	}
	if row != nil {
		held("a route appeared at the host, so nothing local is removed")
		return
	}
	for _, loc := range []struct {
		db     string
		nested bool
	}{{NestedDBPath(cfg.DataDir, host), true}, {DefaultDBPath(cfg.DataDir, host), false}} {
		if err := fleetSeedPurgeProven(cfg.DataDir, loc.db, loc.nested); err != nil {
			held("its local data at %s is not proven gone: %v", loc.db, err)
			return
		}
	}
	replica, err := h.Fleet.ListPrefix(ctx, FleetSeedReplicaPrefix(h.Fleet.ReplicaPrefix, host))
	if err != nil {
		held("its replica prefix could not be listed: %v", err)
		return
	}
	staged, err := h.Fleet.ListPrefix(ctx, FleetSeedStagingPrefix(host))
	if err != nil {
		held("its staging prefix could not be listed: %v", err)
		return
	}
	if len(replica) != 0 || len(staged) != 0 {
		where := SeedHeldBoth
		switch {
		case len(staged) == 0:
			where = SeedHeldReplica
		case len(replica) == 0:
			where = SeedHeldStaging
		}
		held("a copy of its data is still in the fleet's storage (%d object(s) under %s, %d under %s)",
			len(replica), FleetSeedReplicaPrefix(h.Fleet.ReplicaPrefix, host), len(staged), FleetSeedStagingPrefix(host))
		if err := h.Fleet.Report(ctx, rec.Account, rec.App, host, id, FleetSeedFailed, SeedCodeCopyInStorage, where); errors.Is(err, ErrFleetSeedNotAccepted) {
			log.Printf("provision: %s: aborted seed %s: the copy in storage was reported and not accepted: %v", host, id, err)
		} else if err != nil {
			log.Printf("provision: %s: aborted seed %s: the copy in storage was not reported: %v", host, id, err)
		}
		return
	}
	if err := h.Fleet.Report(ctx, rec.Account, rec.App, host, id, FleetSeedRolledBack, "", ""); errors.Is(err, ErrFleetSeedNotAccepted) {
		held("nothing of it is left, but the console did not accept the rollback: %v", err)
		return
	} else if err != nil {
		held("nothing of it is left, but the console did not hear so: %v", err)
		return
	}
	log.Printf("provision: %s: aborted seed %s: nothing of it is left on this box or in the fleet's storage; reported rolled back", host, id)
}
