package console

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/signin"
)

// signinStoreFx is a bare console store with a customer account bah (id 7)
// owned by paul, with alice a member.
type signinStoreFx struct {
	st   *Store
	path string
}

const (
	sgAcct   = int64(7)
	sgOwner  = "paul@keymail.dev"
	sgMember = "alice@keymail.dev"
)

func newSigninStoreFx(t *testing.T) signinStoreFx {
	t.Helper()
	path := filepath.Join(t.TempDir(), "console.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now()
	if err := st.CreateAccount(sgAcct, domains.Sqid(sgAcct), "Shop", sgOwner, now); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMember(sgAcct, sgMember, RoleMember, now); err != nil {
		t.Fatal(err)
	}
	return signinStoreFx{st: st, path: path}
}

// signinRevocationRow is one signin_revocations row as a test reads it.
type signinRevocationRow struct {
	Account int64
	Sqid    string
	Subject string
	All     bool
	At      sql.NullInt64
	Removed int64
}

func signinRevocations(t *testing.T, st *Store) []signinRevocationRow {
	t.Helper()
	rows, err := st.db.Query(`SELECT account_id, sqid, subject, all_members, at, removed_at FROM signin_revocations ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []signinRevocationRow
	for rows.Next() {
		var r signinRevocationRow
		if err := rows.Scan(&r.Account, &r.Sqid, &r.Subject, &r.All, &r.At, &r.Removed); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func signinKeys(t *testing.T, st *Store) (subject, attempt []byte) {
	t.Helper()
	err := st.db.QueryRow(`SELECT subject_key, attempt_key FROM signin_secret WHERE id = 1`).Scan(&subject, &attempt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return subject, attempt
}

func signinCount(t *testing.T, st *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// putSigninGate writes a gate row straight into signin_gates.
func putSigninGate(t *testing.T, st *Store, acct int64, app, state string, gen, doneGen int64, gid string) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, acct, app, signinTestHost(acct, app), state, gen, gid, doneGen, sgOwner, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
}

func TestSigninSecretNotInitByOpen(t *testing.T) {
	fx := newSigninStoreFx(t)
	for _, table := range []string{"signin_gates", "signin_secret", "signin_attempts_used", "signin_lists", "signin_revocations"} {
		if n := signinCount(t, fx.st, `SELECT COUNT(*) FROM `+table); n != 0 {
			t.Errorf("%s has %d rows after Open, want 0", table, n)
		}
	}
	// A second open (a verb's) migrates again and still makes no key.
	fx.st.Close()
	st, err := Open(fx.path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if s, _ := signinKeys(t, st); s != nil {
		t.Fatal("Open made a sign-in key; only InitSigninSecret may")
	}
}

func TestSigninSecretInitOnlyWithoutGates(t *testing.T) {
	ctx := context.Background()
	fx := newSigninStoreFx(t)
	if err := fx.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	subject, attempt := signinKeys(t, fx.st)
	if len(subject) != 32 || len(attempt) != 32 || bytes.Equal(subject, attempt) {
		t.Fatalf("keys %x / %x, want two distinct 32-byte keys", subject, attempt)
	}
	if rows := signinRevocations(t, fx.st); len(rows) != 0 {
		t.Fatalf("a first start with no gate queued %v, want nothing", rows)
	}
	// Every later start finds the row and changes nothing, gates or not.
	putSigninGate(t, fx.st, sgAcct, "shop", "on", 3, 3, strings.Repeat("a", 32))
	if err := fx.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	s2, a2 := signinKeys(t, fx.st)
	if !bytes.Equal(s2, subject) || !bytes.Equal(a2, attempt) {
		t.Fatal("a second start replaced the keys")
	}
	var gen, done int64
	var gid string
	if err := fx.st.db.QueryRow(`SELECT gen, done_gen, gid FROM signin_gates`).Scan(&gen, &done, &gid); err != nil {
		t.Fatal(err)
	}
	if gen != 3 || done != 3 || gid != strings.Repeat("a", 32) {
		t.Fatalf("a start with the key present moved the gate: gen %d done %d gid %s", gen, done, gid)
	}
	if rows := signinRevocations(t, fx.st); len(rows) != 0 {
		t.Fatalf("a start with the key present queued %v", rows)
	}
}

func TestSigninKeyLossResetsAndCutsOff(t *testing.T) {
	ctx := context.Background()
	fx := newSigninStoreFx(t)
	if err := fx.st.CreateAccount(9, domains.Sqid(9), "Other", sgOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	oldSubject, _ := signinKeys(t, fx.st)
	putSigninGate(t, fx.st, sgAcct, "shop", "on", 4, 4, strings.Repeat("a", 32))
	putSigninGate(t, fx.st, sgAcct, "blog", "off", 2, 1, strings.Repeat("b", 32))
	putSigninGate(t, fx.st, 9, "web", "on", 1, 1, strings.Repeat("c", 32))
	// A finished off is left alone: it protects nothing.
	putSigninGate(t, fx.st, 9, "old", "off", 6, 6, strings.Repeat("d", 32))
	// The key is lost (a restore from a backup without the row, say).
	if _, err := fx.st.db.Exec(`DELETE FROM signin_secret`); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	newSubject, _ := signinKeys(t, fx.st)
	if len(newSubject) != 32 || bytes.Equal(newSubject, oldSubject) {
		t.Fatal("key loss did not mint a fresh subject key")
	}
	want := map[string][2]int64{"7/shop": {5, 4}, "7/blog": {3, 1}, "9/web": {2, 1}}
	rows, err := fx.st.db.Query(`SELECT account_id, app, gen, done_gen, gid, ` + signinIssuableSQL + `, ` + signinProtectedSQL + ` FROM signin_gates WHERE app != 'old'`)
	if err != nil {
		t.Fatal(err)
	}
	gids := map[string]bool{}
	for rows.Next() {
		var acct, gen, done int64
		var app, gid string
		var issuable, protected bool
		if err := rows.Scan(&acct, &app, &gen, &done, &gid, &issuable, &protected); err != nil {
			t.Fatal(err)
		}
		key := strconv.FormatInt(acct, 10) + "/" + app
		if w := want[key]; gen != w[0] || done != w[1] {
			t.Errorf("%s: gen %d done %d, want %d %d", key, gen, done, w[0], w[1])
		}
		if len(gid) != 32 || strings.Trim(gid, "abc") == "" {
			t.Errorf("%s: gid %q was not replaced", key, gid)
		}
		gids[gid] = true
		if issuable {
			t.Errorf("%s is issuable after key loss; no gate is until its finisher completes", key)
		}
		if !protected {
			t.Errorf("%s is not protected after key loss", key)
		}
	}
	rows.Close()
	if len(gids) != 3 {
		t.Errorf("gids %v, want three distinct", gids)
	}
	if signinCount(t, fx.st, `SELECT COUNT(*) FROM signin_gates WHERE app = 'old' AND gen = 6 AND done_gen = 6 AND gid = ?`, strings.Repeat("d", 32)) != 1 {
		t.Error("key loss moved a finished off row")
	}
	got := signinRevocations(t, fx.st)
	if len(got) != 2 {
		t.Fatalf("queued %v, want one account-wide row per account with a gate", got)
	}
	for i, acct := range []int64{7, 9} {
		r := got[i]
		if r.Account != acct || r.Sqid != domains.Sqid(acct) || !r.All || r.Subject != "" || r.At.Valid {
			t.Errorf("row %d = %+v, want account %d all_members, at NULL", i, r, acct)
		}
	}
}

// signinRemovalWant is the row a removal of address from bah queues with
// the store's current key.
func signinRemovalWant(t *testing.T, st *Store, address string) signinRevocationRow {
	t.Helper()
	key, _ := signinKeys(t, st)
	if key == nil {
		return signinRevocationRow{Account: sgAcct, Sqid: "bah", All: true}
	}
	sub, err := signin.Subject(key, "bah", address)
	if err != nil {
		t.Fatal(err)
	}
	return signinRevocationRow{Account: sgAcct, Sqid: "bah", Subject: sub}
}

func sameRemoval(got, want signinRevocationRow) bool {
	return got.Account == want.Account && got.Sqid == want.Sqid && got.Subject == want.Subject &&
		got.All == want.All && !got.At.Valid && got.Removed > 0
}

func TestSigninEveryRemovalQueues(t *testing.T) {
	ctx := context.Background()
	removals := []struct {
		name   string
		remove func(t *testing.T, st *Store, address string)
	}{
		{"RemoveMember", func(t *testing.T, st *Store, address string) {
			if err := st.RemoveMember(sgAcct, address); err != nil {
				t.Fatal(err)
			}
		}},
		{"MembershipTransition", func(t *testing.T, st *Store, address string) {
			if err := st.MembershipTransition(st.RemoveMemberWrite(sgAcct, address)); err != nil {
				t.Fatal(err)
			}
		}},
		{"removeMembershipRowsTx", func(t *testing.T, st *Store, address string) {
			tx, err := st.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := removeMembershipRowsTx(tx, sgAcct, address); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, keyed := range []bool{false, true} {
		for _, r := range removals {
			t.Run(r.name+map[bool]string{false: "/no key", true: "/keyed"}[keyed], func(t *testing.T) {
				fx := newSigninStoreFx(t)
				if keyed {
					if err := fx.st.InitSigninSecret(ctx); err != nil {
						t.Fatal(err)
					}
				}
				// No gate anywhere: queued all the same.
				want := signinRemovalWant(t, fx.st, sgMember)
				r.remove(t, fx.st, sgMember)
				got := signinRevocations(t, fx.st)
				if len(got) != 1 || !sameRemoval(got[0], want) {
					t.Fatalf("queued %+v, want one %+v", got, want)
				}
				if s, _ := signinKeys(t, fx.st); keyed != (s != nil) {
					t.Fatal("a removal made a sign-in key")
				}
			})
		}
	}
	// A removal that fails (the last owner) queues nothing.
	t.Run("refused", func(t *testing.T) {
		fx := newSigninStoreFx(t)
		if err := fx.st.RemoveMember(sgAcct, sgOwner); err == nil {
			t.Fatal("removing the last owner succeeded")
		}
		if got := signinRevocations(t, fx.st); len(got) != 0 {
			t.Fatalf("a refused removal queued %+v", got)
		}
	})
	// Through the door: the HTTP removal queues and wakes the drain.
	t.Run("door", func(t *testing.T) {
		fx := newInteractiveFx(t, sgAcct, "code-signin-removal")
		fx.setUser(sgOwner)
		c := signInPaul(t, fx.consoleFixture)
		status, _, body := postGated(t, fx.consoleFixture, c, fx.ts.URL+"/a/"+fx.acct+"/members/remove",
			map[string][]string{"csrf": {sessionToken(t, fx.consoleFixture, c)}, "address": {sgMember}})
		if status != 303 {
			t.Fatalf("remove = %d %s", status, body)
		}
		got := signinRevocations(t, fx.st)
		if len(got) != 1 || !sameRemoval(got[0], signinRemovalWant(t, fx.st, sgMember)) {
			t.Fatalf("the door queued %+v", got)
		}
	})
}

func TestSigninDeleteAccountQueues(t *testing.T) {
	fx := newSigninStoreFx(t)
	if err := fx.st.DeleteAccount(sgAcct, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := signinRevocations(t, fx.st)
	if len(got) != 1 || !sameRemoval(got[0], signinRevocationRow{Account: sgAcct, Sqid: "bah", All: true}) {
		t.Fatalf("DeleteAccount queued %+v, want one account-wide row", got)
	}
}

func TestSigninReapDeletesGatesKeepsLists(t *testing.T) {
	fx := newSigninStoreFx(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(sgAcct, "shop", sgOwner, now); err != nil {
		t.Fatal(err)
	}
	putSigninGate(t, fx.st, sgAcct, "shop", "on", 1, 1, strings.Repeat("a", 32))
	putSigninGate(t, fx.st, 1, "kass", "on", 1, 1, strings.Repeat("b", 32)) // another account's
	if _, err := fx.st.db.Exec(`INSERT INTO signin_lists (account_id, sqid, revision, published_at) VALUES (?, 'bah', 4, ?)`, sgAcct, now.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.Exec(`INSERT INTO signin_revocations (account_id, sqid, subject, removed_at, at) VALUES (?, 'bah', ?, ?, ?)`,
		sgAcct, strings.Repeat("d", 64), now.Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.ReapAccount(sgAcct, now); err != nil {
		t.Fatal(err)
	}
	if n := signinCount(t, fx.st, `SELECT COUNT(*) FROM signin_gates WHERE account_id = ?`, sgAcct); n != 0 {
		t.Errorf("reap left %d gate rows", n)
	}
	if n := signinCount(t, fx.st, `SELECT COUNT(*) FROM signin_gates WHERE account_id = 1`); n != 1 {
		t.Errorf("reap touched another account's gate")
	}
	if n := signinCount(t, fx.st, `SELECT COUNT(*) FROM signin_lists WHERE account_id = ?`, sgAcct); n != 1 {
		t.Errorf("reap deleted the account's list row")
	}
	got := signinRevocations(t, fx.st)
	if len(got) != 2 || got[0].Subject != strings.Repeat("d", 64) ||
		!sameRemoval(got[1], signinRevocationRow{Account: sgAcct, Sqid: "bah", All: true}) {
		t.Fatalf("revocations after reap %+v, want the old row kept and one account-wide row queued", got)
	}
}

func TestSigninPurgeDeletesGateRow(t *testing.T) {
	fx := newSigninStoreFx(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(sgAcct, "shop", sgOwner, now); err != nil {
		t.Fatal(err)
	}
	putSigninGate(t, fx.st, sgAcct, "shop", "on", 2, 2, strings.Repeat("a", 32))
	putSigninGate(t, fx.st, sgAcct, "blog", "on", 1, 1, strings.Repeat("b", 32))
	if _, err := fx.st.db.Exec(`UPDATE apps SET deleted_at = ? WHERE account_id = ? AND app = 'shop'`, now.Unix(), sgAcct); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(sgAcct, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(sgAcct, "shop", sgOwner, now); err != nil {
		t.Fatal(err)
	}
	if n := signinCount(t, fx.st, `SELECT COUNT(*) FROM signin_gates WHERE account_id = ? AND app = 'shop'`, sgAcct); n != 0 {
		t.Fatalf("the recreated shop starts with %d gate rows, want none", n)
	}
	if n := signinCount(t, fx.st, `SELECT COUNT(*) FROM signin_gates WHERE account_id = ? AND app = 'blog'`, sgAcct); n != 1 {
		t.Fatal("the purge deleted another app's gate")
	}
}

// TestSigninOneMembershipDeletePath: spec §6.2's guard. The one per-address
// membership delete is removeMembershipRowsTx, and the account-wide ones are
// ReapAccount and DeleteAccount; each queues a sign-in revocation in its
// own transaction. Any other DELETE FROM memberships fails here.
func TestSigninOneMembershipDeletePath(t *testing.T) {
	allowed := map[string]bool{"removeMembershipRowsTx": true, "ReapAccount": true, "DeleteAccount": true}
	var found []string
	for _, dir := range []string{".", "../../cmd/console"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(bytes.ToLower(src), []byte("memberships")) {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				deletes, queues := false, false
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.BasicLit:
						if n.Kind == token.STRING {
							v, _ := strconv.Unquote(n.Value)
							if strings.Contains(strings.Join(strings.Fields(strings.ToLower(v)), " "), "delete from memberships") {
								deletes = true
							}
						}
					case *ast.CallExpr:
						if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "queueSigninRevocationTx" {
							queues = true
						}
					}
					return true
				})
				if !deletes {
					continue
				}
				found = append(found, fd.Name.Name)
				if !allowed[fd.Name.Name] {
					t.Errorf("%s: %s deletes memberships; removeMembershipRowsTx is the one per-address delete", name, fd.Name.Name)
				}
				if !queues {
					t.Errorf("%s: %s deletes memberships without queueing a sign-in revocation", name, fd.Name.Name)
				}
			}
		}
	}
	slices.Sort(found)
	if want := []string{"DeleteAccount", "ReapAccount", "removeMembershipRowsTx"}; !slices.Equal(found, want) {
		t.Fatalf("membership deletes in %v, want %v", found, want)
	}
}

func TestSigninSettledAt(t *testing.T) {
	clock := useLifetimesClock(t)
	fx := newSigninStoreFx(t)
	settled := func(op string) int64 {
		t.Helper()
		var at int64
		if err := fx.st.db.QueryRow(`SELECT settled_at FROM record_retirements WHERE op_id = ?`, op).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	for _, op := range []string{"r1", "r2", "r3"} {
		if err := fx.st.BeginRetirement(Retirement{OpID: op, Kind: retireNormal, Account: "bah", App: "shop", Host: op + ".example.com", Incarnation: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if at := settled("r1"); at != 0 {
		t.Fatalf("a pending row has settled_at %d, want 0", at)
	}
	clock.Advance(time.Minute)
	if err := fx.st.SetRetirementState("r1", lifetimeCommitted); err != nil {
		t.Fatal(err)
	}
	if at := settled("r1"); at != clock.Now().Unix() {
		t.Fatalf("settled_at %d, want the lifetimes clock's %d", at, clock.Now().Unix())
	}
	// A refused move leaves it alone.
	clock.Advance(time.Minute)
	if err := fx.st.SetRetirementState("r1", lifetimeVoid); err == nil {
		t.Fatal("a settled row moved again")
	}
	if at := settled("r1"); at != clock.Now().Add(-time.Minute).Unix() {
		t.Fatalf("a refused move rewrote settled_at to %d", at)
	}
	// The other intent tables have no such column and still settle.
	if err := fx.st.BeginAllocation(Allocation{OpID: "a1", Account: "bah", App: "shop", Host: "a.example.com", Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetAllocationState("a1", lifetimeCommitted); err != nil {
		t.Fatal(err)
	}
	// Backfill: a row an older binary settled (settled_at 0) gets the
	// migration's own time, an upper bound; a pending row stays 0.
	if _, err := fx.st.db.Exec(`UPDATE record_retirements SET state = ?, settled_at = 0 WHERE op_id = 'r2'`, lifetimeCommitted); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Hour)
	fx.st.Close()
	st, err := Open(fx.path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fx.st = st
	if at := settled("r2"); at != clock.Now().Unix() {
		t.Fatalf("backfilled settled_at %d, want %d", at, clock.Now().Unix())
	}
	if at := settled("r3"); at != 0 {
		t.Fatalf("a pending row was backfilled to %d", at)
	}
	if at := settled("r1"); at != clock.Now().Add(-time.Hour-time.Minute).Unix() {
		t.Fatalf("the backfill rewrote a settled row's time to %d", at)
	}
}

func TestSigninSweeps(t *testing.T) {
	clock := useLifetimesClock(t)
	fx := newConsoleFixture(t)
	st := fx.st
	now := clock.Now()
	for _, a := range []struct {
		id      string
		expires time.Time
	}{{"old", now.Add(-time.Second)}, {"edge", now}, {"live", now.Add(time.Minute)}} {
		if _, err := st.db.Exec(`INSERT INTO signin_attempts_used (attempt, expires) VALUES (?, ?)`, a.id, a.expires.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	old := now.Add(-signinRevocationKeep - time.Second).Unix()
	recent := now.Add(-signinRevocationKeep + time.Second).Unix()
	for _, r := range []struct {
		subject string
		at      any
	}{{"stale", old}, {"recent", recent}, {"unstamped", nil}} {
		if _, err := st.db.Exec(`INSERT INTO signin_revocations (account_id, sqid, subject, removed_at, at) VALUES (1, 'bab', ?, ?, ?)`,
			r.subject, old, r.at); err != nil {
			t.Fatal(err)
		}
	}
	// One pass of each worker, as the console starts it: the first runs at
	// once; the hook ends the worker after it.
	for _, name := range []string{"SigninAttemptSweep", "SigninRevocationSweep"} {
		ctx, cancel := context.WithCancel(context.Background())
		signinSweptHook = func(string) { cancel() }
		fx.srv.RunClaimWorker(ctx, name)
		signinSweptHook = nil
	}
	var attempts []string
	rows, err := st.db.Query(`SELECT attempt FROM signin_attempts_used ORDER BY attempt`)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err = scanStrings(rows)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(attempts, []string{"edge", "live"}) {
		t.Errorf("attempts after the sweep %v, want edge and live", attempts)
	}
	var subjects []string
	for _, r := range signinRevocations(t, st) {
		subjects = append(subjects, r.Subject)
	}
	if !slices.Equal(subjects, []string{"recent", "unstamped"}) {
		t.Errorf("revocations after the sweep %v, want recent and unstamped", subjects)
	}
	for _, name := range []string{"SigninAttemptSweep", "SigninRevocationSweep"} {
		var ran bool
		for _, j := range fx.srv.jobs.Snapshot() {
			if j.Name == name && j.Runs > 0 && j.Err == "" {
				ran = true
			}
		}
		if !ran {
			t.Errorf("%s reported no clean run on the operator pages", name)
		}
	}
}

func TestSigninWorkersOffOnClaimsConsole(t *testing.T) {
	cx := newClaimCase(t)
	// serve makes the keys on a claims console too, through the gated store.
	if err := cx.st.InitSigninSecret(context.Background()); err != nil {
		t.Fatalf("InitSigninSecret on a gated store: %v", err)
	}
	if s, _ := signinKeys(t, cx.st); len(s) != 32 {
		t.Fatal("no keys on the claims console")
	}
	for name, label := range map[string]string{
		"SigninAttemptSweep":    "Sign-in attempt cleanup",     // copy id jobs.signin_attempt_sweep
		"SigninRevocationSweep": "Old member removals cleanup", // copy id jobs.signin_revocation_sweep
		"SigninDrain":           "Member removals to boxes",    // copy id jobs.signin_drain
		"SigninRenew":           "Member list renewal",         // copy id jobs.signin_renew
	} {
		if jobLabels[name] != label {
			t.Errorf("%s label %q, want %q", name, jobLabels[name], label)
		}
		var logs strings.Builder
		restore := captureLogTo(&logs)
		done := make(chan struct{})
		go func() {
			defer close(done)
			cx.srv.RunClaimWorker(context.Background(), name)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not return at once on a host-claim console", name)
		}
		restore()
		if want := "console: " + label + ": " + claimSigninUnsupportedMsg; !strings.Contains(logs.String(), want) {
			t.Errorf("%s logged %q, want %q", name, logs.String(), want)
		}
	}
}

func TestSigninPredicates(t *testing.T) {
	fx := newSigninStoreFx(t)
	cases := []struct {
		app, state, cause   string
		gen, done           int64
		protected, issuable bool
	}{
		{"on-done", "on", "", 2, 2, true, true},
		{"on-pending", "on", "", 2, 1, true, false},
		{"on-cause", "on", "a cause", 2, 2, true, false},
		{"off-pending", "off", "", 3, 2, true, false},
		{"off-done", "off", "", 3, 3, false, false},
	}
	for _, c := range cases {
		putSigninGate(t, fx.st, sgAcct, c.app, c.state, c.gen, c.done, strings.Repeat("a", 32))
		if _, err := fx.st.db.Exec(`UPDATE signin_gates SET cause = ? WHERE app = ?`, c.cause, c.app); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range cases {
		var p, i bool
		if err := fx.st.db.QueryRow(`SELECT `+signinProtectedSQL+`, `+signinIssuableSQL+` FROM signin_gates WHERE app = ?`, c.app).Scan(&p, &i); err != nil {
			t.Fatal(err)
		}
		if p != c.protected || i != c.issuable {
			t.Errorf("%s: protected %v issuable %v, want %v %v", c.app, p, i, c.protected, c.issuable)
		}
	}
}

// putGatedSigninGate writes a gate row for blog under gateScope's permit,
// on a gated store.
func putGatedSigninGate(t *testing.T, s *Store) {
	t.Helper()
	err := s.withClaimSQL(gateCtx(t), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		_, err := v.db.Exec(`INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (7, 'blog', 'blog.bah.oncarlos.com', 'on', 1, ?, 1, 'p@x', 1)`, strings.Repeat("a", 32))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestSigninClaimPurgeDeletesGateRow: the claims-mode purge
// (PurgeClaimAppRow) deletes the app's gate row under its purge permit, so
// an app recreated under the name starts with none.
func TestSigninClaimPurgeDeletesGateRow(t *testing.T) {
	s := openGatedStore(t)
	seedTerminalWorld(t, s)
	putGatedSigninGate(t, s)
	err := s.withClaimSQL(gateCtx(t), []claimSQLScope{scopeMode(gateScope, claimModePurge)}, allowAllClaimSQL, func(v *Store) error {
		if err := v.BindClaimAppOperation(gateAcct, "blog", "app-A", "purge-1", 9); err != nil {
			return err
		}
		if err := v.MarkClaimAppRetired(gateAcct, "blog", "app-A", time.Unix(1000, 0)); err != nil {
			return err
		}
		return v.PurgeClaimAppRow(gateCtx(t), gateAcct, "blog", "app-A", "purge-1")
	})
	if err != nil {
		t.Fatalf("claim purge: %v", err)
	}
	if n := countWhere(t, s, "signin_gates", "account_id = 7 AND app = 'blog'"); n != 0 {
		t.Fatalf("the claim purge left %d gate rows", n)
	}
	recreated := claimSQLScope{AccountID: gateAcct, App: "blog", AppID: "app-B", Mode: claimModeEffect}
	err = s.withClaimSQL(gateCtx(t), []claimSQLScope{recreated}, allowAllClaimSQL, func(v *Store) error {
		if _, err := v.CreateAppIn(gateAcct, "blog", "p@x", time.Now()); err != nil {
			return err
		}
		return v.BindClaimAppIdentity(gateAcct, "blog", "app-B")
	})
	if err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if n := countWhere(t, s, "signin_gates", "account_id = 7 AND app = 'blog'"); n != 0 {
		t.Fatalf("the recreated blog has %d gate rows, want none", n)
	}
}

// TestSigninEveryAppDeleteForgetsGate: every production delete of an apps
// row also forgets its sign-in gate: it calls forgetAppTx, or deletes
// from signin_gates itself.
func TestSigninEveryAppDeleteForgetsGate(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	norm := func(v string) string { return strings.Join(strings.Fields(strings.ToLower(v)), " ") }
	var found int
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			var deletesApp, forgets bool
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if n.Kind == token.STRING {
						v, _ := strconv.Unquote(n.Value)
						deletesApp = deletesApp || strings.Contains(norm(v), "delete from apps ")
						forgets = forgets || strings.Contains(norm(v), "delete from signin_gates ")
					}
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "forgetAppTx" {
						forgets = true
					}
				}
				return true
			})
			if !deletesApp {
				continue
			}
			found++
			if !forgets {
				what := "a declaration"
				if fd, ok := d.(*ast.FuncDecl); ok {
					what = fd.Name.Name
				}
				t.Errorf("%s: %s deletes an apps row without forgetAppTx or a signin_gates delete", name, what)
			}
		}
	}
	if found < 5 {
		t.Fatalf("found %d apps-row deletes; the scan no longer sees them", found)
	}
}

// TestSigninKeyLossOnClaimsConsoleRefusesStart: on a host-claim console,
// lost keys with gate rows present stop the start with the cause and the
// remedy, and change nothing.
func TestSigninKeyLossOnClaimsConsoleRefusesStart(t *testing.T) {
	s := openGatedStore(t)
	seedGateApp(t, s)
	putGatedSigninGate(t, s)
	err := s.InitSigninSecret(gateCtx(t))
	if !errors.Is(err, errSigninKeyLostOnClaims) {
		t.Fatalf("InitSigninSecret = %v, want errSigninKeyLostOnClaims", err)
	}
	if !strings.Contains(err.Error(), "start this console once in the lifetimes mode") {
		t.Fatalf("the refusal %q names no remedy", err)
	}
	if s, _ := signinKeys(t, s); s != nil {
		t.Fatal("a refused start inserted keys")
	}
	if n := countWhere(t, s, "signin_gates", "gen = 1"); n != 1 {
		t.Fatal("a refused start moved the gate")
	}
	if n := countWhere(t, s, "signin_revocations", "1 = 1"); n != 0 {
		t.Fatal("a refused start queued a cutoff")
	}
	// A finished off is no reason to refuse: there is nothing to move.
	if err := s.withClaimSQL(gateCtx(t), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		_, err := v.db.Exec(`UPDATE signin_gates SET state = 'off' WHERE account_id = 7 AND app = 'blog'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.InitSigninSecret(gateCtx(t)); err != nil {
		t.Fatalf("with the gate off and finished the start = %v", err)
	}
}
