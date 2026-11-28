package console

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

func TestHunt_H4_M1_RemovalRevokesDerivedCredentials(t *testing.T) {
	fx, member := huntInstanceFixture(t, "hunt-m1")
	enableInstances(t, fx, "titogo", titoManifest())
	token := mintInstanceToken(t, fx, member, "titogo")
	door := mintDoorKey(t, fx, member)
	status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token, `{"host":"hunt.go.tito.io","region":"ie"}`)
	if status != http.StatusCreated {
		t.Fatalf("setup instance: %d %s", status, out)
	}
	status, _, out = rawReq(t, http.MethodPatch, instancesURL(fx, "bab", "titogo")+"/hunt.go.tito.io", member, `{"gate":"hunt original password"}`)
	if status != http.StatusOK {
		t.Fatalf("setup password gate: %d %s", status, out)
	}
	beforeRecord, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "titogo", "hunt.go.tito.io")
	if err != nil || beforeRecord.Gate == "" {
		t.Fatalf("setup gate: %v", err)
	}
	fx.setUser("paul@keymail.dev")
	owner := signInPaul(t, fx)
	status, _, _ = postGated(t, fx, owner, fx.u("/members/remove"), url.Values{"csrf": {sessionToken(t, fx, owner)}, "address": {"alice@keymail.dev"}})
	if status != http.StatusSeeOther {
		t.Fatalf("remove member: %d", status)
	}
	if role, err := fx.st.Role(OpsAccountID, "alice@keymail.dev"); err != nil || role != "" {
		t.Fatalf("member still present: %q %v", role, err)
	}
	status, _, out = rawReq(t, http.MethodPatch, instancesURL(fx, "bab", "titogo")+"/hunt.go.tito.io", member, `{"gate":""}`)
	if status != http.StatusNotFound {
		t.Fatalf("removed personal credential must fail: %d %s", status, out)
	}
	status, _, out = rawReq(t, http.MethodPatch, instancesURL(fx, "bab", "titogo")+"/hunt.go.tito.io", token, `{"gate":""}`)
	if status != http.StatusUnauthorized && status != http.StatusNotFound && status != http.StatusForbidden {
		afterRecord, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "titogo", "hunt.go.tito.io")
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("removed member's instance token still mutates instance: status=%d gate_cleared=%v body=%s; want 401/403/404 and unchanged gate", status, afterRecord.Gate == "", out)
	}
	before := readDoorRecord(t, fx)
	fx.srv.resignDoorKeys(context.Background())
	after := readDoorRecord(t, fx)
	if after.Admits(door) {
		t.Errorf("removed member's door key remains admitted after production re-sign; expiry extended=%v", after.ExpiresAt.After(before.ExpiresAt))
	}
	future := time.Now().Add(CLITokenTTL + time.Hour)
	if _, ok := fx.st.CLIPrincipal(member, future); ok {
		t.Fatal("personal token did not expire at day 91")
	}
	if _, ok := fx.st.CLIPrincipal(token, future); ok {
		t.Errorf("derived instance token still authenticates after its minter's 90-day bearer expires")
	}
}

// The sandbox disallows sockets. Reuse the fixture's real SQLite/DirStore
// setup and OAuth handlers, replacing only the HTTP transport with direct
// ServeHTTP calls. Every console request still traverses NewServer's mux,
// cliRoute, session/CSRF checks, and the production handler. Other outbound
// destinations are refused; none of these tests can access the network.
// Tests using this fixture must not call t.Parallel (DefaultTransport is
// scoped to the test and restored by Cleanup).
type huntTransport func(*http.Request) (*http.Response, error)

func (f huntTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func huntConsoleFixture(t *testing.T) *consoleFixture {
	t.Helper()
	regPath, rel, priv, pub := buildFixtures(t)
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fk := &fakeKeymail{t: t, address: "paul@keymail.dev", boxPriv: key, reauth: true, powBits: 8,
		noMailbox: map[string]bool{}, blocked: map[string]bool{}, lookupStatus: map[string]int{},
		lookupStall: map[string]time.Duration{}, senders: map[string]string{}}
	km := http.NewServeMux()
	km.HandleFunc("GET /.well-known/keymail", fk.handleWellKnown)
	km.HandleFunc("POST /api/oauth/token", fk.handleToken)
	km.HandleFunc("POST /api/oauth/revoke", fk.handleRevoke)
	km.HandleFunc("GET /api/federation/lookup", fk.handleLookup)
	km.HandleFunc("POST /api/app/send", fk.handleSend)
	km.HandleFunc("POST /api/federation/challenge", fk.handleChallenge)
	km.HandleFunc("POST /api/federation/register", fk.handleRegister)
	km.HandleFunc("POST /api/federation/deliver", fk.handleDeliver)
	fk.srv = &httptest.Server{URL: "http://keymail.hunt.invalid"}
	ts := &httptest.Server{URL: "http://console.hunt.invalid"}
	srv, err := NewServer(Config{Origin: ts.URL, Keymail: fk.srv.URL, Registry: regPath, Releases: rel, ReleasePub: pub, Key: priv, AppScheme: "http"}, st)
	if err != nil {
		t.Fatal(err)
	}
	// The swap follows NewServer, whose PDF clients clone the real
	// *http.Transport (merge of main's dpapdfroute.go).
	old := http.DefaultTransport
	http.DefaultTransport = huntTransport(func(req *http.Request) (*http.Response, error) {
		r := req.Clone(req.Context())
		r.RequestURI = r.URL.RequestURI()
		if r.RemoteAddr == "" {
			r.RemoteAddr = "192.0.2.1:54321"
		}
		w := httptest.NewRecorder()
		switch r.URL.Host {
		case "console.hunt.invalid":
			srv.ServeHTTP(w, r)
		case "keymail.hunt.invalid":
			km.ServeHTTP(w, r)
		default:
			return nil, fmt.Errorf("hunt forbids outbound request to %s", r.URL.Host)
		}
		res := w.Result()
		res.Request = req
		return res, nil
	})
	t.Cleanup(func() { http.DefaultTransport = old })
	srv.km.httpc.Transport = http.DefaultTransport
	srv.cliNotified = make(chan struct{}, 16)
	if err := st.AddMember(OpsAccountID, "paul@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAppIn(OpsAccountID, "kass", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	return &consoleFixture{ts: ts, srv: srv, st: st, fk: fk, rel: rel, regPath: regPath, priv: priv, pub: pub, sqid: "bab"}
}

func huntInstanceFixture(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx := huntConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	return fx, huntCLIToken(t, fx, "alice@keymail.dev", code)
}
func huntFleetFixture(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx := huntConsoleFixture(t)
	return fx, huntCLIToken(t, fx, "paul@keymail.dev", code)
}
func huntEmailFixture(t *testing.T) (*consoleFixture, *fakeConsoleMail) {
	t.Helper()
	fx := huntConsoleFixture(t)
	m := &fakeConsoleMail{ready: true}
	fx.srv.consoleMail = m
	fx.srv.challengeSent = make(chan struct{}, 16)
	return fx, m
}

func huntCLIToken(t *testing.T, fx *consoleFixture, address, code string) string {
	t.Helper()
	token := cliToken(t, fx, address, code)
	select {
	case <-fx.srv.cliNotified:
	case <-time.After(5 * time.Second):
		t.Fatal("CLI issuance notification did not finish")
	}
	return token
}
