package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/updatewords"
)

func runAuthorize(t *testing.T, answer string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	prevOut, prevIn := stdout, authorizeInput
	stdout, authorizeInput = &out, strings.NewReader(answer)
	t.Cleanup(func() { stdout, authorizeInput = prevOut, prevIn })
	if err := runReleasesAuthorize(args); err != nil {
		t.Fatalf("releases authorize %v: %v", args, err)
	}
	return out.String()
}

func TestReleasesAuthorizeAsksThenSigns(t *testing.T) {
	s, pub := directDigestStore(t) // plan 1's helper: km v1 shipped and promoted to stable
	ctx := context.Background()
	if err := s.Delete(ctx, release.PromotionRecordKey("bab", "km", "v1")); err != nil {
		t.Fatal(err)
	}
	out := runAuthorize(t, "no\n", "--account-id", "bab", "km", "v1")
	if !strings.Contains(out, "linux-amd64") || !strings.Contains(out, updatewords.Text("settings.authorize.aborted")) {
		t.Fatalf("answering no:\n%s", out)
	}
	if _, err := release.ReadPromotionRecord(ctx, s, pub, "bab", "km", "v1"); err == nil {
		t.Fatal("answering no wrote a record")
	}
	runAuthorize(t, "yes\n", "--account-id", "bab", "--app", "km", "v1")
	if rec, err := release.ReadPromotionRecord(ctx, s, pub, "bab", "km", "v1"); err != nil || !rec.Authorized {
		t.Fatalf("answering yes: %+v, %v", rec, err)
	}
	out = runAuthorize(t, "", "--account-id", "bab", "--yes", "km", "v1")
	if !strings.Contains(out, "already") {
		t.Fatalf("a second authorize:\n%s", out)
	}
}

// unboundConsole is a console's unbound door for `releases authorize --all`
// (#1684): pages[app] is the pages it answers, in order, each keyed by the
// cursor it is the answer to. It records every request.
type unboundConsole struct {
	ts    *httptest.Server
	mu    sync.Mutex
	reqs  []unboundReq
	pages map[string]map[string]unboundTestPage // app -> after -> page
	// refuse429 is how many POSTs the write budget refuses before the
	// next one is served.
	refuse429 int
	// closed is apps whose door refuses, as a linked app's does.
	closed map[string]bool
}

type unboundReq struct {
	method, app, after string
	grants             []string
}

type unboundTestPage struct {
	lines []map[string]any
	next  string
}

func newUnboundConsole(t *testing.T, apps []string, pages map[string]map[string]unboundTestPage) *unboundConsole {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	uc := &unboundConsole{pages: pages}
	prefix := "/api/cli/apps/" + apiTestAccount + "/"
	uc.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cli/apps" {
			json.NewEncoder(w).Encode(map[string]any{"accounts": []map[string]any{
				{"sqid": "bab", "name": apiTestAccount, "role": "owner", "apps": apps},
			}})
			return
		}
		// Account-wide mode names the account by the sqid it resolved.
		path := strings.Replace(r.URL.Path, "/api/cli/apps/bab/", prefix, 1)
		app, ok := strings.CutSuffix(strings.TrimPrefix(path, prefix), "/releases/unbound")
		if !ok || !strings.HasPrefix(path, prefix) {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if l := r.URL.Query().Get("limit"); l != strconv.Itoa(unboundPageLimit) {
			t.Errorf("request %s %s asks for limit %q, want %d", r.Method, r.URL, l, unboundPageLimit)
		}
		req := unboundReq{method: r.Method, app: app, after: r.URL.Query().Get("after"), grants: r.URL.Query()["grant"]}
		if r.Method == http.MethodPost {
			var b struct {
				Grants []string `json:"grants"`
			}
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				t.Errorf("POST body: %v", err)
			}
			req.grants = b.Grants
		}
		if uc.closed[app] {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]string{"error": "this app is linked: its own deployment manages it"})
			return
		}
		uc.mu.Lock()
		uc.reqs = append(uc.reqs, req)
		refuse := r.Method == http.MethodPost && uc.refuse429 > 0
		if refuse {
			uc.refuse429--
		}
		uc.mu.Unlock()
		if refuse {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			json.NewEncoder(w).Encode(map[string]string{"error": "too many requests"})
			return
		}
		p, ok := uc.pages[app][req.after]
		if !ok {
			t.Errorf("no page for %s after %q", app, req.after)
		}
		lines := make([]map[string]any, 0, len(p.lines))
		for _, l := range p.lines {
			l = maps.Clone(l)
			// The dry run's "bind" is a POST's "bound".
			if r.Method == http.MethodPost && l["result"] == "bind" {
				l["result"] = "bound"
			}
			lines = append(lines, l)
		}
		json.NewEncoder(w).Encode(map[string]any{"lines": lines, "next": p.next})
	}))
	t.Cleanup(uc.ts.Close)
	loginTo(t, uc.ts.URL, "vicky@keymail.dev")
	return uc
}

func unboundTestLine(version, grant, result, reason string) map[string]any {
	return map[string]any{"version": version, "grant": grant, "grant_minted_at": "2026-11-01T10:00:00Z",
		"channel": "edge", "result": result, "reason": reason}
}

// kmTwoPages is km's records over two pages: two to bind, one another
// grant the operator did not ask for.
var kmTwoPages = map[string]unboundTestPage{
	"":   {lines: []map[string]any{unboundTestLine("v3", "deploy.ci", "bind", "")}, next: "v3"},
	"v3": {lines: []map[string]any{unboundTestLine("v4", "deploy.ci", "bind", ""), unboundTestLine("v5", "deploy.pro-ci", "skip", "not-requested")}},
}

func runAuthorizeAllErr(t *testing.T, args ...string) (string, error) {
	t.Helper()
	buf := captureStdout(t)
	err := runReleasesAuthorize(append([]string{"--all", "--account", apiTestAccount}, args...))
	return buf.String(), err
}

// Without --yes, --all is a dry run: it reads every page with GET, posts
// nothing, prints each line and the totals, and says how to bind.
func TestReleasesAuthorizeAllDryRunPostsNothing(t *testing.T) {
	uc := newUnboundConsole(t, []string{"km"}, map[string]map[string]unboundTestPage{"km": kmTwoPages})
	out, err := runAuthorizeAllErr(t, "--app", "km", "--grant", "deploy.ci")
	if err != nil {
		t.Fatalf("a dry run with only not-requested skips: %v\n%s", err, out)
	}
	if len(uc.reqs) != 2 {
		t.Fatalf("requests = %+v, want two pages", uc.reqs)
	}
	for i, after := range []string{"", "v3"} {
		r := uc.reqs[i]
		if r.method != http.MethodGet || r.app != "km" || r.after != after || !slices.Equal(r.grants, []string{"deploy.ci"}) {
			t.Fatalf("request %d = %+v, want GET after %q for deploy.ci", i, r, after)
		}
	}
	for _, want := range []string{"v3", "v4", "deploy.pro-ci", "2026-11-01T10:00:00Z", "not-requested",
		fmt.Sprintf(textAuthorizeAllTotals, "km", 2, 0, 0, 1),
		textAuthorizeAllDryRun} {
		if !strings.Contains(out, want) {
			t.Fatalf("dry run output lacks %q:\n%s", want, out)
		}
	}
}

// With --yes it POSTs every page, carrying the grants, and says how many it
// bound. Without --app it covers every app the console lists.
func TestReleasesAuthorizeAllYesPostsEveryPageOfEveryApp(t *testing.T) {
	uc := newUnboundConsole(t, []string{"km", "web"}, map[string]map[string]unboundTestPage{
		"km":  kmTwoPages,
		"web": {"": {lines: []map[string]any{unboundTestLine("v9", "deploy.ci", "already", "")}}},
	})
	out, err := runAuthorizeAllErr(t, "--yes", "--grant", "deploy.ci")
	if err != nil {
		t.Fatalf("--yes: %v\n%s", err, out)
	}
	var got []string
	for _, r := range uc.reqs {
		if r.method != http.MethodPost || !slices.Equal(r.grants, []string{"deploy.ci"}) {
			t.Fatalf("request %+v, want a POST naming deploy.ci", r)
		}
		got = append(got, r.app+"@"+r.after)
	}
	if !slices.Equal(got, []string{"km@", "km@v3", "web@"}) {
		t.Fatalf("pages posted = %v", got)
	}
	for _, want := range []string{
		fmt.Sprintf(textAuthorizeAllTotals, "km", 0, 2, 0, 1),
		fmt.Sprintf(textAuthorizeAllTotals, "web", 0, 0, 1, 0),
		fmt.Sprintf(textAuthorizeAllDone, 2),
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, textAuthorizeAllDryRun) {
		t.Fatalf("--yes printed the dry-run line:\n%s", out)
	}
}

// A line skipped for any reason but not-requested needs an operator: the
// command lists it, says so, and exits 1, dry run or not.
func TestReleasesAuthorizeAllExitsOneOnASkip(t *testing.T) {
	newUnboundConsole(t, []string{"km"}, map[string]map[string]unboundTestPage{"km": {"": {lines: []map[string]any{
		unboundTestLine("v3", "deploy.ci", "bind", ""),
		unboundTestLine("v7", "builder", "skip", "not-deploy-credential"),
		unboundTestLine("v8", "", "skip", "refused"),
	}}}})
	for _, args := range [][]string{{"--app", "km"}, {"--app", "km", "--yes", "--grant", "deploy.ci"}} {
		out, err := runAuthorizeAllErr(t, args...)
		wantExit1(t, err)
		for _, want := range []string{"not-deploy-credential", "refused",
			fmt.Sprintf(textAuthorizeAllSkippedBy, "not-deploy-credential", 1),
			textAuthorizeAllCheckSkipped} {
			if !strings.Contains(out, want) {
				t.Fatalf("%v: output lacks %q:\n%s", args, want, out)
			}
		}
	}
}

// --all takes no version, and --grant is only for --all.
func TestReleasesAuthorizeAllUsage(t *testing.T) {
	uc := newUnboundConsole(t, []string{"km"}, nil)
	for _, args := range [][]string{
		{"--all", "--app", "km", "v1"},
		{"--all", "km", "v1"},
		{"--grant", "deploy.ci", "--app", "km", "v1"},
	} {
		err := runReleasesAuthorize(args)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 1 || err.Error() != textAuthorizeAllUsage {
			t.Fatalf("%v: %v, want the --all usage", args, err)
		}
	}
	if len(uc.reqs) != 0 {
		t.Fatalf("a usage error reached the console: %+v", uc.reqs)
	}
}

// Against a bucket directly --all refuses: the credential check needs the
// console. It points at the console and at the single-version authorize,
// and signs nothing.
func TestReleasesAuthorizeAllRefusesDirectStore(t *testing.T) {
	s, pub := directDigestStore(t)
	before, _, err := s.Get(context.Background(), release.PromotionRecordKey("bab", "km", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	err = runReleasesAuthorize([]string{"--all", "--account-id", "bab", "--app", "km", "--yes", "--grant", "deploy.ci"})
	if err == nil || err.Error() != textAuthorizeAllConsoleOnly {
		t.Fatalf("direct-store --all = %v", err)
	}
	after, _, err := s.Get(context.Background(), release.PromotionRecordKey("bab", "km", "v1"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("direct-store --all changed km v1's record: %v", err)
	}
	if _, err := release.ReadPromotionRecord(context.Background(), s, pub, "bab", "km", "v1"); err != nil {
		t.Fatal(err)
	}
}

// A page the console's write budget refuses did nothing, so the CLI asks
// for the same page again after a pause, and then carries on (review round
// 2, Astra P2-3).
func TestReleasesAuthorizeAllWaitsOutTheWriteBudget(t *testing.T) {
	uc := newUnboundConsole(t, []string{"km"}, map[string]map[string]unboundTestPage{"km": kmTwoPages})
	uc.refuse429 = 2
	wait := unboundBudgetWait
	unboundBudgetWait = 0
	t.Cleanup(func() { unboundBudgetWait = wait })
	out, err := runAuthorizeAllErr(t, "--app", "km", "--yes", "--grant", "deploy.ci")
	if err != nil {
		t.Fatalf("--yes through two refusals: %v\n%s", err, out)
	}
	var got []string
	for _, r := range uc.reqs {
		got = append(got, r.method+"@"+r.after)
	}
	if !slices.Equal(got, []string{"POST@", "POST@", "POST@", "POST@v3"}) {
		t.Fatalf("pages posted = %v, want the first page three times, then the second", got)
	}
	if !strings.Contains(out, fmt.Sprintf(textAuthorizeAllDone, 2)) {
		t.Fatalf("output:\n%s", out)
	}
}

// Account-wide mode refuses a reference that matches two accounts, a name
// that is another account's sqid included, as the console does (review
// round 2, Astra P2-4).
func TestReleasesAuthorizeAllRefusesAnAmbiguousAccount(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/apps" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"accounts": []map[string]any{
			{"sqid": "bab", "name": "Shop", "role": "owner", "apps": []string{"km"}},
			{"sqid": "shop", "name": "other", "role": "owner", "apps": []string{"web"}},
		}})
	}))
	t.Cleanup(ts.Close)
	loginTo(t, ts.URL, "vicky@keymail.dev")
	buf := captureStdout(t)
	err := runReleasesAuthorize([]string{"--all", "--account", "shop"})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf(textAuthorizeAllAmbiguous, "shop")) {
		t.Fatalf("an ambiguous account = %v\n%s", err, buf.String())
	}
}

// --yes binds only grants the operator names (Paul's ruling A on #1684):
// without --grant it is refused before any request.
func TestReleasesAuthorizeAllYesNeedsAGrant(t *testing.T) {
	uc := newUnboundConsole(t, []string{"km"}, map[string]map[string]unboundTestPage{"km": kmTwoPages})
	out, err := runAuthorizeAllErr(t, "--app", "km", "--yes")
	if err == nil || !strings.Contains(err.Error(), textAuthorizeAllYesNeedsGrant) || len(uc.reqs) != 0 {
		t.Fatalf("--yes with no --grant = %v after %d requests\n%s", err, len(uc.reqs), out)
	}
}

// The dry run shows, on every line, whether the console's audit trail
// matched the grant's promote.
func TestReleasesAuthorizeAllShowsTheAuditMatch(t *testing.T) {
	matched := unboundTestLine("v3", "deploy.ci", "bind", "")
	matched["audit_match"] = true
	newUnboundConsole(t, []string{"km"}, map[string]map[string]unboundTestPage{"km": {"": {lines: []map[string]any{
		matched, unboundTestLine("v4", "deploy.ci", "skip", "no-console-record"),
	}}}})
	out, _ := runAuthorizeAllErr(t, "--app", "km")
	var v3, v4 string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "v3 ") {
			v3 = line
		}
		if strings.HasPrefix(line, "v4 ") {
			v4 = line
		}
	}
	if !strings.Contains(v3, textAuthorizeAllAuditYes) || strings.Contains(v4, textAuthorizeAllAuditYes) {
		t.Fatalf("audit column: v3 %q, v4 %q\n%s", v3, v4, out)
	}
}

// Account-wide mode reports an app whose door refuses (a linked app) and
// still does the others, then exits 1 (review round 3, Astra P2-3).
func TestReleasesAuthorizeAllCarriesOnPastARefusedApp(t *testing.T) {
	uc := newUnboundConsole(t, []string{"linked", "km"}, map[string]map[string]unboundTestPage{"km": kmTwoPages})
	uc.closed = map[string]bool{"linked": true}
	out, err := runAuthorizeAllErr(t, "--yes", "--grant", "deploy.ci")
	wantExit1(t, err)
	var got []string
	for _, r := range uc.reqs {
		got = append(got, r.app+"@"+r.after)
	}
	if !slices.Equal(got, []string{"km@", "km@v3"}) {
		t.Fatalf("pages posted = %v, want km's two after the linked app's refusal", got)
	}
	for _, want := range []string{"linked: stopped: ", fmt.Sprintf(textAuthorizeAllDone, 2), textAuthorizeAllCheckSkipped} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
}

// A --grant that is not deploy.<name> could bind nothing, so it is refused
// before any request (review round 3, Fable P3-4).
func TestReleasesAuthorizeAllRefusesABadGrant(t *testing.T) {
	uc := newUnboundConsole(t, []string{"km"}, map[string]map[string]unboundTestPage{"km": kmTwoPages})
	for _, g := range []string{"ci", "deploy.", "builder"} {
		_, err := runAuthorizeAllErr(t, "--app", "km", "--yes", "--grant", g)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf(textAuthorizeAllBadGrant, g)) {
			t.Fatalf("--grant %q = %v", g, err)
		}
	}
	if len(uc.reqs) != 0 {
		t.Fatalf("bad grants made %d requests", len(uc.reqs))
	}
}
