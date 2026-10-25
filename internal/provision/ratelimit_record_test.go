package provision

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ratelimit"
)

func TestValidateShapeRateLimit(t *testing.T) {
	base := Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop",
		Account: "ops", Channel: "stable"}

	// A nil pointer, the zero value and a sane value all pass.
	for name, rl := range map[string]*ratelimit.Settings{
		"nil":   nil,
		"zero":  {},
		"valid": {BusyAt: 10, Rule: ratelimit.Rule{Rate: 50}, Paths: []ratelimit.PathRule{{Prefix: "/api/", Rule: ratelimit.Rule{Rate: 5}}}},
	} {
		rec := base
		rec.RateLimit = rl
		if err := ValidateShape(rec); err != nil {
			t.Errorf("%s: ValidateShape = %v, want nil", name, err)
		}
	}

	// Nine paths is one past MaxPaths.
	var nine []ratelimit.PathRule
	for i := 0; i < ratelimit.MaxPaths+1; i++ {
		nine = append(nine, ratelimit.PathRule{Prefix: "/p" + string(rune('a'+i))})
	}
	for name, rl := range map[string]*ratelimit.Settings{
		"nine paths":     {Paths: nine},
		"negative rate":  {Rule: ratelimit.Rule{Rate: -1}},
		"relative path":  {Paths: []ratelimit.PathRule{{Prefix: "api"}}},
		"value too high": {BusyAt: ratelimit.MaxValue + 1},
	} {
		rec := base
		rec.RateLimit = rl
		err := ValidateShape(rec)
		if err == nil {
			t.Errorf("%s: ValidateShape = nil, want an error", name)
			continue
		}
		if !strings.Contains(err.Error(), "rate_limit") {
			t.Errorf("%s: error %q does not name rate_limit", name, err)
		}
	}
}

// A record written before the field existed has no rate_limit key. It must
// decode to nil, and its column must be the empty string: the defaults.
func TestRecordWithoutRateLimitDecodes(t *testing.T) {
	body := `{"schema":1,"host":"shop.example.com","slug":"shop","app":"shop","account":"ops","channel":"stable"}`
	var rec Record
	if err := json.Unmarshal([]byte(body), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.RateLimit != nil {
		t.Errorf("RateLimit = %+v, want nil", rec.RateLimit)
	}
	if got := rec.RateLimitColumn(); got != "" {
		t.Errorf("RateLimitColumn = %q, want empty", got)
	}
	// And a nil one marshals without the key, so an untouched record's bytes do not change.
	out, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "rate_limit") {
		t.Errorf("marshalled record carries rate_limit: %s", out)
	}
}

func TestRecordRateLimitColumn(t *testing.T) {
	zero := Record{RateLimit: &ratelimit.Settings{}}
	if got := zero.RateLimitColumn(); got != "" {
		t.Errorf("zero Settings column = %q, want empty", got)
	}
	s := ratelimit.Settings{Rule: ratelimit.Rule{Rate: 50}}
	rec := Record{RateLimit: &s}
	if got, want := rec.RateLimitColumn(), s.Canonical(); got != want || got == "" {
		t.Errorf("column = %q, want %q", got, want)
	}
	var rec2 Record
	if err := json.Unmarshal([]byte(`{"rate_limit":{"rate":50}}`), &rec2); err != nil {
		t.Fatal(err)
	}
	if rec2.RateLimit == nil || rec2.RateLimit.Rate != 50 {
		t.Errorf("decoded RateLimit = %+v", rec2.RateLimit)
	}
}
