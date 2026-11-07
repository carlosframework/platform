package edge

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoBannerUX(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remaining int64
		want      string
	}{
		{"missing", 0, ""}, {"partial hour", 90, "less than 5 min left"},
		{"hours and minutes", 3690, "1 h 1 m left"}, {"whole hour", 3630, "1 h 0 m left"},
		{"expired", -60, "Expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expiry := int64(0)
			if tc.remaining != 0 {
				expiry = time.Now().Unix() + tc.remaining
			}
			payload := `{"Host":"shop.example.com"}`
			if expiry != 0 {
				b, _ := json.Marshal(registry.Route{Host: "shop.example.com", DemoExpiresAt: expiry})
				payload = string(b)
			}
			var rt registry.Route
			if err := json.Unmarshal([]byte(payload), &rt); err != nil {
				t.Fatal(err)
			}
			// An older reader ignores the additive expiry field.
			var old struct{ Host string }
			if err := json.Unmarshal([]byte(payload), &old); err != nil || old.Host != rt.Host {
				t.Fatal(err)
			}
			e := &Edge{demoReportOrigin: "https://console.example.com"}
			p := e.demoProxy(&httputil.ReverseProxy{Transport: demoBannerRoundTrip(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<body><main></main></body>"))}, nil
			})}, rt)
			resp, err := p.Transport.RoundTrip(httptest.NewRequest("GET", "https://shop.example.com", nil))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			body := string(b)
			for _, want := range []string{`<details id="carlos-demo-warning"`, `<summary>`, `</summary>`, `</details>`, "Made by an AI. Temporary. Don’t enter real passwords.", "Don’t enter real passwords or personal details.", ">Report abuse</a>"} {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q: %s", want, body)
				}
			}
			if tc.want == "" {
				if strings.Contains(body, " h left") || strings.Contains(body, "It ends") {
					t.Fatal(body)
				}
			} else {
				if !strings.Contains(body, tc.want) || !strings.Contains(body, time.Unix(expiry, 0).UTC().Format("Mon 2 Jan at 15:04 MST")) {
					t.Fatal(body)
				}
			}
			if strings.Contains(body, "<script") || strings.Contains(body, " style=") {
				t.Fatal(body)
			}
			if strings.Index(body, "Don’t enter real passwords or personal details.") < strings.Index(body, "</summary>") {
				t.Fatal("details leaked into summary")
			}
		})
	}
}

func TestDemoMovedUX(t *testing.T) {
	expiry := time.Now().Add(time.Hour).Unix()
	e, _ := movedEdgeFixture(t, expiry)
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "OPTIONS"} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(method, "https://shop.demos.example.com/deep?secret=1", nil))
		wantCSP := "default-src 'none'; style-src https://shop.demos.example.com/.carlos/demo/moved.css; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; sandbox allow-top-navigation-by-user-activation"
		if got := w.Header().Get("Content-Security-Policy"); got != wantCSP {
			t.Errorf("CSP: %s", got)
		}
		if method == "HEAD" {
			if w.Code != 200 || w.Body.Len() != 0 {
				t.Fatal(w)
			}
			continue
		}
		if method != "GET" {
			if w.Code != 410 || w.Body.String() != democlaim.MovedMethodRefusal+"\n" {
				t.Fatal(w)
			}
			continue
		}
		body := w.Body.String()
		for _, want := range []string{`href="/.carlos/demo/moved.css"`, `<del>shop.demos.example.com</del>`, `shop.bab.apps.example.com`, `Visit your app`, "This notice stays here until " + time.Unix(expiry, 0).UTC().Format("Mon 2 Jan at 15:04 MST") + ". After that, this address stops working."} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q: %s", want, body)
			}
		}
		for _, bad := range []string{"<script", "<style", " style=", "<form", "secret"} {
			if strings.Contains(body, bad) {
				t.Fatal(body)
			}
		}
		if strings.Count(body, "<a ") != 1 {
			t.Fatal("want one action")
		}
	}
	for _, method := range []string{"GET", "HEAD", "POST"} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(method, "https://shop.demos.example.com/.carlos/demo/moved.css", nil))
		if method == "POST" {
			if w.Code != 410 || w.Body.String() != democlaim.MovedMethodRefusal+"\n" {
				t.Fatal(w)
			}
			continue
		}
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/css; charset=utf-8" {
			t.Fatal(w)
		}
		if method == "HEAD" && w.Body.Len() != 0 {
			t.Fatal("HEAD asset body")
		}
	}
}
