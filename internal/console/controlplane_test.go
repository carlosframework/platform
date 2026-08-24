package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// controlPlaneFixture is a console holding ONE control-plane app: `console`
// in the ops account (bab), owned by paul, with the flag set. It returns the
// fixture and a live CLI token for paul, so a test can go straight to the
// door it is about.
//
// Deliberately minimal, because later tasks build on it: nothing is shipped,
// no channel is pointed anywhere, and the ship rate limiter is left alone —
// a test that ships more than twice calls liftShipBudget itself (apicli_test.go).
func controlPlaneFixture(t *testing.T, label string) (*consoleFixture, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "console", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetAppControlPlane(OpsAccountID, "console", true); err != nil {
		t.Fatal(err)
	}
	return fx, cliToken(t, fx, "paul@keymail.dev", label)
}

// TestControlPlaneAppRefusesTrash: the console's release history is not
// something to delete behind a confirmation dialog. Refused outright, not
// "with fresh auth" — a gesture is not the guard here, the flag is.
func TestControlPlaneAppRefusesTrash(t *testing.T) {
	fx, token := controlPlaneFixture(t, "code-cp-trash")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/console/delete", map[string]string{}, token)
	if status != http.StatusForbidden {
		t.Fatalf("trash a control-plane app = %d %v, want 403", status, out)
	}
	if msg := str(t, out, "error"); !strings.Contains(msg, "control plane") {
		t.Fatalf("refusal %q does not name the flag the operator has to clear", msg)
	}
	present, err := fx.st.HasAppIn(OpsAccountID, "console")
	if err != nil || !present {
		t.Fatalf("app row after a refused trash: HasAppIn = %v %v, want true (untouched)", present, err)
	}
}

// TestControlPlaneAppAllowsAPersonToPromote is the other half, and the one
// that matters most: gating promotion is what an earlier draft got wrong.
// `stable`'s fresh-auth 403 has no API-side step-up and carlos deploy
// log.Fatalfs on a failed promote AFTER the ship has landed, so a promote gate
// would break the very command this work exists to create.
func TestControlPlaneAppAllowsAPersonToPromote(t *testing.T) {
	fx, token := controlPlaneFixture(t, "code-cp-promote")
	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/console/releases", token,
		[]shipPart{metaPart(t, "cp00001", "binary"), {name: "linux-arm64", body: []byte("x")}})
	if status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, out)
	}
	status, out = postJSON(t, fx.ts.URL+"/api/cli/apps/bab/console/promote",
		map[string]string{"version": "cp00001", "channel": "canary/console"}, token)
	if status != http.StatusOK {
		t.Fatalf("a PERSON promoting a control-plane app = %d %v, want 200 — gating this breaks carlos deploy", status, out)
	}
}

// TestControlPlaneAppRefusesAServicePromote: a person with ops membership may
// roll the console; a CI credential may not. This is what the flag buys on the
// promote path instead of a fresh-auth gate.
func TestControlPlaneAppRefusesAServicePromote(t *testing.T) {
	fx, token := controlPlaneFixture(t, "code-cp-svc")
	status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/console/releases", token,
		[]shipPart{metaPart(t, "cp00002", "binary"), {name: "linux-arm64", body: []byte("x")}})
	if status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, out)
	}
	svc := serviceToken(t, fx.st, OpsAccountID, "ci", "console", svcrole.Publish)
	status, out = postJSON(t, fx.ts.URL+"/api/cli/apps/bab/console/promote",
		map[string]string{"version": "cp00002", "channel": "canary/console"}, svc)
	if status != http.StatusForbidden {
		t.Fatalf("a SERVICE promoting a control-plane app = %d %v, want 403", status, out)
	}
}

// TestControlPlaneAppRefusesAServiceRollback: rollback moves the same pointer
// promote does, so it wears the same service refusal — otherwise a CI
// credential rolls the control plane by taking the other verb.
func TestControlPlaneAppRefusesAServiceRollback(t *testing.T) {
	fx, token := controlPlaneFixture(t, "code-cp-svc-rollback")
	liftShipBudget(fx)
	for _, v := range []string{"cp00003", "cp00004"} {
		status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/console/releases", token,
			[]shipPart{metaPart(t, v, "binary"), {name: "linux-arm64", body: []byte("x")}})
		if status != http.StatusCreated {
			t.Fatalf("ship %s = %d %v", v, status, out)
		}
		status, out = postJSON(t, fx.ts.URL+"/api/cli/apps/bab/console/promote",
			map[string]string{"version": v, "channel": "canary/console"}, token)
		if status != http.StatusOK {
			t.Fatalf("promote %s = %d %v", v, status, out)
		}
	}
	svc := serviceToken(t, fx.st, OpsAccountID, "ci", "console", svcrole.Publish)
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/console/rollback",
		map[string]string{"channel": "canary/console"}, svc)
	if status != http.StatusForbidden {
		t.Fatalf("a SERVICE rolling back a control-plane app = %d %v, want 403", status, out)
	}
	// And the pointer did not move.
	if got := fx.channelVersion(t, "console", "canary/console").Version; got != "cp00004" {
		t.Fatalf("channel after a refused rollback = %q, want cp00004", got)
	}
}

// TestControlPlaneAppRefusesBrowserRename: the browser doors render pages, so
// their refusal is a flash and a redirect rather than JSON — but it is the
// same refusal, ahead of the confirm card and ahead of any passkey.
func TestControlPlaneAppRefusesBrowserRename(t *testing.T) {
	fx, _ := controlPlaneFixture(t, "code-cp-rename")
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	status, loc, _ := postForm(t, c, fx.u("/apps/console/rename"),
		url.Values{"csrf": {csrf}, "to": {"console2"}})
	if status != http.StatusSeeOther {
		t.Fatalf("rename a control-plane app = %d, want a redirect carrying the refusal", status)
	}
	if !strings.Contains(loc, "/apps/console/settings") {
		t.Fatalf("rename refusal redirected to %q, want the settings tab", loc)
	}
	if renamed, err := fx.st.HasAppIn(OpsAccountID, "console"); err != nil || !renamed {
		t.Fatalf("app row after a refused rename: HasAppIn(console) = %v %v, want true", renamed, err)
	}
	if moved, err := fx.st.HasAppIn(OpsAccountID, "console2"); err != nil || moved {
		t.Fatalf("HasAppIn(console2) = %v %v, want false — the rename must not have landed", moved, err)
	}
}

// TestControlPlaneAppRefusesPurge is the refusal this whole flag exists for:
// "Delete now" is the console's one irreversible button, and its target is
// apps/<sqid>/console/** — the release history the fleet is running. The
// refusal must land BEFORE requireFreshAuth, so the answer is the trash page
// with a flash, never a trip into Keymail for a passkey that cannot help.
func TestControlPlaneAppRefusesPurge(t *testing.T) {
	fx, _ := controlPlaneFixture(t, "code-cp-purge")
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	status, loc, _ := postForm(t, c, fx.u("/trash/delete"),
		url.Values{"csrf": {csrf}, "app": {"console"}, "confirm": {"console"}})
	if status != http.StatusSeeOther {
		t.Fatalf("purge a control-plane app = %d, want a redirect carrying the refusal", status)
	}
	if loc != fx.path("/trash") {
		t.Fatalf("purge refusal redirected to %q, want %q — a step-up redirect here means the flag was checked too late",
			loc, fx.path("/trash"))
	}
	if present, err := fx.st.HasAppIn(OpsAccountID, "console"); err != nil || !present {
		t.Fatalf("app row after a refused purge: HasAppIn = %v %v, want true (untouched)", present, err)
	}
}

// TestOrdinaryAppUnaffected: every refusal above is scoped to the flag.
func TestOrdinaryAppUnaffected(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-cp-ordinary")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/delete", map[string]string{}, token)
	if status == http.StatusForbidden {
		t.Fatalf("trash an ORDINARY app = %d %v, want it to work as before", status, out)
	}
}

// TestControlPlaneRefusalIsNotAMembershipOracle: a non-member must meet the
// byte-identical 404 in apiAccountApp before the flag is ever consulted, or
// the refusal becomes a way to learn which accounts hold a control-plane app.
func TestControlPlaneRefusalIsNotAMembershipOracle(t *testing.T) {
	fx, _ := controlPlaneFixture(t, "code-cp-oracle")
	stranger := cliToken(t, fx, "eve@keymail.dev", "code-cp-stranger")
	// postRaw, not postJSON: apiAccountApp's 404 is http.NotFound's plain
	// text, and the point of this test is that those bytes do not vary.
	status, body := postRaw(t, fx.ts.URL+"/api/cli/apps/bab/console/delete", map[string]string{}, stranger)
	if status != http.StatusNotFound {
		t.Fatalf("a non-member trashing the control plane = %d %q, want the byte-identical 404", status, body)
	}
	otherStatus, otherBody := postRaw(t, fx.ts.URL+"/api/cli/apps/bab/nosuchapp/delete", map[string]string{}, stranger)
	if otherStatus != status || otherBody != body {
		t.Fatalf("control-plane 404 (%d %q) differs from unknown-app 404 (%d %q) — the refusal is an oracle",
			status, body, otherStatus, otherBody)
	}
}
