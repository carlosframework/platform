package main

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubRT struct {
	got []http.Header
}

func (s *stubRT) RoundTrip(req *http.Request) (*http.Response, error) {
	s.got = append(s.got, req.Header.Clone())
	h := http.Header{}
	h.Add("X-Carlos-Plan-Warning", "this account has used 4 of 5 apps and instances")
	return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

func TestPlanWarningTransportPrintsOnce(t *testing.T) {
	var out bytes.Buffer
	stub := &stubRT{}
	tr := &planWarningTransport{base: stub, out: &out}
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodGet, "http://console.example/api/cli/apps", nil)
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if got := out.String(); got != "warning: this account has used 4 of 5 apps and instances\n" {
		t.Fatalf("printed %q, want the warning once", got)
	}
	for _, h := range stub.got {
		if h.Get("X-Carlos-Plan-Warnings") != "1" {
			t.Fatalf("request did not declare that this CLI prints warnings: %v", h)
		}
	}
}

// Finding 5: the upload and stream clients carry the warning transport too.
func TestUploadAndStreamClientsPrintWarnings(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("X-Carlos-Plan-Warnings"))
		w.Header().Add("X-Carlos-Plan-Warning", "this account has used "+r.URL.Path)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	var out bytes.Buffer
	c := newConsoleClient(srv.URL, "tok")
	c.warn.out = &out
	if _, _, err := c.doMultipart(context.Background(), "/up", func(*multipart.Writer) error { return nil }); err != nil {
		t.Fatal(err)
	}
	res, err := c.doStream(context.Background(), http.MethodGet, "/down", nil, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := out.String(); !strings.Contains(got, "used /up") || !strings.Contains(got, "used /down") {
		t.Fatalf("printed %q, want both warnings", got)
	}
	for _, h := range seen {
		if h != "1" {
			t.Fatalf("a request did not declare that this CLI prints warnings: %q", seen)
		}
	}
}
