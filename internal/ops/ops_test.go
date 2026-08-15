package ops

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"

	_ "modernc.org/sqlite"
)

// TestConfigGenSkipsHibernatingRoutes pins Eleven's two-replicators lesson in
// executable form: a route with Hibernate=true must never appear in the fleet
// litestream config, because the activator's embedded Litestream owns that
// database's replication — a second replicator on the same WAL would fight it
// for checkpointing.
func TestConfigGenSkipsHibernatingRoutes(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}

	// A unit tenant's data lives OUTSIDE dataDir entirely (its systemd
	// StateDirectory, e.g. /var/lib/carlos-app/<host>) — a separate temp dir
	// here stands in for that, deliberately not under dir, so this test
	// actually exercises FleetDBs' DBPath-based discovery instead of
	// accidentally passing because the file happened to sit where the glob
	// already looks.
	unitDir := t.TempDir()

	awake := filepath.Join(dir, "a.example.com.db")
	asleep := filepath.Join(dir, "b.example.com.db")
	unitTenant := filepath.Join(unitDir, "state.db")
	for _, p := range []string{awake, asleep, unitTenant} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Upsert(registry.Route{Host: "a.example.com", DBPath: awake}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "b.example.com", DBPath: asleep, Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	// A unit-backed hibernating tenant (carlos-app@) with an operator-set
	// -db: its wake/sleep is systemctl and the activator never replicates
	// it, so this box-wide replicator must own its database — found via
	// DBPath, not the dataDir glob (its file isn't under dataDir at all).
	if err := reg.Upsert(registry.Route{Host: "c.example.com", DBPath: unitTenant,
		Hibernate: true, Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}

	dbs, err := FleetDBs(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := LitestreamConfig(dbs, "bucket-x", "fleet", "eu-west-1")
	if !strings.Contains(cfg, awake) {
		t.Fatalf("awake route's DB missing from config:\n%s", cfg)
	}
	if strings.Contains(cfg, asleep) {
		t.Fatalf("hibernating route's DB must be excluded (activator owns its replication):\n%s", cfg)
	}
	if !strings.Contains(cfg, unitTenant) {
		t.Fatalf("unit-backed hibernating route's DB (outside dataDir) missing (nobody else replicates it):\n%s", cfg)
	}
	// The registry itself lives in the data dir and is not anyone's hibernating
	// instance — it must be replicated.
	if !strings.Contains(cfg, filepath.Join(dir, "registry.db")) {
		t.Fatalf("registry.db missing from config:\n%s", cfg)
	}
	if !strings.Contains(cfg, "GENERATED") {
		t.Fatalf("generated-file warning missing:\n%s", cfg)
	}
	if !strings.Contains(cfg, "region: eu-west-1") {
		t.Fatalf("replica region missing:\n%s", cfg)
	}
}

// TestFleetDBsUnitTenantWithoutDBPathIsInvisible pins the honest half of the
// I1 fix: a BackingUnit route added without -db has no discoverable database
// path (the platform enforces no filename convention inside a unit tenant's
// state dir), so FleetDBs must not guess one — it must simply not appear in
// the generated config. This is the documented gap operators must close by
// hand (or cli.go's -hibernate requirement closes it for them); it must
// never masquerade as covered.
func TestFleetDBsUnitTenantWithoutDBPathIsInvisible(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "no-db.example.com", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}

	dbs, err := FleetDBs(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range dbs {
		if strings.Contains(p, "no-db") {
			t.Fatalf("FleetDBs invented a path for a unit tenant with no -db: %v", dbs)
		}
	}
}

// TestFleetDBsDedupesUnitPathUnderDataDir: a unit tenant's DBPath can, in
// principle, sit inside dataDir (nothing forbids it) — FleetDBs must not
// list it twice just because both the glob and the DBPath pass found it.
func TestFleetDBsDedupesUnitPathUnderDataDir(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "d.example.com.db")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "d.example.com", DBPath: p, Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}

	dbs, err := FleetDBs(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, got := range dbs {
		if got == p {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("FleetDBs listed %s %d times, want exactly once: %v", p, count, dbs)
	}
}

// The round-trip is the contract that lets restore-verify read the generated
// config without a YAML parser: whatever LitestreamConfig writes,
// ParseLitestreamDBs must recover exactly.
func TestConfigRoundTrip(t *testing.T) {
	in := []string{"/data/registry.db", "/data/a.example.com.db", "/data/b.example.com.db"}
	got := ParseLitestreamDBs(LitestreamConfig(in, "b", "p", "eu-west-1"))
	if len(got) != len(in) {
		t.Fatalf("round-trip lost databases: in %d, out %d (%v)", len(in), len(got), got)
	}
	want := map[string]bool{}
	for _, p := range in {
		want[p] = true
	}
	for _, p := range got {
		if !want[p] {
			t.Fatalf("round-trip invented path %q", p)
		}
	}
}

func TestParseLitestreamDBsIgnoresNoise(t *testing.T) {
	got := ParseLitestreamDBs("# comment\ndbs:\n  - path: /data/x.db\n    replicas:\n      - url: s3://b/p/x.db\n        region: eu-west-1\n\n")
	if len(got) != 1 || got[0] != "/data/x.db" {
		t.Fatalf("ParseLitestreamDBs = %#v, want [/data/x.db]", got)
	}
	if got := ParseLitestreamDBs(""); len(got) != 0 {
		t.Fatalf("ParseLitestreamDBs(\"\") = %#v, want none", got)
	}
}

// Re-running the generator over an unchanged fleet must produce a
// byte-identical file — that is what lets the `litestream` verb report
// "unchanged" and skip a restart-worthy config write.
func TestConfigChangeDetection(t *testing.T) {
	dbs := []string{"/data/b.db", "/data/a.db", "/data/registry.db"}
	first := LitestreamConfig(dbs, "bucket", "prefix", "eu-west-1")
	second := LitestreamConfig([]string{"/data/registry.db", "/data/a.db", "/data/b.db"}, "bucket", "prefix", "eu-west-1")
	if first != second {
		t.Fatalf("same fleet produced different configs:\n--- first\n%s\n--- second\n%s", first, second)
	}
}

func TestCheckRestoredDBRejectsEmptySchema(t *testing.T) {
	dir := t.TempDir()

	good := filepath.Join(dir, "good.db")
	db, err := sql.Open("sqlite", good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY); INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := CheckRestoredDB(good); err != nil {
		t.Fatalf("CheckRestoredDB(good) = %v, want nil", err)
	}

	// A schema-less database restores "successfully" but would be useless in a
	// disaster — the check must refuse it.
	empty := filepath.Join(dir, "empty.db")
	db, err = sql.Open("sqlite", empty)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version=1"); err != nil { // force file creation
		t.Fatal(err)
	}
	db.Close()
	if err := CheckRestoredDB(empty); err == nil {
		t.Fatal("CheckRestoredDB accepted a database with no tables")
	}

	// Garbage bytes must fail loudly, not pass as an open-able file.
	junk := filepath.Join(dir, "junk.db")
	if err := os.WriteFile(junk, []byte("this is not a sqlite database at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckRestoredDB(junk); err == nil {
		t.Fatal("CheckRestoredDB accepted a non-SQLite file")
	}
}

// The console's own SQLite — accounts, ownership, sessions, the deployment's
// Keymail credentials — lives one directory BELOW dataDir, where FleetDBs'
// flat <data>/*.db glob cannot see it. Losing it loses who everyone is, so it
// is included explicitly.
func TestFleetDBsIncludesConsoleDB(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}

	// Absent console: nothing invented, and no error.
	dbs, err := FleetDBs(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range dbs {
		if strings.Contains(p, "console") {
			t.Fatalf("FleetDBs listed a console DB on a box that has none: %v", dbs)
		}
	}

	consoleDB := filepath.Join(dir, "console", "console.db")
	if err := os.MkdirAll(filepath.Dir(consoleDB), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(consoleDB, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	dbs, err = FleetDBs(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(dbs, consoleDB) {
		t.Fatalf("console DB missing from the replication set: %v", dbs)
	}
}

// CONSOLE_DB is the console's own env var for its database; a box that moved
// it must not silently drop out of replication.
func TestFleetDBsHonoursConsoleDBEnv(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "moved-console.db")
	if err := os.WriteFile(elsewhere, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONSOLE_DB", elsewhere)

	dbs, err := FleetDBs(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(dbs, elsewhere) {
		t.Fatalf("relocated console DB missing from the replication set: %v", dbs)
	}
}

// The generated config must state the recovery window rather than inherit
// litestream's 24h snapshot retention by silence. A day is the shortest
// useful window there is: a bad migration noticed on Tuesday is unrecoverable
// if it landed on Sunday.
func TestConfigPinsSnapshotRetention(t *testing.T) {
	cfg := LitestreamConfig([]string{"/data/registry.db"}, "b", "p", "eu-west-1")
	if !strings.Contains(cfg, "snapshot:") {
		t.Fatalf("generated config states no snapshot policy — it inherits a 24h window silently:\n%s", cfg)
	}
	if !strings.Contains(cfg, "retention: "+SnapshotRetention.String()) {
		t.Fatalf("generated config does not pin retention to %s:\n%s", SnapshotRetention, cfg)
	}
	if SnapshotRetention <= 24*time.Hour {
		t.Fatalf("SnapshotRetention = %s, which is no better than litestream's default", SnapshotRetention)
	}
	// And the round-trip the restore-verify verb depends on must survive it.
	if got := ParseLitestreamDBs(cfg); len(got) != 1 || got[0] != "/data/registry.db" {
		t.Fatalf("ParseLitestreamDBs broke on the retention stanza: %v", got)
	}
}

// A config that STATES a snapshot policy the installed binary silently
// ignores is worse than one that states nothing: it reads as a decision
// someone made. litestream 0.3.13 (still on the flagship, verified 2026-08-15)
// parses the stanza and drops it on the floor, and 0.5 accepts unknown keys
// just as quietly — so parsing proves nothing and the VERSION is the only
// signal there is.
func TestSnapshotPolicySupported(t *testing.T) {
	cases := []struct {
		out  string
		want bool
	}{
		{"v0.3.13", false}, // the flagship's binary, dated 2023
		{"0.3.13", false},  // some builds print no leading v
		{"v0.4.9", false},  // still pre-snapshot-policy
		{"0.5.15", true},   // tito's binary, and the repo's pin
		{"v0.5.14", true},  // the vendored library version
		{"v1.0.0", true},   // a future major must not regress to "unsupported"
		{"litestream v0.5.15\n", true},
		{"", false}, // unknown is treated as unsupported: warn, never assume
		{"not-a-version", false},
	}
	for _, c := range cases {
		if got := SnapshotPolicySupported(c.out); got != c.want {
			t.Errorf("SnapshotPolicySupported(%q) = %v, want %v", c.out, got, c.want)
		}
	}
}

// The drill must hold ONE restored database at a time, not all of them.
//
// This is not tidiness. carlos-restore-verify.service runs PrivateTmp=yes, so
// its temp dir is a tmpfs whose pages are charged to the unit's own cgroup —
// accumulating every restored copy there spends MemoryMax on files. Measured
// on carlos-tito-ie 2026-08-15: 54 databases totalling 247M against
// MemoryMax=256M, killed by the OOM killer at "256.2M memory peak" after ~40
// clean restores. Deleting each copy once it has been checked bounds the peak
// at the LARGEST SINGLE database instead of their sum.
func TestRestoreVerifyHoldsOneRestoreAtATime(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "litestream.yml")
	dbs := []string{"/data/a.db", "/data/b.db", "/data/c.db"}
	if err := os.WriteFile(cfgPath, []byte(LitestreamConfig(dbs, "b", "p", "eu-west-1")), 0o644); err != nil {
		t.Fatal(err)
	}

	maxSeen := 0
	prev := restoreAndCheckFn
	restoreAndCheckFn = func(_, _, dbPath, tmpDir string) error {
		// Stand in for a restore: leave a file behind, like the real one does.
		if err := os.WriteFile(filepath.Join(tmpDir, filepath.Base(dbPath)), []byte("restored"), 0o600); err != nil {
			return err
		}
		ents, err := os.ReadDir(tmpDir)
		if err != nil {
			return err
		}
		if len(ents) > maxSeen {
			maxSeen = len(ents)
		}
		return nil
	}
	t.Cleanup(func() { restoreAndCheckFn = prev })

	if err := RestoreVerify("litestream", cfgPath, tmp); err != nil {
		t.Fatalf("RestoreVerify: %v", err)
	}
	if maxSeen > 1 {
		t.Fatalf("as many as %d restored copies were held at once — the drill spends MemoryMax on tmpfs files", maxSeen)
	}
	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("RestoreVerify left %d file(s) behind", len(left))
	}
}
