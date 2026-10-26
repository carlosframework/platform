package main

// `carlos apps create --analytics/--no-analytics` (analytics on-ramp plan,
// docs/superpowers/plans/2026-10-26-analytics-onramp.md, item 4): the flags
// map onto the create API's "analytics" field, and the output reports what
// the console echoed rather than what was asked for.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAppsCreateAnalyticsFlagsMapToTheAPI(t *testing.T) {
	for _, tc := range []struct {
		on, off bool
		want    string // the request's "analytics" value; "-" = key absent
		bad     bool
	}{
		{false, false, "-", false},
		{true, false, "edge", false},
		{false, true, "off", false},
		{true, true, "", true},
	} {
		choice, err := analyticsChoice(tc.on, tc.off)
		if tc.bad {
			if err == nil || err.Error() != "choose --analytics or --no-analytics, not both" {
				t.Errorf("both flags: err = %v, want the both-flags refusal", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("analyticsChoice(%v, %v) = %v", tc.on, tc.off, err)
		}
		var got map[string]any
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewDecoder(r.Body).Decode(&got)
			json.NewEncoder(w).Encode(map[string]any{"account": "acct", "app": "app",
				"analytics": "edge", "analytics_from": "app"})
		}))
		res, err := newTestSession(ts.URL).createAppAnalytics(context.Background(), apiAcct{Seg: "acct"}, "app", "", false, "", "", "", choice)
		ts.Close()
		if err != nil {
			t.Fatalf("createAppAnalytics: %v", err)
		}
		v, present := got["analytics"]
		if tc.want == "-" {
			if present {
				t.Errorf("no flag sent analytics=%v; want the key absent so the app follows the account", v)
			}
		} else if v != tc.want {
			t.Errorf("flags on=%v off=%v sent analytics=%v, want %q", tc.on, tc.off, v, tc.want)
		}
		if res.Analytics != "edge" || res.AnalyticsFrom != "app" {
			t.Errorf("result = %+v, want the console's echo", res)
		}
	}
}

func TestAppsCreateAnalyticsLine(t *testing.T) {
	for _, tc := range []struct {
		res  apiCreateAppResult
		want string
	}{
		{apiCreateAppResult{Analytics: "edge", AnalyticsFrom: "app"}, "analytics: on, set for this app"},
		{apiCreateAppResult{Analytics: "off", AnalyticsFrom: "app"}, "analytics: off, set for this app"},
		{apiCreateAppResult{Analytics: "edge", AnalyticsFrom: "account"}, "analytics: on, following the account"},
		{apiCreateAppResult{Analytics: "off", AnalyticsFrom: "default"}, "analytics: off, following the account"},
		{apiCreateAppResult{}, ""}, // an older console echoes nothing
	} {
		if got := analyticsLine(tc.res); got != tc.want {
			t.Errorf("analyticsLine(%+v) = %q, want %q", tc.res, got, tc.want)
		}
	}
}

func TestAppsCreateAnalyticsMismatch(t *testing.T) {
	for _, tc := range []struct{ requested, echoed string }{{"", ""}, {"", "edge"}, {"edge", "edge"}, {"off", "off"}} {
		if err := analyticsMismatchErr("shop", tc.requested, tc.echoed); err != nil {
			t.Errorf("requested %q, echoed %q: %v, want no error", tc.requested, tc.echoed, err)
		}
	}
	// An older console echoes "", and a failed write echoes the account's.
	for _, echoed := range []string{"", "off"} {
		err := analyticsMismatchErr("shop", "edge", echoed)
		const want = "the app shop was created, but the console did not confirm its analytics setting. " +
			"Set it with: carlos analytics --app shop --set-count edge"
		if err == nil || err.Error() != want {
			t.Errorf("echoed %q: err = %v, want %q", echoed, err, want)
		}
	}
	if err := analyticsMismatchErr("shop", "off", "edge"); err == nil || !strings.HasSuffix(err.Error(), "--set-count off") {
		t.Errorf("off not confirmed: %v", err)
	}
}
