package edge

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
)

func TestStaticMarkdownPreference(t *testing.T) {
	cases := []struct {
		accept string
		want   bool
	}{
		{"", false},
		{"*/*", false},
		{"text/*", false},
		{"text/markdown,text/html", false},
		{"text/markdown", true},
		{"text/markdown;q=0.8,text/html;q=0.2", true},
		{"text/markdown;q=0.2,text/html;q=0.8", false},
		{"text/markdown;q=0,text/*;q=1", false},
		{"text/html;q=0,text/*;q=0.5", true},
		{"text/markdown;q=0,text/html;q=0", false},
		{"text/markdown;q=NaN,text/html", false},
		{"text/markdown;q=1.001,text/html", false},
		{"text/markdown;charset=iso-8859-1,text/html", false},
		{"text/markdown;q=0.2,text/markdown;q=0.8,text/html;q=0.5", true},
		{`text/markdown;charset="UTF-8";q=0.8,text/html;q=0.5`, true},
		{"text/markdown;charset=utf-8;q=0,text/markdown;q=1,text/html;q=0.5", false},
		{"text/*;charset=utf-8;q=1,text/markdown;q=0,text/html;q=0.5", false},
		{"text/markdown;q=0.8;charset=iso-8859-1,text/html;q=0.5", true},
		{"text/markdown;charset=utf-8;q=0.8;charset=iso-8859-1,text/html;q=0.5", true},
		{"text/markdown;q=0.8;extension,text/html;q=0.5", true},
		{"text/markdown;charset=utf-8;charset=utf-8;q=0.2,text/markdown;charset=utf-8;q=0.8,text/html;q=0.5", true},
		{"text/markdown;unknown=value,text/html;q=0", false},
		{"text/markdown;charset*=utf-8''utf-8,text/html;q=0", false},
		{"application/json,text/html;q=0", false},
		{"text/html;q=0,*/*;q=0.5", true},
		{`text/markdown;note="a,text/html";q=1,text/html;q=0`, false},
		{`text/markdown;q=1;note="a,\";b",text/html;q=0`, true},
		{"text/markdown;q=0.001,text/html;q=0", true},
		{"text/markdown;q=1.,text/html;q=0.", true},
	}
	for _, bad := range []string{"NaN", "Inf", "-1", "2", "1.001", "0.0001", ".5", "+0.5", "1e0", "", `"1"`} {
		cases = append(cases, struct {
			accept string
			want   bool
		}{"text/markdown;q=" + bad + ",text/html;q=0", false})
	}
	for i, tc := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			// These quoted-comma cases stay whole; the remaining cases also
			// exercise separate field lines and reversed range order.
			variants := [][]string{{tc.accept}, {strings.ToUpper(tc.accept)}}
			if !strings.Contains(tc.accept, `"`) {
				parts := strings.Split(tc.accept, ",")
				variants = append(variants, parts)
				reversed := append([]string(nil), parts...)
				for l, r := 0, len(reversed)-1; l < r; l, r = l+1, r-1 {
					reversed[l], reversed[r] = reversed[r], reversed[l]
				}
				variants = append(variants, reversed, []string{strings.Join(reversed, ",")})
			}
			for _, fields := range variants {
				h := make(http.Header)
				for _, field := range fields {
					if field != "" {
						h.Add("Accept", field)
					}
				}
				if got := prefersMarkdown(h); got != tc.want {
					t.Errorf("Accept %q = %v, want %v", fields, got, tc.want)
				}
			}
		})
	}
}

func markdownDeliveryVary(t *testing.T, w *httptest.ResponseRecorder, want bool) {
	t.Helper()
	found := false
	for _, name := range strings.Split(joinHeader(w.Header(), "Vary"), ",") {
		found = found || strings.EqualFold(strings.TrimSpace(name), "Accept")
	}
	if found != want {
		t.Errorf("Vary = %q, want Accept=%v", w.Header().Values("Vary"), want)
	}
}

func markdownEdge(t *testing.T) (*Edge, func(*testing.T, string, map[string]string)) {
	t.Helper()
	t.Setenv("CARLOS_EDGE_GZIP", "1")
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	priv, pub := testKeys(t)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "example.com", Kind: "static", App: "shop", Channel: "canary/x", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	e.EnableStatic(store, pub, filepath.Join(t.TempDir(), "cache"))
	e.SetStaticRecheck(0)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	return e, func(t *testing.T, version string, files map[string]string) {
		t.Helper()
		if files != nil {
			shipSite(t, store, "shop", version, files)
		}
		if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "shop", "canary/x", version); err != nil {
			t.Fatal(err)
		}
	}
}

func markdownEdgeRequest(e *Edge, method, path, accept, encoding string, extra http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://example.com"+path, nil)
	r.Header.Set("Accept", accept)
	r.Header.Set("Accept-Encoding", encoding)
	for name, values := range extra {
		r.Header[name] = values
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w
}

func markdownDecoded(t *testing.T, w *httptest.ResponseRecorder, compressed bool) string {
	t.Helper()
	if !compressed {
		if got := w.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want identity", got)
		}
		return w.Body.String()
	}
	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", w.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(joinHeader(w.Header(), "Vary"), "Accept-Encoding") {
		t.Errorf("compressed Vary = %q, want Accept-Encoding", w.Header().Values("Vary"))
	}
	gz, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	body, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func markdownCacheSize(t *testing.T, e *Edge, want int) {
	t.Helper()
	e.cache.mu.Lock()
	defer e.cache.mu.Unlock()
	if got := len(e.cache.entries); got != want {
		t.Fatalf("shared cache entries = %d, want %d", got, want)
	}
}

func TestStaticMarkdownDelivery(t *testing.T) {
	e, promote := markdownEdge(t)
	bodies := map[string]string{
		"text/html":     strings.Repeat("<p>shop HTML</p>\n", 100),
		"text/markdown": strings.Repeat("# shop Markdown\n", 120),
	}
	promote(t, "v1", map[string]string{
		"shop/index.html": bodies["text/html"], "shop/index.md": bodies["text/markdown"],
		"page.html": bodies["text/html"], "page.md": bodies["text/markdown"],
		"_headers": "/*\n  Cache-Control: public, max-age=300\n",
	})
	for _, path := range []string{"/shop/", "/page.html"} {
		t.Run(path, func(t *testing.T) {
			tags := make(map[string]string)
			for _, accept := range []string{"text/html", "text/markdown"} {
				w := markdownEdgeRequest(e, "GET", path, accept, "identity", nil)
				if w.Code != 200 || markdownDecoded(t, w, false) != bodies[accept] || w.Header().Get("Content-Type") != accept+"; charset=utf-8" {
					t.Fatalf("baseline %s = %d %v", accept, w.Code, w.Header())
				}
				tags[accept] = w.Header().Get("ETag")
				markdownCacheSize(t, e, 0)
			}
			if tags["text/html"] == "" || tags["text/markdown"] == "" || tags["text/html"] == tags["text/markdown"] {
				t.Fatalf("representation tags = %v, want distinct nonempty tags", tags)
			}
			for i, delivery := range []struct{ accept, encoding string }{
				{"text/html", "identity"}, {"text/markdown", "gzip"},
				{"text/html", "gzip"}, {"text/markdown", "identity"},
				{"text/html", "identity"}, {"text/markdown", "gzip"},
			} {
				t.Run(fmt.Sprint(i), func(t *testing.T) {
					accept, encoding := delivery.accept, delivery.encoding
					other := "text/html"
					if accept == other {
						other = "text/markdown"
					}
					for _, request := range []struct {
						name, method string
						headers      http.Header
						status       int
						body         string
					}{
						{"full", "GET", nil, 200, bodies[accept]},
						{"head", "HEAD", nil, 200, ""},
						{"matching tag", "GET", http.Header{"If-None-Match": {tags[accept]}}, 304, ""},
						{"matching head", "HEAD", http.Header{"If-None-Match": {tags[accept]}}, 304, ""},
						{"other tag", "GET", http.Header{"If-None-Match": {tags[other]}}, 200, bodies[accept]},
						{"range", "GET", http.Header{"Range": {"bytes=0-15"}}, 206, bodies[accept][:16]},
					} {
						t.Run(request.name, func(t *testing.T) {
							w := markdownEdgeRequest(e, request.method, path, accept, encoding, request.headers)
							if w.Code != request.status {
								t.Fatalf("status = %d, want %d: %v", w.Code, request.status, w.Header())
							}
							compressed := encoding == "gzip" && request.method == "GET" && request.status == 200
							if got := markdownDecoded(t, w, compressed); got != request.body {
								t.Errorf("decoded body = %q, want %q", got, request.body)
							}
							if request.status != 304 && w.Header().Get("Content-Type") != accept+"; charset=utf-8" {
								t.Errorf("Content-Type = %q, want %s", w.Header().Get("Content-Type"), accept)
							}
							if w.Header().Get("ETag") != tags[accept] || w.Header().Get("X-Carlos-Version") != "v1" {
								t.Errorf("validator/version = %v, want %s / v1", w.Header(), tags[accept])
							}
							if w.Header().Get("Cache-Control") != "public, max-age=300" {
								t.Errorf("Cache-Control = %q", w.Header().Get("Cache-Control"))
							}
							if request.status == 206 && w.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-15/%d", len(bodies[accept])) {
								t.Errorf("Content-Range = %q", w.Header().Get("Content-Range"))
							}
							markdownDeliveryVary(t, w, true)
							markdownCacheSize(t, e, 0)
						})
					}
				})
			}
			for _, accept := range []string{"text/html", "text/markdown"} {
				other := "text/html"
				if accept == other {
					other = "text/markdown"
				}
				for _, encoding := range []string{"identity", "gzip"} {
					key := CacheKey{Host: "example.com", Method: "GET", Path: path}
					seed := &CachedResponse{
						StatusCode: 200, Body: []byte(bodies[other]), StoredAt: time.Now(), TTL: time.Minute,
						Header: http.Header{"Content-Type": {other + "; charset=utf-8"}, "Etag": {tags[other]}, "X-Carlos-Version": {"v0"}},
					}
					e.cache.Put(key, "", seed)
					r := httptest.NewRequest("GET", "http://example.com"+path, nil)
					r.Header.Set("Accept", accept)
					r.Header.Set("Accept-Encoding", encoding)
					if got, hit := e.cache.GetFor(key, r); !hit || string(got.Body) != bodies[other] {
						t.Fatal("wrong representation was not available as a shared cache hit")
					}
					w := markdownEdgeRequest(e, "GET", path, accept, encoding, nil)
					if w.Code != 200 || markdownDecoded(t, w, encoding == "gzip") != bodies[accept] || w.Header().Get("Content-Type") != accept+"; charset=utf-8" || w.Header().Get("ETag") != tags[accept] || w.Header().Get("X-Carlos-Version") != "v1" {
						t.Fatalf("seeded cache %s/%s = %d %v", accept, encoding, w.Code, w.Header())
					}
					markdownDeliveryVary(t, w, true)
					markdownCacheSize(t, e, 1)
					if got, hit := e.cache.GetFor(key, r); !hit || string(got.Body) != bodies[other] {
						t.Fatal("static response replaced the seeded shared cache entry")
					}
					e.cache.PurgeHost("example.com")
				}
			}
		})
	}
}

func TestStaticMarkdownRelease(t *testing.T) {
	e, promote := markdownEdge(t)
	html := strings.Repeat("<p>shop HTML</p>\n", 100)
	versions := []struct{ version, markdown string }{
		{"v1", ""}, {"v2", strings.Repeat("# shop Markdown v2\n", 100)},
		{"v3", strings.Repeat("# shop Markdown v3\n", 100)}, {"v4", ""},
	}
	tags := make(map[string]string)
	previousTag := ""
	for _, index := range []int{0, 1, 2, 3, 2, 1, 0} {
		v := versions[index]
		t.Run(v.version, func(t *testing.T) {
			var files map[string]string
			if tags[v.version] == "" {
				files = map[string]string{"shop/index.html": html, "_headers": "/*\n  Cache-Control: public, max-age=300\n"}
				if v.markdown != "" {
					files["shop/index.md"] = v.markdown
				}
			}
			promote(t, v.version, files)
			wantBody, wantType := html, "text/html; charset=utf-8"
			if v.markdown != "" {
				wantBody, wantType = v.markdown, "text/markdown; charset=utf-8"
			}
			w := markdownEdgeRequest(e, "GET", "/shop/", "text/markdown", "identity", http.Header{"If-None-Match": {previousTag}})
			if w.Code != 200 || markdownDecoded(t, w, false) != wantBody || w.Header().Get("Content-Type") != wantType || w.Header().Get("X-Carlos-Version") != v.version {
				t.Fatalf("release %s = %d %v", v.version, w.Code, w.Header())
			}
			markdownDeliveryVary(t, w, v.markdown != "")
			markdownCacheSize(t, e, 0)
			tag := w.Header().Get("ETag")
			if tag == "" || tag == previousTag {
				t.Fatalf("tag = %q, previous %q; want a new validator", tag, previousTag)
			}
			if old := tags[v.version]; old != "" && tag != old {
				t.Errorf("rollback tag = %q, want original %q", tag, old)
			}
			if v.markdown == "" && tags["v1"] != "" && tag != tags["v1"] {
				t.Errorf("unchanged HTML tag = %q, want %q", tag, tags["v1"])
			}
			tags[v.version], previousTag = tag, tag
			for _, accept := range []string{"text/html", "text/markdown"} {
				body, ctype, etag := wantBody, wantType, tag
				if accept == "text/html" {
					body, ctype, etag = html, "text/html; charset=utf-8", tags["v1"]
				}
				for _, encoding := range []string{"identity", "gzip"} {
					w := markdownEdgeRequest(e, "GET", "/shop/", accept, encoding, nil)
					if w.Code != 200 || markdownDecoded(t, w, encoding == "gzip") != body || w.Header().Get("Content-Type") != ctype || w.Header().Get("ETag") != etag || w.Header().Get("X-Carlos-Version") != v.version {
						t.Errorf("%s/%s/%s = %d %v", v.version, accept, encoding, w.Code, w.Header())
					}
					if w.Header().Get("Cache-Control") != "public, max-age=300" {
						t.Errorf("Cache-Control = %q", w.Header().Get("Cache-Control"))
					}
					markdownDeliveryVary(t, w, v.markdown != "")
					markdownCacheSize(t, e, 0)
				}
			}
		})
	}
}

func markdownTree(t *testing.T, files map[string]string) servedTree {
	t.Helper()
	tree := servedTree{dir: t.TempDir()}
	for name, body := range files {
		fp := filepath.Join(tree.dir, name)
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	tree.redirects, err = parseRedirects([]byte(files[redirectsFile]))
	if err != nil {
		t.Fatal(err)
	}
	tree.headers, err = parseHeaders([]byte(files[headersFile]))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func markdownRequest(tree servedTree, method, target string, headers http.Header, guard bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://example.com"+target, nil)
	r.Header = headers.Clone()
	if guard {
		out := &outcome{guard: &guardState{mode: guardBlock, mint: func(reqrec.Tier, string) string { return "test" }}}
		r = r.WithContext(context.WithValue(r.Context(), answeredKey{}, out))
	}
	w := httptest.NewRecorder()
	var dest http.ResponseWriter = w
	if gw := newGzipWriter(w, r); gw != nil {
		dest = gw
		defer gw.finish()
	}
	dest.Header().Set("Cache-Control", "no-cache")
	dest.Header().Add("Vary", "Origin")
	(&staticSite{app: "shop"}).serveTree(tree, dest, r)
	return w
}

func markdownVary(t *testing.T, w *httptest.ResponseRecorder, want bool) {
	t.Helper()
	values := strings.Split(strings.Join(w.Header().Values("Vary"), ","), ",")
	found, origin := false, false
	for _, v := range values {
		found = found || strings.EqualFold(strings.TrimSpace(v), "Accept")
		origin = origin || strings.EqualFold(strings.TrimSpace(v), "Origin")
	}
	if found != want || !origin {
		t.Errorf("Vary = %q, want Accept=%v and preserved Origin", values, want)
	}
}

func TestStaticMarkdownResolution(t *testing.T) {
	tree := markdownTree(t, map[string]string{
		"shop/index.html": "<p>shop</p>", "shop/index.md": "# shop",
		"page.html": "<p>page</p>", "page.md": "# page",
		"only.html": "HTML only", "directory.html": "HTML directory", "directory.md/child": "child",
		"link.html": "HTML link", "orphan/index.md": "orphan",
		".git/index.html": "secret HTML", ".git/index.md": "secret Markdown",
		redirectsFile: "/rewrite /page.html 200\n/missing /page.html 404\n/blocked /.git/index.html 200\n/blocked-dir /.git 200\n",
		headersFile:   "/rewrite\n  Cache-Control: public, max-age=60\n/page.html\n  Cache-Control: public, max-age=120\n",
	})
	if err := os.Symlink(filepath.Join(tree.dir, "page.md"), filepath.Join(tree.dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, html, markdown string
		twin                 bool
	}{
		{"/shop/", "<p>shop</p>", "# shop", true},
		{"/page.html", "<p>page</p>", "# page", true},
		{"/only.html", "HTML only", "HTML only", false},
		{"/directory.html", "HTML directory", "HTML directory", false},
		{"/link.html", "HTML link", "HTML link", false},
		{"/page.md", "# page", "# page", false},
		{"/rewrite?x=1", "<p>page</p>", "# page", true},
	} {
		for _, accept := range []string{"", "text/html", "text/markdown"} {
			t.Run(tc.path+accept, func(t *testing.T) {
				w := markdownRequest(tree, "GET", tc.path, http.Header{"Accept": {accept}}, false)
				want := tc.html
				if accept == "text/markdown" {
					want = tc.markdown
				}
				if w.Code != 200 || w.Body.String() != want {
					t.Fatalf("response = %d %q, want 200 %q", w.Code, w.Body.String(), want)
				}
				if tc.twin && accept == "text/markdown" && w.Header().Get("Content-Type") != "text/markdown; charset=utf-8" {
					t.Errorf("Content-Type = %q", w.Header().Get("Content-Type"))
				}
				markdownVary(t, w, tc.twin)
				wantCache := "no-cache"
				if strings.HasPrefix(tc.path, "/rewrite") {
					wantCache = "public, max-age=60"
				} else if tc.path == "/page.html" {
					wantCache = "public, max-age=120"
				}
				if got := w.Header().Get("Cache-Control"); got != wantCache {
					t.Errorf("Cache-Control = %q, want %q", got, wantCache)
				}
			})
		}
	}
	for _, tc := range []struct{ path, location string }{{"/shop?x=1", "./shop/?x=1"}, {"/shop/index.html?x=1", "./?x=1"}} {
		w := markdownRequest(tree, "GET", tc.path, http.Header{"Accept": {"text/markdown"}}, false)
		if w.Code != 301 || w.Header().Get("Location") != tc.location {
			t.Errorf("%s = %d %q, want 301 %q", tc.path, w.Code, w.Header().Get("Location"), tc.location)
		}
	}
	for _, target := range []string{"/orphan/", "/orphan", "/orphan/index.html"} {
		w := markdownRequest(tree, "GET", target, http.Header{"Accept": {"text/markdown"}}, false)
		if w.Code != 404 || strings.Contains(w.Body.String(), "orphan") {
			t.Errorf("%s = %d %q, want missing HTML", target, w.Code, w.Body.String())
		}
	}
	for _, target := range []string{"/blocked", "/blocked-dir"} {
		w := markdownRequest(tree, "GET", target, http.Header{"Accept": {"text/markdown"}}, true)
		if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("hard-tier rewrite %s = %d %q", target, w.Code, w.Body.String())
		}
	}
	w := markdownRequest(tree, "GET", "/missing", http.Header{"Accept": {"text/markdown"}}, false)
	if w.Code != 404 || w.Body.String() != "# page" || w.Header().Get("Content-Type") != "text/markdown; charset=utf-8" || w.Header().Get("ETag") != "" {
		t.Errorf("404 rewrite = %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	markdownVary(t, w, true)
	only := markdownTree(t, map[string]string{"index.html": "HTML only"})
	w = markdownRequest(only, "GET", "/", http.Header{"Accept": {"text/markdown"}}, false)
	if w.Code != 200 || w.Body.String() != "HTML only" || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("HTML-only tree = %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	markdownVary(t, w, false)
	t.Run("selected file disappears", func(t *testing.T) {
		fp := filepath.Join(tree.dir, "page.html")
		fi, err := os.Stat(fp)
		if err != nil {
			t.Fatal(err)
		}
		rep := selectStaticRepresentation(fp, fi, http.Header{"Accept": {"text/markdown"}})
		if rep.path != filepath.Join(tree.dir, "page.md") {
			t.Fatalf("selected %q, want Markdown sibling", rep.path)
		}
		if err := os.Remove(rep.path); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		(&staticSite{app: "shop"}).serveFile(rep.path, "/page.html", rep.info, rep.contentType, 200, nil, w, httptest.NewRequest("GET", "http://example.com/page.html", nil))
		if w.Code != 404 || strings.Contains(w.Body.String(), "<p>page</p>") {
			t.Errorf("removed twin = %d %q, want refusal", w.Code, w.Body.String())
		}
	})
}

func TestStaticMarkdownValidators(t *testing.T) {
	body := strings.Repeat("same bytes for both representations\n", 100)
	tree := markdownTree(t, map[string]string{"page.html": body, "page.md": body})
	tags := make(map[string]string)
	for _, accept := range []string{"text/html", "text/markdown"} {
		w := markdownRequest(tree, "GET", "/page.html", http.Header{"Accept": {accept}}, false)
		if w.Code != 200 || w.Body.String() != body || w.Header().Get("ETag") == "" {
			t.Fatalf("%s = %d %v", accept, w.Code, w.Header())
		}
		tags[accept] = w.Header().Get("ETag")
	}
	if tags["text/html"] == tags["text/markdown"] {
		t.Error("identical bytes with different types share an ETag")
	}
	for _, accept := range []string{"text/html", "text/markdown"} {
		for tagType, tag := range tags {
			w := markdownRequest(tree, "GET", "/page.html", http.Header{"Accept": {accept}, "If-None-Match": {tag}}, false)
			want := 200
			if tagType == accept {
				want = 304
			}
			if w.Code != want || (want == 200 && w.Body.String() != body) || (want == 304 && w.Body.Len() != 0) {
				t.Errorf("%s with %s tag = %d, want %d", accept, tagType, w.Code, want)
			}
			markdownVary(t, w, true)
		}
		for _, method := range []string{"GET", "HEAD"} {
			w := markdownRequest(tree, method, "/page.html", http.Header{"Accept": {accept}, "Range": {"bytes=0-3"}}, false)
			if w.Code != 206 || (method == "GET" && w.Body.String() != body[:4]) || (method == "HEAD" && w.Body.Len() != 0) {
				t.Errorf("%s range %s = %d %q", accept, method, w.Code, w.Body.String())
			}
			if w.Header().Get("Content-Type") != accept+"; charset=utf-8" {
				t.Errorf("range Content-Type = %q", w.Header().Get("Content-Type"))
			}
			markdownVary(t, w, true)
		}
		w := markdownRequest(tree, "GET", "/page.html", http.Header{"Accept": {accept}, "Accept-Encoding": {"gzip"}}, false)
		if w.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(joinHeader(w.Header(), "Vary"), "Accept-Encoding") {
			t.Fatalf("gzip headers = %v", w.Header())
		}
		markdownVary(t, w, true)
		gz, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := io.ReadAll(gz)
		gz.Close()
		if err != nil || string(decoded) != body {
			t.Fatalf("gzip body = %q, %v", decoded, err)
		}
	}
	t.Run("forced type has its own memo and flight", func(t *testing.T) {
		c := newTagCache()
		fp, f, fi := openTagged(t, t.TempDir(), "page.html", body)
		plain, _, err := c.tag(context.Background(), fp, f, fi, "")
		if err != nil {
			t.Fatal(err)
		}
		forced, ctype, err := c.tag(context.Background(), fp, f, fi, "text/markdown; charset=utf-8")
		if err != nil || plain == forced || ctype != "text/markdown; charset=utf-8" || c.hashed.Load() != 2 {
			t.Fatalf("forced tag = %q %q %v, ordinary %q, hashes %d", forced, ctype, err, plain, c.hashed.Load())
		}
		c = newTagCache()
		c.wait = time.Millisecond
		c.flights[staticTagKey{path: fp}] = make(chan struct{})
		if _, _, err := c.tag(context.Background(), fp, f, fi, "text/markdown; charset=utf-8"); err != nil {
			t.Fatalf("forced type waited on ordinary flight: %v", err)
		}
	})
	t.Run("tag budget", func(t *testing.T) {
		previous := staticTags
		staticTags = newTagCache()
		t.Cleanup(func() { staticTags = previous })
		staticTags.wait = time.Millisecond
		for i := 0; i < tagHashers; i++ {
			staticTags.sem <- struct{}{}
		}
		large := strings.Repeat("x", tagInline+1)
		tree := markdownTree(t, map[string]string{"page.html": "HTML", "page.md": large})
		w := markdownRequest(tree, "GET", "/page.html", http.Header{"Accept": {"text/markdown"}, "If-None-Match": {tags["text/html"]}}, false)
		if w.Code != 200 || w.Body.String() != large || w.Header().Get("ETag") != "" || w.Header().Get("Content-Type") != "text/markdown; charset=utf-8" {
			t.Errorf("busy tag = %d, body length %d, headers %v", w.Code, w.Body.Len(), w.Header())
		}
		markdownVary(t, w, true)
	})
}
