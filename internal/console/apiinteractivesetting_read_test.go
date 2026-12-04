package console

// The interactive settings read door, GET
// /api/cli/apps/{account}/{app}/interactive (`carlos apps interactive`,
// passkey gate spec §6.4): any member reads whether interactive sessions
// are on and the policy in force; the defaults when the app has no policy
// row; a stranger gets the byte-identical 404; a service credential the
// closed door; a host-claim console answers interactive alone.

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/svcrole"
)

// get reads the app's interactive settings as token.
func (fx *interactiveFx) get(t *testing.T, token string) (int, http.Header, string) {
	t.Helper()
	return rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/shop/interactive", token, "")
}

// readKeys is body's object as keys and raw values, so a test sees which
// keys are there, not only what they decode to.
func readKeys(t *testing.T, body string) map[string]string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	out := map[string]string{}
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}

func TestInteractiveGetDefaultsWithNoPolicyRow(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixg-default")
	for name, tok := range map[string]string{"owner": fx.owner, "member": fx.alice} {
		code, _, out := fx.get(t, tok)
		want := map[string]string{"interactive": "false", "passkey": "true", "owner_approval": "false", "limit_seconds": "0"}
		if got := readKeys(t, out); code != http.StatusOK || !reflect.DeepEqual(got, want) {
			t.Errorf("%s read = %d %s, want 200 %v", name, code, out, want)
		}
	}
	if n := countRows(t, fx.consoleFixture, `SELECT COUNT(*) FROM interactive_policies`); n != 0 {
		t.Fatalf("a read wrote %d policy rows", n)
	}
}

func TestInteractiveGetMemberReadsThePolicy(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixg-member")
	fx.secondOwner(t, "code-ixg-member")
	fx.turnOn(t)
	for _, body := range []string{`{"limit_seconds":1800}`, `{"owner_approval":true}`} {
		if code, out := fx.put(t, fx.alice, body); code != http.StatusOK {
			t.Fatalf("%s = %d %s", body, code, out)
		}
	}
	code, _, out := fx.get(t, fx.alice)
	want := map[string]string{"interactive": "true", "passkey": "true", "owner_approval": "true", "limit_seconds": "1800"}
	if got := readKeys(t, out); code != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("member read = %d %s, want 200 %v", code, out, want)
	}

	// Passkey approval off, as the approve page leaves it.
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{PasskeyOff: true, LimitSeconds: 600})
	code, _, out = fx.get(t, fx.alice)
	want = map[string]string{"interactive": "true", "passkey": "false", "owner_approval": "false", "limit_seconds": "600"}
	if got := readKeys(t, out); code != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("member read = %d %s, want 200 %v", code, out, want)
	}
}

// A person who is not a member gets the 404 an app that does not exist
// gets, byte for byte: the door is no oracle for another account's apps.
func TestInteractiveGetStrangerNotFound(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixg-stranger")
	fx.turnOn(t)
	stranger := cliToken(t, fx.consoleFixture, "mallory@keymail.dev", "code-ixg-stranger-mallory")
	want := canonicalNotFound(t)
	code, h, out := fx.get(t, stranger)
	assertNotFound(t, "a stranger", want, code, h, out)
	code, h, out = rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/nosuch/interactive", fx.alice, "")
	assertNotFound(t, "a member, an app that does not exist", want, code, h, out)
}

func TestInteractiveGetServiceCredentialRefused(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixg-svc")
	for _, role := range []svcrole.Role{svcrole.Admin, svcrole.Publish, svcrole.Instance} {
		tok := serviceToken(t, fx.st, fx.acctID, "ci-"+string(role), "shop", role)
		code, _, out := fx.get(t, tok)
		if code != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
			t.Errorf("%s credential = %d %s, want the closed-door 403", role, code, out)
		}
	}
}

// A host-claim console holds no policy, so it answers interactive alone,
// as its PUT does.
func TestInteractiveGetHostClaimAnswersInteractiveOnly(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixg-claim")
	fx.turnOn(t)
	fx.srv.cfg.HostClaim = true
	defer func() { fx.srv.cfg.HostClaim = false }()
	code, _, out := fx.get(t, fx.alice)
	if got, want := readKeys(t, out), map[string]string{"interactive": "true"}; code != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("host-claim read = %d %s, want 200 %v", code, out, want)
	}
}
