package edge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestParseRedirectsAcceptsTheSupportedForms(t *testing.T) {
	rs, err := parseRedirects([]byte(`# a comment

/old            /new
/blog/*         /posts/:splat      302
/docs/:slug     /guide/:slug       307   # trailing comment
/app/*          /app/index.html    200
/*              /404.html          404
/forced         /elsewhere         301!
https://www.example.com/*  https://example.com/:splat  301!
/ext            https://example.org/x?y=1  308
` + "/crlf /there 303\r\n"))
	if err != nil {
		t.Fatalf("parseRedirects: %v", err)
	}
	if _, err := parseRedirects([]byte("\ufeff/bom /ok\n")); err != nil {
		t.Fatalf("a file starting with a byte-order mark: %v", err)
	}
	if got := len(rs.rules); got != 9 {
		t.Fatalf("parsed %d rules, want 9", got)
	}
	if r := rs.rules[0]; r.status != 301 || r.force || r.line != 3 {
		t.Fatalf("rule 0 = %+v, want a 301 from line 3, not forced", r)
	}
	if r := rs.rules[6]; r.host != "www.example.com" || !r.force || !r.splat || r.prefix != "https://example.com" {
		t.Fatalf("host rule = %+v", r)
	}
}

func TestParseRedirectsRefusesWhatItCannotServe(t *testing.T) {
	for _, line := range []string{
		"/only-a-source",
		"/a /b 301 Country=us",
		"/a /b 301 extra",
		"/a /b 418",
		"/a /b 200x",
		"a /b",
		"/caf%ZZ /c",
		"/a%2Fb /c",
		"/%3Aname /c",
		"/a b",
		"/a //evil.example",
		`/a /\evil.example`,
		"/a/*/b /c",
		"/a* /c",
		"/:splat /c",
		"/:a/:a /c",
		"/:a-b /c",
		"/a//b /c",
		"/a?x=1 /c",
		"/a/../b /c",
		"https://www.example.com:8443/ /c",
		"/a https://example.org/ 200",
		"/a https://example.org/ 404",
		"/a ftp://example.org/",
		"/a https:///nohost",
	} {
		rs, err := parseRedirects([]byte(line + "\n"))
		if err == nil {
			t.Errorf("parseRedirects(%q) = %+v, want an error", line, rs.rules)
			continue
		}
		if !strings.Contains(err.Error(), "line 1:") {
			t.Errorf("parseRedirects(%q) error %q does not name the line", line, err)
		}
		if len(rs.rules) != 0 {
			t.Errorf("parseRedirects(%q) kept %d rules", line, len(rs.rules))
		}
	}
}

func TestParseRedirectsKeepsTheGoodLinesAroundABadOne(t *testing.T) {
	rs, err := parseRedirects([]byte("/a /b\n/c /d 999\n/e /f\n"))
	if err == nil || !strings.Contains(err.Error(), "line 2:") {
		t.Fatalf("err = %v, want one naming line 2", err)
	}
	if len(rs.rules) != 2 || rs.rules[1].line != 3 {
		t.Fatalf("rules = %+v, want lines 1 and 3", rs.rules)
	}
}

func TestParseRedirectsLimits(t *testing.T) {
	if _, err := parseRedirects([]byte(strings.Repeat("#", redirectsMaxBytes+1))); err == nil {
		t.Fatal("an oversized file parsed")
	}
	var b strings.Builder
	for range redirectsMaxRules + 1 {
		b.WriteString("/a /b\n")
	}
	rs, err := parseRedirects([]byte(b.String()))
	if err == nil || len(rs.rules) != redirectsMaxRules {
		t.Fatalf("%d rules, err %v: want %d rules and an error", len(rs.rules), err, redirectsMaxRules)
	}
}

func TestPackDirRefusesABadRedirectsFile(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"index.html": "home",
		"_redirects": "/ok /fine\n/a /b 418\n",
	})
	_, err := PackDir(dir)
	if err == nil || !strings.Contains(err.Error(), "_redirects") || !strings.Contains(err.Error(), "line 2:") {
		t.Fatalf("PackDir = %v, want a refusal naming _redirects line 2", err)
	}
	// Only the root file is the rules file; one deeper is content.
	if _, err := PackDir(writeTree(t, map[string]string{"sub/_redirects": "not rules"})); err != nil {
		t.Fatalf("PackDir with a nested _redirects: %v", err)
	}
}

// redirectFixture ships a site with a _redirects file behind a static
// handler, and returns a client that does not follow redirects.
func redirectFixture(t *testing.T, rules string) (*httptest.Server, *http.Client) {
	t.Helper()
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	priv, pub := testKeys(t)
	shipSite(t, store, "site", "v1", map[string]string{
		"index.html":       "home",
		"old.html":         "old page",
		"forced.html":      "forced page",
		"style.css":        "body{}",
		"about/index.html": "about",
		"app/index.html":   "the app",
		"docs/page.html":   "a doc",
		"404.html":         "<!doctype html><p>custom not found",
		"_redirects":       rules,
	})
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}
	h := newStaticHandler(rt, store, pub, filepath.Join(t.TempDir(), "cache"))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return srv, client
}

type redirectResult struct {
	code     int
	location string
	body     string
	resp     *http.Response
}

func fetch(t *testing.T, c *http.Client, method, base, host, path string) redirectResult {
	t.Helper()
	req, err := http.NewRequest(method, base+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = host
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return redirectResult{resp.StatusCode, resp.Header.Get("Location"), string(b), resp}
}

const siteRules = `
/old.html          /new.html             301
/forced.html       /elsewhere            302!
/blog/*            /posts/:splat         301
/docs/:slug        /guide/:slug?from=:slug  302
/app/*             /app/index.html       200
https://www.example.com/*  https://site.example.com/:splat  301!
/loop/             /loop                 301
/ext               https://example.org/x?y=1  307
/empty/*           /:splat/tail          301
/frag              /target#section       302
/slash/*           /slash/:splat/        301!
/caf%C3%A9         /cafe                 301
/files/:n          /docs/:n.html         200
/missing-rewrite   /no/such/file         200
/*                 /404.html             404
`

func TestStaticRedirects(t *testing.T) {
	srv, c := redirectFixture(t, siteRules)
	const host = "site.example.com"
	for _, tc := range []struct {
		host, path string
		code       int
		location   string // checked when code is a redirect
		body       string // checked when code is not
	}{
		// A file at the path shadows a rule; "!" overrides that.
		{host, "/old.html", 200, "", "old page"},
		{host, "/forced.html", 302, "/elsewhere", ""},
		// Splats, placeholders, query strings.
		{host, "/blog/2024/hello", 301, "/posts/2024/hello", ""},
		{host, "/blog/2024/hello?x=1", 301, "/posts/2024/hello?x=1", ""},
		{host, "/blog/2024/", 301, "/posts/2024/", ""},
		{host, "/blog", 301, "/posts/", ""},
		{host, "/docs/a%20b", 302, "/guide/a%20b?from=a+b", ""},
		// Paths match decoded, as files are found: %2F separates segments.
		{host, "/docs/a%2Fb", 404, "", "<!doctype html><p>custom not found"},
		{host, "/ext?a=b", 307, "https://example.org/x?y=1", ""},
		{host, "/frag?q=1", 302, "/target?q=1#section", ""},
		// An existing file outside the rules is untouched.
		{host, "/docs/page.html", 200, "", "a doc"},
		// A directory with an index exists; a path under it is rewritten.
		{host, "/app/", 200, "", "the app"},
		{host, "/app/settings/profile", 200, "", "the app"},
		// A redirect to the URL requested is skipped, not looped.
		{host, "/loop/", 301, "/loop", ""},
		{host, "/loop", 404, "", "<!doctype html><p>custom not found"},
		// An empty capture never yields a protocol-relative Location.
		{host, "/empty/", 301, "/tail", ""},
		// A trailing-slash rule stops once the slash is there.
		{host, "/slash/x", 301, "/slash/x/", ""},
		{host, "/slash/x/", 404, "", "<!doctype html><p>custom not found"},
		// A percent-encoded source matches the decoded request.
		{host, "/caf%C3%A9", 301, "/cafe", ""},
		// A "#" in a capture is part of the file name, not its end.
		{host, "/files/page", 200, "", "a doc"},
		{host, "/files/page.html%23", 404, "", "<!doctype html><p>custom not found"},
		// The host rule matches its host only, and keeps the trailing slash.
		{"www.example.com", "/about/", 301, "https://site.example.com/about/", ""},
		{"WWW.Example.com.", "/style.css", 301, "https://site.example.com/style.css", ""},
		{host, "/about/", 200, "", "about"},
		// A rewrite to nothing is a 404 with the tree's own 404.html (no
		// rule is consulted twice); everything else hits /*.
		{host, "/missing-rewrite", 404, "", "<!doctype html><p>custom not found"},
		{host, "/nope", 404, "", "<!doctype html><p>custom not found"},
		// The rules file is never served.
		{host, "/_redirects", 404, "", "<!doctype html><p>custom not found"},
	} {
		got := fetch(t, c, "GET", srv.URL, tc.host, tc.path)
		if got.code != tc.code {
			t.Errorf("GET %s%s = %d (Location %q, body %q), want %d", tc.host, tc.path, got.code, got.location, got.body, tc.code)
			continue
		}
		if tc.code >= 300 && tc.code < 400 {
			if got.location != tc.location {
				t.Errorf("GET %s%s Location = %q, want %q", tc.host, tc.path, got.location, tc.location)
			}
		} else if got.body != tc.body {
			t.Errorf("GET %s%s body = %q, want %q", tc.host, tc.path, got.body, tc.body)
		}
		if v := got.resp.Header.Get("X-Carlos-Version"); v != "v1" {
			t.Errorf("GET %s%s X-Carlos-Version = %q, want v1", tc.host, tc.path, v)
		}
		if cc := got.resp.Header.Get("Cache-Control"); cc != "no-cache" && tc.code != 404 {
			t.Errorf("GET %s%s Cache-Control = %q, want no-cache", tc.host, tc.path, cc)
		}
	}

	// The not-found page is typed and carries no validator.
	got := fetch(t, c, "GET", srv.URL, host, "/nope")
	if ct := got.resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("404 page Content-Type = %q, want text/html", ct)
	}
	if et := got.resp.Header.Get("ETag"); et != "" {
		t.Errorf("404 page ETag = %q, want none", et)
	}
	if head := fetch(t, c, "HEAD", srv.URL, host, "/nope"); head.code != 404 || head.body != "" {
		t.Errorf("HEAD /nope = %d %q, want 404 with no body", head.code, head.body)
	}
}

func TestStaticSPAFallbackLeavesAssetsAlone(t *testing.T) {
	srv, c := redirectFixture(t, "/* /index.html 200\n")
	const host = "site.example.com"
	for path, want := range map[string]string{
		"/style.css":         "body{}",
		"/about/":            "about",
		"/some/client/route": "home",
		"/_redirects":        "home",
	} {
		if got := fetch(t, c, "GET", srv.URL, host, path); got.code != 200 || got.body != want {
			t.Errorf("GET %s = %d %q, want 200 %q", path, got.code, got.body, want)
		}
	}
	// A rewritten page revalidates like the file it serves.
	first := fetch(t, c, "GET", srv.URL, host, "/some/route")
	tag := first.resp.Header.Get("ETag")
	if tag == "" {
		t.Fatal("rewritten page has no ETag")
	}
	req, _ := http.NewRequest("GET", srv.URL+"/other/route", nil)
	req.Host = host
	req.Header.Set("If-None-Match", tag)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional GET of a rewritten page = %d, want 304", resp.StatusCode)
	}
}

func TestStaticWithoutRedirectsIsUnchanged(t *testing.T) {
	_, _, _, srv := staticFixture(t)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if got := fetch(t, c, "GET", srv.URL, "site.example.com", "/missing"); got.code != 404 || got.body != "404 page not found\n" {
		t.Fatalf("GET /missing = %d %q, want the plain 404", got.code, got.body)
	}
	if got := fetch(t, c, "GET", srv.URL, "site.example.com", "/docs/page.html/index.html"); got.code != 404 {
		t.Fatalf("GET under a file = %d, want 404", got.code)
	}
}

// A directory asked for without its trailing slash is sent to the slash
// form, as GitHub Pages and Netlify do: one URL per page (analytics counted
// /blog/post and /blog/post/ as two pages), and the page's relative links
// resolve against its own directory. The Location is relative, so it
// survives any prefix the request arrived under, and keeps the query.
func TestStaticDirectoryWithoutSlashRedirects(t *testing.T) {
	srv, c := redirectFixture(t, "")
	const host = "site.example.com"
	for _, tc := range []struct {
		path, location string
		code           int
		body           string
	}{
		{"/about", "./about/", 301, ""},
		{"/about?ref=feed", "./about/?ref=feed", 301, ""},
		{"/about/", "", 200, "about"},
		{"/docs", "", 404, ""},            // a directory with no index.html stays a 404
		{"/style.css", "", 200, "body{}"}, // a file is never redirected
		{"/", "", 200, "home"},
	} {
		got := fetch(t, c, "GET", srv.URL, host, tc.path)
		if got.code != tc.code || got.location != tc.location || (tc.body != "" && got.body != tc.body) {
			t.Errorf("GET %s = %d %q %q, want %d %q %q", tc.path, got.code, got.location, got.body, tc.code, tc.location, tc.body)
		}
	}
	if got := fetch(t, c, "HEAD", srv.URL, host, "/about"); got.code != 301 || got.location != "./about/" {
		t.Errorf("HEAD /about = %d %q, want 301 ./about/", got.code, got.location)
	}
	// The redirect resolves to the slash form, which serves the page.
	follow := &http.Client{}
	req, _ := http.NewRequest("GET", srv.URL+"/about", nil)
	req.Host = host
	resp, err := follow.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "about" || resp.Request.URL.Path != "/about/" {
		t.Errorf("following /about ended at %s = %d %q, want /about/ 200 \"about\"", resp.Request.URL.Path, resp.StatusCode, b)
	}
}

// A site whose _redirects send the slash form back to the bare path would
// loop with this redirect, whatever shape the rule takes: named outright, a
// splat, a placeholder, or for this host only. The slash redirect stands
// aside, and /about serves the page.
func TestStaticDirectorySlashRedirectYieldsToTheSitesRules(t *testing.T) {
	const host = "site.example.com"
	for _, rules := range []string{
		"/about/  /about  301!\n",
		"/about/*  /about  301!\n",
		"/:slug  /:slug  301!\n",
		"https://site.example.com/about/*  https://site.example.com/about  301!\n",
	} {
		srv, c := redirectFixture(t, rules)
		if got := fetch(t, c, "GET", srv.URL, host, "/about/"); got.code != 301 || !strings.HasSuffix(got.location, "/about") {
			t.Errorf("rules %q: GET /about/ = %d %q, want the site's 301 to /about", rules, got.code, got.location)
		}
		if got := fetch(t, c, "GET", srv.URL, host, "/about"); got.code != 200 || got.body != "about" {
			t.Errorf("rules %q: GET /about = %d %q %q, want 200 \"about\" (no slash redirect, no loop)", rules, got.code, got.location, got.body)
		}
		// Following redirects from either form ends on the page, never in a
		// loop. (A rule with a host redirects to that host, which the test
		// client cannot dial; the two answers above already show no loop.)
		if strings.HasPrefix(rules, "https://") {
			continue
		}
		for _, start := range []string{"/about", "/about/"} {
			req, _ := http.NewRequest("GET", srv.URL+start, nil)
			req.Host = host
			resp, err := (&http.Client{}).Do(req)
			if err != nil {
				t.Errorf("rules %q: following %s: %v", rules, start, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("rules %q: following %s ended %d", rules, start, resp.StatusCode)
			}
		}
	}
}

// A non-forced rule never fires on a folder that exists, so it does not stop
// the slash redirect: only rules that would redirect the slash form do.
func TestStaticDirectorySlashRedirectIgnoresRulesThatDoNotFire(t *testing.T) {
	srv, c := redirectFixture(t, "/about/*  /elsewhere  301\n")
	if got := fetch(t, c, "GET", srv.URL, "site.example.com", "/about"); got.code != 301 || got.location != "./about/" {
		t.Fatalf("GET /about = %d %q, want 301 ./about/", got.code, got.location)
	}
}
