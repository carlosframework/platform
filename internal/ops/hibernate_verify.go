package ops

// The hibernation half of the restore drill.
//
// FleetDBs deliberately EXCLUDES hibernating exec routes from
// /etc/litestream.yml — the activator's embedded litestream owns their
// replication under the lease, and a second replicator on the same WAL would
// corrupt the replica (Eleven's lesson). The unintended consequence was that
// the fleet's LARGEST set of app databases was the one set nobody ever
// restore-drilled: their replicas live in the instances bucket under
// <CARLOS_HIBERNATE_PREFIX>/<host>/, and the first thing to find out whether
// one restores clean was a real user's wake.
//
// This pass closes that. It is a READER: it restores each replica into a
// throwaway file and integrity-checks it (see lease.VerifyReplica for why
// that needs no lease and cannot shadow the true holder's state), so it can
// run against instances that are asleep, awake and actively replicating, or
// anywhere in between.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// HibernatingHosts lists the routes whose replication the activator owns —
// exactly the set FleetDBs filters out, derived with the SAME conditions so
// the two cannot drift into a gap that belongs to neither pass.
func HibernatingHosts(reg *registry.Registry) ([]string, error) {
	routes, err := reg.List()
	if err != nil {
		return nil, err
	}
	var hosts []string
	for _, r := range routes {
		// BackingUnit tenants are the box-wide replicator's job (their wake is
		// systemctl and the activator never replicates them) — FleetDBs adds
		// them, so this pass must not claim them.
		if r.Backing == registry.BackingUnit {
			continue
		}
		if r.Hibernate && r.DBPath != "" {
			hosts = append(hosts, r.Host)
		}
	}
	sort.Strings(hosts)
	return hosts, nil
}

// verifyOne is the seam the tests drive; production points it at S3.
var verifyOne = lease.VerifyReplica

// VerifyHibernating restore-drills up to max of the given hosts and returns a
// verdict per host it VISITED. Hosts beyond the cap are simply absent from
// the result — Merge keeps their previous verdict and its old timestamp
// rather than inventing coverage for them.
//
// Order is the caller's: pass hosts oldest-verified-first so a fleet larger
// than the cap is still covered completely, just over several days.
//
// The cap is not squeamishness — it is the same request-cost discipline that
// set LeaseTTL. Each verification is a full restore: in-region S3→EC2
// transfer is free, but the GETs and the restore CPU are not, and an
// unbounded nightly drill over a growing fleet is a bill that grows with it.
func VerifyHibernating(ctx context.Context, cfg *activator.Config, hosts []string, max int, now time.Time, tmpDir string) map[string]dbverify.Verdict {
	out := map[string]dbverify.Verdict{}
	for i, host := range hosts {
		if max > 0 && i >= max {
			break
		}
		prefix := activator.HibernatePrefix(cfg.Prefix, host)
		err := verifyOne(ctx, cfg.Bucket, prefix, cfg.Region, tmpDir)
		switch {
		case err == nil:
			out[host] = dbverify.Verdict{OK: true, VerifiedAt: now.UTC()}
			fmt.Printf("ok         %s\n", host)
		case errors.Is(err, lease.ErrNoReplica):
			// Never replicated: a registered instance that has not woken yet.
			// Not a failure — but not a pass either, because nothing was
			// proven about anything.
			out[host] = dbverify.Verdict{Unverified: true, VerifiedAt: now.UTC(), Detail: "no replica yet"}
			fmt.Printf("unverified %s: no replica yet (never woken)\n", host)
		case ctx.Err() != nil:
			// The run is being torn down; what we could not reach is
			// unverified, never failed.
			out[host] = dbverify.Verdict{Unverified: true, VerifiedAt: now.UTC(), Detail: err.Error()}
			fmt.Printf("unverified %s: %v\n", host, err)
		default:
			out[host] = dbverify.Verdict{VerifiedAt: now.UTC(), Detail: err.Error()}
			fmt.Printf("FAIL       %s: %v\n", host, err)
		}
	}
	if max > 0 && len(hosts) > max {
		// A silent cap reads as full coverage — say what was left.
		fmt.Printf("hibernate-verify: %d of %d hosts this run (-max %d); the rest keep their previous verdict\n",
			max, len(hosts), max)
	}
	return out
}

// OldestFirst orders hosts by how long ago they were last verified, most
// stale first, so a capped run works through the fleet instead of drilling
// the same alphabetical prefix every night. Hosts with no verdict at all sort
// first — never verified is staler than any timestamp.
func OldestFirst(hosts []string, prior *dbverify.Record) []string {
	stamp := map[string]time.Time{}
	if prior != nil {
		for h, v := range prior.Hosts {
			stamp[h] = v.VerifiedAt
		}
	}
	ordered := append([]string(nil), hosts...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, aok := stamp[ordered[i]]
		b, bok := stamp[ordered[j]]
		if aok != bok {
			return !aok // never-verified first
		}
		if a.Equal(b) {
			return ordered[i] < ordered[j] // stable, and deterministic in tests
		}
		return a.Before(b)
	})
	return ordered
}
