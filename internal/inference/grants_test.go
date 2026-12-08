package inference

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

func TestMintValidation(t *testing.T) {
	ts, key := newGrantServer(t)
	long := strings.Repeat("k", 100)
	cases := []struct {
		name, body string
		want       wire.Error
	}{
		{"not json", `[1]`, wire.MsgNotJSON.Err("")},
		{"empty body", ``, wire.MsgNotJSON.Err("")},
		{"cap missing", `{}`, wire.MsgRequired.Err("cap")},
		{"cap null", `{"cap":null}`, wire.MsgRequired.Err("cap")},
		{"cap zero", `{"cap":"0"}`, wire.MsgGrantCap.Err("cap")},
		{"cap zero places", `{"cap":"0.000000"}`, wire.MsgGrantCap.Err("cap")},
		{"cap negative", `{"cap":"-1"}`, wire.MsgGrantCap.Err("cap")},
		{"cap plus", `{"cap":"+1"}`, wire.MsgGrantCap.Err("cap")},
		{"cap exponent", `{"cap":"1e3"}`, wire.MsgGrantCap.Err("cap")},
		{"cap seven places", `{"cap":"1.0000001"}`, wire.MsgGrantCap.Err("cap")},
		{"cap a number", `{"cap":5}`, wire.MsgGrantCap.Err("cap")},
		{"cap over the maximum", `{"cap":"1000000.000001"}`, wire.MsgGrantCapTooLarge.Err("cap")},
		{"cap far over", `{"cap":"99999999999999999999999"}`, wire.MsgGrantCapTooLarge.Err("cap")},
		{"label key team", `{"cap":"1","labels":{"team":"a"}}`, wire.MsgGrantLabelKey.Err("labels.team")},
		{"label 65 bytes", `{"cap":"1","labels":{"person":"` + strings.Repeat("a", 65) + `"}}`, wire.MsgGrantLabelValue.Err("labels.person")},
		{"label email", `{"cap":"1","labels":{"task":"a@b.example"}}`, wire.MsgGrantLabelValue.Err("labels.task")},
		{"label empty", `{"cap":"1","labels":{"task":""}}`, wire.MsgGrantLabelValue.Err("labels.task")},
		{"label a number", `{"cap":"1","labels":{"task":7}}`, wire.MsgGrantLabelValue.Err("labels.task")},
		{"labels not an object", `{"cap":"1","labels":"x"}`, wire.MsgInvalidValue.Err("labels")},
		{"models unknown alias", `{"cap":"1","models":["fast","nope"]}`, wire.MsgGrantModels.Err("models")},
		{"models not sold in eur", `{"cap":"1","models":["dollar"]}`, wire.MsgGrantModels.Err("models")},
		{"models empty name", `{"cap":"1","models":[""]}`, wire.MsgGrantModels.Err("models")},
		{"models empty list", `{"cap":"1","models":[]}`, wire.MsgInvalidValue.Err("models")},
		{"models not a list", `{"cap":"1","models":"fast"}`, wire.MsgInvalidValue.Err("models")},
		{"max_inflight 0", `{"cap":"1","max_inflight":0}`, wire.MsgGrantMaxInflight.Err("max_inflight")},
		{"max_inflight 17", `{"cap":"1","max_inflight":17}`, wire.MsgGrantMaxInflight.Err("max_inflight")},
		{"max_inflight 1.5", `{"cap":"1","max_inflight":1.5}`, wire.MsgGrantMaxInflight.Err("max_inflight")},
		{"expires_in 86401", `{"cap":"1","expires_in":86401}`, wire.MsgGrantExpiresIn.Err("expires_in")},
		{"expires_in 0", `{"cap":"1","expires_in":0}`, wire.MsgGrantExpiresIn.Err("expires_in")},
		{"token_ttl 901", `{"cap":"1","token_ttl":901}`, wire.MsgGrantTokenTTL.Err("token_ttl")},
		{"token_ttl a string", `{"cap":"1","token_ttl":"60"}`, wire.MsgGrantTokenTTL.Err("token_ttl")},
		{"unknown field", `{"cap":"1","colour":"red"}`, wire.MsgUnknownField.Err("colour")},
		{"unknown field echoed at 64 bytes", `{"cap":"1","` + long + `":1}`, wire.MsgUnknownField.Err(long[:64])},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantError(t, ts.doBody(http.MethodPost, "/carlos/v1/grants", key, c.body), c.want)
		})
	}
	if n := ts.ledger.count("CreateGrant"); n != 0 {
		t.Fatalf("%d CreateGrant calls for refused mints, want 0", n)
	}

	// F29: the renewal body is checked the same way.
	g := ts.mint(key, `{"cap":"1"}`)
	renewCases := []struct {
		name, body string
		want       wire.Error
	}{
		{"renew token_ttl 901", `{"token_ttl":901}`, wire.MsgGrantTokenTTL.Err("token_ttl")},
		{"renew token_ttl 0", `{"token_ttl":0}`, wire.MsgGrantTokenTTL.Err("token_ttl")},
		{"renew unknown field", `{"token_ttl":60,"cap":"1"}`, wire.MsgUnknownField.Err("cap")},
		{"renew not json", `nope`, wire.MsgNotJSON.Err("")},
	}
	for _, c := range renewCases {
		t.Run(c.name, func(t *testing.T) { wantError(t, ts.renewW(key, g.Grant, c.body), c.want) })
	}
	if n := ts.ledger.count("AddToken"); n != 0 {
		t.Fatalf("%d AddToken calls for refused renewals, want 0", n)
	}

	// Positive controls at every boundary.
	for _, body := range []string{
		`{"cap":"1000000"}`, `{"cap":"0.000001"}`, `{"cap":"1000000.000000"}`,
		`{"cap":"1","labels":{"person":"` + strings.Repeat("a", 64) + `","task":"T-1.a:b_c-d"}}`,
		`{"cap":"1","labels":null,"models":null}`, `{"cap":"1","models":["fast","fast","slow"]}`,
		`{"cap":"1","max_inflight":16,"expires_in":86400,"token_ttl":900}`,
		`{"cap":"1","max_inflight":1,"expires_in":1,"token_ttl":1}`,
	} {
		ts.mint(key, body)
	}
	if w := ts.renewW(key, g.Grant, `{"token_ttl":900}`); w.Code != http.StatusCreated {
		t.Fatalf("renew at the ttl maximum: %d %s", w.Code, w.Body)
	}
}

func TestMintResponseShape(t *testing.T) {
	ts, key := newGrantServer(t)
	now := ts.clock.Now()
	check := func(body string, ttl, life time.Duration) {
		t.Helper()
		w := ts.doBody(http.MethodPost, "/carlos/v1/grants", key, body)
		if w.Code != http.StatusCreated {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control %q, want no-store", cc)
		}
		var raw map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(raw))
		for k := range raw {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if want := []string{"currency", "grant", "grant_expires_at", "token", "token_expires_at"}; !slices.Equal(keys, want) {
			t.Fatalf("keys %v, want %v", keys, want)
		}
		var m minted
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(m.Grant) {
			t.Errorf("grant %q is not 16 hex", m.Grant)
		}
		if !regexp.MustCompile(`^cit1\.` + m.Grant + `\.[A-Za-z0-9_-]{43}$`).MatchString(m.Token) {
			t.Errorf("token %q is not cit1.<grant>.<secret>", m.Token)
		}
		if _, err := creds.ParseTaskToken(m.Token); err != nil {
			t.Errorf("token does not parse: %v", err)
		}
		if m.TokenExpiresAt != stamp(now.Add(ttl)) || m.GrantExpiresAt != stamp(now.Add(life)) {
			t.Errorf("expiries %s %s, want %s %s", m.TokenExpiresAt, m.GrantExpiresAt, stamp(now.Add(ttl)), stamp(now.Add(life)))
		}
		if m.Currency != "eur" {
			t.Errorf("currency %q", m.Currency)
		}
		if w := ts.authStatus(m.Token); w.Code != http.StatusOK {
			t.Errorf("minted token: %d %s", w.Code, w.Body)
		}
	}
	check(`{"cap":"12.5"}`, 900*time.Second, 86400*time.Second)
	check(`{"cap":"12.5","token_ttl":60,"expires_in":3600}`, time.Minute, time.Hour)
}

func TestMintNoCurrency402(t *testing.T) {
	ts, _ := newGrantServer(t)
	key := ts.addApp("beta", "shop") // never credited: no inference currency
	want := wire.MsgInsufficientBalance.Err("")
	want.Extra = map[string]string{"available": "0.000000"}
	wantError(t, ts.doBody(http.MethodPost, "/carlos/v1/grants", key, `{"cap":"1"}`), want)
	if n := ts.ledger.count("CreateGrant"); n != 0 {
		t.Fatalf("%d CreateGrant calls, want 0", n)
	}
}

func TestTokenExpiryNeverPastGrantDeadline(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1","expires_in":300}`) // token_ttl defaults to 900
	if g.TokenExpiresAt != g.GrantExpiresAt {
		t.Fatalf("token expires %s, after the grant's %s", g.TokenExpiresAt, g.GrantExpiresAt)
	}
	ts.clock.Advance(100 * time.Second)
	r := ts.renew(key, g.Grant)
	if r.TokenExpiresAt != g.GrantExpiresAt {
		t.Fatalf("renewed token expires %s, want the grant's %s", r.TokenExpiresAt, g.GrantExpiresAt)
	}
	ts.clock.Advance(200 * time.Second) // at the deadline
	wantError(t, ts.authStatus(r.Token), wire.MsgTokenExpired.Err(""))
	wantError(t, ts.authStatus(g.Token), wire.MsgTokenExpired.Err(""))
}

func TestRenewMintsNewSecret(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1"}`)
	ts.clock.Advance(time.Minute)
	r := ts.renew(key, g.Grant)
	if r.Token == g.Token {
		t.Fatal("renewal returned the old token")
	}
	if r.TokenExpiresAt != stamp(ts.clock.Now().Add(900*time.Second)) {
		t.Fatalf("renewed expiry %s", r.TokenExpiresAt)
	}
	if g.TokenExpiresAt == r.TokenExpiresAt {
		t.Fatal("the renewal has the old expiry")
	}
	for _, tok := range []string{g.Token, r.Token} {
		if w := ts.authStatus(tok); w.Code != http.StatusOK {
			t.Fatalf("token after renewal: %d %s", w.Code, w.Body)
		}
	}
	// The old token's expiry did not move: renewal never extends.
	ts.clock.Advance(840 * time.Second) // 900 s after the mint
	wantError(t, ts.authStatus(g.Token), wire.MsgTokenExpired.Err(""))
	if w := ts.authStatus(r.Token); w.Code != http.StatusOK {
		t.Fatalf("the renewed token: %d", w.Code)
	}
}

func TestThirdMintRetiresOldest(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1"}`)
	a := g.Token
	b := ts.renew(key, g.Grant).Token
	fa := ts.mustFlight(a, "fast")
	fb := ts.mustFlight(b, "fast")
	c := ts.renew(key, g.Grant).Token

	wantError(t, ts.authStatus(a), wire.MsgKeyInvalid.Err(""))
	for _, tok := range []string{b, c} {
		if w := ts.authStatus(tok); w.Code != http.StatusOK {
			t.Fatalf("a live token after the third mint: %d %s", w.Code, w.Body)
		}
	}
	// Retiring A cut A's flight before the 201, and only A's.
	if !cutNow(fa) || fa.cutReason != "retired" {
		t.Fatalf("A's flight not cut by retirement (reason %q)", fa.cutReason)
	}
	if cutNow(fb) {
		t.Fatal("B's flight was cut")
	}
	// A registration still holding A is refused at revalidation.
	ca, e := ts.tokenCaller(b)
	if e != nil {
		t.Fatal(e.Message)
	}
	ca.tokenHash = fa.tokenHash
	stale := ts.s.newFlight("req-stale", ca, httptest.NewRecorder())
	if e := ts.s.register(stale, "fast"); e == nil || e.Code != "invalid_api_key" {
		t.Fatalf("register with the retired token: %+v", e)
	}

	// An expired token is not live, so it is not what a renewal retires.
	ts2, key2 := newGrantServer(t)
	g2 := ts2.mint(key2, `{"cap":"1","token_ttl":60}`)
	ts2.clock.Advance(61 * time.Second)
	d := ts2.renew(key2, g2.Grant).Token
	e2 := ts2.renew(key2, g2.Grant).Token
	for _, tok := range []string{d, e2} {
		if w := ts2.authStatus(tok); w.Code != http.StatusOK {
			t.Fatalf("both live tokens work: %d %s", w.Code, w.Body)
		}
	}
	wantError(t, ts2.authStatus(g2.Token), wire.MsgTokenExpired.Err(""))
}

func TestRenewOnlyFromOpen(t *testing.T) {
	closed := wire.MsgGrantClosed.Err("")
	t.Run("closing", func(t *testing.T) {
		ts, key := newGrantServer(t)
		g := ts.mint(key, `{"cap":"1"}`)
		ts.ledger.fail("RevokeGrant", errors.New("disk full"))
		if w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("DELETE: %d", w.Code)
		}
		wantError(t, ts.renewW(key, g.Grant, ""), closed)
		if n := ts.ledger.count("AddToken"); n != 0 {
			t.Fatalf("%d AddToken calls", n)
		}
	})
	t.Run("revoked", func(t *testing.T) {
		ts, key := newGrantServer(t)
		g := ts.mint(key, `{"cap":"1"}`)
		if w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key); w.Code != http.StatusOK {
			t.Fatalf("DELETE: %d", w.Code)
		}
		wantError(t, ts.renewW(key, g.Grant, ""), closed)
	})
	t.Run("expired", func(t *testing.T) {
		ts, key := newGrantServer(t)
		g := ts.mint(key, `{"cap":"1","expires_in":60}`)
		ts.clock.Advance(time.Hour)
		wantError(t, ts.renewW(key, g.Grant, ""), closed)
		if n := ts.ledger.count("AddToken"); n != 0 {
			t.Fatalf("%d AddToken calls", n)
		}
	})
	// F27: a grant with no gate reads the store.
	t.Run("revoked, no gate", func(t *testing.T) {
		ts, key := newGrantServer(t)
		g := ts.mint(key, `{"cap":"1"}`)
		w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key)
		var first revokeResponse
		_ = json.Unmarshal(w.Body.Bytes(), &first)
		ts.evict(g.Grant)
		ts.clock.Advance(time.Minute)
		wantError(t, ts.renewW(key, g.Grant, ""), closed)
		if v := ts.grantView(key, g.Grant); v["state"] != "revoked" || v["revoked_at"] != first.RevokedAt {
			t.Fatalf("GET: %v", v)
		}
		w = ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key)
		var again revokeResponse
		if err := json.Unmarshal(w.Body.Bytes(), &again); err != nil || w.Code != http.StatusOK || again.RevokedAt != first.RevokedAt {
			t.Fatalf("DELETE again: %d %s, want revoked_at %s", w.Code, w.Body, first.RevokedAt)
		}
	})
	t.Run("expired, no gate", func(t *testing.T) {
		ts, key := newGrantServer(t)
		g := ts.mint(key, `{"cap":"1","expires_in":60}`)
		ts.evict(g.Grant)
		ts.clock.Advance(time.Hour)
		wantError(t, ts.renewW(key, g.Grant, ""), closed)
		if v := ts.grantView(key, g.Grant); v["state"] != "expired" || v["revoked_at"] != nil {
			t.Fatalf("GET: %v", v)
		}
		w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key)
		var r revokeResponse
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil || w.Code != http.StatusOK || r.RevokedAt != stamp(ts.clock.Now()) {
			t.Fatalf("DELETE: %d %s", w.Code, w.Body)
		}
		if n := ts.ledger.count("AddToken"); n != 0 {
			t.Fatalf("%d AddToken calls", n)
		}
	})
}

// P2-7: a grant at its deadline is closed by whoever looks, with no
// sweeper running.
func TestRenewAtDeadlineWithoutSweep(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1","expires_in":600}`)
	deadline := ts.clock.Now().Add(600 * time.Second)

	ts.clock.Advance(600*time.Second - time.Nanosecond)
	r := ts.renew(key, g.Grant)
	if r.TokenExpiresAt != stamp(deadline) {
		t.Fatalf("renewal at deadline - 1 ns expires %s, want %s", r.TokenExpiresAt, stamp(deadline))
	}

	ts.clock.Advance(time.Nanosecond)
	wantError(t, ts.renewW(key, g.Grant, ""), wire.MsgGrantClosed.Err(""))
	if v := ts.grantView(key, g.Grant); v["state"] != "expired" {
		t.Fatalf("GET state %v, want expired", v["state"])
	}
	if n := ts.ledger.count("AddToken"); n != 1 {
		t.Fatalf("%d AddToken calls, want 1", n)
	}
	live, err := ts.st.LiveGrants(t.Context(), deadline.Add(-time.Nanosecond))
	if err != nil || len(live) != 1 || len(live[0].Tokens) != 2 {
		t.Fatalf("token rows: %+v %v, want the grant with 2", live, err)
	}
}

func TestOtherAppsGrant404(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1"}`)
	ts.setCurrency("beta", "eur")
	others := map[string]string{
		"same account, other app": ts.addApp("acme", "blog"),
		"other account":           ts.addApp("beta", "shop"),
	}
	unknown, err := creds.NewGrantID()
	if err != nil {
		t.Fatal(err)
	}
	verbs := []struct{ method, suffix string }{
		{http.MethodGet, ""}, {http.MethodPost, "/tokens"}, {http.MethodDelete, ""},
	}
	check := func(stage string) {
		t.Helper()
		for name, other := range others {
			for _, v := range verbs {
				theirs := ts.doBody(v.method, "/carlos/v1/grants/"+g.Grant+v.suffix, other, "")
				none := ts.doBody(v.method, "/carlos/v1/grants/"+unknown+v.suffix, other, "")
				wantError(t, theirs, wire.MsgNotFoundGrant.Err(""))
				if theirs.Code != none.Code || theirs.Body.String() != none.Body.String() ||
					!headersEqual(theirs.Header(), none.Header()) {
					t.Fatalf("%s, %s %s %s: another app's grant differs from an unknown one:\n%d %v %s\n%d %v %s",
						stage, name, v.method, v.suffix, theirs.Code, theirs.Header(), theirs.Body,
						none.Code, none.Header(), none.Body)
				}
			}
		}
	}
	check("gate")
	// Nothing changed: still open and its token works.
	if v := ts.grantView(key, g.Grant); v["state"] != "open" {
		t.Fatalf("state %v after other apps' requests", v["state"])
	}
	if w := ts.authStatus(g.Token); w.Code != http.StatusOK {
		t.Fatalf("token: %d", w.Code)
	}
	ts.evict(g.Grant)
	check("no gate")
}

func headersEqual(a, b http.Header) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

func TestMintRateLimit(t *testing.T) {
	ts, key := newGrantServer(t)
	other := ts.addApp("acme", "blog")
	g := ts.mint(key, `{"cap":"1"}`)
	// 20 in one second, grants and renewals mixed (reading 13).
	for i := 1; i < 20; i++ {
		if i%2 == 0 {
			ts.mint(key, `{"cap":"1"}`)
		} else {
			ts.renew(key, g.Grant)
		}
	}
	rate := wire.MsgRateMint.Err("")
	wantError(t, ts.doBody(http.MethodPost, "/carlos/v1/grants", key, `{"cap":"1"}`), rate)
	wantError(t, ts.renewW(key, g.Grant, ""), rate)
	// Another app has its own bucket.
	ts.mint(other, `{"cap":"1"}`)

	ts.clock.Advance(time.Second)
	ts.renew(key, g.Grant)
	ts.mint(key, `{"cap":"1"}`)
}

func TestOpenGrantLimit(t *testing.T) {
	// F19: the limiter is set out of the way, so only the open-grant limit
	// refuses.
	ts, key := newGrantServer(t, withConfig(func(c *Config) { c.MintsPerSecond = 1_000_000 }))
	open := func() int {
		t.Helper()
		f, err := ts.st.HeartbeatFacts(t.Context(), ts.clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		return f.OpenGrants["acme"]
	}
	// All but two open grants are seeded in one transaction (2,000 mints
	// would fsync 2,000 commits); the last two are real mints, and every
	// refusal below goes through the handler and CreateGrant's count.
	seeded := ts.seedOpenGrants("acme", "shop", DefaultOpenGrantsPerApp-2)
	grants := []string{ts.mint(key, `{"cap":"1"}`).Grant, ts.mint(key, `{"cap":"1"}`).Grant}
	full := wire.MsgRateOpenGrants.Err("")
	wantError(t, ts.doBody(http.MethodPost, "/carlos/v1/grants", key, `{"cap":"1"}`), full)
	if n := open(); n != DefaultOpenGrantsPerApp {
		t.Fatalf("%d open, want %d", n, DefaultOpenGrantsPerApp)
	}
	revoke := func(id string) {
		t.Helper()
		if w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+id, key); w.Code != http.StatusOK {
			t.Fatalf("DELETE: %d %s", w.Code, w.Body)
		}
	}
	revoke(grants[0])
	ts.mint(key, `{"cap":"1"}`)
	revoke(seeded[0]) // no gate: the store's path (F27)
	if n := open(); n != DefaultOpenGrantsPerApp-1 {
		t.Fatalf("%d open, want %d", n, DefaultOpenGrantsPerApp-1)
	}

	// Eight mints released together: exactly one fits.
	start := make(chan struct{})
	codes := make([]int, 8)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			<-start
			w := ts.doBody(http.MethodPost, "/carlos/v1/grants", key, `{"cap":"1"}`)
			codes[i] = w.Code
		})
	}
	close(start)
	wg.Wait()
	created, refused := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusTooManyRequests:
			refused++
		}
	}
	if created != 1 || refused != 7 {
		t.Fatalf("codes %v: %d created, %d refused; want 1 and 7", codes, created, refused)
	}
	if n := open(); n != DefaultOpenGrantsPerApp {
		t.Fatalf("%d open, want %d", n, DefaultOpenGrantsPerApp)
	}
}

// seedOpenGrants writes n open grants of account/app straight into the
// database in one transaction and returns their ids. They have no gate and
// no token: only the open-grant count sees them.
func (ts *testServer) seedOpenGrants(account, app string, n int) []string {
	ts.t.Helper()
	raw, err := sql.Open("sqlite", ts.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		ts.t.Fatal(err)
	}
	defer raw.Close()
	tx, err := raw.Begin()
	if err != nil {
		ts.t.Fatal(err)
	}
	now := ts.clock.Now()
	ids := make([]string, 0, n)
	for range n {
		id, err := creds.NewGrantID()
		if err != nil {
			ts.t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO grants (id, account, app, incarnation, cap, spent, max_inflight,
			deadline, created_at, box) VALUES (?, ?, ?, 'inc-1', 1000000, 0, 2, ?, ?, 'box-1')`,
			id, account, app, now.Add(time.Hour).UnixNano(), now.UnixNano()); err != nil {
			ts.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := tx.Commit(); err != nil {
		ts.t.Fatal(err)
	}
	return ids
}

func TestGetGrantShowsNoSecrets(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"12.5","labels":{"person":"p-1","task":"t-1"},"models":["fast"],"token_ttl":600}`)
	ts.clock.Advance(time.Minute)
	r := ts.renew(key, g.Grant)
	ts.mustFlight(r.Token, "fast")

	w := ts.do(http.MethodGet, "/carlos/v1/grants/"+g.Grant, key)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	for _, tok := range []string{g.Token, r.Token} {
		tt, err := creds.ParseTaskToken(tok)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{tok, tt.Secret, creds.Hash(tt.Secret)} {
			if strings.Contains(body, secret) {
				t.Fatalf("GET shows a token, secret or hash: %s", body)
			}
		}
	}
	if strings.Contains(body, "cit1") || strings.Contains(body, "hash") {
		t.Fatalf("GET mentions a token or hash: %s", body)
	}
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"cap", "grant", "grant_expires_at", "held", "in_flight", "labels", "models", "revoked_at",
		"settling", "spent", "state", "tokens"}
	if !slices.Equal(keys, want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
	created := ts.clock.Now().Add(-time.Minute)
	exp := `{"cap":"12.500000","grant":"` + g.Grant + `","grant_expires_at":"` + stamp(created.Add(24*time.Hour)) +
		`","held":"0.000000","in_flight":1,"labels":{"person":"p-1","task":"t-1"},"models":["fast"],"revoked_at":null,` +
		`"settling":0,"spent":"0.000000","state":"open","tokens":[{"expires_at":"` + stamp(created.Add(600*time.Second)) +
		`"},{"expires_at":"` + stamp(ts.clock.Now().Add(900*time.Second)) + `"}]}`
	var got, wantV any
	_ = json.Unmarshal([]byte(exp), &wantV)
	got = v
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(wantV)
	if string(gb) != string(wb) {
		t.Fatalf("GET\n%s\nwant\n%s", gb, wb)
	}
}

// Astra r1 I1: a models list near the body limit is checked in linear
// time. 300,000 distinct names fill about 3 MB; deduplicating them by
// scanning the list so far is ~4.5e10 comparisons, minutes of CPU, before
// the limiter runs. Linear, it is milliseconds.
func TestMintModelsLinear(t *testing.T) {
	ts, key := newGrantServer(t)
	const n = 300_000
	var b strings.Builder
	b.WriteString(`{"cap":"1","models":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"m%07d"`, i)
	}
	b.WriteString(`]}`)
	body := b.String()
	if int64(len(body)) > DefaultMaxBody {
		t.Fatalf("body %d bytes, over the limit", len(body))
	}
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() { got <- ts.doBody(http.MethodPost, "/carlos/v1/grants", key, body) }()
	select {
	case w := <-got:
		wantError(t, w, wire.MsgGrantModels.Err("models"))
	case <-time.After(5 * time.Second):
		t.Fatal("a 300,000-name models list took over 5 s to check")
	}
	// Duplicates are still dropped, keeping the first order.
	if got, e := parseModels(json.RawMessage(`["slow","fast","slow","fast"]`)); e != nil || !slices.Equal(got, []string{"slow", "fast"}) {
		t.Fatalf("parseModels: %v %+v", got, e)
	}
}

// Astra final 4 (§4.2): GET's settling 0 comes only with the final spend.
// A revoked grant's last settlement commits between GET's store read and
// its settling count; GET may report the old money with settling 1, never
// with settling 0. Once it settles, GET shows settling 0 and the spend.
func TestGrantGetSettlingNeverStale(t *testing.T) {
	h := &hooks{}
	settled := make(chan struct{}, 1)
	h.afterSettle = func() { settled <- struct{}{} }
	rs := newRelayServer(t, relayHooks(h))
	g := rs.mint(rs.key, `{"cap":"1"}`)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rs.startStream(g.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	if w := rs.doBody(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key, ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
	s.wantStreamAborted(t)

	rs.ledger.after("Grant", func() {
		close(rel)
		recv(t, settled, "the last settlement")
	})
	if v := rs.grantView(rs.key, g.Grant); v["settling"] == float64(0) && (v["spent"] != "0.000075" || v["held"] != "0.000000") {
		t.Fatalf("GET %v: settling 0 with money read before the last settlement", v)
	}
	rs.quiesce()
	if v := rs.grantView(rs.key, g.Grant); v["settling"] != float64(0) || v["spent"] != "0.000075" || v["held"] != "0.000000" {
		t.Fatalf("GET after settling: %v, want settling 0, spent 0.000075, held 0", v)
	}
}

// Astra final 4, the admission side: a hold that has committed but not yet
// reached s.pumps is money in flight too. With a request paused there and
// its grant revoked, GET shows the hold with settling 1, never settling 0.
func TestGrantGetCountsCommittedAdmission(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.afterOpenHold = p.hook
	rs := newRelayServer(t, relayHooks(h))
	g := rs.mint(rs.key, `{"cap":"1"}`)
	ch := rs.postAsync(g.Token, chatBody("fast", ""))
	p.reached(t)
	if w := rs.doBody(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key, ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
	if v := rs.grantView(rs.key, g.Grant); v["held"] == "0.000000" || v["settling"] != float64(1) {
		t.Fatalf("GET %v: want the committed hold with settling 1", v)
	}
	p.let()
	wantAborted(t, recv(t, ch, "the response"))
	rs.quiesce()
	if st := rs.settledOnly(); st.Reason != store.ReasonVendorRefused || st.Charge != 0 {
		t.Fatalf("settled %s charge %d, want vendor_refused 0 (cut before the dial)", st.Reason, st.Charge)
	}
}

// Astra final 5: a durably revoked grant's gate leaves memory once its
// flights are cut, so mint-and-revoke churn cannot grow the gateway past
// its bound. Revoked grants stay revoked through the store: a repeat
// DELETE answers the same revoked_at, GET says revoked, the old token is
// refused. A failed revoke keeps its tombstone gate, closing.
func TestRevokedGatesEvicted(t *testing.T) {
	ts, key := newGrantServer(t)
	revoke := func(grant string) (*httptest.ResponseRecorder, revokeResponse) {
		t.Helper()
		w := ts.doBody(http.MethodDelete, "/carlos/v1/grants/"+grant, key, "")
		var rv revokeResponse
		_ = json.Unmarshal(w.Body.Bytes(), &rv)
		return w, rv
	}
	var first minted
	var firstAt string
	for i := range 50 {
		g := ts.mint(key, `{"cap":"1"}`)
		w, rv := revoke(g.Grant)
		if w.Code != http.StatusOK {
			t.Fatalf("DELETE %d: %d %s", i, w.Code, w.Body)
		}
		if i == 0 {
			first, firstAt = g, rv.RevokedAt
		}
		ts.clock.Advance(time.Second)
	}
	ts.s.gatesMu.Lock()
	n := len(ts.s.gates)
	ts.s.gatesMu.Unlock()
	if n != 0 {
		t.Fatalf("%d gates held after 50 mint-and-revoke cycles, want 0", n)
	}
	if w, rv := revoke(first.Grant); w.Code != http.StatusOK || rv.RevokedAt != firstAt {
		t.Fatalf("repeat DELETE: %d %s, want 200 with revoked_at %s", w.Code, w.Body, firstAt)
	}
	if v := ts.grantView(key, first.Grant); v["state"] != "revoked" {
		t.Fatalf("GET: state %v, want revoked", v["state"])
	}
	if w := ts.authStatus(first.Token); w.Code != http.StatusUnauthorized {
		t.Fatalf("the revoked grant's token: %d, want 401", w.Code)
	}

	g := ts.mint(key, `{"cap":"1"}`)
	ts.ledger.failTimes("RevokeGrant", 1, errBoom)
	if w, _ := revoke(g.Grant); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed DELETE: %d %s, want 503", w.Code, w.Body)
	}
	gt := ts.s.gateFor(g.Grant)
	if gt == nil {
		t.Fatal("a failed revoke dropped its tombstone gate")
	}
	gt.mu.Lock()
	st := gt.state
	gt.mu.Unlock()
	if st != gateClosing {
		t.Fatalf("tombstone state %d, want closing", st)
	}
	if w := ts.authStatus(g.Token); w.Code != http.StatusUnauthorized {
		t.Fatalf("a closing grant's token: %d, want 401", w.Code)
	}
}

// ---- grant finality comes from one store read (rereview N1, Astra 4) ----

// getGrant is GET /carlos/v1/grants/{grant} as a map; safe off the test
// goroutine.
func (ts *testServer) getGrant(key, grant string) (int, map[string]any) {
	w := ts.do(http.MethodGet, "/carlos/v1/grants/"+grant, key)
	var v map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	return w.Code, v
}

// wantInFlight fails unless GET reports grant's money as not final: a hold
// still open, settling above 0.
func (ts *testServer) wantInFlight(key, grant string) {
	ts.t.Helper()
	if code, v := ts.getGrant(key, grant); code != http.StatusOK || v["settling"] == float64(0) || v["held"] == "0.000000" {
		ts.t.Fatalf("GET: %d %v, want settling above 0 with the open hold", code, v)
	}
}

// wantFinal fails unless GET reports settling 0, nothing held and spent.
func (ts *testServer) wantFinal(key, grant, spent string) {
	ts.t.Helper()
	if code, v := ts.getGrant(key, grant); code != http.StatusOK || v["settling"] != float64(0) || v["held"] != "0.000000" || v["spent"] != spent {
		ts.t.Fatalf("GET: %d %v, want settling 0, held 0, spent %s", code, v, spent)
	}
}

// grantHold opens a hold for id on grant straight in the store, as a
// request of an earlier process or a lost commit would leave it.
func (ts *testServer) grantHold(id, grant string, firstByte bool, ttl time.Duration) {
	ts.t.Helper()
	ctx, now := ts.t.Context(), ts.clock.Now()
	err := ts.st.OpenHold(ctx, store.Hold{
		RequestID: id, Account: "acme", App: "shop", Grant: grant, Alias: "fast", Vendor: "v", VendorModel: "vendor-model-1",
		Currency: "eur", Amount: directAmount, EstInputTokens: 10, MaxOutputTokens: 10, Price: fastSnapshot(),
		OpenedAt: now, ExpiresAt: now.Add(ttl),
	})
	if err != nil {
		ts.t.Fatalf("OpenHold %s: %v", id, err)
	}
	if firstByte {
		if err := ts.st.MarkFirstByte(ctx, id, now); err != nil {
			ts.t.Fatalf("MarkFirstByte %s: %v", id, err)
		}
	}
}

// Rereview N1: GET begins while the grant is open and idle; before it
// reads the store, a request commits its hold and the grant is revoked,
// its stream cut and its upstream still running. GET must report the hold
// as settling, never settling 0 beside money that will still change.
func TestGrantFinalityAcrossRevoke(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1"}`)
	p := newPause(t)
	rs.ledger.pauseAt("Grant", p)
	type answer struct {
		code int
		v    map[string]any
	}
	got := make(chan answer, 1)
	go func() {
		code, v := rs.getGrant(rs.key, g.Grant)
		got <- answer{code, v}
	}()
	p.reached(t)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rs.startStream(g.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	if w := rs.doBody(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key, ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
	s.wantStreamAborted(t)
	p.let()
	if a := recv(t, got, "GET"); a.code != http.StatusOK || a.v["settling"] == float64(0) || a.v["held"] == "0.000000" {
		t.Fatalf("GET: %d %v, want settling above 0 with the open hold", a.code, a.v)
	}
	rs.wantInFlight(rs.key, g.Grant)
	close(rel)
	rs.quiesce()
	rs.wantFinal(rs.key, g.Grant, "0.000075")
}

// Rereview N1, the release path: a request's hold commits after Drain's
// decision and its release fails, so the release is queued with no pump.
// Until a release commits, GET reports the hold as settling; the next
// start's recovery releases it, and GET is then final at 0.
func TestGrantFinalityUnsentRelease(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.afterOpenHold = p.hook
	rs := newRelayServer(t, relayHooks(h))
	g := rs.mint(rs.key, `{"cap":"1"}`)
	ch := rs.postAsync(g.Token, chatBody("fast", ""))
	p.reached(t)
	drained := rs.startDrain(t.Context())
	rs.clock.advanceTo(t, DrainFor)
	recv(t, drained, "Drain")
	rs.ledger.fail("Settle", errBoom)
	p.let()
	wantRefusal(t, recv(t, ch, "the response"), drainingErr())
	if w := rs.doBody(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key, ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE while draining: %d %s", w.Code, w.Body)
	}
	rs.wantInFlight(rs.key, g.Grant)

	nrs := rs.restart()
	nrs.wantFinal(nrs.key, g.Grant, "0.000000")
}

// The restart case: outcomes queued by recovery or by the sweeper have no
// pump, but their holds stay open until they commit. GET reports each as
// settling until its retry commits, then settling 0 with the final spend.
func TestGrantFinalityQueuedWithoutPump(t *testing.T) {
	t.Run("recovery", func(t *testing.T) {
		rs := newRelayServer(t)
		g := rs.mint(rs.key, `{"cap":"1"}`)
		rs.grantHold("00000000000000a1", g.Grant, true, DefaultHoldTTL)
		nrs := rs.restart(relayBuild(withoutRecover()))
		nrs.ledger.fail("Settle", errBoom)
		if err := nrs.s.Recover(t.Context()); err != nil || nrs.s.state() != ready {
			t.Fatalf("Recover: %v, state %v", err, nrs.s.state())
		}
		nrs.wantInFlight(nrs.key, g.Grant)
		nrs.ledger.fail("Settle", nil)
		settles := settleResults(nrs.ledger)
		nrs.clock.advanceTo(t, retryFirst)
		commitsOf(t, settles, "00000000000000a1")
		nrs.quiesce()
		nrs.wantFinal(nrs.key, g.Grant, FormatMicro(directAmount)) // restart, at the hold
	})
	t.Run("sweeper", func(t *testing.T) {
		rs := newRelayServer(t)
		g := rs.mint(rs.key, `{"cap":"1"}`)
		rs.grantHold("00000000000000a2", g.Grant, false, time.Minute)
		rs.clock.Advance(2 * time.Minute)
		rs.ledger.fail("Settle", errBoom)
		rs.s.sweepTick(t.Context())
		if !rs.queued("00000000000000a2") {
			t.Fatal("the sweep's release is not queued")
		}
		rs.wantInFlight(rs.key, g.Grant)
		rs.ledger.fail("Settle", nil)
		rs.s.sweepTick(t.Context()) // retries the queue
		rs.quiesce()
		rs.wantFinal(rs.key, g.Grant, "0.000000") // sweep_release, 0
	})
}

// Rereview 2 (N1, the retained gate): GET pauses once it has read what it
// answers from (before this fix: holding the gate pointer). Meanwhile a
// request commits its hold and DELETE revokes, cuts and evicts. GET's
// answer must be one consistent snapshot: open with settling 0 from before
// the revoke, or revoked with the open hold counted, never revoked with
// settling 0 beside money still to change.
func TestGrantGetRetainedGate(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.afterGrantRead = p.hook
	rs := newRelayServer(t, relayHooks(h))
	g := rs.mint(rs.key, `{"cap":"1"}`)
	type answer struct {
		code int
		v    map[string]any
	}
	got := make(chan answer, 1)
	go func() {
		code, v := rs.getGrant(rs.key, g.Grant)
		got <- answer{code, v}
	}()
	p.reached(t)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rs.startStream(g.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	if w := rs.doBody(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key, ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
	s.wantStreamAborted(t)
	p.let()
	a := recv(t, got, "GET")
	open := a.v["state"] == "open" && a.v["settling"] == float64(0) && a.v["held"] == "0.000000" && a.v["revoked_at"] == nil
	revoked := a.v["state"] == "revoked" && a.v["settling"] != float64(0) && a.v["held"] != "0.000000"
	if a.code != http.StatusOK || !(open || revoked) {
		t.Fatalf("GET: %d %v, want one snapshot: open and idle, or revoked with the hold settling", a.code, a.v)
	}
	close(rel)
	rs.quiesce()
	rs.wantFinal(rs.key, g.Grant, "0.000075")
}

// The invariant of grant GET (§4.2), on every answer: settling 0 comes
// with nothing held, and a revoked grant with settling 0 shows its final
// spend. Each seed orders three gated streams' starts and releases and one
// DELETE at random, and before any step may pause one GET at
// afterGrantRead across the next one or two steps; GETs also run
// throughout on their own goroutine and once after every step.
func TestGrantGetSeededInterleavings(t *testing.T) {
	for seed := range uint64(64) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { grantGetRun(t, rand.New(rand.NewPCG(seed, 0x6e7))) })
	}
}

// getSpan is one GET held at afterGrantRead while steps run.
type getSpan struct{ reached, release chan struct{} }

func grantGetRun(t *testing.T, r *rand.Rand) {
	var pending atomic.Pointer[getSpan]
	hook := func() {
		runtime.Gosched()
		if sp := pending.Swap(nil); sp != nil {
			close(sp.reached)
			<-sp.release
		}
	}
	rs := newRelayServer(t, relayHooks(&hooks{afterGrantRead: hook}))
	g := rs.mint(rs.key, `{"cap":"1","max_inflight":4}`)

	// The schedule: a permutation of start i, release i (i < 3) and the
	// DELETE. A release before its start, or a start after the DELETE, does
	// nothing.
	const n = 3
	type step struct {
		kind string // "start", "release", "revoke"
		i    int
	}
	var plan []step
	for i := range n {
		plan = append(plan, step{"start", i}, step{"release", i})
	}
	plan = append(plan, step{"revoke", 0})
	r.Shuffle(len(plan), func(a, b int) { plan[a], plan[b] = plan[b], plan[a] })
	started, revoked := map[int]bool{}, false
	rels := make([]chan struct{}, n)
	run := func(st step) {
		switch {
		case st.kind == "start" && !revoked:
			rels[st.i] = make(chan struct{})
			rs.fake.Push(vendortest.Script{Gate: 1, Release: rels[st.i]})
			s := rs.startStream(g.Token, streamBody(true))
			s.next(t)
			recv(t, rs.fake.Gated(), "a stream's gate")
			started[st.i] = true
		case st.kind == "release" && rels[st.i] != nil:
			close(rels[st.i])
			rels[st.i] = nil
		case st.kind == "revoke":
			if w := rs.doBody(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key, ""); w.Code != http.StatusOK {
				t.Fatalf("DELETE: %d %s", w.Code, w.Body)
			}
			revoked = true
		}
	}

	var answers []map[string]any
	spanned := make(chan map[string]any, len(plan))
	stop, polled := make(chan struct{}), make(chan []map[string]any, 1)
	go func() {
		var got []map[string]any
		for {
			select {
			case <-stop:
				polled <- got
				return
			default:
			}
			if code, v := rs.getGrant(rs.key, g.Grant); code == http.StatusOK {
				got = append(got, v)
			}
		}
	}()
	var open *getSpan
	left, launched := 0, 0
	for _, st := range plan {
		if open == nil && r.IntN(2) == 0 {
			open = &getSpan{reached: make(chan struct{}), release: make(chan struct{})}
			pending.Store(open)
			go func() {
				_, v := rs.getGrant(rs.key, g.Grant)
				spanned <- v
			}()
			launched++
			recv(t, open.reached, "a GET held at afterGrantRead")
			left = 1 + r.IntN(3)
		}
		run(st)
		if open != nil {
			if left--; left == 0 {
				close(open.release)
				open = nil
			}
		}
		if _, v := rs.getGrant(rs.key, g.Grant); v != nil {
			answers = append(answers, v)
		}
	}
	if open != nil {
		close(open.release)
	}
	for i, rel := range rels {
		if rel != nil {
			close(rel)
			rels[i] = nil
		}
	}
	for range launched {
		if v := recv(t, spanned, "a held GET"); v != nil {
			answers = append(answers, v)
		}
	}
	close(stop)
	answers = append(answers, recv(t, polled, "the GET poller")...)
	rs.quiesce()
	final := FormatMicro(Micro(75 * len(started)))
	rs.wantFinal(rs.key, g.Grant, final)
	for _, v := range answers {
		if v["settling"] == float64(0) && v["held"] != "0.000000" {
			t.Fatalf("GET %v: settling 0 with money held", v)
		}
		if v["state"] == "revoked" && v["settling"] == float64(0) && v["spent"] != final {
			t.Fatalf("GET %v: revoked with settling 0, but the final spend is %s", v, final)
		}
	}
}
