package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/svcrole"
)

// TestServicesHelpNamesEveryRole: each role list the services help prints
// names every role in the catalogue, but for the roles each list leaves
// out on purpose today: platform everywhere (platform access is minted for
// a platform account, not offered here), and team in the top-level summary.
// A role added to svcrole and not to the help fails here.
func TestServicesHelpNamesEveryRole(t *testing.T) {
	bracket := regexp.MustCompile(`--role <([a-z|]+)>`)
	fromBracket := func(text string) []string {
		m := bracket.FindStringSubmatch(text)
		if m == nil {
			t.Fatalf("no --role <...> list in %q", text)
		}
		return strings.Split(m[1], "|")
	}
	flag := strings.TrimSuffix(strings.TrimPrefix(servicesCreateRoleHelp, "role: "), " (required)")
	flagRoles := strings.Split(strings.ReplaceAll(flag, " or ", ", "), ", ")
	for _, c := range []struct {
		name    string
		listed  []string
		omitted []svcrole.Role
	}{
		{"services help", fromBracket(servicesUsage), []svcrole.Role{svcrole.Team, svcrole.Platform}},
		{"create usage line", fromBracket(servicesCreateUsage), []svcrole.Role{svcrole.Platform}},
		{"--role flag help", flagRoles, []svcrole.Role{svcrole.Platform}},
	} {
		var want []string
		for _, r := range svcrole.All() {
			if !slices.Contains(c.omitted, r) {
				want = append(want, string(r))
			}
		}
		if !slices.Equal(c.listed, want) {
			t.Errorf("%s lists %v, want %v", c.name, c.listed, want)
		}
	}
}
