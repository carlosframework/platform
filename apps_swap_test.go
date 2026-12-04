package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// Review Focus 5: the spec's order, flags first with the app after, and
// --app all name one app; two names do not.
func TestAppsSetApp(t *testing.T) {
	for _, tc := range []struct {
		lead, flagApp string
		rest          []string
		want, err     string
	}{
		{lead: "shop", want: "shop"},
		{flagApp: "shop", want: "shop"},
		{rest: []string{"shop"}, want: "shop"},
		{lead: "shop", flagApp: "other", err: appsSetTwoApps},
		{lead: "shop", rest: []string{"other"}, err: appsSetTwoApps},
		{flagApp: "shop", rest: []string{"other"}, err: appsSetTwoApps},
		{err: appsSetUsage},
	} {
		got, err := appsSetApp(tc.lead, tc.flagApp, tc.rest)
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Errorf("appsSetApp(%q, %q, %q) = %q, %v; want error %q", tc.lead, tc.flagApp, tc.rest, got, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("appsSetApp(%q, %q, %q) = %q, %v; want %q", tc.lead, tc.flagApp, tc.rest, got, err, tc.want)
		}
	}
}

func TestLeadingArg(t *testing.T) {
	if w, rest := leadingArg([]string{"shop", "--swap", "hold"}); w != "shop" || len(rest) != 2 {
		t.Errorf("leadingArg = %q, %q", w, rest)
	}
	if w, rest := leadingArg([]string{"--swap", "hold", "shop"}); w != "" || len(rest) != 3 {
		t.Errorf("a flag first leaves everything to the flag parser: %q, %q", w, rest)
	}
	if w, rest := leadingArg(nil); w != "" || rest != nil {
		t.Errorf("leadingArg(nil) = %q, %q", w, rest)
	}
}

func TestAppsSetRequest(t *testing.T) {
	if _, err := appsSetRequest("", 0, false, false); err == nil || err.Error() != appsSetNothing {
		t.Errorf("no flags: %v", err)
	}
	if _, err := appsSetRequest("fast", 0, true, false); err == nil || err.Error() != fmt.Sprintf(appsSetBadSwap, "fast") {
		t.Errorf("--swap fast: %v", err)
	}
	if _, err := appsSetRequest("", 0, false, true); err == nil || err.Error() != appsSetBadConcurrency {
		t.Errorf("--swap-concurrency 0: %v", err)
	}
	req, err := appsSetRequest(" hold ", 3, true, true)
	if err != nil || req.Swap == nil || *req.Swap != "hold" || req.SwapConcurrency == nil || *req.SwapConcurrency != 3 {
		t.Errorf("hold/3: %+v, %v", req, err)
	}
	if req, err = appsSetRequest("", 2, false, true); err != nil || req.Swap != nil || *req.SwapConcurrency != 2 {
		t.Errorf("concurrency only: %+v, %v", req, err)
	}
}

func TestAppsSetStuck(t *testing.T) {
	hold, two := "hold", 2
	if err := appsSetStuck(swapPolicyReq{Swap: &hold, SwapConcurrency: &two}, apiSwapPolicy{Swap: "hold", Concurrency: 2}); err != nil {
		t.Errorf("a matching echo: %v", err)
	}
	if err := appsSetStuck(swapPolicyReq{Swap: &hold}, apiSwapPolicy{Swap: "overlap", Concurrency: 1}); err == nil {
		t.Error("an echo of overlap for a hold request passed")
	}
	if err := appsSetStuck(swapPolicyReq{SwapConcurrency: &two}, apiSwapPolicy{Swap: "overlap", Concurrency: 2}); err != nil {
		t.Errorf("the unnamed half may be anything: %v", err)
	}
}

func TestAPISessionSetSwapPolicyWireShape(t *testing.T) {
	var method, path, body string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.Path, string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"swap":"hold","swap_concurrency":1}`)
	}))
	defer ts.Close()
	hold := "hold"
	got, err := newTestSession(ts.URL).setSwapPolicy(context.Background(), apiAcct{Seg: "bab"}, "shop", swapPolicyReq{Swap: &hold})
	if err != nil || got != (apiSwapPolicy{Swap: "hold", Concurrency: 1}) {
		t.Fatalf("setSwapPolicy = %+v, %v", got, err)
	}
	if method != http.MethodPut || path != "/api/cli/apps/bab/shop/swap" || body != `{"swap":"hold"}` {
		t.Fatalf("sent %s %s %s", method, path, body)
	}
}

func TestAPISessionSetSwapPolicyOldConsole(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	defer ts.Close()
	hold := "hold"
	_, err := newTestSession(ts.URL).setSwapPolicy(context.Background(), apiAcct{Seg: "bab"}, "shop", swapPolicyReq{Swap: &hold})
	if err == nil || err.Error() != fmt.Sprintf(appsSetOldConsole, "shop") {
		t.Fatalf("err = %v", err)
	}
}

// A 404 with no JSON error from the interactive door is both "not your app"
// and "a console from before --interactive" (RFS-6-C67, the Task 4 report's
// concern 3); a 404 that carries the console's words keeps them.
func TestAPISessionSetInteractiveNotFound(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	defer ts.Close()
	on := true
	_, _, err := newTestSession(ts.URL).setInteractivePolicy(context.Background(), apiAcct{Seg: "bab"}, "shop", apiInteractivePolicyReq{Interactive: &on})
	want := "not found: either shop is not an app in this account, or this console predates --interactive (update the console, then run this again)"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}

	worded := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"the console's own words"}`)
	}))
	defer worded.Close()
	_, _, err = newTestSession(worded.URL).setInteractivePolicy(context.Background(), apiAcct{Seg: "bab"}, "shop", apiInteractivePolicyReq{Interactive: &on})
	if err == nil || !strings.Contains(err.Error(), "the console's own words") || strings.Contains(err.Error(), "predates") {
		t.Fatalf("a worded 404: err = %v", err)
	}
}

// Rootfs plan 6 Task 4: --interactive takes on or off and nothing else; the
// request carries the bool; the run prints the line for what the console
// stored, and says so when the console stored something else.
func TestAppsSetInteractive(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{{"on", true}, {"off", false}, {" on ", true}} {
		got, err := appsSetInteractiveRequest(tc.in)
		if err != nil || got == nil || *got != tc.want {
			t.Errorf("appsSetInteractiveRequest(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"yes", "", "true", "ON"} {
		if got, err := appsSetInteractiveRequest(bad); err == nil || err.Error() != fmt.Sprintf(appsSetBadInteractive, bad) {
			t.Errorf("appsSetInteractiveRequest(%q) = %v, %v; want %q", bad, got, err, fmt.Sprintf(appsSetBadInteractive, bad))
		}
	}
	if err := appsSetRun(context.Background(), newTestSession("http://127.0.0.1:1"), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, nil); err == nil || err.Error() != appsSetNothing {
		t.Errorf("nothing given: %v, want %q", err, appsSetNothing)
	}
	if appsSetNothing != "apps set: nothing to set. pass --copies, --swap, --swap-concurrency, --egress-allow, --size or --interactive" {
		t.Errorf("appsSetNothing = %q, not SR-2-C17", appsSetNothing)
	}

	var sent []string
	stored := ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = append(sent, r.Method+" "+r.URL.Path+" "+string(b))
		w.Header().Set("Content-Type", "application/json")
		if stored != "" {
			io.WriteString(w, stored)
			return
		}
		io.WriteString(w, strings.Replace(string(b), " ", "", -1))
	}))
	defer ts.Close()
	for _, tc := range []struct {
		on   bool
		body string
		line string
	}{
		{true, `{"interactive":true}`, fmt.Sprintf(appsSetInteractiveOn+"\n", "shop")},
		{false, `{"interactive":false}`, fmt.Sprintf(appsSetInteractiveOff+"\n", "shop")},
	} {
		sent = nil
		out := captureStdout(t)
		on := tc.on
		if err := appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &on, nil); err != nil {
			t.Fatalf("on=%v: %v", tc.on, err)
		}
		if want := []string{"PUT /api/cli/apps/bah/shop/interactive " + tc.body}; !reflect.DeepEqual(sent, want) {
			t.Fatalf("on=%v sent %q, want %q", tc.on, sent, want)
		}
		if out.String() != tc.line {
			t.Fatalf("on=%v stdout = %q, want %q", tc.on, out.String(), tc.line)
		}
	}
	stored = `{"interactive":false}`
	on := true
	if err := appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &on, nil); err == nil || err.Error() != fmt.Sprintf(appsSetInteractiveMismatch, "off") {
		t.Fatalf("a mismatched echo: %v, want %q", err, fmt.Sprintf(appsSetInteractiveMismatch, "off"))
	}
}

// ---- the interactive passkey gate (spec 2026-12-03 §6) -------------------

// ixFlags parses args with the interactive flags, as runAppsSet does.
func ixFlags(t *testing.T, args ...string) (*bool, *apiInteractivePolicyReq, error) {
	t.Helper()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	ix := addInteractiveFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return ix.request(fs)
}

// TestAppsSetLimitParse: --interactive-limit is whole minutes from 5m to
// 6h, or none (0); anything else is refused before any request.
func TestAppsSetLimitParse(t *testing.T) {
	for in, want := range map[string]int{"30m": 1800, "none": 0, "5m": 300, "6h": 21600, "1h30m": 5400, " 2h ": 7200} {
		if got, err := appsSetLimitRequest(in); err != nil || got != want {
			t.Errorf("appsSetLimitRequest(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"90s", "4m", "6h1m", "7h", "5m30s", "0", "", "abc", "-30m", "None"} {
		if got, err := appsSetLimitRequest(bad); err == nil || err.Error() != fmt.Sprintf(appsSetBadLimit, bad) {
			t.Errorf("appsSetLimitRequest(%q) = %d, %v; want %q", bad, got, err, fmt.Sprintf(appsSetBadLimit, bad))
		}
	}
	on, req, err := ixFlags(t, "--interactive-limit", "30m")
	if err != nil || on != nil || req == nil || req.LimitSeconds == nil || *req.LimitSeconds != 1800 || req.Passkey != nil || req.OwnerApproval != nil {
		t.Fatalf("--interactive-limit 30m: %v, %+v, %v", on, req, err)
	}
	if _, _, err := ixFlags(t, "--interactive-limit", "90s"); err == nil || err.Error() != fmt.Sprintf(appsSetBadLimit, "90s") {
		t.Fatalf("--interactive-limit 90s: %v", err)
	}
}

// The policy flags take on or off; the request carries only what was given;
// --interactive alone sends no policy; off with passkey off is refused.
func TestAppsSetInteractivePolicyFlags(t *testing.T) {
	on, req, err := ixFlags(t, "--interactive", "on")
	if err != nil || on == nil || !*on || req != nil {
		t.Fatalf("--interactive on: %v, %+v, %v", on, req, err)
	}
	on, req, err = ixFlags(t, "--interactive-passkey", "off", "--interactive-owner-approval", "on")
	if err != nil || on != nil || req == nil || req.Passkey == nil || *req.Passkey || req.OwnerApproval == nil || !*req.OwnerApproval || req.LimitSeconds != nil {
		t.Fatalf("passkey off, owner on: %v, %+v, %v", on, req, err)
	}
	b, _ := json.Marshal(req)
	if string(b) != `{"passkey":false,"owner_approval":true}` {
		t.Fatalf("body %s", b)
	}
	for _, args := range [][]string{{"--interactive-passkey", "no"}, {"--interactive-owner-approval", "ON"}} {
		_, _, err := ixFlags(t, args...)
		if want := fmt.Sprintf(appsSetBadOnOff, strings.TrimPrefix(args[0], "--"), args[1]); err == nil || err.Error() != want {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
	if _, _, err := ixFlags(t, "--interactive", "off", "--interactive-passkey", "off"); err == nil || err.Error() != appsSetOffAndPasskeyOff {
		t.Fatalf("off with passkey off: %v", err)
	}
	if _, _, err := ixFlags(t, "--interactive", "on", "--interactive-passkey", "off"); err != nil {
		t.Fatalf("on with passkey off: %v", err)
	}
	// The run refuses the pair too, before any request.
	off, pk := false, false
	var d doorLog
	err = appsSetRun(context.Background(), appsSetConsole(t, &d), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &off, &apiInteractivePolicyReq{Passkey: &pk})
	if err == nil || err.Error() != appsSetOffAndPasskeyOff || len(d.got()) != 0 {
		t.Fatalf("appsSetRun off with passkey off: %v, sent %v", err, d.got())
	}
}

// The door's answers: 200 is the policy; 202 the approval; a bare 404 names
// the flag the console may predate.
func TestAPISessionSetInteractivePolicy(t *testing.T) {
	var sent []string
	status, answer := http.StatusOK, `{"passkey":true,"owner_approval":true,"limit_seconds":1800}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = append(sent, r.Method+" "+r.URL.Path+" "+string(b))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	owner, lim := true, 1800
	got, ap, err := s.setInteractivePolicy(context.Background(), apiAcct{Seg: "bah"}, "shop", apiInteractivePolicyReq{OwnerApproval: &owner, LimitSeconds: &lim})
	if err != nil || ap != nil || got.Passkey == nil || !*got.Passkey || !got.OwnerApproval || got.LimitSeconds != 1800 || got.Interactive != nil {
		t.Fatalf("200: %+v, %+v, %v", got, ap, err)
	}
	if want := `PUT /api/cli/apps/bah/shop/interactive {"owner_approval":true,"limit_seconds":1800}`; sent[0] != want {
		t.Fatalf("sent %q, want %q", sent[0], want)
	}
	status, answer = http.StatusAccepted, `{"id":"`+strings.Repeat("ab", 32)+`","url":"https://c.example/sessions/approve?code=WXYZ-2345","code":"WXYZ-2345","poll":"/api/cli/apps/bah/shop/interactive/approvals/x","expires":"2026-12-03T10:00:00Z"}`
	_, ap, err = s.setInteractivePolicy(context.Background(), apiAcct{Seg: "bah"}, "shop", apiInteractivePolicyReq{OwnerApproval: &owner})
	if err != nil || ap == nil || ap.Code != "WXYZ-2345" || ap.ID != strings.Repeat("ab", 32) || ap.URL != "https://c.example/sessions/approve?code=WXYZ-2345" {
		t.Fatalf("202: %+v, %v", ap, err)
	}
	status, answer = http.StatusNotFound, "404 page not found"
	_, _, err = s.setInteractivePolicy(context.Background(), apiAcct{Seg: "bah"}, "shop", apiInteractivePolicyReq{OwnerApproval: &owner})
	if err == nil || err.Error() != fmt.Sprintf(appsSetPolicyNotFound, "shop") {
		t.Fatalf("bare 404: %v", err)
	}
	status, answer = http.StatusBadRequest, `{"error":"the console's words"}`
	_, _, err = s.setInteractivePolicy(context.Background(), apiAcct{Seg: "bah"}, "shop", apiInteractivePolicyReq{OwnerApproval: &owner})
	if err == nil || err.Error() != "the console's words" {
		t.Fatalf("a refusal: %v", err)
	}
}

// TestAppsSetPrintsTheWholePolicy: the policy lines (spec §6.4) for each
// policy. carlos apps set states it in full after each change, and carlos
// apps interactive prints the same lines (apps_interactive_test.go).
func TestAppsSetPrintsTheWholePolicy(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		p    apiInteractivePolicyResp
		want []string
	}{
		{apiInteractivePolicyResp{Passkey: &yes}, []string{appsSetPolicyPasskeyOn, appsSetPolicyNoLimit}},
		{apiInteractivePolicyResp{Passkey: &yes, OwnerApproval: true, LimitSeconds: 1800}, []string{appsSetPolicyOwnerOn, fmt.Sprintf(appsSetPolicyLimit, "%s", fmt.Sprintf(appsSetLimitMinutes, 30))}},
		{apiInteractivePolicyResp{Passkey: &no, LimitSeconds: 7200}, []string{appsSetPolicyPasskeyOff, fmt.Sprintf(appsSetPolicyLimit, "%s", fmt.Sprintf(appsSetLimitHours, 2))}},
		{apiInteractivePolicyResp{Passkey: &yes, LimitSeconds: 5400}, []string{appsSetPolicyPasskeyOn, fmt.Sprintf(appsSetPolicyLimit, "%s", appsSetLimitHour+appsSetLimitJoin+fmt.Sprintf(appsSetLimitMinutes, 30))}},
	} {
		var b strings.Builder
		printInteractivePolicy(&b, "shop", tc.p)
		var want string
		for _, l := range tc.want {
			want += fmt.Sprintf(l, "shop") + "\n"
		}
		if b.String() != want {
			t.Errorf("%+v:\n got %q\nwant %q", tc.p, b.String(), want)
		}
	}
}
