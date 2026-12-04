package console

import (
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// Public shares (spec 2026-11-28-public-share-design.md): the store half,
// plan Task 1.

func shareTestStore(t *testing.T) (*Store, int64) {
	t.Helper()
	st := openTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	if err := st.CreateAccount(7, "bah", "shop", "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	return st, 7
}

func TestShareMintRespectsLimitConcurrently(t *testing.T) {
	st, acct := shareTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, limited := 0, 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := st.MintShareLink(t.Context(), acct, "owner@example.com", "share-abc123", "", 8*time.Hour, 3, now)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrShareLimit):
				limited++
			default:
				t.Errorf("mint: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 3 || limited != 17 {
		t.Fatalf("minted %d, limited %d; want 3 and 17", ok, limited)
	}
	var links, creds int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM links WHERE kind = 'share'`).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM cli_tokens WHERE kind = ?`, cliKindLink).Scan(&creds); err != nil {
		t.Fatal(err)
	}
	if links != 3 || creds != 3 {
		t.Fatalf("%d share links and %d credentials, want 3 and 3", links, creds)
	}
}

func TestShareMintFreesASlotOnRevoke(t *testing.T) {
	st, acct := shareTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	id, _, err := st.MintShareLink(t.Context(), acct, "owner@example.com", "share-aaaaaa", "", time.Hour, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.MintShareLink(t.Context(), acct, "owner@example.com", "share-bbbbbb", "", time.Hour, 1, now); !errors.Is(err, ErrShareLimit) {
		t.Fatalf("second mint at limit 1 = %v, want ErrShareLimit", err)
	}
	if err := st.RevokeLink(id, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.MintShareLink(t.Context(), acct, "owner@example.com", "share-bbbbbb", "", time.Hour, 1, now); err != nil {
		t.Fatalf("mint after revoke = %v", err)
	}
}

func TestShareMintSetsExpiry(t *testing.T) {
	st, acct := shareTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	id, raw, err := st.MintShareLink(t.Context(), acct, "owner@example.com", "share-abc123", "", 8*time.Hour, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	l, err := st.LinkByID(id)
	if err != nil || l == nil {
		t.Fatalf("read link: %v %v", l, err)
	}
	want := now.Add(8 * time.Hour).UTC()
	if !l.IsShare() || l.ShareName != "share-abc123" || !l.ExpiresAt.Equal(want) || l.CreatedBy != "owner@example.com" {
		t.Fatalf("link = %+v, want a share named share-abc123 expiring %v", l, want)
	}
	var credExp int64
	if err := st.db.QueryRow(`SELECT expires_at FROM cli_tokens WHERE token_hash = ?`, hashToken(raw)).Scan(&credExp); err != nil {
		t.Fatal(err)
	}
	if credExp != want.Unix() {
		t.Fatalf("credential expires_at = %d, want %d", credExp, want.Unix())
	}
	if p, ok := st.CLIPrincipalContext(t.Context(), raw, now.Add(time.Hour)); !ok || p.Kind != PrincipalLink || p.LinkID != id {
		t.Fatalf("credential inside its life = %+v %v, want the share's link principal", p, ok)
	}
	if _, ok := st.CLIPrincipalContext(t.Context(), raw, want.Add(time.Second)); ok {
		t.Fatal("the credential still resolves after its expiry")
	}
}

func TestExistingLinksAreHome(t *testing.T) {
	st, acct := shareTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	id, err := mintLinkTx(tx, st.linkIDSource(), acct, "shop-home", "owner@example.com", "", "raw-home-token", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	l, err := st.LinkByID(id)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	if l.IsShare() || l.Kind != linkKindHome || l.ShareName != "" || !l.ExpiresAt.IsZero() {
		t.Fatalf("home link = %+v, want kind home with no share fields", l)
	}
	if _, _, err := st.MintShareLink(t.Context(), acct, "owner@example.com", "share-abc123", "", time.Hour, 1, now); err != nil {
		t.Fatalf("a home link counted against the share limit: %v", err)
	}
}

func TestParseShareSettings(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c, err := ParseShareSettings(env(nil))
	if err != nil || c.Off || c.limit() != 3 || c.lifetime() != 8*time.Hour {
		t.Fatalf("unset = %+v %v, want on, 3, 8h", c, err)
	}
	c, err = ParseShareSettings(env(map[string]string{"CONSOLE_SHARES": "off", "CONSOLE_SHARE_LIMIT": "5", "CONSOLE_SHARE_LIFETIME": "2h"}))
	if err != nil || !c.Off || c.limit() != 5 || c.lifetime() != 2*time.Hour {
		t.Fatalf("set = %+v %v", c, err)
	}
	for _, bad := range []map[string]string{
		{"CONSOLE_SHARES": "yes"},
		{"CONSOLE_SHARE_LIMIT": "0"},
		{"CONSOLE_SHARE_LIMIT": "three"},
		{"CONSOLE_SHARE_LIFETIME": "8"},
		{"CONSOLE_SHARE_LIFETIME": "-1h"},
		{"CONSOLE_SHARE_LIFETIME": "169h"},
	} {
		if _, err := ParseShareSettings(env(bad)); err == nil {
			t.Errorf("%v parsed, want an error", bad)
		}
	}
}

// ---- the share door (plan Task 3) ----

func shareDoor(t *testing.T, fx *consoleFixture, token, body string) (int, map[string]any) {
	t.Helper()
	status, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/shares/"+fx.sqid, token, body)
	var m map[string]any
	_ = json.Unmarshal([]byte(out), &m)
	return status, m
}

func TestShareDoorMints(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	token := cliToken(t, fx, "paul@keymail.dev", "code-share-mint")
	status, out := shareDoor(t, fx, token, `{}`)
	if status != http.StatusCreated {
		t.Fatalf("mint = %d %v", status, out)
	}
	name := str(t, out, "name")
	if !regexp.MustCompile(`^share-[a-z0-9]{6}$`).MatchString(name) {
		t.Fatalf("minted name %q, want share-<6>", name)
	}
	id := str(t, out, "link_id")
	if str(t, out, "channel") != registry.LinkChannelName(id) || str(t, out, "tunnel_url") != "https://tunnel.example.com/register" || str(t, out, "token") == "" {
		t.Fatalf("answer = %v", out)
	}
	exp, err := time.Parse(time.RFC3339, str(t, out, "expires_at"))
	if err != nil || exp.Sub(time.Now()) < 7*time.Hour || exp.Sub(time.Now()) > 8*time.Hour+time.Minute {
		t.Fatalf("expires_at %v (%v), want about 8 hours from now", exp, err)
	}
	fx.srv.linkFirstSyncs.Wait()
	auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
	if err != nil || auth[registry.LinkChannelName(id)] == "" {
		t.Fatalf("hub registry channel for the share: %v %v", auth, err)
	}

	status, out = shareDoor(t, fx, token, `{"name":"Demo"}`)
	if status != http.StatusCreated || str(t, out, "name") != "demo" {
		t.Fatalf("named mint = %d %v, want 201 named demo", status, out)
	}
	if status, out := shareDoor(t, fx, token, `{"name":"9bad name"}`); status != http.StatusBadRequest || out["error"] != copyLinkPublishInvalidName {
		t.Fatalf("bad name = %d %v", status, out)
	}
	ev := activityDetails(t, fx)
	if !slices.Contains(ev, linkCopy(copySHC26, "host", "demo."+fx.sqid+".apps.example.com")) {
		t.Fatalf("activity %q lacks the share start", ev)
	}
}

// activityDetails is every audit detail recorded on fx's account.
func activityDetails(t *testing.T, fx *consoleFixture) []string {
	t.Helper()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(err)
	}
	rows, err := fx.st.db.Query(`SELECT detail FROM audit WHERE account_id = ?`, acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func TestShareDoorRefusals(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	token := cliToken(t, fx, "paul@keymail.dev", "code-share-refuse")
	acct, _ := fx.st.AccountBySqid(fx.sqid)

	fx.srv.cfg.Shares.Limit = 1
	if status, out := shareDoor(t, fx, token, `{}`); status != http.StatusCreated {
		t.Fatalf("first = %d %v", status, out)
	}
	if status, out := shareDoor(t, fx, token, `{}`); status != http.StatusConflict ||
		out["error"] != linkCopy(copySHC18, "account", acct.Name, "limit", "1") {
		t.Fatalf("over the limit = %d %v", status, out)
	}
	fx.srv.cfg.Shares.Limit = 0

	fx.srv.cfg.Shares.Off = true
	if status, out := shareDoor(t, fx, token, `{}`); status != http.StatusServiceUnavailable || out["error"] != copySHC14 {
		t.Fatalf("off = %d %v", status, out)
	}
	fx.srv.cfg.Shares.Off = false

	fx.srv.cfg.TunnelHost = ""
	if status, out := shareDoor(t, fx, token, `{}`); status != http.StatusServiceUnavailable || out["error"] != copySHC15 {
		t.Fatalf("no tunnel host = %d %v", status, out)
	}
	fx.srv.cfg.TunnelHost = "tunnel.example.com"
	fx.srv.cfg.AppsDomain = ""
	if status, out := shareDoor(t, fx, token, `{}`); status != http.StatusServiceUnavailable || out["error"] != copySHC15 {
		t.Fatalf("no apps domain = %d %v", status, out)
	}
	fx.srv.cfg.AppsDomain = "apps.example.com"

	if _, err := fx.st.db.Exec(`UPDATE memberships SET role = 'viewer' WHERE account_id = ? AND address = ?`, acct.ID, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if status, out := shareDoor(t, fx, token, `{}`); status != http.StatusForbidden || out["error"] != linkCopy(copySHC16, "account", acct.Name) {
		t.Fatalf("role = %d %v", status, out)
	}
	if _, err := fx.st.db.Exec(`UPDATE memberships SET role = 'owner' WHERE account_id = ? AND address = ?`, acct.ID, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}

	// The budget is a person's; the fixture's owner owns the ops account,
	// which skips it (#500), so a member asks.
	if err := fx.st.AddMember(acct.ID, "bob@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-share-bob")
	fx.srv.cli.create = newRateLimiter(1, time.Hour)
	if status, out := shareDoor(t, fx, bob, `{}`); status != http.StatusCreated {
		t.Fatalf("member's first = %d %v", status, out)
	}
	if status, out := shareDoor(t, fx, bob, `{}`); status != http.StatusTooManyRequests || out["error"] != copySHC17 {
		t.Fatalf("budget = %d %v", status, out)
	}
}

func TestShareDoorRefusesALinkCredential(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	if status, _ := shareDoor(t, fx, l.token, `{}`); status != http.StatusUnauthorized && status != http.StatusNotFound {
		t.Fatalf("a link credential at the share door = %d, want refused", status)
	}
}

// ---- link doors for a share (plan Task 4) ----

// mintShare is a share minted through the door by token, with its answer.
type minted struct{ id, token, name string }

func mintShare(t *testing.T, fx *consoleFixture, token, body string) minted {
	t.Helper()
	status, out := shareDoor(t, fx, token, body)
	if status != http.StatusCreated {
		t.Fatalf("mint = %d %v", status, out)
	}
	fx.srv.linkFirstSyncs.Wait()
	return minted{id: str(t, out, "link_id"), token: str(t, out, "token"), name: str(t, out, "name")}
}

func TestSharePublishesOnlyItsName(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	sh := mintShare(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-share-pub"), `{"name":"demo"}`)
	refusal := linkCopy(copySHC19, "app", "demo")
	if status, out := publish(t, fx, sh.token, "other"); status != http.StatusConflict || out["error"] != refusal {
		t.Fatalf("first publication under another name = %d %v", status, out)
	}
	if status, out := publish(t, fx, sh.token, "demo"); status != http.StatusCreated {
		t.Fatalf("publish its name = %d %v", status, out)
	}
	if status, out := publish(t, fx, sh.token, "demo"); status != http.StatusOK {
		t.Fatalf("publish again = %d %v", status, out)
	}
	if status, out := linkDoor(t, fx, http.MethodDelete, "/api/link/publications/demo", sh.token, ""); status/100 != 2 {
		t.Fatalf("unpublish = %d %s", status, out)
	}
	if status, out := publish(t, fx, sh.token, "other"); status != http.StatusConflict || out["error"] != refusal {
		t.Fatalf("another name after unpublish = %d %v", status, out)
	}
}

func TestSharePublishRaceLeavesItsName(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	sh := mintShare(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-share-race"), `{"name":"demo"}`)
	var wg sync.WaitGroup
	for _, name := range []string{"demo", "other", "demo", "other"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			publish(t, fx, sh.token, name)
		}()
	}
	wg.Wait()
	apps, err := fx.st.LinkedApps(sh.id)
	if err != nil || len(apps) != 1 || apps[0].App != "demo" {
		t.Fatalf("share's apps = %v %v, want only demo", apps, err)
	}
}

func TestShareRotateRefused(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	sh := mintShare(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-share-rot"), `{}`)
	before, _ := fx.st.LinkByID(sh.id)
	status, body := linkDoor(t, fx, http.MethodPost, "/api/link/rotate", sh.token, "")
	if status != http.StatusConflict || linkJSONErr(body) != copySHC20 {
		t.Fatalf("rotate = %d %s", status, body)
	}
	after, _ := fx.st.LinkByID(sh.id)
	if !after.ExpiresAt.Equal(before.ExpiresAt) {
		t.Fatalf("expiry moved from %v to %v", before.ExpiresAt, after.ExpiresAt)
	}
	if p, ok := fx.st.CLIPrincipal(sh.token, time.Now()); !ok || p.LinkID != sh.id {
		t.Fatal("the refused rotation changed the credential")
	}
}

func TestShareSelfUnlinkRevokesWithTheRegistryDown(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	token := cliToken(t, fx, "paul@keymail.dev", "code-share-down")
	sh := mintShare(t, fx, token, `{"name":"demo"}`)
	if status, out := publish(t, fx, sh.token, "demo"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	home := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return nil, errors.New("registry down") }

	status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", sh.token, "")
	if status != http.StatusAccepted {
		t.Fatalf("share self-unlink, registry down = %d %s, want 202", status, body)
	}
	if l, _ := fx.st.LinkByID(sh.id); l.RevokedAt.IsZero() {
		t.Fatal("the share is not revoked on the console")
	}
	if _, ok := fx.st.CLIPrincipal(sh.token, time.Now()); ok {
		t.Fatal("the share's credential still resolves")
	}
	if status, _ := linkDoor(t, fx, http.MethodDelete, "/api/link", home.token, ""); status != http.StatusServiceUnavailable {
		t.Fatalf("home self-unlink, registry down = %d, want today's 503", status)
	}
	ev := activityDetails(t, fx)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	want := linkCopy(copySHC27, "host", "demo."+fx.sqid+".apps.example.com", "reason", copySHC28)
	_ = acct
	if !slices.Contains(ev, want) {
		t.Fatalf("activity %q lacks %q", ev, want)
	}

	fx.srv.linkRegistry = nil
	sh2 := mintShare(t, fx, token, `{}`)
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", sh2.token, ""); status != http.StatusNoContent {
		t.Fatalf("share self-unlink, registry up = %d %s, want 204", status, body)
	}
}

func TestShareAppRefusalAndChip(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	sh := mintShare(t, fx, cliToken(t, fx, "paul@keymail.dev", "code-share-chip"), `{"name":"demo"}`)
	if status, out := publish(t, fx, sh.token, "demo"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	home := mintLink(t, fx, browser, "shop-home")
	if status, out := publish(t, fx, home.token, "shop"); status != http.StatusCreated {
		t.Fatalf("home publish = %d %v", status, out)
	}
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	ref := fx.srv.linkedRefusalFor(t.Context(), acct, "demo", linkedRefuse)
	if ref == nil || ref.Msg != linkCopy(copySHC21, "app", "demo", "person", "paul@keymail.dev") {
		t.Fatalf("share app refusal = %+v", ref)
	}
	if ref := fx.srv.linkedRefusalFor(t.Context(), acct, "shop", linkedRefuse); ref == nil || ref.Msg != linkCopy(copyLD11, "app", "shop", "home", "shop-home") {
		t.Fatalf("home app refusal = %+v", ref)
	}
	_, _, page := get(t, browser, fx.u("/fleet"))
	if !strings.Contains(page, html.EscapeString(copySHC22)) || !strings.Contains(page, html.EscapeString(copyLD25)) {
		t.Fatalf("fleet page lacks the share chip or the home chip")
	}
}

// ---- the sweep and operator stop (plan Task 5) ----

func shareEnded(t *testing.T, fx *consoleFixture, id string) bool {
	t.Helper()
	l, err := fx.st.LinkByID(id)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	return !l.RevokedAt.IsZero()
}

func TestShareSweep(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	paul := cliToken(t, fx, "paul@keymail.dev", "code-sweep-paul")
	if err := fx.st.AddMember(acct.ID, "bob@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-sweep-bob")
	kept := mintShare(t, fx, paul, `{"name":"kept"}`)
	if status, out := publish(t, fx, kept.token, "kept"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	bobs := mintShare(t, fx, bob, `{"name":"bobs"}`)

	// Inside its life, with its creator a member: nothing ends.
	if err := fx.srv.shareSweep(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if shareEnded(t, fx, kept.id) || shareEnded(t, fx, bobs.id) {
		t.Fatal("the sweep ended a live share")
	}

	// The creator leaves: that share ends, the other stays.
	if _, err := fx.st.db.Exec(`DELETE FROM memberships WHERE account_id = ? AND address = ?`, acct.ID, "bob@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.shareSweep(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !shareEnded(t, fx, bobs.id) || shareEnded(t, fx, kept.id) {
		t.Fatal("creator left: wrong share ended")
	}

	// Past its expiry: it ends, and its app and forward row go.
	if err := fx.srv.shareSweep(t.Context(), time.Now().Add(9*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !shareEnded(t, fx, kept.id) {
		t.Fatal("an expired share was kept")
	}
	if apps, _ := fx.st.LinkedApps(kept.id); len(apps) != 0 {
		t.Fatalf("an expired share's app rows are left: %v", apps)
	}
	if hosts := linkForwardHosts(t, fx, kept.id); len(hosts) != 0 {
		t.Fatalf("an expired share's forward rows are left: %v", hosts)
	}
	ev := activityDetails(t, fx)
	for _, want := range []string{
		linkCopy(copySHC27, "host", "kept."+fx.sqid+".apps.example.com", "reason", copySHC29),
		linkCopy(copySHC27, "host", "bobs."+fx.sqid+".apps.example.com", "reason", copySHC30),
	} {
		if !slices.Contains(ev, want) {
			t.Errorf("activity lacks %q", want)
		}
	}

	// Switched off: every live share ends.
	off := mintShare(t, fx, paul, `{}`)
	fx.srv.cfg.Shares.Off = true
	if err := fx.srv.shareSweep(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !shareEnded(t, fx, off.id) {
		t.Fatal("switched off: the share was kept")
	}
}

func TestShareOwnerUnlinkActivity(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	paul := cliToken(t, fx, "paul@keymail.dev", "code-owner-unlink")
	sh := mintShare(t, fx, paul, `{"name":"demo"}`)
	status, _, body := rawReq(t, http.MethodDelete, fx.ts.URL+"/api/cli/links/"+fx.sqid+"/"+sh.id, paul, "")
	if status != http.StatusNoContent {
		t.Fatalf("owner unlink = %d %s", status, body)
	}
	if !shareEnded(t, fx, sh.id) {
		t.Fatal("owner unlink left the share live")
	}
	want := linkCopy(copySHC27, "host", "demo."+fx.sqid+".apps.example.com", "reason", copySHC32)
	if !slices.Contains(activityDetails(t, fx), want) {
		t.Fatalf("activity lacks %q", want)
	}
}

func TestShareOperatorStop(t *testing.T) {
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.TunnelHost = "tunnel.example.com"
		c.AppsDomain = "apps.example.com"
		c.SystemOperators = []string{"ops@keymail.dev"}
	}})
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	paul := cliToken(t, fx, "paul@keymail.dev", "code-stop-paul")
	if err := fx.st.AddMember(acct.ID, "bob@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-stop-bob")
	ops := cliToken(t, fx, "ops@keymail.dev", "code-stop-ops")
	stop := func(token, host string) (int, map[string]any) {
		status, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/system/shares/stop", token, `{"host":"`+host+`"}`)
		var m map[string]any
		_ = json.Unmarshal([]byte(out), &m)
		return status, m
	}
	a := mintShare(t, fx, paul, `{"name":"alpha"}`)
	b := mintShare(t, fx, paul, `{"name":"bravo"}`)
	for _, g := range []minted{a, b} {
		if status, out := publish(t, fx, g.token, g.name); status != http.StatusCreated {
			t.Fatalf("publish %s = %d %v", g.name, status, out)
		}
	}
	host := "alpha." + fx.sqid + ".apps.example.com"
	if status, _ := stop(bob, host); status != http.StatusNotFound || shareEnded(t, fx, a.id) {
		t.Fatalf("a non-operator's stop = %d, want 404 and the share live", status)
	}
	if status, out := stop(paul, "https://"+host+"/"); status != http.StatusOK || out["message"] != linkCopy(copySHC23, "host", host) || !shareEnded(t, fx, a.id) {
		t.Fatalf("ops owner's stop = %d %v", status, out)
	}
	bhost := "bravo." + fx.sqid + ".apps.example.com"
	if status, _ := stop(ops, bhost); status != http.StatusOK || !shareEnded(t, fx, b.id) {
		t.Fatalf("system operator's stop = %d", status)
	}
	if status, out := stop(ops, "nothing.example.com"); status != http.StatusNotFound || out["error"] != linkCopy(copySHC24, "host", "nothing.example.com") {
		t.Fatalf("unknown host = %d %v", status, out)
	}
	if status, out := stop(ops, host); status != http.StatusNotFound || out["error"] != linkCopy(copySHC24, "host", host) {
		t.Fatalf("an ended share's host = %d %v", status, out)
	}
	want := linkCopy(copySHC27, "host", host, "reason", copySHC33)
	if !slices.Contains(activityDetails(t, fx), want) {
		t.Fatalf("activity lacks %q", want)
	}

	// Two live grants named alike, the later one serving: the stop ends the
	// one that serves (branch review R1-1), and leaves the other.
	idle := mintShare(t, fx, paul, `{"name":"twin"}`)
	serving := mintShare(t, fx, paul, `{"name":"twin"}`)
	if status, out := publish(t, fx, serving.token, "twin"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	thost := "twin." + fx.sqid + ".apps.example.com"
	if status, _ := stop(ops, thost); status != http.StatusOK || !shareEnded(t, fx, serving.id) || shareEnded(t, fx, idle.id) {
		t.Fatalf("twin stop = %d: serving ended %v, idle ended %v", status, shareEnded(t, fx, serving.id), shareEnded(t, fx, idle.id))
	}
	fx.srv.endShare(t.Context(), idle.id, "test", copySHC28)

	// An ordinary app with an unpublished grant of the same name: the
	// grant serves nothing, so the app's host is no share's.
	if _, err := fx.st.CreateAppIn(acct.ID, "plain", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	grant := mintShare(t, fx, paul, `{"name":"plain"}`)
	if status, _ := stop(ops, "plain."+fx.sqid+".apps.example.com"); status != http.StatusNotFound || shareEnded(t, fx, grant.id) {
		t.Fatalf("an ordinary app's host = %d, want 404 and the grant untouched", status)
	}
}
