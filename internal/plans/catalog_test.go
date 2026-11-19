package plans

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

const examplePath = "testdata/example-catalog.json"

func exampleCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := LoadCatalog(examplePath)
	if err != nil {
		t.Fatalf("load example catalog: %v", err)
	}
	return c
}

func exampleBytes(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseExampleCatalog(t *testing.T) {
	c := exampleCatalog(t)
	if got := c.Plans["free"].Limits.RunningThings; got != 3 {
		t.Fatalf("free running_things = %d, want 3", got)
	}
	if c.DefaultPlan != "free" || c.FreeAccountsPerPerson != 1 {
		t.Fatalf("default_plan %q, free_accounts_per_person %d", c.DefaultPlan, c.FreeAccountsPerPerson)
	}
}

func TestParseCatalogRefuses(t *testing.T) {
	base := exampleBytes(t)
	cases := map[string]string{
		"empty version":             strings.Replace(base, `"version": "2026-11-14-v1"`, `"version": ""`, 1),
		"default plan missing":      strings.Replace(base, `"default_plan": "free"`, `"default_plan": "gold"`, 1),
		"pack offered not defined":  strings.Replace(base, `["apps", "disk", "storage", "email", "bandwidth"]`, `["apps", "seats"]`, 1),
		"pack adds idle":            strings.Replace(base, `{"running_things": 5}`, `{"running_things": 5, "idle_seconds": 60}`, 1),
		"pack adds memory tier":     strings.Replace(base, `{"running_things": 5}`, `{"memory_tier": "default"}`, 1),
		"pack adds a bool":          strings.Replace(base, `{"running_things": 5}`, `{"custom_domains": true}`, 1),
		"max quantity zero":         strings.Replace(base, `{"running_things": 5}, "max_quantity": 20`, `{"running_things": 5}, "max_quantity": 0`, 1),
		"unknown memory tier":       strings.Replace(base, `"memory_tier": "small"`, `"memory_tier": "tiny"`, 1),
		"unknown field":             strings.Replace(base, `"default_plan": "free",`, `"default_plan": "free", "surprise": 1,`, 1),
		"no plans":                  `{"version": "v", "default_plan": "free", "plans": {}}`,
		"negative running things":   strings.Replace(base, `"running_things": 3,`, `"running_things": -3,`, 1),
		"pack adds negative amount": strings.Replace(base, `{"email_per_day": 1000}`, `{"email_per_day": -1000}`, 1),
		"negative max members":      strings.Replace(base, `"max_members": 3,`, `"max_members": -1,`, 1),
		"name starts with a digit":  strings.Replace(base, `"name": "Teams",`, `"name": "1 Teams",`, 1),
		"name too long":             strings.Replace(base, `"name": "Teams",`, `"name": "`+strings.Repeat("T", 41)+`",`, 1),
		"name with markup":          strings.Replace(base, `"name": "Teams",`, `"name": "Teams<b>",`, 1),
		"negative plan ceiling":     strings.Replace(base, `"ceilings": {"running_things": 400,`, `"ceilings": {"running_things": -400,`, 1),
		"plan ceiling rate low":     strings.Replace(base, `"ceilings": {"running_things": 400,`, `"ceilings": {"rate_per_second": 1, "running_things": 400,`, 1),
	}
	for name, body := range cases {
		if body == base {
			t.Fatalf("%s: replacement did not apply", name)
		}
		if _, err := ParseCatalog([]byte(body)); err == nil {
			t.Errorf("%s: ParseCatalog accepted it", name)
		}
	}
}

func TestCatalogIDChangesWithContent(t *testing.T) {
	base := exampleBytes(t)
	a, err := ParseCatalog([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseCatalog([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() != again.ID() {
		t.Fatalf("same bytes, different IDs: %s vs %s", a.ID(), again.ID())
	}
	if !strings.HasPrefix(a.ID(), "2026-11-14-v1@") || len(a.ID()) != len("2026-11-14-v1@")+12 {
		t.Fatalf("ID shape: %q", a.ID())
	}
	changed, err := ParseCatalog([]byte(strings.Replace(base, `"running_things": 3,`, `"running_things": 4,`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if changed.ID() == a.ID() {
		t.Fatal("content changed without a version bump but the ID did not move")
	}
	reformatted := strings.Join(strings.Fields(base), " ")
	reformatted = strings.Replace(reformatted, `"free_accounts_per_person": 1, "plans"`, `"plans"`, 1)
	reformatted = strings.Replace(reformatted, `"version": "2026-11-14-v1",`, `"free_accounts_per_person": 1, "version": "2026-11-14-v1",`, 1)
	r, err := ParseCatalog([]byte(reformatted))
	if err != nil {
		t.Fatal(err)
	}
	if r.ID() != a.ID() {
		t.Fatalf("whitespace and key order changed the ID: %s vs %s", r.ID(), a.ID())
	}
}

func TestEffectivePlanOnly(t *testing.T) {
	c := exampleCatalog(t)
	got, err := c.Effective("free", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != c.Plans["free"].Limits {
		t.Fatalf("got %+v, want %+v", got, c.Plans["free"].Limits)
	}
}

func TestEffectiveAddsPacks(t *testing.T) {
	c := exampleCatalog(t)
	got, err := c.Effective("personal", map[string]int{"apps": 2, "email": 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunningThings != 35 || got.EmailPerDay != 2000 {
		t.Fatalf("running_things %d (want 35), email_per_day %d (want 2000)", got.RunningThings, got.EmailPerDay)
	}
}

func TestEffectiveClampsToCeilings(t *testing.T) {
	c := exampleCatalog(t)
	got, err := c.Effective("personal", map[string]int{"apps": 20, "email": 20}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunningThings != 125 {
		t.Fatalf("running_things %d, want 125", got.RunningThings)
	}
	if got.EmailPerDay != 10000 {
		t.Fatalf("email_per_day %d, want the 10000 ceiling", got.EmailPerDay)
	}
	c.Ceilings.RunningThings = 100
	got, err = c.Effective("personal", map[string]int{"apps": 20}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunningThings != 100 {
		t.Fatalf("running_things %d, want the 100 ceiling", got.RunningThings)
	}
}

func TestEffectiveRefuses(t *testing.T) {
	c := exampleCatalog(t)
	cases := []struct {
		name  string
		plan  string
		packs map[string]int
		want  error
	}{
		{"unknown plan", "gold", nil, ErrUnknownPlan},
		{"unknown pack", "personal", map[string]int{"seats": 1}, ErrUnknownPack},
		{"pack not offered", "free", map[string]int{"apps": 1}, ErrPackNotOffered},
		{"above max", "personal", map[string]int{"apps": 21}, ErrPackQuantity},
		{"negative", "personal", map[string]int{"apps": -1}, ErrPackQuantity},
		{"zero", "personal", map[string]int{"apps": 0}, ErrPackQuantity},
	}
	for _, tc := range cases {
		if _, err := c.Effective(tc.plan, tc.packs, nil); !errors.Is(err, tc.want) {
			t.Errorf("%s: err %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestEffectiveSponsoredTakesTheMoreGenerous(t *testing.T) {
	c := exampleCatalog(t)
	got, err := c.Effective("personal", nil, &Limits{RunningThings: 300, EmailPerDay: 20})
	if err != nil {
		t.Fatal(err)
	}
	if got.RunningThings != 300 {
		t.Fatalf("running_things %d, want 300 (sponsored is not clamped)", got.RunningThings)
	}
	if got.EmailPerDay != 1000 {
		t.Fatalf("email_per_day %d, want the plan's 1000", got.EmailPerDay)
	}
	got, err = c.Effective("free", nil, &Limits{CustomDomains: true, MemoryTier: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.CustomDomains || got.MemoryTier != "default" {
		t.Fatalf("custom_domains %v, memory_tier %q", got.CustomDomains, got.MemoryTier)
	}
}

func TestEffectiveSponsoredZeroIsUnset(t *testing.T) {
	c := exampleCatalog(t)
	got, err := c.Effective("free", nil, &Limits{RunningThings: 40})
	if err != nil {
		t.Fatal(err)
	}
	if got.MinScheduleSeconds != 900 || got.RunningThings != 40 {
		t.Fatalf("min_schedule_seconds %d (want 900), running_things %d (want 40)", got.MinScheduleSeconds, got.RunningThings)
	}
	got, err = c.Effective("free", nil, &Limits{MinScheduleSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	if got.MinScheduleSeconds != 60 {
		t.Fatalf("min_schedule_seconds %d, want 60", got.MinScheduleSeconds)
	}
}

// Astra plans-1 finding 5: an accepted catalog with a huge pack increment
// must never wrap to a negative limit that the ceiling cannot correct.
func TestEffectiveRefusesOverflow(t *testing.T) {
	c := exampleCatalog(t)
	pk := c.Packs["storage"]
	pk.Adds.StorageBytes = 1 << 62
	c.Packs["storage"] = pk
	c.Ceilings.StorageBytes = 100
	got, err := c.Effective("personal", map[string]int{"storage": 2}, nil)
	if !errors.Is(err, ErrPackQuantity) {
		t.Fatalf("err %v (limits %+v), want ErrPackQuantity", err, got)
	}
}

// sponsor_accounts_before (Paul, 2026-10-31): optional, RFC 3339, and a
// catalog without it keeps the ID it had.
func TestCatalogSponsorAccountsBefore(t *testing.T) {
	base := exampleBytes(t)
	plain, err := ParseCatalog([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if !plain.SponsorCutoff().IsZero() {
		t.Fatalf("unset cutoff = %v", plain.SponsorCutoff())
	}
	// The ID of a catalog without the field is the one it had before the
	// field existed, so turning this code on republishes nothing.
	canon, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(canon), "sponsor") {
		t.Fatalf("the canonical form of a catalog without the field names it: %s", canon)
	}
	withField := strings.Replace(base, `"default_plan": "free",`, `"default_plan": "free", "sponsor_accounts_before": "2026-11-01T09:00:00Z",`, 1)
	c, err := ParseCatalog([]byte(withField))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.SponsorCutoff(); !got.Equal(time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("cutoff = %v", got)
	}
	if c.ID() == plain.ID() {
		t.Fatal("adding the cutoff did not change the catalog ID")
	}
	offset, err := ParseCatalog([]byte(strings.Replace(base, `"default_plan": "free",`, `"default_plan": "free", "sponsor_accounts_before": "2026-11-01T10:00:00+01:00",`, 1)))
	if err != nil || !offset.SponsorCutoff().Equal(c.SponsorCutoff()) {
		t.Fatalf("an offset cutoff = %v, %v", offset, err)
	}
	for name, v := range map[string]string{
		"not a time": `"tomorrow"`,
		"no zone":    `"2026-11-01T09:00:00"`,
		"date only":  `"2026-11-01"`,
		"a number":   `1793523600`,
		// Accounts store their creation to the second; a fraction would
		// compare against a truncated cutoff (Astra R1 finding 4).
		"fractional second": `"2026-11-01T09:00:00.5Z"`,
		// Go's parser drops digits past the ninth, so this parses with zero
		// nanoseconds; the syntax itself is refused (Astra R2 finding 2).
		"a fraction past nine digits": `"2026-11-01T09:00:00.0000000001Z"`,
		"a zero fraction":             `"2026-11-01T09:00:00.000Z"`,
		// Go's RFC 3339 parser takes a comma fraction too (Astra R3).
		"a comma fraction":           `"2026-11-01T09:00:00,5Z"`,
		"a comma fraction past nine": `"2026-11-01T09:00:00,0000000001Z"`,
		"a lower-case t":             `"2026-11-01t09:00:00Z"`,
		"an offset without a colon":  `"2026-11-01T09:00:00+0100"`,
	} {
		body := strings.Replace(base, `"default_plan": "free",`, `"default_plan": "free", "sponsor_accounts_before": `+v+`,`, 1)
		if _, err := ParseCatalog([]byte(body)); err == nil {
			t.Errorf("%s: ParseCatalog accepted %s", name, v)
		}
	}
}

func TestLimitsPDFRendersMonth(t *testing.T) {
	l := Limits{PDFRendersMonth: 100}
	b, err := json.Marshal(l)
	if err != nil || string(b) != `{"pdf_renders_month":100}` {
		t.Fatalf("marshal = %s, %v", b, err)
	}
	var got Limits
	if err := json.Unmarshal(b, &got); err != nil || got.PDFRendersMonth != 100 {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	if err := (Limits{PDFRendersMonth: -1}).nonNegative(); err == nil {
		t.Fatal("negative PDF limit accepted")
	}
	for _, n := range []int{50, 200} {
		if got := l.generous(Limits{PDFRendersMonth: n}).PDFRendersMonth; got != max(100, n) {
			t.Fatalf("generous = %d", got)
		}
	}
}

func TestEffectivePDFCeiling(t *testing.T) {
	for _, tc := range []struct {
		name           string
		limit, ceiling int
		plan           string
		sponsored      *Limits
		want           int
	}{
		{"clamped", 200, 100, "personal", nil, 100},
		{"below", 50, 100, "personal", nil, 50},
		{"no ceiling", 200, 0, "personal", nil, 200},
		{"unlimited", 0, 100, "personal", nil, 0},
		{"sponsored", 200, 100, "personal", &Limits{PDFRendersMonth: 500}, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := exampleCatalog(t)
			p := c.Plans["personal"]
			p.Limits.PDFRendersMonth = tc.limit
			c.Plans["personal"] = p
			c.Ceilings.PDFRendersMonth = tc.ceiling
			got, err := c.Effective(tc.plan, nil, tc.sponsored)
			if err != nil || got.PDFRendersMonth != tc.want {
				t.Fatalf("PDF limit = %d, %v; want %d", got.PDFRendersMonth, err, tc.want)
			}
		})
	}
}

// A catalog with a per-member team plan (2026-10-20-v1 and earlier) is
// refused by name, not as an unknown field: it has to be replaced, with its
// price book, before this console can run.
func TestParseCatalogRefusesTeamPlans(t *testing.T) {
	body := strings.Replace(exampleBytes(t), `"name": "Teams",`, `"team": {"base": "personal", "per_member_milli": 200, "min_members": 10},`, 1)
	_, err := ParseCatalog([]byte(body))
	if err == nil || !strings.Contains(err.Error(), `plan "community" is a per-member team plan`) {
		t.Fatalf("err = %v, want the team plan refusal", err)
	}
}

// Teams (the community key) and Business are flat at what the per-member
// plans of catalog 2026-10-20-v1 gave at their minimum of 10 members: 0.2
// and 2 times Personal's pooled limits per member, and ceilings scaled the
// same way, so neither reaches more or less than before with any packs.
func TestFlatPlansKeepTheTenMemberLimits(t *testing.T) {
	c := exampleCatalog(t)
	per := c.Plans["personal"].Limits
	for _, tc := range []struct {
		plan  string
		times int64
	}{{"community", 2}, {"business", 20}} {
		l := c.Plans[tc.plan].Limits
		if int64(l.RunningThings) != tc.times*int64(per.RunningThings) || int64(l.AwakeHoursMonth) != tc.times*int64(per.AwakeHoursMonth) ||
			l.StorageBytes != tc.times*per.StorageBytes || int64(l.EmailPerDay) != tc.times*int64(per.EmailPerDay) ||
			l.BandwidthBytesMonth != tc.times*per.BandwidthBytesMonth || l.DiskBytes != per.DiskBytes {
			t.Errorf("%s limits %+v are not %d times personal's pooled limits", tc.plan, l, tc.times)
		}
		ce := c.CeilingsFor(tc.plan)
		if int64(ce.RunningThings) != tc.times*int64(c.Ceilings.RunningThings) || int64(ce.EmailPerDay) != tc.times*int64(c.Ceilings.EmailPerDay) ||
			ce.IdleSeconds != c.Ceilings.IdleSeconds {
			t.Errorf("%s ceilings %+v are not %d times the catalog's", tc.plan, ce, tc.times)
		}
		if c.Plans[tc.plan].MaxMembers != 0 {
			t.Errorf("%s caps people at %d", tc.plan, c.Plans[tc.plan].MaxMembers)
		}
	}
	if c.Plans["free"].MaxMembers != 3 || c.Plans["personal"].MaxMembers != 0 {
		t.Errorf("max_members free %d personal %d, want 3 and none", c.Plans["free"].MaxMembers, c.Plans["personal"].MaxMembers)
	}
}

// A plan's own ceilings replace the catalog's for it alone.
func TestEffectiveClampsToThePlansCeilings(t *testing.T) {
	c := exampleCatalog(t)
	all := map[string]int{"apps": 20, "email": 20}
	per, err := c.Effective("personal", all, nil)
	if err != nil || per.RunningThings != 125 || per.EmailPerDay != 10000 {
		t.Fatalf("personal = %d apps, %d email, %v; want 125 and the catalog's 10000", per.RunningThings, per.EmailPerDay, err)
	}
	com, err := c.Effective("community", all, nil)
	if err != nil || com.RunningThings != 150 || com.EmailPerDay != 20000 {
		t.Fatalf("community = %d apps, %d email, %v; want 150 and its own 20000", com.RunningThings, com.EmailPerDay, err)
	}
	bus, err := c.Effective("business", all, nil)
	if err != nil || bus.RunningThings != 600 || bus.EmailPerDay != 40000 {
		t.Fatalf("business = %d apps, %d email, %v; want 600 and 40000", bus.RunningThings, bus.EmailPerDay, err)
	}
	if got := c.CeilingsFor("nope"); got != c.Ceilings {
		t.Fatalf("an unknown plan's ceilings = %+v", got)
	}
}

func TestDisplayName(t *testing.T) {
	c := exampleCatalog(t)
	for plan, want := range map[string]string{"community": "Teams", "personal": "Personal", "free": "Free", "gone": "Gone", "": ""} {
		if got := c.DisplayName(plan); got != want {
			t.Errorf("DisplayName(%q) = %q, want %q", plan, got, want)
		}
	}
	var none *Catalog
	if got := none.DisplayName("community"); got != "Community" {
		t.Errorf("no catalog: %q", got)
	}
}

// mediaCatalogPath is the example catalog with the media allowance plan 3
// proposes (spec §7.3, decision 6): Free 30, Personal 600, Community 1,200
// and Business 12,000 media minutes a month, and a media pack of 1,000
// minutes on every paid plan. mediaBookPath prices the pack at the
// provisional USD 1200 / EUR 1000 / GBP 900 cents.
const (
	mediaCatalogPath = "testdata/media-catalog.json"
	mediaBookPath    = "testdata/media-pricebook.json"
)

func TestLimitsMediaMinutesMonth(t *testing.T) {
	l := Limits{MediaMinutesMonth: 600}
	b, err := json.Marshal(l)
	if err != nil || string(b) != `{"media_minutes_month":600}` {
		t.Fatalf("marshal = %s, %v", b, err)
	}
	var got Limits
	if err := json.Unmarshal(b, &got); err != nil || got.MediaMinutesMonth != 600 {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	if b, _ := json.Marshal(Limits{}); string(b) != `{}` {
		t.Fatalf("unset media minutes marshal as %s", b)
	}
	if err := (Limits{MediaMinutesMonth: -1}).nonNegative(); err == nil {
		t.Fatal("negative media limit accepted")
	}
	for _, n := range []int{50, 6000} {
		if got := l.generous(Limits{MediaMinutesMonth: n}).MediaMinutesMonth; got != max(600, n) {
			t.Fatalf("generous = %d", got)
		}
	}
	if got := (Limits{MediaMinutesMonth: 1000, PDFRendersMonth: 5}).additive(); got != (Limits{MediaMinutesMonth: 1000}) {
		t.Fatalf("additive = %+v", got)
	}

	c, err := LoadCatalog(mediaCatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPriceBook(mediaBookPath, c); err != nil {
		t.Fatalf("media price book: %v", err)
	}
	for plan, want := range map[string]int{"free": 30, "personal": 600, "community": 1200, "business": 12000} {
		got, err := c.Effective(plan, nil, nil)
		if err != nil || got.MediaMinutesMonth != want {
			t.Errorf("%s = %d, %v; want %d", plan, got.MediaMinutesMonth, err, want)
		}
	}
	// A pack adds 1,000 per unit, up to the ceiling.
	for _, tc := range []struct{ qty, ceiling, want int }{{1, 0, 1600}, {3, 0, 3600}, {20, 0, 20600}, {3, 2500, 2500}, {1, 2500, 1600}} {
		c, _ := LoadCatalog(mediaCatalogPath)
		c.Ceilings.MediaMinutesMonth = tc.ceiling
		got, err := c.Effective("personal", map[string]int{"media": tc.qty}, nil)
		if err != nil || got.MediaMinutesMonth != tc.want {
			t.Errorf("personal + %d media packs under ceiling %d = %d, %v; want %d", tc.qty, tc.ceiling, got.MediaMinutesMonth, err, tc.want)
		}
	}
	if _, err := c.Effective("personal", map[string]int{"media": 21}, nil); !errors.Is(err, ErrPackQuantity) {
		t.Errorf("21 media packs: %v", err)
	}
	if _, err := c.Effective("free", map[string]int{"media": 1}, nil); !errors.Is(err, ErrPackNotOffered) {
		t.Errorf("media pack on free: %v", err)
	}
	// Zero is no limit, and a pack does not turn it into 1,000.
	p := c.Plans["personal"]
	p.Limits.MediaMinutesMonth = 0
	c.Plans["personal"] = p
	if got, err := c.Effective("personal", map[string]int{"media": 2}, nil); err != nil || got.MediaMinutesMonth != 0 {
		t.Errorf("unlimited plan with packs = %d, %v; want 0", got.MediaMinutesMonth, err)
	}
	// A sponsored figure is the more generous one, unclamped; a smaller one
	// or a sponsored zero (unset) keeps the plan's.
	c, _ = LoadCatalog(mediaCatalogPath)
	c.Ceilings.MediaMinutesMonth = 700
	for sponsored, want := range map[int]int{5000: 5000, 10: 30, 0: 30} {
		if got, _ := c.Effective("free", nil, &Limits{MediaMinutesMonth: sponsored}); got.MediaMinutesMonth != want {
			t.Errorf("free sponsored %d = %d, want %d", sponsored, got.MediaMinutesMonth, want)
		}
	}
	// An unlimited plan stays unlimited under a finite sponsored figure,
	// with or without a pack (Astra T6 P2 1).
	p = c.Plans["personal"]
	p.Limits.MediaMinutesMonth = 0
	c.Plans["personal"] = p
	for _, packs := range []map[string]int{nil, {"media": 1}} {
		if got, err := c.Effective("personal", packs, &Limits{MediaMinutesMonth: 600}); err != nil || got.MediaMinutesMonth != 0 {
			t.Errorf("unlimited plan, packs %v, sponsored 600 = %d, %v; want 0 (no limit)", packs, got.MediaMinutesMonth, err)
		}
	}
	if got := (Limits{}).generous(Limits{MediaMinutesMonth: 600}).MediaMinutesMonth; got != 0 {
		t.Errorf("generous(0, 600) = %d, want 0", got)
	}
}

// TestCatalogValidationMediaPack: a pack may add media minutes (pre-flight
// F8), and still nothing outside the additive fields; a negative media
// figure is refused on a plan or a pack.
func TestCatalogValidationMediaPack(t *testing.T) {
	b, err := os.ReadFile(mediaCatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	base := string(b)
	if _, err := ParseCatalog(b); err != nil {
		t.Fatalf("media pack refused: %v", err)
	}
	for name, body := range map[string]string{
		"pack adds PDFs": strings.Replace(base, `{"media_minutes_month": 1000}`, `{"media_minutes_month": 1000, "pdf_renders_month": 10}`, 1),
		"negative pack":  strings.Replace(base, `{"media_minutes_month": 1000}`, `{"media_minutes_month": -1000}`, 1),
		"negative plan":  strings.Replace(base, `"media_minutes_month": 30,`, `"media_minutes_month": -30,`, 1),
	} {
		if body == base {
			t.Fatalf("%s: fixture line moved", name)
		}
		if _, err := ParseCatalog([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if name == "pack adds PDFs" && !strings.Contains(err.Error(), "bandwidth_bytes_month or media_minutes_month") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
