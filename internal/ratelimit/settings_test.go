package ratelimit

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidateRefuses(t *testing.T) {
	nine := make([]PathRule, 9)
	for i := range nine {
		nine[i] = PathRule{Prefix: "/p" + string(rune('a'+i)) + "/"}
	}
	cases := []struct {
		name string
		s    Settings
		want string // the field the error names
	}{
		{"negative busy_at", Settings{BusyAt: -1}, "rate_limit.busy_at"},
		{"negative client_share", Settings{Rule: Rule{ClientShare: -1}}, "rate_limit.client_share"},
		{"negative rate", Settings{Rule: Rule{Rate: -1}}, "rate_limit.rate"},
		{"negative burst", Settings{Rule: Rule{Burst: -1}}, "rate_limit.burst"},
		{"busy_at too big", Settings{BusyAt: MaxValue + 1}, "rate_limit.busy_at"},
		{"rate too big", Settings{Rule: Rule{Rate: MaxValue + 1}}, "rate_limit.rate"},
		{"path field negative", Settings{Paths: []PathRule{{Prefix: "/a/"}, {Prefix: "/b/", Rule: Rule{Burst: -5}}}}, "rate_limit.paths[1].burst"},
		{"path field too big", Settings{Paths: []PathRule{{Prefix: "/a/", Rule: Rule{ClientShare: MaxValue + 1}}}}, "rate_limit.paths[0].client_share"},
		{"nine paths", Settings{Paths: nine}, "rate_limit.paths"},
		{"no leading slash", Settings{Paths: []PathRule{{Prefix: "/ok/"}, {Prefix: "/x/"}, {Prefix: "api/"}}}, "rate_limit.paths[2].prefix"},
		{"duplicate prefix", Settings{Paths: []PathRule{{Prefix: "/api/"}, {Prefix: "/api/"}}}, "rate_limit.paths[1].prefix"},
		{"empty prefix", Settings{Paths: []PathRule{{Prefix: ""}}}, "rate_limit.paths[0].prefix"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.s.Validate()
			if err == nil {
				t.Fatal("Validate accepted it")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not name %q", err, c.want)
			}
		})
	}
}

func TestValidateAccepts(t *testing.T) {
	eight := make([]PathRule, MaxPaths)
	for i := range eight {
		eight[i] = PathRule{Prefix: "/p" + string(rune('a'+i)) + "/"}
	}
	for name, s := range map[string]Settings{
		"zero":     {},
		"defaults": Defaults,
		"max":      {BusyAt: MaxValue, Rule: Rule{ClientShare: MaxValue, Rate: MaxValue, Burst: MaxValue}},
		"eight":    {Paths: eight},
	} {
		if err := s.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCanonicalRoundTrip(t *testing.T) {
	s := Settings{
		BusyAt: 10,
		Rule:   Rule{Rate: 50},
		Paths: []PathRule{
			{Prefix: "/b/", Rule: Rule{Burst: 7}},
			{Prefix: "/a/", Rule: Rule{ClientShare: 3}},
		},
	}
	orig := append([]PathRule(nil), s.Paths...)
	got, err := Parse(s.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	want := s
	want.Paths = []PathRule{orig[1], orig[0]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(s.Paths, orig) {
		t.Fatal("Canonical reordered the caller's Paths")
	}
	// Two spellings of the same settings share one canonical form.
	flipped := s
	flipped.Paths = []PathRule{orig[1], orig[0]}
	if s.Canonical() != flipped.Canonical() {
		t.Fatalf("canonical forms differ: %q vs %q", s.Canonical(), flipped.Canonical())
	}

	if c := (Settings{}).Canonical(); c != "" {
		t.Fatalf("zero Canonical = %q, want empty", c)
	}
	z, err := Parse("")
	if err != nil || !reflect.DeepEqual(z, Settings{}) {
		t.Fatalf("Parse(\"\") = %+v, %v", z, err)
	}
	if _, err := Parse("{bad"); err == nil {
		t.Fatal("Parse accepted malformed JSON")
	}
}

func TestResolveFillsDefaults(t *testing.T) {
	got := Resolve(Settings{}, Ceiling{})
	want := Effective{BusyAt: 64, Base: Rule{ClientShare: 16, Rate: 300, Burst: 1000}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Resolve = %+v, want %+v", got, want)
	}
}

func TestResolvePathInheritsBase(t *testing.T) {
	s := Settings{
		Rule:  Rule{Rate: 500},
		Paths: []PathRule{{Prefix: "/api/", Rule: Rule{ClientShare: 32}}},
	}
	e := Resolve(s, Ceiling{})
	if len(e.Paths) != 1 {
		t.Fatalf("paths = %+v", e.Paths)
	}
	want := Rule{ClientShare: 32, Rate: 500, Burst: 1000}
	if e.Paths[0].Rule != want {
		t.Fatalf("/api/ = %+v, want %+v", e.Paths[0].Rule, want)
	}
}

func TestResolveClampsToCeiling(t *testing.T) {
	s := Settings{
		BusyAt: 5000,
		Rule:   Rule{Rate: 5000, Burst: 9000},
		Paths:  []PathRule{{Prefix: "/api/", Rule: Rule{Rate: 8000}}},
	}
	e := Resolve(s, Ceiling{Rate: 2000})
	if e.Base.Rate != 2000 || e.Paths[0].Rate != 2000 {
		t.Fatalf("rates = %d, %d, want 2000", e.Base.Rate, e.Paths[0].Rate)
	}
	if e.Base.Burst != 9000 || e.Paths[0].Burst != 9000 {
		t.Fatalf("bursts = %d, %d, want 9000", e.Base.Burst, e.Paths[0].Burst)
	}
	if e.BusyAt != 5000 {
		t.Fatalf("BusyAt = %d, want it left alone", e.BusyAt)
	}

	// A ceiling also catches the defaults, and clamps the other two fields.
	e = Resolve(Settings{}, Ceiling{ClientShare: 4, Burst: 1000})
	if e.Base.ClientShare != 4 || e.Base.Burst != 1000 || e.Base.Rate != 300 {
		t.Fatalf("base = %+v", e.Base)
	}
}

// A ceiling never pushes the backstop below the platform default (§9 ruling
// 1): a rate or burst ceiling under the default is raised to it. The owner
// may still set their own lower values, and the share ceiling has no floor.
func TestResolveCeilingNeverBelowDefaults(t *testing.T) {
	s := Settings{
		Rule:  Rule{ClientShare: 32, Rate: 5000, Burst: 9000},
		Paths: []PathRule{{Prefix: "/api/", Rule: Rule{Rate: 8000}}},
	}
	e := Resolve(s, Ceiling{ClientShare: 4, Rate: 1, Burst: 1})
	want := Rule{ClientShare: 4, Rate: Defaults.Rate, Burst: Defaults.Burst}
	if e.Base != want || e.Paths[0].Rule != want {
		t.Fatalf("base %+v, /api/ %+v, want %+v for both", e.Base, e.Paths[0].Rule, want)
	}

	e = Resolve(Settings{Rule: Rule{Rate: 10, Burst: 20}}, Ceiling{Rate: 1, Burst: 1})
	if e.Base.Rate != 10 || e.Base.Burst != 20 {
		t.Fatalf("owner's own lower values = %+v, want rate 10 burst 20", e.Base)
	}
}

func TestRuleForLongestPrefix(t *testing.T) {
	s := Settings{Paths: []PathRule{
		{Prefix: "/api/", Rule: Rule{Rate: 10}},
		{Prefix: "/api/v2/", Rule: Rule{Rate: 20}},
	}}
	e := Resolve(s, Ceiling{})
	for _, c := range []struct {
		path   string
		rate   int
		prefix string // "" expects Base
	}{
		{"/api/v2/x", 20, "/api/v2/"},
		{"/api/x", 10, "/api/"},
		{"/api", 300, ""},
		{"/API/x", 300, ""},
		{"/", 300, ""},
	} {
		prefix, r := e.RuleFor(c.path)
		if r.Rate != c.rate {
			t.Errorf("%s: rate %d, want %d", c.path, r.Rate, c.rate)
		}
		if prefix != c.prefix {
			t.Errorf("%s: prefix %q, want %q", c.path, prefix, c.prefix)
		}
	}
}
