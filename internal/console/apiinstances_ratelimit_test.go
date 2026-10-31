package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/usage"
)

const rlHost = "a.shop.example.com"

// rateLimitFixture is a console with the app "shop" in the ops account, its
// instances enabled on the shared pool, one socket-backed instance at
// rlHost, and a member's CLI token: the gate's own fixture with neutral
// names.
func rateLimitFixture(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@example.com", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@example.com", code)
	enableInstances(t, fx, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com",
		Channel: "stable", Regions: []string{"ie"}, Seed: []string{"seed"}})
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "shop"), token,
		`{"host":"`+rlHost+`","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, out)
	}
	return fx, token
}

func rlRecord(t *testing.T, fx *consoleFixture) *provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "shop", rlHost)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// rlCatalog is a one-plan catalog whose default plan caps the rate at 400,
// the burst at 2000 and the share per client at 8, which is below the
// platform default of 16: a field the owner leaves unset must not be
// refused for the default it inherits.
func rlCatalog(t *testing.T) *plans.Catalog {
	t.Helper()
	c, err := plans.ParseCatalog([]byte(`{"version":"rl-test-v1","default_plan":"free",
		"plans":{"free":{"paid":false,"limits":{"running_things":10,
		"rate_per_second":400,"rate_burst":2000,"rate_client_share":8}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPatchRateLimitSetsAndClears(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-set")
	pu := updateURL(fx, "bab", "shop", rlHost)

	status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":{"rate":500}}`)
	if status != http.StatusOK {
		t.Fatalf("patch rate_limit = %d %s, want 200", status, out)
	}
	if !strings.Contains(out, `"rate_limit":{"rate":500}`) {
		t.Errorf("patch reply lacks the new settings: %s", out)
	}
	rec := rlRecord(t, fx)
	if rec.RateLimit == nil || !reflect.DeepEqual(*rec.RateLimit, ratelimit.Settings{Rule: ratelimit.Rule{Rate: 500}}) {
		t.Fatalf("stored rate_limit = %+v, want rate 500 only", rec.RateLimit)
	}
	if detail := lastEventDetail(t, fx, "shop"); detail != "updated instance "+rlHost+" (rate_limit) (cli)" {
		t.Errorf("audit detail = %q", detail)
	}

	// A patch that does not name rate_limit leaves it alone.
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"steering":""}`); status != http.StatusOK {
		t.Fatalf("steering-only patch = %d %s", status, out)
	}
	if rec := rlRecord(t, fx); rec.RateLimit == nil || rec.RateLimit.Rate != 500 {
		t.Fatalf("steering-only patch moved rate_limit: %+v", rec.RateLimit)
	}

	// {} clears back to the defaults: the record carries no settings at all.
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":{}}`); status != http.StatusOK {
		t.Fatalf("patch rate_limit {} = %d %s", status, out)
	}
	if rec := rlRecord(t, fx); rec.RateLimit != nil {
		t.Fatalf("stored rate_limit after clear = %+v, want nil", rec.RateLimit)
	}

	// An empty body is still refused, in the sentence as reviewed: rate_limit
	// joins the rail's condition, not its wording.
	status, _, out = rawReq(t, http.MethodPatch, pu, token, `{}`)
	const nothing = "nothing to update — send addrs, probe, steering, environment, gate, or a combination"
	if status != http.StatusBadRequest || jsonErrorText(t, out) != nothing {
		t.Fatalf("empty patch = %d %s, want 400 %q", status, out, nothing)
	}
}

func TestPatchRateLimitInvalid400(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-invalid")
	pu := updateURL(fx, "bab", "shop", rlHost)
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":{"rate":500}}`); status != http.StatusOK {
		t.Fatalf("patch = %d %s", status, out)
	}
	before := serial(t, fx)

	var paths []string
	for i := 0; i < ratelimit.MaxPaths+1; i++ {
		paths = append(paths, fmt.Sprintf(`{"prefix":"/p%d/","rate":400}`, i))
	}
	status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":{"paths":[`+strings.Join(paths, ",")+`]}}`)
	if status != http.StatusBadRequest || !strings.Contains(out, "rate_limit.paths") {
		t.Fatalf("9 paths = %d %s, want 400 naming rate_limit.paths", status, out)
	}
	if rec := rlRecord(t, fx); rec.RateLimit == nil || !reflect.DeepEqual(*rec.RateLimit, ratelimit.Settings{Rule: ratelimit.Rule{Rate: 500}}) {
		t.Fatalf("refused patch changed the record: %+v", rec.RateLimit)
	}
	if got := serial(t, fx); got != before {
		t.Errorf("serial after a refused patch = %d, want %d", got, before)
	}
}

func TestPatchRateLimitOverPlanCeiling(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-ceiling")
	pu := updateURL(fx, "bab", "shop", rlHost)
	// Installed after the create: the catalog's running_things cap is not
	// what this test is about.
	fx.srv.cfg.PlanCatalog = rlCatalog(t)
	governOps(fx) // the fixture account is ops

	refused := []struct{ body, want string }{
		{`{"rate":500}`, "The backstop rate can be at most 400 on this account's plan."},
		{`{"burst":2001}`, "The backstop burst can be at most 2000 on this account's plan."},
		{`{"client_share":9}`, "The share per client can be at most 8 on this account's plan."},
		// Several over: rate, then burst, then the share.
		{`{"rate":500,"burst":3000,"client_share":64}`, "The backstop rate can be at most 400 on this account's plan."},
		{`{"burst":3000,"client_share":64}`, "The backstop burst can be at most 2000 on this account's plan."},
		// The base rule first, then each path rule in prefix order, whatever
		// order the caller sent them in.
		{`{"client_share":9,"paths":[{"prefix":"/a/","rate":500}]}`, "The share per client can be at most 8 on this account's plan."},
		{`{"paths":[{"prefix":"/z/","rate":500},{"prefix":"/a/","burst":3000}]}`, "The backstop burst can be at most 2000 on this account's plan."},
	}
	for _, c := range refused {
		status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":`+c.body+`}`)
		if status != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", c.body, status, out)
			continue
		}
		if got := jsonErrorText(t, out); got != c.want {
			t.Errorf("%s refusal = %q, want %q", c.body, got, c.want)
		}
	}
	if rec := rlRecord(t, fx); rec.RateLimit != nil {
		t.Fatalf("a refused patch wrote %+v", rec.RateLimit)
	}

	// At the ceiling is allowed, and so is a rule that leaves the share unset
	// though its default (16) is above this plan's ceiling (8).
	for _, body := range []string{`{"rate":400}`, `{"rate":400,"burst":2000,"client_share":8,"paths":[{"prefix":"/api/","rate":400}]}`} {
		if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":`+body+`}`); status != http.StatusOK {
			t.Errorf("%s = %d %s, want 200", body, status, out)
		}
	}

	// With no catalog there is no ceiling.
	fx.srv.cfg.PlanCatalog = nil
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":{"rate":500000}}`); status != http.StatusOK {
		t.Fatalf("no catalog, rate 500000 = %d %s, want 200", status, out)
	}
	if rec := rlRecord(t, fx); rec.RateLimit == nil || rec.RateLimit.Rate != 500000 {
		t.Fatalf("stored = %+v, want rate 500000", rec.RateLimit)
	}
}

// rlRateLimitView is the GET's answer as a consumer reads it.
type rlRateLimitView struct {
	Host      string              `json:"host"`
	Settings  ratelimit.Settings  `json:"settings"`
	Defaults  ratelimit.Settings  `json:"defaults"`
	Ceiling   *ratelimit.Rule     `json:"ceiling"`
	Effective ratelimit.Effective `json:"effective"`
	Counts    struct {
		Shed    int64  `json:"shed"`
		Ceiling int64  `json:"ceiling"`
		Since   string `json:"since"`
	} `json:"counts"`
}

func rlUpsert(t *testing.T, fx *consoleFixture, box string, at time.Time, host string, row usage.EdgeRow) {
	t.Helper()
	if err := usage.UpsertEdgeDay(context.Background(), fx.rel, box, at, usage.EdgeFlush{Rows: map[string]usage.EdgeRow{host: row}}); err != nil {
		t.Fatal(err)
	}
}

func TestRateLimitGet(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-get")
	pu := updateURL(fx, "bab", "shop", rlHost)
	gu := pu + "/rate-limit"
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":{"busy_at":100,"rate":500}}`); status != http.StatusOK {
		t.Fatalf("patch = %d %s", status, out)
	}

	// Two boxes' rows within the day, one row 25 hours old, and another
	// host's row that must not be counted.
	now := time.Now()
	ours := usage.EdgeRow{Account: "bab", App: "shop"}
	r1, r2, old := ours, ours, ours
	r1.RateShed, r1.RateCeiling = 3, 1
	r2.RateShed, r2.RateCeiling = 5, 2
	old.RateShed, old.RateCeiling = 1000, 1000
	rlUpsert(t, fx, "box-a", now, rlHost, r1)
	rlUpsert(t, fx, "box-a", now, "b.shop.example.com", usage.EdgeRow{Account: "bab", App: "shop", RateShed: 70})
	rlUpsert(t, fx, "box-b", now.Add(-2*time.Hour), rlHost, r2)
	rlUpsert(t, fx, "box-b", now.Add(-25*time.Hour), rlHost, old)

	// No catalog: the ceiling is null and the owner's numbers apply as set.
	status, _, out := rawReq(t, http.MethodGet, gu, token, "")
	if status != http.StatusOK {
		t.Fatalf("GET = %d %s", status, out)
	}
	if !strings.Contains(out, `"ceiling":null`) {
		t.Errorf("no catalog: want \"ceiling\":null in %s", out)
	}
	var v rlRateLimitView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Effective.Base.Rate != 500 {
		t.Errorf("no catalog: effective rate = %d, want 500", v.Effective.Base.Rate)
	}

	fx.srv.cfg.PlanCatalog = rlCatalog(t)
	governOps(fx) // the fixture account is ops
	status, _, out = rawReq(t, http.MethodGet, gu, token, "")
	if status != http.StatusOK {
		t.Fatalf("GET = %d %s", status, out)
	}
	v = rlRateLimitView{}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Host != rlHost {
		t.Errorf("host = %q", v.Host)
	}
	if !reflect.DeepEqual(v.Settings, ratelimit.Settings{BusyAt: 100, Rule: ratelimit.Rule{Rate: 500}}) {
		t.Errorf("settings = %+v", v.Settings)
	}
	if !reflect.DeepEqual(v.Defaults, ratelimit.Defaults) {
		t.Errorf("defaults = %+v, want %+v", v.Defaults, ratelimit.Defaults)
	}
	if v.Ceiling == nil || *v.Ceiling != (ratelimit.Rule{ClientShare: 8, Rate: 400, Burst: 2000}) {
		t.Errorf("ceiling = %+v", v.Ceiling)
	}
	want := ratelimit.Resolve(v.Settings, ratelimit.Ceiling{ClientShare: 8, Rate: 400, Burst: 2000})
	if !reflect.DeepEqual(v.Effective, want) || v.Effective.Base.Rate != 400 || v.Effective.BusyAt != 100 {
		t.Errorf("effective = %+v, want %+v", v.Effective, want)
	}
	if v.Counts.Shed != 8 || v.Counts.Ceiling != 3 {
		t.Errorf("counts = %+v, want shed 8 ceiling 3 (two boxes, nothing 25h old, no other host)", v.Counts)
	}
	since, err := time.Parse(time.RFC3339, v.Counts.Since)
	if err != nil {
		t.Fatalf("since %q: %v", v.Counts.Since, err)
	}
	if d := since.Sub(now.Add(-24 * time.Hour)); d < -time.Second || d > time.Minute {
		t.Errorf("since = %s, want about %s", since, now.Add(-24*time.Hour).UTC())
	}
	if !strings.HasSuffix(v.Counts.Since, "Z") {
		t.Errorf("since = %q, want UTC", v.Counts.Since)
	}

	// A host that names no record answers the instance GET's own 404.
	status, h, out := rawReq(t, http.MethodGet, updateURL(fx, "bab", "shop", "none.shop.example.com")+"/rate-limit", token, "")
	assertNotFound(t, "GET rate-limit for a host with no record", canonicalNotFound(t), status, h, out)
}

// TestRateLimitCountsWindow pins the 24-hour window at a fixed clock: an
// hour bucket counts when any of it falls inside the window, the window
// reaches into yesterday's day object, and a row for the same host under
// another account or app is not this instance's.
func TestRateLimitCountsWindow(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Date(2026, 10, 24, 10, 30, 0, 0, time.UTC)
	ours := usage.EdgeRow{Account: "bab", App: "shop"}
	at := func(day, hour int) time.Time { return time.Date(2026, 10, day, hour, 5, 0, 0, time.UTC) }
	row := func(base usage.EdgeRow, shed, ceil int64) usage.EdgeRow {
		base.RateShed, base.RateCeiling = shed, ceil
		return base
	}
	rlUpsert(t, fx, "box-a", at(24, 10), rlHost, row(ours, 1, 0))                                         // this hour
	rlUpsert(t, fx, "box-a", at(23, 10), rlHost, row(ours, 10, 0))                                        // 10:00-11:00 yesterday overlaps
	rlUpsert(t, fx, "box-b", at(23, 9), rlHost, row(ours, 100, 100))                                      // ends at 10:00 yesterday: out
	rlUpsert(t, fx, "box-b", at(23, 23), rlHost, row(ours, 0, 1000))                                      // in
	rlUpsert(t, fx, "box-c", at(24, 1), rlHost, row(usage.EdgeRow{Account: "bac", App: "shop"}, 7, 7))    // another account
	rlUpsert(t, fx, "box-c", at(24, 2), "x"+rlHost, row(ours, 9, 9))                                      // another host
	rlUpsert(t, fx, "box-c", at(24, 3), rlHost, row(usage.EdgeRow{Account: "bab", App: "other"}, 11, 11)) // another app

	acct, err := fx.st.AccountBySqid("bab")
	if err != nil || acct == nil {
		t.Fatalf("ops account: %v", err)
	}
	got, err := fx.srv.rateLimitCounts(context.Background(), acct, "shop", rlHost, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Shed != 11 || got.Ceiling != 1000 || got.Since != "2026-10-23T10:30:00Z" {
		t.Fatalf("counts = %+v, want shed 11 ceiling 1000 since 2026-10-23T10:30:00Z", got)
	}
}

// A host re-owned within an hour: the GET shows the new owner only its own
// refusals, never the previous owner's, from the same box's same hour row.
func TestRateLimitGetSameHourOwnerChange(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-owner")
	now := time.Now()
	rlUpsert(t, fx, "box-a", now, rlHost, usage.EdgeRow{Account: "bac", App: "shop", Requests: 90, RateShed: 50, RateCeiling: 40})
	rlUpsert(t, fx, "box-a", now, rlHost, usage.EdgeRow{Account: "bab", App: "shop", Requests: 3, RateShed: 2})
	status, _, out := rawReq(t, http.MethodGet, updateURL(fx, "bab", "shop", rlHost)+"/rate-limit", token, "")
	if status != http.StatusOK {
		t.Fatalf("GET = %d %s", status, out)
	}
	var v rlRateLimitView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Counts.Shed != 2 || v.Counts.Ceiling != 0 {
		t.Fatalf("counts = %+v, want shed 2 ceiling 0: the previous owner's refusals are not this owner's", v.Counts)
	}
}

// The instance GET carries the record's rate_limit as stored, and reads no
// usage: `carlos ratelimit set` overlays its flags on this, so a usage
// object that does not decode (which fails the rate-limit GET) cannot block
// a settings change.
func TestRateLimitInstanceGetCarriesSettings(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-record")
	pu := updateURL(fx, "bab", "shop", rlHost)
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"rate_limit":{"rate":500}}`); status != http.StatusOK {
		t.Fatalf("patch = %d %s", status, out)
	}
	if _, err := fx.rel.Put(context.Background(), usage.EdgeDayKey("box-b", usage.DayOf(time.Now())), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	status, _, out := rawReq(t, http.MethodGet, pu, token, "")
	if status != http.StatusOK {
		t.Fatalf("instance GET = %d %s", status, out)
	}
	var rec struct {
		RateLimit *ratelimit.Settings `json:"rate_limit"`
	}
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.RateLimit == nil || !reflect.DeepEqual(*rec.RateLimit, ratelimit.Settings{Rule: ratelimit.Rule{Rate: 500}}) {
		t.Fatalf("instance GET rate_limit = %+v, want rate 500 only: %s", rec.RateLimit, out)
	}
}

// A box's day object that does not decode fails the GET with its usage 502
// rather than answering a short total that reads as fewer refusals.
func TestRateLimitGetMalformedDay502(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-malformed")
	now := time.Now()
	rlUpsert(t, fx, "box-a", now, rlHost, usage.EdgeRow{Account: "bab", App: "shop", RateShed: 3})
	if _, err := fx.rel.Put(context.Background(), usage.EdgeDayKey("box-b", usage.DayOf(now)), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	status, _, out := rawReq(t, http.MethodGet, updateURL(fx, "bab", "shop", rlHost)+"/rate-limit", token, "")
	if status != http.StatusBadGateway || jsonErrorText(t, out) != "could not read the instance's usage" {
		t.Fatalf("GET with a malformed day = %d %s, want 502 could not read the instance's usage", status, out)
	}
}
