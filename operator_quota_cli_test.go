package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// operatorConsole answers one path with reply and keeps the last body.
func operatorConsole(t *testing.T, path string, status int, reply string) (*apiSession, *map[string]any) {
	t.Helper()
	got := &map[string]any{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			*got = map[string]any{}
			if err := json.Unmarshal(b, got); err != nil {
				t.Error(err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	t.Cleanup(ts.Close)
	return &apiSession{c: newConsoleClient(ts.URL, "cli-token"), console: ts.URL, address: "ops@example.com"}, got
}

func TestEmailCapSaysWhoWasTold(t *testing.T) {
	sess, got := operatorConsole(t, "/api/cli/apps/bac/shop/email/pause", 200,
		`{"app":"shop","daily_cap":2000,"active":true,"notice":{"emailed":["ann@example.com"]}}`)
	var out bytes.Buffer
	if err := setEmailCap(t.Context(), sess, apiAcct{Seg: "bac"}, "shop", emailCapRequest{DailyCap: 2000}, false, &out); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || (*got)["daily_cap"] != float64(2000) {
		t.Errorf("request = %v, want the cap alone", *got)
	}
	for _, want := range []string{"shop can now send 2000 emails a day", "emailed ann@example.com"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q missing from:\n%s", want, out.String())
		}
	}
}

// --no-notify travels in the query: a console from before the email refuses
// a body field it does not know, and must still make the change.
func TestNoNotifyLeavesTheBodyAlone(t *testing.T) {
	var uris, bodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		uris, bodies = append(uris, r.URL.RequestURI()), append(bodies, string(b))
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"app":"shop","account":"bac"}`)
	}))
	t.Cleanup(ts.Close)
	sess := &apiSession{c: newConsoleClient(ts.URL, "cli-token"), console: ts.URL, address: "ops@example.com"}
	for _, quiet := range []bool{false, true} {
		if err := setEmailCap(t.Context(), sess, apiAcct{Seg: "bac", Exact: true}, "shop", emailCapRequest{DailyCap: 9}, quiet, io.Discard); err != nil {
			t.Fatal(err)
		}
		args := []string{"--account", "bac", "--set", "personal", "--reason", "r"}
		if quiet {
			args = append(args, "--no-notify")
		}
		if err := runAccountsPlanWithSession(t.Context(), sess, args, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"/api/cli/apps/bac/shop/email/pause?exact=sqid", "/api/cli/accounts/bac/plan",
		"/api/cli/apps/bac/shop/email/pause?notify=false&exact=sqid", "/api/cli/accounts/bac/plan?notify=false",
	}
	if !slices.Equal(uris, want) {
		t.Errorf("requests = %q, want %q", uris, want)
	}
	if bodies[0] != bodies[2] || bodies[1] != bodies[3] {
		t.Errorf("--no-notify changed a body: %q", bodies)
	}
}

// A blank account must never fall through to the operator's own, and a stray
// word must not hide the flags after it.
func TestEmailCapRefusesWhatItWouldMisread(t *testing.T) {
	base := []string{"--app", "shop", "--to", "9"}
	for want, args := range map[string][]string{
		"usage":               append(slices.Clone(base), "--account-id", "  "),
		"unexpected argument": append(slices.Clone(base), "--account-id", "bac", "please", "--no-notify"),
	} {
		if err := runEmailCap(args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q = %v, want %q", args, err, want)
		}
	}
}

func TestAccountsFind(t *testing.T) {
	const path = "/api/cli/ops/people/ann@example.com"
	sess, _ := operatorConsole(t, path, 200,
		`{"address":"ann@example.com","accounts":[{"account":"bac","name":"acme","role":"owner","plan":"personal","apps":["blog","shop"]}]}`)
	var out bytes.Buffer
	if err := accountsFind(t.Context(), sess, []string{"ann@example.com"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"acme", "bac", "owner", "personal", "blog, shop"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q missing from:\n%s", want, out.String())
		}
	}
	sess, _ = operatorConsole(t, path, 404, `{"error":"x","code":"no_person"}`)
	if err := accountsFind(t.Context(), sess, []string{"ann@example.com"}, io.Discard); err == nil || !strings.Contains(err.Error(), "nobody has signed in as ann@example.com") {
		t.Errorf("err = %v", err)
	}
	if err := accountsFind(t.Context(), sess, []string{"ann"}, io.Discard); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("a name = %v, want the usage", err)
	}
}
