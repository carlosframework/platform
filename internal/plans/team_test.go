package plans

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func effective(t *testing.T, plan string, packs map[string]int, members int) Limits {
	t.Helper()
	got, err := exampleCatalog(t).Effective(plan, packs, nil, members)
	if err != nil {
		t.Fatalf("Effective(%q, %v, %d): %v", plan, packs, members, err)
	}
	return got
}

func TestEffectiveCommunityAtMinimum(t *testing.T) {
	got := effective(t, "community", nil, 4) // billed at the minimum of 10
	if got.RunningThings != 50 || got.AwakeHoursMonth != 3000 || got.EmailPerDay != 2000 ||
		got.StorageBytes != 53687091200 || got.BandwidthBytesMonth != 107374182400 {
		t.Errorf("pooled limits = %+v", got)
	}
	if got.DiskBytes != 10737418240 || got.IdleSeconds != 900 || got.HistoryDays != 0 {
		t.Errorf("own limits: disk %d, idle %d, history %d", got.DiskBytes, got.IdleSeconds, got.HistoryDays)
	}
	if !got.CustomDomains || !got.Fleets || !got.StorageSelfServe || got.MemoryTier != MemoryDefault ||
		got.SidecarsPerApp != 5 || got.MinScheduleSeconds != 60 {
		t.Errorf("flags = %+v", got)
	}
}

func TestEffectiveCommunityTwentyThree(t *testing.T) {
	got := effective(t, "community", nil, 23)
	if got.RunningThings != 115 || got.AwakeHoursMonth != 6900 || got.EmailPerDay != 4600 ||
		got.StorageBytes != 123480309760 || got.DiskBytes != 10737418240 {
		t.Errorf("limits = %+v", got)
	}
}

func TestEffectiveBusinessScalesCeilings(t *testing.T) {
	// 2 per member x 12 members = 24: running things 25 x 24 = 600, above
	// the unscaled ceiling of 200 but under 200 x 24.
	got := effective(t, "business", nil, 12)
	if got.RunningThings != 600 || got.EmailPerDay != 24000 || got.HistoryDays != 7 || got.DiskBytes != 10737418240 {
		t.Errorf("limits = %+v", got)
	}
	// Idle is not pooled: its ceiling never scales.
	if got.IdleSeconds != 900 {
		t.Errorf("idle = %d", got.IdleSeconds)
	}
}

func TestEffectiveTeamWithPacks(t *testing.T) {
	got := effective(t, "community", map[string]int{"apps": 2, "disk": 1}, 10)
	if got.RunningThings != 60 {
		t.Errorf("running things = %d, want 60 (packs are flat per account)", got.RunningThings)
	}
	if got.DiskBytes != 21474836480 {
		t.Errorf("disk = %d, want 21474836480", got.DiskBytes)
	}
}

func TestEffectiveIgnoresMembersOffTeam(t *testing.T) {
	want := effective(t, "personal", map[string]int{"apps": 1}, 1)
	for _, m := range []int{0, 50} {
		if got := effective(t, "personal", map[string]int{"apps": 1}, m); got != want {
			t.Errorf("members %d: %+v, want %+v", m, got, want)
		}
	}
}

func TestEffectiveTeamMemberBounds(t *testing.T) {
	c := exampleCatalog(t)
	for _, m := range []int{-1, MaxTeamMembers + 1} {
		if _, err := c.Effective("community", nil, nil, m); !errors.Is(err, ErrTeamMembers) {
			t.Errorf("members %d: err = %v, want ErrTeamMembers", m, err)
		}
	}
	if _, err := c.Effective("community", nil, nil, MaxTeamMembers); err != nil {
		t.Errorf("members %d: %v", MaxTeamMembers, err)
	}
}

func TestEffectiveTeamOverflow(t *testing.T) {
	body := strings.Replace(exampleBytes(t), `"storage_bytes": 26843545600,`, `"storage_bytes": 9223372036854775807,`, 1)
	c, err := ParseCatalog([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Effective("business", nil, nil, 10); !errors.Is(err, ErrTeamMembers) {
		t.Errorf("err = %v, want ErrTeamMembers", err)
	}
}

func TestCatalogRefusesBadTeams(t *testing.T) {
	base := exampleBytes(t)
	community := `"team": {"base": "personal", "per_member_milli": 200, "min_members": 10}`
	team := func(base, milli, min string) string {
		return `"team": {"base": "` + base + `", "per_member_milli": ` + milli + `, "min_members": ` + min + `}`
	}
	// Community's own limits open with this line; a case that sets a
	// pooled field on a team plan adds it here.
	ownLimits := `"community": {
      "paid": true,
      "limits": {
        "sidecars_per_app": 5,`
	cases := map[string]string{
		"base missing":          strings.Replace(base, community, team("gold", "200", "10"), 1),
		"base free":             strings.Replace(base, community, team("free", "200", "10"), 1),
		"base a team":           strings.Replace(base, community, team("business", "200", "10"), 1),
		"milli zero":            strings.Replace(base, community, team("personal", "0", "10"), 1),
		"milli too large":       strings.Replace(base, community, team("personal", "100001", "10"), 1),
		"min zero":              strings.Replace(base, community, team("personal", "200", "0"), 1),
		"min too large":         strings.Replace(base, community, team("personal", "200", "10001"), 1),
		"team with max_members": strings.Replace(base, community, community+`, "max_members": 3`, 1),
		"negative max_members":  strings.Replace(base, `"max_members": 3`, `"max_members": -1`, 1),
	}
	for _, field := range PooledLimits {
		cases["team sets "+field] = strings.Replace(base, ownLimits, ownLimits+` "`+field+`": 1,`, 1)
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

func TestTeamBilledAndPerMember(t *testing.T) {
	tm := &Team{Base: "personal", PerMemberMilli: 200, MinMembers: 10}
	if tm.Billed(3) != 10 || tm.Billed(12) != 12 {
		t.Errorf("Billed(3) = %d, Billed(12) = %d", tm.Billed(3), tm.Billed(12))
	}
	for milli, want := range map[int]string{200: "0.2", 2000: "2", 1250: "1.25", 1: "0.001", 100000: "100"} {
		if got := (&Team{PerMemberMilli: milli}).PerMember(); got != want {
			t.Errorf("PerMember(%d) = %q, want %q", milli, got, want)
		}
	}
}

func TestCatalogExampleMaxMembers(t *testing.T) {
	c := exampleCatalog(t)
	for name, want := range map[string]int{"free": 3, "personal": 3, "community": 0, "business": 0} {
		if got := c.Plans[name].MaxMembers; got != want {
			t.Errorf("%s max_members = %d, want %d", name, got, want)
		}
	}
	if c.Plans["community"].Team == nil || c.Plans["business"].Team.PerMemberMilli != 2000 {
		t.Errorf("team blocks: community %+v, business %+v", c.Plans["community"].Team, c.Plans["business"].Team)
	}
}

// PooledLimits names exactly the fields Effective pools, by JSON name, and
// never disk (Call 7).
func TestTeamPooledLimitsMatchFields(t *testing.T) {
	var names []string
	for _, f := range pooledFields {
		names = append(names, f.name)
	}
	if !slices.Equal(names, PooledLimits) {
		t.Fatalf("pooledFields %v, PooledLimits %v", names, PooledLimits)
	}
	if slices.Contains(PooledLimits, "disk_bytes") {
		t.Fatal("disk is not pooled")
	}
	typ := reflect.TypeOf(Limits{})
	for _, f := range pooledFields {
		var l Limits
		f.set(&l, 7)
		v := reflect.ValueOf(l)
		found := false
		for i := range typ.NumField() {
			tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if tag == f.name {
				found = true
				if v.Field(i).Int() != 7 || f.get(l) != 7 {
					t.Errorf("%s: set/get do not touch the %s field", f.name, typ.Field(i).Name)
				}
			} else if !v.Field(i).IsZero() {
				t.Errorf("%s: set touched %s", f.name, typ.Field(i).Name)
			}
		}
		if !found {
			t.Errorf("%s is not a Limits JSON field", f.name)
		}
	}
}
