package console

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func keptFixture(t *testing.T) (*Server, string, string, claimOp) {
	t.Helper()
	seed, _, demoToken := claimTestServer(t)
	fk := newFakeKeymail(t, "claimant@keymail.dev")
	cfg := seed.cfg
	cfg.Keymail = fk.srv.URL
	s, err := NewServer(cfg, seed.store)
	if err != nil {
		t.Fatal(err)
	}
	s.demoClaimTestEnabled = true
	f, flow := claimProved(t, s, demoToken, "kept-person@example.com")
	a, _, err := s.chooseDemoClaimAccount(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": flow, "accountId": a.Sqid})
	if w.Code != 202 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	link, _ := body["kept_url"].(string)
	u, err := url.Parse(link)
	if err != nil || u.Scheme+"://"+u.Host != cfg.Origin || u.Path != "/demo/claim/kept" || u.RawQuery != "" || !strings.HasPrefix(u.Fragment, "k=") {
		t.Fatalf("missing/invalid kept_url")
	}
	token := strings.TrimPrefix(u.Fragment, "k=")
	b, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(b) != 32 {
		t.Fatal("kept token is not 256 bits")
	}
	op, err := s.store.demoClaimOpForFlow(t.Context(), f.Hash)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := s.store.AccountByID(op.Target.AccountID)
	if err != nil || acct == nil || acct.Name != f.Person {
		t.Fatal("fixture must mint an account named by the claimant email", err)
	}
	return s, token, flow, op
}

func TestDemoClaimKeptExchange(t *testing.T) {
	var logs bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(before)
	s, token, flow, op := keptFixture(t)
	b := &claimBrowser{t: t, s: s}
	w := b.request("GET", "/demo/claim/kept", nil)
	if w.Code != 200 || b.nonce == "" || strings.Contains(w.Body.String(), token) {
		t.Fatal("shell")
	}
	w = b.post("/demo/claim/kept", url.Values{"keptToken": {token}})
	if w.Code != 303 || w.Header().Get("Location") != "/demo/claim" {
		t.Fatalf("exchange %d %s", w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name != demoClaimBrowserCookie || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/demo/claim" {
			t.Fatal("unexpected credential")
		}
	}
	if b.session != "" || claimBrowserCount(t, s, "sessions") != 0 {
		t.Fatal("exchange signed in")
	}
	page := b.request("GET", "/demo/claim", nil).Body.String()
	if !strings.Contains(page, `data-state="claiming"`) || strings.Contains(page, op.Person) {
		t.Fatal("progress/identity")
	}
	if w = b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 401 {
		t.Fatal("replayed kept token")
	}
	for _, path := range []string{"/demo/claim/select", "/demo/claim/prove", "/demo/claim/retry", "/demo/claim/abort"} {
		if w = b.post(path, url.Values{"accountId": {op.Target.Sqid}, "email": {"other@example.com"}}); w.Code < 400 {
			t.Fatalf("mutation allowed: %s", path)
		}
	}
	for _, phase := range []string{"copying", "done"} {
		if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=? WHERE id=?`, phase, op.ID); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/demo/claim/status", nil)
		r.Header.Set("Origin", s.cfg.Origin)
		r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: b.cookie})
		w = httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), op.Person) || strings.Contains(w.Body.String(), "accountId") {
			t.Fatal("status authority")
		}
	}
	for i := 0; i < 2; i++ {
		page = b.request("GET", "/demo/claim", nil).Body.String()
		if !strings.Contains(page, `data-state="claimed"`) || strings.Contains(page, `data-reveal="true"`) {
			t.Fatal("reload must be settled after progress")
		}
		if keptPageHasAccountID(page, op) {
			t.Fatal("status cookie leaked account ID outside public app URL")
		}
		for _, private := range []string{op.Person, `class="claim-next"`, `id="claim-agent-command"`, `id="claim-source-command"`} {
			if strings.Contains(page, private) {
				t.Fatalf("status cookie that did not complete the claim leaked %q", private)
			}
		}
	}
	replay := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": flow, "accountId": op.Target.Sqid})
	r := httptest.NewRequest("GET", "/api/demo/claims/status", nil)
	r.Header.Set("Authorization", "Bearer "+flow)
	poll := httptest.NewRecorder()
	s.mux.ServeHTTP(poll, r)
	for _, response := range []string{replay.Body.String(), poll.Body.String(), page, logs.String()} {
		if strings.Contains(response, token) || strings.Contains(response, "kept_url") {
			t.Fatal("kept secret repeated/leaked")
		}
	}
}

func TestDemoClaimKeptRefusals(t *testing.T) {
	s, token, flow, op := keptFixture(t)
	b := &claimBrowser{t: t, s: s}
	b.request("GET", "/demo/claim/kept", nil)
	wrong, _ := randomToken()
	var baseline string
	for _, raw := range []string{"", "garbled", token + "=", wrong, flow} {
		w := b.post("/demo/claim/kept", url.Values{"keptToken": {raw}})
		if w.Code != 401 {
			t.Fatalf("invalid token accepted: %d", w.Code)
		}
		if baseline == "" {
			baseline = w.Body.String()
		}
		if w.Body.String() != baseline || len(w.Result().Cookies()) != 0 {
			t.Fatal("distinguishable refusal")
		}
	}
	for _, condition := range []string{"wrong nonce", "no cookie", "cross origin", "cross site", "query", "other operation"} {
		t.Run(condition, func(t *testing.T) {
			form := url.Values{"keptToken": {token}, "nonce": {b.nonce}, "csrf": {""}}
			path := "/demo/claim/kept"
			if condition == "wrong nonce" {
				form.Set("nonce", "bad")
			}
			if condition == "query" {
				path += "?keptToken=" + token
			}
			if condition == "other operation" {
				form.Set("operation_id", "another")
			}
			r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", s.cfg.Origin)
			if condition != "no cookie" {
				r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: b.cookie})
			}
			if condition == "cross origin" {
				r.Header.Set("Origin", "https://evil.example")
			}
			if condition == "cross site" {
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code < 400 || len(w.Result().Cookies()) != 0 {
				t.Fatal("request accepted")
			}
		})
	}
	for _, phase := range []string{"reserved", "done", "aborted"} {
		if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET source_expires_at=1,phase=? WHERE id=?`, phase, op.ID); err != nil {
			t.Fatal(err)
		}
		// Past the source expiry no phase revives the link, not even an
		// abort that finishes late.
		w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}})
		if w.Code != 401 || w.Body.String() != baseline {
			t.Fatalf("expiry refusal (%s)", phase)
		}
	}
	// Flow cleanup must not break the aborted result or accidentally bind it to
	// another operation whose expired flow hash is also empty.
	if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET flow_hash='',phase='aborted',source_expires_at=? WHERE id=?`, time.Now().Add(time.Hour).Unix(), op.ID); err != nil {
		t.Fatal(err)
	}
	if w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 303 {
		t.Fatalf("aborted-until-pruned: %d", w.Code)
	}
	if !strings.Contains(b.request("GET", "/demo/claim", nil).Body.String(), `data-state="aborted"`) {
		t.Fatal("aborted status unavailable")
	}
	if _, err := s.store.db.Exec(`DELETE FROM demo_claim_ops WHERE id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.request("GET", "/demo/claim", nil).Body.String(), `data-state="aborted"`) {
		t.Fatal("pruned status readable")
	}
	if w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 401 || w.Body.String() != baseline {
		t.Fatal("pruned refusal")
	}
}

func TestDemoClaimKeptDoneAndAtomic(t *testing.T) {
	s, token, _, op := keptFixture(t)
	if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='done' WHERE id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	const count = 8
	bs := make([]*claimBrowser, count)
	for i := range bs {
		bs[i] = &claimBrowser{t: t, s: s}
		bs[i].request("GET", "/demo/claim/kept", nil)
	}
	results := make(chan int, count)
	for i, b := range bs {
		go func(i int, b *claimBrowser) {
			w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}})
			if w.Code == 303 {
				results <- i
			} else if w.Code == 401 {
				results <- -1
			} else {
				results <- -2
			}
		}(i, b)
	}
	winner := -1
	for range bs {
		i := <-results
		if i == -2 {
			t.Fatal("unexpected exchange failure")
		}
		if i >= 0 {
			if winner >= 0 {
				t.Fatal("two exchanges succeeded")
			}
			winner = i
		}
	}
	if winner < 0 {
		t.Fatal("no exchange succeeded")
	}
	b := bs[winner]
	if page := b.request("HEAD", "/demo/claim", nil); page.Code != 200 {
		t.Fatal("HEAD")
	}
	for i := 0; i < 2; i++ {
		page := b.request("GET", "/demo/claim", nil).Body.String()
		if !strings.Contains(page, `data-state="claimed"`) || strings.Contains(page, `data-reveal="true"`) != (i == 0) {
			t.Fatal("reveal not once")
		}
		if keptPageHasAccountID(page, op) {
			t.Fatal("kept page leaked account ID outside public app URL")
		}
		for _, secret := range []string{token, op.Person, `class="claim-next"`, `id="claim-agent-command"`, `id="claim-source-command"`, `action="/demo/claim/select"`} {
			if strings.Contains(page, secret) {
				t.Fatal("status page leaked authority/identity")
			}
		}
	}
}

func TestDemoClaimKeptGatesAndLimit(t *testing.T) {
	s, token, _, _ := keptFixture(t)
	b := &claimBrowser{t: t, s: s}
	b.request("GET", "/demo/claim/kept", nil)
	for _, gate := range []string{"admission", "host", "serving", "claims"} {
		switch gate {
		case "admission":
			s.demoClaimTestEnabled = false
			s.cfg.Demo.ClaimEnabled = false
		case "claims":
			s.store.gate = &claimGate{}
		case "host":
			s.cfg.HostClaim = true
		case "serving":
			s.cfg.Demo.Enabled = false
		}
		if w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 503 {
			t.Fatal("gate allowed exchange")
		}
		s.store.gate = nil
		s.demoClaimTestEnabled = true
		s.cfg.HostClaim = false
		s.cfg.Demo.Enabled = true
	}
	if _, err := s.store.db.Exec(`UPDATE demo_serving SET enabled=0`); err != nil {
		t.Fatal(err)
	}
	if w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 401 {
		t.Fatal("durable serving switch allowed exchange")
	}
	if _, err := s.store.db.Exec(`UPDATE demo_serving SET enabled=1`); err != nil {
		t.Fatal(err)
	}
	// The serving refusal also spent a submission from the shared limiter.
	s.limits = emailLimits{}
	// The same limiter is used by the intent door; malformed tokens count too.
	for i := 0; i < 30; i++ {
		if w := b.post("/demo/claim/kept", url.Values{"keptToken": {"bad"}}); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	if w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 429 {
		t.Fatal("no rate limit")
	}
}

func TestDemoClaimKeptOperationIsolation(t *testing.T) {
	s, token, flow, op := keptFixture(t)
	in := demoTestAdmission(t, s.cfg.Demo)
	if _, err := s.store.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	f, flow2 := claimProved(t, s, in.Identity.Token, op.Person)
	w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": flow2, "accountId": op.Target.Sqid})
	// Mixed numeric fields require extracting the URL separately.
	var response struct {
		Kept string `json:"kept_url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Kept == "" {
		t.Fatal("second operation not created")
	}
	u, _ := url.Parse(response.Kept)
	token2 := strings.TrimPrefix(u.Fragment, "k=")
	op2, err := s.store.demoClaimOpForFlow(t.Context(), f.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`UPDATE demo_claim_ops SET phase='done' WHERE id=?`, op2.ID); err != nil {
		t.Fatal(err)
	}
	b := &claimBrowser{t: t, s: s}
	b.request("GET", "/demo/claim/kept", nil)
	if w = b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	r := httptest.NewRequest("GET", "/demo/claim/status?operation_id="+op2.ID, nil)
	r.Header.Set("Origin", s.cfg.Origin)
	r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: b.cookie})
	w = httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal("operation override accepted")
	}
	page := b.request("GET", "/demo/claim", nil).Body.String()
	if !strings.Contains(page, `data-state="claiming"`) {
		t.Fatal("wrong operation")
	}
	// Agent flow tokens, demo tokens and status cookies are separate capabilities.
	for _, raw := range []string{token, token2, b.cookie} {
		r = httptest.NewRequest("GET", "/api/demo/claims/status", nil)
		r.Header.Set("Authorization", "Bearer "+raw)
		w = httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatal("kept credential reached agent API")
		}
	}
	for _, raw := range []string{flow, flow2} {
		w = b.post("/demo/claim/kept", url.Values{"keptToken": {raw}})
		if w.Code != 401 {
			t.Fatal("agent token reached kept door")
		}
	}
	// Opening the next kept shell must not expose the previous operation.
	page = b.request("GET", "/demo/claim/kept", nil).Body.String()
	if strings.Contains(page, `class="claim-ticket`) || strings.Contains(page, op.Target.Host) {
		t.Fatal("shell retained previous result")
	}
	if w = b.post("/demo/claim/kept", url.Values{"keptToken": {token2}}); w.Code != 303 {
		t.Fatal("second operation exchange")
	}
	page = b.request("GET", "/demo/claim", nil).Body.String()
	if !strings.Contains(page, op2.Target.Host) || !strings.Contains(page, `data-state="claimed"`) {
		t.Fatal("cookie not bound to second operation")
	}
}

func TestDemoClaimKeptHashAndPruning(t *testing.T) {
	s, token, _, op := keptFixture(t)
	var stored string
	if err := s.store.db.QueryRow(`SELECT kept_hash FROM demo_claim_ops WHERE id=?`, op.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != hashToken(token) || stored == token {
		t.Fatal("raw token persisted")
	}
	if err := s.store.migrateDemoClaims(); err != nil {
		t.Fatal(err)
	}
	if err := s.store.db.QueryRow(`SELECT kept_hash FROM demo_claim_ops WHERE id=?`, op.ID).Scan(&stored); err != nil || stored != hashToken(token) {
		t.Fatal("migration lost kept hash")
	}
	loaded, err := s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.keptToken != "" || strings.Contains(string(encoded), stored) || strings.Contains(string(encoded), token) {
		t.Fatal("ordinary operation exposes kept credential")
	}
	if _, err = s.store.db.Exec(`UPDATE demo_claim_ops SET phase='aborted',source_expires_at=1 WHERE id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`UPDATE demo_apps SET purged_at=1 WHERE demo_id=?`, op.DemoID); err != nil {
		t.Fatal(err)
	}
	if err = s.pruneDemoClaims(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatal("operation not pruned")
	}
	b := &claimBrowser{t: t, s: s}
	b.request("GET", "/demo/claim/kept", nil)
	w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}})
	invalid := b.post("/demo/claim/kept", url.Values{"keptToken": {"bad"}})
	if w.Code != 401 || w.Body.String() != invalid.Body.String() {
		t.Fatal("unconsumed pruned link differs")
	}
}

func TestDemoClaimKeptVerifyCreatesOnce(t *testing.T) {
	seed, m, token := claimTestServer(t)
	fk := newFakeKeymail(t, "claimant@keymail.dev")
	cfg := seed.cfg
	cfg.Keymail = fk.srv.URL
	s, err := NewServer(cfg, seed.store)
	if err != nil {
		t.Fatal(err)
	}
	s.demoClaimTestEnabled = true
	s.consoleMail = m
	s.challengeSent = make(chan struct{}, 512)
	flow, w := claimStart(t, s, token, "keeper@example.com", "")
	if w.Code != 202 {
		t.Fatal(w.Code)
	}
	code, _ := claimMail(t, s, m)
	w = claimVerify(s, flow, code)
	var response struct {
		Kept string `json:"kept_url"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if w.Code != 202 || response.Kept == "" {
		t.Fatalf("verify did not return kept_url: %d", w.Code)
	}
	if claimBrowserCount(t, s, "sessions") != 0 {
		t.Fatal("verify signed in")
	}
	w = claimVerify(s, flow, code)
	if strings.Contains(w.Body.String(), "kept_url") || claimBrowserCount(t, s, "demo_claim_ops") != 1 {
		t.Fatal("verify replay minted again")
	}
}

func TestDemoClaimKeptSessionCSRF(t *testing.T) {
	s, token, _, _ := keptFixture(t)
	b := &claimBrowser{t: t, s: s}
	b.login("reader@example.com", MethodEmail, true)
	b.request("GET", "/demo/claim/kept", nil)
	w := b.request("POST", "/demo/claim/kept", url.Values{"nonce": {b.nonce}, "csrf": {"wrong"}, "keptToken": {token}})
	if w.Code != 403 {
		t.Fatal("session CSRF skipped")
	}
	count := claimBrowserCount(t, s, "sessions")
	session := b.session
	w = b.post("/demo/claim/kept", url.Values{"keptToken": {token}})
	if w.Code != 303 || count != claimBrowserCount(t, s, "sessions") || b.session != session {
		t.Fatal("exchange changed session")
	}
}

func TestDemoClaimKeptExchangeRollback(t *testing.T) {
	s, token, _, op := keptFixture(t)
	b := &claimBrowser{t: t, s: s}
	b.request("GET", "/demo/claim/kept", nil)
	if _, err := s.store.db.Exec(`INSERT INTO demo_claim_browsers(hash,flow_hash,purpose,expires_at) VALUES('expired','','demo-claim-status',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`CREATE TRIGGER fail_kept_browser BEFORE INSERT ON demo_claim_browsers BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
		t.Fatal(err)
	}
	if w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 401 || len(w.Result().Cookies()) != 0 {
		t.Fatal("partial exchange")
	}
	var hash string
	if err := s.store.db.QueryRow(`SELECT kept_hash FROM demo_claim_ops WHERE id=?`, op.ID).Scan(&hash); err != nil || hash != hashToken(token) {
		t.Fatal("failed transaction spent token")
	}
	if _, err := s.store.db.Exec(`DROP TRIGGER fail_kept_browser`); err != nil {
		t.Fatal(err)
	}
	if w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 303 {
		t.Fatal("rollback not retryable")
	}
	var expired int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_browsers WHERE hash='expired'`).Scan(&expired); err != nil || expired != 0 {
		t.Fatal("expired status credential retained")
	}
}

func TestDemoClaimKeptContinuationMembership(t *testing.T) {
	s, token, _, op := keptFixture(t)
	stampSourcePageFixture(t, s)
	if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='done' WHERE id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	b := &claimBrowser{t: t, s: s}
	b.request("GET", "/demo/claim/kept", nil)
	if w := b.post("/demo/claim/kept", url.Values{"keptToken": {token}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	for _, role := range []string{"", RoleMember, RoleOwner, "unknown"} {
		person := "viewer@example.com"
		if role != "" {
			if err := s.store.AddMember(op.Target.AccountID, person, RoleMember, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.db.Exec(`UPDATE memberships SET role=? WHERE account_id=? AND address=?`, role, op.Target.AccountID, person); err != nil {
				t.Fatal(err)
			}
		}
		b.login(person, MethodEmail, false)
		page := b.request("GET", "/demo/claim", nil).Body.String()
		authorized := role == RoleOwner || role == RoleMember
		if keptPageHasAccountID(page, op) != authorized {
			t.Errorf("role %q: account ID visibility outside public app URL", role)
		}
		for _, private := range []string{op.Person, `class="claim-next"`, `id="claim-agent-command"`, `id="claim-source-command"`} {
			if strings.Contains(page, private) != authorized {
				t.Errorf("role %q: private continuation visibility for %q", role, private)
			}
		}
	}
}

// The public app URL already contains the sqid. Check all other occurrences
// as identifiers, so a short sqid such as "bac" does not match CSS "background".
func keptPageHasAccountID(page string, op claimOp) bool {
	page = strings.ReplaceAll(page, op.Target.Host, "public-app-host")
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(op.Target.Sqid) + `\b`).MatchString(page)
}
