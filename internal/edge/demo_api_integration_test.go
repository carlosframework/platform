package edge_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/release"
)

func demoAliasConsole(t *testing.T, releases release.Store) http.Handler {
	t.Helper()
	st, err := console.Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, err := demo.LoadConfig(func(k string) string {
		return map[string]string{
			"CARLOS_DEMO_EDGE_PROTECTIONS": "1", "CARLOS_DEMO_APPS": "1", "CARLOS_DEMO_ACCOUNT": "shop", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "demo.example.com",
		}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureAccount(42, "shop", "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	s, err := console.NewServer(console.Config{Origin: "https://console.example.com", DemoAPIOrigin: "https://example.com", Demo: cfg, Releases: releases, Registry: filepath.Join(t.TempDir(), "registry.db")}, st)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func demoAliasRead(t *testing.T, c *http.Client, r *http.Request, want int) ([]byte, http.Header) {
	t.Helper()
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("status=%d want=%d", resp.StatusCode, want)
	}
	if resp.Header.Get("Cache-Control") != "no-store, private" || resp.Header.Get("CDN-Cache-Control") != "no-store" || resp.Header.Get("Surrogate-Control") != "no-store" {
		t.Fatal("alias response can be cached")
	}
	if len(resp.Cookies()) != 0 || resp.Trailer.Get("Set-Cookie") != "" {
		t.Fatal("alias exposed cookies")
	}
	return b, resp.Header
}

func TestDemoAPIAliasClientIP(t *testing.T) {
	releases := &demoAliasCountStore{Store: release.NewDirStore(t.TempDir())}
	scene := edge.NewDemoAPITestIngress(t, demoAliasConsole(t, releases), releases)
	clients := make([]*http.Client, 2)
	for i := range clients {
		clients[i], _ = scene.Client(i, "127.0.0.2")
	}
	before := releases.reads.Load()
	for i := 0; i < 61; i++ {
		r, _ := http.NewRequest("GET", "https://example.com/api/demo/jobs/"+strings.Repeat("A", 43), nil)
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
		r.Header.Set("Forwarded", "for=203.0.113.9")
		r.Header.Set("X-Carlos-Forwarded-Proof", "forged")
		want := 404
		if i == 60 {
			want = 429
		}
		b, _ := demoAliasRead(t, clients[i%2], r, want)
		if !json.Valid(b) {
			t.Fatal("status response was not console JSON")
		}
	}
	if releases.reads.Load() != before+2 {
		t.Fatal("status requests added reads beyond the cached proof key pair")
	}
	other, origin := scene.Client(1, "127.0.0.3")
	r, _ := http.NewRequest("GET", origin+"/api/demo/jobs/"+strings.Repeat("B", 42)+"A", nil)
	demoAliasRead(t, other, r, 404)
}

func TestDemoAPIAliasClientIPRefusals(t *testing.T) {
	releases := release.NewDirStore(t.TempDir())
	scene := edge.NewDemoAPITestIngress(t, demoAliasConsole(t, releases), releases)
	for _, ingress := range []int{0, 1} {
		c, origin := scene.Client(ingress, "127.0.0.4")
		request := func() *http.Request {
			r, _ := http.NewRequest("GET", origin+"/api/demo/jobs/"+strings.Repeat("C", 42)+"A", nil)
			return r
		}
		refuse := func(r *http.Request) http.Header {
			b, h := demoAliasRead(t, c, r, 503)
			if len(b) != 0 || h.Get("Retry-After") != "2" {
				t.Fatal("refusal changed")
			}
			return h
		}
		scene.SetKey(ingress, nil)
		refuse(request())
		scene.RestoreKey(ingress)
		scene.SetKey(ingress, []byte(strings.Repeat("x", 32)))
		refuse(request())
		scene.RestoreKey(ingress)
		for _, headers := range []http.Header{
			{"X-Carlos-Hop": {"1"}},
			{"X-Carlos-Hop-Auth": {"forged"}},
			{"X-Carlos-Hop": {"1"}, "X-Carlos-Hop-Auth": {"forged"}},
		} {
			r := request()
			r.Header = headers
			refuse(r)
		}
		demoAliasRead(t, c, request(), 404)
		if ingress == 1 {
			before := scene.HomeCalls()
			r := request()
			scene.SecondHop(r)
			refuse(r)
			if scene.HomeCalls() != before {
				t.Fatal("second hop reached another box")
			}
			scene.ConsoleRoute(2, false)
			before = scene.HomeCalls()
			// The home box wrote this refusal, not the app behind it, so its
			// name reaches the client.
			if h := refuse(request()); h.Get("X-Carlos-Answer") != "demo-api-unavailable" {
				t.Fatalf("the home's refusal lost its name: %v", h)
			}
			if scene.HomeCalls() != before+1 {
				t.Fatal("stale home retried a hop")
			}
			scene.ConsoleRoute(2, true)
			scene.SetHome(false)
			refuse(request())
			scene.SetHome(true)
			demoAliasRead(t, c, request(), 404)
		}
	}
}

func TestDemoAPIAliasStreaming(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, ingress := range []int{0, 1} {
			t.Run(fmt.Sprintf("h2=%v/ingress=%d", h2, ingress), func(t *testing.T) {
				received := make(chan struct{}, 1)
				cancelled := make(chan struct{}, 1)
				resume := make(chan struct{})
				brokenResume := make(chan struct{})
				defer func() {
					select {
					case <-resume:
					default:
						close(resume)
					}
				}()
				var posts atomic.Int64
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					posts.Add(1)
					mode := r.Header.Get("X-Carlos-Client")
					switch mode {
					case "drop":
						conn, _, err := http.NewResponseController(w).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						conn.Close()
						return
					case "broken":
						w.Header().Set("Trailer", "X-End")
						w.WriteHeader(202)
						io.WriteString(w, "prefix")
						http.NewResponseController(w).Flush()
						select {
						case <-brokenResume:
						case <-r.Context().Done():
							return
						}
						panic(http.ErrAbortHandler)
					case "early":
						w.Header().Set("Connection", "close")
						w.Header().Set("Retry-After", "15")
						w.WriteHeader(401)
						io.WriteString(w, "early refusal")
						return
					case "cancel":
						b := make([]byte, 1)
						if _, err := io.ReadFull(r.Body, b); err != nil {
							return
						}
						received <- struct{}{}
						_, err := io.Copy(io.Discard, r.Body)
						if err != nil {
							cancelled <- struct{}{}
						}
						return
					case "stream":
						b := make([]byte, 6)
						if _, err := io.ReadFull(r.Body, b); err != nil {
							t.Error("upload prefix missing")
							return
						}
						if string(b) != "prefix" {
							t.Error("upload prefix changed")
						}
						received <- struct{}{}
						tail, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error("upload tail failed")
							return
						}
						if string(tail) != "tail" {
							t.Error("upload tail changed")
						}
						w.WriteHeader(202)
						io.WriteString(w, "first")
						http.NewResponseController(w).Flush()
						select {
						case <-resume:
						case <-r.Context().Done():
							return
						}
						io.WriteString(w, "last")
						return
					}
					payload, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error("recording upload failed")
						return
					}
					status, err := strconv.Atoi(mode)
					if err != nil {
						t.Error("missing response mode")
						return
					}
					w.Header()["Retry-After"] = []string{"2", "15"}
					w.Header().Set("Content-Type", "application/octet-stream")
					w.Header().Set("Set-Cookie", "private=1")
					w.Header().Set("Cache-Control", "public, max-age=3600")
					w.WriteHeader(status)
					w.Write([]byte{0, 1, 255})
					w.Write(payload)
				})
				scene := edge.NewDemoAPITestIngress(t, handler, release.NewDirStore(t.TempDir()))
				client, origin := scene.ClientProtocol(ingress, "127.0.0.2", h2)
				for _, status := range []int{202, 400, 401, 409, 413, 429, 503} {
					payload := "small upload"
					if status == 413 {
						payload = strings.Repeat("x", 5_000_001)
					}
					directReq := httptest.NewRequest("POST", "https://console.example.com/api/demo/apps", strings.NewReader(payload))
					directReq.Header.Set("X-Carlos-Client", strconv.Itoa(status))
					direct := httptest.NewRecorder()
					handler.ServeHTTP(direct, directReq)
					// A Reader wrapper prevents NewRequest inferring ContentLength.
					req, _ := http.NewRequest("POST", origin+"/api/demo/apps", struct{ io.Reader }{strings.NewReader(payload)})
					req.Header.Set("X-Carlos-Client", strconv.Itoa(status))
					req.Header.Set("Expect", "100-continue")
					var continued atomic.Bool
					req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{Got100Continue: func() { continued.Store(true) }}))
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					body, err := io.ReadAll(resp.Body)
					resp.Body.Close()
					if err != nil {
						t.Fatal(err)
					}
					major := 1
					if h2 {
						major = 2
					}
					if resp.ProtoMajor != major || resp.StatusCode != direct.Code || !bytes.Equal(body, direct.Body.Bytes()) || !reflect.DeepEqual(resp.Header.Values("Retry-After"), direct.Header().Values("Retry-After")) {
						t.Fatal("protocol, status, response bytes or retry values changed")
					}
					if !h2 && !continued.Load() {
						t.Fatal("100-continue not delivered")
					}
					if resp.Header.Get("Cache-Control") != "no-store, private" || len(resp.Cookies()) != 0 {
						t.Fatal("response isolation lost")
					}
				}
				t.Run("stream", func(t *testing.T) {
					pr, pw := io.Pipe()
					defer pr.Close()
					defer pw.Close()
					req, _ := http.NewRequest("POST", origin+"/api/demo/apps", pr)
					req.Header.Set("X-Carlos-Client", "stream")
					type answer struct {
						resp *http.Response
						err  error
					}
					done := make(chan answer, 1)
					go func() { resp, err := client.Do(req); done <- answer{resp, err} }()
					if _, err := io.WriteString(pw, "prefix"); err != nil {
						t.Fatal(err)
					}
					select {
					case <-received:
					case <-time.After(3 * time.Second):
						t.Fatal("upload was buffered until EOF")
					}
					// The barrier above keeps the unknown-length upload open while the
					// upstream proves it has received bytes. No timing-only assertion.
					if _, err := io.WriteString(pw, "tail"); err != nil {
						t.Fatal(err)
					}
					pw.Close()
					var a answer
					select {
					case a = <-done:
					case <-time.After(3 * time.Second):
						t.Fatal("response did not flush")
					}
					if a.err != nil {
						t.Fatal(a.err)
					}
					defer a.resp.Body.Close()
					prefix := make([]byte, 5)
					if _, err := io.ReadFull(a.resp.Body, prefix); err != nil || string(prefix) != "first" {
						t.Fatal("response prefix changed")
					}
					close(resume)
					tail, err := io.ReadAll(a.resp.Body)
					if err != nil || string(tail) != "last" {
						t.Fatal("response tail changed")
					}
				})
				t.Run("early", func(t *testing.T) {
					pr, pw := io.Pipe()
					defer pr.Close()
					defer pw.Close()
					ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
					defer cancel()
					stop := context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })
					defer stop()
					req, _ := http.NewRequestWithContext(ctx, "POST", origin+"/api/demo/apps", pr)
					req.Header.Set("X-Carlos-Client", "early")
					req.Header.Set("Expect", "100-continue")
					b, h := demoAliasRead(t, client, req, 401)
					if string(b) != "early refusal" || h.Get("Retry-After") != "15" {
						t.Fatal("early refusal changed")
					}
				})
				t.Run("cancel", func(t *testing.T) {
					pr, pw := io.Pipe()
					defer pr.Close()
					defer pw.Close()
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					req, _ := http.NewRequestWithContext(ctx, "POST", origin+"/api/demo/apps", pr)
					req.Header.Set("X-Carlos-Client", "cancel")
					// A cancelled upload never succeeds. Do returns the
					// cancellation, or the edge's refusal of the broken upload
					// when that response reached the client first: Transport
					// may return a response already in flight instead (#897).
					type answer struct {
						status int
						err    error
					}
					done := make(chan answer, 1)
					go func() {
						resp, err := client.Do(req)
						a := answer{err: err}
						if resp != nil {
							a.status = resp.StatusCode
							resp.Body.Close()
						}
						done <- a
					}()
					if _, err := pw.Write([]byte("x")); err != nil {
						t.Fatal(err)
					}
					select {
					case <-received:
					case <-time.After(3 * time.Second):
						t.Fatal("cancel upload did not reach upstream")
					}
					cancel()
					pw.CloseWithError(context.Canceled)
					select {
					case a := <-done:
						if a.err == nil && a.status != http.StatusServiceUnavailable {
							t.Fatalf("cancel succeeded: %d", a.status)
						}
					case <-time.After(3 * time.Second):
						t.Fatal("client ignored cancellation")
					}
					select {
					case <-cancelled:
					case <-time.After(3 * time.Second):
						t.Fatal("upstream upload survived cancellation")
					}
				})
				t.Run("drop", func(t *testing.T) {
					before := posts.Load()
					req, _ := http.NewRequest("POST", origin+"/api/demo/apps", strings.NewReader("source"))
					req.Header.Set("X-Carlos-Client", "drop")
					req.Header.Set("Idempotency-Key", "must-not-retry")
					b, h := demoAliasRead(t, client, req, 503)
					if len(b) != 0 || h.Get("Retry-After") != "2" || posts.Load() != before+1 {
						t.Fatal("dropped POST replayed or changed local refusal")
					}
				})
				t.Run("broken", func(t *testing.T) {
					req, _ := http.NewRequest("POST", origin+"/api/demo/apps", nil)
					req.Header.Set("X-Carlos-Client", "broken")
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal("committed response was lost")
					}
					defer resp.Body.Close()
					prefix := make([]byte, 6)
					if _, err := io.ReadFull(resp.Body, prefix); err != nil || string(prefix) != "prefix" {
						t.Fatal("committed prefix missing")
					}
					close(brokenResume)
					b, err := io.ReadAll(resp.Body)
					if err == nil || resp.StatusCode != 202 || len(b) != 0 {
						t.Fatal("broken stream completed, replaced status or appended bytes")
					}
				})
			})
		}
	}
}

type demoAliasCountStore struct {
	release.Store
	reads atomic.Int64
}

func (s *demoAliasCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.reads.Add(1)
	return s.Store.Get(ctx, key)
}
func (s *demoAliasCountStore) List(ctx context.Context, key string) ([]string, error) {
	s.reads.Add(1)
	return s.Store.List(ctx, key)
}
func (s *demoAliasCountStore) ListDirs(ctx context.Context, key string) ([]string, error) {
	s.reads.Add(1)
	return s.Store.ListDirs(ctx, key)
}

func TestDemoAPIAliasJourney(t *testing.T) {
	store := &demoAliasCountStore{Store: release.NewDirStore(t.TempDir())}
	var scene *edge.DemoAPITestIngress
	var creates, updates, polls, claims atomic.Int64
	statusURL := "https://example.com/api/demo/jobs/" + strings.Repeat("A", 43)
	claimURL := "https://console.example.com/demo/claim#private-fixture"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !scene.VerifyRequest(r) || r.Header.Get("X-Forwarded-For") != "127.0.0.2" {
			t.Error("canonical host or verified client proof missing")
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("request isolation lost")
		}
		w.Header().Set("Set-Cookie", "private=1")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/demo/apps":
			payload, err := io.ReadAll(r.Body)
			if err != nil || string(payload) != "fixture source" {
				t.Error("publish payload changed")
			}
			if len(r.Header.Values("Authorization")) > 0 {
				updates.Add(1)
			} else {
				creates.Add(1)
			}
			w.WriteHeader(202)
			json.NewEncoder(w).Encode(map[string]any{"statusUrl": statusURL, "claimUrl": claimURL, "claimAvailable": false})
		case strings.HasPrefix(r.URL.Path, "/api/demo/jobs/"):
			polls.Add(1)
			json.NewEncoder(w).Encode(map[string]string{"state": "live", "url": "https://shop.demo.example.com"})
		default:
			claims.Add(1)
			w.WriteHeader(404)
		}
	})
	scene = edge.NewDemoAPITestIngress(t, handler, store)
	for _, ingress := range []int{0, 1} {
		c, origin := scene.Client(ingress, "127.0.0.2")
		r, _ := http.NewRequest("GET", origin+"/start", nil)
		r.Header.Set("Accept", "text/markdown")
		resp, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || string(b) != "# Start\n" {
			t.Fatal("static start page failed")
		}
		before := store.reads.Load()
		for _, update := range []bool{false, true} {
			r, _ := http.NewRequest("POST", origin+"/api/demo/apps", strings.NewReader("fixture source"))
			r.Header.Set("Cookie", "private=1")
			r.Header.Set("Accept-Encoding", "gzip")
			if update {
				r.Header.Set("Authorization", "Bearer fixture")
			}
			b, _ := demoAliasRead(t, c, r, 202)
			var links struct {
				StatusURL string `json:"statusUrl"`
				ClaimURL  string `json:"claimUrl"`
			}
			if err := json.Unmarshal(b, &links); err != nil {
				t.Fatal("bad fixture response")
			}
			status, err := url.Parse(links.StatusURL)
			if err != nil || status.Scheme != "https" || status.Host != "example.com" || !strings.HasPrefix(status.Path, "/api/demo/jobs/") {
				t.Fatal("status link left site origin")
			}
			claim, err := url.Parse(links.ClaimURL)
			if err != nil || claim.Scheme != "https" || claim.Host != "console.example.com" || claim.Path != "/demo/claim" || claim.Fragment == "" {
				t.Fatal("browser claim fixture changed")
			}
			r, _ = http.NewRequest("GET", links.StatusURL, nil)
			b, _ = demoAliasRead(t, c, r, 200)
			if !json.Valid(b) {
				t.Fatal("status fixture changed")
			}
		}
		if store.reads.Load() != before {
			t.Fatal("API alias added store reads")
		}
		scene.Reload(ingress)
		r, _ = http.NewRequest("GET", statusURL, nil)
		demoAliasRead(t, c, r, 200)
		// Test the allowlist without requesting the secret-bearing browser link.
		r, _ = http.NewRequest("GET", "https://console.example.com/", nil)
		if resp, err := c.Do(r); err == nil {
			resp.Body.Close()
			t.Fatal("client could dial console origin")
		}
	}
	if creates.Load() != 2 || updates.Load() != 2 || polls.Load() != 6 || claims.Load() != 0 {
		t.Fatal("journey dispatched wrong operations")
	}
	scene.Disable(1)
	c, origin := scene.Client(1, "127.0.0.2")
	before := polls.Load()
	r, _ := http.NewRequest("GET", statusURL, nil)
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 302 || polls.Load() != before {
		t.Fatal("disabled edge did not restore static namespace")
	}
	r, _ = http.NewRequest("GET", origin+"/start", nil)
	resp, err = c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal("disabled reconstruction lost site")
	}
}

func TestDemoAPIAliasClaimPaths(t *testing.T) {
	var scene *edge.DemoAPITestIngress
	var calls atomic.Int64
	const responseBody = "{\"state\":\"claiming\"}\n\x00"
	const requestBody = "{\"flowToken\":\"test-flow\"}\n"
	statuses := map[string]int{
		"/api/demo/claims": 202, "/api/demo/claims/verify": 401,
		"/api/demo/claims/select": 429, "/api/demo/claims/status": 503,
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Host != "console.example.com" || !scene.VerifyRequest(r) || r.Header.Get("X-Forwarded-For") != "127.0.0.2" {
			t.Error("console host or verified client changed")
		}
		if r.Header.Get("Forwarded") != "" || r.Header.Get("Cookie") != "" {
			t.Error("client headers survived filtering")
		}
		if !reflect.DeepEqual(r.Header.Values("Authorization"), []string{"Bearer test-flow", ""}) {
			t.Error("authorization values changed")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		wantBody, wantMethod := requestBody, "POST"
		if strings.HasSuffix(r.URL.Path, "/status") {
			wantBody, wantMethod = "", "GET"
		}
		if string(body) != wantBody || r.Method != wantMethod {
			t.Error("request changed")
		}
		status, ok := statuses[r.URL.Path]
		if !ok {
			t.Error("unexpected path")
			status = 500
		}
		w.Header().Set("Set-Cookie", "session=private")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header()["Retry-After"] = []string{"7", "11"}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, responseBody)
	})
	scene = edge.NewDemoAPITestIngress(t, handler, release.NewDirStore(t.TempDir()))
	// Ingress 0 has a local console; ingress 1 must reach its separate home.
	scene.ConsoleRoute(1, false)
	for _, ingress := range []int{0, 1} {
		for _, path := range []string{"/api/demo/claims", "/api/demo/claims/verify", "/api/demo/claims/select", "/api/demo/claims/status"} {
			t.Run(fmt.Sprintf("ingress=%d%s", ingress, path), func(t *testing.T) {
				client, origin := scene.Client(ingress, "127.0.0.2")
				method, body := "POST", requestBody
				if strings.HasSuffix(path, "/status") {
					method, body = "GET", ""
				}
				r, err := http.NewRequest(method, origin+path, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				r.Header["Authorization"] = []string{"Bearer test-flow", ""}
				r.Header.Set("Cookie", "session=private")
				r.Header.Set("X-Forwarded-For", "203.0.113.9")
				r.Header.Set("Forwarded", "for=203.0.113.9")
				r.Header.Set("X-Carlos-Forwarded-Proof", "forged")
				before, homeBefore := calls.Load(), scene.HomeCalls()
				b, h := demoAliasRead(t, client, r, statuses[path])
				if string(b) != responseBody || !reflect.DeepEqual(h.Values("Retry-After"), []string{"7", "11"}) {
					t.Fatal("console response changed")
				}
				if calls.Load() != before+1 || scene.HomeCalls() != homeBefore+int64(ingress) {
					t.Fatal("console delivery was skipped or repeated")
				}
			})
		}
	}
}
