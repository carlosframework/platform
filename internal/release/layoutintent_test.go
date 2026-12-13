package release

// The layout intent's WIRE SHAPE (isolated-exec design §8.2): what lands in
// control/layout.json, what a box makes of it for its own label, and that a
// schema this binary does not understand is refused rather than guessed at.

import (
	"context"
	"strings"
	"testing"
)

func TestLayoutIntentRoundTripAndScope(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()

	if _, found, err := LoadLayoutIntent(ctx, s, "kass-1"); err != nil || found {
		t.Fatalf("absent object: found=%v err=%v", found, err)
	}

	stamped, err := AppendLayoutIntent(ctx, s, LayoutIntent{Mode: LayoutModeNested, Scope: LayoutScope{Box: "kass-1"}})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if stamped.ID == "" || stamped.RequestedAt == "" {
		t.Fatalf("append did not return the stamped id and timestamp: %+v", stamped)
	}

	got, found, err := LoadLayoutIntent(ctx, s, "kass-1")
	if err != nil || !found || got.Mode != LayoutModeNested {
		t.Fatalf("round trip: %+v %v %v", got, found, err)
	}
	if got.ID != stamped.ID || got.RequestedAt != stamped.RequestedAt {
		t.Fatalf("stored request = %+v, want the returned stamped values %+v", got, stamped)
	}
	if !got.Applies("kass-1") || got.Applies("kass-2") {
		t.Error("box scope must match only the named box")
	}
	if _, found, err := LoadLayoutIntent(ctx, s, "kass-2"); err != nil || found {
		t.Fatalf("a box-scoped intent must not apply to another box: found=%v err=%v", found, err)
	}

	// A later fleet-wide request (empty scope) applies everywhere, including
	// kass-1, and it is newer, so it is the one that wins there too.
	second, err := AppendLayoutIntent(ctx, s, LayoutIntent{Mode: LayoutModeFlat})
	if err != nil {
		t.Fatalf("second append: %v", err)
	}
	if second.ID == stamped.ID {
		t.Fatalf("second append reused the first request's id %q", second.ID)
	}
	got, found, err = LoadLayoutIntent(ctx, s, "kass-1")
	if err != nil || !found || got.Mode != LayoutModeFlat {
		t.Fatalf("the newest applying request must win: %+v %v %v", got, found, err)
	}
	if !got.Applies("anything") {
		t.Error("an empty scope is the fleet")
	}

	// A newer schema is an error, not a guess. The store has no raw put, so
	// the fixture is written by deleting the key and putting the body fresh
	// (create-only).
	if err := s.Delete(ctx, LayoutIntentKey()); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.Put(ctx, LayoutIntentKey(), []byte(`{"schema":2,"requests":[{"mode":"nested"}]}`), ""); err != nil {
		t.Fatalf("put newer-schema fixture: %v", err)
	}
	if _, _, err := LoadLayoutIntent(ctx, s, "kass-1"); err == nil {
		t.Fatal("a newer schema must be an error, not a guess")
	}
}

func TestValidLayoutMode(t *testing.T) {
	for _, m := range []string{LayoutModeFlat, LayoutModeNested} {
		if !ValidLayoutMode(m) {
			t.Errorf("ValidLayoutMode(%q) = false, want true", m)
		}
	}
	for _, m := range []string{LayoutModeNone, "bogus"} {
		if ValidLayoutMode(m) {
			t.Errorf("ValidLayoutMode(%q) = true, want false", m)
		}
	}
}

func TestAppendLayoutIntentRefusesAnInvalidMode(t *testing.T) {
	s := NewDirStore(t.TempDir())
	stamped, err := AppendLayoutIntent(context.Background(), s, LayoutIntent{Mode: "bogus"})
	if err == nil {
		t.Fatal("an invalid mode must be refused, not written")
	}
	if stamped != (LayoutIntent{}) {
		t.Fatalf("a refused append must return the zero value, got %+v", stamped)
	}
	if _, found, err := LoadLayoutIntent(context.Background(), s, "any"); err != nil || found {
		t.Fatalf("a refused append must leave the object absent: found=%v err=%v", found, err)
	}
}

// TestLayoutFloorIsTheFirstReleaseWhereNestedRowsWake pins the console's
// downgrade floor to the release history. v0.20.0 is the first tag whose
// unit set carries data-instances.mount (git ls-tree v0.19.0 and v0.20.0
// internal/host/units/, checked 2026-10-06), but a nested row cannot wake
// on v0.20.0 to v0.24.2: their carlos-edge.service still carries
// RestrictSUIDSGID=, which makes the agent's openat2 fail with ENOSYS, and
// every nested open goes through it. Plan 4 (7b7d3026) dropped the line;
// no tag contains it yet, so the floor is the next release, v0.25.0, which
// must be cut from a main that contains 7b7d3026. Moving either constant
// means re-checking the tags, not editing this test to match.
func TestLayoutFloorIsTheFirstReleaseWhereNestedRowsWake(t *testing.T) {
	if LayoutFloor != (SemVer{Major: 0, Minor: 25, Patch: 0}) {
		t.Fatalf("LayoutFloor = %+v, want v0.25.0 (the first release carrying 7b7d3026's edge openat2 fix)", LayoutFloor)
	}
	for v, pre := range map[string]bool{
		"v0.19.0": true, "v0.20.0": true, "v0.24.2": true, "0.24.9": true,
		"v0.25.0": false, "v0.26.0": false, "v1.0.0": false,
		// Not a version: nobody can place it against the floor, so it is refused.
		"dev": true, "": true, "v0.25": true, "abc123": true,
	} {
		if got := PreLayout(v); got != pre {
			t.Errorf("PreLayout(%q) = %v, want %v", v, got, pre)
		}
	}
	// BelowFloor is the placeable half of PreLayout: an unparseable tag is
	// false, and the caller decides what that means for its own rule.
	for v, below := range map[string]bool{"v0.19.0": true, "v0.24.2": true, "v0.25.0": false, "dev": false, "": false} {
		if got := BelowFloor(v, LayoutFloor); got != below {
			t.Errorf("BelowFloor(%q, LayoutFloor) = %v, want %v", v, got, below)
		}
	}
}

// TestRootfsLifecycleFloorIsPinned pins the first release that runs rootfs
// instances' lifecycle (rootfs apps Plan 3, Group A). Plan 2's releases
// (v0.28.17 on) already ship the rootfs unit templates, so the box-side
// floor (host/systemapply.go) judges by version alone. The latest tag at the time of writing is v0.28.25, and releases
// were still being cut from a main without Group A, so the floor is a
// minor bump: the first release cut from a main that contains Group A MUST
// be v0.29.0, and no release without Group A may be numbered v0.29.0 or
// later. Moving the constant means re-checking the tags, not editing this
// test to match.
func TestRootfsLifecycleFloorIsPinned(t *testing.T) {
	if RootfsLifecycleFloor != (SemVer{Major: 0, Minor: 29, Patch: 0}) {
		t.Fatalf("RootfsLifecycleFloor = %+v, want v0.29.0 (the first release carrying Plan 3's Group A)", RootfsLifecycleFloor)
	}
	for v, below := range map[string]bool{"v0.28.17": true, "v0.28.25": true, "v0.28.99": true, "v0.29.0": false, "v1.0.0": false, "dev": false} {
		if got := BelowFloor(v, RootfsLifecycleFloor); got != below {
			t.Errorf("BelowFloor(%q, RootfsLifecycleFloor) = %v, want %v", v, got, below)
		}
	}
}

// TestFleetBoxLabelFloorIsPinned pins the first release whose fleet boxes
// honour a record's box label (managed fleets 1b, rule 8). Moving the
// constant means re-checking the tags, not editing this test to match.
func TestFleetBoxLabelFloorIsPinned(t *testing.T) {
	v, ok := ParseReleaseVersion(FleetBoxLabelFloor)
	if !ok || v != (SemVer{Major: 0, Minor: 33, Patch: 0}) {
		t.Fatalf("FleetBoxLabelFloor = %q, want v0.33.0", FleetBoxLabelFloor)
	}
}

func TestFleetRecordLabelFloorIsPinned(t *testing.T) {
	v, ok := ParseReleaseVersion(FleetRecordLabelFloor)
	if !ok || v != (SemVer{Major: 0, Minor: 35, Patch: 4}) {
		t.Fatalf("FleetRecordLabelFloor = %q, want v0.35.4", FleetRecordLabelFloor)
	}
	for _, below := range []string{FleetBoxLabelFloor, StatelessRuntimeFloor} {
		b, _ := ParseReleaseVersion(below)
		if v.Compare(b) <= 0 {
			t.Fatalf("FleetRecordLabelFloor %s is not above %s", FleetRecordLabelFloor, below)
		}
	}
}

// RootfsFloorAllows is the box-side rule by version alone (Task 15 round
// 3): a box below the floor, or whose own version does not parse, installs
// anything; one at or above it only a parseable candidate at or above it.
func TestRootfsFloorAllows(t *testing.T) {
	for _, c := range []struct {
		installed, candidate string
		want                 bool
	}{
		{"v0.28.24", "v0.28.25", true}, {"v0.28.25", "abc123", true}, {"dev", "v0.20.0", true}, {"", "v0.20.0", true},
		{"v0.29.0", "v0.29.0", true}, {"v0.29.0", "v0.30.1", true}, {"v0.31.0", "v0.29.0", true},
		{"v0.29.0", "v0.28.25", false}, {"v0.29.0", "v0.28.99", false}, {"v1.0.0", "v0.28.0", false},
		{"v0.29.0", "abc123", false}, {"v0.29.0", "", false}, {"0.29.0", "v0.29", false},
	} {
		if got := RootfsFloorAllows(c.installed, c.candidate); got != c.want {
			t.Errorf("RootfsFloorAllows(%q, %q) = %v, want %v", c.installed, c.candidate, got, c.want)
		}
	}
	// The flag's help names the floor it overrides.
	if !strings.Contains(RootfsFloorOverrideUsage, "v"+RootfsLifecycleFloor.String()) {
		t.Errorf("RootfsFloorOverrideUsage %q does not name v%s", RootfsFloorOverrideUsage, RootfsLifecycleFloor)
	}
}

// RegionalFloorAllows is RootfsFloorAllows against RegionalDomainsFloor
// (#447 W7): a channel below the floor, or whose version does not parse,
// moves anywhere; one at or above it only to a parseable candidate at or
// above it. Whether a regional claim exists is the console's question.
func TestRegionalFloorAllows(t *testing.T) {
	for _, c := range []struct {
		installed, candidate string
		want                 bool
	}{
		{"v0.30.2", "v0.30.3", true}, {"v0.30.2", "abc123", true}, {"dev", "v0.20.0", true}, {"", "v0.20.0", true},
		{"v0.31.0", "v0.31.0", true}, {"v0.31.0", "v0.32.1", true}, {"v0.33.0", "v0.31.0", true},
		{"v0.31.0", "v0.30.2", false}, {"v0.31.0", "v0.30.99", false}, {"v1.0.0", "v0.30.0", false},
		{"v0.31.0", "abc123", false}, {"v0.31.0", "", false}, {"0.31.0", "v0.31", false},
	} {
		if got := RegionalFloorAllows(c.installed, c.candidate); got != c.want {
			t.Errorf("RegionalFloorAllows(%q, %q) = %v, want %v", c.installed, c.candidate, got, c.want)
		}
	}
	// The flag's help names the floor it overrides.
	if !strings.Contains(RegionalFloorOverrideUsage, "v"+RegionalDomainsFloor.String()) {
		t.Errorf("RegionalFloorOverrideUsage %q does not name v%s", RegionalFloorOverrideUsage, RegionalDomainsFloor)
	}
	if RegionalFloorOverrideFlag != "allow-below-regional-floor" {
		t.Errorf("RegionalFloorOverrideFlag = %q", RegionalFloorOverrideFlag)
	}
}

func TestRecordLayoutIntentAppendsWithForceAndScope(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	first, err := RecordLayoutIntent(ctx, s, LayoutModeNested, "kass-1", true)
	if err != nil || first.ID == "" || first.Mode != LayoutModeNested || first.Scope.Box != "kass-1" || !first.Force {
		t.Fatalf("first = %+v %v", first, err)
	}
	second, err := RecordLayoutIntent(ctx, s, LayoutModeFlat, "", false)
	if err != nil || second.ID == first.ID || second.Mode != LayoutModeFlat || second.Scope.Box != "" || second.Force {
		t.Fatalf("second = %+v %v", second, err)
	}
	got, found, err := LoadLayoutIntent(ctx, s, "kass-1")
	if err != nil || !found || got.ID != second.ID {
		t.Fatalf("kass-1 sees %+v (found %v, err %v), want the newest request %s", got, found, err, second.ID)
	}
	if _, err := RecordLayoutIntent(ctx, s, "sideways", "", false); err == nil {
		t.Fatal("bad mode accepted")
	}
}

// TestTeamEnvironmentFloorIsPinned pins the first release whose render
// treats an owned environment as standalone (team-scoped credentials §3).
func TestTeamEnvironmentFloorIsPinned(t *testing.T) {
	if TeamEnvironmentFloor != (SemVer{Major: 0, Minor: 30, Patch: 0}) {
		t.Fatalf("TeamEnvironmentFloor = %+v, want v0.30.0 (the first release carrying the standalone render)", TeamEnvironmentFloor)
	}
	if TeamEnvironmentFloor.Compare(RootfsLifecycleFloor) <= 0 {
		t.Fatal("TeamEnvironmentFloor is not above the rootfs floor it was named after")
	}
	for v, below := range map[string]bool{"v0.28.30": true, "v0.29.0": true, "v0.29.9": true, "v0.30.0": false, "v1.0.0": false, "dev": false} {
		if got := BelowFloor(v, TeamEnvironmentFloor); got != below {
			t.Errorf("BelowFloor(%q, TeamEnvironmentFloor) = %v, want %v", v, got, below)
		}
	}
}

// TestRegionalDomainsFloorIsPinned pins the first release that reads a
// regional custom-domain claim (#447, spec §10.1).
func TestRegionalDomainsFloorIsPinned(t *testing.T) {
	if RegionalDomainsFloor != (SemVer{Major: 0, Minor: 31, Patch: 0}) {
		t.Fatalf("RegionalDomainsFloor = %+v, want v0.31.0 (the first release carrying regional claims)", RegionalDomainsFloor)
	}
	if RegionalDomainsFloor.Compare(TeamEnvironmentFloor) <= 0 {
		t.Fatal("RegionalDomainsFloor is not above TeamEnvironmentFloor")
	}
	for v, below := range map[string]bool{"v0.30.2": true, "v0.30.3": true, "v0.31.0": false, "v0.31.1": false, "v1.0.0": false, "dev": false} {
		if got := BelowFloor(v, RegionalDomainsFloor); got != below {
			t.Errorf("BelowFloor(%q, RegionalDomainsFloor) = %v, want %v", v, got, below)
		}
	}
	if !strings.Contains(RegionalFloorOverrideUsage, "v"+RegionalDomainsFloor.String()) {
		t.Errorf("RegionalFloorOverrideUsage %q does not name v%s", RegionalFloorOverrideUsage, RegionalDomainsFloor)
	}
}

// TestFleetForwardFloorIsPinned pins the first release whose hub retires a
// forward row (fleet public routes spec §9), numbered at the cut, and the
// override's flag name and help text, which writes the floor in.
func TestFleetForwardFloorIsPinned(t *testing.T) {
	if FleetForwardFloor != (SemVer{Major: 0, Minor: 32, Patch: 0}) {
		t.Fatalf("FleetForwardFloor = %+v, want v0.32.0 (the first release carrying forward rows)", FleetForwardFloor)
	}
	if FleetForwardFloor.Compare(RegionalDomainsFloor) <= 0 {
		t.Fatal("FleetForwardFloor is not above RegionalDomainsFloor")
	}
	for v, below := range map[string]bool{"v0.31.0": true, "v0.31.9": true, "v0.32.0": false, "v0.32.1": false, "v1.0.0": false, "dev": false} {
		if got := BelowFloor(v, FleetForwardFloor); got != below {
			t.Errorf("BelowFloor(%q, FleetForwardFloor) = %v, want %v", v, got, below)
		}
	}
	if FleetForwardFloorOverrideFlag != "allow-below-fleet-forward-floor" {
		t.Errorf("FleetForwardFloorOverrideFlag = %q", FleetForwardFloorOverrideFlag)
	}
	// FPR-C05 with its %s filled by the floor: the const cannot format.
	want := strings.ReplaceAll("allow a release below %s while customer fleets exist. a hub on that release keeps serving fleet apps it can no longer retire", "%s", "v"+FleetForwardFloor.String())
	if FleetForwardFloorOverrideUsage != want {
		t.Errorf("FleetForwardFloorOverrideUsage = %q\nwant %q", FleetForwardFloorOverrideUsage, want)
	}
}

func TestFleetForwardFloorAllows(t *testing.T) {
	for _, c := range []struct {
		installed, candidate string
		want                 bool
	}{
		// Below the floor, or unparseable: anything goes.
		{"v0.31.0", "v0.30.0", true}, {"v0.31.0", "v0.32.1", true}, {"v0.31.0", "junk", true}, {"v0.31.0", "", true},
		{"dev", "v0.20.0", true}, {"", "v0.20.0", true},
		// At or above it: only to a parseable release at or above it.
		{"v0.32.0", "v0.32.0", true}, {"v0.32.0", "v0.32.1", true}, {"v0.33.0", "v0.32.0", true},
		{"v0.32.0", "v0.31.9", false}, {"v0.32.0", "v0.31.0", false}, {"v1.0.0", "v0.31.0", false},
		{"v0.32.0", "junk", false}, {"v0.32.0", "", false}, {"v0.32.0", "v0.32", false},
	} {
		if got := FleetForwardFloorAllows(c.installed, c.candidate); got != c.want {
			t.Errorf("FleetForwardFloorAllows(%q, %q) = %v, want %v", c.installed, c.candidate, got, c.want)
		}
	}
}

func TestEgressPrefixFloorIsPinned(t *testing.T) {
	if EgressPrefixFloor != (SemVer{Major: 0, Minor: 43, Patch: 0}) {
		t.Fatalf("EgressPrefixFloor = %+v, want v0.43.0 (the first release whose boxes accept egress prefixes)", EgressPrefixFloor)
	}
	for v, below := range map[string]bool{"v0.42.1": true, "v0.43.0": false, "v0.43.2": false} {
		if got := BelowFloor(v, EgressPrefixFloor); got != below {
			t.Errorf("BelowFloor(%q, EgressPrefixFloor) = %v, want %v", v, got, below)
		}
	}
}

func TestEgressNamesFloorIsPinned(t *testing.T) {
	if EgressNamesFloor != (SemVer{Major: 0, Minor: 59, Patch: 0}) {
		t.Fatalf("EgressNamesFloor = %+v, want v0.59.0 (the first release whose boxes resolve egress names, #1732; v0.58.0 shipped without it)", EgressNamesFloor)
	}
}
