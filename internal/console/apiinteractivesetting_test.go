package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/svcrole"
)

// interactiveFx is the console fixture with the app shop in a non-ops
// account (bah or baj), owned by paul@keymail.dev, with alice@keymail.dev a
// member, and a CLI token for each.
type interactiveFx struct {
	*consoleFixture
	acctID       int64
	acct         string
	owner, alice string
}

// ixSince is the interactive fixtures' hub clock: every session opens at
// it, and every busy sentence is read at it.
var ixSince = time.Date(2026, 12, 4, 14, 2, 0, 0, time.UTC)

// ixBusy is the busy refusal for a session by who that the fixture's hub
// holds: opened at ixSince, read at ixSince.
func ixBusy(host, who string) string {
	return fmt.Sprintf(interactiveBusySinceMsg, host, who, interactive.SinceText(ixSince, ixSince))
}

func newInteractiveFx(t *testing.T, acctID int64, code string) *interactiveFx {
	t.Helper()
	return newInteractiveFxWith(t, acctID, code, consoleFixtureOptions{WithKey: true})
}

// newInteractiveFxWith is newInteractiveFx on the console o describes.
func newInteractiveFxWith(t *testing.T, acctID int64, code string, o consoleFixtureOptions) *interactiveFx {
	t.Helper()
	fx := newConsoleFixtureWith(t, o)
	now := time.Now()
	sqid := domains.Sqid(acctID)
	if err := fx.st.CreateAccount(acctID, sqid, "Shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(acctID, "shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := WriteAccountManifest(context.Background(), fx.rel, acctID, sqid, "Shop", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(acctID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	// A fixed clock for the hub's since, so the busy sentence is one string
	// (ixBusy).
	fx.srv.interactive.clock = func() time.Time { return ixSince }
	return &interactiveFx{
		consoleFixture: fx, acctID: acctID, acct: sqid,
		owner: cliToken(t, fx, "paul@keymail.dev", code+"-owner"),
		alice: cliToken(t, fx, "alice@keymail.dev", code+"-member"),
	}
}

func (fx *interactiveFx) put(t *testing.T, token, body string) (int, string) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodPut, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/shop/interactive", token, body)
	return code, out
}

func (fx *interactiveFx) stored(t *testing.T) bool {
	t.Helper()
	on, err := appconfig.GetInteractive(context.Background(), fx.rel, fx.acct, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return on
}

func (fx *interactiveFx) events(t *testing.T) []Event {
	t.Helper()
	evs, err := fx.st.Events(fx.acctID, "shop", 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range evs {
		if e.Action == "interactive" {
			out = append(out, e)
		}
	}
	return out
}

func interactiveError(t *testing.T, body string) string {
	t.Helper()
	var e struct{ Error string }
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return e.Error
}

func TestInteractiveSettingNeedsAnOwnerToTurnOn(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-interactive-on")
	if fx.acct != "bah" {
		t.Fatalf("account %q, want bah", fx.acct)
	}
	before := serial(t, fx.consoleFixture)
	code, out := fx.put(t, fx.alice, `{"interactive":true}`)
	if code != http.StatusForbidden || interactiveError(t, out) != apiInteractiveOwnerOnly {
		t.Fatalf("member on = %d %s, want 403 %q", code, out, apiInteractiveOwnerOnly)
	}
	if _, _, err := fx.rel.Get(context.Background(), appconfig.Key(fx.acct, "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused request wrote config.json: %v", err)
	}
	if evs := fx.events(t); len(evs) != 0 || serial(t, fx.consoleFixture) != before {
		t.Fatalf("a refused request audited %+v or bumped the serial", evs)
	}

	code, out = fx.put(t, fx.owner, `{"interactive":true}`)
	if got := decodeAnswer[policyAnswer](t, out); code != http.StatusOK || got.Interactive == nil || !*got.Interactive || got.PasskeyReset {
		t.Fatalf("owner on = %d %q, want 200 interactive true", code, out)
	}
	if !fx.stored(t) {
		t.Fatal("the owner's request did not store interactive on")
	}
	evs := fx.events(t)
	if want := "turned interactive sessions on for shop (cli)"; len(evs) != 1 || evs[0].Detail != want {
		t.Fatalf("audit = %+v, want one row %q", evs, want)
	}
	if got := serial(t, fx.consoleFixture); got != before+1 {
		t.Fatalf("serial = %d, want %d: boxes act on the serial", got, before+1)
	}
}

func TestInteractiveSettingAnyMemberTurnsOff(t *testing.T) {
	fx := newInteractiveFx(t, 8, "code-interactive-off")
	if fx.acct != "baj" {
		t.Fatalf("account %q, want baj", fx.acct)
	}
	if code, out := fx.put(t, fx.owner, `{"interactive":true}`); code != http.StatusOK {
		t.Fatalf("owner on = %d %s", code, out)
	}
	code, out := fx.put(t, fx.alice, `{"interactive":false}`)
	if got := decodeAnswer[policyAnswer](t, out); code != http.StatusOK || got.Interactive == nil || *got.Interactive {
		t.Fatalf("member off = %d %q, want 200 interactive false", code, out)
	}
	if fx.stored(t) {
		t.Fatal("the member's request left interactive on")
	}
	evs := fx.events(t)
	if want := "turned interactive sessions off for shop (cli)"; len(evs) != 2 || evs[0].Detail != want && evs[1].Detail != want {
		t.Fatalf("audit = %+v, want a row %q", evs, want)
	}
}

func TestInteractiveSettingRefusesServiceCredentials(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-interactive-svc")
	for _, role := range []svcrole.Role{svcrole.Admin, svcrole.Publish, svcrole.Instance} {
		tok := serviceToken(t, fx.st, fx.acctID, "ci-"+string(role), "shop", role)
		code, out := fx.put(t, tok, `{"interactive":true}`)
		if code != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
			t.Errorf("%s credential = %d %s, want the closed-door 403", role, code, out)
		}
	}
	if fx.stored(t) {
		t.Fatal("a service credential turned interactive on")
	}
}

func TestInteractiveSettingRefusesAMissingField(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-interactive-missing")
	for _, body := range []string{`{}`, `{"interactive":null}`} {
		code, out := fx.put(t, fx.owner, body)
		if code != http.StatusBadRequest || interactiveError(t, out) != apiInteractiveMissing {
			t.Errorf("%s = %d %s, want 400 %q", body, code, out, apiInteractiveMissing)
		}
	}
	// A misspelt key or a word for a bool is refused, not read as off.
	for _, body := range []string{`{"interactiv":true}`, `{"interactive":"on"}`} {
		if code, out := fx.put(t, fx.owner, body); code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", body, code, out)
		}
	}
	if _, _, err := fx.rel.Get(context.Background(), appconfig.Key(fx.acct, "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused request wrote config.json: %v", err)
	}
}
