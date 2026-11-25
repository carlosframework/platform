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
	"time"
)

func TestStoreCredentialFlags(t *testing.T) {
	for _, tc := range []struct {
		write, revoke bool
		prefix        string
		ttl           time.Duration
		want          string // "" ok, else a fragment of the refusal
	}{
		{true, false, "recordings/", 4 * time.Hour, ""},
		{false, true, "", 0, ""},
		{false, false, "", 0, "--write or --revoke"},
		{true, true, "recordings/", time.Hour, "--write or --revoke"},
		{false, true, "recordings/", 0, "takes no --prefix"},
		{true, false, "", time.Hour, "needs --prefix"},
		{true, false, "recordings/", 0, "needs --ttl"},
		{true, false, "recordings", time.Hour, "end it with /"},
		{true, false, "recordings/", 25 * time.Hour, "lifetime"},
	} {
		err := storeCredentialFlags(tc.write, tc.revoke, tc.prefix, tc.ttl)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("flags %+v: %v, want %q", tc, err, tc.want)
		}
	}
}

// The wire shape and both outputs. The human form leads with the expiry
// and the scope; --json is the console's answer, with S3Upload's names.
func TestStoreCredentialVerb(t *testing.T) {
	var calls []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		if strings.HasSuffix(r.URL.Path, "/revoke") {
			io.WriteString(w, `{"revoked_before":"2026-11-25T10:01:01Z"}`)
			return
		}
		io.WriteString(w, `{"access_key":"ASIAX","secret":"s3cr3t","session_token":"tok","region":"eu-west-1",`+
			`"bucket":"carlos-store-bab-shop","prefix":"recordings/","expires_at":"2026-11-25T14:00:00Z"}`)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	a := apiAcct{Seg: "bab"}
	ctx := context.Background()

	var c apiWriteCredential
	in := map[string]any{"access": "write", "prefix": "recordings/", "ttl_seconds": 14400}
	if err := s.storeCredentialCall(ctx, a, "shop", "", "/store/credentials", in, &c); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := printStoreCredential(&out, c, false, time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	want := "write credential  expires 2026-11-25 14:00 UTC (in 4h0m0s)\n" +
		"can do            upload under recordings/, nothing else\n" +
		"bucket            carlos-store-bab-shop\n" +
		"region            eu-west-1\n" +
		"access_key        ASIAX\n" +
		"secret            s3cr3t\n" +
		"session_token     tok\n"
	if out.String() != want {
		t.Fatalf("human output:\n%s\nwant:\n%s", out.String(), want)
	}
	out.Reset()
	if err := printStoreCredential(&out, c, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	var j map[string]any
	if err := json.Unmarshal(out.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"access_key", "secret", "session_token", "region", "bucket", "prefix", "expires_at"} {
		if _, ok := j[k]; !ok {
			t.Fatalf("--json has no %s: %s", k, out.String())
		}
	}

	var r apiWriteRevoke
	if err := s.storeCredentialCall(ctx, a, "shop", "live", "/store/credentials/revoke", struct{}{}, &r); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := printStoreRevoke(&out, r, false); err != nil {
		t.Fatal(err)
	}
	if want := "write credentials revoked\nissued before     2026-11-25 10:01:01 UTC\nnote              this can take a few minutes to reach every upload\n"; out.String() != want {
		t.Fatalf("revoke output:\n%s\nwant:\n%s", out.String(), want)
	}
	wantCalls := []string{
		`POST /api/cli/apps/bab/shop/store/credentials {"access":"write","prefix":"recordings/","ttl_seconds":14400}`,
		`POST /api/cli/apps/bab/shop/store/credentials/revoke?environment=live {}`,
	}
	if strings.Join(calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(wantCalls, "\n"))
	}
}

// A refusal is the console's sentence.
func TestStoreCredentialRefusalIsTheConsolesSentence(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":"this console release cannot issue write credentials yet","code":"write_credentials_not_released"}`)
	}))
	defer ts.Close()
	var c apiWriteCredential
	err := newTestSession(ts.URL).storeCredentialCall(context.Background(), apiAcct{Seg: "bab"}, "shop", "", "/store/credentials", struct{}{}, &c)
	if err == nil || !strings.Contains(err.Error(), "cannot issue write credentials yet") {
		t.Fatalf("err = %v", err)
	}
}

func TestStoreCredentialCopyRowsExist(t *testing.T) {
	for _, k := range []string{"usage", "store_usage", "flag_write", "flag_revoke", "flag_prefix", "flag_ttl", "flag_json", "flag_app",
		"need_one", "need_prefix", "need_ttl", "revoke_flags", "line_expires", "line_scope", "line_bucket", "line_region",
		"line_access_key", "line_secret", "line_token", "line_revoked", "line_revoked_at", "line_revoke_note", "unreadable"} {
		if storeCredentialText(k) == "" {
			t.Errorf("no copy for %s", k)
		}
	}
}
