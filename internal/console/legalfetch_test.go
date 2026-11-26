package console

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// legalTestClient is the legal client with loopback allowed and srv's
// certificate trusted, so a test server on 127.0.0.1 can answer.
func legalTestClient(srv *httptest.Server) *http.Client {
	c := newGuardedHTTPClient(allowLoopback, 10*time.Second)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	c.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool}
	return c
}

func TestFetchLegalTextRefusesHTTP(t *testing.T) {
	srv, n := countingServer(t, nil)
	_, err := fetchLegalText(context.Background(), legalTestClient(srv), strings.Replace(srv.URL, "https://", "http://", 1))
	if err == nil || err.Error() != "not https" {
		t.Fatalf("err = %v, want not https", err)
	}
	if n.Load() != 0 {
		t.Fatal("server was dialled")
	}
}

func TestFetchLegalTextRefusesPrivate(t *testing.T) {
	srv, n := countingServer(t, nil)
	c := newGuardedHTTPClient(refusedAddr, 10*time.Second)
	_, err := fetchLegalText(context.Background(), c, srv.URL)
	if err == nil || err.Error() != "refused address" {
		t.Fatalf("err = %v, want refused address", err)
	}
	if n.Load() != 0 {
		t.Fatal("server was reached")
	}
}

func TestFetchLegalTextOK(t *testing.T) {
	srv, _ := countingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<p>x</p>")) })
	b, err := fetchLegalText(context.Background(), legalTestClient(srv), srv.URL)
	if err != nil || string(b) != "<p>x</p>" {
		t.Fatalf("got %q, %v", b, err)
	}
}

func TestFetchLegalTextNoRedirect(t *testing.T) {
	srv, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	_, err := fetchLegalText(context.Background(), legalTestClient(srv), srv.URL)
	if err == nil || err.Error() != "status 302" {
		t.Fatalf("err = %v, want status 302", err)
	}
}

func TestFetchLegalTextStatus(t *testing.T) {
	srv, _ := countingServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
	_, err := fetchLegalText(context.Background(), legalTestClient(srv), srv.URL)
	if err == nil || err.Error() != "status 404" {
		t.Fatalf("err = %v, want status 404", err)
	}
}

func TestFetchLegalTextTooLarge(t *testing.T) {
	for _, tc := range []struct {
		size int
		ok   bool
	}{{legalFetchMax, true}, {legalFetchMax + 1, false}} {
		body := []byte(strings.Repeat("a", tc.size))
		srv, _ := countingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
		got, err := fetchLegalText(context.Background(), legalTestClient(srv), srv.URL)
		if tc.ok && (err != nil || len(got) != tc.size) {
			t.Fatalf("size %d: %d bytes, %v", tc.size, len(got), err)
		}
		if !tc.ok && (err == nil || err.Error() != "too large") {
			t.Fatalf("size %d: err = %v, want too large", tc.size, err)
		}
	}
}

func TestFetchLegalTextTimeout(t *testing.T) {
	srv, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := fetchLegalText(ctx, legalTestClient(srv), srv.URL)
	if err == nil || err.Error() != "timeout" {
		t.Fatalf("err = %v, want timeout", err)
	}
}

func TestFetchLegalTextErrorsHideURL(t *testing.T) {
	_, err := fetchLegalText(context.Background(), newGuardedHTTPClient(refusedAddr, time.Second), "https://secret.invalid:1/path?token=abc")
	if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "token") {
		t.Fatalf("err = %v", err)
	}
}

func TestCanonicalAgreementAccepts(t *testing.T) {
	ok := []string{
		`<section><h2>Terms &amp; scope</h2><p>Read the <a href="/terms/">terms</a> and <a href="https://example.com/x">more</a>, <strong>now</strong> <em>ok</em>.<br>line<br/>two</p>` + "\n" +
			`<ul><li>one</li></ul><ol><li><a>bare</a></li></ol><h3>Sub</h3></section>`,
		"",
		`<p>a<br>b</p><p>a<br/>b</p>`,
		`<section><h2><em>a</em></h2><ul><li><a href="/x"><strong>b</strong></a></li></ul></section>`,
	}
	for _, s := range ok {
		if err := canonicalAgreement([]byte(s)); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func TestCanonicalAgreementRefuses(t *testing.T) {
	for _, c := range []struct{ in, names string }{
		{`<script>x</script>`, "element <script>"},
		{`<p onclick="x">t</p>`, "attribute onclick on <p>"},
		{`<a href="javascript:x">t</a>`, "link javascript:"},
		{`<!-- c -->`, "comment"},
		{`<img src="x">`, "element <img>"},
		{`<a href="http://x">t</a>`, "link http://x"},
		{`<a href="//x/y">t</a>`, "link //x/y"},
		{`<a href="/x" target="_blank">t</a>`, "attribute target on <a>"},
		{`<!doctype html><p>t</p>`, "doctype"},
		{`<p class="x">t</p>`, "attribute class on <p>"},
		{`<a href="mailto:x@y">t</a>`, "link mailto:"},
		{`<p>a</p><style>p{}</style>`, "element <style>"},
		{`<p>x</p><img src=x onerror=y`, "unclosed tag"},
		{`<p>x</p><a href="/x" onclick=`, "unclosed tag"},
		{`<p>x</p><a href="/x`, "unclosed tag"},
		{`<p>x</p><scr`, "unclosed tag"},
		{`<p>Terms</p><script `, "unclosed tag"},
		{`<a href="https://x">open`, "unclosed <a>"},
		{`<p>x</p></section>`, "unbalanced </section>"},
		{`<p><em>x</p></em>`, "unbalanced </p>"},
		{`<p>a</br>b</p>`, "unbalanced </br>"},
		{"<a href=\"/\u202ex\">t</a>", "link /?x"},
		{`<p>x</p><`, "unclosed tag"},
		{`<p>x</p></`, "unclosed tag"},
		{"<p a\u202eb=\"x\">t</p>", "attribute a?b on <p>"},
	} {
		err := canonicalAgreement([]byte(c.in))
		if err == nil {
			t.Errorf("%q accepted", c.in)
			continue
		}
		if !strings.Contains(err.Error(), c.names) {
			t.Errorf("%q: %q does not name %q", c.in, err, c.names)
		}
	}
}

// A fetch cancelled by its caller (the operator's request went away) is its
// own category, not a connection failure.
func TestFetchLegalTextCancelled(t *testing.T) {
	srv, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := fetchLegalText(ctx, legalTestClient(srv), srv.URL)
	if err == nil || err.Error() != "cancelled" {
		t.Fatalf("err = %v, want cancelled", err)
	}

	// Cancelled mid-request, once the server has the request.
	arrived := make(chan struct{})
	srv2, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() { <-arrived; cancel2() }()
	_, err = fetchLegalText(ctx2, legalTestClient(srv2), srv2.URL)
	if err == nil || err.Error() != "cancelled" {
		t.Fatalf("mid-request err = %v, want cancelled", err)
	}
}

// legalFetchErr's categories, for the errors a client returns.
func TestFetchLegalErrCategories(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&url.Error{Op: "Get", URL: "https://x", Err: context.Canceled}, "cancelled"},
		{&url.Error{Op: "Get", URL: "https://x", Err: context.DeadlineExceeded}, "timeout"},
		{&url.Error{Op: "Get", URL: "https://x", Err: errRefusedAddr}, "refused address"},
		{&url.Error{Op: "Get", URL: "https://x", Err: errors.New("connection reset")}, "connect failed"},
	} {
		if got := legalFetchErr(tc.err).Error(); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}
