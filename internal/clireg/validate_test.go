package clireg

import (
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	run := func(*Invocation) error { return nil }
	fb := func(_, _ []string) {}
	fbErr := func(_, _ []string) error { return nil }
	leaf := func(name string, aliases ...string) *Node {
		return &Node{Name: name, Aliases: aliases, Run: run, Audience: Customer}
	}
	// under wraps n as the only child of a root with a fallback.
	under := func(n ...*Node) *Node {
		return &Node{Name: "carlos", Children: n, Fallback: fb}
	}

	tests := []struct {
		name string
		root *Node
		want string // a substring every error must contain; the ID comes first
	}{
		{"branch with Run", under(&Node{Name: "apps", Children: []*Node{leaf("set")}, Fallback: fb, Run: run}),
			"apps: "},
		{"neither branch nor leaf", under(&Node{Name: "apps", Audience: Customer}),
			"apps: "},
		{"duplicate name", under(&Node{Name: "apps", Children: []*Node{leaf("set"), leaf("set")}, Fallback: fb}),
			"apps set: "},
		{"alias equals a sibling's name", under(&Node{Name: "apps", Children: []*Node{leaf("set"), leaf("list", "set")}, Fallback: fb}),
			"apps list: "},
		{"duplicate alias", under(&Node{Name: "apps", Children: []*Node{leaf("set", "s"), leaf("list", "s")}, Fallback: fb}),
			"apps list: "},
		{"whitespace in a name", under(&Node{Name: "apps", Children: []*Node{leaf("set"), leaf("apps list")}, Fallback: fb}),
			"apps apps list: "},
		{"empty alias", under(&Node{Name: "apps", Children: []*Node{leaf("set", ""), leaf("list")}, Fallback: fb}),
			"apps set: "},
		{"internal audience on a transparent word", under(&Node{Name: "system", Children: []*Node{{Name: "router", Transparent: true, Audience: Internal}, leaf("update")}, Fallback: fb}),
			"system router: "},
		{"duplicate with a transparent sibling", under(&Node{Name: "system", Children: []*Node{{Name: "router", Transparent: true}, leaf("update", "router")}, Fallback: fb}),
			"system update: "},
		{"Default naming no child", under(&Node{Name: "canary", Children: []*Node{leaf("deploy")}, Default: "deplo", DefaultOn: OnWord, Fallback: fb}),
			"canary: "},
		{"Default with empty DefaultOn", under(&Node{Name: "canary", Children: []*Node{leaf("deploy")}, Default: "deploy", Fallback: fb}),
			"canary: "},
		{"DefaultLeaf with empty DefaultOn", under(&Node{Name: "instances", Children: []*Node{leaf("create")}, DefaultLeaf: leaf(""), Fallback: fb}),
			"instances: "},
		{"DefaultLeaf and Default both set", under(&Node{Name: "canary", Children: []*Node{leaf("deploy")}, Default: "deploy", DefaultLeaf: leaf(""), DefaultOn: OnAbsent | OnFlag | OnWord}),
			"canary: "},
		{"branch with no default and no Fallback", under(&Node{Name: "apps", Children: []*Node{leaf("set")}}),
			"apps: "},
		{"partial default and no Fallback", under(&Node{Name: "config", Children: []*Node{leaf("list")}, Default: "list", DefaultOn: OnAbsent | OnFlag}),
			"config: "},
		{"internal audience on a plain word", under(&Node{Name: "snapshot", Run: run, Audience: Internal}),
			"snapshot: "},
		{"empty audience on a leaf", under(&Node{Name: "apps", Children: []*Node{{Name: "set", Run: run}}, Fallback: fb}),
			"apps set: "},
		{"empty audience on a default leaf", under(&Node{Name: "instances", Children: []*Node{leaf("create")}, DefaultLeaf: &Node{Run: run}, DefaultOn: OnAbsent | OnFlag | OnWord}),
			"instances: "},
		{"transparent with children", under(&Node{Name: "system", Children: []*Node{{Name: "router", Transparent: true, Children: []*Node{leaf("x")}}, leaf("update")}, Fallback: fb}),
			"system router: "},
		{"transparent with Run", under(&Node{Name: "system", Children: []*Node{{Name: "router", Transparent: true, Run: run}, leaf("update")}, Fallback: fb}),
			"system router: "},
		{"root with no fallback", &Node{Name: "carlos", Children: []*Node{leaf("x")}},
			"<root>: "},
		{"Fallback and FallbackErr both set", under(&Node{Name: "media", Children: []*Node{leaf("convert")}, Fallback: fb, FallbackErr: fbErr}),
			"media: "},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			errs := Validate(tc.root)
			if len(errs) == 0 {
				t.Fatalf("Validate returned no errors, want one naming %q", tc.want)
			}
			found := false
			for _, err := range errs {
				if strings.HasPrefix(err.Error(), tc.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("Validate errors %q: none starts with %q", errs, tc.want)
			}
		})
	}
}

func TestValidateInternalWord(t *testing.T) {
	root := &Node{Name: "carlos", Fallback: func(_, _ []string) {}, Children: []*Node{
		{Name: "__demo-snapshot", Run: func(*Invocation) error { return nil }, Audience: Internal},
	}}
	if errs := Validate(root); len(errs) != 0 {
		t.Fatalf("Validate(__ internal leaf) = %q, want none", errs)
	}
}

func TestValidateWalkFixture(t *testing.T) {
	var rec record
	off := false
	if errs := Validate(fixture(&rec, &off)); len(errs) != 0 {
		t.Fatalf("Validate(walk fixture) = %q, want none", errs)
	}
}

func TestValidateReportsEveryError(t *testing.T) {
	root := &Node{Name: "carlos", Fallback: func(_, _ []string) {}, Children: []*Node{
		{Name: "a"},
		{Name: "b"},
	}}
	if errs := Validate(root); len(errs) != 2 {
		t.Fatalf("Validate = %q, want two errors", errs)
	}
}
