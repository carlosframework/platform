package vendor_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// captured is one request as the vendor saw it.
type captured struct {
	method, path string
	header       http.Header
	body         string
}

// recorder is an httptest vendor that records each request and answers
// with handle.
type recorder struct {
	mu   sync.Mutex
	reqs []captured
}

func (rec *recorder) all() []captured {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return slices.Clone(rec.reqs)
}

func newVendor(t *testing.T, handle http.HandlerFunc) (*httptest.Server, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, captured{r.Method, r.URL.Path, r.Header.Clone(), string(b)})
		rec.mu.Unlock()
		handle(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func ok(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func adapter(t *testing.T, baseURL string, key func() string) *vendor.HTTP {
	t.Helper()
	if key == nil {
		key = func() string { return "sk-test" }
	}
	h, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: baseURL, Key: key})
	if err != nil {
		t.Fatalf("NewHTTP: %v", err)
	}
	return h
}

func send(t *testing.T, v vendor.Vendor, stream bool) (*vendor.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return v.Send(ctx, vendor.Request{Body: []byte(`{"model":"m"}`), Stream: stream})
}

func drain(t *testing.T, resp *vendor.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func TestHTTPSendsOnlyItsHeaders(t *testing.T) {
	srv, rec := newVendor(t, ok)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "jar-cookie"}})
	plainTransport := &http.Transport{} // compression on, as Go's default
	for _, tc := range []struct {
		name   string
		client *http.Client
	}{
		{"default client", nil},
		{"zero client", &http.Client{}},
		{"client with a cookie jar", &http.Client{Jar: jar}},
		{"client with a compressing transport", &http.Client{Transport: plainTransport}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: srv.URL + "/v1/", Key: func() string { return "sk-abc" }, Client: tc.client})
			if err != nil {
				t.Fatal(err)
			}
			before := len(rec.all())
			for _, stream := range []bool{true, false} {
				resp, err := send(t, h, stream)
				if err != nil {
					t.Fatalf("stream=%v: %v", stream, err)
				}
				drain(t, resp)
			}
			reqs := rec.all()[before:]
			if len(reqs) != 2 {
				t.Fatalf("vendor saw %d requests, want 2", len(reqs))
			}
			for i, stream := range []bool{true, false} {
				checkHeaders(t, reqs[i], stream)
			}
		})
	}
	if plainTransport.DisableCompression {
		t.Errorf("NewHTTP changed the caller's transport instead of a clone")
	}
}

func checkHeaders(t *testing.T, got captured, stream bool) {
	t.Helper()
	if got.method != http.MethodPost || got.path != "/v1/chat/completions" {
		t.Errorf("stream=%v: %s %s, want POST /v1/chat/completions", stream, got.method, got.path)
	}
	if got.body != `{"model":"m"}` {
		t.Errorf("stream=%v: body %q", stream, got.body)
	}
	want := map[string]string{
		"Authorization":  "Bearer sk-abc",
		"Content-Type":   "application/json",
		"Content-Length": "13",
	}
	if stream {
		want["Accept"] = "text/event-stream"
	}
	for k, v := range got.header {
		w, named := want[k]
		if !named {
			t.Errorf("stream=%v: header %s: %q sent; only %v are allowed (F14)", stream, k, v, slices.Sorted(mapKeys(want)))
			continue
		}
		if len(v) != 1 || v[0] != w {
			t.Errorf("stream=%v: header %s = %q, want %q", stream, k, v, w)
		}
	}
	for k := range want {
		if got.header.Get(k) == "" {
			t.Errorf("stream=%v: header %s missing", stream, k)
		}
	}
}

func mapKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func TestHTTPKeyRotates(t *testing.T) {
	srv, rec := newVendor(t, ok)
	var key atomic.Value
	key.Store("sk-one")
	h := adapter(t, srv.URL, func() string { return key.Load().(string) })
	for _, k := range []string{"sk-one", "sk-two"} {
		key.Store(k)
		resp, err := send(t, h, false)
		if err != nil {
			t.Fatalf("key %s: %v", k, err)
		}
		drain(t, resp)
	}
	reqs := rec.all()
	if len(reqs) != 2 {
		t.Fatalf("vendor saw %d requests, want 2", len(reqs))
	}
	for i, k := range []string{"sk-one", "sk-two"} {
		if got := reqs[i].header.Get("Authorization"); got != "Bearer "+k {
			t.Errorf("request %d: Authorization %q, want Bearer %s", i, got, k)
		}
	}

	// A key that cannot be sent is never dialled with.
	for _, bad := range []string{"", "sk bad", "sk-\r\nX-Injected: 1", "sk-\x7f"} {
		key.Store(bad)
		_, err := send(t, h, false)
		if !errors.Is(err, vendor.ErrUnreachable) {
			t.Errorf("key %q: err %v, want ErrUnreachable", bad, err)
		}
		if err != nil && bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("key %q: the error names the key: %v", bad, err)
		}
	}
	if n := len(rec.all()); n != 2 {
		t.Errorf("vendor saw %d requests after the bad keys, want 2", n)
	}
}

func TestHTTPRefusedBeforeBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		header map[string]string
		body   string
		want   vendor.RefusedError
	}{
		{"429 retry-after seconds", 429, map[string]string{"Retry-After": "7"}, `{"error":{"message":"slow down"}}`, vendor.RefusedError{Status: 429, RetryAfter: 7 * time.Second}},
		{"500", 500, nil, `{"error":{"message":"boom"}}`, vendor.RefusedError{Status: 500}},
		{"400 param", 400, nil, `{"error":{"param":"temperature"}}`, vendor.RefusedError{Status: 400, Param: "temperature"}},
		{"422 param", 422, nil, `{"error":{"message":"x","param":"top_p","code":null}}`, vendor.RefusedError{Status: 422, Param: "top_p"}},
		{"400 param null", 400, nil, `{"error":{"param":null}}`, vendor.RefusedError{Status: 400}},
		{"400 param not a string", 400, nil, `{"error":{"param":7}}`, vendor.RefusedError{Status: 400}},
		{"400 param unsafe", 400, nil, `{"error":{"param":"<script>alert(1)</script>"}}`, vendor.RefusedError{Status: 400}},
		{"400 param too long", 400, nil, `{"error":{"param":"` + strings.Repeat("a", 65) + `"}}`, vendor.RefusedError{Status: 400}},
		{"400 not json", 400, nil, `<html>bad gateway</html>`, vendor.RefusedError{Status: 400}},
		{"503 retry-after garbage", 503, map[string]string{"Retry-After": "soon"}, ``, vendor.RefusedError{Status: 503}},
		{"503 retry-after negative", 503, map[string]string{"Retry-After": "-3"}, ``, vendor.RefusedError{Status: 503}},
		{"503 retry-after huge", 503, map[string]string{"Retry-After": "99999999999999999999"}, ``, vendor.RefusedError{Status: 503, RetryAfter: 24 * time.Hour}},
		{"503 retry-after past date", 503, map[string]string{"Retry-After": "Wed, 21 Oct 2015 07:28:00 GMT"}, ``, vendor.RefusedError{Status: 503}},
		{"307 not followed", 307, map[string]string{"Location": "/elsewhere"}, ``, vendor.RefusedError{Status: 307}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, rec := newVendor(t, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			resp, err := send(t, adapter(t, srv.URL, nil), true)
			if resp != nil {
				t.Fatalf("a %d returned a response", tc.status)
			}
			var re *vendor.RefusedError
			if !errors.As(err, &re) {
				t.Fatalf("err %v, want *RefusedError", err)
			}
			if *re != tc.want {
				t.Errorf("got %+v, want %+v", *re, tc.want)
			}
			if errors.Is(err, vendor.ErrUnreachable) {
				t.Errorf("a refusal is also ErrUnreachable")
			}
			if n := len(rec.all()); n != 1 {
				t.Errorf("vendor saw %d requests, want 1", n)
			}
		})
	}
}

func TestHTTPRetryAfterDate(t *testing.T) {
	when := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
	srv, _ := newVendor(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", when)
		w.WriteHeader(503)
	})
	_, err := send(t, adapter(t, srv.URL, nil), false)
	var re *vendor.RefusedError
	if !errors.As(err, &re) {
		t.Fatalf("err %v, want *RefusedError", err)
	}
	// The date has one-second resolution and the clock moved since.
	if re.RetryAfter < 80*time.Second || re.RetryAfter > 90*time.Second {
		t.Errorf("RetryAfter %v, want about 90s", re.RetryAfter)
	}
}

func TestHTTPUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(ok))
	url := srv.URL
	srv.Close()
	_, err := send(t, adapter(t, url, nil), true)
	if !errors.Is(err, vendor.ErrUnreachable) {
		t.Fatalf("closed port: err %v, want ErrUnreachable", err)
	}
	var re *vendor.RefusedError
	if errors.As(err, &re) {
		t.Errorf("a dial failure is also a RefusedError")
	}

	// A cancelled context is unreachable too, and says so.
	live, _ := newVendor(t, ok)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = adapter(t, live.URL, nil).Send(ctx, vendor.Request{Body: []byte(`{}`)})
	if !errors.Is(err, vendor.ErrUnreachable) || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: err %v, want ErrUnreachable and context.Canceled", err)
	}
}

// TestHTTPContextBoundsBody shows ctx bounds the exchange after Send has
// returned: cancelling it ends a stalled body read.
func TestHTTPContextBoundsBody(t *testing.T) {
	stall := make(chan struct{})
	srv, _ := newVendor(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: {}\n\n")
		http.NewResponseController(w).Flush()
		select {
		case <-stall:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(stall) })
	ctx, cancel := context.WithCancel(context.Background())
	resp, err := adapter(t, srv.URL, nil).Send(ctx, vendor.Request{Body: []byte(`{}`), Stream: true})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	defer resp.Body.Close()
	first := make([]byte, len("data: {}\n\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatalf("first event: %v", err)
	}
	cancel()
	if _, err := io.ReadAll(resp.Body); !errors.Is(err, context.Canceled) {
		t.Errorf("read after cancel: %v, want context.Canceled", err)
	}
}

const canary = "CANARY-vendor-body-5e1d"

func TestHTTPErrorCarriesNoBody(t *testing.T) {
	for _, status := range []int{400, 422, 429, 500} {
		srv, _ := newVendor(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", canary)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"`+canary+`","param":"`+canary+`","code":"`+canary+`"}}`)
		})
		_, err := send(t, adapter(t, srv.URL, nil), true)
		if err == nil {
			t.Fatalf("%d: no error", status)
		}
		if strings.Contains(err.Error(), canary) {
			t.Errorf("%d: error carries the vendor body: %v", status, err)
		}
	}

	// A malformed response puts vendor bytes in Go's own error text.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	served := make(chan struct{})
	go func() {
		defer close(served)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(c, "HTTP/1.1 "+canary+" OK\r\n\r\n")
	}()
	_, err = send(t, adapter(t, "http://"+ln.Addr().String(), nil), true)
	<-served
	if !errors.Is(err, vendor.ErrUnreachable) {
		t.Fatalf("malformed response: err %v, want ErrUnreachable", err)
	}
	if strings.Contains(err.Error(), canary) {
		t.Errorf("malformed response: error carries vendor bytes: %v", err)
	}
}

func TestHTTPRequestID(t *testing.T) {
	for _, tc := range []struct{ name, sent, want string }{
		{"plain", "req_8f2c1a", "req_8f2c1a"},
		{"absent", "", ""},
		{"space", "req 1", ""},
		{"too long", strings.Repeat("r", 129), ""},
		{"longest", strings.Repeat("r", 128), strings.Repeat("r", 128)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newVendor(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.sent != "" {
					w.Header().Set("x-request-id", tc.sent)
				}
				ok(w, r)
			})
			resp, err := send(t, adapter(t, srv.URL, nil), false)
			if err != nil {
				t.Fatal(err)
			}
			if resp.RequestID != tc.want {
				t.Errorf("RequestID %q, want %q", resp.RequestID, tc.want)
			}
			if got := drain(t, resp); got != `{"ok":true}` {
				t.Errorf("body %q", got)
			}
		})
	}
}

func TestNewHTTPConfig(t *testing.T) {
	key := func() string { return "k" }
	for _, tc := range []struct {
		name string
		cfg  vendor.HTTPConfig
	}{
		{"no key func", vendor.HTTPConfig{BaseURL: "https://api.example.com/v1"}},
		{"empty url", vendor.HTTPConfig{Key: key}},
		{"relative url", vendor.HTTPConfig{BaseURL: "/v1", Key: key}},
		{"ftp", vendor.HTTPConfig{BaseURL: "ftp://api.example.com/v1", Key: key}},
		{"userinfo", vendor.HTTPConfig{BaseURL: "https://u:p@api.example.com/v1", Key: key}},
		{"query", vendor.HTTPConfig{BaseURL: "https://api.example.com/v1?x=1", Key: key}},
		{"fragment", vendor.HTTPConfig{BaseURL: "https://api.example.com/v1#x", Key: key}},
		{"plain http off loopback", vendor.HTTPConfig{BaseURL: "http://api.example.com/v1", Key: key}},
		{"custom round tripper", vendor.HTTPConfig{BaseURL: "https://api.example.com/v1", Key: key, Client: &http.Client{Transport: roundTripFunc(nil)}}},
	} {
		if _, err := vendor.NewHTTP(tc.cfg); err == nil {
			t.Errorf("%s: NewHTTP accepted %+v", tc.name, tc.cfg.BaseURL)
		}
	}
	for _, u := range []string{"https://api.example.com/v1", "https://api.example.com", "http://127.0.0.1:8080/v1", "http://[::1]:9/", "http://localhost:1"} {
		if _, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: u, Key: key}); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}

	caps := wire.Caps{StoreFalse: true, ReasoningEcho: []string{"reasoning_content"}, MaxTokensField: "max_tokens"}
	h, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: "https://api.example.com/v1", Key: key, Caps: caps})
	if err != nil {
		t.Fatal(err)
	}
	caps.ReasoningEcho[0] = "changed"
	got := h.Caps()
	if !got.StoreFalse || got.MaxTokensField != "max_tokens" || len(got.ReasoningEcho) != 1 || got.ReasoningEcho[0] != "reasoning_content" {
		t.Errorf("Caps() = %+v, want the caps given, unaffected by the caller's slice", got)
	}
	got.ReasoningEcho[0] = "changed again"
	if h.Caps().ReasoningEcho[0] != "reasoning_content" {
		t.Errorf("Caps() hands out the adapter's own slice")
	}
}

// roundTripFunc is a transport the adapter cannot configure.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestHTTPSuppliedClientNoRedirect: a supplied client is used, but never
// follows a redirect, since the next hop would get the key.
func TestHTTPSuppliedClientNoRedirect(t *testing.T) {
	var hops atomic.Int32
	srv, _ := newVendor(t, func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		http.Redirect(w, r, "/v2/chat/completions", http.StatusPermanentRedirect)
	})
	h, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: srv.URL + "/v1", Key: func() string { return "k" }, Client: &http.Client{}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = send(t, h, false)
	var re *vendor.RefusedError
	if !errors.As(err, &re) || re.Status != http.StatusPermanentRedirect {
		t.Errorf("err %v, want RefusedError 308", err)
	}
	if n := hops.Load(); n != 1 {
		t.Errorf("vendor saw %d requests, want 1", n)
	}
}
