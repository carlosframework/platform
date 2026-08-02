package registry

import (
	"path/filepath"
	"testing"
)

// List must observe rows committed through a DIFFERENT Registry handle — the
// in-process stand-in for `carlos add` writing while the edge holds its own
// long-lived handle. Pins titogo's live failure: a route added while the
// router ran never routed (through SIGHUP reloads), because List read a stale
// WAL snapshot off the long-lived pool and the fingerprint watcher, already
// matching, never retriggered.
func TestListSeesOtherHandlesCommits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	router, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	adder, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := adder.Upsert(Route{
		Host: "a.example.com", Slug: "a", Kind: "instance",
		Socket: "/tmp/a.sock", Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}

	routes, err := router.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 || routes[0].Slug != "a" {
		t.Fatalf("List through the first handle missed the second handle's commit: %+v", routes)
	}

	r := routes[0]
	r.Status = "failed"
	if err := adder.Upsert(r); err != nil {
		t.Fatal(err)
	}
	routes, err = router.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 || routes[0].Status != "failed" {
		t.Fatalf("List missed a cross-handle status flip: %+v", routes)
	}
}

func TestUpsertRoundTripsAllColumns(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	want := Route{
		Host: "b.example.com", Slug: "b", Kind: "instance",
		Socket: "", Addr: "127.0.0.1:8080",
		Status: "ready", LastError: "prior fail",
		DBPath: "/data/b.db", Version: "abc1234", PrevVersion: "def5678",
		App: "kass", Pool: "shared", Region: "ie", Channel: "stable",
		Hibernate: true, Canary: true, Replication: "batched",
		NextDue: 4200, Backing: BackingUnit, CreatedAt: 1700000000,
	}
	if err := reg.Upsert(want); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get("b.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("Get returned nil for an upserted route")
	}
	if *got != want {
		t.Fatalf("round trip mismatch:\n got  %+v\n want %+v", *got, want)
	}
}

func TestGetMissingIsNilNil(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get("nope.example.com")
	if err != nil || got != nil {
		t.Fatalf("Get(missing) = %v, %v; want nil, nil", got, err)
	}
}

func TestDueInstances(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Route{
		{Host: "due.example.com", Kind: "instance", NextDue: 100},
		{Host: "future.example.com", Kind: "instance", NextDue: 900},
		{Host: "never.example.com", Kind: "instance", NextDue: 0},
	} {
		if err := reg.Upsert(r); err != nil {
			t.Fatal(err)
		}
	}
	due, err := reg.DueInstances(500)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Host != "due.example.com" {
		t.Fatalf("DueInstances(500) = %+v; want exactly due.example.com", due)
	}
}

func TestFingerprintChangesOnWrite(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(Route{Host: "c.example.com", Kind: "instance", Addr: "127.0.0.1:9"}); err != nil {
		t.Fatal(err)
	}
	after, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatalf("fingerprint unchanged across a write: %q", after)
	}
	// A cross-handle write must change the fingerprint read here too (fresh
	// connection semantics — same quirk as List).
	other, err := Open(reg.Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := other.SetHibernate("c.example.com", true); err != nil {
		t.Fatal(err)
	}
	final, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if final == after {
		t.Fatal("fingerprint blind to a cross-handle column write")
	}
	// Backing flips must reload the edge too: a woken host's backend choice
	// (exec child vs carlos-app@ unit) rides the route the reload captured.
	rt, err := reg.Get("c.example.com")
	if err != nil {
		t.Fatal(err)
	}
	rt.Backing = BackingUnit
	if err := reg.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	withBacking, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if withBacking == final {
		t.Fatal("fingerprint blind to a backing flip")
	}
}

func TestSetVersionsAndHibernateAreNarrow(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(Route{Host: "d.example.com", Kind: "instance", Slug: "d", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetVersions("d.example.com", "v2", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHibernate("d.example.com", true); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetNextDue("d.example.com", 777); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get("d.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "v2" || got.PrevVersion != "v1" || !got.Hibernate || got.NextDue != 777 {
		t.Fatalf("narrow updates lost: %+v", got)
	}
	if got.Slug != "d" || got.Channel != "stable" {
		t.Fatalf("narrow update clobbered unrelated columns: %+v", got)
	}
}

func TestStatusNamedRoundTrip(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	r := Route{Host: "kass.training", Kind: "instance", App: "kass", StatusNamed: true}
	if err := reg.Upsert(r); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get("kass.training")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("Get returned nil for an upserted route")
	}
	if !got.StatusNamed {
		t.Error("status_named did not round-trip")
	}
}
