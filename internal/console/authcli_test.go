package console

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// postJSON is how the CLI talks to the console: a JSON body, an optional
// bearer token, and no cookies.
func postJSON(t *testing.T, u string, body any, bearer string) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return doJSON(t, req)
}

func getJSON(t *testing.T, u, bearer string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return doJSON(t, req)
}

func doJSON(t *testing.T, req *http.Request) (int, map[string]any) {
	t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s %s: body is not JSON: %v\n%s", req.Method, req.URL, err, raw)
		}
	}
	return res.StatusCode, out
}

func str(t *testing.T, m map[string]any, k string) string {
	t.Helper()
	v, _ := m[k].(string)
	return v
}

// TestCLILoginEndToEnd is the whole ceremony against the real handlers: a
// terminal starts a login, a signed-in human approves it in a browser, the
// terminal collects a token, uses it, sees it listed, and revokes it.
func TestCLILoginEndToEnd(t *testing.T) {
	fx := newConsoleFixture(t)
	browser := newBrowser(t)
	signUp(t, fx, browser, "code-cli")

	status, start := postJSON(t, fx.ts.URL+"/auth/cli/start", map[string]string{"label": "paul@laptop"}, "")
	if status != http.StatusOK {
		t.Fatalf("start = %d %v", status, start)
	}
	userCode, deviceCode := str(t, start, "user_code"), str(t, start, "device_code")
	if userCode == "" || deviceCode == "" {
		t.Fatalf("start returned %v, want both codes", start)
	}
	if got, want := str(t, start, "verification_uri"), fx.ts.URL+"/auth/cli"; got != want {
		t.Fatalf("verification_uri = %q, want %q", got, want)
	}
	if got := str(t, start, "verification_uri_complete"); !strings.Contains(got, url.QueryEscape(userCode)) {
		t.Fatalf("verification_uri_complete = %q, want the code in it", got)
	}

	// Nothing yet.
	if _, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, ""); str(t, poll, "status") != CLIAuthPending {
		t.Fatalf("poll before approval = %v, want pending", poll)
	}

	// The approval page names the terminal, so a human can tell theirs from
	// somebody else's.
	code, _, body := get(t, browser, fx.ts.URL+"/auth/cli?code="+url.QueryEscape(userCode))
	if code != http.StatusOK {
		t.Fatalf("approval page = %d", code)
	}
	for _, want := range []string{"paul@laptop", userCode, "Approve"} {
		if !strings.Contains(body, want) {
			t.Fatalf("approval page missing %q in:\n%s", want, body)
		}
	}

	// CSRF: the session token double-submitted, exactly like every other
	// mutation on this console.
	csrf := sessionToken(t, fx, browser)
	if code, _, _ := postForm(t, browser, fx.ts.URL+"/auth/cli/approve",
		url.Values{"code": {userCode}, "action": {"approve"}, "csrf": {"wrong"}}); code != http.StatusForbidden {
		t.Fatalf("approve with a bad CSRF token = %d, want 403", code)
	}
	// And a signed-out browser cannot approve at all.
	if code, loc, _ := postForm(t, newBrowser(t), fx.ts.URL+"/auth/cli/approve",
		url.Values{"code": {userCode}, "action": {"approve"}, "csrf": {csrf}}); code != http.StatusFound || loc != "/" {
		t.Fatalf("signed-out approve = %d -> %q, want 302 -> /", code, loc)
	}

	code, _, body = postForm(t, browser, fx.ts.URL+"/auth/cli/approve",
		url.Values{"code": {userCode}, "action": {"approve"}, "csrf": {csrf}})
	if code != http.StatusOK || !strings.Contains(body, "Approved") {
		t.Fatalf("approve = %d, body:\n%s", code, body)
	}

	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	if str(t, poll, "status") != CLIAuthApproved {
		t.Fatalf("poll after approval = %v", poll)
	}
	token := str(t, poll, "token")
	if token == "" || str(t, poll, "address") != "paul@keymail.dev" {
		t.Fatalf("poll after approval = %v, want a token bound to paul", poll)
	}

	// The token identifies its holder — and only with the right bearer.
	status, who := getJSON(t, fx.ts.URL+"/auth/cli/whoami", token)
	if status != http.StatusOK || str(t, who, "address") != "paul@keymail.dev" {
		t.Fatalf("whoami = %d %v", status, who)
	}
	if status, _ := getJSON(t, fx.ts.URL+"/auth/cli/whoami", token+"x"); status != http.StatusUnauthorized {
		t.Fatalf("whoami with a wrong token = %d, want 401", status)
	}
	if status, _ := getJSON(t, fx.ts.URL+"/auth/cli/whoami", ""); status != http.StatusUnauthorized {
		t.Fatalf("whoami with no token = %d, want 401", status)
	}

	// The owner can see it, and kill it, from the console.
	code, _, body = get(t, browser, fx.ts.URL+"/auth/cli/tokens")
	if code != http.StatusOK || !strings.Contains(body, "paul@laptop") {
		t.Fatalf("tokens page = %d, body:\n%s", code, body)
	}
	if strings.Contains(body, token) {
		t.Fatal("the tokens page prints the bearer token itself")
	}
	id := ""
	toks, err := fx.st.CLITokens("paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(toks) != 1 {
		t.Fatalf("CLITokens = %d, want 1", len(toks))
	}
	id = toks[0].ID
	if code, _, _ := postForm(t, browser, fx.ts.URL+"/auth/cli/tokens/revoke",
		url.Values{"id": {id}, "csrf": {"wrong"}}); code != http.StatusForbidden {
		t.Fatalf("revoke with a bad CSRF token = %d, want 403", code)
	}
	if code, _, _ := postForm(t, browser, fx.ts.URL+"/auth/cli/tokens/revoke",
		url.Values{"id": {id}, "csrf": {csrf}}); code != http.StatusSeeOther {
		t.Fatalf("revoke = %d, want 303", code)
	}
	if status, _ := getJSON(t, fx.ts.URL+"/auth/cli/whoami", token); status != http.StatusUnauthorized {
		t.Fatalf("whoami after revocation = %d, want 401", status)
	}
}

// A denied login is final and tells the terminal so.
func TestCLILoginDeny(t *testing.T) {
	fx := newConsoleFixture(t)
	browser := newBrowser(t)
	signUp(t, fx, browser, "code-deny")
	_, start := postJSON(t, fx.ts.URL+"/auth/cli/start", map[string]string{"label": "someone@elsewhere"}, "")
	userCode, deviceCode := str(t, start, "user_code"), str(t, start, "device_code")
	code, _, body := postForm(t, browser, fx.ts.URL+"/auth/cli/approve",
		url.Values{"code": {userCode}, "action": {"deny"}, "csrf": {sessionToken(t, fx, browser)}})
	if code != http.StatusOK || !strings.Contains(body, "Denied") {
		t.Fatalf("deny = %d, body:\n%s", code, body)
	}
	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	if str(t, poll, "status") != CLIAuthDenied {
		t.Fatalf("poll after deny = %v, want denied", poll)
	}
}

// The JSON endpoints refuse a form-encoded body. That is the CSRF story for
// the unauthenticated half of the flow: a cross-site <form> can only send
// form encodings, and anything that can set application/json has already been
// through a CORS preflight this console never answers.
func TestCLIStartRefusesFormEncoding(t *testing.T) {
	fx := newConsoleFixture(t)
	res, err := http.PostForm(fx.ts.URL+"/auth/cli/start", url.Values{"label": {"x"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("form-encoded start = %d, want 415", res.StatusCode)
	}
}

// An unauthenticated endpoint that mints state is rate-limited, or it is a
// way to fill a database from the internet.
func TestCLIStartRateLimited(t *testing.T) {
	fx := newConsoleFixture(t)
	limited := false
	for i := 0; i < cliStartBurst+3; i++ {
		status, _ := postJSON(t, fx.ts.URL+"/auth/cli/start", map[string]string{"label": "x"}, "")
		if status == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatalf("start was never rate-limited in %d attempts", cliStartBurst+3)
	}
}

// Guessing the short typed code is the one brute-forceable step, so wrong
// codes are limited too — per browser session, which is what an attacker who
// is signed in as themselves actually has.
func TestCLIApproveRateLimitsWrongCodes(t *testing.T) {
	fx := newConsoleFixture(t)
	browser := newBrowser(t)
	signUp(t, fx, browser, "code-brute")
	csrf := sessionToken(t, fx, browser)
	limited := false
	for i := 0; i < cliGuessBurst+3; i++ {
		code, _, _ := postForm(t, browser, fx.ts.URL+"/auth/cli/approve",
			url.Values{"code": {"AAAA-AAAA"}, "action": {"approve"}, "csrf": {csrf}})
		if code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatalf("wrong codes were never rate-limited in %d attempts", cliGuessBurst+3)
	}
}

func TestCLIPollUnknownDeviceCode(t *testing.T) {
	fx := newConsoleFixture(t)
	status, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": "nope"}, "")
	if status != http.StatusOK || str(t, poll, "status") != CLIAuthUnknown {
		t.Fatalf("poll with a made-up device code = %d %v, want 200 unknown", status, poll)
	}
}

// The account a logged-in CLI creates has the logged-in human as its owner —
// the whole reason this feature exists. An ownerless account was invisible to
// its own creator in the console.
func TestCLICreatesAccountOwnedByTheToken(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-acct")

	status, out := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": "Kass"}, token)
	if status != http.StatusOK {
		t.Fatalf("accounts create = %d %v", status, out)
	}
	sqid := str(t, out, "sqid")
	if sqid == "" || str(t, out, "name") != "Kass" || str(t, out, "owner") != "paul@keymail.dev" {
		t.Fatalf("accounts create returned %v", out)
	}
	acct, err := fx.st.AccountBySqid(sqid)
	if err != nil || acct == nil {
		t.Fatalf("AccountBySqid(%s) = %v %v", sqid, acct, err)
	}
	role, err := fx.st.Role(acct.ID, "paul@keymail.dev")
	if err != nil || role != RoleOwner {
		t.Fatalf("role = %q %v, want owner", role, err)
	}
	// The manifest is in the bucket too — the account exists for every box,
	// not just for this console's database.
	if _, _, err := fx.rel.Get(t.Context(), AccountManifestKey(sqid)); err != nil {
		t.Fatalf("account manifest: %v", err)
	}
	// And an unauthenticated caller mints nothing.
	if status, _ := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": "Sneaky"}, ""); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated accounts create = %d, want 401", status)
	}
	if status, _ := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": ""}, token); status != http.StatusBadRequest {
		t.Fatalf("nameless accounts create = %d, want 400", status)
	}
}

// `carlos auth logout` retires the credential rather than just forgetting it.
func TestCLILogoutRevokes(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-logout")
	if status, _ := postJSON(t, fx.ts.URL+"/auth/cli/revoke", map[string]string{}, token); status != http.StatusOK {
		t.Fatalf("revoke = %d, want 200", status)
	}
	if status, _ := getJSON(t, fx.ts.URL+"/auth/cli/whoami", token); status != http.StatusUnauthorized {
		t.Fatalf("whoami after logout = %d, want 401", status)
	}
	// Revoking an already-dead token is not an error worth surfacing, but it
	// must not be an authenticated action either.
	if status, _ := postJSON(t, fx.ts.URL+"/auth/cli/revoke", map[string]string{}, token); status != http.StatusUnauthorized {
		t.Fatalf("second revoke = %d, want 401", status)
	}
}

// cliToken walks the whole approval ceremony and hands back a live token, for
// tests whose subject is what happens AFTER logging in.
func cliToken(t *testing.T, fx *consoleFixture, address, oauthCode string) string {
	t.Helper()
	browser := newBrowser(t)
	fx.setUser(address)
	signUp(t, fx, browser, oauthCode)
	_, start := postJSON(t, fx.ts.URL+"/auth/cli/start", map[string]string{"label": "test@harness"}, "")
	userCode, deviceCode := str(t, start, "user_code"), str(t, start, "device_code")
	if code, _, body := postForm(t, browser, fx.ts.URL+"/auth/cli/approve",
		url.Values{"code": {userCode}, "action": {"approve"}, "csrf": {sessionToken(t, fx, browser)}}); code != http.StatusOK {
		t.Fatalf("approve = %d:\n%s", code, body)
	}
	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	tok := str(t, poll, "token")
	if tok == "" {
		t.Fatalf("no token from poll: %v", poll)
	}
	return tok
}
