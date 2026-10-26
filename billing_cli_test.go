package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBillingCLIProblemsAndClose(t *testing.T) {
	var paths []string
	var closeBody map[string]string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet:
			io.WriteString(w, `[{"id":7,"account":"bab","subscription":"sub_1","reason":"unrecognised","detail":"price x is not in the price map","opened_at":"2026-10-25T12:00:00Z"}]`)
		case r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&closeBody)
			io.WriteString(w, `{"id":7,"account":"bab","subscription":"sub_1","reason":"unrecognised","detail":"","opened_at":"2026-10-25T12:00:00Z","closed_at":"2026-10-25T13:00:00Z","closed_by":"ops@example.com","note":"refunded"}`)
		}
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	var out bytes.Buffer
	if err := runBillingWithSession(context.Background(), s, []string{"problems"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"7", "bab", "unrecognised", "sub_1", "2026-10-25 12:00", "price x is not in the price map"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("problems output lacks %q:\n%s", want, out.String())
		}
	}
	if err := runBillingWithSession(context.Background(), s, []string{"problems", "-all"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runBillingWithSession(context.Background(), s, []string{"close", "-id", "7", "-note", "refunded"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /api/cli/billing/problems", "GET /api/cli/billing/problems?all=1", "POST /api/cli/billing/problems/7/close"}
	if strings.Join(paths, "|") != strings.Join(want, "|") {
		t.Fatalf("paths %v, want %v", paths, want)
	}
	if closeBody["note"] != "refunded" {
		t.Fatalf("close body %v", closeBody)
	}

	hits := len(paths)
	err := runBillingWithSession(context.Background(), s, []string{"close", "-id", "7"}, io.Discard)
	if err == nil || err.Error() != cliBillingCopyNoteRequired {
		t.Fatalf("missing -note: %v, want %q", err, cliBillingCopyNoteRequired)
	}
	if err := runBillingWithSession(context.Background(), s, []string{"close", "-note", "x"}, io.Discard); err == nil {
		t.Fatal("missing -id accepted")
	}
	if len(paths) != hits {
		t.Fatal("a refused command reached the console")
	}
}

func TestBillingCLINoProblems(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[]`) }))
	defer ts.Close()
	var out bytes.Buffer
	if err := runBillingWithSession(context.Background(), newTestSession(ts.URL), []string{"problems"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), cliBillingCopyNoProblems) {
		t.Fatalf("output %q", out.String())
	}
}
