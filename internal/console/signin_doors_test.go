package console

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The §4 doors whose preconditions the shared door table's fixture cannot
// meet, each through its real handler (or, for the purchase capture, its
// pass), with the gate row in SQL: the protected app is refused with
// door.protected and nothing is written; with the gate off and finished,
// the refusal is gone. Task 9 fix round 1.

// TestSigninMoveDoorsRefuseWhileProtected: the move request (with moves
// Phase 1 on) and the offline stage and start (with it off), on an
// exec-backed instance an operator may move.
func TestSigninMoveDoorsRefuseWhileProtected(t *testing.T) {
	for _, phase1 := range []bool{false, true} {
		t.Run(map[bool]string{false: "offline", true: "phase1"}[phase1], func(t *testing.T) {
			fx, app, host, token := signinMoverFx(t, phase1)
			ctx := context.Background()
			base := fx.ts.URL + "/api/cli/apps/" + fx.acct + "/" + app + "/instances/" + host
			doors := map[string]string{"offline start": "/move/offline", "offline stage": "/move/offline/stage"}
			if phase1 {
				doors = map[string]string{"move request": "/move"}
			}
			for _, gate := range []string{"on", "off"} {
				done := 1
				if gate == "off" {
					done = 2
				}
				setSigninGate(t, fx.st, fx.acctID, app, gate, 2, done)
				for name, path := range doors {
					code, _, body := rawReq(t, http.MethodPost, base+path, token, `{"region":"eu"}`)
					refused := strings.Contains(body, signinDoorProtectedMsg)
					switch {
					case gate == "on" && (code != http.StatusConflict || !refused):
						t.Errorf("%s with the gate on = %d %s", name, code, body)
					case gate == "off" && refused:
						t.Errorf("%s with the gate off and finished was refused: %d %s", name, code, body)
					}
				}
			}
			if got, err := provision.GetRecord(ctx, fx.rel, fx.acct, app, host); err != nil || got.Move != nil {
				t.Fatalf("the record after the doors: %+v %v", got, err)
			}
		})
	}
}

// signinMoverFx is newSigninFx with an operator owner and a second app,
// mover, whose one record is an exec-backed instance an operator may move.
func signinMoverFx(t *testing.T, phase1 bool) (fx *signinFx, app, host, token string) {
	t.Helper()
	fx = newSigninFx(t, signinFxOpts{Tweak: func(c *Config) { c.MovesEnabled = phase1 }})
	ctx := context.Background()
	app = "mover"
	host = app + "." + fx.acct + "." + fx.appsDomain
	if _, err := fx.st.CreateAppIn(fx.acctID, app, fx.owner, fx.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, fx.rel, fx.acct, app, provision.Manifest{Schema: 1, App: app, Domain: fx.appsDomain, Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	life, err := fx.st.AppLife(fx.acctID, app)
	if err != nil || life == nil {
		t.Fatal(life, err)
	}
	rec := provision.Record{Schema: 1, Host: host, Slug: app, App: app, Account: fx.acct, Channel: "stable",
		CreatedAt: fx.clock.Now(), CreatedBy: fx.owner}
	if _, err := fx.srv.createRecordWithLifetime(onCtx(t, fx.srv), testSigninHold(fx.srv), rec, life.Lifetime); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetOperator(fx.owner, true); err != nil {
		t.Fatal(err)
	}
	return fx, app, host, cliToken(t, fx.consoleFixture, fx.owner, "code-signin-move-"+t.Name())
}

// TestSigninMoveBodyHoldsNothing: the move and offline doors read their
// request body before they take the shape lock, so while a client is still
// sending it a set (the exclusive side) gets in; once the body is in, the
// door refuses the protected app.
func TestSigninMoveBodyHoldsNothing(t *testing.T) {
	fx, app, host, token := signinMoverFx(t, false)
	setSigninGate(t, fx.st, fx.acctID, app, "on", 1, 1)
	base := fx.ts.URL + "/api/cli/apps/" + fx.acct + "/" + app + "/instances/" + host
	reading := make(chan struct{}, 1)
	signinBodyReadHook = func() { reading <- struct{}{} }
	t.Cleanup(func() { signinBodyReadHook = nil })
	for _, path := range []string{"/move", "/move/offline", "/move/offline/stage"} {
		// Each door starts moves on one side of the Phase 1 switch only.
		fx.srv.cfg.MovesEnabled = path == "/move"
		pr, pw := io.Pipe()
		req, err := http.NewRequest(http.MethodPost, base+path, pr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		type answer struct {
			code int
			body string
		}
		done := make(chan answer, 1)
		go func() {
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				done <- answer{body: err.Error()}
				return
			}
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			done <- answer{res.StatusCode, string(b)}
		}()
		<-reading // the door is about to read a body the client has not sent
		h, release, ok := fx.srv.trySigninShapeExclusive()
		if !ok || !h.held() {
			pw.CloseWithError(io.ErrUnexpectedEOF) // let the door finish
			<-done
			t.Fatalf("%s: the exclusive side was busy while the body was unread", path)
		}
		release()
		if _, err := pw.Write([]byte(`{"region":"eu"}`)); err != nil {
			t.Fatal(err)
		}
		pw.Close()
		if a := <-done; a.code != http.StatusConflict || !strings.Contains(a.body, signinDoorProtectedMsg) {
			t.Fatalf("%s: %d %s", path, a.code, a.body)
		}
	}
}

// TestSigninHomeLinkPublishRefusesProtected: the home console's publish of
// a home app through its link (tunnel and link) refuses a protected app
// before the serving console is called.
func TestSigninHomeLinkPublishRefusesProtected(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-signin-home")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	homeApp(t, home, "shop", registry.Route{Host: "shop.home.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/shop.sock"})
	setSigninGate(t, home.st, OpsAccountID, "shop", "on", 1, 1)
	status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/publications", op, `{"app":"shop"}`)
	if status != http.StatusConflict || linkJSONErr(body) != signinDoorProtectedMsg {
		t.Fatalf("publish of a protected app = %d %s", status, body)
	}
	if got := f.callLog(); len(got) != 0 {
		t.Fatalf("the serving console was called: %v", got)
	}
	setSigninGate(t, home.st, OpsAccountID, "shop", "off", 2, 2)
	if status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/publications", op, `{"app":"shop"}`); status != http.StatusCreated {
		t.Fatalf("publish with the gate off = %d %s", status, body)
	}
}

// TestSigninLinkedPublishRefusesProtected: a link's publication never
// lands on a protected app's name.
func TestSigninLinkedPublishRefusesProtected(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	acct := linkOpsAccount(t, fx)
	setSigninGate(t, fx.st, acct.ID, "shop", "on", 2, 1)
	status, out := publish(t, fx, l.token, "shop")
	if status != http.StatusConflict || out["error"] != signinDoorProtectedMsg {
		t.Fatalf("publish onto a protected name = %d %v", status, out)
	}
	if id, _ := fx.st.appLinkID(acct.ID, "shop"); id != "" {
		t.Fatalf("a linked app was made: %q", id)
	}
	setSigninGate(t, fx.st, acct.ID, "shop", "off", 2, 2)
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish with the gate off = %d %v", status, out)
	}
}

// TestSigninDomainPointRefusesProtected: pointing a bought domain at a
// protected app refuses before the zone is written or a claim made.
func TestSigninDomainPointRefusesProtected(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.boughtUnpointed(t)
	setSigninGate(t, f.st, f.acct.ID, "kass", "on", 1, 1)
	c, csrf := f.ownerBrowser(t)
	before := setCalls(f, p.Domain)
	status, _, body := postForm(t, c, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {p.Domain}})
	if status != http.StatusSeeOther && status != http.StatusConflict {
		t.Fatalf("point = %d %s", status, body)
	}
	if got := flashOf(t, f, c) + body; !strings.Contains(got, signinDoorProtectedMsg) {
		t.Fatalf("point answered %q, want the refusal", got)
	}
	if n := setCalls(f, p.Domain) - before; n != 0 {
		t.Fatalf("the zone was written %d times", n)
	}
	f.assertNoClaims(t, p.Domain)
}

// TestSigninPurchaseCaptureRefusesProtected: a captured purchase for a
// protected app attaches nothing (attachDomainAs refuses under the pass's
// hold); the purchase stays captured with the refusal as its reason.
func TestSigninPurchaseCaptureRefusesProtected(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseCaptured)
	setSigninGate(t, f.st, f.acct.ID, p.App, "on", 1, 1)
	p = f.advance(t, p.ID)
	if p.State != PurchaseCaptured || p.Reason != signinDoorProtectedMsg {
		t.Fatalf("captured purchase for a protected app: state %s, reason %q", p.State, p.Reason)
	}
	f.assertNoClaims(t, p.Domain)
	setSigninGate(t, f.st, f.acct.ID, p.App, "off", 2, 2)
	if p = f.until(t, p.ID, PurchaseDone); p.Reason != "" {
		t.Fatalf("with the gate off: %+v", p)
	}
}
