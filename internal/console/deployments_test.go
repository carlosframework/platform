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

func TestDeploymentTargetsKeepObservationSeparate(t *testing.T) {
	view := &AppView{
		Channels: []ChannelView{{Name: "edge", Version: "new"}, {Name: "stable", Err: "unavailable"}, {Name: "empty"}},
		Routes: []RouteView{
			{Account: "ours", Channel: "edge", Version: "alias", Platform: true},
			{Account: "ours", Channel: "edge", Version: "new", Kind: "static"},
			{Account: "ours", Channel: "edge", Version: "old", Kind: "service"},
			{Account: "ours", Channel: "edge", Version: "old"},
			{Account: "ours", Channel: "edge", Version: "new"},
			{Account: "ours", Channel: "edge", Version: "old"},
			{Account: "ours", Channel: "edge"},
			{Account: "ours", Channel: "canary/custom", Version: "custom"},
			{Account: "ours", Version: "running"},
			{Account: "theirs", Channel: "foreign", Version: "secret"},
		},
	}
	want := []deploymentTarget{
		{Channel: "canary/custom", Total: 1, Versions: []deploymentObservedVersion{{Version: "custom", Count: 1}}},
		{Channel: "edge", Target: "new", Total: 6, Unknown: 3, Versions: []deploymentObservedVersion{{Version: "new", Count: 1}, {Version: "old", Count: 2}}},
		{Channel: "empty"},
		{Channel: "stable", TargetErr: "unavailable", Total: 1, Versions: []deploymentObservedVersion{{Version: "running", Count: 1}}},
	}
	if got := assembleDeploymentTargets(view, "ours"); !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %#v, want %#v", got, want)
	}
}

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
// stable (so What's next has a candidate), stable with a history (so Live
// now has its one Roll back), the fixture's canary, and a tag.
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
	for _, id := range []string{`id="whats-next"`, `id="live-now"`, `id="versions"`, `id="channels-ladder"`, `id="canaries"`, `id="tags"`} {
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
		"<th scope=\"col\">Live</th>", "<th scope=\"col\">Before</th>", "<th scope=\"col\">Running</th>",
		`href="` + navPath("/apps/kass/instances?channel=stable") + `"`,
	} {
		if !strings.Contains(live, want) {
			t.Errorf("Live now missing %q:\n%s", want, live)
		}
	}
	if strings.Contains(live, "View instances") {
		t.Error("Live now still says View instances")
	}
}

func TestReleasesPageHasOneRollBack(t *testing.T) {
	fx := releasesPageFixture(t)
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/kass/releases"))
	_, main, _ := strings.Cut(body, "<main>")
	if n := strings.Count(main, ">Roll back</button>"); n != 1 {
		t.Fatalf("%d Roll back buttons, want 1", n)
	}
	at := strings.Index(main, ">Roll back</button>")
	if live, versions := strings.Index(main, `id="live-now"`), strings.Index(main, `id="versions"`); at < live || at > versions {
		t.Errorf("the Roll back sits at %d, outside Live now (%d to %d)", at, live, versions)
	}
	if n := strings.Count(main, `/rollback"`); n != 1 {
		t.Fatalf("%d rollback forms, want 1", n)
	}
	form := section(t, main, `/rollback"`, "</form>")
	if !strings.Contains(form, `name="back" value="releases"`) {
		t.Errorf("the rollback form does not come back to releases:\n%s", form)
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

var versionRowRE = regexp.MustCompile(`<tr id="version-([^"]+)"`)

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
// path, and the Overview tile names the Releases tab.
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
	tile := section(t, overview, `<a class="tile" href="`+navPath("/apps/kass/releases")+`">`, "</a>")
	if !strings.Contains(tile, "<h2>Releases</h2>") {
		t.Errorf("the Releases tile is not headed Releases:\n%s", tile)
	}
}

func TestLiveNowTargetsHidesUndeclaredChannelsOnOneChannelApps(t *testing.T) {
	targets := []deploymentTarget{{Channel: "canary/rc1"}, {Channel: "edge"}}
	one := &AppView{Pipeline: &release.Pipeline{Channels: []release.PipelineChannel{{Name: "edge"}}}}
	if got := liveNowTargets(one, targets); !reflect.DeepEqual(got, []deploymentTarget{{Channel: "edge"}}) {
		t.Errorf("one-channel app keeps %v, want edge only", got)
	}
	if got := liveNowTargets(&AppView{}, targets); !reflect.DeepEqual(got, targets) {
		t.Errorf("no pipeline keeps %v, want both", got)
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
