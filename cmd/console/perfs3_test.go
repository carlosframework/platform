package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/perf"
)

// The store serve() hands the console times and counts every S3 HTTP
// request: in the measured request that made it, or in the background
// counts when no request owns the context. The far end is an in-process
// S3 fake; the store is the real one openStore builds.
func TestOpenStoreTimesS3Requests(t *testing.T) {
	var seen atomic.Int64
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` +
			`<Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message><Key>k</Key></Error>`))
	}))
	defer s3.Close()
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "b")
	t.Setenv("CARLOS_S3_ENDPOINT", s3.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "x")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "y")
	t.Setenv("AWS_REGION", "us-east-1")

	rec := new(perf.Recorder)
	st := openStore(rec)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, r *http.Request) {
		_, _, _ = st.Get(r.Context(), "k")
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(perf.Middleware(rec, perf.Options{})(mux))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/page")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Server-Timing"); !strings.Contains(got, "s3;dur=") {
		t.Errorf("Server-Timing = %q, want an s3 span", got)
	}
	if n := seen.Load(); n != 1 {
		t.Errorf("the S3 fake saw %d requests, want 1", n)
	}
	samples := rec.Snapshot()
	if len(samples) != 1 {
		t.Fatalf("recorded %d samples, want 1", len(samples))
	}
	if got := samples[0].Calls["s3"]; got != 1 {
		t.Errorf("sample Calls[s3] = %d, want 1 (calls %v)", got, samples[0].Calls)
	}

	_, _, _ = st.Get(context.Background(), "k")
	if got := rec.Background()["s3"]; got != 1 {
		t.Errorf("Background()[s3] = %d after one unowned Get, want 1", got)
	}
}
