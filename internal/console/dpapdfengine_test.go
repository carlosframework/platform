package console

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPDFFromHTMLRequestShape(t *testing.T) {
	want := []byte("%PDF-1.7 exact")
	var gotPath, gotMethod string
	files := map[string]string{}
	fields := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse: %v", err)
			return
		}
		for name, hs := range r.MultipartForm.File {
			if name != "files" {
				t.Errorf("unexpected file field %q", name)
			}
			for _, h := range hs {
				f, _ := h.Open()
				b, _ := io.ReadAll(f)
				f.Close()
				files[h.Filename] = string(b)
			}
		}
		for k, v := range r.MultipartForm.Value {
			fields[k] = v[0]
		}
		_, _ = w.Write(want)
	}))
	defer srv.Close()
	for _, base := range []string{srv.URL, srv.URL + "/"} {
		clear(files)
		clear(fields)
		gotPath, gotMethod = "", ""
		got, err := pdfFromHTML(t.Context(), srv.Client(), base, []byte("IDX"), []byte("HDR"), []byte("FTR"))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("got %q, %v", got, err)
		}
		if gotMethod != http.MethodPost || gotPath != "/forms/chromium/convert/html" {
			t.Fatalf("request %s %s", gotMethod, gotPath)
		}
		if len(files) != 3 || files["index.html"] != "IDX" || files["header.html"] != "HDR" || files["footer.html"] != "FTR" {
			t.Fatalf("files %v", files)
		}
		wantFields := map[string]string{"paperWidth": "8.27", "paperHeight": "11.7", "marginTop": "1", "marginBottom": "1", "marginLeft": "0.8", "marginRight": "0.8", "printBackground": "true"}
		if len(fields) != len(wantFields) {
			t.Fatalf("fields %v", fields)
		}
		for k, v := range wantFields {
			if fields[k] != v {
				t.Fatalf("field %s = %q, want %q", k, fields[k], v)
			}
		}
	}
}

func TestPDFFromHTMLErrors(t *testing.T) {
	old := dpaPDFDeadline
	dpaPDFDeadline = 200 * time.Millisecond
	defer func() { dpaPDFDeadline = old }()
	stall := make(chan struct{})
	t.Cleanup(func() { close(stall) })
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"500", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			_, _ = w.Write([]byte("secret body"))
		}, "engine status 500"},
		{"too large", func(w http.ResponseWriter, r *http.Request) {
			b := append([]byte("%PDF-"), make([]byte, dpaPDFMax+1-5)...)
			_, _ = w.Write(b)
		}, "too large"},
		{"not a pdf", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) }, "not a pdf"},
		{"stalled", func(w http.ResponseWriter, r *http.Request) {
			// Drain the body so the server notices the client hanging up.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-stall:
			case <-time.After(5 * time.Second):
			case <-r.Context().Done():
			}
		}, "timeout"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(c.handler)
			defer srv.Close()
			start := time.Now()
			got, err := pdfFromHTML(t.Context(), srv.Client(), srv.URL, []byte("i"), []byte("h"), []byte("f"))
			if err == nil || got != nil || err.Error() != c.want {
				t.Fatalf("got %d bytes, err %v; want %q", len(got), err, c.want)
			}
			if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("error leaks: %v", err)
			}
			if time.Since(start) > 5*time.Second {
				t.Fatal("deadline not applied")
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL
		srv.Close()
		_, err := pdfFromHTML(t.Context(), http.DefaultClient, url, nil, nil, nil)
		if err == nil || err.Error() != "engine unreachable" {
			t.Fatalf("err %v", err)
		}
	})
}
