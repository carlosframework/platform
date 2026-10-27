package plans

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ratelimit"
)

func TestCatalogRefusesRateCeilingBelowDefault(t *testing.T) {
	base := exampleBytes(t)
	inPlan := `"running_things": 3,`
	inCeil := `"idle_seconds": 900
  }`
	cases := []struct {
		name, body, wantIn, wantField string
	}{
		{"plan rate", strings.Replace(base, inPlan, inPlan+` "rate_per_second": 100,`, 1), `plan "free"`, "rate_per_second"},
		{"plan burst", strings.Replace(base, inPlan, inPlan+` "rate_burst": 10,`, 1), `plan "free"`, "rate_burst"},
		{"ceilings rate", strings.Replace(base, inCeil, `"idle_seconds": 900, "rate_per_second": 100
  }`, 1), "ceilings", "rate_per_second"},
		{"ceilings burst", strings.Replace(base, inCeil, `"idle_seconds": 900, "rate_burst": 10
  }`, 1), "ceilings", "rate_burst"},
		{"negative share", strings.Replace(base, inPlan, inPlan+` "rate_client_share": -1,`, 1), `plan "free"`, "negative"},
		{"negative rate", strings.Replace(base, inPlan, inPlan+` "rate_per_second": -300,`, 1), `plan "free"`, "negative"},
	}
	for _, tc := range cases {
		if tc.body == base {
			t.Fatalf("%s: replacement did not apply", tc.name)
		}
		_, err := ParseCatalog([]byte(tc.body))
		if err == nil {
			t.Errorf("%s: ParseCatalog accepted it", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.wantIn) || !strings.Contains(err.Error(), tc.wantField) {
			t.Errorf("%s: error %q should name %s and %s", tc.name, err, tc.wantIn, tc.wantField)
		}
	}

	// The default itself, a share below the default and a value above all pass.
	ok := strings.Replace(base, inPlan, inPlan+` "rate_client_share": 4, "rate_per_second": 300, "rate_burst": 5000,`, 1)
	c, err := ParseCatalog([]byte(ok))
	if err != nil {
		t.Fatalf("rate_client_share 4, rate_per_second 300, rate_burst 5000: %v", err)
	}
	want := ratelimit.Ceiling{ClientShare: 4, Rate: 300, Burst: 5000}
	if got := c.Plans["free"].Limits.RateCeiling(); got != want {
		t.Fatalf("RateCeiling = %+v, want %+v", got, want)
	}
}

func TestPackCannotAddRateFields(t *testing.T) {
	base := exampleBytes(t)
	for _, f := range []string{`"rate_per_second": 500`, `"rate_burst": 2000`, `"rate_client_share": 20`} {
		body := strings.Replace(base, `{"running_things": 5}`, `{"running_things": 5, `+f+`}`, 1)
		if body == base {
			t.Fatalf("%s: replacement did not apply", f)
		}
		if _, err := ParseCatalog([]byte(body)); err == nil {
			t.Errorf("a pack adding %s was accepted", f)
		}
	}
}

func TestEffectiveClampsRateFields(t *testing.T) {
	c := exampleCatalog(t)
	p := c.Plans["personal"]
	p.Limits.RateClientShare = 40
	p.Limits.RatePerSecond = 1000
	p.Limits.RateBurst = 4000
	c.Plans["personal"] = p
	c.Ceilings.RateClientShare = 30
	c.Ceilings.RatePerSecond = 500
	c.Ceilings.RateBurst = 2000

	got, err := c.Effective("personal", nil, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ratelimit.Ceiling{ClientShare: 30, Rate: 500, Burst: 2000}); got.RateCeiling() != want {
		t.Fatalf("clamped = %+v, want %+v", got.RateCeiling(), want)
	}

	got, err = c.Effective("personal", nil, &Limits{RateClientShare: 60, RatePerSecond: 5000, RateBurst: 9000}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ratelimit.Ceiling{ClientShare: 60, Rate: 5000, Burst: 9000}); got.RateCeiling() != want {
		t.Fatalf("sponsored = %+v, want %+v (sponsored is not clamped)", got.RateCeiling(), want)
	}

	// A sponsored zero is unset: the clamped plan value stands.
	got, err = c.Effective("personal", nil, &Limits{RatePerSecond: 5000}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ratelimit.Ceiling{ClientShare: 30, Rate: 5000, Burst: 2000}); got.RateCeiling() != want {
		t.Fatalf("partly sponsored = %+v, want %+v", got.RateCeiling(), want)
	}
}

func TestEffectiveRateZeroUnderCeilingTakesTheCeiling(t *testing.T) {
	c := exampleCatalog(t)
	c.Ceilings.RateClientShare = 30
	c.Ceilings.RatePerSecond = 500
	c.Ceilings.RateBurst = 2000

	// "free" sets no rate fields: the ceiling applies, it is not unlimited.
	got, err := c.Effective("free", nil, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ratelimit.Ceiling{ClientShare: 30, Rate: 500, Burst: 2000}); got.RateCeiling() != want {
		t.Fatalf("unset plan = %+v, want the catalog ceiling %+v", got.RateCeiling(), want)
	}

	// Each field on its own: the others stay as the plan set them.
	for name, tc := range map[string]struct {
		set  func(*Limits)
		want ratelimit.Ceiling
	}{
		"client share": {func(l *Limits) { l.RatePerSecond, l.RateBurst = 400, 1500 }, ratelimit.Ceiling{ClientShare: 30, Rate: 400, Burst: 1500}},
		"rate":         {func(l *Limits) { l.RateClientShare, l.RateBurst = 10, 1500 }, ratelimit.Ceiling{ClientShare: 10, Rate: 500, Burst: 1500}},
		"burst":        {func(l *Limits) { l.RateClientShare, l.RatePerSecond = 10, 400 }, ratelimit.Ceiling{ClientShare: 10, Rate: 400, Burst: 2000}},
	} {
		p := c.Plans["personal"]
		p.Limits.RateClientShare, p.Limits.RatePerSecond, p.Limits.RateBurst = 0, 0, 0
		tc.set(&p.Limits)
		c.Plans["personal"] = p
		got, err := c.Effective("personal", nil, nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got.RateCeiling() != tc.want {
			t.Errorf("zero %s: %+v, want %+v", name, got.RateCeiling(), tc.want)
		}
	}

	// A sponsored override still lifts it, and no ceiling stays zero.
	got, err = c.Effective("free", nil, &Limits{RatePerSecond: 5000}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.RatePerSecond != 5000 {
		t.Fatalf("sponsored rate = %d, want 5000", got.RatePerSecond)
	}
	c.Ceilings.RateClientShare, c.Ceilings.RatePerSecond, c.Ceilings.RateBurst = 0, 0, 0
	got, err = c.Effective("free", nil, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.RateCeiling() != (ratelimit.Ceiling{}) {
		t.Fatalf("no plan value and no ceiling = %+v, want zero", got.RateCeiling())
	}
}

// A rate field of zero on the plan side is unlimited, so a sponsored value,
// however large, can only be stricter: the result stays unlimited. Plan 0
// and sponsored 1 is not 1.
func TestEffectiveSponsoredKeepsUnlimitedRate(t *testing.T) {
	c := exampleCatalog(t)
	if c.Ceilings.RateClientShare != 0 || c.Ceilings.RatePerSecond != 0 || c.Ceilings.RateBurst != 0 {
		t.Fatalf("example catalog has rate ceilings %+v; this test needs none", c.Ceilings.RateCeiling())
	}
	got, err := c.Effective("free", nil, &Limits{RateClientShare: 1, RatePerSecond: 1, RateBurst: 1}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.RateCeiling() != (ratelimit.Ceiling{}) {
		t.Fatalf("unlimited plan with sponsored 1s = %+v, want unlimited (zero)", got.RateCeiling())
	}

	// One field unlimited, the others set: only the unlimited one stays zero.
	p := c.Plans["personal"]
	p.Limits.RateClientShare, p.Limits.RatePerSecond, p.Limits.RateBurst = 20, 0, 1500
	c.Plans["personal"] = p
	got, err = c.Effective("personal", nil, &Limits{RateClientShare: 40, RatePerSecond: 400, RateBurst: 1200}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ratelimit.Ceiling{ClientShare: 40, Rate: 0, Burst: 1500}); got.RateCeiling() != want {
		t.Fatalf("mixed = %+v, want %+v", got.RateCeiling(), want)
	}
}
