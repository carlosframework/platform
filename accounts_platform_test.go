package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// platformGrantServer answers the grant doors with reply and records each
// request: its method and path, and its body.
func platformGrantServer(t *testing.T, reply any) (*httptest.Server, *[]string, *[]string) {
	t.Helper()
	var paths, bodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(ts.Close)
	return ts, &paths, &bodies
}

func platformDay(day int) *time.Time {
	t := time.Date(2026, time.November, day, 10, 4, 0, 0, time.UTC)
	return &t
}

// activeGrant is the Task 1 mock's grant: bcd, on, 3 of 50.
func activeGrant() platformGrantReply {
	return platformGrantReply{Account: "bcd", Platform: true, State: "active", Generation: 1, MaxCustomers: 50,
		Customers: 3, Plans: []string{"free", "personal"}, DefaultPlan: "free", Reason: "agreed by email",
		GrantedBy: "ops@example.com", GrantedAt: platformDay(19)}
}

func runPlatform(t *testing.T, ts *httptest.Server, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := runAccountsPlatformWithSession(context.Background(), newTestSession(ts.URL), args, &out); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

func TestAccountsPlatformShowPrintsTheGrant(t *testing.T) {
	ts, paths, _ := platformGrantServer(t, activeGrant())
	got := runPlatform(t, ts, "--account", "bcd")
	want := `bcd is a platform account
  status          on
  customers       3 of 50
  customer plans  free, personal
  default plan    free
  granted by      ops@example.com on 19 November 2026
  reason          agreed by email
`
	if got != want {
		t.Errorf("show:\n%s\nwant the Task 1 mock:\n%s", got, want)
	}
	if !reflect.DeepEqual(*paths, []string{"GET /api/cli/accounts/bcd/platform"}) {
		t.Fatalf("requests %v", *paths)
	}

	// Turned off: who turned it off and why, not who granted it.
	off := activeGrant()
	off.State, off.Generation = "revoked", 2
	off.RevokedBy, off.RevokeReason, off.RevokedAt = "ops@example.com", "contract ended", platformDay(20)
	ts, _, _ = platformGrantServer(t, off)
	got = runPlatform(t, ts, "--account", "bcd")
	want = `bcd is a platform account
  status          off
  customers       3 of 50
  customer plans  free, personal
  default plan    free
  turned off by   ops@example.com on 20 November 2026
  reason          contract ended
`
	if got != want {
		t.Errorf("show when off:\n%s\nwant the Task 1 mock:\n%s", got, want)
	}
}

// TestAccountsPlatformShowWithoutPlans: a grant on a console with no plan
// catalog has no plans, so it prints the Task 1 no-catalog mock, with no
// "customer plans" or "default plan" line (pre-flight C17).
func TestAccountsPlatformShowWithoutPlans(t *testing.T) {
	g := activeGrant()
	g.Plans, g.DefaultPlan = nil, ""
	ts, _, _ := platformGrantServer(t, g)
	got := runPlatform(t, ts, "--account", "bcd")
	want := `bcd is a platform account
  status          on
  customers       3 of 50
  granted by      ops@example.com on 19 November 2026
  reason          agreed by email
`
	if got != want {
		t.Errorf("show without plans:\n%s\nwant the Task 1 no-catalog mock:\n%s", got, want)
	}
}

func TestAccountsPlatformShowNotAPlatform(t *testing.T) {
	ts, _, _ := platformGrantServer(t, map[string]bool{"platform": false})
	got := runPlatform(t, ts, "--account", "bcd")
	if want := "bcd isn’t a platform account\n"; got != want || !strings.HasPrefix(cliPlatformCopyNotPlatform, "%s ") {
		t.Fatalf("show = %q, want %q", got, want)
	}
}

func TestAccountsPlatformGrantSendsTheGrant(t *testing.T) {
	ts, paths, bodies := platformGrantServer(t, activeGrant())
	got := runPlatform(t, ts, "--account", "bcd", "--grant", "--max-customers", "50", "--plans", "free, personal",
		"--default-plan", "free", "--reason", "r")
	var sent map[string]any
	if err := json.Unmarshal([]byte((*bodies)[0]), &sent); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"max_customers": float64(50), "plans": []any{"free", "personal"}, "default_plan": "free", "reason": "r"}
	if !reflect.DeepEqual(sent, want) {
		t.Fatalf("PUT body %v, want %v", sent, want)
	}
	if !reflect.DeepEqual(*paths, []string{"PUT /api/cli/accounts/bcd/platform"}) {
		t.Fatalf("requests %v", *paths)
	}
	if !strings.HasPrefix(got, "bcd is now a platform account\n  status          on\n") {
		t.Fatalf("grant output:\n%s", got)
	}

	// A grant on a console with no catalog sends no plans at all.
	ts, _, bodies = platformGrantServer(t, activeGrant())
	runPlatform(t, ts, "--account", "bcd", "--grant", "--max-customers", "50", "--reason", "r")
	if want := `{"max_customers":50,"reason":"r"}`; strings.TrimSpace((*bodies)[0]) != want {
		t.Fatalf("PUT body %s, want %s", (*bodies)[0], want)
	}

	off := activeGrant()
	off.State = "revoked"
	ts, paths, bodies = platformGrantServer(t, platformRevokeReply{platformGrantReply: off, CredentialsEnded: 2})
	got = runPlatform(t, ts, "--account", "bcd", "--revoke", "--reason", "contract ended")
	if want := "turned off platform access for bcd. credentials that stopped working: 2\n"; got != want {
		t.Fatalf("revoke output %q, want the Task 1 mock %q", got, want)
	}
	if !reflect.DeepEqual(*paths, []string{"POST /api/cli/accounts/bcd/platform/revoke"}) ||
		strings.TrimSpace((*bodies)[0]) != `{"reason":"contract ended"}` {
		t.Fatalf("revoke sent %v %v", *paths, *bodies)
	}
}

func TestAccountsPlatformFlagRefusals(t *testing.T) {
	hits := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer ts.Close()
	s := newTestSession(ts.URL)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--account", "bcd", "--grant", "--revoke", "--reason", "r"}, cliPlatformCopyGrantAndRevoke},
		{[]string{"--account", "bcd", "--plans", "free"}, cliPlatformCopyGrantFlagsAlone},
		{[]string{"--account", "bcd", "--max-customers", "5"}, cliPlatformCopyGrantFlagsAlone},
		{[]string{"--account", "bcd", "--revoke", "--default-plan", "free", "--reason", "r"}, cliPlatformCopyGrantFlagsAlone},
		{[]string{"--account", "bcd", "--grant", "--max-customers", "50"}, cliPlatformCopyReasonRequired},
		{[]string{"--account", "bcd", "--revoke", "--reason", "  "}, cliPlatformCopyReasonRequired},
		{[]string{"--account", "bcd", "--reason", "r"}, cliPlatformCopyReasonAlone},
		{[]string{"--grant", "--max-customers", "50", "--reason", "r"}, ""},
		{[]string{"--account", "bcd", "extra"}, ""},
	} {
		err := runAccountsPlatformWithSession(context.Background(), s, c.args, io.Discard)
		if err == nil || c.want != "" && err.Error() != c.want {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
	var help bytes.Buffer
	if err := runAccountsPlatformWithSession(context.Background(), s, []string{"--help"}, &help); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("--help: %v", err)
	}
	if hits != 0 {
		t.Fatalf("%d requests reached the console", hits)
	}
}

// TestAccountsPlatformNeedsConsoleIsAnError: in direct bucket mode the
// session refusal comes back as an error for the branch's OnError, never as
// an exit from inside the command.
func TestAccountsPlatformNeedsConsoleIsAnError(t *testing.T) {
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_SERVICE_TOKEN", "")
	err := runAccountsPlatformWithSession(context.Background(), nil, []string{"--account", "bcd"}, io.Discard)
	if want := fmt.Sprintf(cliPlatformCopyNeedsConsole, "accounts platform"); err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if err := runAccountsPlatform([]string{"-h"}); err != nil {
		t.Fatalf("-h = %v, want nil (usage is not an error)", err)
	}
}
