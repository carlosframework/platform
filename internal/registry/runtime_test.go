package registry

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func openRuntimeTestRegistry(t *testing.T) *Registry {
	t.Helper()
	reg, err := Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	return reg
}

func mustGet(t *testing.T, reg *Registry, host string) Route {
	t.Helper()
	got, err := reg.Get(host)
	if err != nil || got == nil {
		t.Fatalf("Get(%s) = %+v, %v", host, got, err)
	}
	return *got
}

func sockFor(host string) string { return "/run/carlos/instances/" + host + "/app.sock" }

// The predicates are asked of stored rows, so each case goes through Upsert
// and Get as well as being asked of the literal.
func TestRoutePredicates(t *testing.T) {
	reg := openRuntimeTestRegistry(t)
	cases := []struct {
		name                            string
		rt                              Route
		rootfs, owned, resident, leased bool
	}{
		{name: "binary hibernating", rt: Route{Kind: "instance", Hibernate: true},
			owned: true, leased: true},
		{name: "binary awake", rt: Route{Kind: "instance"}},
		{name: "binary hibernating sidecar", rt: Route{Kind: "sidecar", Hibernate: true},
			leased: true},
		{name: "binary awake sidecar", rt: Route{Kind: "sidecar"}},
		{name: "rootfs hibernating", rt: Route{Kind: "instance", Runtime: RuntimeRootfsV1, Hibernate: true},
			rootfs: true, owned: true, leased: true},
		{name: "rootfs resident", rt: Route{Kind: "instance", Runtime: RuntimeRootfsV1},
			rootfs: true, owned: true, resident: true, leased: true},
		{name: "rootfs static", rt: Route{Kind: "static", Runtime: RuntimeRootfsV1},
			rootfs: true},
		{name: "unknown runtime hibernating", rt: Route{Kind: "instance", Runtime: "rootfs-v2", Hibernate: true},
			owned: true, leased: true},
		{name: "unknown runtime awake", rt: Route{Kind: "instance", Runtime: "rootfs-v2"},
			owned: true, leased: true},
		{name: "unknown runtime awake sidecar", rt: Route{Kind: "sidecar", Runtime: "rootfs-v2"}},
		{name: "rootfs awake sidecar", rt: Route{Kind: "sidecar", Runtime: RuntimeRootfsV1},
			rootfs: true},
	}
	for i, c := range cases {
		c.rt.Host = "p" + string(rune('a'+i)) + ".example.com"
		c.rt.Socket = sockFor(c.rt.Host)
		if err := reg.Upsert(c.rt); err != nil {
			t.Fatalf("%s: Upsert: %v", c.name, err)
		}
		for _, rt := range []Route{c.rt, mustGet(t, reg, c.rt.Host)} {
			if got := rt.Rootfs(); got != c.rootfs {
				t.Errorf("%s: Rootfs() = %v, want %v", c.name, got, c.rootfs)
			}
			if got := rt.ActivatorOwned(); got != c.owned {
				t.Errorf("%s: ActivatorOwned() = %v, want %v", c.name, got, c.owned)
			}
			if got := rt.Resident(); got != c.resident {
				t.Errorf("%s: Resident() = %v, want %v", c.name, got, c.resident)
			}
			if got := rt.ActivatorLeased(); got != c.leased {
				t.Errorf("%s: ActivatorLeased() = %v, want %v", c.name, got, c.leased)
			}
		}
	}
}

// A rung means the activator replicates. A resident's database is the
// activator's to replicate, so its rung survives both halves of Upsert's
// invariant; a binary awake row's is still cleared.
func TestResidentKeepsItsReplicationRung(t *testing.T) {
	reg := openRuntimeTestRegistry(t)
	res := Route{Host: "shop.example.com", Kind: "instance", Socket: sockFor("shop.example.com"),
		Runtime: RuntimeRootfsV1, Replication: ReplicationDaily}
	if err := reg.Upsert(res); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, res.Host); got.Replication != ReplicationDaily {
		t.Fatalf("resident after insert: Replication = %q, want %q", got.Replication, ReplicationDaily)
	}
	res.Replication = ""
	if err := reg.Upsert(res); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, res.Host); got.Replication != ReplicationDaily {
		t.Fatalf("resident after a re-Upsert with no rung: Replication = %q, want %q", got.Replication, ReplicationDaily)
	}
	// A re-Upsert carrying no runtime (carlos add's shape) keys on the
	// stored runtime, so the rung stays too.
	res.Runtime = ""
	if err := reg.Upsert(res); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, res.Host); got.Replication != ReplicationDaily || got.Runtime != RuntimeRootfsV1 {
		t.Fatalf("resident after a runtime-less re-Upsert = runtime %q replication %q, want %q %q",
			got.Runtime, got.Replication, RuntimeRootfsV1, ReplicationDaily)
	}

	// An unknown runtime is fixed and inert, and leased like a resident:
	// its rung stays too.
	unknown := Route{Host: "bab.example.com", Kind: "instance", Socket: sockFor("bab.example.com"),
		Runtime: "rootfs-v2", Replication: ReplicationDaily}
	if err := reg.Upsert(unknown); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, unknown.Host); got.Replication != ReplicationDaily || !got.ActivatorLeased() {
		t.Fatalf("unknown runtime awake: Replication = %q, leased %v, want %q and leased", got.Replication, got.ActivatorLeased(), ReplicationDaily)
	}

	bin := Route{Host: "blog.example.com", Kind: "instance", Socket: sockFor("blog.example.com"), Replication: ReplicationDaily}
	if err := reg.Upsert(bin); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, bin.Host); got.Replication != "" {
		t.Fatalf("binary awake row after insert: Replication = %q, want it cleared", got.Replication)
	}
	// The conflict half: a hibernating binary row with a rung, re-Upserted
	// awake, loses it.
	bin.Hibernate = true
	if err := reg.Upsert(bin); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, bin.Host); got.Replication != ReplicationDaily {
		t.Fatalf("binary hibernating row: Replication = %q, want %q", got.Replication, ReplicationDaily)
	}
	bin.Hibernate = false
	if err := reg.Upsert(bin); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, bin.Host); got.Replication != "" || got.Hibernate {
		t.Fatalf("binary row re-Upserted awake = hibernate %v replication %q, want false and cleared", got.Hibernate, got.Replication)
	}
}

// A rootfs row's hibernation is fixed at mint: a full-row Upsert with the
// flag flipped (carlos add's shape, with or without the runtime) leaves it.
// A binary row's flip through Upsert still lands.
func TestUpsertKeepsRootfsHibernation(t *testing.T) {
	reg := openRuntimeTestRegistry(t)
	for _, hib := range []bool{false, true} {
		for _, incomingRuntime := range []string{RuntimeRootfsV1, ""} {
			host := "shop.example.com"
			if hib {
				host = "bab.example.com"
			}
			rt := Route{Host: host, Kind: "instance", Socket: sockFor(host), Runtime: RuntimeRootfsV1,
				Hibernate: hib, Replication: ReplicationDaily}
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			before := mustGet(t, reg, host)
			flipped := rt
			flipped.Hibernate = !hib
			flipped.Runtime = incomingRuntime
			flipped.Replication = ""
			if err := reg.Upsert(flipped); err != nil {
				t.Fatal(err)
			}
			after := mustGet(t, reg, host)
			if after.Hibernate != hib || after.Runtime != RuntimeRootfsV1 || after.Replication != ReplicationDaily {
				t.Errorf("rootfs hibernate=%v re-Upserted flipped (incoming runtime %q) = hibernate %v runtime %q replication %q, want %v %q %q",
					hib, incomingRuntime, after.Hibernate, after.Runtime, after.Replication, hib, RuntimeRootfsV1, ReplicationDaily)
			}
			if after != before {
				t.Errorf("rootfs hibernate=%v: row changed under a same-content flipped Upsert:\n before %+v\n after  %+v", hib, before, after)
			}
		}
	}

	bin := Route{Host: "blog.example.com", Kind: "instance", Socket: sockFor("blog.example.com")}
	for _, want := range []bool{true, false, true} {
		bin.Hibernate = want
		if err := reg.Upsert(bin); err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, reg, bin.Host); got.Hibernate != want {
			t.Fatalf("binary row Upserted hibernate=%v: stored %v", want, got.Hibernate)
		}
	}
}

// A re-tenanted host is a new life: it takes the incoming runtime and
// hibernation, and its replication follows the rule for the incoming
// runtime, not the stored one.
func TestRetenantedHostTakesRuntimeAndHibernation(t *testing.T) {
	reg := openRuntimeTestRegistry(t)
	const host = "shop.example.com"
	up := func(rt Route) Route {
		t.Helper()
		rt.Host, rt.Kind, rt.Socket = host, "instance", sockFor(host)
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		return mustGet(t, reg, host)
	}

	// A resident to a hibernating binary: both taken, and the binary rule
	// for a hibernating row keeps the stored rung.
	up(Route{Account: "acctone", App: "shop", Runtime: RuntimeRootfsV1, Replication: ReplicationDaily})
	got := up(Route{Account: "accttwo", App: "shop", Runtime: "", Hibernate: true})
	if got.Runtime != "" || !got.Hibernate || got.Replication != ReplicationDaily {
		t.Fatalf("resident re-tenanted as a hibernating binary = runtime %q hibernate %v replication %q, want \"\" true %q",
			got.Runtime, got.Hibernate, got.Replication, ReplicationDaily)
	}

	// A resident to an awake binary: the rung goes, keyed on the incoming
	// runtime (the stored one is rootfs).
	up(Route{Account: "acctthree", App: "shop", Runtime: RuntimeRootfsV1, Replication: ReplicationDaily})
	got = up(Route{Account: "acctfour", App: "shop"})
	if got.Runtime != "" || got.Hibernate || got.Replication != "" {
		t.Fatalf("resident re-tenanted as an awake binary = runtime %q hibernate %v replication %q, want \"\" false \"\"",
			got.Runtime, got.Hibernate, got.Replication)
	}

	// An awake binary to a resident under another app: the incoming rung is
	// kept, keyed on the incoming runtime (the stored one is binary).
	got = up(Route{Account: "acctfour", App: "blog", Runtime: RuntimeRootfsV1, Replication: ReplicationDaily})
	if got.Runtime != RuntimeRootfsV1 || got.Hibernate || got.Replication != ReplicationDaily {
		t.Fatalf("binary re-tenanted as a resident = runtime %q hibernate %v replication %q, want %q false %q",
			got.Runtime, got.Hibernate, got.Replication, RuntimeRootfsV1, ReplicationDaily)
	}

	// A hibernating rootfs row re-tenanted as a resident takes the flip.
	up(Route{Account: "acctfive", App: "shop", Runtime: RuntimeRootfsV1, Hibernate: true})
	got = up(Route{Account: "acctsix", App: "shop", Runtime: RuntimeRootfsV1})
	if got.Hibernate {
		t.Fatalf("hibernating rootfs row re-tenanted as a resident kept hibernate")
	}
}

func TestSetHibernateRefusesRootfsRows(t *testing.T) {
	reg := openRuntimeTestRegistry(t)
	assertSetHibernateRefusesRootfs(t, reg)
}

func TestRemoteSetHibernateRefusesRootfsRows(t *testing.T) {
	reg, _ := remoteTestRegistry(t)
	assertSetHibernateRefusesRootfs(t, reg)
}

func assertSetHibernateRefusesRootfs(t *testing.T, reg *Registry) {
	t.Helper()
	for _, hib := range []bool{false, true} {
		host := "shop.example.com"
		if hib {
			host = "bab.example.com"
		}
		if err := reg.Upsert(Route{Host: host, Kind: "instance", Socket: sockFor(host), Runtime: RuntimeRootfsV1,
			Hibernate: hib, Replication: ReplicationDaily}); err != nil {
			t.Fatal(err)
		}
		before := mustGet(t, reg, host)
		for _, on := range []bool{!hib, hib} {
			if err := reg.SetHibernate(host, on); !errors.Is(err, ErrRuntimeFixed) {
				t.Errorf("SetHibernate(%s hibernate=%v, %v) = %v, want ErrRuntimeFixed", host, hib, on, err)
			}
			if after := mustGet(t, reg, host); !reflect.DeepEqual(after, before) {
				t.Errorf("SetHibernate(%s, %v) changed a rootfs row:\n before %+v\n after  %+v", host, on, before, after)
			}
		}
	}

	bin := Route{Host: "blog.example.com", Kind: "instance", Socket: sockFor("blog.example.com"), Hibernate: true}
	if err := reg.Upsert(bin); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHibernate(bin.Host, false); err != nil {
		t.Fatalf("SetHibernate on a binary row: %v", err)
	}
	if got := mustGet(t, reg, bin.Host); got.Hibernate {
		t.Fatal("a binary row's SetHibernate(false) did not land")
	}
	if err := reg.SetHibernate(bin.Host, true); err != nil {
		t.Fatalf("SetHibernate on a binary row: %v", err)
	}
	if got := mustGet(t, reg, bin.Host); !got.Hibernate {
		t.Fatal("a binary row's SetHibernate(true) did not land")
	}
	// No row is not a rootfs row: today's silent no-op.
	if err := reg.SetHibernate("missing.example.com", true); err != nil {
		t.Fatalf("SetHibernate on a missing host = %v, want nil", err)
	}
}

func TestResidentInstancesSelects(t *testing.T) {
	reg := openRuntimeTestRegistry(t)
	resident := func(host string) Route {
		return Route{Host: host, Kind: "instance", Socket: sockFor(host), Runtime: RuntimeRootfsV1}
	}
	in := []Route{resident("ready.example.com"), resident("blank.example.com")}
	hib := resident("hibernating.example.com")
	hib.Hibernate = true
	failed := resident("failed.example.com")
	failed.Status = "failed"
	gated := resident("gated.example.com")
	gated.ImportGate = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sidecar := resident("sidecar.example.com")
	sidecar.Kind = "sidecar"
	unit := resident("unit.example.com")
	unit.Backing = BackingUnit
	nosock := resident("nosock.example.com")
	nosock.Socket, nosock.Addr = "", "127.0.0.1:9001"
	tunnelled := resident("tunnel.example.com")
	tunnelled.Tunnel = "bab"
	unknown := resident("unknown.example.com")
	unknown.Runtime = "rootfs-v2"
	out := []Route{hib, resident("held.example.com"), failed, gated, sidecar, unit, nosock, tunnelled, unknown,
		{Host: "binary.example.com", Kind: "instance", Socket: sockFor("binary.example.com")}}
	for _, rt := range append(append([]Route{}, in...), out...) {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert %s: %v", rt.Host, err)
		}
	}
	// Upsert writes status "ready" for "", and a hold always names a hold
	// status: set the legacy blank status and a bare hold_op directly, so
	// each filter is tested on its own.
	if _, err := reg.sql.Exec(`UPDATE routes SET status = '' WHERE host = ?`, "blank.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.sql.Exec(`UPDATE routes SET hold_op = 'move' WHERE host = ?`, "held.example.com"); err != nil {
		t.Fatal(err)
	}

	got, err := reg.ResidentInstances()
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, rt := range got {
		hosts = append(hosts, rt.Host)
		if want := mustGet(t, reg, rt.Host); !reflect.DeepEqual(rt, want) {
			t.Errorf("ResidentInstances row %s differs from Get:\n got  %+v\n want %+v", rt.Host, rt, want)
		}
	}
	if want := []string{"blank.example.com", "ready.example.com"}; !reflect.DeepEqual(hosts, want) {
		t.Fatalf("ResidentInstances = %v, want %v (ordered by host)", hosts, want)
	}
}

// carlos add's write refuses a row with a runtime in the same statement, so
// a rootfs row minted after add's own read is never overwritten: neither
// its paths (same tenant) nor its runtime (another tenant, where ordinary
// Upsert's re-tenancy arm would take the incoming "").
func TestUpsertUnlessRootfs(t *testing.T) {
	reg := openRuntimeTestRegistry(t)
	assertUpsertUnlessRootfs(t, reg)
}

func TestRemoteUpsertUnlessRootfs(t *testing.T) {
	reg, _ := remoteTestRegistry(t)
	assertUpsertUnlessRootfs(t, reg)
}

func assertUpsertUnlessRootfs(t *testing.T, reg *Registry) {
	t.Helper()
	add := func(host, account, app string) Route {
		return Route{Host: host, Kind: "instance", Socket: "/run/carlos/" + host + ".sock",
			DBPath: "/data/" + host + ".db", Account: account, App: app, Status: "ready"}
	}
	// A missing host is inserted, a binary row is rewritten: today's add.
	if err := reg.UpsertUnlessRootfs(add("blog.example.com", "acctone", "blog")); err != nil {
		t.Fatalf("insert: %v", err)
	}
	next := add("blog.example.com", "acctone", "blog")
	next.Hibernate = true
	if err := reg.UpsertUnlessRootfs(next); err != nil {
		t.Fatalf("rewrite a binary row: %v", err)
	}
	if got := mustGet(t, reg, next.Host); !got.Hibernate || got.Socket != next.Socket {
		t.Fatalf("binary row after UpsertUnlessRootfs = %+v", got)
	}

	for _, c := range []struct {
		name, runtime, account, app string
	}{
		{"same tenant", RuntimeRootfsV1, "acctone", "shop"},
		{"another account", RuntimeRootfsV1, "accttwo", "shop"},
		{"another app", RuntimeRootfsV1, "acctone", "blog"},
		{"unknown runtime", "rootfs-v2", "acctone", "shop"},
	} {
		host := "shop.example.com"
		if err := reg.Delete(host); err != nil {
			t.Fatal(err)
		}
		if err := reg.Upsert(Route{Host: host, Kind: "instance", Socket: sockFor(host), DBPath: "/data/instances/i/" + host + ".db",
			Account: "acctone", App: "shop", Runtime: c.runtime, Replication: ReplicationDaily}); err != nil {
			t.Fatal(err)
		}
		before := mustGet(t, reg, host)
		if err := reg.UpsertUnlessRootfs(add(host, c.account, c.app)); !errors.Is(err, ErrRootfsRow) {
			t.Errorf("%s: UpsertUnlessRootfs over a row with runtime %q = %v, want ErrRootfsRow", c.name, c.runtime, err)
		}
		if after := mustGet(t, reg, host); !reflect.DeepEqual(after, before) {
			t.Errorf("%s: a refused UpsertUnlessRootfs changed the row:\n before %+v\n after  %+v", c.name, before, after)
		}
	}
}

// A row with a runtime keeps the placement it was minted with: SetPlacement
// refuses it with ErrRuntimePlacement in the statement itself, for rootfs-v1
// and an unknown runtime alike, unless the target is already its region. A
// binary row moves as before, and a missing row is still an error.
func TestSetPlacementRefusesARuntimeRow(t *testing.T) {
	reg := openRuntimeTestRegistry(t)
	for _, rt := range []Route{
		{Host: "bab.example.com", Kind: "instance", Runtime: RuntimeRootfsV1, Region: "ie"},
		{Host: "future.example.com", Kind: "instance", Runtime: "rootfs-v9", Region: "ie"},
		{Host: "plain.example.com", Kind: "instance", Region: "ie"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	for _, host := range []string{"bab.example.com", "future.example.com"} {
		for _, target := range []string{"fleet/pi", ""} {
			if err := reg.SetPlacement(host, target); !errors.Is(err, ErrRuntimePlacement) {
				t.Fatalf("%s to %q: err = %v, want ErrRuntimePlacement", host, target, err)
			}
			if got := mustGet(t, reg, host); got.Region != "ie" {
				t.Fatalf("%s to %q: region %q, want ie", host, target, got.Region)
			}
		}
	}
	if err := reg.Upsert(Route{Host: "fleet.example.com", Kind: "instance", Runtime: RuntimeRootfsV1, Region: "fleet/pi"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetPlacement("fleet.example.com", "fleet/pi"); err != nil {
		t.Fatalf("a runtime row placed where it is: %v", err)
	}
	if err := reg.SetPlacement("plain.example.com", "fleet/pi"); err != nil {
		t.Fatalf("a binary row: %v", err)
	}
	if got := mustGet(t, reg, "plain.example.com"); got.Region != "fleet/pi" {
		t.Fatalf("binary row region %q, want fleet/pi", got.Region)
	}
	if err := reg.SetPlacement("absent.example.com", "fleet/pi"); err == nil || errors.Is(err, ErrRuntimePlacement) {
		t.Fatalf("a missing row: err = %v", err)
	}
}

// Round 3 (Paul's ruling): Upsert keeps a runtime row's region unless the
// tenant changed. The interleaving: provision mints the apex host as a
// rootfs row from its record (region ie), then a domains apex mint that
// listed the host as absent upserts it with a sibling's region (uk). The
// rootfs row, rootfs-v1 or an unknown runtime, keeps ie and its runtime. A
// re-tenanted row (another app: a new life on the hostname) takes the
// incoming region, and a binary row takes it exactly as on main.
func TestUpsertKeepsARuntimeRowsRegion(t *testing.T) {
	const host = "shop.bab.example.com"
	domainMint := func(region string) Route {
		// domains.mintedRoute's shape: copied from a ready sibling route.
		return Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Status: "ready", Platform: true, Region: region}
	}
	for _, runtime := range []string{RuntimeRootfsV1, "rootfs-v9"} {
		reg := openRuntimeTestRegistry(t)
		if err := reg.Upsert(Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Runtime: runtime, Region: "ie"}); err != nil {
			t.Fatal(err)
		}
		if err := reg.Upsert(domainMint("uk")); err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, reg, host); got.Region != "ie" || got.Runtime != runtime {
			t.Fatalf("%s: after the domain mint: region %q runtime %q, want ie %q", runtime, got.Region, got.Runtime, runtime)
		}
		// A new life on the hostname (another app) takes the incoming row.
		if err := reg.Upsert(Route{Host: host, Kind: "instance", App: "blog", Account: "bab", Region: "uk"}); err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, reg, host); got.Region != "uk" || got.Runtime != "" || got.App != "blog" {
			t.Fatalf("%s: re-tenanted: region %q runtime %q app %q, want uk \"\" blog", runtime, got.Region, got.Runtime, got.App)
		}
	}
	reg := openRuntimeTestRegistry(t)
	if err := reg.Upsert(Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Region: "ie"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(domainMint("uk")); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, host); got.Region != "uk" {
		t.Fatalf("binary row: region %q, want uk as on main", got.Region)
	}
}

func TestInsertRouteDoesNotReplaceIndependentWriter(t *testing.T) {
	remote, _ := remoteTestRegistry(t)
	for _, reg := range []*Registry{openRuntimeTestRegistry(t), remote} {
		rt := Route{Host: "race.example.com", Kind: "instance", App: "first"}
		if err := reg.UpsertUnlessRootfs(rt); err != nil {
			t.Fatal(err)
		}
		rt.App = "second"
		if err := reg.InsertRoute(rt); err == nil || mustGet(t, reg, rt.Host).App != "first" {
			t.Fatal("overwrote a racing row")
		}
		rt.Host = "new.example.com"
		if err := reg.InsertRoute(rt); err != nil {
			t.Fatal(err)
		}
	}
}
