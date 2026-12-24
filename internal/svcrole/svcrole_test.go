package svcrole

import (
	"reflect"
	"slices"
	"strings"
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
	// Admin is the union of every role EXCEPT Run, Team, Platform and
	// Usage, so an Allow set never carries them on Admin's account either.
	for _, r := range []Role{Run, Team, Platform, Usage} {
		if Allow(Publish).Permits(r) || Allow(Admin).Permits(r) {
			t.Errorf("an Allow set permits %q; want false", r)
		}
	}
}

func TestExactlySetsAdmitOnlyTheirRoles(t *testing.T) {
	// An Exactly set admits only its listed roles, Admin included.
	for _, s := range []Set{Exactly(Run), Exactly(Run, Publish), Exactly(Publish), Exactly(Admin)} {
		for _, r := range All() {
			listed := false
			for _, l := range s.Roles() {
				listed = listed || l == r
			}
			if s.Permits(r) != listed {
				t.Errorf("Exactly set %v: Permits(%q) = %v; want %v", s.Roles(), r, s.Permits(r), listed)
			}
		}
	}
}

func TestExactlyWithNoRolesIsEmptyAndClosed(t *testing.T) {
	s := Exactly()
	if !s.Empty() {
		t.Error("Exactly().Empty() = false; want true")
	}
	for _, r := range append(All(), Role("")) {
		if s.Permits(r) {
			t.Errorf("Exactly().Permits(%q) = true; want false", r)
		}
	}
}

func TestAllowRefusesRun(t *testing.T) {
	// Every Allow set carries Admin, so Allow(Run) would hand Admin a run
	// door. Both the bare and the mixed form must panic, and name Exactly.
	for _, roles := range [][]Role{{Run}, {Publish, Run}, {Run, Operate}} {
		func() {
			defer func() {
				got := recover()
				if got == nil {
					t.Errorf("Allow(%v) did not panic", roles)
					return
				}
				if msg, _ := got.(string); !strings.Contains(msg, "Exactly(Run)") {
					t.Errorf("Allow(%v) panic = %v; want it to say to use Exactly(Run)", roles, got)
				}
			}()
			Allow(roles...)
		}()
	}
}

func TestRunIsInTheCatalogue(t *testing.T) {
	got, ok := Parse("run")
	if !ok || got != Run {
		t.Fatalf(`Parse("run") = %q, %v; want %q, true`, got, ok, Run)
	}
	found := false
	for _, r := range All() {
		found = found || r == Run
	}
	if !found {
		t.Errorf("All() = %v; want it to contain run", All())
	}
}

func TestExactlyDoesNotAddAdmin(t *testing.T) {
	s := Exactly(Run)
	if !s.Permits(Run) {
		t.Error("Exactly(Run).Permits(Run) = false; want true")
	}
	for _, r := range All() {
		if r != Run && s.Permits(r) {
			t.Errorf("Exactly(Run).Permits(%q) = true; want false", r)
		}
	}
	if s.Permits(Admin) {
		t.Error("Exactly(Run).Permits(Admin) = true; want false")
	}
	if got := s.Roles(); !reflect.DeepEqual(got, []Role{Run}) {
		t.Errorf("Exactly(Run).Roles() = %v; want [run]", got)
	}
}

func TestExactlyPanicsOnAnUnknownRole(t *testing.T) {
	for _, bad := range []Role{"", "rnu", "Run"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Exactly(%q) did not panic", bad)
				}
			}()
			Exactly(bad)
		}()
	}
	defer func() {
		if recover() == nil {
			t.Error("Exactly(Run, invalid) did not panic")
		}
	}()
	Exactly(Run, Role("rnu"))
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

func TestAllowPanicsOnAnUnknownRole(t *testing.T) {
	// A dropped role would be a door silently narrowed — see Allow's comment.
	// Registration runs once at server start, so this is the cheapest place
	// for a typo to surface.
	for _, bad := range []Role{"", "oprate", "Publish", "root"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Allow(%q) did not panic", bad)
				}
			}()
			Allow(bad)
		}()
	}
	// A typo MIXED WITH valid roles is the dangerous case: it would otherwise
	// produce a plausible Set with the mistyped door quietly missing.
	defer func() {
		if recover() == nil {
			t.Error("Allow(Publish, invalid) did not panic")
		}
	}()
	Allow(Publish, Role("oprate"))
}

func TestEmptyDistinguishesTheTwoForms(t *testing.T) {
	if s := Allow(); !s.Empty() {
		t.Error("Allow() should be the empty Set — the deliberate closed-door form")
	}
	if s := Allow(Publish); s.Empty() {
		t.Error("Allow(Publish).Empty() = true; Empty must not be unconditionally true")
	}
}

func TestDeployIsMintableAndNarrow(t *testing.T) {
	got, ok := Parse("deploy")
	if !ok || got != Deploy {
		t.Fatalf("Parse(\"deploy\") = %q, %v", got, ok)
	}
	all := All()
	if len(all) < 2 || all[0] != Publish || all[1] != Deploy {
		t.Fatalf("All() = %v; want deploy right after publish", all)
	}
	// Existing doors do not admit it: adding a role must not widen anything.
	for _, door := range []Set{Allow(Publish), Allow(Instance), Allow(Operate), Allow(Service)} {
		if door.Permits(Deploy) {
			t.Fatalf("%v admits deploy", door.Roles())
		}
	}
	if !Allow(Deploy).Permits(Admin) {
		t.Fatal("Allow adds Admin to every set; that changed")
	}
}

// The team role (implementation/team-scoped-credentials.md §2, §8.1): in the
// catalogue, refused by Allow and Exactly, outside Admin's union, and
// admitted only by Scoped.
func TestTeamIsInTheCatalogueAndOutsideAdminsUnion(t *testing.T) {
	got, ok := Parse("team")
	if !ok || got != Team {
		t.Fatalf(`Parse("team") = %q, %v; want %q, true`, got, ok, Team)
	}
	found := false
	for _, r := range All() {
		found = found || r == Team
	}
	if !found {
		t.Error("All() does not list Team")
	}
	for _, s := range []Set{Allow(Publish), Allow(Operate, Instance), Allow(Admin), Exactly(Run), Exactly(Admin)} {
		if s.Permits(Team) {
			t.Errorf("%v permits Team; only a Scoped set may", s.Roles())
		}
	}
}

func TestAllowAndExactlyRefuseTeam(t *testing.T) {
	for _, build := range []struct {
		name string
		f    func(...Role) Set
	}{{"Allow", Allow}, {"Exactly", Exactly}} {
		for _, roles := range [][]Role{{Team}, {Publish, Team}, {Team, Operate}} {
			func() {
				defer func() {
					got := recover()
					if got == nil {
						t.Errorf("%s(%v) did not panic; a team door must be registered through cliScopedRoute", build.name, roles)
						return
					}
					if msg, _ := got.(string); !strings.Contains(msg, "cliScopedRoute") {
						t.Errorf("%s(%v) panic = %v; want it to name cliScopedRoute", build.name, roles, got)
					}
				}()
				build.f(roles...)
			}()
		}
	}
}

func TestScopedIsAllowPlusTeam(t *testing.T) {
	s := Scoped(Allow(Instance, Operate))
	if got := s.Roles(); !reflect.DeepEqual(got, []Role{Admin, Instance, Operate, Team}) {
		t.Errorf("Scoped(Allow(Instance, Operate)).Roles() = %v, want [admin instance operate team]", got)
	}
	// Scoped of the empty Set admits Team alone: a door no other role
	// reaches.
	only := Scoped(Set{})
	if got := only.Roles(); !reflect.DeepEqual(got, []Role{Team}) {
		t.Errorf("Scoped(Set{}).Roles() = %v, want [team]", got)
	}
	if only.Empty() {
		t.Error("Scoped(Set{}) reads as empty; it admits Team")
	}
	// The input Set is not edited through Scoped's copy.
	in := Allow(Publish)
	Scoped(in)
	if in.Permits(Team) {
		t.Error("Scoped edited its argument")
	}
}

// The platform role (spec 2026-11-19-platform-accounts-design.md): in the
// catalogue, outside Admin's union, refused by Allow, and admitted only by a
// door registered through Exactly(Platform).
func TestPlatformIsInTheCatalogueAndOutsideAdminsUnion(t *testing.T) {
	got, ok := Parse("platform")
	if !ok || got != Platform {
		t.Fatalf(`Parse("platform") = %q, %v; want %q, true`, got, ok, Platform)
	}
	if !slices.Contains(All(), Platform) {
		t.Errorf("All() = %v; want it to contain platform", All())
	}
	if all := All(); all[len(all)-1] != Admin {
		t.Errorf("All() = %v; want admin last", all)
	}
	if Exactly(Platform).Permits(Admin) {
		t.Error("Exactly(Platform).Permits(Admin) = true; want false")
	}
	if Allow(Publish).Permits(Platform) {
		t.Error("Allow(Publish).Permits(Platform) = true; want false")
	}
}

func TestAllowRefusesPlatform(t *testing.T) {
	// Every Allow set carries Admin, so Allow(Platform) would hand Admin a
	// platform door. Both the bare and the mixed form must panic, and name
	// Exactly.
	for _, roles := range [][]Role{{Platform}, {Publish, Platform}, {Platform, Operate}} {
		func() {
			defer func() {
				got := recover()
				if got == nil {
					t.Errorf("Allow(%v) did not panic", roles)
					return
				}
				if msg, _ := got.(string); !strings.Contains(msg, "Exactly(Platform)") {
					t.Errorf("Allow(%v) panic = %v; want it to say to use Exactly(Platform)", roles, got)
				}
			}()
			Allow(roles...)
		}()
	}
}

func TestExactlyPlatformAdmitsOnlyPlatform(t *testing.T) {
	s := Exactly(Platform)
	for _, r := range All() {
		if got, want := s.Permits(r), r == Platform; got != want {
			t.Errorf("Exactly(Platform).Permits(%q) = %v; want %v", r, got, want)
		}
	}
	if got := s.Roles(); !reflect.DeepEqual(got, []Role{Platform}) {
		t.Errorf("Exactly(Platform).Roles() = %v; want [platform]", got)
	}
}

// The usage role (instance usage design §9): in the catalogue after
// Platform and before Moderator, outside Admin's union, refused by Allow, and
// admitted only by a door registered through Exactly.
func TestUsageIsInTheCatalogueAndOutsideAdminsUnion(t *testing.T) {
	got, ok := Parse("usage")
	if !ok || got != Usage {
		t.Fatalf(`Parse("usage") = %q, %v; want %q, true`, got, ok, Usage)
	}
	all := All()
	i := slices.Index(all, Usage)
	if i < 0 {
		t.Fatalf("All() = %v; want it to contain usage", all)
	}
	if i == 0 || all[i-1] != Platform || i+1 >= len(all) || all[i+1] != Moderator {
		t.Errorf("All() = %v; want usage after platform and before moderator", all)
	}
	if !Exactly(Usage).Permits(Usage) {
		t.Error("Exactly(Usage).Permits(Usage) = false; want true")
	}
	if Exactly(Usage).Permits(Admin) {
		t.Error("Exactly(Usage).Permits(Admin) = true; want false")
	}
	for _, s := range []Set{Allow(Publish), Allow(Admin), Allow(Instance, Operate)} {
		if s.Permits(Usage) {
			t.Errorf("%v permits usage; only an Exactly set may", s.Roles())
		}
	}
	s := Exactly(Usage, Instance, Operate, Admin)
	if got := s.Roles(); !reflect.DeepEqual(got, []Role{Admin, Instance, Operate, Usage}) {
		t.Errorf("Exactly(Usage, Instance, Operate, Admin).Roles() = %v; want [admin instance operate usage]", got)
	}
}

func TestAllowPanicsOnUsage(t *testing.T) {
	// Every Allow set carries Admin, and a usage credential must have one
	// door only: an Allow(Usage, ...) registration would be a second door
	// written in the form that hides it. Both the bare and the mixed form
	// panic, and name Exactly.
	for _, roles := range [][]Role{{Usage}, {Publish, Usage}, {Usage, Instance, Operate}} {
		func() {
			defer func() {
				got := recover()
				if got == nil {
					t.Errorf("Allow(%v) did not panic", roles)
					return
				}
				if msg, _ := got.(string); !strings.Contains(msg, "Exactly(Usage") {
					t.Errorf("Allow(%v) panic = %v; want it to say to use Exactly(Usage, ...)", roles, got)
				}
			}()
			Allow(roles...)
		}()
	}
}

// The moderator role (operator review design §7): in the catalogue after
// Usage and before Admin, outside Admin's union, refused by Allow, and
// admitted only by a door registered through Exactly.
func TestModeratorIsOutsideAdminsUnion(t *testing.T) {
	if got, ok := Parse("moderator"); !ok || got != Moderator {
		t.Fatalf(`Parse("moderator") = %q, %v; want %q, true`, got, ok, Moderator)
	}
	all := All()
	if i := slices.Index(all, Moderator); i < 1 || all[i-1] != Usage || i+1 >= len(all) || all[i+1] != Admin {
		t.Errorf("All() = %v; want moderator after usage and before admin", all)
	}
	if s := Exactly(Moderator); !s.Permits(Moderator) || s.Permits(Admin) {
		t.Errorf("Exactly(Moderator) = %v; want moderator alone", s.Roles())
	}
	for _, r := range all {
		switch r {
		case Run, Team, Platform, Usage, Moderator:
			continue
		}
		if Allow(r).Permits(Moderator) {
			t.Errorf("Allow(%s) permits moderator", r)
		}
	}
	for _, roles := range [][]Role{{Moderator}, {Admin, Moderator}} {
		func() {
			defer func() {
				if msg, _ := recover().(string); !strings.Contains(msg, "Exactly(Moderator)") {
					t.Errorf("Allow(%v) panic = %q; want it to say to use Exactly(Moderator)", roles, msg)
				}
			}()
			Allow(roles...)
		}()
	}
}
