package edge

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

func demoTestProxy(t *testing.T, target string) *httputil.ReverseProxy {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableCompression = true
	t.Cleanup(tr.CloseIdleConnections)
	return &httputil.ReverseProxy{Transport: tr, Rewrite: func(p *httputil.ProxyRequest) { p.SetURL(u); p.Out.Host = p.In.Host }}
}
func demoSetProxy(e *Edge, rt registry.Route, handler http.Handler) {
	m := map[string]upstream{rt.Host: {route: rt, proxy: handler}}
	e.upstreams.Store(&m)
}
func demoDo(t *testing.T, base, host, method, path, encoding string) (*http.Response, []byte) {
	t.Helper()
	r, err := http.NewRequest(method, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = host
	r.Header.Set("Accept-Encoding", encoding)
	r.Header.Set("X-Carlos-Demo-Counted", "1")
	r.Header.Set("X-Carlos-Demo-Skip", "1")
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableCompression = true
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, b
}
func TestDemoTrafficAcrossIngresses(t *testing.T) {
	var appCalls atomic.Int64
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appCalls.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Carlos-Version", "v1")
		if r.URL.Path == "/error" {
			w.WriteHeader(500)
		}
		if r.Method != "HEAD" {
			io.WriteString(w, "<body>"+strings.Repeat("shop", 1000)+"</body>")
		}
	}))
	defer app.Close()
	resident, rt, counter := demoTrafficFixture(t, demoTestProxy(t, app.URL))
	resident.gzipOn = true
	box := httptest.NewServer(resident)
	defer box.Close()
	var ingresses []*httptest.Server
	for range 2 {
		e, _, unused := demoTrafficFixture(t, nil)
		e.gzipOn = true
		forward := rt
		forward.Kind = "forward"
		forward.Socket = ""
		forward.FleetLabel = "box"
		forward.FleetBox = "box"
		forward.Hibernate = false
		demoSetProxy(e, forward, demoTestProxy(t, box.URL))
		e.SetDemoTraffic(unused, func(registry.Route, time.Time) bool { return false })
		server := httptest.NewServer(e)
		defer server.Close()
		ingresses = append(ingresses, server)
		t.Cleanup(func() {
			if unused.requests != 0 || unused.bytes != 0 {
				t.Error("ingress debited")
			}
		})
	}
	var expectedBytes int64
	for i, method := range []string{"GET", "HEAD", "POST", "PUT", "DELETE", "OPTIONS"} {
		path := "/shop"
		if method == "DELETE" {
			path = "/error"
		}
		res, b := demoDo(t, ingresses[i%2].URL, rt.Host, method, path, "gzip")
		want := 200
		if path == "/error" {
			want = 500
		}
		if res.StatusCode != want || res.Header.Get("X-Carlos-Version") != "v1" {
			t.Fatalf("response %d %v", res.StatusCode, res.Header)
		}
		assertDemoPolicy(t, res.Header)
		expectedBytes += int64(len(b))
		if method != "HEAD" {
			gz, err := gzip.NewReader(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := io.ReadAll(gz)
			gz.Close()
			if err != nil || strings.Count(string(decoded), `id="carlos-demo-warning"`) != 1 {
				t.Fatalf("not exactly once: %v", err)
			}
		}
	}
	res, _ := demoDo(t, ingresses[0].URL, rt.Host, "GET", demoAssetPrefix+"banner.css", "gzip")
	if res.StatusCode != 200 || res.Header.Get("X-Carlos-Version") != "" {
		t.Fatal("platform asset")
	}
	if counter.requests != 6 || counter.bytes != expectedBytes || appCalls.Load() != 6 {
		t.Fatalf("resident accounting %d %d want 6 %d; app %d", counter.requests, counter.bytes, expectedBytes, appCalls.Load())
	}
	// Copied descriptors never make a replacement box the owner.
	resident.box = "other"
	res, _ = demoDo(t, ingresses[1].URL, rt.Host, "GET", "/shop", "gzip")
	if res.StatusCode != 503 || counter.requests != 6 {
		t.Fatal("replacement served")
	}
	resident.box = "box"
	for _, mutate := range []func(*registry.Route){func(r *registry.Route) { r.Account = "other" }, func(r *registry.Route) { r.Region = "fleet/other" }, func(r *registry.Route) { r.DemoLifetime = "other"; r.FleetBox = "other" }, func(r *registry.Route) { r.DemoHost = "other.example.com" }} {
		bad := rt
		mutate(&bad)
		demoSetProxy(resident, bad, demoTestProxy(t, app.URL))
		res, _ = demoDo(t, ingresses[0].URL, rt.Host, "GET", "/shop", "identity")
		if res.StatusCode < 400 || counter.requests != 6 {
			t.Fatal("bad assignment served")
		}
	}
}

func TestDemoTrafficForwardFailure(t *testing.T) {
	e, rt, _ := demoTrafficFixture(t, nil)
	rt.Kind = "forward"
	rt.FleetLabel = "box"
	rt.Socket = ""
	rt.Hibernate = false
	p := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) { pr.Out.URL.Scheme = "http"; pr.Out.URL.Host = "example.com" }, Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })}
	demoSetProxy(e, rt, p)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil))
	if rec.Code != 503 || rec.Body.String() != demoCopy["DEMO-UNAVAILABLE"]+"\n" {
		t.Fatalf("failure %d %s", rec.Code, rec.Body.String())
	}
	assertDemoPolicy(t, rec.Header())
}

var _ demo.TrafficCounter = (*demoTestCounter)(nil)
