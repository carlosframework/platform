package edge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoBannerCountdown(t *testing.T) {
	for _, tc := range []struct {
		seconds int64
		want    string
	}{
		{59*3600 + 59*60 + 59, "59 h 59 m left"},
		{3660, "1 h 1 m left"}, {3600, "1 h 0 m left"},
		{3599, "59 min left"}, {3540, "59 min left"},
		{300, "5 min left"}, {299, "less than 5 min left"},
		{60, "less than 5 min left"}, {59, "less than 1 min left"},
		{1, "less than 1 min left"}, {0, "Expired"}, {-1, "Expired"},
	} {
		if got := demoBannerCountdown(tc.seconds); got != tc.want {
			t.Errorf("%d: got %q, want %q", tc.seconds, got, tc.want)
		}
	}
}

func TestDemoBannerCountdownBrowser(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_BROWSER_TESTS") != "1" {
		t.Skip("set CARLOS_DEMO_BROWSER_TESTS=1 to run installed Chromium via CDP")
	}
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no installed headless browser")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no installed node for countdown checks")
	}
	type scene struct{ URL, Name, Surface, Visible string }
	var scenes []scene
	for _, remaining := range []int64{7230, 270} {
		expiry := time.Now().Unix() + remaining
		e := &Edge{demoReportOrigin: "https://console.example.com"}
		proxy := e.demoProxy(&httputil.ReverseProxy{Rewrite: func(*httputil.ProxyRequest) {}, Transport: demoBannerRoundTrip(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><title>Demo</title></head><body><main>Demo app</main></body></html>`))}, nil
		})}, registry.Route{Host: "shop.example.com", DemoExpiresAt: expiry})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if e.serveDemoAsset(w, r) {
				return
			}
			w = e.beginDemoResponse(w, r)
			proxy.ServeHTTP(w, r)
		}))
		defer ts.Close()
		name := "banner-hours"
		if remaining < 300 {
			name = "banner-last-five"
		}
		scenes = append(scenes, scene{ts.URL, name, "banner", demoBannerCountdown(remaining)})
	}
	payload, _ := json.Marshal(scenes)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "../console/testdata/demo_countdown_browser.mjs", chromium, t.TempDir(), string(payload), os.Getenv("CARLOS_COUNTDOWN_SCREENSHOTS"), "[]")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("countdown browser: %v\n%s", err, out)
	} else {
		t.Log(string(out))
	}
}
