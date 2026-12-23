package console

import (
	"net/url"
	"sort"
	"strings"
	"testing"
)

// noBucketPostAllowed are the app POST routes that do not need the
// deployment bucket, or that already refuse without one through their own
// guard, each with why. Every other POST route under /a/{sqid}/apps/{app}/
// must answer refuseAppNoBucket's 503 on a bucketless console.
var noBucketPostAllowed = map[string]string{
	"POST /a/{sqid}/apps/{app}/analytics/setting":                "own guard first: flash, no write (handleAppAnalyticsSetting)",
	"POST /a/{sqid}/apps/{app}/errors/level":                     "own guard first: flash, no write (handleAppErrorLevel)",
	"POST /a/{sqid}/apps/{app}/protection/setting":               "own guard first: flash, no write (handleAppProtectionSetting)",
	"POST /a/{sqid}/apps/{app}/swap":                             "own guard first: swapCopy.NoBucket flash (handleAppSwap)",
	"POST /a/{sqid}/apps/{app}/gate":                             "own guard first: flash (handleAppGate)",
	"POST /a/{sqid}/apps/{app}/ratelimit":                        "own guard first: flash (handleAppRateLimit)",
	"POST /a/{sqid}/apps/{app}/rename":                           "own guard before the never-shipped read (handleAppRename)",
	"POST /a/{sqid}/apps/{app}/delete":                           "own guard before the production read (handleAppDelete)",
	"POST /a/{sqid}/apps/{app}/store/destroy":                    "own guard before the record read (handleStoreDestroy)",
	"POST /a/{sqid}/apps/{app}/settings/environments":            "refuses 409 read-only: assembleSettings sets NoBucket, no edit (handleEnvForm)",
	"POST /a/{sqid}/apps/{app}/region":                           "appRegionChoices refuses 503 OptionsUnread without a bucket",
	"POST /a/{sqid}/apps/{app}/place":                            "placeAppTarget refuses without a bucket",
	"POST /a/{sqid}/apps/{app}/domains/attach":                   "attachDomain opens with bucketRefusal (503)",
	"POST /a/{sqid}/apps/{app}/domains/detach":                   "detachDomain and detachInstanceCatchall refuse without a bucket",
	"POST /a/{sqid}/apps/{app}/domains/buy":                      "console database only: a stale form, redirected to the account's buy page; starts nothing",
	"POST /a/{sqid}/apps/{app}/domains/check":                    "console database only: a stale form, redirected to the account's buy page; starts nothing",
	"POST /a/{sqid}/apps/{app}/domains/point":                    "domainPurchaseReady needs Releases, so the door is 404",
	"POST /a/{sqid}/apps/{app}/restart":                          "handleBrowserRestart refuses before any restart without a bucket",
	"POST /a/{sqid}/apps/{app}/instances/{host}/restart":         "handleBrowserRestart refuses before any restart without a bucket",
	"POST /a/{sqid}/apps/{app}/instances/{host}/retry":           "own gate 404s without a bucket (handleInstanceRetry)",
	"POST /a/{sqid}/apps/{app}/instances/{host}/updates":         "updatesFormGate 404s without a bucket",
	"POST /a/{sqid}/apps/{app}/instances/{host}/updates/install": "updatesFormGate 404s without a bucket",
	"POST /a/{sqid}/apps/{app}/move":                             "console database only; appPolicyState skips the bucket when there is none",
	"POST /a/{sqid}/apps/{app}/extend":                           "console database only; settleApp skips the bucket when there is none",
	"POST /a/{sqid}/apps/{app}/keep":                             "console database only; settleApp skips the bucket when there is none",
	"POST /a/{sqid}/apps/{app}/star":                             "console database only",
	"POST /a/{sqid}/apps/{app}/icon":                             "console database only",
	"POST /a/{sqid}/apps/{app}/control-plane/clear":              "console database only",
	"POST /a/{sqid}/apps/{app}/control-plane/set":                "console database only",
	"POST /a/{sqid}/apps/{app}/pending/{id}/reject":              "console database only",
}

// TestNoBucketAppPostsRefuse walks every registered POST route under
// /a/{sqid}/apps/{app}/ on a console with no deployment bucket, as the
// signed-in owner with a valid CSRF token and a minimal form (#720). None may
// panic (the connection closing with EOF): with Config.Releases nil, any
// bucket read or write would. A route not on noBucketPostAllowed must be
// refused by refuseAppNoBucket: 503 and its message, before any store access.
func TestNoBucketAppPostsRefuse(t *testing.T) {
	fx := newConsoleFixture(t)
	freshApp(t, fx, "sprout")
	fx.srv.cfg.Releases = nil
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	var patterns []string
	for _, e := range fx.srv.claimEntries.snapshot() {
		if e.Kind == "route" && strings.HasPrefix(e.Pattern, "POST /a/{sqid}/apps/{app}/") {
			patterns = append(patterns, e.Pattern)
		}
	}
	sort.Strings(patterns)
	if len(patterns) < 30 {
		t.Fatalf("found %d app POST routes, want the full set: %v", len(patterns), patterns)
	}
	form := url.Values{
		"csrf": {csrf}, "action": {"save"}, "op": {"add:default"},
		"channel": {"stable"}, "version": {"v1"}, "name": {"test"}, "production": {"on"},
		"ch.0.name": {"edge"},
	}
	for _, pattern := range patterns {
		path := strings.TrimPrefix(pattern, "POST /a/{sqid}")
		path = strings.NewReplacer("{app}", "sprout", "{host}", "web.bab.example.com", "{id}", "1").Replace(path)
		resp, err := c.PostForm(fx.u(path), form)
		if err != nil {
			t.Errorf("%s: %v (the handler panicked)", pattern, err)
			continue
		}
		body := readBody(t, resp)
		if _, ok := noBucketPostAllowed[pattern]; ok {
			continue
		}
		if resp.StatusCode != 503 || !strings.Contains(body, doorKeyNoBucketMsg) {
			t.Errorf("%s = %d, want the no-bucket 503", pattern, resp.StatusCode)
		}
	}
	for pattern := range noBucketPostAllowed {
		found := false
		for _, p := range patterns {
			found = found || p == pattern
		}
		if !found {
			t.Errorf("noBucketPostAllowed names %s, which is not a registered app POST route", pattern)
		}
	}
}
