package edge

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDemoBannerInsertion(t *testing.T) {
	for _, tt := range []struct{ name, input, before string }{
		{"body", "<body>shop</body>", "<body>"},
		{"head", "<!DOCTYPE html><html><head><title>shop</title></head><body class='shop'>x</body>", "<!DOCTYPE html><html><head><title>shop</title></head><body class='shop'>"},
		{"mixed", "<BoDy\n CLASS=x>shop", "<BoDy\n CLASS=x>"},
		{"lookalikes", "<!-- <body> --><script>const x='<body>';</script><body>shop", "<!-- <body> --><script>const x='<body>';</script><body>"},
		{"rawtext", "<style>body:before{content:'<body>'}</style><body>x", "<style>body:before{content:'<body>'}</style><body>"},
		{"self-closing-body", "<body/>shop", "<body/>"},
		{"bom-doctype", "\xef\xbb\xbf<!doctype html><p>shop", "\xef\xbb\xbf<!doctype html>"},
		{"comment-doctype", "<!-- shop --><!doctype html><p>shop", "<!-- shop --><!doctype html>"},
		{"empty", "", ""}, {"fragment", "<p>shop", ""}, {"malformed", "<body broken='", ""},
		{"doctype", " \n<!doctype html><p>shop", " \n<!doctype html>"},
		{"long", "<!doctype html><!--" + strings.Repeat("x", 70<<10) + "--><body>shop", "<!doctype html>"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := injectDemoBanner(&out, strings.NewReader(tt.input), "shop.example.com", "https://console.example.com", "", 0); err != nil {
				t.Fatal(err)
			}
			markup, err := demoBannerMarkup("shop.example.com", "https://console.example.com", "", 0)
			if err != nil {
				t.Fatal(err)
			}
			want := tt.before + markup + strings.TrimPrefix(tt.input, tt.before)
			if out.String() != want {
				t.Fatalf("insertion differs at prefix: %.250s", out.String())
			}
			if strings.Count(out.String(), `id="carlos-demo-warning"`) != 1 || strings.Count(out.String(), `href="/.carlos/demo/banner.css"`) != 1 {
				t.Fatal("warning/style count")
			}
		})
	}
	t.Run("stream", func(t *testing.T) {
		src := &demoRepeatingReader{left: 8 << 20}
		dst := &demoStreamWitness{source: src}
		if err := injectDemoBanner(dst, io.MultiReader(strings.NewReader("<body>"), src), "shop.example.com", "https://console.example.com", "", 0); err != nil {
			t.Fatal(err)
		}
		if !dst.beforeEOF || src.left != 0 || dst.n < 8<<20 {
			t.Fatalf("not streamed: %+v", dst)
		}
	})
	t.Run("reader-error", func(t *testing.T) {
		if err := injectDemoBanner(io.Discard, demoBrokenReader{}, "shop.example.com", "https://console.example.com", "", 0); err == nil {
			t.Fatal("read error lost")
		}
	})
	t.Run("writer-error", func(t *testing.T) {
		if err := injectDemoBanner(demoBrokenWriter{}, strings.NewReader("<body>x"), "shop.example.com", "https://console.example.com", "", 0); err == nil {
			t.Fatal("write error lost")
		}
	})
}

type demoRepeatingReader struct{ left int }

func (r *demoRepeatingReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.left)
	for i := range n {
		p[i] = 'x'
	}
	r.left -= n
	return n, nil
}

type demoStreamWitness struct {
	source    *demoRepeatingReader
	n         int
	beforeEOF bool
}

func (w *demoStreamWitness) Write(p []byte) (int, error) {
	w.beforeEOF = w.beforeEOF || w.source.left > 0
	w.n += len(p)
	return len(p), nil
}

type demoBrokenReader struct{}

func (demoBrokenReader) Read([]byte) (int, error) { return 0, errors.New("read witness") }

type demoBrokenWriter struct{}

func (demoBrokenWriter) Write([]byte) (int, error) { return 0, errors.New("write witness") }

type demoBannerRoundTrip func(*http.Request) (*http.Response, error)

func (f demoBannerRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDemoBannerRepresentations(t *testing.T) {
	for _, tt := range []struct {
		name, method, ct, encoding string
		status                     int
		retry, refuse, bodyless    bool
	}{
		{name: "html", ct: "text/html", status: 200}, {name: "gzip", ct: "text/html; charset=UTF-8", encoding: "gzip", status: 200},
		{name: "error", ct: "text/html", status: 500}, {name: "empty", ct: "text/html", status: 200},
		{name: "partial", ct: "text/html", status: 206, retry: true}, {name: "conditional", ct: "text/html", status: 304, retry: true},
		{name: "conditional-without-type", status: 304, retry: true},
		{name: "partial-without-type", status: 206, retry: true},
		{name: "still-partial", ct: "text/html", status: 206, retry: true, refuse: true},
		{name: "post-partial", method: "POST", ct: "text/html", status: 206, refuse: true},
		{name: "unsupported", ct: "text/html", encoding: "br", status: 200, refuse: true},
		{name: "charset", ct: "text/html; charset=iso-8859-1", status: 200, refuse: true},
		{name: "xhtml", ct: "application/xhtml+xml", status: 200, refuse: true},
		{name: "svg", ct: "image/svg+xml", status: 200, refuse: true},
		{name: "xml", ct: "application/xml", status: 200, refuse: true},
		{name: "text-xml", ct: "text/xml", status: 200, refuse: true},
		{name: "custom-xml", ct: "application/shop+xml", status: 200, refuse: true},
		{name: "text-custom-xml", ct: "text/shop+xml", status: 200, refuse: true},
		{name: "xsl", ct: "text/xsl", status: 200, refuse: true},
		{name: "mixed-replace", ct: "multipart/x-mixed-replace; boundary=shop", status: 200, refuse: true},
		{name: "pdf", ct: "application/pdf", status: 200, refuse: true},
		{name: "unknown", ct: "application/shop", status: 200, refuse: true},
		{name: "css", ct: "text/css", status: 200},
		{name: "js", ct: "application/javascript", status: 200},
		{name: "font", ct: "font/woff2", status: 200},
		{name: "media", ct: "video/mp4", status: 200},
		{name: "binary", ct: "application/octet-stream", status: 200},
		{name: "head", method: "HEAD", ct: "text/html", status: 200, bodyless: true},
		{name: "204", ct: "text/html", status: 204, bodyless: true},
		{name: "304-image", ct: "image/png", status: 304, bodyless: true},
		{name: "range-image", ct: "image/png", status: 206},
		{name: "range-multipart", ct: "multipart/byteranges; boundary=shop", status: 206}, {name: "json", ct: "application/json", status: 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			method := tt.method
			if method == "" {
				method = "GET"
			}
			req := httptest.NewRequest(method, "https://shop.example.com/deep", nil)
			req.Header.Set("Range", "bytes=0-20")
			req.Header.Set("If-None-Match", `"old"`)
			req.Header.Set("Accept-Encoding", "br")
			calls := 0
			tr := demoBannerTransport{host: "shop.example.com", reportOrigin: "https://console.example.com", base: demoBannerRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Header.Get("Accept-Encoding") != "identity" {
					t.Error("unsupported upstream negotiation")
				}
				status := tt.status
				if calls == 2 {
					if r.Header.Get("Range") != "" || r.Header.Get("If-None-Match") != "" {
						t.Error("retry retains conditions")
					}
					if tt.name != "still-partial" {
						status = 200
					}
				}
				body := "<body>shop</body>"
				if tt.name == "empty" || tt.bodyless || status == 304 {
					body = ""
				}
				if tt.encoding == "gzip" {
					var b bytes.Buffer
					g := gzip.NewWriter(&b)
					_, _ = io.WriteString(g, body)
					_ = g.Close()
					body = b.String()
				}
				h := http.Header{"Content-Type": {tt.ct}, "Content-Encoding": {tt.encoding}, "Etag": {`"old"`}, "Content-Length": {"17"}, "Digest": {"old"}, "Content-Digest": {"old"}, "Repr-Digest": {"old"}, "Last-Modified": {"old"}, "Accept-Ranges": {"bytes"}, "X-Carlos-Version": {"v1"}}
				if status == 206 {
					h.Set("Content-Range", "bytes 0-16/100")
				}
				return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r, ContentLength: int64(len(body))}, nil
			})}
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1+btoi(tt.retry) {
				t.Fatalf("calls %d", calls)
			}
			if tt.refuse {
				if resp.StatusCode != 502 || resp.Header.Get("X-Carlos-Version") != "" {
					t.Fatalf("unsafe response: %+v", resp)
				}
				return
			}
			if tt.bodyless {
				if len(b) != 0 {
					t.Fatal("body on bodyless response")
				}
				return
			}
			transformed := strings.HasPrefix(tt.ct, "text/html") || tt.retry
			if transformed {
				if strings.Count(string(b), `id="carlos-demo-warning"`) != 1 {
					t.Fatalf("no warning: %s", b)
				}
				for _, key := range []string{"Content-Encoding", "Content-Length", "ETag", "Last-Modified", "Digest", "Content-Digest", "Repr-Digest", "Accept-Ranges", "Content-Range"} {
					if resp.Header.Get(key) != "" {
						t.Errorf("stale %s", key)
					}
				}
				if resp.ContentLength != -1 {
					t.Fatal("stale structured length")
				}
			} else if string(b) != "<body>shop</body>" || resp.StatusCode != tt.status || resp.Header.Get("ETag") == "" {
				t.Fatal("non-HTML changed")
			}
			if resp.Header.Get("X-Carlos-Version") != "v1" {
				t.Fatal("app version changed")
			}
			if req.Header.Get("Accept-Encoding") != "br" || req.Header.Get("Range") == "" {
				t.Fatal("caller request mutated")
			}
		})
	}
	t.Run("platform", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "https://shop.example.com/", nil)
		serveDemoHTML(w, r, 503, "DEMO-UNAVAILABLE", "shop.example.com", "https://console.example.com", "")
		if w.Code != 503 || strings.Count(w.Body.String(), `id="carlos-demo-warning"`) != 1 || w.Header().Get("Content-Security-Policy") != demoCSP() {
			t.Fatalf("platform response: %+v", w)
		}
	})
}
func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestDemoBannerAssets(t *testing.T) {
	e := new(Edge)
	for _, p := range []string{"/.carlos/demo/banner.css", "/.carlos/demo/unknown", "/.carlos/demo/", "/.carlos/demo"} {
		w := httptest.NewRecorder()
		w.Header().Set("X-Carlos-Version", "app-version")
		if !e.serveDemoAsset(w, httptest.NewRequest("GET", "https://shop.example.com"+p, nil)) {
			t.Fatalf("not reserved: %s", p)
		}
		if w.Header().Get("X-Carlos-Version") != "" || w.Header().Get("Content-Security-Policy") != demoCSP() {
			t.Fatal("asset version/policy")
		}
		if p == "/.carlos/demo/banner.css" && (w.Code != 200 || w.Header().Get("Content-Type") != "text/css; charset=utf-8" || !strings.Contains(w.Body.String(), "position: sticky")) {
			t.Fatal("stylesheet")
		}
	}
	if e.serveDemoAsset(httptest.NewRecorder(), httptest.NewRequest("GET", "https://shop.example.com/shop", nil)) {
		t.Fatal("ordinary path reserved")
	}
	for _, method := range []string{"HEAD", "POST"} {
		w := httptest.NewRecorder()
		e.serveDemoAsset(w, httptest.NewRequest(method, "https://shop.example.com/.carlos/demo/banner.css", nil))
		if method == "HEAD" && w.Body.Len() != 0 || method == "POST" && w.Code != 405 {
			t.Fatal("asset method")
		}
	}
}

func TestDemoBannerReportURL(t *testing.T) {
	markup, err := demoBannerMarkup(`shop.example.com\"><script>`, "https://console.example.com", "", 0)
	if err != nil || strings.Contains(markup, "<script>") || !strings.Contains(markup, "/demo/report?host=") || !strings.Contains(markup, `target="_blank" rel="noopener noreferrer"`) {
		t.Fatalf("escaping/link: %s %v", markup, err)
	}
	for _, origin := range []string{"", "http://console.example.com", "https://user@console.example.com", "https://console.example.com/path", "https://console.example.com?token=private"} {
		if _, err := demoBannerMarkup("shop.example.com", origin, "", 0); err == nil {
			t.Fatalf("bad origin accepted %q", origin)
		}
	}
}

func TestDemoProbeStillChecksApp(t *testing.T) {
	for _, tt := range []struct {
		name          string
		status        int
		version, body string
		ready         bool
	}{
		{"app", 200, "v1", "<body>shop", true}, {"empty", 200, "v1", "", true},
		{"wrong-version", 200, "v0", "<body>shop", false}, {"redirect", 302, "v1", "<body>shop", false},
		{"failure", 500, "v1", "<body>shop", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("X-Carlos-Version", tt.version)
				if tt.status == 302 {
					w.Header().Set("Location", "/next")
				}
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer app.Close()
			target, err := url.Parse(app.URL)
			if err != nil {
				t.Fatal(err)
			}
			edge := httptest.NewServer(demoBannerTestProxy(t, target, app.Client().Transport, "shop.example.com"))
			defer edge.Close()
			client := edge.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			resp, err := client.Get(edge.URL + "/")
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			ready := resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.Header.Get("X-Carlos-Version") == "v1"
			if resp.StatusCode != tt.status || ready != tt.ready || calls != 1 || strings.Count(string(b), `id="carlos-demo-warning"`) != 1 {
				t.Fatalf("status=%d ready=%v calls=%d body=%s", resp.StatusCode, ready, calls, b)
			}
			asset, err := client.Get(edge.URL + demoAssetPrefix + "banner.css")
			if err != nil {
				t.Fatal(err)
			}
			asset.Body.Close()
			if asset.Header.Get("X-Carlos-Version") != "" || calls != 1 {
				t.Fatal("asset reached app or impersonated app version")
			}
		})
	}
}

func TestDemoBannerWireCompression(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("ETag", `"original"`)
		w.Header().Set("Trailer", "Digest, Set-Cookie")
		w.Header().Set("X-Carlos-Version", "v1")
		w.WriteHeader(200)
		g := gzip.NewWriter(w)
		_, _ = io.WriteString(g, "<body>"+strings.Repeat("shop ", 20000))
		_ = g.Close()
		w.Header().Set("Digest", "stale")
		w.Header().Set("Set-Cookie", "unsafe=1; Domain=example.com")
	}))
	defer app.Close()
	target, _ := url.Parse(app.URL)
	edge := httptest.NewServer(demoBannerTestProxy(t, target, app.Client().Transport, "shop.example.com"))
	defer edge.Close()
	for _, encoding := range []string{"gzip", "identity"} {
		r, _ := http.NewRequest("GET", edge.URL, nil)
		r.Header.Set("Accept-Encoding", encoding)
		resp, err := edge.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		var body io.Reader = resp.Body
		if encoding == "gzip" {
			if resp.Header.Get("Content-Encoding") != "gzip" {
				t.Fatal("not re-encoded")
			}
			gz, err := gzip.NewReader(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			defer gz.Close()
			body = gz
		} else if resp.Header.Get("Content-Encoding") != "" {
			t.Fatal("identity request got compressed bytes")
		}
		b, err := io.ReadAll(body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(b), `id="carlos-demo-warning"`) != 1 || strings.Count(string(b), "shop ") != 20000 {
			t.Fatal("changed or duplicate document")
		}
		if len(resp.Trailer) != 0 || resp.Header.Get("ETag") != "" || resp.Header.Get("Content-Length") != "" || resp.Header.Get("Content-Security-Policy") != demoCSP() {
			t.Fatalf("stale metadata/policy: %v %v", resp.Header, resp.Trailer)
		}
	}
}

func TestDemoBannerPrefixBound(t *testing.T) {
	src := &demoBoundWitness{left: 2 << 20}
	if err := injectDemoBanner(src, src, "shop.example.com", "https://console.example.com", "", 0); err != nil {
		t.Fatal(err)
	}
	if src.beforeWrite != demoBannerPrefixLimit || src.left != 0 {
		t.Fatalf("prefix=%d remaining=%d", src.beforeWrite, src.left)
	}
}

type demoBoundWitness struct {
	left, beforeWrite int
	wrote             bool
}

func (r *demoBoundWitness) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	if !r.wrote && r.beforeWrite+len(p) > demoBannerPrefixLimit {
		return 0, errors.New("prefix read exceeds 64 KiB")
	}
	n := min(len(p), r.left)
	for i := range n {
		p[i] = 'x'
	}
	r.left -= n
	if !r.wrote {
		r.beforeWrite += n
	}
	return n, nil
}
func (r *demoBoundWitness) Write(p []byte) (int, error) { r.wrote = true; return len(p), nil }

func TestDemoBannerBodyLifecycle(t *testing.T) {
	t.Run("retry-close", func(t *testing.T) {
		calls := 0
		first := &demoCloseWitness{Reader: strings.NewReader("<body>partial")}
		second := &demoCloseWitness{Reader: strings.NewReader("<body>full")}
		tr := demoBannerTransport{host: "shop.example.com", reportOrigin: "https://console.example.com", base: demoBannerRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			status, body := 206, first
			if calls == 2 {
				if !first.closed {
					t.Error("partial body not closed before retry")
				}
				status, body = 200, second
			}
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html"}}, Body: body, Request: r}, nil
		})}
		resp, err := tr.RoundTrip(httptest.NewRequest("GET", "https://shop.example.com", nil))
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if calls != 2 || !second.closed {
			t.Fatal("transformed body did not close upstream")
		}
	})
	t.Run("bad-gzip", func(t *testing.T) {
		body := &demoCloseWitness{Reader: strings.NewReader("not gzip")}
		tr := demoBannerTransport{host: "shop.example.com", reportOrigin: "https://console.example.com", base: demoBannerRoundTrip(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}, "Content-Encoding": {"gzip"}, "X-Carlos-Version": {"v1"}}, Body: body, Request: r}, nil
		})}
		resp, err := tr.RoundTrip(httptest.NewRequest("GET", "https://shop.example.com", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 502 || !body.closed || resp.Header.Get("X-Carlos-Version") != "" {
			t.Fatal("bad gzip did not fail closed")
		}
	})
	t.Run("late-read-error", func(t *testing.T) {
		tr := demoBannerTransport{host: "shop.example.com", reportOrigin: "https://console.example.com", base: demoBannerRoundTrip(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(io.MultiReader(strings.NewReader("<body>"+strings.Repeat("x", 100<<10)), demoBrokenReader{})), Request: r}, nil
		})}
		resp, err := tr.RoundTrip(httptest.NewRequest("GET", "https://shop.example.com", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if _, err := io.Copy(io.Discard, resp.Body); err == nil {
			t.Fatal("late upstream error hidden")
		}
	})
}

type demoCloseWitness struct {
	io.Reader
	closed bool
}

func (b *demoCloseWitness) Close() error { b.closed = true; return nil }

func TestDemoReportBannerDestination(t *testing.T) {
	markup, err := demoBannerMarkup("shop.example.com", "https://console.example.com/", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(markup, `href="https://console.example.com/demo/report?host=shop.example.com" target="_blank" rel="noopener noreferrer"`) {
		t.Fatalf("link %s", markup)
	}
	for _, origin := range []string{"", "http://console.example.com", "https://console.example.com/?token=secret", "https://console.example.com/#secret", "https://user:secret@console.example.com", "https://console.example.com/foreign", "https://console.example.com\\@example.com"} {
		if _, err := demoBannerMarkup("shop.example.com", origin, "", 0); err == nil {
			t.Fatalf("unsafe origin %q", origin)
		}
	}
}
