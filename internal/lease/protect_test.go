package lease

import (
	"testing"
)

// The start pin: taken before the process starts, it keeps every frame the
// process writes in the WAL until Replicate's litestream reads it, so a
// continuous database needs no snapshot even across a large migration.
func TestProtectStartKeepsBootWritesWithoutSnapshot(t *testing.T) {
	g := newGapRig(t)
	g.wake("first wake")
	p, err := ProtectStart(g.path)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Continuous() {
		t.Fatal("a database its clean close left untouched is not continuous")
	}
	app := g.migrate(bigMigration)
	refuse := &failingSnapshots{ReplicaClient: serialFile(g.replica)}
	refuse.fail.Store(true)
	if err := g.replicateAndStop(g.held(refuse), app, "pinned wake"); err != nil {
		t.Fatalf("a pinned wake needed a snapshot: %v", err)
	}
	g.restoresWhole("pinned wake")
}

// A database written while nothing replicated it is not continuous, and
// neither is one with no clean record.
func TestProtectStartRefusesContinuityAfterOutsideWrites(t *testing.T) {
	g := newGapRig(t)
	if p, err := ProtectStart(g.path); err != nil || p.Continuous() {
		t.Fatalf("no clean record: continuous %v, %v", p != nil && p.Continuous(), err)
	}
	ReleaseStart(g.path)
	g.wake("first wake")
	app := openWakeApp(t, g.path)
	wakeExec(t, app, `INSERT INTO t (body) VALUES ('outside')`)
	app.Close()
	p, err := ProtectStart(g.path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Continuous() {
		t.Fatal("a write after the clean close counted as continuous")
	}
	ReleaseStart(g.path)
}
