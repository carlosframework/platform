package startwords

import (
	"reflect"
	"strings"
	"testing"
)

func commands(a Advice) (out []string) {
	for _, s := range a.Steps {
		out = append(out, s.Commands...)
	}
	return out
}

func TestAdviceGivesOnlyTheStepsItNeeds(t *testing.T) {
	base := Facts{App: "shop", Host: "a.example.com", Channel: "edge", Version: "v12", Path: []string{"edge"}}
	with := func(mut func(*Facts)) Facts { f := base; mut(&f); return f }
	ship := []string{
		"carlos releases pull v12 --app shop --out v12",
		"carlos ship --from-release v12 --app shop --version v12-stateless --stateless",
	}
	edge := "carlos promote --app shop v12-stateless edge"
	for _, tc := range []struct {
		name string
		f    Facts
		want []string
	}{
		{"the first channel", base, append(ship[:2:2], edge)},
		{"a later channel", with(func(f *Facts) { f.Channel, f.Path = "beta", []string{"edge", "beta"} }),
			append(ship[:2:2], edge, "carlos promote --app shop v12-stateless beta")},
		{"pinned", with(func(f *Facts) { f.Pin = "v12" }),
			append(ship[:2:2], edge, "carlos instances set a.example.com --app shop --pin v12-stateless")},
		{"updates held", with(func(f *Facts) { f.Held = true }),
			append(ship[:2:2], edge, "carlos instances update a.example.com --app shop")},
		{"another instance untied", with(func(f *Facts) { f.Untied = []string{"b.example.com"} }),
			append([]string{"carlos instances label --app shop b.example.com"}, append(ship[:2:2], edge)...)},
		{"the release already says so", with(func(f *Facts) { f.Stateless = true }), nil},
		{"the release already says so, pinned to another", with(func(f *Facts) { f.Stateless, f.Pin = true, "v9" }),
			[]string{"carlos instances set a.example.com --app shop --pin v12"}},
		{"the release could not be read", with(func(f *Facts) { f.Version, f.Path = "", nil }), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, reason := range []string{NoSavedCopy, SetAside, UnusableCopy} {
				a, ok := For(reason, tc.f)
				if !ok || a.Why == "" || a.Choice == "" || a.Support == "" || Short(reason) == "" {
					t.Fatalf("%s: %+v", reason, a)
				}
				if got := commands(a); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("%s: commands\n%s\nwant\n%s", reason, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
				}
			}
		})
	}
	ready, _ := For(NoSavedCopy, with(func(f *Facts) { f.Stateless = true }))
	for name, f := range map[string]Facts{"pinned": with(func(f *Facts) { f.Stateless, f.Pin = true, "v9" }), "held": with(func(f *Facts) { f.Stateless, f.Held = true, true })} {
		if a, _ := For(NoSavedCopy, f); len(a.Steps) != 1 || a.Choice == ready.Choice {
			t.Errorf("%s: says it starts without the step it needs first: %+v", name, a)
		}
	}
	if a, _ := For(NotListed, base); a.Heading == "" || a.Heading == ready.Heading {
		t.Errorf("the heading for an instance that may be fine is %q", a.Heading)
	}
	if a, ok := For(NotListed, base); !ok || len(a.Steps) != 0 || a.Choice != "" {
		t.Fatalf("not listed = %+v, %v", a, ok)
	}
	if _, ok := For("later", base); ok || Short("later") != "" {
		t.Fatal("a reason this build does not know has words")
	}
}
