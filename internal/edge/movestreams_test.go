package edge

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// The tenant proxies' hook marks a stream from its head and nothing else,
// and never changes the response: the body the proxy reads is the one
// responseModifier left, wrapper for wrapper.
func TestClassifyMoveStreamsMarksStreamsOnly(t *testing.T) {
	e := &Edge{appsDomain: "example.com"}
	rt := registry.Route{Host: "shop.example.com"}
	hook := classifyMoveStreams(e.responseModifier(rt))
	for _, c := range []struct {
		status  int
		ct, enc string
		stream  bool
	}{
		{http.StatusOK, "text/event-stream; charset=utf-8", "", true},
		{http.StatusOK, "text/event-stream", "gzip", true},
		{http.StatusSwitchingProtocols, "", "", true},
		{http.StatusOK, "text/html", "", false},
		{http.StatusOK, "application/json", "gzip", false},
	} {
		mk := func(r *http.Request) *http.Response {
			resp := &http.Response{StatusCode: c.status, Header: http.Header{}, Trailer: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader("data: x\n\n"))}
			if c.ct != "" {
				resp.Header.Set("Content-Type", c.ct)
			}
			if c.enc != "" {
				resp.Header.Set("Content-Encoding", c.enc)
			}
			return resp
		}
		r, s := WithStreamEnd(httptest.NewRequest(http.MethodGet, "https://shop.example.com/", nil))
		resp := mk(r)
		if err := hook(resp); err != nil {
			t.Fatal(err)
		}
		plain := mk(httptest.NewRequest(http.MethodGet, "https://shop.example.com/", nil))
		if err := e.responseModifier(rt)(plain); err != nil {
			t.Fatal(err)
		}
		if got, want := fmt.Sprintf("%T", resp.Body), fmt.Sprintf("%T", plain.Body); got != want {
			t.Errorf("%d %q: body %s, want responseModifier's own %s: the move hook wrapped it", c.status, c.ct, got, want)
		}
		if s.Stream() != c.stream {
			t.Errorf("%d %q %q: stream %v, want %v", c.status, c.ct, c.enc, s.Stream(), c.stream)
		}
		s.End()
		if cut := r.Context().Err() != nil; cut != c.stream {
			t.Errorf("%d %q %q: cut %v by End, want %v", c.status, c.ct, c.enc, cut, c.stream)
		}
	}
	// A stream marked after End (it opened mid-move) is cut at once.
	r, s := WithStreamEnd(httptest.NewRequest(http.MethodGet, "https://shop.example.com/", nil))
	s.End()
	if r.Context().Err() != nil {
		t.Fatal("End cut a request before its head said it is a stream")
	}
	hook(&http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Request: r, Body: http.NoBody})
	if r.Context().Err() == nil {
		t.Fatal("a stream classified after End was not cut")
	}
}

// Astra round 2's guard, kept as a test: through the real responseModifier,
// http.Transport and httputil.ReverseProxy, an SSE response whose trailers
// (announced and unannounced platform trailers, and a wide-domain
// Set-Cookie) arrive as a move cuts it. No platform trailer and no
// unscoped cookie may reach the client, whatever the order. Run with -race.
func TestMoveCutKeepsTheTrailerScrubs(t *testing.T) {
	for i := 0; i < 30; i++ {
		moveCutTrailerRound(t, i%3)
	}
}

func moveCutTrailerRound(t *testing.T, delay int) {
	t.Helper()
	cut := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Trailer", holderHeader+", X-App")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: x\n\n")
		w.(http.Flusher).Flush()
		<-cut
		time.Sleep(time.Duration(delay) * time.Millisecond)
		w.Header().Set(holderHeader, "forged")
		w.Header().Set("X-App", "kept")
		w.Header().Set(http.TrailerPrefix+HandoverHeader, "1")
		w.Header().Set(http.TrailerPrefix+"Carlos-Cache", "hit")
		w.Header().Set(http.TrailerPrefix+"Set-Cookie", "sid=forged; Domain=example.com")
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	e := &Edge{appsDomain: "example.com"}
	proxy := &httputil.ReverseProxy{
		Rewrite:        func(pr *httputil.ProxyRequest) { pr.SetURL(u) },
		ModifyResponse: classifyMoveStreams(e.responseModifier(registry.Route{Host: "shop.example.com"})),
		ErrorLog:       nil,
	}
	ends := make(chan *StreamEnd, 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, s := WithStreamEnd(r)
		ends <- s
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()
	resp, err := http.Get(front.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if line, err := br.ReadString('\n'); err != nil || line != "data: x\n" {
		t.Fatalf("first line %q %v", line, err)
	}
	s := <-ends
	close(cut) // the app sends its trailers now
	s.End()    // and the move cuts the stream
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, br); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the cut stream did not end")
	}
	for _, h := range []http.Header{resp.Header, resp.Trailer} {
		for _, k := range []string{holderHeader, HandoverHeader, "Carlos-Cache"} {
			if v := h.Get(k); v != "" {
				t.Fatalf("platform trailer %s = %q reached the client", k, v)
			}
		}
		for _, c := range h.Values("Set-Cookie") {
			if strings.Contains(strings.ToLower(c), "domain=example.com") {
				t.Fatalf("an unscoped cookie reached the client: %q", c)
			}
		}
	}
}
