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

// TestStoreUploadsVerbs: each leaf calls its door with the body the console
// reads, and prints the copy deck's lines exactly (`carlos store uploads`).
func TestStoreUploadsVerbs(t *testing.T) {
	var calls []string
	answer := `{"enabled":true,"origins":["https://shop.example.com","https://www.shop.example.com"],"bucket_matches":true,"mismatch":""}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		if r.Method == http.MethodPost && strings.Contains(string(b), `"enabled":false`) {
			io.WriteString(w, `{"enabled":false,"origins":[],"bucket_matches":true,"mismatch":""}`)
			return
		}
		io.WriteString(w, answer)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	a := apiAcct{Seg: "bab"}
	run := func(verb string, origins ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runStoreUploadsWith(context.Background(), s, a, "shop", verb, origins, &out); err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return out.String()
	}

	// enable with no --origin: the app's hostnames, and the note.
	got := run("enable")
	want := "uploads  on\n" +
		"origins  https://shop.example.com, https://www.shop.example.com\n" +
		"note     these are the app's hostnames today. run enable again for new ones\n" +
		"rules    in place\n"
	if got != want {
		t.Fatalf("enable:\n%s\nwant:\n%s", got, want)
	}
	// enable with origins: no note.
	answer = `{"enabled":true,"origins":["http://localhost:3000","https://shop.example.com"],"bucket_matches":true,"mismatch":""}`
	if got := run("enable", "https://shop.example.com", " http://localhost:3000"); got != "uploads  on\norigins  http://localhost:3000, https://shop.example.com\nrules    in place\n" {
		t.Fatalf("enable --origin:\n%s", got)
	}
	// status, with each rules line.
	answer = `{"enabled":true,"origins":["https://shop.example.com"],"bucket_matches":false,"mismatch":"cors"}`
	if got := run("status"); got != "uploads  on\norigins  https://shop.example.com\nrules    changed: the CORS rule is not the one this platform wrote\n" {
		t.Fatalf("status cors:\n%s", got)
	}
	answer = `{"enabled":true,"origins":["https://shop.example.com"],"bucket_matches":false,"mismatch":"lifecycle"}`
	if got := run("status"); got != "uploads  on\norigins  https://shop.example.com\nrules    changed: the multipart cleanup rule is not the one this platform wrote\n" {
		t.Fatalf("status lifecycle:\n%s", got)
	}
	answer = `{"enabled":false,"origins":[],"bucket_matches":false,"mismatch":"cors"}`
	if got := run("status"); got != "uploads  off\nrules    changed: the CORS rule is not the one this platform wrote\n" {
		t.Fatalf("status off with a rule left:\n%s", got)
	}
	answer = `{"enabled":false,"origins":[],"bucket_matches":true,"mismatch":""}`
	if got := run("status"); got != "uploads  off\n" {
		t.Fatalf("status off:\n%s", got)
	}
	if got := run("disable"); got != "uploads  off\n" {
		t.Fatalf("disable:\n%s", got)
	}

	wantCalls := []string{
		`POST /api/cli/apps/bab/shop/store/uploads {"enabled":true}`,
		`POST /api/cli/apps/bab/shop/store/uploads {"enabled":true,"origins":["https://shop.example.com","http://localhost:3000"]}`,
		`GET /api/cli/apps/bab/shop/store/uploads `,
		`GET /api/cli/apps/bab/shop/store/uploads `,
		`GET /api/cli/apps/bab/shop/store/uploads `,
		`GET /api/cli/apps/bab/shop/store/uploads `,
		`POST /api/cli/apps/bab/shop/store/uploads {"enabled":false}`,
	}
	if strings.Join(calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(wantCalls, "\n"))
	}
}

// A refusal is the console's sentence, unchanged.
func TestStoreUploadsRefusalIsTheConsolesSentence(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"code": "no_hosts", "error": "this app has no ready platform hostname yet. name the origins with --origin"})
	}))
	defer ts.Close()
	var out bytes.Buffer
	err := runStoreUploadsWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "enable", nil, &out)
	if err == nil || err.Error() != "this app has no ready platform hostname yet. name the origins with --origin" || out.Len() != 0 {
		t.Fatalf("err = %v, out %q", err, out.String())
	}
}

// A refused disable (a rule this platform did not write is on the bucket)
// never prints `uploads  off`: the door did not disable anything.
func TestStoreUploadsRefusedDisablePrintsNothing(t *testing.T) {
	const msg = "this store cannot be used for conversion or browser uploads: its bucket has a CORS rule this platform did not write. ask this deployment's operator to fix that, then try again"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"code": "store_unverified", "error": msg})
	}))
	defer ts.Close()
	var out bytes.Buffer
	err := runStoreUploadsWith(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "disable", nil, &out)
	if err == nil || err.Error() != msg || out.Len() != 0 {
		t.Fatalf("err = %v, out %q", err, out.String())
	}
}

// Every text the verb prints or offers comes from a deck row.
func TestStoreUploadsCopyRowsExist(t *testing.T) {
	for _, key := range []string{"cli.uploads.usage", "cli.uploads.usage_enable", "cli.uploads.usage_status",
		"cli.uploads.usage_disable", "cli.uploads.usage_verb", "cli.uploads.flags", "cli.uploads.flag_app",
		"cli.uploads.flag_origin", "cli.uploads.unreadable", "cli.uploads.store_usage", "docs.cli.store_uploads"} {
		if storeUploadsText(key) == "" {
			t.Errorf("no text for %s", key)
		}
	}
	if !strings.Contains(storeUsage, storeUploadsText("cli.uploads.store_usage")) {
		t.Fatal("carlos store's usage lacks the uploads entry")
	}
}
