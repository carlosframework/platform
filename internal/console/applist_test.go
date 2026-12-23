package console

import (
	"context"
	"github.com/carlosframework/platform/internal/release"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func starredOf(t *testing.T, fx *consoleFixture, address string) map[string]bool {
	t.Helper()
	lifes, err := fx.st.StarredLifetimes(context.Background(), OpsAccountID, address)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	lives, err := fx.st.AppLivesIn(context.Background(), OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lives {
		if lifes[l.Lifetime] {
			out[l.App] = true
		}
	}
	return out
}

func star(t *testing.T, fx *consoleFixture, c *http.Client, csrf, app, on string) (int, string) {
	t.Helper()
	status, loc, _ := postForm(t, c, fx.u("/apps/"+app+"/star"), url.Values{"csrf": {csrf}, "starred": {on}})
	return status, loc
}

// A star is desired state, kept across requests, and the viewer's own:
// another member of the same account sees none of it.
func TestAppStarIsPersonalIdempotentAndPersistent(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	paul, paulCSRF := signInAs(t, fx, "paul@keymail.dev", "code-star-paul")
	kim, kimCSRF := signInAs(t, fx, "kim@keymail.dev", "code-star-kim")

	for i := 0; i < 2; i++ {
		if status, loc := star(t, fx, paul, paulCSRF, "kass", "true"); status != http.StatusSeeOther || loc != fx.path("/") {
			t.Fatalf("star #%d = %d %q, want 303 to the account home", i, status, loc)
		}
	}
	if got := starredOf(t, fx, "paul@keymail.dev"); !got["kass"] || len(got) != 1 {
		t.Fatalf("paul's stars = %v, want kass", got)
	}
	if got := starredOf(t, fx, "kim@keymail.dev"); len(got) != 0 {
		t.Fatalf("kim's stars = %v, want none: stars are personal", got)
	}
	// Kim unstarring kass touches only Kim's (absent) star.
	if status, _ := star(t, fx, kim, kimCSRF, "kass", "false"); status != http.StatusSeeOther {
		t.Fatalf("kim unstar = %d", status)
	}
	if got := starredOf(t, fx, "paul@keymail.dev"); !got["kass"] {
		t.Fatal("another member's unstar removed paul's star")
	}
	for i := 0; i < 2; i++ {
		if status, _ := star(t, fx, paul, paulCSRF, "kass", "false"); status != http.StatusSeeOther {
			t.Fatalf("unstar #%d = %d", i, status)
		}
	}
	if got := starredOf(t, fx, "paul@keymail.dev"); len(got) != 0 {
		t.Fatalf("paul's stars after unstar = %v", got)
	}
}

func TestAppStarGates(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-star-gates")

	if status, _ := star(t, fx, paul, "wrong", "kass", "true"); status != http.StatusForbidden {
		t.Errorf("bad CSRF = %d, want 403", status)
	}
	if status, _ := star(t, fx, paul, csrf, "kass", "yes"); status != http.StatusBadRequest {
		t.Errorf("starred=yes = %d, want 400", status)
	}
	if status, _ := star(t, fx, paul, csrf, "no-such-app", "true"); status != http.StatusNotFound {
		t.Errorf("unknown app = %d, want 404", status)
	}
	tempApp(t, fx, "tmp-t", time.Now().Add(time.Hour))
	fx.st.TrashAppRow(OpsAccountID, "tmp-t", time.Now())
	if status, _ := star(t, fx, paul, csrf, "tmp-t", "true"); status != http.StatusNotFound {
		t.Errorf("trashed app = %d, want 404", status)
	}
	if got := starredOf(t, fx, "paul@keymail.dev"); len(got) != 0 {
		t.Fatalf("refused stars were written: %v", got)
	}

	// A signed-in non-member gets the plain 404 an unrouted URL gets, before
	// any CSRF answer that would confirm the account exists.
	eve, eveCSRF := signInAs(t, fx, "eve@keymail.dev", "code-star-eve")
	for _, tok := range []string{eveCSRF, "wrong"} {
		status, _, body := postForm(t, eve, fx.u("/apps/kass/star"), url.Values{"csrf": {tok}, "starred": {"true"}})
		if status != http.StatusNotFound || strings.Contains(body, "kass") {
			t.Errorf("non-member star = %d %q, want a bare 404", status, body)
		}
	}
	if l, _ := fx.st.StarredLifetimes(context.Background(), OpsAccountID, "eve@keymail.dev"); len(l) != 0 {
		t.Fatalf("a non-member's star was written: %v", l)
	}
	// Signed out: sent to the front page, nothing written.
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if status, loc, _ := postForm(t, anon, fx.u("/apps/kass/star"), url.Values{"csrf": {csrf}, "starred": {"true"}}); status != http.StatusFound || loc != "/" {
		t.Errorf("signed-out star = %d %q", status, loc)
	}
}

// The star follows the app's lifetime: a rename keeps it, a new app that
// takes a purged app's name does not inherit it, and the same app name in
// another account is another app.
func TestAppStarFollowsTheAppLifetime(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-star-life")
	const otherID = 4242
	if err := fx.st.CreateAccount(otherID, "cdef", "Other", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(otherID, "paul@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(otherID, "kass", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, _ := star(t, fx, paul, csrf, "blog", "true"); status != http.StatusSeeOther {
		t.Fatalf("star = %d", status)
	}
	if l, _ := fx.st.StarredLifetimes(context.Background(), otherID, "paul@keymail.dev"); len(l) != 0 {
		t.Fatalf("a star in bab shows in another account: %v", l)
	}
	if err := fx.st.RenameAppIn(OpsAccountID, "blog", "blog-two"); err != nil {
		t.Fatal(err)
	}
	if got := starredOf(t, fx, "paul@keymail.dev"); !got["blog-two"] {
		t.Fatalf("stars after rename = %v, want blog-two", got)
	}
	if err := fx.st.TrashAppRow(OpsAccountID, "blog-two", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(OpsAccountID, "blog-two"); err != nil {
		t.Fatal(err)
	}
	if ok, err := fx.st.CreateAppIn(OpsAccountID, "blog-two", "paul@keymail.dev", time.Now()); err != nil || !ok {
		t.Fatalf("recreate = %v %v", ok, err)
	}
	if got := starredOf(t, fx, "paul@keymail.dev"); len(got) != 0 {
		t.Fatalf("stars after purge and recreate = %v, want none", got)
	}
}

func TestPartitionApps(t *testing.T) {
	exp := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	rows := []appRow{
		{App: "a", Verdict: "ok"},
		{App: "b", Verdict: "ok", Starred: true},
		{App: "tmp-c", Verdict: "ok", ExpiresAt: exp},
		{App: "tmp-d", Verdict: "notdeployed", ExpiresAt: exp, Starred: true},
		{App: "e", Verdict: "unknown"},
		{App: "f", Verdict: "attention"},
		{App: "g", Verdict: "notdeployed", Starred: true},
		{App: "h", Verdict: "attention", Starred: true},
	}
	st, dep, tmp, und := partitionApps(rows)
	names := func(rs []appRow) string {
		var n []string
		for _, r := range rs {
			n = append(n, r.App)
		}
		return strings.Join(n, ",")
	}
	// Every starred app is in Starred whatever its state, attention first.
	// Of the rest: deployed apps with attention first, temporary apps
	// together whatever their state, never-deployed apps on their own.
	if names(st) != "h,b,tmp-d,g" || names(dep) != "f,a,e" || names(tmp) != "tmp-c" || names(und) != "" {
		t.Fatalf("partition = %q %q %q %q", names(st), names(dep), names(tmp), names(und))
	}
	if !st[2].ExpiresAt.Equal(exp) {
		t.Fatal("a starred temporary app lost its expiry")
	}
	if _, _, _, und := partitionApps([]appRow{{App: "g", Verdict: "notdeployed"}}); names(und) != "g" {
		t.Fatalf("unstarred never-deployed = %q", names(und))
	}
	if got := names(filterApps([]appRow{{App: "shop", URL: "shop.example.com"}, {App: "blog", URL: "news.example.org"}}, appFilter("  NEWS "))); got != "blog" {
		t.Fatalf("filter by host = %q", got)
	}
}

func TestAppsHeadSpeaksForEveryApp(t *testing.T) {
	ok := appRow{App: "a", Verdict: "ok"}
	draft := appRow{App: "b", Verdict: "notdeployed"}
	bad := appRow{App: "c", Verdict: "attention", Needs: []needItem{{Lead: "c", Tone: "bad"}}}
	wait := appRow{App: "d", Verdict: "ok", Approval: true, Needs: []needItem{{Lead: "d", Tone: "wait"}}}
	blind := appRow{App: "e", Verdict: "unknown"}
	for _, c := range []struct {
		name        string
		rows        []appRow
		complete    bool
		title, line string
		needs       string
	}{
		{"fine", []appRow{ok, ok, draft}, true, "Everything looks good", "2 deployed, 1 not deployed yet", ""},
		{"not everything was read", []appRow{ok, ok}, false, "Apps", "2 deployed", ""},
		{"one cannot be told", []appRow{ok, blind}, true, "Apps", "1 deployed, 1 not reporting", ""},
		{"somebody else must confirm", []appRow{ok, {App: "d", Verdict: "ok", Approval: true}}, true, "Apps", "1 deployed", ""},
		{"only drafts", []appRow{draft}, true, "Apps", "1 not deployed yet", ""},
		{"one", []appRow{ok, wait}, true, "1 of 2 apps needs you", "1 deployed", "d"},
		{"the broken ones first", []appRow{wait, bad, ok}, true, "2 of 3 apps need you", "1 deployed", "c,d"},
		{"the only app", []appRow{bad}, true, "c needs you", "", "c"},
	} {
		needs, h := appsHead(c.rows, c.complete)
		var leads []string
		for _, n := range needs {
			leads = append(leads, n.Lead)
		}
		if h.Title != c.title || h.Line != c.line || strings.Join(leads, ",") != c.needs {
			t.Errorf("%s: %q / %q / %q", c.name, h.Title, h.Line, leads)
		}
	}
}

// The account home fills the three lists from the viewer's stars and the
// rows' expiries, filters by q and keeps Apps whole.
func TestAccountHomePartitionsByViewer(t *testing.T) {
	fx := newConsoleFixture(t)
	exp := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	tempApp(t, fx, "tmp-a", exp)
	tempApp(t, fx, "tmp-b", exp)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-home-paul")
	star(t, fx, paul, csrf, "tmp-a", "true")
	star(t, fx, paul, csrf, "kass", "true")

	names := func(rs []appRow) string {
		var n []string
		for _, r := range rs {
			n = append(n, r.App)
		}
		return strings.Join(n, ",")
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(err)
	}
	lists := func(addr, q string) page {
		t.Helper()
		var p page
		for _, a := range []appRow{{App: "kass", Verdict: "ok"}, {App: "titogo", Verdict: "attention"}, {App: "tmp-a", Verdict: "ok"}, {App: "tmp-b", Verdict: "notdeployed"}} {
			p.Apps = append(p.Apps, a)
		}
		if err := fx.srv.fillAppLists(context.Background(), &p, acct, nil, addr, q); err != nil {
			t.Fatal(err)
		}
		return p
	}
	starred := func(rs []appRow) string {
		var n []string
		for _, r := range rs {
			if r.Starred {
				n = append(n, r.App)
			}
		}
		return strings.Join(n, ",")
	}
	got := lists("paul@keymail.dev", "")
	if names(got.StarredApps) != "kass,tmp-a" || names(got.DeployedApps) != "titogo" || names(got.TemporaryApps) != "tmp-b" || len(got.UndeployedApps) != 0 {
		t.Fatalf("paul's lists = %q %q %q %q", names(got.StarredApps), names(got.DeployedApps), names(got.TemporaryApps), names(got.UndeployedApps))
	}
	if starred(got.StarredApps) != "kass,tmp-a" || starred(got.DeployedApps)+starred(got.TemporaryApps) != "" {
		t.Fatalf("paul's stars = %q %q %q", starred(got.StarredApps), starred(got.DeployedApps), starred(got.TemporaryApps))
	}
	if !got.StarredApps[1].ExpiresAt.Equal(exp) || !got.StarredApps[0].ExpiresAt.IsZero() {
		t.Fatalf("expiries = %v %v", got.StarredApps[1].ExpiresAt, got.StarredApps[0].ExpiresAt)
	}
	// The filter narrows the lists, never Apps.
	got = lists("paul@keymail.dev", " TMP ")
	if got.AppFilter != "tmp" || len(got.Apps) != 4 || names(got.StarredApps) != "tmp-a" || len(got.DeployedApps) != 0 || names(got.TemporaryApps) != "tmp-b" {
		t.Fatalf("filtered = %q %d %q %q %q", got.AppFilter, len(got.Apps), names(got.StarredApps), names(got.DeployedApps), names(got.TemporaryApps))
	}
	got = lists("paul@keymail.dev", "nothing-matches")
	if len(got.StarredApps)+len(got.DeployedApps)+len(got.TemporaryApps)+len(got.UndeployedApps) != 0 {
		t.Fatalf("no-match = %q", names(got.DeployedApps))
	}
	got = lists("kim@keymail.dev", "")
	if len(got.StarredApps) != 0 || names(got.DeployedApps) != "titogo,kass" || names(got.TemporaryApps) != "tmp-a,tmp-b" || starred(got.DeployedApps)+starred(got.TemporaryApps) != "" {
		t.Fatalf("kim's lists = %q %q", names(got.DeployedApps), names(got.TemporaryApps))
	}
	// The page itself renders with all of it in place.
	for _, u := range []string{fx.u("/"), fx.u("/?q=tmp")} {
		if status, _, _ := get(t, paul, u); status != http.StatusOK {
			t.Fatalf("GET %s = %d", u, status)
		}
	}
}

// Stars live in SQLite: a reopened store still has them.
func TestAppStarsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAppStar(1, "paul@keymail.dev", "life-1", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAppStar(1, "paul@keymail.dev", "", true, time.Now()); err == nil {
		t.Fatal("a star with no lifetime was accepted")
	}
	st.Close()
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if l, err := st.StarredLifetimes(context.Background(), 1, "paul@keymail.dev"); err != nil || !l["life-1"] || len(l) != 1 {
		t.Fatalf("after reopen = %v %v", l, err)
	}
	if l, _ := st.StarredLifetimes(context.Background(), 2, "paul@keymail.dev"); len(l) != 0 {
		t.Fatalf("account 2 sees account 1's star: %v", l)
	}
}

func extend(t *testing.T, fx *consoleFixture, c *http.Client, csrf, app, days string) (int, string) {
	t.Helper()
	status, loc, _ := postForm(t, c, fx.u("/apps/"+app+"/extend"), url.Values{"csrf": {csrf}, "days": {days}, "q": {"tmp"}})
	return status, loc
}

func TestAppExtendMovesTheExpiryWithinTheCap(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-extend")
	exp := time.Now().Add(2 * 24 * time.Hour).Truncate(time.Second)
	tempApp(t, fx, "tmp-a", exp)

	status, loc := extend(t, fx, paul, csrf, "tmp-a", "7")
	if status != http.StatusSeeOther || loc != fx.path("/apps/tmp-a/settings") {
		t.Fatalf("extend = %d %q", status, loc)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.ExpiresAt != exp.Add(7*24*time.Hour).Unix() {
		t.Fatalf("expiry = %v, want the old expiry plus 7 days", time.Unix(l.ExpiresAt, 0))
	}
	// 9 days out plus 30 is past the cap: 30 days from now, not more.
	before := time.Now()
	extend(t, fx, paul, csrf, "tmp-a", "30")
	after := time.Now()
	l := lifeOf(t, fx, "tmp-a")
	if l.ExpiresAt < before.Add(temporaryTTLMax).Unix()-1 || l.ExpiresAt > after.Add(temporaryTTLMax).Unix() {
		t.Fatalf("capped expiry = %v, want 30 days from now", time.Unix(l.ExpiresAt, 0))
	}
	// At the cap, a further extension changes nothing and never shortens.
	capped := l.ExpiresAt
	if status, _ := extend(t, fx, paul, csrf, "tmp-a", "1"); status != http.StatusSeeOther {
		t.Fatalf("extend at the cap = %d", status)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.ExpiresAt < capped {
		t.Fatalf("expiry moved earlier: %v < %v", l.ExpiresAt, capped)
	}
}

func TestExtendAppExpiryRefusals(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)

	// Past the cap already (clock moved, or set by hand): refused, unchanged.
	far := now.Add(temporaryTTLMax + time.Hour)
	tempApp(t, fx, "tmp-far", far)
	if _, err := fx.srv.extendAppExpiry(t.Context(), acct, "tmp-far", 30, now); err != errExpiryAtLimit {
		t.Fatalf("beyond the cap: %v, want errExpiryAtLimit", err)
	}
	if l := lifeOf(t, fx, "tmp-far"); l.ExpiresAt != far.Unix() {
		t.Fatal("an extension shortened the expiry")
	}
	// Expired but not yet trashed by the pass: refused, unchanged.
	gone := now.Add(-time.Minute)
	tempApp(t, fx, "tmp-old", gone)
	if _, err := fx.srv.extendAppExpiry(t.Context(), acct, "tmp-old", 1, now); err != errTemporaryExpired {
		t.Fatalf("expired: %v, want errTemporaryExpired", err)
	}
	if l := lifeOf(t, fx, "tmp-old"); l.ExpiresAt != gone.Unix() {
		t.Fatal("an expired app's expiry moved")
	}
	// Permanent, trashed, restoring, purged.
	if _, err := fx.srv.extendAppExpiry(t.Context(), acct, "kass", 1, now); err != errNotTemporary {
		t.Fatalf("permanent: %v", err)
	}
	if l := lifeOf(t, fx, "kass"); l.Temporary() {
		t.Fatal("an extension made a permanent app temporary")
	}
	// Trashed in the bucket: settling first finds it (restoring is the same
	// temporaryLive refusal).
	tempApp(t, fx, "tmp-t", now.Add(time.Hour))
	if err := release.TrashApp(t.Context(), fx.rel, fx.sqid, "tmp-t", expiryActor, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.extendAppExpiry(t.Context(), acct, "tmp-t", 1, now); err != errTemporaryInTrash {
		t.Fatalf("trashed: %v", err)
	}
	if l := lifeOf(t, fx, "tmp-t"); l.ExpiresAt != now.Add(time.Hour).Unix() {
		t.Fatal("a trashed app's expiry moved")
	}
	if _, err := fx.srv.extendAppExpiry(t.Context(), acct, "tmp-none", 1, now); err != errAppGone {
		t.Fatalf("no row: %v", err)
	}
}

func TestAppExtendGates(t *testing.T) {
	fx := newConsoleFixture(t)
	exp := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	tempApp(t, fx, "tmp-a", exp)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-extend-paul")
	kim, kimCSRF := signInAs(t, fx, "kim@keymail.dev", "code-extend-kim")
	eve, eveCSRF := signInAs(t, fx, "eve@keymail.dev", "code-extend-eve")

	if status, _ := extend(t, fx, paul, "wrong", "tmp-a", "7"); status != http.StatusForbidden {
		t.Errorf("bad CSRF = %d, want 403", status)
	}
	for _, d := range []string{"", "0", "2", "31", "-1", "7d"} {
		if status, _ := extend(t, fx, paul, csrf, "tmp-a", d); status != http.StatusBadRequest {
			t.Errorf("days=%q = %d, want 400", d, status)
		}
	}
	// A member gets the same 404 a non-member does.
	if status, _ := extend(t, fx, kim, kimCSRF, "tmp-a", "7"); status != http.StatusNotFound {
		t.Errorf("member extend = %d, want 404", status)
	}
	if status, _ := extend(t, fx, eve, eveCSRF, "tmp-a", "7"); status != http.StatusNotFound {
		t.Errorf("non-member extend = %d, want 404", status)
	}
	if l := lifeOf(t, fx, "tmp-a"); l.ExpiresAt != exp.Unix() {
		t.Fatalf("a refused extension moved the expiry to %v", time.Unix(l.ExpiresAt, 0))
	}
	// A permanent app: redirect, no expiry set.
	if status, _ := extend(t, fx, paul, csrf, "kass", "7"); status != http.StatusSeeOther {
		t.Errorf("permanent extend = %d", status)
	}
	if l := lifeOf(t, fx, "kass"); l.Temporary() {
		t.Fatal("extend made a permanent app temporary")
	}
}

// An extension queued on the app lock behind the expiry pass's trash finds
// the trash when it gets the lock and refuses (TestKeepAndTTLRecheckAfterTheLock's
// shape).
func TestAppExtendRechecksAfterTheLock(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-extend-race")
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	tempApp(t, fx, "tmp-a", exp)

	unlock := fx.srv.lockApp(fx.sqid, "tmp-a")
	done := make(chan int, 1)
	go func() {
		status, _ := extend(t, fx, paul, csrf, "tmp-a", "7")
		done <- status
	}()
	waitForWaiter(t, &fx.srv.appLocks, fx.sqid+"/tmp-a")
	if err := release.TrashApp(t.Context(), fx.rel, fx.sqid, "tmp-a", expiryActor, time.Now()); err != nil {
		t.Error(err)
	}
	unlock()
	if status := <-done; status != http.StatusSeeOther {
		t.Fatalf("queued extend = %d, want the 303 back with a notice", status)
	}
	if l := lifeOf(t, fx, "tmp-a"); !l.Trashed() || l.ExpiresAt != exp.Unix() {
		t.Fatalf("row = %+v, want trashed with its original expiry", l)
	}
}
