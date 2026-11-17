package console

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// gsRenderedState reads one step's rendered state off the account home, ""
// when the card or the step is absent.
func gsRenderedState(body, key string) string {
	m := regexp.MustCompile(`data-gs-step="` + key + `" data-gs-state="([a-z]+)"`).FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return m[1]
}

func gsCardShown(body string) bool { return strings.Contains(body, `id="getting-started"`) }

// gsStaticSite gives the fixture account a static-only app the real way: a
// console app row, a registry static route on the app's own stable channel,
// and a signed stable pointer in the bucket. No instance reports anything,
// so only the static branch of appIsLive can tick it.
func gsStaticSite(t *testing.T, fx *consoleFixture, app string) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{Host: app + ".carlosapp.dev", Kind: "static", Status: "ready", App: app, Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m := release.Manifest{
		Schema: 1, App: app, Version: "s1", Kind: "binary", BuiltAt: "2026-11-01T10:00:00Z",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: app}},
	}
	if err := release.Ship(ctx, fx.rel, release.OpsAccount, m, map[string][]byte{"linux-amd64": []byte("site")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, fx.rel, fx.priv, release.OpsAccount, app, "stable", "s1"); err != nil {
		t.Fatal(err)
	}
}

func gsHome(t *testing.T, fx *consoleFixture, c *http.Client, q string) string {
	t.Helper()
	u := fx.u("/")
	if q != "" {
		u += "?q=" + url.QueryEscape(q)
	}
	status, _, body := get(t, c, u)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d:\n%s", u, status, body)
	}
	return body
}

// A brand-new account with nobody connected: the card leads with Connect,
// open, its prompt carrying this console's own name.
func TestGettingStartedCardFresh(t *testing.T) {
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) { c.ConsoleName = "Example Cloud" }})
	const newID = 4243
	if err := fx.st.CreateAccount(newID, "cdef", "Fresh", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(newID, "paul@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	paul, _ := signInAs(t, fx, "paul@keymail.dev", "code-gs-fresh")
	status, _, body := get(t, paul, fx.ts.URL+"/a/cdef/")
	if status != http.StatusOK {
		t.Fatalf("GET fresh account = %d", status)
	}
	if !gsCardShown(body) {
		t.Fatalf("no Getting started card on a fresh account:\n%s", body)
	}
	for key, want := range map[string]string{"connect": "open", "deploy": "muted", "secrets": "muted", "domain": "muted"} {
		if got := gsRenderedState(body, key); got != want {
			t.Errorf("step %s = %q, want %q", key, got, want)
		}
	}
	prompt := `<code id="gs-prompt-connect">Sign in to Example Cloud with the carlos CLI: run carlos auth login --no-wait and give me the link it prints.</code>`
	if !strings.Contains(body, prompt) {
		t.Errorf("connect prompt missing or wrong; want %s", prompt)
	}
	// The copy button starts hidden (with JavaScript off the prompt is plain
	// text) and the card's own inline script un-hides it; customer pages
	// load nothing from /static/.
	card0 := gsCard(t, body)
	if !regexp.MustCompile(`data-copy-target="gs-prompt-connect"[^>]* hidden>`).MatchString(card0) {
		t.Error("the prompt has no copy button, or it does not start hidden")
	}
	if !strings.Contains(body, `querySelectorAll("[data-copy-target]")`) || !strings.Contains(body, "copy.hidden = false") {
		t.Error("the card carries no inline copy script")
	}
	if strings.Contains(body, "/static/") {
		t.Error("the account home loads a /static/ asset")
	}
	for _, bad := range []string{"Carloku", "{console}"} {
		if strings.Contains(body, bad) {
			t.Errorf("page contains %q", bad)
		}
	}
	// Dashes: the page's own chrome uses em dashes elsewhere, so check the
	// card alone.
	card := gsCard(t, body)
	for _, bad := range []string{"—", "–", "Carloku", "{console}"} {
		if strings.Contains(card, bad) {
			t.Errorf("card contains %q:\n%s", bad, card)
		}
	}
	if !strings.Contains(card, `name="csrf" value="`) {
		t.Error("the Hide form carries no csrf")
	}
}

// gsCard is the card's markup alone.
func gsCard(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, `id="getting-started"`)
	if !ok {
		t.Fatal("no card")
	}
	card, _, ok := strings.Cut(rest, "</section>")
	if !ok {
		t.Fatal("card never closes")
	}
	return card
}

// Liveness is over every app, never the filtered lists: a static-only site
// ticks step 2 through the real view wiring, and a filter that hides it
// does not untick it.
func TestGettingStartedIgnoresFilter(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, _ := signInAs(t, fx, "paul@keymail.dev", "code-gs-filter")
	// The fixture's kass reports v1; a failed instance takes it off live.
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "kass.carlosapp.dev", Kind: "instance", Status: "failed",
		Version: "v1", App: "kass", Channel: "stable", Addr: "127.0.0.1:9001"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	if got := gsRenderedState(gsHome(t, fx, paul, ""), "deploy"); got != "muted" {
		t.Fatalf("deploy before any live app = %q, want muted", got)
	}
	gsStaticSite(t, fx, "site")
	for _, q := range []string{"", "zzz"} {
		body := gsHome(t, fx, paul, q)
		if got := gsRenderedState(body, "deploy"); got != "done" {
			t.Fatalf("q=%q: deploy = %q, want done", q, got)
		}
		if got := gsRenderedState(body, "connect"); got != "open" {
			t.Fatalf("q=%q: connect = %q, want open", q, got)
		}
	}
}

func TestGettingStartedHiddenShowsLink(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, _ := signInAs(t, fx, "paul@keymail.dev", "code-gs-hidden")
	show := `action="` + fx.path("/getting-started/show") + `"`
	body := gsHome(t, fx, paul, "")
	if !gsCardShown(body) || strings.Contains(body, show) {
		t.Fatal("before hiding: want the card and no Show form")
	}
	if err := fx.st.SetGettingStartedMark(OpsAccountID, "paul@keymail.dev", gsHidden, time.Now()); err != nil {
		t.Fatal(err)
	}
	body = gsHome(t, fx, paul, "")
	if gsCardShown(body) {
		t.Fatal("hidden card still rendered")
	}
	if label := gettingStartedCopyFor(approvedGettingStartedCopy, fx.srv.consoleName()).Show; !strings.Contains(body, show) || !strings.Contains(body, label) {
		t.Fatalf("no Show getting started form:\n%s", body)
	}
}

func TestGettingStartedCompletionSticks(t *testing.T) {
	fx := newConsoleFixture(t)
	gsStaticSite(t, fx, "site")
	cliToken(t, fx, "paul@keymail.dev", "code-gs-done-cli")
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-gs-done")
	for _, m := range []gsMark{gsSecretsDone, gsDomainSkip} {
		if err := fx.st.SetGettingStartedMark(OpsAccountID, "paul@keymail.dev", m, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	body := gsHome(t, fx, paul, "")
	if gsCardShown(body) {
		t.Fatal("a complete checklist still shows")
	}
	if !gsMarksOf(t, fx, "paul@keymail.dev")[gsCompleted] {
		t.Fatal("completion was not stored")
	}
	if !strings.Contains(body, fx.path("/getting-started/show")) {
		t.Error("no Show form after completion")
	}
	// The token expires: the stored completion keeps the card away.
	if _, err := fx.st.db.Exec(`UPDATE cli_tokens SET expires_at = ? WHERE address = ?`, time.Now().Add(-time.Hour).Unix(), "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if gsCardShown(gsHome(t, fx, paul, "")) {
		t.Fatal("card came back after a fact changed")
	}
	// Show clears it: the live state again, connect open.
	if status, _ := gsPost(t, fx, paul, "show", url.Values{"csrf": {csrf}}); status != http.StatusSeeOther {
		t.Fatalf("show = %d", status)
	}
	body = gsHome(t, fx, paul, "")
	if got := gsRenderedState(body, "connect"); got != "open" {
		t.Fatalf("after show, connect = %q, want open", got)
	}
	if got := gsRenderedState(body, "deploy"); got != "done" {
		t.Fatalf("after show, deploy = %q, want done", got)
	}
}

// A Show pressed while an account-home read is in flight wins: the read
// saw every step satisfied, then the person reset, then the read's
// completion write lands. It must not store completed over the reset.
func TestGettingStartedResetBeatsStaleCompletion(t *testing.T) {
	fx := newConsoleFixture(t)
	gsStaticSite(t, fx, "site")
	cliToken(t, fx, "paul@keymail.dev", "code-gs-race-cli")
	paul, _ := signInAs(t, fx, "paul@keymail.dev", "code-gs-race")
	for _, m := range []gsMark{gsSecretsDone, gsDomainSkip} {
		if err := fx.st.SetGettingStartedMark(OpsAccountID, "paul@keymail.dev", m, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	fx.srv.gsBeforeCompleteHook = func() {
		if err := fx.st.ResetGettingStarted(OpsAccountID, "paul@keymail.dev"); err != nil {
			t.Error(err)
		}
	}
	gsHome(t, fx, paul, "")
	fx.srv.gsBeforeCompleteHook = nil
	if gsMarksOf(t, fx, "paul@keymail.dev")[gsCompleted] {
		t.Fatal("a stale read stored completed over the reset")
	}
	body := gsHome(t, fx, paul, "")
	if got := gsRenderedState(body, "secrets"); got != "open" {
		t.Fatalf("after the reset, secrets = %q, want open (card shown: %v)", got, gsCardShown(body))
	}
}

// Browser domain attach is owner-only: with the domain step open, the owner
// gets the settings link, a member only the CLI route.
func TestGettingStartedMemberNoDomainLink(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	gsStaticSite(t, fx, "site")
	link := fx.path("/apps/kass/settings/domains")
	for _, who := range []struct {
		addr string
		want bool
	}{{"paul@keymail.dev", true}, {"kim@keymail.dev", false}} {
		cliToken(t, fx, who.addr, "code-gs-dom-cli-"+who.addr)
		c, _ := signInAs(t, fx, who.addr, "code-gs-dom-"+who.addr)
		if err := fx.st.SetGettingStartedMark(OpsAccountID, who.addr, gsSecretsSkip, time.Now()); err != nil {
			t.Fatal(err)
		}
		body := gsHome(t, fx, c, "")
		if got := gsRenderedState(body, "domain"); got != "open" {
			t.Fatalf("%s: domain = %q, want open", who.addr, got)
		}
		card := gsCard(t, body)
		if got := strings.Contains(card, link); got != who.want {
			t.Errorf("%s: domain link present = %v, want %v", who.addr, got, who.want)
		}
		if !strings.Contains(card, "carlos domains attach --app &lt;app&gt; &lt;hostname&gt;") {
			t.Errorf("%s: no CLI route on the domain step", who.addr)
		}
		if !strings.Contains(card, fx.path("/getting-started/done")) || !strings.Contains(card, fx.path("/getting-started/skip")) {
			t.Errorf("%s: no Mark done / Skip forms", who.addr)
		}
	}
}

// The owner's domain link names the first live app the page lists, not
// merely the first app: kass comes first but has failed, so the link goes
// to the static site that is live.
func TestGettingStartedDomainLinkFirstLiveApp(t *testing.T) {
	fx := newConsoleFixture(t)
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "kass.carlosapp.dev", Kind: "instance", Status: "failed",
		Version: "v1", App: "kass", Channel: "stable", Addr: "127.0.0.1:9001"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	gsStaticSite(t, fx, "site")
	cliToken(t, fx, "paul@keymail.dev", "code-gs-live-dom-cli")
	paul, _ := signInAs(t, fx, "paul@keymail.dev", "code-gs-live-dom")
	if err := fx.st.SetGettingStartedMark(OpsAccountID, "paul@keymail.dev", gsSecretsSkip, time.Now()); err != nil {
		t.Fatal(err)
	}
	body := gsHome(t, fx, paul, "")
	if got := gsRenderedState(body, "domain"); got != "open" {
		t.Fatalf("domain = %q, want open", got)
	}
	card := gsCard(t, body)
	if !strings.Contains(card, fx.path("/apps/site/settings/domains")) || strings.Contains(card, fx.path("/apps/kass/settings/domains")) {
		t.Fatalf("domain link does not name the first live app:\n%s", card)
	}
}

// The secrets step links to the Environments settings of the same app the
// domain step names: the first live app, not kass, which comes first but
// has failed.
func TestGettingStartedSecretsLinkFirstLiveApp(t *testing.T) {
	fx := newConsoleFixture(t)
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "kass.carlosapp.dev", Kind: "instance", Status: "failed",
		Version: "v1", App: "kass", Channel: "stable", Addr: "127.0.0.1:9001"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	gsStaticSite(t, fx, "site")
	cliToken(t, fx, "paul@keymail.dev", "code-gs-live-sec-cli")
	paul, _ := signInAs(t, fx, "paul@keymail.dev", "code-gs-live-sec")
	body := gsHome(t, fx, paul, "")
	if got := gsRenderedState(body, "secrets"); got != "open" {
		t.Fatalf("secrets = %q, want open", got)
	}
	card := gsCard(t, body)
	want := appSettingsURL(fx.sqid, "site", "environments")
	if !strings.Contains(card, `href="`+want+`"`) || strings.Contains(card, "/apps/kass/settings/environments") {
		t.Fatalf("secrets link does not name the first live app %s:\n%s", want, card)
	}
	if !strings.Contains(card, approvedGettingStartedCopy.SecretsLink) {
		t.Errorf("no secrets link text:\n%s", card)
	}
}

// With no live app on the page's list the secrets step has no settings
// link, while the domain step still names the first app. On the page the
// step is muted until an app is live, so this drives the fill directly; the
// second case is a live app the list does not show (the deploy step is
// done, the secrets step open) and still no link.
func TestGettingStartedSecretsNoLinkWithoutLiveApp(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := fixtureAccount(fx)
	apps := []appRow{{App: "idle"}}
	for _, live := range []map[string]bool{{}, {"elsewhere": true}} {
		var p page
		p.Apps = apps
		fx.srv.fillGettingStarted(context.Background(), &p, acct, "paul@keymail.dev", RoleOwner, live)
		v := p.GettingStarted
		if v == nil {
			t.Fatalf("live %v: no card", live)
		}
		if v.SecretsURL != "" || v.DomainApp != "idle" {
			t.Errorf("live %v: secrets URL %q, domain app %q", live, v.SecretsURL, v.DomainApp)
		}
	}
	var p page
	p.Apps = apps
	fx.srv.fillGettingStarted(context.Background(), &p, acct, "paul@keymail.dev", RoleOwner, map[string]bool{"idle": true})
	if want := appSettingsURL(fx.sqid, "idle", "environments"); p.GettingStarted == nil || p.GettingStarted.SecretsURL != want {
		t.Errorf("live idle: view %+v, want secrets URL %q", p.GettingStarted, want)
	}
}

// The card reads only the console database: rendering it costs no S3
// request beyond what the page already makes.
func TestGettingStartedNoS3(t *testing.T) {
	lat := &perfLatency{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, S3: lat})
	paul, _ := signInAs(t, fx, "paul@keymail.dev", "code-gs-s3")
	count := func() int64 {
		t.Helper()
		before, _ := lat.Calls()
		gsHome(t, fx, paul, "")
		after, _ := lat.Calls()
		return after - before
	}
	count() // warm whatever the page caches
	withCard := count()
	if err := fx.st.SetGettingStartedMark(OpsAccountID, "paul@keymail.dev", gsHidden, time.Now()); err != nil {
		t.Fatal(err)
	}
	without := count()
	if withCard != without {
		t.Fatalf("S3 requests with the card = %d, without = %d", withCard, without)
	}
}
