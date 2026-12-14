package console

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// keepFixture is lapseFixture with paul as an owner of the lapsed account,
// on the real clock (the page's handlers use it): free since eight days
// ago, so after the pass now the two newest are off.
func keepFixture(t *testing.T, turnOff bool) (*consoleFixture, *Account, *http.Client, string) {
	t.Helper()
	fx, acct, _ := lapseFixture(t)
	if err := fx.st.AddMember(acct.ID, "paul@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-8 * 24 * time.Hour)
	applyPlan(t, fx, acct, "personal", nil, nil, base.Add(-time.Hour))
	applyPlan(t, fx, acct, "free", nil, nil, base)
	if turnOff {
		fx.srv.planGracePass(context.Background(), time.Now())
		if got, want := disabledOf(t, fx, acct), []string{"blog-1.example.com", "shop-2.example.com"}; !slices.Equal(got, want) {
			t.Fatalf("fixture: disabled = %v, want %v", got, want)
		}
	}
	c := signInPaul(t, fx)
	return fx, acct, c, sessionToken(t, fx, c)
}

func keepURL(fx *consoleFixture, acct *Account) string {
	return fx.ts.URL + "/a/" + acct.Sqid + "/plan/keep"
}

func TestKeepPageListsRunningThings(t *testing.T) {
	fx, acct, c, _ := keepFixture(t, true)
	status, _, body := get(t, c, keepURL(fx, acct))
	if status != http.StatusOK {
		t.Fatalf("GET = %d", status)
	}
	for _, want := range []string{planKeepCopy["keep.title"], "shop", "blog", "shop-1.example.com", "blog-1.example.com",
		"shop-2.example.com", `value="` + keepValue(lapseInstance, "blog-1.example.com", at(-97)) + `"`, `value="` + keepValue(lapseApp, "shop", at(-100)) + `"`, "covers 3 apps, "} {
		if !strings.Contains(body, want) {
			t.Fatalf("keep page lacks %q:\n%s", want, body)
		}
	}
}

func TestKeepPageOwnersOnly(t *testing.T) {
	fx, acct, _, _ := keepFixture(t, false)
	if err := fx.st.AddMember(acct.ID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	kim := newBrowser(t)
	fx.setUser("kim@keymail.dev")
	signUp(t, fx, kim, "code-kim-keep")
	if status, _, _ := get(t, kim, keepURL(fx, acct)); status != http.StatusNotFound {
		t.Fatalf("a member's GET = %d, want 404", status)
	}
	outsider := newBrowser(t)
	fx.setUser("eve@keymail.dev")
	signUp(t, fx, outsider, "code-eve-keep")
	if status, _, _ := get(t, outsider, keepURL(fx, acct)); status != http.StatusNotFound {
		t.Fatalf("an outsider's GET = %d, want 404", status)
	}
}

func keptRefs(t *testing.T, fx *consoleFixture, acct *Account) []string {
	t.Helper()
	items, err := fx.st.LapseItems(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		if it.Keep {
			out = append(out, it.Ref)
		}
	}
	slices.Sort(out)
	return out
}

func TestKeepSaveRefusesMoreThanTheCap(t *testing.T) {
	fx, acct, c, csrf := keepFixture(t, false)
	form := url.Values{"csrf": {csrf}, "keep": {keepValue(lapseApp, "shop", at(-100)), keepValue(lapseApp, "blog", at(-98)), keepValue(lapseInstance, "shop-1.example.com", at(-99)), keepValue(lapseInstance, "shop-2.example.com", at(-96)), keepValue(lapseInstance, "blog-0.example.com", at(-98).Add(time.Minute)), keepValue(lapseInstance, "blog-1.example.com", at(-97))}}
	if status, _, _ := postForm(t, c, keepURL(fx, acct), form); status != http.StatusSeeOther {
		t.Fatalf("POST = %d, want a redirect", status)
	}
	if got := keptRefs(t, fx, acct); got != nil {
		t.Fatalf("a refused save kept %v", got)
	}
	if _, _, body := get(t, c, keepURL(fx, acct)); !strings.Contains(body, "You chose 4, but the plan covers 3") {
		t.Fatalf("no too-many message:\n%s", body)
	}
}

func TestKeepSaveImpliesTheApp(t *testing.T) {
	fx, acct, c, csrf := keepFixture(t, false)
	// Two instances of each of two unticked apps take four places.
	form := url.Values{"csrf": {csrf}, "keep": {keepValue(lapseInstance, "shop-1.example.com", at(-99)), keepValue(lapseInstance, "shop-2.example.com", at(-96)), keepValue(lapseInstance, "blog-0.example.com", at(-98).Add(time.Minute)), keepValue(lapseInstance, "blog-1.example.com", at(-97))}}
	postForm(t, c, keepURL(fx, acct), form)
	if got := keptRefs(t, fx, acct); got != nil {
		t.Fatalf("over the cap through implied apps, kept %v", got)
	}
	// Three of them fill the three places, and their apps come with them.
	form = url.Values{"csrf": {csrf}, "keep": {keepValue(lapseInstance, "shop-1.example.com", at(-99)), keepValue(lapseInstance, "shop-2.example.com", at(-96)), keepValue(lapseInstance, "blog-1.example.com", at(-97))}}
	postForm(t, c, keepURL(fx, acct), form)
	if got, want := keptRefs(t, fx, acct), []string{"blog", "blog-1.example.com", "shop", "shop-1.example.com", "shop-2.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("kept %v, want %v: an instance is saved with its app", got, want)
	}
	fx.srv.planGracePass(context.Background(), time.Now())
	if got, want := disabledOf(t, fx, acct), []string{"blog-0.example.com", "shop-0.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("disabled = %v, want %v: the apps of what is kept stay on", got, want)
	}
}

func TestKeepSaveSwapsWhatIsOffAtOnce(t *testing.T) {
	fx, acct, c, csrf := keepFixture(t, true)
	form := url.Values{"csrf": {csrf}, "keep": {keepValue(lapseInstance, "blog-1.example.com", at(-97))}}
	status, _, _ := postForm(t, c, keepURL(fx, acct), form)
	if status != http.StatusSeeOther {
		t.Fatalf("POST = %d", status)
	}
	if got, want := disabledOf(t, fx, acct), []string{"blog-0.example.com", "shop-2.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("after keeping blog-1: disabled = %v, want %v", got, want)
	}
	if got, want := publishedDisabled(t, fx, acct), []string{"blog-0.example.com", "shop-2.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("record not republished in the same request: %v", got)
	}
}

func TestKeepPageWithoutACatalog(t *testing.T) {
	fx, acct, c, csrf := keepFixture(t, false)
	fx.srv.cfg.PlanCatalog = nil
	if status, _, _ := get(t, c, keepURL(fx, acct)); status != http.StatusNotFound {
		t.Fatalf("GET without a catalog = %d, want 404", status)
	}
	if status, _, _ := postForm(t, c, keepURL(fx, acct), url.Values{"csrf": {csrf}}); status != http.StatusNotFound {
		t.Fatalf("POST without a catalog = %d, want 404", status)
	}
}

func TestBannerLinksToKeepPage(t *testing.T) {
	fx, acct, c, _ := keepFixture(t, false)
	_, _, body := get(t, c, fx.ts.URL+"/a/"+acct.Sqid+"/")
	if !strings.Contains(body, `href="/a/`+acct.Sqid+`/plan/keep"`) {
		t.Fatalf("no link to the keep page:\n%s", body)
	}
}
