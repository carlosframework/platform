package console

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestDeploymentRoutesAndHistory(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/kass/releases"))
	if status != 200 {
		t.Fatalf("releases status = %d", status)
	}
	for _, want := range []string{`/apps/kass/releases#version-v1`, `/apps/kass/instances?channel=stable`, `id="version-v1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("releases missing %q", want)
		}
	}
}

func TestReleaseBackTabOnlyAcceptsLocalDestinations(t *testing.T) {
	for _, value := range []string{"releases", "deployments", "", "https://other.example/", "../settings", "//other.example"} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(url.Values{"back": {value}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		want := ""
		if value == "releases" || value == "deployments" {
			want = "releases"
		}
		if got := releaseBackTab(r); got != want {
			t.Errorf("back %q = %q, want %q", value, got, want)
		}
	}
}

// navPath is a path as the page's links write it: under the account's
// name (Nav), where fx.path writes the sqid (Base).
func navPath(p string) string { return "/a/ops" + p }

// releasesPageFixture is the Releases page's full shape: beta ahead of
// stable (so Beta has a build to make live), stable with a history (so live
// has its Roll back), the fixture's canary, and a tag.
func releasesPageFixture(t *testing.T) *consoleFixture {
	t.Helper()
	fx := newConsoleFixture(t)
	ctx := context.Background()
	shipVersion(t, fx, "kass", "v3")
	seedChannel(t, fx, "kass", "beta", "v3")
	seedChannel(t, fx, "kass", "stable", "v2")
	if err := release.Ship(ctx, fx.rel, release.OpsAccount, release.Manifest{
		Schema: 1, App: "kass", Version: "0.5.0-1", Kind: "binary", BuiltAt: "2026-08-08T10:00:00Z",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "kass"}},
	}, map[string][]byte{"linux-amd64": []byte("bin")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := release.EnsureTag(ctx, fx.rel, release.OpsAccount, "kass", "0.5.0-1", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	return fx
}

// section cuts the page from the from marker to the to marker.
func section(t *testing.T, body, from, to string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, from)
	if !ok {
		t.Fatalf("page has no %q", from)
	}
	out, _, ok := strings.Cut(rest, to)
	if !ok {
		t.Fatalf("page has no %q after %q", to, from)
	}
	return out
}

func TestReleasesPageOrder(t *testing.T) {
	fx := releasesPageFixture(t)
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/kass/releases"))
	if status != http.StatusOK {
		t.Fatalf("releases = %d", status)
	}
	last := -1
	for _, id := range []string{`id="live-now"`, `id="versions"`, `id="channels-ladder"`, `id="canaries"`, `id="tags"`} {
		i := strings.Index(body, id)
		if i < 0 {
			t.Fatalf("page has no %s", id)
		}
		if i <= last {
			t.Errorf("%s is out of order", id)
		}
		last = i
	}
	for _, fold := range []string{`<details class="reveal" id="channels-ladder">`, `<details class="reveal" id="canaries">`, `<details class="reveal" id="tags">`} {
		if !strings.Contains(body, fold) {
			t.Errorf("page has no closed fold %s", fold)
		}
	}
	live := section(t, body, `id="live-now"`, `id="versions"`)
	for _, want := range []string{
		`href="` + navPath("/apps/kass/instances?channel=stable") + `"`,
		`href="` + navPath("/apps/kass/releases#version-v2") + `"`,
		">Make live</button>",
	} {
		if !strings.Contains(live, want) {
			t.Errorf("Running now missing %q:\n%s", want, live)
		}
	}
	// Live leads.
	if s, b := strings.Index(live, `data-step="stable"`), strings.Index(live, `data-step="beta"`); s < 0 || b < s {
		t.Errorf("live (%d) does not come before beta (%d)", s, b)
	}
}

// Live has one Roll back, beside what is live and naming where it lands.
// The other steps' sit in the closed Release steps fold.
func TestReleasesPageHasOneLiveRollBack(t *testing.T) {
	fx := releasesPageFixture(t)
	seedChannel(t, fx, "kass", "beta", "v2")
	seedChannel(t, fx, "kass", "beta", "v3")
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/kass/releases"))
	live := section(t, body, `id="live-now"`, `id="versions"`)
	if n := strings.Count(live, `/rollback"`); n != 1 {
		t.Fatalf("%d rollback forms in Running now, want 1", n)
	}
	form := section(t, live, `/rollback"`, "</form>")
	for _, want := range []string{`name="back" value="releases"`, `name="channel" value="stable"`, ">Roll back to v1</button>"} {
		if !strings.Contains(form, want) {
			t.Errorf("the rollback form lacks %s:\n%s", want, form)
		}
	}
	_, rest, _ := strings.Cut(body, `id="versions"`)
	if n := strings.Count(rest, `/rollback"`); n != 1 {
		t.Fatalf("%d rollback forms after Running now, want beta's one", n)
	}
	if fold := section(t, rest, `id="channels-ladder"`, `id="canaries"`); !strings.Contains(fold, `/rollback"`) || strings.Contains(section(t, fold, `/rollback"`, "</form>"), `value="stable"`) {
		t.Errorf("beta's Roll back is not in Release steps:\n%s", fold)
	}
}

func TestDeploymentsRedirectsToReleases(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	status, loc, _ := get(t, c, fx.u("/apps/kass/deployments?x=1"))
	if status != http.StatusSeeOther || loc != fx.path("/apps/kass/releases") {
		t.Fatalf("deployments = %d %q, want 303 to %q", status, loc, fx.path("/apps/kass/releases"))
	}
	assertNonMember404(t, fx, "/apps/kass/deployments")
}

// TestReleasesLiveNowSurvivesListingFailure: Live now reads only the app
// view, so a failed version listing costs the Versions part and nothing
// else.
func TestReleasesLiveNowSurvivesListingFailure(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	fx.srv.cfg.Releases = listFailStore{fx.rel}
	status, _, body := get(t, c, fx.u("/apps/kass/releases"))
	if status != http.StatusOK {
		t.Fatalf("releases = %d", status)
	}
	for _, want := range []string{"Could not list this app", `id="live-now"`, `/apps/kass/instances?channel=stable`} {
		if !strings.Contains(body, want) {
			t.Errorf("releases missing %q", want)
		}
	}
}

var versionRowRE = regexp.MustCompile(`<li id="version-([^"]+)"`)

func versionRows(body string) []string {
	var out []string
	for _, m := range versionRowRE.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestReleasesOlderVersionsAreReachable(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/kass/releases"))
	if strings.Contains(body, `rel="next"`) {
		t.Fatal("two versions, yet page 1 links an older page")
	}

	shipped := map[string]bool{"v1": true, "v2": true}
	for i := 10; i <= 30; i++ {
		v := fmt.Sprintf("v%d", i)
		shipVersion(t, fx, "kass", v)
		shipped[v] = true
	}
	_, _, page1 := get(t, c, fx.u("/apps/kass/releases"))
	rows1 := versionRows(page1)
	if len(rows1) != 20 {
		t.Fatalf("page 1 has %d version rows, want 20", len(rows1))
	}
	next := regexp.MustCompile(`<a href="([^"]*)" rel="next">Older versions</a>`).FindStringSubmatch(page1)
	if next == nil || !strings.HasSuffix(next[1], "/releases?page=2#versions") {
		t.Fatalf("page 1 has no Older versions link to page 2: %v", next)
	}

	status, _, page2 := get(t, c, fx.u("/apps/kass/releases?page=2"))
	if status != http.StatusOK {
		t.Fatalf("page 2 = %d", status)
	}
	rows2 := versionRows(page2)
	if len(rows2) != 3 {
		t.Fatalf("page 2 has %d version rows, want 3", len(rows2))
	}
	if !regexp.MustCompile(`<a href="[^"]*/releases#versions" rel="prev">Newer versions</a>`).MatchString(page2) {
		t.Error("page 2 has no Newer versions link back to page 1")
	}
	if strings.Contains(page2, `rel="next"`) {
		t.Error("page 2 is the last, yet links an older page")
	}
	seen := map[string]bool{}
	for _, v := range append(rows1, rows2...) {
		if seen[v] {
			t.Errorf("%s is on both pages", v)
		}
		seen[v] = true
	}
	if !reflect.DeepEqual(seen, shipped) {
		t.Errorf("pages 1 and 2 show %v, want every shipped version %v", seen, shipped)
	}

	status, _, page3 := get(t, c, fx.u("/apps/kass/releases?page=3"))
	if status != http.StatusOK || len(versionRows(page3)) != 0 || !strings.Contains(page3, "No versions on this page.") {
		t.Errorf("page 3 = %d with %d rows; want 200, none and the empty-page note", status, len(versionRows(page3)))
	}
	if !strings.Contains(page3, `rel="prev">Newer versions</a>`) {
		t.Error("page 3 has no Newer versions link")
	}

	for _, q := range []string{"0", "-1", "x", "1001"} {
		_, _, b := get(t, c, fx.u("/apps/kass/releases?page="+q))
		if got := versionRows(b); !reflect.DeepEqual(got, rows1) {
			t.Errorf("?page=%s shows %v, want page 1's %v", q, got, rows1)
		}
	}
}

// TestNoLinkPointsAtDeployments: no tab links the retired /deployments
// path, and the Overview's Releases panel links the Releases tab.
func TestNoLinkPointsAtDeployments(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	for _, tab := range []string{"", "/instances", "/releases", "/logs", "/errors", "/availability", "/analytics", "/activity", "/settings"} {
		status, _, body := get(t, c, fx.u("/apps/kass"+tab))
		if status != http.StatusOK {
			t.Errorf("GET %s = %d", tab, status)
		}
		if strings.Contains(body, `/deployments"`) {
			t.Errorf("/apps/kass%s links /deployments", tab)
		}
	}
	_, _, overview := get(t, c, fx.u("/apps/kass"))
	panel := section(t, overview, `id="overview-releases"`, "</section>")
	if !strings.Contains(panel, "<h2>Releases</h2>") || !strings.Contains(panel, `href="`+navPath("/apps/kass/releases")+`"`) {
		t.Errorf("the Releases panel does not lead to Releases:\n%s", panel)
	}
}

// TestReleasesCanaryControlsIgnoreThePage: the Canaries fold offers page
// 1's versions on every page of Versions, a page past the end included.
func TestReleasesCanaryControlsIgnoreThePage(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	for i := 10; i <= 30; i++ {
		shipVersion(t, fx, "kass", fmt.Sprintf("v%d", i))
	}
	canaryForm := func(q string) string {
		t.Helper()
		_, _, body := get(t, c, fx.u("/apps/kass/releases"+q))
		_, main, _ := strings.Cut(body, "<main>")
		return section(t, main, `/apps/kass/canary"`, "</form>")
	}
	page1 := canaryForm("")
	if n := strings.Count(page1, "<option "); n != 20 {
		t.Fatalf("page 1's canary form offers %d versions, want 20:\n%s", n, page1)
	}
	for _, q := range []string{"?page=2", "?page=3"} {
		if got := canaryForm(q); got != page1 {
			t.Errorf("%s's canary form differs from page 1's:\n%s\nwant:\n%s", q, got, page1)
		}
	}
}

// TestReleasesPagerStopsAtThePageLimit: ?page= past maxVersionsPage reads
// as page 1, so the last accepted page links no older one.
func TestReleasesPagerStopsAtThePageLimit(t *testing.T) {
	render := func(pageNum int) string {
		t.Helper()
		p := page{
			Detail: &AppView{App: "shop"}, Account: &Account{}, AppName: "shop", Nav: "/a/ops",
			StatusCopy: approvedStatusCopy, Versions: []VersionView{{Version: "v1"}},
			VersionsPageNum: pageNum, VersionsMore: true,
		}
		var out strings.Builder
		if err := templates.ExecuteTemplate(&out, "app_releases", p); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if body := render(maxVersionsPage - 1); !strings.Contains(body, fmt.Sprintf(`/releases?page=%d#versions" rel="next"`, maxVersionsPage)) {
		t.Errorf("page %d does not link page %d", maxVersionsPage-1, maxVersionsPage)
	}
	body := render(maxVersionsPage)
	if strings.Contains(body, `rel="next"`) {
		t.Errorf("page %d links an older page, which ?page= would read as page 1", maxVersionsPage)
	}
	if !strings.Contains(body, fmt.Sprintf(`/releases?page=%d#versions" rel="prev"`, maxVersionsPage-1)) {
		t.Errorf("page %d lost its Newer versions link", maxVersionsPage)
	}
}
