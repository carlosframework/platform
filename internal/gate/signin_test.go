package gate

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The two sign-in cookies leave every request handed to tenant code; every
// other cookie, carlos_gate included, stays in order (spec §9). A request
// with none is left exactly as it came.
func TestSigninStripCookies(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Cookie", "a=1; "+SigninCookieName+"=p; "+CookieName+"=g; "+SigninTxCookieName+"=tx; b=2; "+SigninCookieName+"=q")
	if !stripSignin(r) {
		t.Fatal("readable sign-in cookies refused")
	}
	if got, want := r.Header.Get("Cookie"), "a=1; "+CookieName+"=g; b=2"; got != want {
		t.Fatalf("Cookie = %q, want %q", got, want)
	}

	raw := "a=1;  weird=\"q\""
	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Cookie", raw)
	if !stripSignin(r) || r.Header.Get("Cookie") != raw {
		t.Fatalf("a request with no sign-in cookie was rewritten: %q", r.Header.Get("Cookie"))
	}

	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Cookie", SigninCookieName+"=only")
	if !stripSignin(r) || len(r.Header.Values("Cookie")) != 0 {
		t.Fatalf("Cookie = %q, want none", r.Header.Values("Cookie"))
	}
}

// A sign-in cookie the parser could not read is never handed on: the caller
// refuses the request (400), whatever else it carries.
func TestSigninStripCookiesUnreadable(t *testing.T) {
	for _, v := range []string{
		SigninCookieName + "=a\"b",
		"x=1; " + SigninTxCookieName + "=a\\b",
		" \t" + SigninCookieName + " =\"bad\"x",
		// A readable one beside the unreadable one: still refused, and
		// judged before any rewrite could drop the bad one silently.
		SigninCookieName + "=good; " + SigninTxCookieName + "=a\"b",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Cookie", v)
		if stripSignin(r) {
			t.Errorf("Cookie %q: an unreadable sign-in cookie was let through", v)
		}
	}
}

func signinPage(t *testing.T, method string, status int, p SigninPage) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	WriteSigninPage(w, httptest.NewRequest(method, "/x", nil), status, p)
	if w.Code != status {
		t.Fatalf("status = %d, want %d", w.Code, status)
	}
	for k, v := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer", "X-Robots-Tag": "noindex, nofollow"} {
		if got := w.Header().Get(k); got != v {
			t.Fatalf("%s = %q, want %q", k, got, v)
		}
	}
	return w
}

// The Sign-in page's variants (spec §3.8): the link only where it is given,
// the record host as plain text on a closed name, no body on HEAD.
func TestSigninPageVariants(t *testing.T) {
	const host, record = "shop.k3v9qzt.apps.example.com", "shop.k3v9qzt.apps.example.com"
	b := signinPage(t, http.MethodGet, http.StatusUnauthorized, SigninPage{Host: host, Start: "/.carlos/signin/start?next=%2Forders"}).Body.String()
	for _, want := range []string{"<title>Sign-in required</title>", "<h1>Sign-in required</h1>",
		"<code>" + host + "</code> is private. Members sign in to continue.",
		`<a class="button" href="/.carlos/signin/start?next=%2Forders">Sign in</a>`} {
		if !strings.Contains(b, want) {
			t.Fatalf("page lacks %q:\n%s", want, b)
		}
	}

	b = signinPage(t, http.MethodGet, http.StatusUnauthorized, SigninPage{Host: "shop.shop.apps.example.com", RecordHost: record}).Body.String()
	if !strings.Contains(b, "<code>shop.shop.apps.example.com</code> is private. To sign in, go to <code>"+record+"</code>.") ||
		strings.Contains(b, "<a ") || strings.Contains(b, "href") {
		t.Fatalf("closed-name page:\n%s", b)
	}

	b = signinPage(t, http.MethodGet, http.StatusUnauthorized, SigninPage{Host: host}).Body.String()
	if !strings.Contains(b, "<code>"+host+"</code> is private. Sign-in isn’t offered at this address.") || strings.Contains(b, "href") {
		t.Fatalf("no-link page:\n%s", b)
	}

	b = signinPage(t, http.MethodGet, http.StatusServiceUnavailable, SigninPage{Host: host, Start: "/.carlos/signin/start?next=%2F", Unavailable: true}).Body.String()
	if !strings.Contains(b, "Sign-in isn’t available right now. Try again in a few minutes.") ||
		!strings.Contains(b, `href="/.carlos/signin/start?next=%2F">Try again</a>`) {
		t.Fatalf("503 page:\n%s", b)
	}

	// A host or link is text, never markup.
	b = signinPage(t, http.MethodGet, http.StatusUnauthorized, SigninPage{Host: "<b>x", Start: `/s?next="><script>`}).Body.String()
	if strings.Contains(b, "<b>x") || strings.Contains(b, "<script>") {
		t.Fatalf("page did not escape its fields:\n%s", b)
	}

	if b := signinPage(t, http.MethodHead, http.StatusUnauthorized, SigninPage{Host: host, Start: "/s"}).Body.String(); b != "" {
		t.Fatalf("HEAD body = %q, want none", b)
	}
}

func TestSigninUnreadableCookiePage(t *testing.T) {
	w := httptest.NewRecorder()
	WriteUnreadableSigninCookie(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusBadRequest || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, Cache-Control %q", w.Code, w.Header().Get("Cache-Control"))
	}
	b := w.Body.String()
	for _, want := range []string{"<h1>This request can’t be read</h1>",
		"Your browser sent a sign-in cookie for this site that can’t be read. Clear this site’s cookies, then reload the page."} {
		if !strings.Contains(b, want) {
			t.Fatalf("page lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, "href") {
		t.Fatalf("400 page has a link:\n%s", b)
	}
}

// stripSignin judges and strips, as an edge dispatch does, and reports
// whether the request may go on.
func stripSignin(r *http.Request) bool {
	c := JudgeSigninCookies(r)
	if c.Readable() {
		c.Strip(r)
	}
	return c.Readable()
}
