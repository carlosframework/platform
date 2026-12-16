package console

// Nothing that purges, trashes or retires on its own authority touches an app
// whose sign-in gate is protected (#852, spec §4, "Deletion and retirement
// paths"). The doors' refusals are signin_lock_test.go's and
// signin_doors_test.go's.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// wholeBucket is every object of st, by key.
func wholeBucket(t *testing.T, st release.Store) map[string]string {
	t.Helper()
	keys, err := st.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, k := range keys {
		body, _, err := st.Get(context.Background(), k)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = string(body)
	}
	return out
}

// wantSameBucket fails with the keys that changed.
func wantSameBucket(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	if maps.Equal(before, after) {
		return
	}
	for k, v := range before {
		if w, ok := after[k]; !ok {
			t.Errorf("%s: %s was deleted", what, k)
		} else if w != v {
			t.Errorf("%s: %s was rewritten", what, k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("%s: %s was written", what, k)
		}
	}
	t.FailNow()
}

// TestSigninTrashSweepKeepsProtectedApp: a trash marker written straight to
// the bucket, past its cooloff, on an app whose gate is protected. The hourly
// sweep leaves everything: every object and the marker, the app's row and its
// media jobs, with nothing begun in SQL, whichever record mode the console
// runs in. Once the gate is off and finished the same sweep goes ahead.
func TestSigninTrashSweepKeepsProtectedApp(t *testing.T) {
	for _, c := range []struct {
		mode  string
		media bool // live media jobs, which the purge retires first and waits for
	}{{"lifetimes", false}, {"lifetimes", true}, {"legacy", false}, {"legacy", true}} {
		t.Run(fmt.Sprintf("%s/media=%v", c.mode, c.media), func(t *testing.T) {
			fx := newSigninFx(t, signinFxOpts{})
			m := armMedia(fx.consoleFixture)
			ctx := context.Background()
			if c.mode == "lifetimes" {
				ctx = onCtx(t, fx.srv)
			}
			now := time.Now()
			if _, err := fx.rel.Put(ctx, "apps/"+fx.acct+"/"+fx.app+"/channels/edge.json", []byte(`{}`), ""); err != nil {
				t.Fatal(err)
			}
			if err := release.TrashApp(ctx, fx.rel, fx.acct, fx.app, "headless", now.Add(-release.TrashCooloff-time.Hour)); err != nil {
				t.Fatal(err)
			}
			arn := ""
			if c.media {
				arn = m.seedQueuedAndRunning(t, fx.acct, fx.app)
			}
			jobs := func() []mediaRow {
				return append(readMediaRows(t, fx.consoleFixture, fx.acct, fx.app, "q1"), readMediaRows(t, fx.consoleFixture, fx.acct, fx.app, "r1")...)
			}
			before, rows := wholeBucket(t, fx.rel), jobs()
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			for _, g := range signinProtectedStates {
				setSigninGate(t, fx.st, fx.acctID, fx.app, g.state, g.gen, g.done)
				fx.srv.trashSweep(ctx, now)
				now = now.Add(trashSweepEvery)
				wantSameBucket(t, g.name, before, wholeBucket(t, fx.rel))
				if got := jobs(); !slices.Equal(got, rows) || c.media && m.stopped(arn) {
					t.Fatalf("%s: the media jobs changed: %+v, want %+v", g.name, got, rows)
				}
				if p := pendingOps(t, fx.st); len(p) != 0 {
					t.Fatalf("%s: the sweep began %v", g.name, p)
				}
				if life, err := fx.st.AppLife(fx.acctID, fx.app); err != nil || life == nil || life.Trashed() {
					t.Fatalf("%s: the app's row is %+v, %v", g.name, life, err)
				}
			}
			if want := "trash sweep: " + fx.acct + "/" + fx.app + " has a sign-in gate; not purging it"; !strings.Contains(logs.String(), want) {
				t.Errorf("log %q, want %q", logs.String(), want)
			}

			setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 2)
			fx.srv.trashSweep(ctx, now)
			if c.media {
				m.wantRetiredPair(t, fx.acct, fx.app, arn)
			} else if maps.Equal(before, wholeBucket(t, fx.rel)) {
				t.Fatal("with the gate off the sweep did nothing")
			}
		})
	}
}

// TestSigninPurgeStepsRefuseProtected: the purges below the doors and the
// passes refuse on their own, before their first write: the lifetimes purge
// under any caller, and a demo's retirement.
func TestSigninPurgeStepsRefuseProtected(t *testing.T) {
	t.Run("lifetimes purge", func(t *testing.T) {
		fx := newSigninFx(t, signinFxOpts{})
		ctx := onCtx(t, fx.srv)
		if err := release.TrashApp(ctx, fx.rel, fx.acct, fx.app, "headless", time.Now()); err != nil {
			t.Fatal(err)
		}
		setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 1, 1)
		before := wholeBucket(t, fx.rel)
		if err := fx.srv.purgeAppWithLifetimes(ctx, testSigninHold(fx.srv), fx.acct, fx.app, time.Time{}, time.Now()); !errors.Is(err, ErrSigninProtected) {
			t.Errorf("the purge = %v, want ErrSigninProtected", err)
		}
		wantSameBucket(t, "lifetimes purge", before, wholeBucket(t, fx.rel))
		if p := pendingOps(t, fx.st); len(p) != 0 {
			t.Fatalf("the purge began %v", p)
		}
	})
	t.Run("demo retirement", func(t *testing.T) {
		s, d, _, _ := demoPublishFixture(t)
		setSigninGate(t, s.store, d.AccountID, d.App, "on", 1, 1)
		before := wholeBucket(t, s.cfg.Releases)
		unlock := s.lockApp(d.AccountSqid, d.App)
		err := s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "operator")
		unlock()
		if !errors.Is(err, ErrSigninProtected) {
			t.Errorf("the retirement = %v, want ErrSigninProtected", err)
		}
		wantSameBucket(t, "demo retirement", before, wholeBucket(t, s.cfg.Releases))
		if got, err := s.store.demoByID(t.Context(), d.ID); err != nil || got.State != d.State {
			t.Fatalf("the demo is %+v, %v, want it as it was", got, err)
		}
	})
}

// TestSigninClaimPurgeWaitsForTheGate: a console switched to host claims with
// a gate still on serves nothing that could clear it (spec §22 item 5), and
// its claim chain leaves the app alone: an automatic purge is not reserved,
// one already reserved goes no further, and recovery finishes no retirement.
// Each answers ErrPending, so a sweep goes on to the next app.
func TestSigninClaimPurgeWaitsForTheGate(t *testing.T) {
	cx := newClaimCase(t)
	cx.purgeWorld(t)
	ctx := t.Context()
	a, err := hostops.ReadCanonicalAdmission(ctx, cx.rel, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	gate := func(state string, gen, done int) {
		t.Helper()
		scope := claimSQLScope{AccountID: OpsAccountID, App: "titogo", AppID: a.Value.AppID, Mode: claimModeEffect}
		if err := cx.st.withClaimSQL(gateCtx(t), []claimSQLScope{scope}, allowAllClaimSQL, func(st *Store) error {
			_, err := st.db.Exec(`INSERT OR REPLACE INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (?, 'titogo', 'titogo.bab.oncarlos.com', ?, ?, 'gid-test', ?, 'paul@keymail.dev', 1)`, OpsAccountID, state, gen, done)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	waits := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, hostops.ErrPending) || !errors.Is(err, ErrSigninProtected) {
			t.Errorf("%s = %v, want ErrPending for the gate", what, err)
		}
	}
	p := cx.srv.cfg.ClaimPurge

	gate("on", 1, 1)
	before := wholeBucket(t, cx.rel)
	id, err := p.Request(ctx, "bab", "titogo", "gated", "owner", claimFxOwner)
	waits("the purge request", err)
	if id != "" {
		t.Errorf("the refused request answered the purge %q", id)
	}
	waits("the retirement", cx.srv.retireClaimHostRecord(ctx, provision.RetireRef{Account: "bab", App: "titogo", Host: "titogo.example.com", Family: "instance", By: "console-recovery"}))
	wantSameBucket(t, "refused", before, wholeBucket(t, cx.rel))

	gate("off", 2, 2)
	if id, err = p.Request(ctx, "bab", "titogo", "gated", "owner", claimFxOwner); id != "gated" || err != nil && !errors.Is(err, hostops.ErrPending) {
		t.Fatalf("the request with the gate off = %q, %v", id, err)
	}
	cx.publishPurgeCensus(t, id)
	gate("on", 3, 3)
	before = wholeBucket(t, cx.rel)
	waits("the reserved purge", p.Resume(ctx, "bab", "titogo", id, a.Value.AppID))
	wantSameBucket(t, "resumed", before, wholeBucket(t, cx.rel))
}

// claimSecondStore is a second console's database over cx's bucket, as
// TestMaterializeClaimPurgeReplaysAfterRecreationOnLaggingConsole builds its
// two: the account, and titogo's row bound to the same
// incarnation. It has no signin_gates row: only the console that set a gate
// has one.
func claimSecondStore(t *testing.T, cx *claimCase, appID string) *Store {
	t.Helper()
	st := openGatedStore(t)
	if _, err := st.EnsureAccount(OpsAccountID, release.OpsAccount, "Ops", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.withClaimSQL(gateCtx(t), []claimSQLScope{{AccountID: OpsAccountID, App: "titogo", AppID: appID, Mode: claimModeEffect}}, allowAllClaimSQL, func(v *Store) error {
		if _, err := v.CreateAppIn(OpsAccountID, "titogo", claimFxOwner, time.Now()); err != nil {
			return err
		}
		return v.BindClaimAppIdentity(OpsAccountID, "titogo", appID)
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestSigninClaimRecoveryOnSecondConsole: consoles that share a bucket have a
// database each, and only the one that set a gate has its row. The app's
// record carries signin, so a second console refuses on that: it requests no
// purge, takes no phase of one already reserved any further, finishes no
// retirement and projects no trash. A record it cannot read refuses as well.
func TestSigninClaimRecoveryOnSecondConsole(t *testing.T) {
	cx := newClaimCase(t)
	claimWorldInstance(t, cx)
	cx.purgeWorld(t)
	ctx := t.Context()
	a, err := hostops.ReadCanonicalAdmission(ctx, cx.rel, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	second := claimSecondStore(t, cx, a.Value.AppID)
	cx.srv.store = second
	if p, err := second.signinProtectedBySqid(ctx, "bab", "titogo"); err != nil || p {
		t.Fatalf("fixture: the second store has a gate row (%v, %v)", p, err)
	}
	keys, err := cx.rel.List(ctx, provision.RecordsPrefix("bab", "titogo"))
	if err != nil || len(keys) == 0 {
		t.Fatalf("fixture: titogo's records are %v, %v", keys, err)
	}
	key := keys[0]
	plain, _, err := cx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	// Below WriteRecord, which would refuse: the record as the gate's own
	// console left it, one cut short, and one that is null.
	write := func(body []byte) {
		t.Helper()
		_, etag, err := cx.rel.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cx.rel.Put(ctx, key, body, etag); err != nil {
			t.Fatal(err)
		}
	}
	gated := append(bytes.Clone(bytes.TrimSuffix(bytes.TrimSpace(plain), []byte("}"))), []byte(`,"signin":{"console":"https://console.test","gen":1,"gid":"0123456789abcdef0123456789abcdef"}}`)...)
	p := cx.srv.cfg.ClaimPurge
	host := strings.TrimSuffix(strings.TrimPrefix(key, provision.RecordsPrefix("bab", "titogo")), ".json")
	refuses := func(what string, run func() error) {
		t.Helper()
		for _, body := range [][]byte{gated, plain[:len(plain)/2], []byte("null")} {
			write(body)
			before := wholeBucket(t, cx.rel)
			err := run()
			if !errors.Is(err, hostops.ErrPending) || bytes.Equal(body, gated) && !errors.Is(err, ErrSigninProtected) {
				t.Errorf("%s over %.200q = %v, want ErrPending for the gate", what, body, err)
			}
			wantSameBucket(t, what, before, wholeBucket(t, cx.rel))
		}
		write(plain)
	}

	refuses("the purge request", func() error {
		_, err := p.Request(ctx, "bab", "titogo", "gated", "owner", claimFxOwner)
		return err
	})
	refuses("the retirement", func() error {
		return cx.srv.retireClaimHostRecord(ctx, provision.RetireRef{Account: "bab", App: "titogo", Host: host, Family: "instance", By: "console-recovery"})
	})
	write(gated)
	if err := MaterializeApps(ctx, cx.rel, second, true); err != nil {
		t.Fatal(err)
	}
	if trashed, err := second.HasTrashedAppIn(OpsAccountID, "titogo"); err != nil || trashed {
		t.Fatalf("the second console trashed the gated app's row: %v %v", trashed, err)
	}
	write(plain)

	id, err := p.Request(ctx, "bab", "titogo", "gated", "owner", claimFxOwner)
	if id != "gated" || err != nil && !errors.Is(err, hostops.ErrPending) {
		t.Fatalf("the request over a plain record = %q, %v", id, err)
	}
	cx.publishPurgeCensus(t, id)
	resume := func() error { return p.Resume(ctx, "bab", "titogo", id, a.Value.AppID) }
	journal := func() (hostops.PurgeJournal, string) {
		t.Helper()
		j, tag, err := hostops.ReadPurgeJournal(ctx, cx.rel, "bab", "titogo", id, a.Value.AppID)
		if err != nil {
			t.Fatal(err)
		}
		return j, tag
	}
	for _, phase := range []string{"reserved", "adopted"} {
		if j, _ := journal(); j.Phase != phase {
			t.Fatalf("fixture: the purge is %s, want %s", j.Phase, phase)
		}
		refuses("the purge at "+phase, resume)
		if err := resume(); err != nil && !errors.Is(err, hostops.ErrPending) {
			t.Fatalf("the purge at %s over a plain record: %v", phase, err)
		}
	}
	// From "claimed" on the purge waits for boxes to prove their stop, which
	// the fixture has none to do; the journal is moved on by hand, and each
	// phase is refused before its first step.
	for _, phase := range []string{"claimed", "torn-down", "retired"} {
		if phase != "claimed" {
			j, tag := journal()
			j.Phase = phase
			body, err := json.Marshal(j)
			if err != nil {
				t.Fatal(err)
			}
			journalKey, err := hostops.PurgeKey("bab", "titogo")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cx.rel.Put(ctx, journalKey, body, tag); err != nil {
				t.Fatal(err)
			}
		}
		if j, _ := journal(); j.Phase != phase {
			t.Fatalf("fixture: the purge is %s, want %s", j.Phase, phase)
		}
		refuses("the purge at "+phase, resume)
	}
}

// TestSigninSettleLeavesProtectedRow: a marker in the bucket does not trash a
// protected app's row, nor cancel its approvals, and the absence of every
// object does not free its name: by settleApp, the judged materialisation and
// MaterializeApps alike. With the gate off and finished each does its work.
func TestSigninSettleLeavesProtectedRow(t *testing.T) {
	passes := []struct {
		name string
		run  func(t *testing.T, fx *signinFx) error
	}{
		{"settleApp", func(t *testing.T, fx *signinFx) error {
			h, unhold := fx.srv.holdSigninShape()
			defer unhold()
			defer fx.srv.lockApp(fx.acct, fx.app)()
			return fx.srv.settleApp(onCtx(t, fx.srv), h, fx.acctID, fx.acct, fx.app, time.Now(), always(true))
		}},
		{"materializeAppsJudged", func(t *testing.T, fx *signinFx) error { return fx.srv.materializeAppsJudged(onCtx(t, fx.srv)) }},
		{"MaterializeApps", func(t *testing.T, fx *signinFx) error { return MaterializeApps(t.Context(), fx.rel, fx.st) }},
	}
	for _, p := range passes {
		t.Run(p.name, func(t *testing.T) {
			fx := newSigninFx(t, signinFxOpts{})
			ctx := t.Context()
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			if _, err := fx.st.db.ExecContext(ctx, `INSERT INTO session_approvals
(id_hash, kind, user_code, account_id, app, lifetime, requester, cli_token_hash, created_at, expires_at, state)
SELECT 'live', 'session', 'CODE', account_id, app, lifetime, ?, 'tok', ?, ?, ? FROM apps WHERE account_id = ? AND app = ?`,
				fx.member, time.Now().Unix(), time.Now().Add(time.Hour).Unix(), approvalPending, fx.acctID, fx.app); err != nil {
				t.Fatal(err)
			}
			row := func() (life *AppLife, approval string) {
				t.Helper()
				life, err := fx.st.AppLife(fx.acctID, fx.app)
				if err != nil {
					t.Fatal(err)
				}
				if err := fx.st.db.QueryRowContext(ctx, `SELECT state FROM session_approvals WHERE id_hash = 'live'`).Scan(&approval); err != nil {
					t.Fatal(err)
				}
				return life, approval
			}
			run := func() {
				t.Helper()
				if err := p.run(t, fx); err != nil {
					t.Fatal(err)
				}
			}
			if err := release.TrashApp(ctx, fx.rel, fx.acct, fx.app, "headless", time.Now()); err != nil {
				t.Fatal(err)
			}
			for _, g := range signinProtectedStates {
				setSigninGate(t, fx.st, fx.acctID, fx.app, g.state, g.gen, g.done)
				run()
				if life, approval := row(); life == nil || life.Trashed() || approval != approvalPending {
					t.Fatalf("%s: the row is %+v, its approval %s", g.name, life, approval)
				}
			}
			if want := fx.acct + "/" + fx.app + " has a trash marker in the bucket and a sign-in gate"; !strings.Contains(logs.String(), want) {
				t.Errorf("log %q, want %q", logs.String(), want)
			}
			setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 2)
			run()
			if life, approval := row(); life == nil || !life.Trashed() || approval == approvalPending {
				t.Fatalf("with the gate off the row is %+v, its approval %s: want it trashed", life, approval)
			}

			// The row trashed, its gate protected, and nothing of the app
			// left in a bucket that holds other apps.
			setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 3, 3)
			keys, err := fx.rel.List(ctx, release.AppPrefix(fx.acct, fx.app))
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range keys {
				if err := fx.rel.Delete(ctx, k); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := fx.rel.Put(ctx, "apps/"+fx.acct+"/other/channels/edge.json", []byte(`{}`), ""); err != nil {
				t.Fatal(err)
			}
			run()
			if life, _ := row(); life == nil {
				t.Fatal("the protected app's name was freed")
			}
			setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 4, 4)
			run()
			if life, _ := row(); life != nil {
				t.Fatalf("with the gate off the row is %+v, want the name freed", life)
			}
		})
	}
}

// signinDestroyers are the calls that trash or purge an app, or reserve the
// claim chain's purge of one; signinAskers are the checks one of which comes
// first in the same function.
var (
	signinDestroyers = []string{"TrashApp", "PurgeApp", "PurgeAppIfTrashedAt", "PurgeAppExcept", "purgeAppWithLifetimes",
		"mediaPurgeRetire", "ReservePurge", "BeginPurge", "DeletePurgeSweep"}
	signinAskers = []string{"signinGuard", "signinClaimGuard", "refuseIfSigninProtected", "expirySkipsSignin", "signinDoorJSON", "readJSONUnderSignin"}
)

// TestSigninEveryPurgeAsksTheGate: every function of this package that trashes
// or purges an app asks about its sign-in gate before its first such call,
// and the functions are pinned, so a new one is read and not slipped in.
func TestSigninEveryPurgeAsksTheGate(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var sites []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			var asked, destroyed token.Pos
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch c := callName(call); {
				case slices.Contains(signinAskers, c) && asked == 0:
					asked = call.Pos()
				case slices.Contains(signinDestroyers, c) && destroyed == 0:
					destroyed = call.Pos()
				}
				return true
			})
			if destroyed == 0 {
				continue
			}
			sites = append(sites, name+": "+fd.Name.Name)
			if asked == 0 || asked > destroyed {
				t.Errorf("%s: %s trashes or purges an app without asking about its sign-in gate first", fset.Position(destroyed), fd.Name.Name)
			}
		}
	}
	want := []string{
		"apicli.go: handleAPITrashApp",
		"appsettings.go: handleAppDelete",
		"claim_purge.go: Request",
		"claim_purge.go: Resume",
		"demo_claim_transfer.go: finishDemoClaimAbort",
		"demo_expiry.go: retireDemoLocked",
		"expirypass.go: expireOne",
		"expirypass.go: purgeOne",
		"lifetimes_purge.go: purgeAppWithLifetimes",
		"lifetimes_purge.go: sweepTrashedApp",
		"ownership.go: handlePurgeApp",
	}
	if !slices.Equal(sites, want) {
		t.Errorf("the functions that trash or purge an app:\n got\n%s\nwant\n%s", strings.Join(sites, "\n"), strings.Join(want, "\n"))
	}
}

// TestSigninDemoPurgeKeepsAnotherAppsGate: the demo purge forgets the name's
// gate row only in the run that deletes the demo's apps row. A re-run after
// a new app took the name deletes no row, and leaves the new app's gate.
func TestSigninDemoPurgeKeepsAnotherAppsGate(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	rows := func() (n int) {
		t.Helper()
		if err := s.store.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM signin_gates WHERE account_id=? AND app=?`, d.AccountID, d.App).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	now := time.Now()
	setSigninGate(t, s.store, d.AccountID, d.App, "off", 2, 2)
	if err := s.store.TrashAppRow(d.AccountID, d.App, now); err != nil {
		t.Fatal(err)
	}
	if err := s.finishDemoPurge(t.Context(), d, now); err != nil {
		t.Fatal(err)
	}
	if rows() != 0 {
		t.Fatal("the demo purge left the app's gate row")
	}
	if _, err := s.store.CreateAppIn(d.AccountID, d.App, "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	setSigninGate(t, s.store, d.AccountID, d.App, "on", 3, 3)
	if err := s.finishDemoPurge(t.Context(), d, now); err != nil {
		t.Fatal(err)
	}
	if rows() != 1 {
		t.Fatal("a purge that deleted no row removed the new app's gate")
	}
}
