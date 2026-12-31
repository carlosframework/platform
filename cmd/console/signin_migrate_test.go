package main_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
)

// TestSigninMigrateAppRefused: `console migrate-app` of an app whose
// sign-in gate is protected (on, or switching off) fails, says why, and
// leaves the app where it was (spec §4: MoveApp refuses inside its
// transaction). Once the switch off has finished, the move goes through.
func TestSigninMigrateAppRefused(t *testing.T) {
	bin := buildConsole(t)
	dbPath := filepath.Join(t.TempDir(), "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.CreateAccount(console.OpsAccountID, "bab", "ops", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(793481920157, "kqmvexample", "Kass", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAppIn(console.OpsAccountID, "kass", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	st.Close()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	gate := func(state string, gen, done int) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (?, 'kass', 'kass.bab.oncarlos.com', ?, ?, 'gid', ?, 'paul@keymail.dev', 1)`, console.OpsAccountID, state, gen, done); err != nil {
			t.Fatal(err)
		}
	}
	inOps := func() bool {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM apps WHERE app = 'kass' AND account_id = ?`, console.OpsAccountID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	for _, c := range []struct {
		state     string
		gen, done int
	}{{"on", 1, 0}, {"on", 1, 1}, {"off", 2, 1}} {
		gate(c.state, c.gen, c.done)
		out, err := run("migrate-app", "-app", "kass", "-from", "bab", "-to", "kqmvexample")
		if err == nil || !strings.Contains(out, "turn the sign-in gate off first") {
			t.Fatalf("migrate-app with the gate %s (gen %d, done %d) = %v\n%s", c.state, c.gen, c.done, err, out)
		}
		if !inOps() {
			t.Fatalf("the app moved with the gate %s", c.state)
		}
	}
	gate("off", 2, 2)
	if out, err := run("migrate-app", "-app", "kass", "-from", "bab", "-to", "kqmvexample"); err != nil {
		t.Fatalf("migrate-app with the gate off: %v\n%s", err, out)
	}
	if inOps() {
		t.Fatal("the app did not move once its gate was off")
	}
}
