package console

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// Linked deployments, Task 4 (spec 2026-11-10-linked-deployments-design.md
// §5.1, §6.1): the link credential minted through the device-code flow.

// newLinkFixture is the console fixture serving links: a tunnel host (the
// hub's reserved hostname) and an apps domain.
func newLinkFixture(t *testing.T, tunnelHost string) *consoleFixture {
	t.Helper()
	return newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.TunnelHost = tunnelHost
		c.AppsDomain = "apps.example.com"
	}})
}

// linkStart opens a link request the way a home console does.
func linkStart(t *testing.T, fx *consoleFixture, name string) (userCode, deviceCode string) {
	t.Helper()
	status, start := postJSON(t, fx.ts.URL+"/auth/cli/start",
		map[string]any{"purpose": "link", "name": name, "label": "operator@home"}, "")
	if status != http.StatusOK {
		t.Fatalf("link start = %d %v", status, start)
	}
	if str(t, start, "purpose") != "link" {
		t.Fatalf("link start did not echo the purpose: %v", start)
	}
	return str(t, start, "user_code"), str(t, start, "device_code")
}

// linkCeremony starts a link, approves it in browser for the account sqid
// (with step-up), and returns the poll answer.
func linkCeremony(t *testing.T, fx *consoleFixture, browser *http.Client, name, sqid string) map[string]any {
	t.Helper()
	userCode, deviceCode := linkStart(t, fx, name)
	code, _, body := postGated(t, fx, browser, fx.ts.URL+"/auth/cli/approve", url.Values{
		"code": {userCode}, "action": {"approve"}, "account": {sqid}, "csrf": {sessionToken(t, fx, browser)}})
	if code != http.StatusOK {
		t.Fatalf("approve link = %d:\n%s", code, body)
	}
	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	if str(t, poll, "status") != CLIAuthApproved || str(t, poll, "token") == "" {
		t.Fatalf("link poll = %v, want approved with a token", poll)
	}
	fx.srv.linkFirstSyncs.Wait() // the poll's background first sync
	return poll
}

// linkRegistryOf is fx's registry handle, as the console holds it, with the
// methods only the hub writes (SetLinkSeen) that tests stand in for.
func linkRegistryOf(t *testing.T, fx *consoleFixture) *registry.Registry {
	t.Helper()
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	return reg.(*registry.Registry)
}

func TestLinkApprovalMintsLinkToken(t *testing.T) {
	// The hub stands in for the edge's /register: a TLS listener. Its
	// certificate is the test's own, so the dial below fails at certificate
	// verification, which is past the scheme check and inside a TLS
	// handshake: the scheme the console handed back is one Dial accepts.
	var hubConns sync.WaitGroup
	hubConns.Add(1)
	var once sync.Once
	hub := httptest.NewUnstartedServer(http.NotFoundHandler())
	hub.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			once.Do(hubConns.Done)
		}
	}
	hub.Config.ErrorLog = log.New(io.Discard, "", 0)
	hub.StartTLS()
	t.Cleanup(hub.Close)
	hubHost := strings.TrimPrefix(hub.URL, "https://")

	fx := newLinkFixture(t, hubHost)
	browser := signInPaul(t, fx)

	userCode, deviceCode := linkStart(t, fx, "shop-home")
	// The approval page names the deployment and offers the account.
	_, _, page := get(t, browser, fx.ts.URL+"/auth/cli?code="+url.QueryEscape(userCode))
	for _, want := range []string{
		esc(copyLD01),
		esc(linkCopy(copyLD02, "home", "shop-home")),
		esc(copyLD03),
		esc(copyLD04),
		esc(linkCopy(copyLD05, "home", "shop-home")),
		esc(copyLD08),
		esc(copyLinkCheck),
		`name="account"`,
		`value="` + fx.sqid + `"`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("link approval page lacks %q:\n%s", want, page)
		}
	}
	code, _, body := postGated(t, fx, browser, fx.ts.URL+"/auth/cli/approve", url.Values{
		"code": {userCode}, "action": {"approve"}, "account": {fx.sqid}, "csrf": {sessionToken(t, fx, browser)}})
	if code != http.StatusOK {
		t.Fatalf("approve = %d:\n%s", code, body)
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	if want := esc(linkCopy(copyLD09, "home", "shop-home", "account", acct.Name)); !strings.Contains(body, want) {
		t.Fatalf("approved page lacks %q:\n%s", want, body)
	}
	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	fx.srv.linkFirstSyncs.Wait() // the poll's background first sync
	token, linkID := str(t, poll, "token"), str(t, poll, "link_id")
	if str(t, poll, "status") != CLIAuthApproved || token == "" {
		t.Fatalf("poll = %v", poll)
	}
	if !registry.ValidLinkID(linkID) {
		t.Fatalf("link_id %q is not a link ID", linkID)
	}
	if str(t, poll, "account") != fx.sqid {
		t.Fatalf("poll account = %q, want %q", str(t, poll, "account"), fx.sqid)
	}
	tunnelURL := str(t, poll, "tunnel_url")
	if tunnelURL != "https://"+hubHost+"/register" {
		t.Fatalf("tunnel_url = %q, want https://%s/register", tunnelURL, hubHost)
	}
	if str(t, poll, "apps_domain") != "apps.example.com" {
		t.Fatalf("apps_domain = %q", str(t, poll, "apps_domain"))
	}

	p, ok := fx.st.CLIPrincipal(token, time.Now())
	if !ok || p.Kind != PrincipalLink || p.AccountID != acct.ID || p.LinkID != linkID {
		t.Fatalf("CLIPrincipal = %+v %v, want a link principal for account %d, link %s", p, ok, acct.ID, linkID)
	}
	if p.Address != "" {
		t.Fatalf("a link principal carries address %q; it carries no person's authority", p.Address)
	}

	reg := linkRegistryOf(t, fx)
	owners, err := reg.LinkOwners()
	if err != nil || owners[linkID] != fx.sqid {
		t.Fatalf("LinkOwners = %v %v, want %s -> %s", owners, err, linkID, fx.sqid)
	}
	auth, err := reg.LinkChannelAuth()
	if err != nil || auth[registry.LinkChannelName(linkID)] != hashToken(token) {
		t.Fatalf("LinkChannelAuth = %v %v, want sha256 of the token", auth, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := tunnelclient.Dial(ctx, tunnelURL, registry.LinkChannelName(linkID), token)
	if conn != nil {
		conn.Close()
	}
	var verr *tls.CertificateVerificationError
	if err == nil || !errors.As(err, &verr) {
		t.Fatalf("Dial(%s) = %v, want a TLS dial that reaches certificate verification", tunnelURL, err)
	}
	hubConns.Wait()
}

func TestLinkTokenLifecycle(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	poll := linkCeremony(t, fx, browser, "blog-home", fx.sqid)
	token, linkID := str(t, poll, "token"), str(t, poll, "link_id")
	hash := hashToken(token)

	var kind, name string
	var expires int64
	if err := fx.st.db.QueryRow(`SELECT kind, name, expires_at FROM cli_tokens WHERE token_hash = ?`, hash).
		Scan(&kind, &name, &expires); err != nil {
		t.Fatal(err)
	}
	if kind != cliKindLink || name != linkID || expires != 0 {
		t.Fatalf("link token row = kind %q name %q expires_at %d, want link, %s, 0", kind, name, expires, linkID)
	}
	// A person's token minted beside it: the purge must reach that one, so
	// the link token surviving is the purge's choice and not a skipped run.
	person := cliToken(t, fx, "paul@keymail.dev", "code-lifecycle-person")

	later := time.Now().Add(CLITokenTTL + time.Hour)
	lastCLIPurge.Store(0)
	fx.st.PurgeCLIAuth(later)
	if _, ok := fx.st.CLIPrincipal(person, time.Now()); ok {
		t.Fatal("the purge did not run: the person's token outlived its TTL")
	}
	if p, ok := fx.st.CLIPrincipal(token, later); !ok || p.Kind != PrincipalLink {
		t.Fatalf("link token after the purge = %+v %v, want still a link principal", p, ok)
	}

	toks, err := fx.st.CLITokens("paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range toks {
		if tk.ID == hash {
			t.Fatalf("CLITokens lists the link token: %+v", tk)
		}
	}

	if err := fx.st.RevokeCLIToken("paul@keymail.dev", hash); err == nil {
		t.Fatal("RevokeCLIToken reported revoking the link token")
	}
	if err := fx.st.RevokeAccountToken(OpsAccountID, hash, time.Now()); err == nil {
		t.Fatal("RevokeAccountToken reported revoking the link token")
	}
	if err := fx.st.RevokeCLITokenValue(token); err != nil {
		t.Fatal(err)
	}
	if p, ok := fx.st.CLIPrincipal(token, time.Now()); !ok || p.Kind != PrincipalLink {
		t.Fatalf("link token after the person revoke doors = %+v %v, want still live", p, ok)
	}
	// The settings page's revoke door, by the id, from the approver's
	// session: the same refusal through HTTP.
	status, loc, _ := postGated(t, fx, browser, fx.ts.URL+"/auth/cli/tokens/revoke", url.Values{"id": {hash}, "csrf": {sessionToken(t, fx, browser)}})
	if status != http.StatusSeeOther || loc != "/settings" {
		t.Fatalf("settings revoke of the link token = %d -> %q, want 303 -> /settings (refused with a flash)", status, loc)
	}
	if _, ok := fx.st.CLIPrincipal(token, time.Now()); !ok {
		t.Fatal("the settings revoke door ended the link token")
	}
}

func TestLinkApprovalNeedsCreateRole(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	// kim owns account B and holds no role in the fixture's account A.
	bID := testAccountID()
	if err := fx.st.CreateAccount(bID, "kimb", "kims", "kim@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	kim := newBrowser(t)
	fx.setUser("kim@keymail.dev")
	signUp(t, fx, kim, "code-kim-link")

	userCode, deviceCode := linkStart(t, fx, "shop-home")
	_, _, page := get(t, kim, fx.ts.URL+"/auth/cli?code="+url.QueryEscape(userCode))
	if !strings.Contains(page, `value="kimb"`) {
		t.Fatalf("picker lacks kim's own account:\n%s", page)
	}
	if strings.Contains(page, `value="`+fx.sqid+`"`) {
		t.Fatalf("picker offers account %s to a non-member:\n%s", fx.sqid, page)
	}

	code, _, body := postGated(t, fx, kim, fx.ts.URL+"/auth/cli/approve", url.Values{
		"code": {userCode}, "action": {"approve"}, "account": {fx.sqid}, "csrf": {sessionToken(t, fx, kim)}})
	if code != http.StatusForbidden || !strings.Contains(body, esc(copyLD07)) {
		t.Fatalf("forged approve for account %s = %d, want 403 with LD-C07:\n%s", fx.sqid, code, body)
	}
	// No account at all is the same refusal, never a person login.
	code, _, body = postGated(t, fx, kim, fx.ts.URL+"/auth/cli/approve", url.Values{
		"code": {userCode}, "action": {"approve"}, "csrf": {sessionToken(t, fx, kim)}})
	if code != http.StatusForbidden || !strings.Contains(body, esc(copyLD07)) {
		t.Fatalf("approve with no account = %d, want 403 with LD-C07:\n%s", code, body)
	}
	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	if str(t, poll, "status") != CLIAuthPending {
		t.Fatalf("poll after refused approvals = %v, want pending", poll)
	}
	// A person-login approval cannot be pointed at a link request.
	if err := fx.st.ApproveCLIAuth(userCode, "kim@keymail.dev", time.Now()); err == nil {
		t.Fatal("ApproveCLIAuth approved a link request")
	}

	// Somebody with no account they may create apps in sees LD-C06 and no
	// Approve button.
	if _, err := fx.st.db.Exec(`DELETE FROM memberships WHERE address = ?`, "kim@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	_, _, page = get(t, kim, fx.ts.URL+"/auth/cli?code="+url.QueryEscape(userCode))
	if !strings.Contains(page, esc(copyLD06)) || strings.Contains(page, `value="approve"`) {
		t.Fatalf("approver with no account: want LD-C06 and no Approve:\n%s", page)
	}
}

func TestPlainLoginUnchanged(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	status, start := postJSON(t, fx.ts.URL+"/auth/cli/start", map[string]string{"label": "plain@laptop"}, "")
	if status != http.StatusOK {
		t.Fatalf("start = %d", status)
	}
	if _, has := start["purpose"]; has {
		t.Fatalf("a plain start echoed a purpose: %v", start)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-plain")
	p, ok := fx.st.CLIPrincipal(token, time.Now())
	if !ok || p.Kind != PrincipalUser || p.Address != "paul@keymail.dev" {
		t.Fatalf("plain token = %+v %v, want the person", p, ok)
	}
	var n int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM links`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("links rows after a plain login = %d %v", n, err)
	}
	// Any purpose other than link is refused; a link needs a name.
	for _, body := range []map[string]any{
		{"purpose": "fleet"},
		{"purpose": ""},
		{"purpose": nil},
		{"purpose": "link"},
		{"purpose": "link", "name": "\u202e"},
	} {
		if status, out := postJSON(t, fx.ts.URL+"/auth/cli/start", body, ""); status != http.StatusBadRequest {
			t.Fatalf("start %v = %d %v, want 400", body, status, out)
		}
	}
}

// linkFaultRegistry fails PutLinkChannel while fail is above zero.
type linkFaultRegistry struct {
	consoleRegistry
	mu   sync.Mutex
	fail int
}

func (f *linkFaultRegistry) PutLinkChannel(c registry.LinkChannel) (bool, error) {
	f.mu.Lock()
	if f.fail > 0 {
		f.fail--
		f.mu.Unlock()
		return false, errors.New("injected registry failure")
	}
	f.mu.Unlock()
	return f.consoleRegistry.PutLinkChannel(c)
}

func TestPollDeliversTokenWhenSyncFails(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	real := linkRegistryOf(t, fx)
	fault := &linkFaultRegistry{consoleRegistry: real, fail: 1}
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return fault, nil }
	browser := signInPaul(t, fx)

	poll := linkCeremony(t, fx, browser, "shop-home", fx.sqid)
	token, linkID := str(t, poll, "token"), str(t, poll, "link_id")
	auth, err := real.LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if _, has := auth[registry.LinkChannelName(linkID)]; has {
		t.Fatal("the failed sync wrote the channel")
	}
	ids, err := fx.st.linksNeedingSync()
	if err != nil || len(ids) != 1 || ids[0] != linkID {
		t.Fatalf("linksNeedingSync = %v %v, want [%s]", ids, err, linkID)
	}
	// The loop's pass (and Task 5's pre-handler sync, the same call) heals
	// it from the console row alone.
	if err := fx.srv.linkSyncPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	auth, err = real.LinkChannelAuth()
	if err != nil || auth[registry.LinkChannelName(linkID)] != hashToken(token) {
		t.Fatalf("after the pass LinkChannelAuth = %v %v, want the token's hash", auth, err)
	}
	if ids, err := fx.st.linksNeedingSync(); err != nil || len(ids) != 0 {
		t.Fatalf("linksNeedingSync after healing = %v %v, want none", ids, err)
	}
}

func TestSyncCannotResurrect(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stage  string
		unlink bool
	}{
		{"rotate/paused-before-read", linkSyncBeforeRead, false},
		{"rotate/paused-before-write", linkSyncBeforeWrite, false},
		{"unlink/paused-before-read", linkSyncBeforeRead, true},
		{"unlink/paused-before-write", linkSyncBeforeWrite, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newLinkFixture(t, "tunnel.example.com")
			browser := signInPaul(t, fx)
			poll := linkCeremony(t, fx, browser, "shop-home", fx.sqid)
			tokenA, linkID := str(t, poll, "token"), str(t, poll, "link_id")

			paused, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			fx.srv.linkSyncHook = func(id, stage string) {
				if id != linkID || stage != tc.stage {
					return
				}
				first := false
				once.Do(func() { first = true })
				if first {
					close(paused)
					<-release
				}
			}
			// A request authenticated with token A, paused at the barrier.
			if p, ok := fx.st.CLIPrincipal(tokenA, time.Now()); !ok || p.Kind != PrincipalLink {
				t.Fatalf("token A = %+v %v", p, ok)
			}
			done := make(chan error, 1)
			go func() { done <- fx.srv.syncLinkChannel(context.Background(), linkID) }()
			<-paused

			var tokenB string
			if tc.unlink {
				if err := fx.st.RevokeLink(linkID, time.Now()); err != nil {
					t.Fatal(err)
				}
			} else {
				var err error
				if tokenB, err = fx.st.RotateLinkToken(linkID, time.Now()); err != nil {
					t.Fatal(err)
				}
				if l, _ := fx.st.linkRow(context.Background(), linkID); l == nil || l.generation != 2 {
					t.Fatalf("after rotate the row is %+v, want generation 2", l)
				}
			}
			if err := fx.srv.syncLinkChannel(context.Background(), linkID); err != nil {
				t.Fatal(err)
			}
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}

			auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
			if err != nil {
				t.Fatal(err)
			}
			got, has := auth[registry.LinkChannelName(linkID)]
			if tc.unlink {
				if has {
					t.Fatalf("the paused request resurrected the unlinked channel (hash %s)", got)
				}
				if _, ok := fx.st.CLIPrincipal(tokenA, time.Now()); ok {
					t.Fatal("token A still resolves after unlink")
				}
				return
			}
			if got != hashToken(tokenB) {
				t.Fatalf("registry holds %q, want token B's hash", got)
			}
			if _, ok := fx.st.CLIPrincipal(tokenA, time.Now()); ok {
				t.Fatal("token A still resolves after rotate")
			}
			if p, ok := fx.st.CLIPrincipal(tokenB, time.Now()); !ok || p.LinkID != linkID {
				t.Fatalf("token B = %+v %v", p, ok)
			}
		})
	}
}

// ---- the walk: a link token is no credential at any existing door ---------

// linkWalkFill is every placeholder the route declarations use. A
// placeholder this table does not know fails the walk.
var linkWalkFill = map[string]string{
	"$":           "",
	"account":     linkWalkSqid,
	"sqid":        linkWalkSqid,
	"app":         "shop",
	"host":        "shop.example.com",
	"fleet":       "edge",
	"label":       "box1",
	"name":        "hub",
	"id":          "deadbeefdeadbeef",
	"level":       "0",
	"span":        "1-1",
	"version":     "v1",
	"address":     "paul@keymail.dev",
	"alias":       "fast",
	"box":         "box1",
	"code":        "WXYZ-4823",
	"customer":    "bcd",
	"decision":    "approve",
	"domain":      "example.com",
	"file":        "linux-arm64",
	"file...":     "app.css",
	"hash":        "deadbeef",
	"jobID":       "deadbeefdeadbeef",
	"ledger":      "usage",
	"operationID": "deadbeefdeadbeef",
	"region":      "eu-west-1",
	"route...":    "a/b",
	"rule":        "rule",
	"section":     "general",
	"token":       "deadbeefdeadbeef",
}

const linkWalkSqid = "lnkwalk"

var linkWalkPlaceholder = regexp.MustCompile(`\{([^{}]*)\}`)

// linkWalkRequest is one declaration as a concrete request.
func linkWalkRequest(t *testing.T, pattern string) (method, path string) {
	t.Helper()
	method, path = http.MethodGet, pattern
	if m, rest, ok := strings.Cut(pattern, " "); ok {
		method, path = m, rest
	}
	path = linkWalkPlaceholder.ReplaceAllStringFunc(path, func(ph string) string {
		v, ok := linkWalkFill[ph[1:len(ph)-1]]
		if !ok {
			t.Fatalf("route %q uses placeholder %s, which linkWalkFill does not fill", pattern, ph)
		}
		return v
	})
	return method, path
}

// linkWalkWorld is one console configuration the walk runs against.
type linkWalkWorld struct {
	name string
	cfg  func(t *testing.T) Config
	open func(t *testing.T) *Store
}

func linkWalkWorlds() []linkWalkWorld {
	return []linkWalkWorld{
		{
			// gateDemo, gateNoHostClaim, gateMoves, gateInstanceUsage.
			name: "demo-moves",
			cfg: func(t *testing.T) Config {
				c := demoTestDeploymentConfig(t)
				c.Keymail = "https://keymail.example"
				c.MovesEnabled = true
				c.InstanceUsage = true
				return c
			},
			open: func(t *testing.T) *Store { st, _ := demoTestStore(t); return st },
		},
		{
			// gateHostClaim, gateRegionHA, gateMoves.
			name: "host-claim-region-ha-moves",
			cfg: func(*testing.T) Config {
				return Config{Origin: "https://console.example", Keymail: "https://keymail.example",
					HostClaim: true, RegionHA: true, MovesEnabled: true}
			},
			open: func(t *testing.T) *Store {
				st, err := OpenGated(filepath.Join(t.TempDir(), "gated.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { st.Close() })
				return st
			},
		},
	}
}

// linkWalk serves world on a fresh console and sends one request per route
// declaration that console registers, except those in skip, with the bearer
// bearerFor mints in its store (nil: no Authorization header). It returns
// each pattern's status (-1 for a transport failure), the store, and the
// bearer.
func linkWalk(t *testing.T, w linkWalkWorld, bearerFor func(*testing.T, *Store) string, skip map[string]bool) (map[string]int, *Store, string) {
	t.Helper()
	cfg := w.cfg(t)
	st := w.open(t)
	if err := st.CreateAccount(testAccountID(), linkWalkSqid, "walk", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(cfg, st)
	if err != nil {
		t.Fatalf("%s: %v", w.name, err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	bearer := ""
	if bearerFor != nil {
		bearer = bearerFor(t, st)
	}
	client := &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	out := map[string]int{}
	for _, d := range routeDecls {
		if d.Gate != nil && !d.Gate.holds(s.cfg) || skip[d.Pattern] {
			continue
		}
		method, path := linkWalkRequest(t, d.Pattern)
		var body io.Reader
		if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
			body = strings.NewReader(`{}`)
		}
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearerFor != nil {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := client.Do(req)
		if err != nil {
			out[d.Pattern] = -1
			continue
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		out[d.Pattern] = res.StatusCode
	}
	return out, st, bearer
}

// mintWalkLink mints a link token in st through the store's own flow.
func mintWalkLink(t *testing.T, st *Store) string {
	t.Helper()
	acct, err := st.AccountBySqid(linkWalkSqid)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	return mintWalkLinkIn(t, st, acct.ID)
}

// mintWalkLinkIn mints a link token for account id, approved by paul.
func mintWalkLinkIn(t *testing.T, st *Store, id int64) string {
	t.Helper()
	acct := &Account{ID: id}
	now := time.Now()
	userCode, deviceCode, err := st.NewLinkAuth("walk-home", "operator@home", "192.0.2.9", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApproveLinkAuth(userCode, "paul@keymail.dev", acct.ID, now); err != nil {
		t.Fatal(err)
	}
	res, err := st.pollCLIAuth(deviceCode, now)
	if err != nil || res.Status != CLIAuthApproved || res.LinkID == "" {
		t.Fatalf("poll = %+v %v", res, err)
	}
	if p, ok := st.CLIPrincipal(res.Token, now); !ok || p.Kind != PrincipalLink {
		t.Fatalf("minted link token = %+v %v", p, ok)
	}
	return res.Token
}

// mintWalkPerson mints a person's CLI token in st.
func mintWalkPerson(t *testing.T, st *Store) string {
	t.Helper()
	raw, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := st.db.Exec(`INSERT INTO cli_tokens (token_hash, address, label, remote_addr, created_at, expires_at)
VALUES (?, ?, 'walk', '', ?, ?)`, hashToken(raw), "paul@keymail.dev", now.Unix(), now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	return raw
}

// mintWalkFabricated is a bearer that was never minted.
func mintWalkFabricated(t *testing.T, _ *Store) string {
	t.Helper()
	raw, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// linkWalkPresenceDoors are the doors where the PRESENCE of an
// Authorization header, valid or not, selects a branch, so that no bearer at
// all and an unknown bearer answer differently. At these a link token must
// answer exactly as a bearer that was never minted. The walk fails if a
// listed door does not in fact tell the two apart, so the list cannot grow
// a door that does not need it.
var linkWalkPresenceDoors = map[string]string{
	// handleDemoPublish: "Presence, not validity, selects update.
	// Duplicate or empty credentials cannot fall through to anonymous
	// create." Any bearer is a demo update token or a 401.
	"POST /api/demo/apps": "a bearer selects the demo update path",
}

func TestLinkTokenRefusedEverywhereElse(t *testing.T) {
	walked := map[string]bool{}
	reached := 0
	for _, w := range linkWalkWorlds() {
		t.Run(w.name, func(t *testing.T) {
			none, _, _ := linkWalk(t, w, nil, nil)
			fabricated, _, _ := linkWalk(t, w, mintWalkFabricated, nil)
			// The link's own doors are the one place the link token is a
			// credential (TestLinkDoorsRefuseEveryOtherBearer is their
			// reverse half); its walk skips them, as their rotate and
			// unlink would end the token half way through.
			link, st, token := linkWalk(t, w, mintWalkLink, linkDoorPatterns())
			// The person control skips the logout door, which would end
			// its token half way through the walk.
			person, _, _ := linkWalk(t, w, mintWalkPerson, map[string]bool{"POST /auth/cli/revoke": true})
			for pattern, want := range none {
				walked[pattern] = true
				if linkDoorPatterns()[pattern] {
					continue
				}
				if want == -1 {
					t.Errorf("%s: no-bearer request failed in transport", pattern)
				}
				got := link[pattern]
				if got != fabricated[pattern] {
					t.Errorf("%s: link token = %d, a never-minted bearer = %d", pattern, got, fabricated[pattern])
				}
				if _, presence := linkWalkPresenceDoors[pattern]; presence {
					if fabricated[pattern] == want {
						t.Errorf("%s is listed as a bearer-presence door but answers %d with and without a bearer", pattern, want)
					}
				} else if got != want {
					t.Errorf("%s: link token = %d, no bearer = %d", pattern, got, want)
				}
				if p, has := person[pattern]; has && p != want {
					reached++
				}
			}
			// No door ended the link token: every door was asked with a
			// live one.
			if p, ok := st.CLIPrincipal(token, time.Now()); !ok || p.Kind != PrincipalLink {
				t.Errorf("after the walk the link token = %+v %v, want still a live link principal", p, ok)
			}
		})
	}
	for _, d := range routeDecls {
		if !walked[d.Pattern] {
			t.Errorf("route %s was not walked: no world enables its gate", d.Pattern)
		}
	}
	// The positive control: a person's token is a credential, so the same
	// walk with it gets past the gate at the person's doors.
	if reached < 50 {
		t.Errorf("a person's token reached %d handlers the no-bearer walk did not, want at least 50; the walk proves nothing", reached)
	}
	// The reverse half: TestLinkDoorsRefuseEveryOtherBearer.
}

// linkDoorPatterns is every kindLink declaration's pattern.
func linkDoorPatterns() map[string]bool {
	out := map[string]bool{}
	for _, d := range routeDecls {
		if d.Kind == kindLink {
			out[d.Pattern] = true
		}
	}
	return out
}

// TestLinkDoorsRefuseEveryOtherBearer is the walk's reverse half: at every
// kindLink door, no bearer, a bearer never minted, a person's token, a
// legacy app token and a service token of every role all get exactly the
// 401 cliNotSignedIn gives, while the link token is admitted.
func TestLinkDoorsRefuseEveryOtherBearer(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	legacy, err := fx.st.NewAppToken(acct.ID, "kass", "paul@keymail.dev", "walk", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	bearers := map[string]string{
		"none":       "",
		"fabricated": mintWalkFabricated(t, fx.st),
		"person":     mintWalkPerson(t, fx.st),
		"legacy app": legacy,
	}
	// A service credential of every role, app-bound and (where the role
	// may be) account-wide; a role whose credential needs more than a role
	// (a deploy's rungs, a team's scope) is minted with it. A platform
	// credential needs a grant and is never app-bound.
	if err := fx.st.PutPlatformGrant(context.Background(), PlatformGrant{AccountID: acct.ID, MaxCustomers: 1,
		Reason: "walk", GrantedBy: "ops@keymail.dev"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, role := range svcrole.All() {
		for _, app := range []string{"kass", ""} {
			var rungs []string
			var commands [][]string
			scope := ""
			switch role {
			case svcrole.Deploy:
				rungs = []string{"edge"}
			case svcrole.Run:
				commands = [][]string{{"migrate"}}
			case svcrole.Team:
				if app == "" {
					continue
				}
				scope = "alta"
			case svcrole.Platform:
				if app != "" {
					continue
				}
			}
			raw, err := fx.st.NewServicePrincipalWithScopeContext(context.Background(), acct.ID, "walk-"+string(role)+"-"+app, app, role, rungs, commands, scope, "paul@keymail.dev", time.Now())
			if err != nil {
				t.Logf("no %s credential bound to %q: %v", role, app, err)
				continue
			}
			bearers["service "+string(role)+" "+app] = raw
		}
	}
	if len(bearers) < 4+len(svcrole.All()) {
		t.Fatalf("minted %d bearers, too few to walk", len(bearers))
	}
	_, _, want := rawReq(t, http.MethodGet, fx.ts.URL+"/api/link", "", "")
	if !strings.Contains(want, "not signed in") {
		t.Fatalf("the no-bearer answer is %q, want cliNotSignedIn's", want)
	}
	doors := linkDoorPatterns()
	if len(doors) != 5 {
		t.Fatalf("found %d kindLink doors, want 5", len(doors))
	}
	for pattern := range doors {
		method, path := linkWalkRequest(t, pattern)
		body := ""
		if method == http.MethodPost {
			body = `{"app":"shop"}`
		}
		for who, tok := range bearers {
			status, _, got := rawReq(t, method, fx.ts.URL+path, tok, body)
			if status != http.StatusUnauthorized || got != want {
				t.Errorf("%s with %s = %d %q, want 401 %q", pattern, who, status, got, want)
			}
		}
	}
	// None of them changed anything a link door would.
	if apps, err := fx.st.AppLivesIn(context.Background(), acct.ID); err != nil {
		t.Fatal(err)
	} else {
		for _, a := range apps {
			if a.LinkID != "" {
				t.Fatalf("a refused bearer published %s", a.App)
			}
		}
	}
	// The positive control: the link token is admitted at a read door.
	poll := linkCeremony(t, fx, signInPaul(t, fx), "shop-home", fx.sqid)
	if status, _, got := rawReq(t, http.MethodGet, fx.ts.URL+"/api/link", str(t, poll, "token"), ""); status != http.StatusOK {
		t.Fatalf("the link token at GET /api/link = %d %s", status, got)
	}
}

// TestLinkMintRechecksTheRole: an approver who loses the create role between
// the approval and the collection mints nothing; the request answers denied
// and is gone.
func TestLinkMintRechecksTheRole(t *testing.T) {
	st := openTestStore(t)
	id := testAccountID()
	if err := st.CreateAccount(id, "shopacct", "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	userCode, deviceCode, err := st.NewLinkAuth("shop-home", "operator@home", "192.0.2.9", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApproveLinkAuth(userCode, "paul@keymail.dev", id, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`DELETE FROM memberships WHERE account_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	res, err := st.pollCLIAuth(deviceCode, now)
	if err != nil || res.Status != CLIAuthDenied || res.Token != "" {
		t.Fatalf("poll after the role was lost = %+v %v, want denied and no token", res, err)
	}
	var links, tokens int
	st.db.QueryRow(`SELECT COUNT(*) FROM links`).Scan(&links)
	st.db.QueryRow(`SELECT COUNT(*) FROM cli_tokens WHERE kind = ?`, cliKindLink).Scan(&tokens)
	if links != 0 || tokens != 0 {
		t.Fatalf("minted %d links and %d link tokens for a lost role", links, tokens)
	}
	if res, _ := st.pollCLIAuth(deviceCode, now); res.Status != CLIAuthUnknown {
		t.Fatalf("second poll = %+v, want the request burnt", res)
	}
}

// blockingLinkRegistry holds its first PutLinkChannel until release closes,
// then fails it; later calls pass through.
type blockingLinkRegistry struct {
	consoleRegistry
	entered, release chan struct{}
	once             sync.Once
}

func (b *blockingLinkRegistry) PutLinkChannel(c registry.LinkChannel) (bool, error) {
	first := false
	b.once.Do(func() { first = true })
	if first {
		close(b.entered)
		<-b.release
		return false, errors.New("injected: the registry hung, then failed")
	}
	return b.consoleRegistry.PutLinkChannel(c)
}

// TestPollReturnsWhileRegistryBlocks: the poll hands over the committed
// credential without waiting on the registry. A first sync that hangs costs
// the channel a later linkSyncLoop pass, never the token.
func TestPollReturnsWhileRegistryBlocks(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	real := linkRegistryOf(t, fx)
	blocking := &blockingLinkRegistry{consoleRegistry: real, entered: make(chan struct{}), release: make(chan struct{})}
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return blocking, nil }
	released := false
	t.Cleanup(func() {
		if !released {
			close(blocking.release)
		}
		fx.srv.linkFirstSyncs.Wait()
	})
	browser := signInPaul(t, fx)
	userCode, deviceCode := linkStart(t, fx, "shop-home")
	if code, _, body := postGated(t, fx, browser, fx.ts.URL+"/auth/cli/approve", url.Values{
		"code": {userCode}, "action": {"approve"}, "account": {fx.sqid}, "csrf": {sessionToken(t, fx, browser)}}); code != http.StatusOK {
		t.Fatalf("approve = %d:\n%s", code, body)
	}

	start := time.Now()
	_, poll := postJSON(t, fx.ts.URL+"/auth/cli/poll", map[string]string{"device_code": deviceCode}, "")
	took := time.Since(start)
	token, linkID := str(t, poll, "token"), str(t, poll, "link_id")
	if str(t, poll, "status") != CLIAuthApproved || token == "" || linkID == "" {
		t.Fatalf("poll = %v, want the token while the registry hangs", poll)
	}
	select {
	case <-blocking.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first sync never reached the registry")
	}
	if took > 5*time.Second {
		t.Fatalf("the poll took %v, want it not to wait on the registry", took)
	}
	// The token works while the first sync is still stuck.
	if p, ok := fx.st.CLIPrincipal(token, time.Now()); !ok || p.LinkID != linkID {
		t.Fatalf("token = %+v %v", p, ok)
	}

	close(blocking.release)
	released = true
	fx.srv.linkFirstSyncs.Wait()
	auth, err := real.LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if _, has := auth[registry.LinkChannelName(linkID)]; has {
		t.Fatal("the failed first sync wrote the channel")
	}
	if err := fx.srv.linkSyncPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if auth, err := real.LinkChannelAuth(); err != nil || auth[registry.LinkChannelName(linkID)] != hashToken(token) {
		t.Fatalf("after the loop's pass LinkChannelAuth = %v %v, want the token's hash", auth, err)
	}
}

// TestAccountDeletionEndsItsLinks: a link does not outlive its account. Both
// deletion transactions revoke the link and its credential, and the sync
// pass revokes the channel; an account deleted any other way (or with no
// row) is caught by the sync itself.
func TestAccountDeletionEndsItsLinks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		delete func(*Store, int64) error
	}{
		{"DeleteAccount", func(st *Store, id int64) error { return st.DeleteAccount(id, time.Now()) }},
		{"ReapAccount", func(st *Store, id int64) error { return st.ReapAccount(id, time.Now()) }},
		{"marked-elsewhere", func(st *Store, id int64) error {
			_, err := st.db.Exec(`UPDATE accounts SET deleted_at = ? WHERE id = ?`, time.Now().Unix(), id)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newLinkFixture(t, "tunnel.example.com")
			id := testAccountID()
			if err := fx.st.CreateAccount(id, "shopacct", "shop", "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
			token := mintWalkLinkIn(t, fx.st, id)
			p, _ := fx.st.CLIPrincipal(token, time.Now())
			if err := fx.srv.syncLinkChannel(context.Background(), p.LinkID); err != nil {
				t.Fatal(err)
			}
			reg := linkRegistryOf(t, fx)
			if auth, _ := reg.LinkChannelAuth(); auth[registry.LinkChannelName(p.LinkID)] == "" {
				t.Fatal("the channel was not written before the deletion")
			}

			if err := tc.delete(fx.st, id); err != nil {
				t.Fatal(err)
			}
			if q, ok := fx.st.CLIPrincipal(token, time.Now()); ok {
				t.Fatalf("the link token resolves after its account was deleted: %+v", q)
			}
			if err := fx.srv.linkSyncPass(context.Background()); err != nil {
				t.Fatal(err)
			}
			auth, err := reg.LinkChannelAuth()
			if err != nil {
				t.Fatal(err)
			}
			if _, has := auth[registry.LinkChannelName(p.LinkID)]; has {
				t.Fatal("the channel is still active after the account was deleted and a sync pass ran")
			}
			l, err := fx.st.LinkByID(p.LinkID)
			if err != nil || l == nil || l.RevokedAt.IsZero() {
				t.Fatalf("link row after deletion = %+v %v, want revoked", l, err)
			}
			// Settled: nothing left for the loop, so it does not retry (or
			// fail) forever.
			if ids, err := fx.st.linksNeedingSync(); err != nil || len(ids) != 0 {
				t.Fatalf("linksNeedingSync = %v %v, want none", ids, err)
			}
			if err := fx.srv.linkSyncPass(context.Background()); err != nil {
				t.Fatalf("a second pass errs: %v", err)
			}
		})
	}
}

// TestLinkApprovalExpiredSaysLinkCreate: a failed link approval points at
// carlos link create, not at carlos auth login.
func TestLinkApprovalExpiredSaysLinkCreate(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	userCode, _ := linkStart(t, fx, "shop-home")
	if err := fx.st.DenyCLIAuth(userCode, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, _, body := postGated(t, fx, browser, fx.ts.URL+"/auth/cli/approve", url.Values{
		"code": {userCode}, "action": {"approve"}, "account": {fx.sqid}, "csrf": {sessionToken(t, fx, browser)}})
	if !strings.Contains(body, esc(copyLinkApproveExpired)) || strings.Contains(body, "carlos auth login") {
		t.Fatalf("failed link approval page, want the link wording:\n%s", body)
	}
}
