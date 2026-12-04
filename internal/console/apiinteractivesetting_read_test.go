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
	"time"

	"github.com/carlosframework/platform/internal/provision"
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
		want := map[string]string{"interactive": "false", "passkey": "true", "owner_approval": "false", "limit_seconds": "0", "sessions": "[]"}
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
	want := map[string]string{"interactive": "true", "passkey": "true", "owner_approval": "true", "limit_seconds": "1800", "sessions": "[]"}
	if got := readKeys(t, out); code != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("member read = %d %s, want 200 %v", code, out, want)
	}

	// Passkey approval off, as the approve page leaves it.
	mustPutPolicy(t, fx.st, fx.lifetime(t), InteractivePolicy{PasskeyOff: true, LimitSeconds: 600})
	code, _, out = fx.get(t, fx.alice)
	want = map[string]string{"interactive": "true", "passkey": "false", "owner_approval": "false", "limit_seconds": "600", "sessions": "[]"}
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

// The read door lists every session open on the app (#1678): each one the
// hub holds active, by instance and then by when it opened, with who
// opened it. Another app's sessions, the same app's in another account
// (Astra R1 P2), a reserved id whose admission has not landed (Fable R1
// P2-1) and a released one are not listed.
func TestInteractiveGetListsOpenSessions(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ixg-sessions")
	fx.turnOn(t)
	h := fx.srv.interactive
	at := func(d time.Duration) func() time.Time { return func() time.Time { return ixSince.Add(d) } }
	open := func(sess *hubSession) {
		h.reserve(sess)
		if !h.activate(sess.id) {
			t.Fatalf("%s was not reserved", sess.id)
		}
	}
	h.clock = at(5 * time.Minute)
	open(&hubSession{id: "tty_c", acct: fx.acct, app: "shop", host: "shop-3", by: "bill@keymail.dev"})
	h.clock = at(0)
	open(&hubSession{id: "tty_b", acct: fx.acct, app: "shop", host: "shop-2", by: "paul@keymail.dev"})
	h.clock = at(time.Minute)
	open(&hubSession{id: "tty_a", acct: fx.acct, app: "shop", host: "shop-1", by: "alice@keymail.dev"})
	open(&hubSession{id: "tty_o", acct: fx.acct, app: "other", host: "other-1", by: "paul@keymail.dev"})
	open(&hubSession{id: "tty_z", acct: "zzz", app: "shop", host: "shop-1", by: "eve@keymail.dev"})
	h.reserve(&hubSession{id: "tty_r", acct: fx.acct, app: "shop", host: "shop-1", by: "paul@keymail.dev"})
	h.reserve(&hubSession{id: "tty_x", acct: fx.acct, app: "shop", host: "shop-4", by: "paul@keymail.dev"})
	h.release("tty_x")

	code, _, out := fx.get(t, fx.alice)
	if code != http.StatusOK {
		t.Fatalf("read = %d %s", code, out)
	}
	var got apiInteractiveState
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	want := []apiInteractiveSession{
		{Instance: "shop-1", By: "alice@keymail.dev", Since: ixSince.Add(time.Minute)},
		{Instance: "shop-2", By: "paul@keymail.dev", Since: ixSince},
		{Instance: "shop-3", By: "bill@keymail.dev", Since: ixSince.Add(5 * time.Minute)},
	}
	if !reflect.DeepEqual(got.Sessions, want) {
		t.Fatalf("sessions = %+v, want %+v", got.Sessions, want)
	}
}

// The busy refusal says when the holding session opened and how long ago,
// read on the hub's clock at the refusal (#1678); a marker the hub holds
// no since for keeps the shorter sentence.
func TestInteractiveBusyMsgSaysSince(t *testing.T) {
	h := newInteractiveHub()
	now := ixSince
	h.clock = func() time.Time { return now }
	h.reserve(&hubSession{id: "tty_a", host: "shop-1", by: "bill@keymail.dev"})
	now = ixSince.Add(12 * time.Minute)
	m := provision.InteractiveState{ID: "tty_a", By: "bill@keymail.dev"}
	if got, want := h.busyMsg("shop-1", m), "shop-1 already has an interactive session open, held by bill@keymail.dev since 14:02 UTC (12 minutes ago)"; got != want {
		t.Errorf("held: got %q, want %q", got, want)
	}
	m.ID = "tty_gone"
	if got, want := h.busyMsg("shop-1", m), "shop-1 already has an interactive session open, started by bill@keymail.dev"; got != want {
		t.Errorf("not held: got %q, want %q", got, want)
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
