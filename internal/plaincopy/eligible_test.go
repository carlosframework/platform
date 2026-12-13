package plaincopy

import (
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
)

func TestLocalScopeTable(t *testing.T) {
	sleeper := Route{Host: "a.example.com", Hibernate: true}
	for _, tc := range []struct {
		name      string
		rt        Route
		claimsOff bool
		want      Reason
	}{
		{"a sleeper on a claims-off box", sleeper, true, OK},
		{"a sleeper on a claims-on box", sleeper, false, Claims},
		{"a sidecar", Route{Host: "a.example.com", Hibernate: true, Sidecar: true}, true, Scope},
		{"a host that does not sleep", Route{Host: "a.example.com"}, true, Scope},
		{"an HA sleeper", Route{Host: "a.example.com", Hibernate: true, HA: true}, true, HA},
		{"claims outrank scope", Route{Host: "a.example.com", Sidecar: true, HA: true}, false, Claims},
		{"scope outranks HA", Route{Host: "a.example.com", HA: true}, true, Scope},
	} {
		if got := LocalScope(tc.rt, tc.claimsOff); got != tc.want {
			t.Errorf("%s: LocalScope = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func eligibleRecord() *provision.Record {
	return &provision.Record{
		Schema: 1, Host: "a.example.com", Slug: "a", App: "shop", Account: "bab", Region: "ie",
		Channel: "stable", CreatedAt: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
	}
}

func valid(rec *provision.Record) provision.Observation {
	return provision.Observation{Present: true, Rec: rec, Verdict: provision.LifetimeValid}
}

func TestEligibleTable(t *testing.T) {
	moved := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		rec  func(*provision.Record)
		obs  func(*provision.Observation)
		want Reason
	}{
		{name: "a valid record", want: OK},
		{name: "a valid record that moved", want: OK,
			rec: func(r *provision.Record) { r.LastMove = &provision.MoveOutcome{ID: "mv_1", Outcome: "done", At: moved} }},
		{name: "kind instance, spelled out", want: OK, rec: func(r *provision.Record) { r.Kind = "instance" }},
		// What the judge answers for a host with no record and no slot.
		{name: "no record and no slot", want: RecordChanged,
			obs: func(o *provision.Observation) { *o = provision.Observation{Verdict: provision.LifetimeValid} }},
		{name: "not present", want: RecordChanged, obs: func(o *provision.Observation) { o.Present = false }},
		{name: "no decoded record", want: RecordChanged, obs: func(o *provision.Observation) { o.Rec = nil }},
		{name: "a stale lifetime", want: RecordChanged,
			obs: func(o *provision.Observation) { o.Verdict = provision.LifetimeStale }},
		{name: "a corrupt record", want: RecordChanged,
			obs: func(o *provision.Observation) { o.Verdict, o.Err = provision.LifetimeCorrupt, errors.New("corrupt") }},
		{name: "an unreadable lifetime", want: RecordChanged,
			obs: func(o *provision.Observation) { o.Verdict, o.Err = provision.LifetimeUnreadable, errors.New("read") }},
		{name: "a retired record", want: RecordChanged, rec: func(r *provision.Record) { r.Retired = true }},
		{name: "a service", want: RecordChanged, rec: func(r *provision.Record) { r.Kind = "service" }},
		{name: "a demo", want: RecordChanged, rec: func(r *provision.Record) { r.Demo = &demo.Descriptor{} }},
		{name: "another region", want: RecordChanged, rec: func(r *provision.Record) { r.Region = "us" }},
		{name: "the home region, on another region's box", want: RecordChanged, rec: func(r *provision.Record) { r.Region = "" }},
		{name: "no identity", want: RecordChanged, rec: func(r *provision.Record) { r.Account = "" }},
		{name: "high availability", want: HA, rec: func(r *provision.Record) { r.HA = true }},
		{name: "a pool", want: Scope, rec: func(r *provision.Record) { r.Pool = "big" }},
		{name: "a fleet", want: Scope, rec: func(r *provision.Record) { r.Region = "fleet/pi" }},
		// A record that is gone says so, whatever else it was.
		{name: "a retired HA record", want: RecordChanged, rec: func(r *provision.Record) { r.Retired, r.HA = true, true }},
	} {
		rec := eligibleRecord()
		if tc.rec != nil {
			tc.rec(rec)
		}
		obs := valid(rec)
		if tc.obs != nil {
			tc.obs(&obs)
		}
		id, since, got := Eligible(obs, "ie")
		if got != tc.want {
			t.Errorf("%s: Eligible = %q, want %q", tc.name, got, tc.want)
			continue
		}
		if tc.want != OK {
			if id != (Identity{}) || !since.IsZero() {
				t.Errorf("%s: a refusal answered %+v, %s", tc.name, id, since)
			}
			continue
		}
		inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		if err != nil {
			t.Fatal(err)
		}
		if want := (Identity{Account: "bab", App: "shop", Host: "a.example.com", Region: "ie", Incarnation: inc}); id != want {
			t.Errorf("%s: identity %+v, want %+v", tc.name, id, want)
		}
		if want := provision.CopySince(*rec); !since.Equal(want) {
			t.Errorf("%s: since = %s, want CopySince, %s", tc.name, since, want)
		}
	}

	// A fleet box's own region is its placement; its hosts are still out
	// of scope.
	rec := eligibleRecord()
	rec.Region = "fleet/pi"
	if _, _, got := Eligible(valid(rec), "fleet/pi"); got != Scope {
		t.Errorf("on the fleet's own box: %q, want %q", got, Scope)
	}
	// The home region's records and boxes both name it "".
	rec = eligibleRecord()
	rec.Region = ""
	if id, _, got := Eligible(valid(rec), ""); got != OK || id.Region != "" {
		t.Errorf("the home region: %q, %+v, want ok", got, id)
	}
}

// A legacy move there and back leaves the identity as it was and writes no
// LastMove: only RegionChangedAt, and so since, says the copy is a new one.
func TestEligibleLegacyMoveRoundTrip(t *testing.T) {
	rec := eligibleRecord()
	before, sinceBefore, got := Eligible(valid(rec), "ie")
	if got != OK || !sinceBefore.IsZero() {
		t.Fatalf("before: %q, since %s", got, sinceBefore)
	}
	back := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	rec.RegionChangedAt = back
	after, sinceAfter, got := Eligible(valid(rec), "ie")
	if got != OK || after != before {
		t.Fatalf("after: %q, identity %+v, want %+v", got, after, before)
	}
	if !sinceAfter.Equal(back) {
		t.Errorf("after: since = %s, want %s", sinceAfter, back)
	}
	if LifetimePrefix(after.Host, after.Incarnation, sinceAfter) == LifetimePrefix(before.Host, before.Incarnation, sinceBefore) {
		t.Error("the two copies share a key prefix")
	}
}
