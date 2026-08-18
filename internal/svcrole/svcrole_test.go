package svcrole

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	for _, want := range All() {
		got, ok := Parse(string(want))
		if !ok || got != want {
			t.Errorf("Parse(%q) = %q,%v; want %q,true", want, got, ok, want)
		}
	}
	// A role name that is not in the catalogue must not parse. "" is the
	// value a person's row carries, and it must never resolve to a role.
	for _, bad := range []string{"", "owner", "member", "Publish", "admin ", "root"} {
		if got, ok := Parse(bad); ok {
			t.Errorf("Parse(%q) = %q,true; want false", bad, got)
		}
	}
}

func TestAdminPermitsEveryNonEmptySet(t *testing.T) {
	// Admin is defined as the union, so it reaches every door that names any
	// role at all — including doors that name only Admin.
	for _, s := range []Set{
		Allow(Publish), Allow(Instance), Allow(Operate), Allow(Admin),
		Allow(Publish, Operate),
	} {
		if !s.Permits(Admin) {
			t.Errorf("Allow(%v).Permits(Admin) = false; want true", s.Roles())
		}
	}
}

func TestAllowIsExactForNonAdmin(t *testing.T) {
	s := Allow(Publish)
	if !s.Permits(Publish) {
		t.Error("Allow(Publish).Permits(Publish) = false; want true")
	}
	for _, r := range []Role{Instance, Operate} {
		if s.Permits(r) {
			t.Errorf("Allow(Publish).Permits(%q) = true; want false", r)
		}
	}
}

func TestEmptySetPermitsNothingIncludingAdmin(t *testing.T) {
	// The zero Set is what a door gets if someone constructs one by mistake.
	// It must be closed, not open, and Admin must not be an escape hatch
	// through it — otherwise "forgot to name a role" reads as "admin-only"
	// rather than as the refusal it is.
	var s Set
	if !s.Empty() {
		t.Fatal("zero Set.Empty() = false; want true")
	}
	for _, r := range append(All(), Role("")) {
		if s.Permits(r) {
			t.Errorf("zero Set.Permits(%q) = true; want false", r)
		}
	}
}

func TestUnknownRoleNeverPermitted(t *testing.T) {
	s := Allow(Publish, Instance, Operate, Admin)
	for _, r := range []Role{"", "owner", "wildcard", "*"} {
		if s.Permits(r) {
			t.Errorf("Permits(%q) = true; want false", r)
		}
	}
}

func TestRolesIsSortedAndDeduplicated(t *testing.T) {
	// Admin is always present: Allow adds it from the union definition, so a
	// door naming Publish twice is the set {admin, publish}, sorted.
	got := Allow(Operate, Publish, Publish).Roles()
	want := []Role{Admin, Operate, Publish}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Roles() = %v; want %v", got, want)
	}
}
