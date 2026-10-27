package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

func TestBillingCLIHouse(t *testing.T) {
	var paths []string
	var bodies []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		io.WriteString(w, `{"account":"bab","house":`+map[bool]string{true: "true", false: "false"}[b["on"] == true]+`}`)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	var out bytes.Buffer
	if err := runBillingWithSession(context.Background(), s, []string{"house", "-account", "bab", "-on", "-note", "founders"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(cliBillingCopyHouseOn, "bab"); !strings.Contains(out.String(), want) {
		t.Fatalf("on output %q lacks %q", out.String(), want)
	}
	out.Reset()
	if err := runBillingWithSession(context.Background(), s, []string{"house", "-account", "bab", "-off", "-note", "paying now"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(cliBillingCopyHouseOff, "bab"); !strings.Contains(out.String(), want) {
		t.Fatalf("off output %q lacks %q", out.String(), want)
	}
	if strings.Join(paths, "|") != "POST /api/cli/billing/house|POST /api/cli/billing/house" {
		t.Fatalf("paths %v", paths)
	}
	if bodies[0]["on"] != true || bodies[0]["account"] != "bab" || bodies[0]["note"] != "founders" || bodies[1]["on"] != false {
		t.Fatalf("bodies %v", bodies)
	}

	// Neither flag, both flags, no account and no note are usage errors that
	// never reach the console.
	hits := len(paths)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"house", "-account", "bab", "-note", "x"}, cliBillingCopyHouseOnOff},
		{[]string{"house", "-account", "bab", "-on", "-off", "-note", "x"}, cliBillingCopyHouseOnOff},
		{[]string{"house", "-on", "-note", "x"}, cliBillingCopyHouseAccount},
		{[]string{"house", "-account", "bab", "-on"}, cliBillingCopyHouseNoteRequired},
	} {
		err := runBillingWithSession(context.Background(), s, c.args, io.Discard)
		if err == nil || err.Error() != c.want {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
	if len(paths) != hits {
		t.Fatal("a refused command reached the console")
	}
}
