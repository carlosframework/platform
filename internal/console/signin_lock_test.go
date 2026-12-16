package console

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"

	"github.com/carlosframework/platform/internal/provision"
)

// testSigninHold is a hold for a test that calls a hold-taking function
// directly, standing in for the hold its door or pass takes first
// (holdSigninShape). It takes no lock: a test that needs the lock taken
// uses holdSigninShape itself.
func testSigninHold(s *Server) signinHold {
	return signinHold{st: s.signinShape()}
}

// signinTestHost is the record host of a gate a test writes in SQL: the
// fixture's apps domain, as set would have stored it.
func signinTestHost(accountID int64, app string) string {
	return app + "." + accountSqid(accountID) + "." + signinFxAppsDomain
}

// setSigninGate writes acct/app's signin_gates row in SQL (Task 9's tests
// insert the protected row directly; set is Task 13's).
func setSigninGate(t *testing.T, st *Store, accountID int64, app, state string, gen, doneGen int) {
	t.Helper()
	if _, err := st.db.ExecContext(context.Background(), `INSERT OR REPLACE INTO signin_gates
(account_id, app, host, state, gen, gid, done_gen, set_by, set_at) VALUES (?, ?, ?, ?, ?, 'gid-test', ?, 'paul@keymail.dev', 1)`,
		accountID, app, signinTestHost(accountID, app), state, gen, doneGen); err != nil {
		t.Fatal(err)
	}
}

// signinGateStates are the rows the protected predicate covers (on, on
// still finishing, off still finishing) and the one it does not (off,
// finished).
var signinProtectedStates = []struct {
	name      string
	state     string
	gen, done int
}{{"on", "on", 1, 1}, {"on-pending", "on", 2, 1}, {"off-pending", "off", 2, 1}}

func TestSigninProtectedPredicateReaders(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	ctx := context.Background()
	h, unhold := fx.srv.holdSigninShape()
	defer unhold()
	acct := &Account{ID: fx.acctID, Sqid: fx.acct}
	if ref := fx.srv.refuseIfSigninProtected(ctx, h, acct, fx.app); ref != nil {
		t.Fatalf("no gate row: refused %+v", ref)
	}
	for _, c := range signinProtectedStates {
		setSigninGate(t, fx.st, fx.acctID, fx.app, c.state, c.gen, c.done)
		ref := fx.srv.refuseIfSigninProtected(ctx, h, acct, fx.app)
		if ref == nil || ref.Status != http.StatusConflict || ref.Msg != signinDoorProtectedMsg {
			t.Fatalf("%s: refusal %+v", c.name, ref)
		}
		if err := fx.srv.signinGuard(ctx, h, fx.acct, fx.app); err != ErrSigninProtected {
			t.Fatalf("%s: guard %v", c.name, err)
		}
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 2)
	if ref := fx.srv.refuseIfSigninProtected(ctx, h, acct, fx.app); ref != nil {
		t.Fatalf("finished off: refused %+v", ref)
	}
	// No hold is refused, fail closed.
	if ref := fx.srv.refuseIfSigninProtected(ctx, signinHold{}, acct, fx.app); ref == nil || ref.Status != http.StatusServiceUnavailable {
		t.Fatalf("zero hold: %+v", ref)
	}
	if err := fx.srv.signinGuard(ctx, signinHold{}, fx.acct, fx.app); err != errSigninNoHold {
		t.Fatalf("zero hold guard: %v", err)
	}
}

// signinDoor is one §4 door, reached through its real handler.
type signinDoor struct {
	name string
	// api: method, path (under /api/cli) and JSON body, with the owner's
	// token. browser: path (under /a/<sqid>) and form, with the owner's
	// session; the refusal comes back as a flash on the redirect.
	method, path, body string
	form               url.Values
}

func signinDoors(fx *signinFx) []signinDoor {
	a, app, host := fx.acct, fx.app, fx.host
	inst := "/apps/" + a + "/" + app + "/instances/" + host
	return []signinDoor{
		{name: "domain attach", method: "POST", path: "/apps/" + a + "/" + app + "/domains", body: `{"host":"tickets.example.com"}`},
		{name: "path map naming the app", method: "PUT", path: "/apps/" + a + "/" + app + "/domains/tickets.example.com/paths", body: `{"paths":{}}`},
		{name: "path map targeting its host", method: "PUT", path: "/apps/" + a + "/other/domains/tickets.example.com/paths", body: `{"paths":{"shop":"` + host + `"}}`},
		{name: "instance create", method: "POST", path: "/apps/" + a + "/" + app + "/instances", body: `{"host":"two.` + fx.appsDomain + `"}`},
		{name: "instance create, import", method: "POST", path: "/apps/" + a + "/" + app + "/instances", body: `{"host":"two.` + fx.appsDomain + `","import":{"kind":"sqlite","bytes":1,"sha256":"00"}}`},
		{name: "sidecar create", method: "POST", path: "/apps/" + a + "/" + app + "/sidecars", body: `{"name":"worker"}`},
		{name: "instance delete", method: "DELETE", path: inst},
		{name: "app placement", method: "POST", path: "/apps/" + a + "/" + app + "/place", body: `{"target":""}`},
		{name: "domain placements", method: "PUT", path: "/apps/" + a + "/" + app + "/domains/tickets.example.com/placements", body: `{"placements":[]}`},
		{name: "replication (copies)", method: "PUT", path: "/apps/" + a + "/" + app + "/copies", body: `{"copies":2}`},
		{name: "instance PATCH addrs", method: "PATCH", path: inst, body: `{"addrs":["127.0.0.1:9"]}`},
		{name: "instance PATCH password", method: "PATCH", path: inst, body: `{"gate":"correct horse battery staple"}`},
		{name: "instance PATCH password off", method: "PATCH", path: inst, body: `{"gate":""}`},
		{name: "share create", method: "POST", path: "/shares/" + a, body: `{"name":"` + app + `"}`},
		{name: "trash", method: "POST", path: "/apps/" + a + "/" + app + "/delete", body: `{}`},
		{name: "app TTL", method: "POST", path: "/apps/" + a + "/" + app + "/ttl", body: `{"ttl_seconds":3600}`},
		{name: "browser rename", path: "/apps/" + app + "/rename", form: url.Values{"to": {"shop2"}}},
		{name: "browser account move", path: "/apps/" + app + "/move", form: url.Values{"to": {"kqm"}}},
		{name: "browser trash", path: "/apps/" + app + "/delete", form: url.Values{"confirm": {app}}},
		{name: "browser purge", path: "/trash/delete", form: url.Values{"app": {app}, "confirm": {app}}},
		{name: "browser password", path: "/apps/" + app + "/gate", form: url.Values{"host": {host}, "action": {"set"}, "password": {"correct horse battery staple"}}},
		{name: "browser domain attach", path: "/apps/" + app + "/domains/attach", form: url.Values{"host": {"tickets.example.com"}}},
		{name: "browser placement", path: "/apps/" + app + "/place", form: url.Values{"target": {""}}},
	}
}

// newSigninDoorsFx is newSigninFx with what the doors read first: a tunnel
// host (shares), the app's instance and sidecar manifests, and a second
// app, other, whose path map can target shop's host.
func newSigninDoorsFx(t *testing.T) *signinFx {
	t.Helper()
	fx := newSigninFx(t, signinFxOpts{Tweak: func(c *Config) { c.TunnelHost = "tunnel." + signinFxAppsDomain }})
	if _, err := fx.st.CreateAppIn(fx.acctID, "other", fx.owner, fx.clock.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := provision.PutManifest(ctx, fx.rel, fx.acct, fx.app, provision.Manifest{Schema: 1, App: fx.app, Domain: fx.appsDomain, Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutSidecarManifest(ctx, fx.rel, fx.acct, fx.app, provision.SidecarManifest{Schema: 1, App: fx.app, Channel: "stable", Args: []string{"run"}}); err != nil {
		t.Fatal(err)
	}
	fx.setUser(fx.owner)
	return fx
}

// TestSigninEveryDoorRefusesWhileProtected: every §4 door, through its
// real handler, refuses a protected app with 409 "turn the sign-in gate
// off first" (copy id door.protected), and none does once the gate is off
// and finished. The legacy gate-pass door is Task 13's.
func TestSigninEveryDoorRefusesWhileProtected(t *testing.T) {
	fx := newSigninDoorsFx(t)
	c := signInPaul(t, fx.consoleFixture)
	csrf := sessionToken(t, fx.consoleFixture, c)
	token := cliToken(t, fx.consoleFixture, fx.owner, "code-signin-doors-owner")
	call := func(d signinDoor) (int, string) {
		t.Helper()
		if d.form == nil {
			code, _, body := rawReq(t, d.method, fx.ts.URL+"/api/cli"+d.path, token, d.body)
			return code, body
		}
		form := url.Values{"csrf": {csrf}}
		for k, v := range d.form {
			form[k] = v
		}
		code, loc, body := postForm(t, c, fx.ts.URL+"/a/"+fx.acct+d.path, form)
		if code == http.StatusSeeOther && strings.HasPrefix(loc, "/") {
			_, _, body = get(t, c, fx.ts.URL+loc)
		} else if loc != "" {
			body = "redirected to " + loc
		}
		return code, body
	}
	for _, st := range signinProtectedStates {
		setSigninGate(t, fx.st, fx.acctID, fx.app, st.state, st.gen, st.done)
		for _, d := range signinDoors(fx) {
			code, body := call(d)
			if !strings.Contains(body, signinDoorProtectedMsg) {
				t.Errorf("%s, gate %s: %d %s, want the refusal %q", d.name, st.name, code, body, signinDoorProtectedMsg)
				continue
			}
			if d.form == nil && code != http.StatusConflict {
				t.Errorf("%s, gate %s: status %d, want 409", d.name, st.name, code)
			}
		}
	}
	// A PATCH that changes neither the addresses nor the password is not
	// refused; nor is any door once the gate is off and finished.
	if code, body := call(signinDoor{method: "PATCH", path: "/apps/" + fx.acct + "/" + fx.app + "/instances/" + fx.host, body: `{"steering":"latency"}`}); strings.Contains(body, signinDoorProtectedMsg) {
		t.Fatalf("a steering PATCH was refused: %d %s", code, body)
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 2)
	for _, d := range signinDoors(fx) {
		if code, body := call(d); strings.Contains(body, signinDoorProtectedMsg) {
			t.Errorf("%s with the gate off: %d %s", d.name, code, body)
		}
	}
}

// TestSigninMoveAppRefusedInTx: MoveApp refuses a protected app inside its
// transaction, for `console migrate-app` and the browser move door alike,
// and the app stays in its account.
func TestSigninMoveAppRefusedInTx(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	const dest = int64(8)
	if err := fx.st.CreateAccount(dest, "bak", "Dest", fx.owner, fx.clock.Now()); err != nil {
		t.Fatal(err)
	}
	for _, c := range signinProtectedStates {
		setSigninGate(t, fx.st, fx.acctID, fx.app, c.state, c.gen, c.done)
		if err := fx.st.MoveApp(fx.app, fx.acctID, dest); err != ErrSigninProtected {
			t.Fatalf("%s: MoveApp = %v, want ErrSigninProtected", c.name, err)
		}
		if has, err := fx.st.HasAppIn(fx.acctID, fx.app); err != nil || !has {
			t.Fatalf("%s: the app left its account: %v %v", c.name, has, err)
		}
	}
	// Through the move door: refused under its hold, the record unmoved.
	setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 1, 1)
	fx.setUser(fx.owner)
	c := signInPaul(t, fx.consoleFixture)
	code, loc, _ := postForm(t, c, fx.ts.URL+"/a/"+fx.acct+"/apps/"+fx.app+"/move",
		url.Values{"csrf": {sessionToken(t, fx.consoleFixture, c)}})
	if code != http.StatusSeeOther {
		t.Fatalf("move door = %d", code)
	}
	if _, _, body := get(t, c, fx.ts.URL+loc); !strings.Contains(body, signinDoorProtectedMsg) {
		t.Fatalf("move door flash: %s", body)
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 2)
	if err := fx.st.MoveApp(fx.app, fx.acctID, dest); err != nil {
		t.Fatalf("MoveApp with the gate off: %v", err)
	}
}

// signinLockWatch sees every lock through lifetimeLockHook, per goroutine,
// and records a breach of spec §4.3's first rule: the shape lock's shared
// side waited for while the same goroutine holds any other lock.
type signinLockWatch struct {
	mu   sync.Mutex
	held map[string][]string
	seq  []string // "<goroutine> <kind> <key>" as each lock is held
	errs []string
}

func watchSigninLocks(t *testing.T) *signinLockWatch {
	t.Helper()
	w := &signinLockWatch{held: map[string][]string{}}
	h := func(kind, key, event string) {
		g := ltGoroutine()
		w.mu.Lock()
		defer w.mu.Unlock()
		lock := kind + " " + key
		switch event {
		case lockWaiting:
			if kind == lockKindSigninShape && len(w.held[g]) > 0 {
				w.errs = append(w.errs, fmt.Sprintf("the shape lock waited for while %v is held", w.held[g]))
			}
		case lockHeld:
			w.held[g] = append(w.held[g], lock)
			w.seq = append(w.seq, g+" "+lock)
		case lockReleased:
			hs := w.held[g]
			for i := len(hs) - 1; i >= 0; i-- {
				if hs[i] == lock {
					w.held[g] = append(hs[:i], hs[i+1:]...)
					break
				}
			}
		}
	}
	lifetimeLockHook.Store(&h)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	return w
}

func (w *signinLockWatch) check(t *testing.T) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.errs {
		t.Error(e)
	}
}

// count is how many times a lock "<kind> <key>" was held.
func (w *signinLockWatch) count(lock string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.seq {
		if strings.SplitN(s, " ", 2)[1] == lock {
			n++
		}
	}
	return n
}

// before reports whether, on one goroutine, lock first was held before lock
// then, for every time then was held.
func (w *signinLockWatch) before(first, then string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := map[string]bool{}
	any := false
	for _, s := range w.seq {
		f := strings.SplitN(s, " ", 2)
		switch f[1] {
		case first:
			seen[f[0]] = true
		case then:
			any = true
			if !seen[f[0]] {
				return false
			}
		}
	}
	return any
}

// TestSigninShapeLockSharedFirst: every door takes the shape lock shared
// holding nothing else (spec §4.3), with the gate off and with it on; an
// exclusive try fails while a shared holder exists and never waits; set's
// retry answers busy within its bound.
func TestSigninShapeLockSharedFirst(t *testing.T) {
	fx := newSigninDoorsFx(t)
	c := signInPaul(t, fx.consoleFixture)
	csrf := sessionToken(t, fx.consoleFixture, c)
	token := cliToken(t, fx.consoleFixture, fx.owner, "code-signin-shape-owner")
	w := watchSigninLocks(t)
	for _, state := range []string{"on", "off"} {
		setSigninGate(t, fx.st, fx.acctID, fx.app, state, 2, 2)
		for _, d := range signinDoors(fx) {
			before := w.count(lockKindSigninShape + " ")
			if d.form == nil {
				rawReq(t, d.method, fx.ts.URL+"/api/cli"+d.path, token, d.body)
			} else {
				form := url.Values{"csrf": {csrf}}
				for k, v := range d.form {
					form[k] = v
				}
				postForm(t, c, fx.ts.URL+"/a/"+fx.acct+d.path, form)
			}
			// With the gate on every door reaches its refusal; with it off a
			// door may stop earlier (the trash doors run first and later ones
			// meet an app in the trash), so only the order is judged there.
			if state == "on" && w.count(lockKindSigninShape+" ") == before {
				t.Errorf("%s (gate %s) never took the shape lock", d.name, state)
			}
		}
	}
	w.check(t)

	// Exclusive never waits: TryLock fails while a door holds the shared
	// side, and set's bounded retry answers busy.
	_, unhold := fx.srv.holdSigninShape()
	if _, _, ok := fx.srv.trySigninShapeExclusive(); ok {
		t.Fatal("the exclusive side was taken under a shared holder")
	}
	old := signinExclusiveWithin
	signinExclusiveWithin = 120 * time.Millisecond
	t.Cleanup(func() { signinExclusiveWithin = old })
	start := time.Now()
	if _, _, ok := fx.srv.retrySigninShapeExclusive(context.Background()); ok {
		t.Fatal("set's retry took the exclusive side under a shared holder")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("busy after %v, past its bound", d)
	}
	// A second shared holder (another account's door) still gets in.
	_, unhold2 := fx.srv.holdSigninShape()
	unhold2()
	unhold()
	h, release, ok := fx.srv.trySigninShapeExclusive()
	if !ok || !h.held() || !h.exclusive {
		t.Fatal("the exclusive side was not free once the doors were done")
	}
	release()
}

// TestSigninImportBodyHoldsNothing: an import upload whose body is still
// being read holds nothing, so a set (the exclusive side) arriving then
// succeeds; once the body is read the door judges protection and refuses
// a protected app.
func TestSigninImportBodyHoldsNothing(t *testing.T) {
	f := newImportFixture(t)
	body, sha := sqliteBytes(t)
	code, out := beginImport(t, f, importHost, sha, int64(len(body)))
	f.requireBegun(t, code, out, importHost)
	acct, err := f.fx.st.AccountBySqid("bab")
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	setSigninGate(t, f.fx.st, acct.ID, fromApp, "on", 1, 1)
	w := watchSigninLocks(t)
	// The spool hook runs on the door's goroutine once the body is read,
	// before spoolImport returns: nothing is held then, so a set arriving
	// at that moment takes the exclusive side.
	var sawHeld []string
	var exclusiveFree bool
	importSpoolHook = func(string) {
		w.mu.Lock()
		sawHeld = slices.Clone(w.held[ltGoroutine()])
		w.mu.Unlock()
		if _, release, ok := f.fx.srv.trySigninShapeExclusive(); ok {
			exclusiveFree = true
			release()
		}
	}
	t.Cleanup(func() { importSpoolHook = nil })
	code, out = uploadImport(t, f, importHost, body)
	if len(sawHeld) != 0 || !exclusiveFree {
		t.Fatalf("while the body was read the door held %v (exclusive free: %v)", sawHeld, exclusiveFree)
	}
	if code != http.StatusConflict || out["error"] != signinDoorProtectedMsg {
		t.Fatalf("upload to a protected app = %d %v", code, out)
	}
	w.check(t)
}

// TestSigninDeleteGuard: every console physical delete of a record key is
// deleteRecordIfMatch's, outside the claim-mode files (spec §4, "Deletion
// and retirement paths"); and it refuses a protected app's record, and a
// call with no hold, before the delete.
//
// The source guard follows record keys through each function: an
// identifier assigned from provision.RecordKey (or from another such
// identifier) is a record key, and any Delete or DeleteIfMatch call, or
// provision.DeleteRecord, given one is flagged unless it is
// deleteRecordIfMatch's own.
func TestSigninDeleteGuard(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "claim_") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range recordKeyDeletes(f) {
			t.Errorf("%s: %s of a record key: use s.deleteRecordIfMatch", fset.Position(bad.Pos()), deleteCallName(bad))
		}
	}
	// The guard sees a key built first and passed by name, as the legacy
	// retirement once did, and a .Delete as well as a DeleteIfMatch.
	for _, src := range []string{
		`package p
func (s *Server) f(ctx context.Context) error {
	key := provision.RecordKey(a, b, c)
	k2 := key
	return release.DeleteIfMatch(ctx, s.cfg.Releases, k2, "e")
}`,
		`package p
func (s *Server) f(ctx context.Context) error {
	var key string
	key = provision.RecordKey(a, b, c)
	return s.cfg.Releases.Delete(ctx, key)
}`,
		`package p
func (s *Server) f(ctx context.Context) error {
	return provision.DeleteRecord(ctx, s.cfg.Releases, a, b, c)
}`,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(recordKeyDeletes(f)) != 1 {
			t.Fatalf("the guard missed the delete in:\n%s", src)
		}
	}
	// Every call to it passes a hold variable the caller took or was handed,
	// and any other record key delete there is not of a record key
	// (checked above). The behaviour:
	fx := newSigninFx(t, signinFxOpts{})
	ctx := context.Background()
	key := provision.RecordKey(fx.acct, fx.app, fx.host)
	_, etag, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.deleteRecordIfMatch(ctx, signinHold{}, fx.acct, fx.app, key, etag); err != errSigninNoHold {
		t.Fatalf("no hold: %v", err)
	}
	h, unhold := fx.srv.holdSigninShape()
	defer unhold()
	for _, c := range signinProtectedStates {
		setSigninGate(t, fx.st, fx.acctID, fx.app, c.state, c.gen, c.done)
		if err := fx.srv.deleteRecordIfMatch(ctx, h, fx.acct, fx.app, key, etag); err != ErrSigninProtected {
			t.Fatalf("%s: delete = %v, want ErrSigninProtected", c.name, err)
		}
		if _, _, err := fx.rel.Get(ctx, key); err != nil {
			t.Fatalf("%s: the record went: %v", c.name, err)
		}
	}
	if fx.srv.recentlyDeleted(fx.acct, fx.app, time.Now()) {
		t.Fatal("a refused delete was noted as a deletion")
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 2)
	if err := fx.srv.deleteRecordIfMatch(ctx, h, fx.acct, fx.app, key, etag); err != nil {
		t.Fatalf("delete with the gate off: %v", err)
	}
}

// recordKeyDeletes is every delete of a record key in f outside
// deleteRecordIfMatch: a Delete or DeleteIfMatch call (any receiver) with
// an argument built from provision.RecordKey or naming an identifier
// assigned from one in the same function, and any provision.DeleteRecord.
func recordKeyDeletes(f *ast.File) []*ast.CallExpr {
	var out []*ast.CallExpr
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil || fd.Name.Name == "deleteRecordIfMatch" {
			continue
		}
		keyed := map[string]bool{}
		mentionsKey := func(n ast.Node) bool {
			found := false
			ast.Inspect(n, func(m ast.Node) bool {
				switch x := m.(type) {
				case *ast.SelectorExpr:
					if x.Sel.Name == "RecordKey" {
						found = true
					}
				case *ast.Ident:
					if keyed[x.Name] {
						found = true
					}
				}
				return !found
			})
			return found
		}
		// Assignments, to a fixed point: a key may pass through names.
		for changed := true; changed; {
			changed = false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				var lhs []ast.Expr
				var rhs []ast.Expr
				switch x := n.(type) {
				case *ast.AssignStmt:
					lhs, rhs = x.Lhs, x.Rhs
				case *ast.ValueSpec:
					for _, id := range x.Names {
						lhs = append(lhs, id)
					}
					rhs = x.Values
				default:
					return true
				}
				for i, l := range lhs {
					id, ok := l.(*ast.Ident)
					if !ok || keyed[id.Name] {
						continue
					}
					var r ast.Expr
					if len(rhs) == len(lhs) {
						r = rhs[i]
					} else if len(rhs) == 1 {
						r = rhs[0]
					}
					if r != nil && mentionsKey(r) {
						keyed[id.Name] = true
						changed = true
					}
				}
				return true
			})
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "DeleteRecord":
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "provision" {
					out = append(out, call)
				}
			case "Delete", "DeleteIfMatch":
				for _, a := range call.Args {
					if mentionsKey(a) {
						out = append(out, call)
						break
					}
				}
			}
			return true
		})
	}
	return out
}

// deleteCallName is a call's selector, for the guard's message.
func deleteCallName(c *ast.CallExpr) string {
	if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	return "call"
}

// signinRecoveryWorld is two apps of fx's account, the protected shop and
// the plain other, each with one pending retirement, allocation and
// migration.
func signinRecoveryWorld(t *testing.T, fx *signinFx) (ops map[string][]string) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(fx.acctID, "other", fx.owner, fx.clock.Now()); err != nil {
		t.Fatal(err)
	}
	ops = map[string][]string{}
	for _, app := range []string{fx.app, "other"} {
		host := "pending-" + app + "." + fx.appsDomain
		r, a, m := "ret-"+app, "alloc-"+app, "mig-"+app
		if err := fx.st.BeginRetirement(Retirement{OpID: r, Kind: retireNormal, Account: fx.acct, App: app, Host: host + "-r", Incarnation: 1}); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.BeginAllocation(Allocation{OpID: a, Account: fx.acct, App: app, Host: host + "-a", Incarnation: 1}); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.BeginMigration(Migration{OpID: m, Account: fx.acct, App: app, Host: host + "-m"}); err != nil {
			t.Fatal(err)
		}
		ops[app] = []string{r, a, m}
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 1, 1)
	return ops
}

// pendingOps is every pending lifetimes op id.
func pendingOps(t *testing.T, st *Store) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	rets, err := st.PendingRetirements()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rets {
		out[r.OpID] = true
	}
	allocs, err := st.PendingAllocations()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range allocs {
		out[a.OpID] = true
	}
	migs, err := st.PendingMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migs {
		out[m.OpID] = true
	}
	return out
}

// TestSigninRecoveryHoldOrder: through recoverLifetimes' three loops, each
// item takes the shape lock shared, holding nothing, before its first lock
// (the account lock for an allocation, the app lock otherwise).
func TestSigninRecoveryHoldOrder(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	signinRecoveryWorld(t, fx)
	w := watchSigninLocks(t)
	if err := fx.srv.recoverLifetimes(onCtx(t, fx.srv)); err != nil {
		t.Fatal(err)
	}
	w.check(t)
	shape := lockKindSigninShape + " "
	if n := w.count(shape); n < 6 {
		t.Fatalf("the shape lock was taken %d times, want one per item (6)", n)
	}
	for _, lock := range []string{"app " + fx.acct + "/other", "account " + fx.acct} {
		if !w.before(shape, lock) {
			t.Errorf("%s was taken without the shape lock first", lock)
		}
	}
}

// TestSigninRecoveryReplayStaysPending: a protected app's pending rows are
// left pending by recovery, untouched under no lock of the app; another
// app's rows are recovered as before.
func TestSigninRecoveryReplayStaysPending(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	ops := signinRecoveryWorld(t, fx)
	w := watchSigninLocks(t)
	if err := fx.srv.recoverLifetimes(onCtx(t, fx.srv)); err != nil {
		t.Fatal(err)
	}
	pending := pendingOps(t, fx.st)
	for _, op := range ops[fx.app] {
		if !pending[op] {
			t.Errorf("the protected app's %s was settled", op)
		}
	}
	if n := w.count("app " + fx.acct + "/" + fx.app); n != 0 {
		t.Errorf("recovery took the protected app's lock %d times", n)
	}
	if w.count("app "+fx.acct+"/other") == 0 {
		t.Error("recovery did not replay the other app's rows")
	}
}

// TestSigninExpiryWorkerSkipsProtected: the expiry worker's trash and purge
// take the shape lock before lockApp and skip a protected app, saying so
// (copy id ops.expiry_skip).
func TestSigninExpiryWorkerSkipsProtected(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	ctx := context.Background()
	now := fx.clock.Now()
	if _, err := fx.st.db.ExecContext(ctx, `UPDATE apps SET expires_at = ? WHERE account_id = ? AND app = ?`,
		now.Add(-time.Hour).Unix(), fx.acctID, fx.app); err != nil {
		t.Fatal(err)
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 1, 1)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	w := watchSigninLocks(t)
	r := AppRow{AccountID: fx.acctID, Sqid: fx.acct, App: fx.app}
	fx.srv.expireOne(ctx, r, now, always(true))
	fx.srv.purgeOne(ctx, r, now, always(true))
	w.check(t)
	if n := w.count("app " + fx.acct + "/" + fx.app); n != 0 {
		t.Errorf("the worker took the protected app's lock %d times", n)
	}
	if w.count(lockKindSigninShape+" ") != 2 {
		t.Error("the worker did not take the shape lock per step")
	}
	want := "expiry pass: " + fx.acct + "/" + fx.app + " has a sign-in gate; not expiring it"
	if strings.Count(logs.String(), want) != 2 {
		t.Fatalf("log %q, want %q twice", logs.String(), want)
	}
	life, err := fx.st.AppLife(fx.acctID, fx.app)
	if err != nil || life == nil || life.Trashed() {
		t.Fatalf("the protected app was trashed: %+v %v", life, err)
	}
	if tomb, err := release.ReadAppTombstone(ctx, fx.rel, fx.acct, fx.app); err != nil || tomb != nil {
		t.Fatalf("a trash marker was written: %+v %v", tomb, err)
	}
}

// deleteClock is a store that notes when its Delete ran.
type deleteClock struct {
	release.Store
	at time.Time
}

func (d *deleteClock) Delete(ctx context.Context, key string) error {
	d.at = time.Now()
	return d.Store.Delete(ctx, key)
}

// TestSigninSidecarDeleteNotesTwice: retireHostRecord notes the deletion
// before its delete and again once it is over, so the note is never older
// than the delete (spec §4.2 item 9's evidence).
func TestSigninSidecarDeleteNotesTwice(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	ctx := context.Background()
	key := provision.SidecarRecordKey(fx.acct, fx.app, "worker")
	if _, err := fx.rel.Put(ctx, key, []byte(`{"schema":1}`), ""); err != nil {
		t.Fatal(err)
	}
	clock := &deleteClock{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = clock
	h, unhold := fx.srv.holdSigninShape()
	err := fx.srv.retireHostRecord(ctx, h, provision.RetireRef{Family: "sidecar", Account: fx.acct, App: fx.app,
		Host: provision.SidecarHost("worker", fx.app, fx.acct), Name: "worker", By: fx.owner})
	unhold()
	if err != nil {
		t.Fatal(err)
	}
	if clock.at.IsZero() {
		t.Fatal("the sidecar record was not deleted")
	}
	fx.srv.deletionsMu.Lock()
	noted := fx.srv.deletions[fx.acct+"/"+fx.app]
	fx.srv.deletionsMu.Unlock()
	if noted.Before(clock.at) {
		t.Fatalf("the last note (%v) is older than the delete (%v)", noted, clock.at)
	}
}
