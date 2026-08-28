package host

import (
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// TestMemTier: the tier is a platform choice keyed on ONE manifest bit.
// Everything that isn't "declares children" — no manifest, no
// capabilities block, an unreadable sibling — is the default tier: the
// safe direction is the smaller cap, and the caps pass will say why the
// sibling is unreadable in its own advice.
func TestMemTier(t *testing.T) {
	rt := registry.Route{Host: "h.example.com", App: "app"}
	cases := []struct {
		name string
		m    *release.Manifest
		err  error
		want cgroup.Limit
	}{
		{"no manifest", nil, nil, cgroup.TierDefault},
		{"unreadable", nil, errors.New("boom"), cgroup.TierDefault},
		{"no capabilities", &release.Manifest{}, nil, cgroup.TierDefault},
		{"capabilities, no children", &release.Manifest{Capabilities: &caps.Set{V: caps.Version}}, nil, cgroup.TierDefault},
		{"children", &release.Manifest{Capabilities: &caps.Set{V: caps.Version, Children: true}}, nil, cgroup.TierChildren},
	}
	for _, c := range cases {
		tier := memTier(func(registry.Route) (*release.Manifest, error) { return c.m, c.err })
		if got := tier(rt); got != c.want {
			t.Errorf("%s: tier = %v, want %v", c.name, got, c.want)
		}
	}
}
