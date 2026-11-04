package main

import (
	"context"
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
	_, err := newTestSession(ts.URL).setInteractive(context.Background(), apiAcct{Seg: "bab"}, "shop", true)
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
	_, err = newTestSession(worded.URL).setInteractive(context.Background(), apiAcct{Seg: "bab"}, "shop", true)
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
	if err := appsSetRun(context.Background(), newTestSession("http://127.0.0.1:1"), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil); err == nil || err.Error() != appsSetNothing {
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
		if err := appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &on); err != nil {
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
	if err := appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &on); err == nil || err.Error() != fmt.Sprintf(appsSetInteractiveMismatch, "off") {
		t.Fatalf("a mismatched echo: %v, want %q", err, fmt.Sprintf(appsSetInteractiveMismatch, "off"))
	}
}
