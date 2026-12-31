package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

// The writer rule (fleet public routes spec §4.2, R3-1): only PutForward,
// DeleteForward, SetFleetBoxIf, SetDNSStatus and SetCertExpiresAt write a
// forward row. Every other routes writer refuses a forward input before any
// side effect, checks a forward host first inside its transaction, and runs
// every routes statement under kind <> 'forward'. These tests run each writer
// of the inventory (TestRouteWriterInventoryIsComplete keeps the list whole)
// twice: once on a fixture it changes, which proves the fixture is live, and
// once on the same fixture with the host turned into a forward row, where
// nothing in the database may change.

// dumpDB is the whole database: every table named in sqlite_master, each row
// rendered as its column values joined, sorted. An empty table is present
// with no rows, so a table created by a refused write shows as a difference.
func dumpDB(t *testing.T, r *Registry) map[string][]string {
	t.Helper()
	rows, err := r.sql.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, table := range tables {
		rs, err := r.sql.Query(`SELECT * FROM "` + table + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rs.Columns()
		if err != nil {
			t.Fatal(err)
		}
		lines := []string{}
		for rs.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rs.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			parts := make([]string, len(vals))
			for i, v := range vals {
				if b, ok := v.([]byte); ok {
					v = string(b)
				}
				parts[i] = fmt.Sprint(v)
			}
			lines = append(lines, strings.Join(parts, "\x1f"))
		}
		rs.Close()
		if err := rs.Err(); err != nil {
			t.Fatal(err)
		}
		sort.Strings(lines)
		out[table] = lines
	}
	return out
}

// withoutHost is d with host's routes row left out: the carry entries'
// source row, which the forward arm legitimately changes.
func withoutHost(d map[string][]string, host string) map[string][]string {
	if host == "" {
		return d
	}
	out := map[string][]string{}
	for table, lines := range d {
		kept := []string{}
		for _, l := range lines {
			if (table == "routes" || table == "ha_duties") && strings.HasPrefix(l, host+"\x1f") {
				continue
			}
			kept = append(kept, l)
		}
		out[table] = kept
	}
	return out
}

// dumpDiff names the tables whose rows differ between a and b.
func dumpDiff(a, b map[string][]string) string {
	var out []string
	seen := map[string]bool{}
	for table := range a {
		seen[table] = true
	}
	for table := range b {
		seen[table] = true
	}
	for table := range seen {
		la, oka := a[table]
		lb, okb := b[table]
		if oka != okb || !reflect.DeepEqual(la, lb) {
			out = append(out, fmt.Sprintf("%s (present %v/%v):\n   before %q\n   after  %q", table, oka, okb, la, lb))
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n  ")
}

const (
	fwHost   = "shop.example.com"
	fwAlias  = "shop.bah.apps.example.com"
	fwSock   = "/run/carlos/" + fwHost + ".sock"
	fwNested = "/run/carlos/instances/" + fwHost + "/app.sock"
	fwDB     = "/data/" + fwHost + ".db"
	fwNestDB = "/data/instances/" + fwHost + "/" + fwHost + ".db"
)

var (
	fwOwner     = ClaimOwnership{"inc", 7, "installation-7", "route-7"}
	fwNextOwner = ClaimOwnership{"inc", 8, "installation-8", "route-8"}
)

// fwRow is an ordinary instance row of app shop, account bah (domains.Sqid(7)).
func fwRow() Route {
	return Route{Host: fwHost, Kind: "instance", App: "shop", Account: "bah", Socket: fwSock, DBPath: fwDB,
		Channel: "stable", Status: "ready", CreatedAt: 1700000000}
}

// writerCall runs the writer. changed is the writer's own answer where it
// has one (a bool result), and false where it has none.
type writerCall func(forward bool) (changed bool, err error)

type writerCase struct {
	name string
	// encloses names the functions holding the routes statements this
	// writer reaches (TestRouteWriterInventoryIsComplete).
	encloses []string
	// setup builds the state the writer needs to act at all, and returns
	// the host to turn forward and the call.
	setup func(t *testing.T, r *Registry) (string, writerCall)
	// forward turns the fixture's host into a forward row; nil flips the
	// stored row's kind and leaves every other column as the fixture set it.
	forward func(t *testing.T, r *Registry, host string)
	// refuses: on a forward host the writer answers ErrForwardRow. Otherwise
	// it answers no error and reports no change.
	refuses bool
	// A conditional writer can report a stale identity without changing a row.
	forwardError error
	// moves is a host whose row the forward arm may change (the carry
	// entries' non-forward source); every other row must stay.
	moves string
	// check is the positive arm's extra assertion.
	check func(t *testing.T, r *Registry)
}

func flipForward(t *testing.T, r *Registry, host string) {
	t.Helper()
	res, err := r.sql.Exec(`UPDATE routes SET kind = 'forward' WHERE host = ?`, host)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("turning %s forward changed %d rows", host, n)
	}
}

// plainRow is the fixture of most writers: one ordinary row.
func plainRow(t *testing.T, r *Registry, edit func(*Route)) string {
	t.Helper()
	rt := fwRow()
	if edit != nil {
		edit(&rt)
	}
	mustUpsert(t, r, rt)
	return rt.Host
}

func heldRow(t *testing.T, r *Registry) string {
	t.Helper()
	host := plainRow(t, r, nil)
	if err := r.SetHold(host, "moving", "op-1"); err != nil {
		t.Fatal(err)
	}
	return host
}

// errCase is a writer with no bool answer, on one ordinary row.
func errCase(name string, refuses bool, edit func(*Route), f func(r *Registry, host string) error) writerCase {
	return writerCase{name: name, encloses: []string{name}, refuses: refuses,
		setup: func(t *testing.T, r *Registry) (string, writerCall) {
			host := plainRow(t, r, edit)
			return host, func(bool) (bool, error) { return false, f(r, host) }
		}}
}

// boolCase is a writer answering whether it changed a row; on a forward host
// it answers false with no error.
// withEncloses is c naming the writer functions it reaches.
func withEncloses(c writerCase, fns ...string) writerCase {
	c.encloses = fns
	return c
}

func boolCase(name string, held bool, f func(r *Registry, host string) (bool, error)) writerCase {
	return writerCase{name: name, encloses: []string{name},
		setup: func(t *testing.T, r *Registry) (string, writerCall) {
			host := ""
			if held {
				host = heldRow(t, r)
			} else {
				host = plainRow(t, r, nil)
			}
			return host, func(bool) (bool, error) { return f(r, host) }
		}}
}

// importFixture is legacyRow swapped for the import's row; closed adds the
// rollback's step 1.
func importFixture(t *testing.T, r *Registry, closed bool) {
	t.Helper()
	mustUpsert(t, r, legacyRow())
	stored := mustRoute(t, r, importHost)
	j := ImportJournal{Host: importHost, SeedID: importSeedID, RecordKey: importRecordKey, Original: stored, At: 1}
	if err := r.SwapForImport(j, swapRow()); err != nil {
		t.Fatal(err)
	}
	if closed {
		if err := r.CloseImportGate(importHost, importSeedID, 1); err != nil {
			t.Fatal(err)
		}
	}
}

// aliasFixture is a source row on the flat socket and its platform alias
// naming the same socket, one tenant.
func aliasFixture(t *testing.T, r *Registry) {
	t.Helper()
	mustUpsert(t, r, fwRow(), Route{Host: fwAlias, Kind: "instance", App: "shop", Account: "bah", Platform: true, Socket: fwSock})
}

func aliasMoved(t *testing.T, r *Registry) {
	t.Helper()
	if got := socketOf(t, r, fwAlias); got != fwNested {
		t.Fatalf("the alias names %q, want it carried to %q", got, fwNested)
	}
}

// claimedRow is fwRow owned by the claim fwOwner.
func claimedRow(t *testing.T, r *Registry) Route {
	t.Helper()
	rt := fwRow()
	rt.ClaimOwnership = fwOwner
	mustUpsert(t, r, rt)
	return mustRoute(t, r, rt.Host)
}

// repointFixture is a nested source and its alias left on the flat sibling
// (the shape the repair fixes). The source goes in first: its own Upsert
// would carry an alias already there.
func repointFixture(t *testing.T, r *Registry) {
	t.Helper()
	plainRow(t, r, func(rt *Route) { rt.Socket = fwNested })
	mustUpsert(t, r, Route{Host: fwAlias, Kind: "instance", App: "shop", Account: "bah", Platform: true, Socket: fwSock})
}

func replicaWriterCase(name string) writerCase {
	encloses := name
	if name == "SetReplicaAssignment" || name == "SeedReplicaAssignment" {
		encloses = "setReplicaAssignment"
	}
	return writerCase{name: name, encloses: []string{encloses}, refuses: name == "SetReplicaAssignment" || name == "SeedReplicaAssignment" || name == "ClearReplicaAssignment",
		setup: func(t *testing.T, r *Registry) (string, writerCall) {
			host := plainRow(t, r, func(rt *Route) {
				rt.Region = "fleet/home"
				rt.Provisioned = true
				if name != "SeedReplicaAssignment" {
					rt.Stateless = true
					rt.FleetBoxes = `["a"]`
					rt.Copies = 1
					rt.ReplicaRevision = 1
					rt.ReplicaIncarnation = "life"
					rt.Incarnation = 1
				}
			})
			observed := mustRoute(t, r, host)
			next := observed
			next.Incarnation = 2
			next.ReplicaIncarnation = "next-life"
			assignment := replicas.Assignment{Revision: 2, Desired: 2, Boxes: []string{"a", "b"}}
			return host, func(bool) (bool, error) {
				switch name {
				case "SetReplicaAssignment":
					return false, r.SetReplicaAssignment(host, "life", assignment, true)
				case "SeedReplicaAssignment":
					return false, r.SeedReplicaAssignment(observed, "life", assignment)
				case "ClearReplicaAssignment":
					return false, r.ClearReplicaAssignment(observed, "a")
				case "DeleteReplicaAssignment":
					return r.DeleteReplicaAssignment(observed)
				default:
					return r.ReplaceReplicaAssignment(observed, next)
				}
			}
		}}
}

func routeWriterCases() []writerCase {
	ctx := context.Background()
	cases := []writerCase{
		{name: "DeleteWithdrawnRoute", encloses: []string{"DeleteWithdrawnRoute"},
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				rt := Route{Host: "withdraw.example.com", Account: "bbw", App: "shop", Kind: "instance", Status: "ready", Provisioned: true, Hibernate: true, Pool: "old", Region: "ie", Incarnation: 1}
				mustUpsert(t, r, rt)
				expected := mustRoute(t, r, rt.Host)
				return rt.Host, func(bool) (bool, error) { return r.DeleteWithdrawnRoute(ctx, expected) }
			}},
		demoClaimSeedWriterCase("CompareSeedGate"),
		demoClaimSeedWriterCase("DeleteSeedRoute"),
		replicaWriterCase("SetReplicaAssignment"),
		replicaWriterCase("SeedReplicaAssignment"),
		replicaWriterCase("DeleteReplicaAssignment"),
		replicaWriterCase("ClearReplicaAssignment"),
		replicaWriterCase("ReplaceReplicaAssignment"),
		{name: "ReplaceHAWake", encloses: []string{"replaceHAWake"}, refuses: true, setup: func(t *testing.T, r *Registry) (string, writerCall) {
			host := plainRow(t, r, nil)
			return host, func(bool) (bool, error) {
				return false, r.ReplaceHAWake(context.Background(), host, HAWakeImport{NextDue: 123})
			}
		}},
		{name: "Upsert", encloses: []string{"upsertRoute"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, nil)
				return host, func(bool) (bool, error) {
					rt := fwRow()
					rt.Channel = "beta"
					return false, r.Upsert(rt)
				}
			}},
		{name: "UpsertUnlessRootfs", encloses: []string{"upsertRoute"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, nil)
				return host, func(bool) (bool, error) {
					rt := fwRow()
					rt.Channel = "beta"
					return false, r.UpsertUnlessRootfs(rt)
				}
			}},
		// The one row a mint replaces is the platform's own canary.
		{name: "AddPlatformRoute over its own canary", encloses: []string{"upsertRoute"},
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				own := func(rt *Route) { rt.Platform, rt.Canary = true, true }
				host := plainRow(t, r, own)
				src := plainRow(t, r, func(rt *Route) { rt.Host = "source." + rt.Host })
				return host, func(bool) (bool, error) {
					rt := fwRow()
					own(&rt)
					rt.Channel = "beta"
					return r.AddPlatformRoute(rt, mustRoute(t, r, src))
				}
			}},
		// Upsert moves the source's socket and carries the tenant's alias
		// (carryAliasesTx, registry.go's upsert). The forward row is the alias.
		{name: "Upsert carrying an alias", encloses: []string{"carryAliasesTx"}, moves: fwHost, check: aliasMoved,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				aliasFixture(t, r)
				return fwAlias, func(bool) (bool, error) {
					rt := fwRow()
					rt.Socket = fwNested
					return false, r.Upsert(rt)
				}
			}},
		// SetInstancePaths nests the source and carries the alias with it.
		{name: "SetInstancePaths carrying an alias", encloses: []string{"carryAliasesTx"}, moves: fwHost, check: aliasMoved,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				aliasFixture(t, r)
				return fwAlias, func(bool) (bool, error) {
					return false, r.SetInstancePaths(fwHost, fwDB, fwSock, fwNestDB, fwNested)
				}
			}},
		errCase("Delete", true, nil, func(r *Registry, h string) error { return r.Delete(h) }),
		boolCase("InstallLifetimeIf", false, func(r *Registry, h string) (bool, error) {
			return r.InstallLifetimeIf(h, Pair{}, Pair{Incarnation: 1, ServingSeq: 1})
		}),
		errCase("SetHold", true, nil, func(r *Registry, h string) error { return r.SetHold(h, "moving", "op-1") }),
		boolCase("SetHoldIf", false, func(r *Registry, h string) (bool, error) { return r.SetHoldIf(h, "moving", "op-1", "") }),
		boolCase("SetHoldIfSeq", false, func(r *Registry, h string) (bool, error) {
			return r.SetHoldIfSeq(h, "moving", "op-1", "", Pair{Incarnation: 1, ServingSeq: 1})
		}),
		boolCase("HandHold", true, func(r *Registry, h string) (bool, error) { return r.HandHold(h, "moving", "op-2", "op-1") }),
		boolCase("ReleaseHold", true, func(r *Registry, h string) (bool, error) { return r.ReleaseHold(h, "op-1") }),
		boolCase("ReleaseHoldSeq", true, func(r *Registry, h string) (bool, error) {
			return r.ReleaseHoldSeq(h, "op-1", Pair{Incarnation: 1, ServingSeq: 1})
		}),
		boolCase("DeleteIfHold", true, func(r *Registry, h string) (bool, error) { return r.DeleteIfHold(h, "op-1") }),
		{name: "DeleteIfHoldWithTimers", encloses: []string{"DeleteIfHoldWithTimers"},
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := heldRow(t, r)
				if err := r.UpsertTimer(Timer{Host: host, Name: "nightly", Kind: "cron", Spec: "0 3 * * *"}); err != nil {
					t.Fatal(err)
				}
				return host, func(bool) (bool, error) { return r.DeleteIfHoldWithTimers(host, "op-1") }
			}},
		{name: "ClearNextDueIf", encloses: []string{"ClearNextDueIf"},
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, func(rt *Route) { rt.NextDue = 99 })
				return host, func(bool) (bool, error) { return false, r.ClearNextDueIf(host, 99) }
			}},
		errCase("SetSeedSource", true, nil, func(r *Registry, h string) error { return r.SetSeedSource(h, `{"id":"sd_x"}`) }),
		errCase("SetChannel", true, nil, func(r *Registry, h string) error { return r.SetChannel(h, "beta") }),
		errCase("SetStatus", true, nil, func(r *Registry, h string) error { return r.SetStatus(h, "failed") }),
		errCase("SetCaps", true, nil, func(r *Registry, h string) error { return r.SetCaps(h, "", "smtp") }),
		errCase("SetDBPath", true, nil, func(r *Registry, h string) error { return r.SetDBPath(h, fwDB, fwNestDB) }),
		errCase("SetInstancePaths", true, nil, func(r *Registry, h string) error {
			return r.SetInstancePaths(h, fwDB, fwSock, fwNestDB, fwNested)
		}),
		errCase("SetBacking", true, nil, func(r *Registry, h string) error { return r.SetBacking(h, BackingUnit) }),
		errCase("SetUnit", true, nil, func(r *Registry, h string) error { return r.SetUnit(h, "shop.service") }),
		errCase("SetReplication", true, nil, func(r *Registry, h string) error { return r.SetReplication(h, ReplicationDaily) }),
		errCase("SetUpstreams", true, nil, func(r *Registry, h string) error { return r.SetUpstreams(h, "127.0.0.1:9000", "", "") }),
		errCase("SetSteering", true, nil, func(r *Registry, h string) error { return r.SetSteering(h, "latency") }),
		errCase("SetAssets", true, nil, func(r *Registry, h string) error { return r.SetAssets(h, true, "g1") }),
		errCase("SetPages", true, nil, func(r *Registry, h string) error { return r.SetPages(h, true) }),
		errCase("SetImageKeys", true, nil, func(r *Registry, h string) error { return r.SetImageKeys(h, `[{"kid":"abcdefgh","sealed":"x"}]`) }),
		errCase("SetUpdateSettings", true, nil, func(r *Registry, h string) error { return r.SetUpdateSettings(h, `{"x":1}`) }),
		errCase("SetPolicy", true, nil, func(r *Registry, h string) error {
			return r.SetPolicy(h, "api.example.com", "small", "", "2026-12-01T00:00:00Z")
		}),
		withEncloses(errCase("SetPolicy (name tokens)", true, nil, func(r *Registry, h string) error {
			return r.SetPolicy(h, "10.0.5.20 cache.example.com=", "small", "", "2026-12-01T00:00:00Z")
		}), "SetPolicy", "setPolicyMergingNames"),
		boolCase("SetEgressAllowIf", false, func(r *Registry, h string) (bool, error) {
			return r.SetEgressAllowIf(context.Background(), h, "", "cache.example.com=10.0.3.17")
		}),
		errCase("SetBuildState", true, nil, func(r *Registry, h string) error { return r.SetBuildState(h, `{"state":"built"}`) }),
		errCase("SetReplicas", true, nil, func(r *Registry, h string) error { return r.SetReplicas(h, "away") }),
		errCase("SetReplica", true, nil, func(r *Registry, h string) error { return r.SetReplica(h, true) }),
		errCase("SetHA", true, nil, func(r *Registry, h string) error { return r.SetHA(h) }),
		errCase("SetFleetAssignment", true, nil, func(r *Registry, h string) error {
			return r.SetFleetAssignment(h, "2026-10-30T09:00:00Z", true)
		}),
		errCase("SetGate", true, nil, func(r *Registry, h string) error { return r.SetGate(h, "hash", "") }),
		errCase("SetRateLimit", true, nil, func(r *Registry, h string) error { return r.SetRateLimit(h, `{"rps":5}`) }),
		errCase("SetChannels", true, nil, func(r *Registry, h string) error { return r.SetChannels([]string{h}, "beta") }),
		errCase("SetEnvironment", true, nil, func(r *Registry, h string) error { return r.SetEnvironment(h, "staging") }),
		errCase("SetTunnel", true, nil, func(r *Registry, h string) error { return r.SetTunnel(h, "t1") }),
		errCase("SetPlacement", true, nil, func(r *Registry, h string) error { return r.SetPlacement(h, PlacementTarget("home")) }),
		errCase("SetEnvironments", true, nil, func(r *Registry, h string) error { return r.SetEnvironments([]string{h}, "staging") }),
		errCase("SetChannelsAndEnvironments", true, nil, func(r *Registry, h string) error {
			return r.SetChannelsAndEnvironments([]string{h}, "beta", "staging")
		}),
		errCase("SetVersions", false, nil, func(r *Registry, h string) error { return r.SetVersions(h, "v2", "v1") }),
		errCase("SetGoodBuild", true, nil, func(r *Registry, h string) error {
			return r.SetGoodBuild(h, GoodBuild{}, GoodBuild{Version: "v1", Digest: "aa", Demand: "swap"})
		}),
		{name: "SeedStateless", encloses: []string{"SeedStateless"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, func(rt *Route) {
					rt.Version = ""
					rt.ServingVersion = ""
					rt.Backing = ""
					rt.Tunnel = ""
					rt.Socket = "/run/shop.sock"
				})
				observed := mustRoute(t, r, host)
				return host, func(bool) (bool, error) { return false, r.SeedStateless(observed, true) }
			}},
		errCase("SetServingMode", false, nil, func(r *Registry, h string) error { return r.SetServingMode(h, "v1", true) }),
		errCase("SetServingVersion", false, nil, func(r *Registry, h string) error { return r.SetServingVersion(h, "v1") }),
		errCase("SetHibernate", true, nil, func(r *Registry, h string) error { return r.SetHibernate(h, true) }),
		{name: "SetHibernate off", encloses: []string{"SetHibernate"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, func(rt *Route) { rt.Hibernate, rt.Replication = true, ReplicationDaily })
				return host, func(bool) (bool, error) { return false, r.SetHibernate(host, false) }
			}},
		errCase("SetNextDue", false, nil, func(r *Registry, h string) error { return r.SetNextDue(h, 42) }),
		errCase("SetSeed", true, nil, func(r *Registry, h string) error { return r.SetSeed(h, "seed.sql") }),
		errCase("SetArgs", false, nil, func(r *Registry, h string) error { return r.SetArgs(h, "--fast") }),
		errCase("SetWorkerLimits", false, nil, func(r *Registry, h string) error { return r.SetWorkerLimits(h, 60, 600) }),
		errCase("SetProvisioned", true, nil, func(r *Registry, h string) error { return r.SetProvisioned(h, true) }),
		errCase("SetStatusNamed", true, nil, func(r *Registry, h string) error { return r.SetStatusNamed(h, true) }),

		// routecas.go: the listed row is read when the pass runs, so on a
		// forward host the input itself is a forward row.
		{name: "DeleteIfUnchanged", encloses: []string{"DeleteIfUnchanged"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, nil)
				return host, func(bool) (bool, error) {
					return r.DeleteIfUnchanged(mustRoute(t, r, host))
				}
			}},
		{name: "AddPlatformRoute", encloses: []string{"upsertRoute"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, nil)
				return host, func(bool) (bool, error) {
					src := mustRoute(t, r, host)
					return r.AddPlatformRoute(Route{Host: "apex." + host, Kind: "instance", App: src.App, Account: src.Account, Platform: true}, src)
				}
			}},
		{name: "SetAccountIfUnchanged", encloses: []string{"SetAccountIfUnchanged"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, nil)
				return host, func(bool) (bool, error) {
					return r.SetAccountIfUnchanged(ctx, mustRoute(t, r, host), "baj")
				}
			}},

		// claimhold.go
		{name: "SetClaimHold", encloses: []string{"SetClaimHold"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				rt := claimedRow(t, r)
				return rt.Host, func(bool) (bool, error) { return false, r.SetClaimHold(ctx, rt.Host, fwOwner, "", "op-1") }
			}},

		// claimrows.go. The observed row is read before the host turns
		// forward, so the refusal is the transaction's own check.
		{name: "AdoptClaimRoute", encloses: []string{"AdoptClaimRoute"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				host := plainRow(t, r, nil)
				observed := mustRoute(t, r, host)
				return host, func(bool) (bool, error) { return false, r.AdoptClaimRoute(ctx, observed, fwOwner) }
			}},
		{name: "RetireClaimRows", encloses: []string{"RetireClaimRows"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				rt := claimedRow(t, r)
				targets := []ClaimRow{{Kind: "route", Host: rt.Host, Ownership: fwOwner}}
				return rt.Host, func(forward bool) (bool, error) {
					return false, r.RetireClaimRows(ctx, "ret", targets, func([]ClaimRowArchive) error {
						if forward {
							t.Errorf("RetireClaimRows called archive for a forward row")
						}
						return nil
					})
				}
			}},

		// coldhandover.go: the retired route goes back at a host that a
		// forward row now holds.
		{name: "RestoreClaimRows", encloses: []string{"RestoreClaimRows"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				rt := claimedRow(t, r)
				old, next := ColdRows{Route: rt}, ColdRows{Route: rt}
				next.Route.ClaimOwnership = fwNextOwner
				targets := []ClaimRow{{Kind: "route", Host: rt.Host, Ownership: fwOwner}}
				if err := r.RetireClaimRows(ctx, "ret", targets, func([]ClaimRowArchive) error { return nil }); err != nil {
					t.Fatal(err)
				}
				return rt.Host, func(bool) (bool, error) { return false, r.RestoreClaimRows(ctx, "h1", "ret", old, next) }
			},
			forward: func(t *testing.T, r *Registry, host string) {
				if err := r.PutForward(validForward(host, "home")); err != nil {
					t.Fatal(err)
				}
			}},

		// recoveryhandover.go
		{name: "RebindClaimRows", encloses: []string{"RebindClaimRows"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				rt := claimedRow(t, r)
				old, next := ColdRows{Route: rt}, ColdRows{Route: rt}
				next.Route.ClaimOwnership = fwNextOwner
				return rt.Host, func(bool) (bool, error) { return false, r.RebindClaimRows(ctx, old, next) }
			}},

		// importjournal.go
		{name: "SwapForImport", encloses: []string{"SwapForImport", "insertRouteTx"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				mustUpsert(t, r, legacyRow())
				stored := mustRoute(t, r, importHost)
				j := ImportJournal{Host: importHost, SeedID: importSeedID, RecordKey: importRecordKey, Original: stored, At: 1}
				return importHost, func(bool) (bool, error) { return false, r.SwapForImport(j, swapRow()) }
			}},
		{name: "CloseImportGate", encloses: []string{"CloseImportGate"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				importFixture(t, r, false)
				return importHost, func(bool) (bool, error) { return false, r.CloseImportGate(importHost, importSeedID, 1) }
			}},
		{name: "CommitImport", encloses: []string{"CommitImport"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				importFixture(t, r, false)
				return importHost, func(bool) (bool, error) { return false, r.CommitImport(importHost, importSeedID) }
			}},
		{name: "RestoreImportRoute", encloses: []string{"RestoreImportRoute", "insertRouteTx"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				importFixture(t, r, true)
				return importHost, func(bool) (bool, error) { return false, r.RestoreImportRoute(importHost, importSeedID) }
			}},

		// aliassocket.go: the repair moves a flat alias onto its nested
		// source. Either row being forward refuses.
		{name: "RepointPlatformSocket (alias forward)", encloses: []string{"RepointPlatformSocket"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				repointFixture(t, r)
				return fwAlias, func(bool) (bool, error) { return r.RepointPlatformSocket(fwAlias, fwHost) }
			}},
		{name: "RepointPlatformSocket (source forward)", encloses: []string{"RepointPlatformSocket"}, refuses: true,
			setup: func(t *testing.T, r *Registry) (string, writerCall) {
				repointFixture(t, r)
				return fwHost, func(bool) (bool, error) { return r.RepointPlatformSocket(fwAlias, fwHost) }
			}},
	}
	return cases
}

// boolWriters are the cases whose writer answers with a bool: the positive
// arm must see true.
var boolWriters = map[string]bool{
	"DeleteWithdrawnRoute":    true,
	"DeleteSeedRoute":         true,
	"DeleteReplicaAssignment": true, "ReplaceReplicaAssignment": true,
	"InstallLifetimeIf": true, "SetEgressAllowIf": true, "SetHoldIf": true, "SetHoldIfSeq": true, "HandHold": true, "ReleaseHold": true,
	"ReleaseHoldSeq": true, "DeleteIfHold": true, "DeleteIfHoldWithTimers": true, "DeleteIfUnchanged": true, "SetAccountIfUnchanged": true,
	"AddPlatformRoute":                      true,
	"RepointPlatformSocket (alias forward)": true, "RepointPlatformSocket (source forward)": true,
}

func TestEveryRouteWriterRefusesAForwardRow(t *testing.T) {
	for _, c := range routeWriterCases() {
		t.Run(c.name, func(t *testing.T) {
			// Positive arm: the fixture is live, the writer changes a row.
			// Each arm closes its own registry: the cleanups do not share r.
			pos := openTestRegistry(t)
			t.Cleanup(func() { pos.Close() })
			r := pos
			_, call := c.setup(t, r)
			before := dumpDB(t, r)
			changed, err := call(false)
			if err != nil {
				t.Fatalf("on an ordinary row: %v", err)
			}
			if boolWriters[c.name] && !changed {
				t.Fatalf("on an ordinary row: reported no change")
			}
			after := dumpDB(t, r)
			if reflect.DeepEqual(before["routes"], after["routes"]) {
				t.Fatalf("on an ordinary row the routes table did not change: the fixture does not reach the writer")
			}
			if c.check != nil {
				c.check(t, r)
			}

			// Forward arm: the same fixture, its host a forward row.
			fwd := openTestRegistry(t)
			t.Cleanup(func() { fwd.Close() })
			r = fwd
			host, call := c.setup(t, r)
			if c.forward != nil {
				c.forward(t, r, host)
			} else {
				flipForward(t, r, host)
			}
			if rt := mustRoute(t, r, host); !rt.IsForward() {
				t.Fatalf("fixture: %s is not a forward row", host)
			}
			before = dumpDB(t, r)
			changed, err = call(true)
			after = dumpDB(t, r)
			if d := dumpDiff(withoutHost(before, c.moves), withoutHost(after, c.moves)); d != "" {
				t.Errorf("on a forward row the database changed (err %v):\n  %s", err, d)
			}
			if c.refuses {
				if !errors.Is(err, ErrForwardRow) {
					t.Errorf("on a forward row: err = %v, want ErrForwardRow", err)
				}
			} else if c.forwardError != nil {
				if !errors.Is(err, c.forwardError) || changed {
					t.Errorf("on a forward row: changed %v, err %v; want %v", changed, err, c.forwardError)
				}
			} else if err != nil || changed {
				t.Errorf("on a forward row: changed %v, err %v; want no change and no error", changed, err)
			}
			if c.moves != "" {
				// The carry's source did move: the write it carries landed.
				if got := socketOf(t, r, c.moves); got != fwNested {
					t.Errorf("the source %s names %q, want %q", c.moves, got, fwNested)
				}
			}
		})
	}
}

// The forward row's observational columns are the domains health pass's:
// SetDNSStatus and SetCertExpiresAt stamp a forward row (two of the five
// exceptions; PutForward, DeleteForward and SetFleetBoxIf have their own
// tests).
func TestHealthPassStampsAForwardRow(t *testing.T) {
	r := openTestRegistry(t)
	defer r.Close()
	if err := r.PutForward(validForward(fwHost, "home")); err != nil {
		t.Fatal(err)
	}
	if err := r.SetDNSStatus(fwHost, "pointing", 1234); err != nil {
		t.Fatal(err)
	}
	if err := r.SetCertExpiresAt(fwHost, 5678); err != nil {
		t.Fatal(err)
	}
	got := mustRoute(t, r, fwHost)
	if got.DNSStatus != "pointing" || got.DNSCheckedAt != 1234 || got.CertExpiresAt != 5678 || !got.InertForward() {
		t.Fatalf("after the health pass: %+v", got)
	}
}

// A writer handed a forward row as its input refuses it before anything is
// written, at a host that has no row at all: nothing but PutForward mints
// one. The restore writers are the ones the spec names (§4.2): their input
// is a row from a journal or a handover, not from the routes table.
func TestRestoreWritersRefuseForwardInputsAtAbsentHosts(t *testing.T) {
	ctx := context.Background()
	fwd := validForward(fwHost, "home")
	claimed := fwd
	claimed.ClaimOwnership = fwOwner
	claimedNext := fwd
	claimedNext.ClaimOwnership = fwNextOwner

	// forwardOriginal rewrites the journal's original route as a forward
	// row of the same host.
	forwardOriginal := func(t *testing.T, r *Registry) {
		t.Helper()
		orig := validForward(importHost, "home")
		b, err := json.Marshal(orig)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.sql.Exec(`UPDATE import_journal SET original = ? WHERE host = ?`, string(b), importHost); err != nil {
			t.Fatal(err)
		}
		if j := mustJournal(t, r, importHost); j == nil || !j.Original.IsForward() {
			t.Fatalf("fixture: journal original = %+v", j)
		}
	}

	for _, c := range []struct {
		name   string
		host   string
		absent bool // the host has no row before or after
		setup  func(t *testing.T, r *Registry)
		call   func(t *testing.T, r *Registry) error
	}{
		{name: "RestoreClaimRows", host: fwHost, absent: true,
			call: func(t *testing.T, r *Registry) error {
				return r.RestoreClaimRows(ctx, "h1", "ret", ColdRows{Route: claimed}, ColdRows{Route: claimedNext})
			}},
		{name: "RebindClaimRows", host: fwHost, absent: true,
			call: func(t *testing.T, r *Registry) error {
				return r.RebindClaimRows(ctx, ColdRows{Route: claimed}, ColdRows{Route: claimedNext})
			}},
		{name: "RestoreImportRoute", host: importHost, absent: true,
			setup: func(t *testing.T, r *Registry) {
				importFixture(t, r, true)
				if _, err := r.sql.Exec(`DELETE FROM routes WHERE host = ?`, importHost); err != nil {
					t.Fatal(err)
				}
				forwardOriginal(t, r)
			},
			call: func(t *testing.T, r *Registry) error { return r.RestoreImportRoute(importHost, importSeedID) }},
		// insertRouteTx through its caller: the import's row is there, so
		// the rollback would delete it and insert the original.
		{name: "insertRouteTx via RestoreImportRoute", host: importHost,
			setup: func(t *testing.T, r *Registry) {
				importFixture(t, r, true)
				forwardOriginal(t, r)
			},
			call: func(t *testing.T, r *Registry) error { return r.RestoreImportRoute(importHost, importSeedID) }},
		{name: "Upsert", host: fwHost, absent: true, call: func(t *testing.T, r *Registry) error { return r.Upsert(fwd) }},
		{name: "UpsertUnlessRootfs", host: fwHost, absent: true, call: func(t *testing.T, r *Registry) error { return r.UpsertUnlessRootfs(fwd) }},
		{name: "AdoptClaimRoute", host: fwHost, absent: true, call: func(t *testing.T, r *Registry) error { return r.AdoptClaimRoute(ctx, fwd, fwOwner) }},
		{name: "DeleteIfUnchanged", host: fwHost, absent: true,
			call: func(t *testing.T, r *Registry) error { _, err := r.DeleteIfUnchanged(fwd); return err }},
		{name: "AddPlatformRoute", host: fwHost, absent: true,
			call: func(t *testing.T, r *Registry) error { _, err := r.AddPlatformRoute(fwd, legacyRow()); return err }},
		{name: "SetAccountIfUnchanged", host: fwHost, absent: true,
			call: func(t *testing.T, r *Registry) error { _, err := r.SetAccountIfUnchanged(ctx, fwd, "baj"); return err }},
		{name: "SwapForImport", host: importHost,
			setup: func(t *testing.T, r *Registry) { mustUpsert(t, r, legacyRow()) },
			call: func(t *testing.T, r *Registry) error {
				stored := mustRoute(t, r, importHost)
				next := swapRow()
				next.Kind = KindForward
				return r.SwapForImport(ImportJournal{Host: importHost, SeedID: importSeedID, RecordKey: importRecordKey, Original: stored, At: 1}, next)
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := openTestRegistry(t)
			defer r.Close()
			if c.setup != nil {
				c.setup(t, r)
			}
			before := dumpDB(t, r)
			err := c.call(t, r)
			if !errors.Is(err, ErrForwardRow) {
				t.Errorf("err = %v, want ErrForwardRow", err)
			}
			if d := dumpDiff(before, dumpDB(t, r)); d != "" {
				t.Errorf("a refused forward input changed the database:\n  %s", d)
			}
			if c.absent {
				if rt, err := r.Get(c.host); err != nil || rt != nil {
					t.Errorf("row at %s = %+v, %v; want none", c.host, rt, err)
				}
			}
		})
	}
}

// A retirement that lost its reply is replayed with the same journal and
// targets: the saved archive answers for the row it already removed. If a
// forward row has since taken the host, the replay refuses before archive is
// called, as the first attempt would (the saved-archive shortcut is no way
// around the check). Without the forward row the replay reaches archive,
// which shows the spy is live.
func TestRetireClaimRowsReplayRefusesAForwardRow(t *testing.T) {
	ctx := context.Background()
	for _, forward := range []bool{false, true} {
		t.Run(fmt.Sprintf("forward=%v", forward), func(t *testing.T) {
			r := openTestRegistry(t)
			defer r.Close()
			rt := claimedRow(t, r)
			targets := []ClaimRow{{Kind: "route", Host: rt.Host, Ownership: fwOwner}}
			if err := r.RetireClaimRows(ctx, "ret", targets, func([]ClaimRowArchive) error { return nil }); err != nil {
				t.Fatal(err)
			}
			if forward {
				if err := r.PutForward(validForward(rt.Host, "home")); err != nil {
					t.Fatal(err)
				}
			}
			before := dumpDB(t, r)
			called := false
			err := r.RetireClaimRows(ctx, "ret", targets, func([]ClaimRowArchive) error { called = true; return nil })
			if !forward {
				if err != nil || !called {
					t.Fatalf("replay without a forward row: err %v, archive called %v; want nil and true", err, called)
				}
				return
			}
			if !errors.Is(err, ErrForwardRow) {
				t.Errorf("replay over a forward row: err = %v, want ErrForwardRow", err)
			}
			if called {
				t.Errorf("replay over a forward row called archive")
			}
			if d := dumpDiff(before, dumpDB(t, r)); d != "" {
				t.Errorf("replay over a forward row changed the database:\n  %s", d)
			}
		})
	}
}

// The three bulk setters check every host of the batch before their first
// UPDATE: a batch holding an ordinary host and a forward one answers
// ErrForwardRow without writing the ordinary one first (a rollback would undo
// it, but the rule is refuse before the first write). A trigger that aborts
// any routes UPDATE makes an attempted write visible: on an ordinary-only
// batch it fires, which shows it is armed.
func TestBulkSettersCheckEveryHostBeforeTheirFirstWrite(t *testing.T) {
	const fwdHost = "fwd.example.com"
	for _, c := range []struct {
		name string
		call func(r *Registry, hosts []string) error
	}{
		{"SetChannels", func(r *Registry, h []string) error { return r.SetChannels(h, "beta") }},
		{"SetEnvironments", func(r *Registry, h []string) error { return r.SetEnvironments(h, "staging") }},
		{"SetChannelsAndEnvironments", func(r *Registry, h []string) error { return r.SetChannelsAndEnvironments(h, "beta", "staging") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := openTestRegistry(t)
			defer r.Close()
			plainRow(t, r, nil)
			if err := r.PutForward(validForward(fwdHost, "home")); err != nil {
				t.Fatal(err)
			}
			if _, err := r.sql.Exec(`CREATE TRIGGER no_route_write BEFORE UPDATE ON routes BEGIN SELECT RAISE(ABORT, 'routes write attempted'); END`); err != nil {
				t.Fatal(err)
			}
			if err := c.call(r, []string{fwHost}); err == nil || !strings.Contains(err.Error(), "routes write attempted") {
				t.Fatalf("ordinary-only batch: err = %v; want the trigger's abort (the trigger is not armed)", err)
			}
			for _, hosts := range [][]string{{fwHost, fwdHost}, {fwdHost, fwHost}} {
				before := dumpDB(t, r)
				err := c.call(r, hosts)
				if !errors.Is(err, ErrForwardRow) {
					t.Errorf("batch %v: err = %v, want ErrForwardRow before any write", hosts, err)
				}
				if d := dumpDiff(before, dumpDB(t, r)); d != "" {
					t.Errorf("batch %v changed the database:\n  %s", hosts, d)
				}
			}
		})
	}
}

// Both writers must change a matching instance and leave a forward row byte
// identical, even when every owner, lifetime and seed column still matches.
func demoClaimSeedWriterCase(name string) writerCase {
	c := writerCase{name: name, encloses: []string{name}}
	if name == "CompareSeedGate" {
		c.forwardError = ErrHostHeld
	}
	c.setup = func(t *testing.T, r *Registry) (string, writerCall) {
		host := plainRow(t, r, func(rt *Route) {
			rt.Kind, rt.Provisioned = "instance", true
			rt.SeedSource, rt.ImportGate = "seed", ImportGateClosed
		})
		listed := mustRoute(t, r, host)
		return host, func(bool) (bool, error) {
			if name == "CompareSeedGate" {
				return false, r.CompareSeedGate(listed, "next-seed", "verify-hash")
			}
			return r.DeleteSeedRoute(listed)
		}
	}
	return c
}
