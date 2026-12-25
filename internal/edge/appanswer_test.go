package edge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/http/httputil"
	"net/textproto"
	"net/url"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// The console reads X-Carlos-Answer to confirm that an app is off
// (internal/console/opactions_confirm.go), so an app that could send it
// could pass for one that is.

// signedApp answers as the edge's turned-off page does: the answer and box
// headers on a 103, on the 503, and as trailers, one announced and one not.
func signedApp(w http.ResponseWriter, r *http.Request) {
	sign := func() {
		w.Header().Set(answerHeader, "plan-disabled")
		w.Header().Set(boxTagHeader, "0123456789ab")
	}
	sign()
	w.Header().Set("Link", "</a.css>; rel=preload")
	w.WriteHeader(http.StatusEarlyHints)
	sign()
	w.Header().Set("X-App", "kept")
	w.Header().Set("Trailer", "X-Kept, "+answerHeader)
	w.WriteHeader(http.StatusServiceUnavailable)
	io.WriteString(w, "still here")
	w.(http.Flusher).Flush()
	w.Header().Set("X-Kept", "1")
	w.Header().Set(answerHeader, "plan-disabled")
	w.Header().Set(http.TrailerPrefix+boxTagHeader, "0123456789ab")
}

func wantUnsigned(t *testing.T, where string, h http.Header) {
	t.Helper()
	// By key, not by value: a trailer that is announced and never sent is a
	// key with no values in resp.Trailer.
	for _, name := range []string{answerHeader, boxTagHeader} {
		if v, ok := h[name]; ok {
			t.Errorf("%s: the client received the app's %s %q", where, name, v)
		}
	}
}

func TestAppCannotSignAnswersAsTheEdge(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			s := newLAScene(t, signedApp)
			front := httptest.NewServer(s.e)
			t.Cleanup(front.Close)
			req, err := http.NewRequest(method, front.URL+"/index.html", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = laHost
			var mu sync.Mutex
			var early []http.Header
			req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
				Got1xxResponse: func(_ int, h textproto.MIMEHeader) error {
					mu.Lock()
					defer mu.Unlock()
					early = append(early, http.Header(h).Clone())
					return nil
				},
			}))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusServiceUnavailable || string(b) != "still here" || resp.Header.Get("X-App") != "kept" {
				t.Fatalf("%d %q %v %v, want the app's own 503", resp.StatusCode, b, resp.Header, err)
			}
			wantUnsigned(t, "headers", resp.Header)
			wantUnsigned(t, "trailers", resp.Trailer)
			if resp.Trailer.Get("X-Kept") != "1" {
				t.Errorf("trailers %v, want the app's X-Kept", resp.Trailer)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(early) != 1 || early[0].Get("Link") == "" {
				t.Fatalf("1xx responses %v, want the app's 103 with its Link", early)
			}
			wantUnsigned(t, "103", early[0])
		})
	}
}

// A fleet's or a link's box runs this software and names its own refusals,
// so its name for a 503 stays. But the machine is the customer's, so it can't
// say the turned-off page's name, which the console believes. A tunnel client
// may be the app itself, and is treated as one.
func TestResponseModifiersOnAppAnswers(t *testing.T) {
	e := &Edge{}
	rt := registry.Route{Host: "shop.example.com", Kind: "instance"}
	app, box := e.responseModifier(rt), e.boxResponseModifier(rt)
	for _, tc := range []struct {
		name   string
		modify func(*http.Response) error
		status int
		answer []string
		tag    string
		kept   bool
	}{
		{"an app's refusal", app, 503, []string{"resident-backoff"}, "0123456789ab", false},
		{"an app as the turned-off page", app, 503, []string{turnedOffAnswer}, "0123456789ab", false},
		{"a box's refusal", box, 503, []string{"resident-backoff"}, "0123456789ab", true},
		{"a box's refusal, no label", box, 503, []string{"resident-backoff"}, "", true},
		{"a box as the turned-off page", box, 503, []string{turnedOffAnswer}, "0123456789ab", false},
		{"a box as the turned-off page, spaced", box, 503, []string{" " + turnedOffAnswer}, "0123456789ab", false},
		{"a box as the turned-off page, second", box, 503, []string{"resident-backoff", turnedOffAnswer}, "0123456789ab", false},
		{"a box, not a 503", box, 200, []string{"resident-backoff"}, "0123456789ab", false},
		{"a box, a tag that is not one", box, 503, []string{"resident-backoff"}, "box-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: tc.status, Body: http.NoBody, Header: http.Header{answerHeader: tc.answer}}
			if tc.tag != "" {
				resp.Header.Set(boxTagHeader, tc.tag)
			}
			if err := tc.modify(resp); err != nil {
				t.Fatal(err)
			}
			if !tc.kept {
				wantUnsigned(t, tc.name, resp.Header)
				return
			}
			if got := resp.Header.Values(answerHeader); len(got) != 1 || got[0] != tc.answer[0] || resp.Header.Get(boxTagHeader) != tc.tag {
				t.Fatalf("%v, want the box's own name and tag", resp.Header)
			}
		})
	}
}

func TestDemoAPIDropsAppAnswers(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(signedApp))
	t.Cleanup(app.Close)
	u, err := url.Parse(app.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := newDemoAPIProxy(&httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(u) }}, "v1")
	// Behind the writer serveDemoAPIAlias gives it.
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(&demoAPIResponseWriter{ResponseWriter: w, header: make(http.Header)}, r)
	}))
	t.Cleanup(front.Close)
	req, err := http.NewRequest(http.MethodGet, front.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	early := 0
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(_ int, h textproto.MIMEHeader) error {
			early++
			wantUnsigned(t, "demo API 103", http.Header(h))
			return nil
		},
	}))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if early != 1 {
		t.Fatalf("%d 1xx responses, want the app's 103", early)
	}
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("X-App") != "kept" || resp.Header.Get("X-Carlos-Version") != "v1" {
		t.Fatalf("%d %v, want the app's 503 with the edge's version", resp.StatusCode, resp.Header)
	}
	wantUnsigned(t, "demo API", resp.Header)
	wantUnsigned(t, "demo API trailers", resp.Trailer)
}
