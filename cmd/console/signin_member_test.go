package main_test

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/signin"
)

// TestSigninMemberCmdQueuesNeverCreatesKey: `console member -remove` queues
// the removal for the sign-in drain in its own transaction (spec §6.2). It
// reads the subject key and never makes one: with no key it queues an
// account-wide row, with one it queues the member's subject.
func TestSigninMemberCmdQueuesNeverCreatesKey(t *testing.T) {
	bin := buildConsole(t)
	dbPath := filepath.Join(t.TempDir(), "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.CreateAccount(7, "bah", "Shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"alice@keymail.dev", "bob@keymail.dev"} {
		if err := st.AddMember(7, a, console.RoleMember, now); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	key := func() []byte {
		var k []byte
		err := db.QueryRowContext(ctx, `SELECT subject_key FROM signin_secret WHERE id = 1`).Scan(&k)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	type row struct {
		sqid, subject string
		all           bool
		at            sql.NullInt64
	}
	rows := func() []row {
		rs, err := db.QueryContext(ctx, `SELECT sqid, subject, all_members, at FROM signin_revocations WHERE account_id = 7 ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		var out []row
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.sqid, &r.subject, &r.all, &r.at); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}

	// No key yet: the removal is queued account-wide, and no key is made.
	if out, err := run("member", "-remove", "alice@keymail.dev", "bah"); err != nil {
		t.Fatalf("member -remove: %v\n%s", err, out)
	}
	if key() != nil {
		t.Fatal("console member made a sign-in key")
	}
	if got := rows(); len(got) != 1 || got[0] != (row{sqid: "bah", all: true}) {
		t.Fatalf("queued %+v, want one account-wide row with at NULL", got)
	}

	// With the key the console made at its start: the member's subject.
	st, err = console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	st.Close()
	k := key()
	if out, err := run("member", "-remove", "bob@keymail.dev", "bah"); err != nil {
		t.Fatalf("member -remove: %v\n%s", err, out)
	}
	if !bytes.Equal(key(), k) {
		t.Fatal("console member replaced the sign-in key")
	}
	sub, err := signin.Subject(k, "bah", "bob@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if got := rows(); len(got) != 2 || got[1] != (row{sqid: "bah", subject: sub}) {
		t.Fatalf("queued %+v, want bob's subject with at NULL", got)
	}
}
