package host

import (
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostenv"
)

// appsDomainBoundary is the boundary set every door must agree on (#1091):
// value, and whether a member may carry it.
func appsDomainBoundary() []struct {
	value string
	valid bool
} {
	l63 := strings.Repeat("a", 63)
	at253 := l63 + "." + l63 + "." + l63 + "." + strings.Repeat("b", 56) + ".test"
	at254 := l63 + "." + l63 + "." + l63 + "." + strings.Repeat("b", 57) + ".test"
	return []struct {
		value string
		valid bool
	}{
		{"apps.example.test", true}, {l63 + ".test", true}, {at253, true},
		{at254, false}, {strings.Repeat("a", 64) + ".test", false},
		{"apps.example.test.", false}, {"Apps.example.test", false},
		// Present but empty reads as unset at every door; a numeric
		// top-level label is never an apps domain.
		{"", true}, {"192.0.2.1", false},
	}
}

// TestGroupStartAppsDomainBoundary: a member's agent start re-checks its
// host.env through the group allowlist. Before #1091 it projected only known
// keys, so an invalid apps domain passed silently; now the same rule as
// seed and assembly applies.
func TestGroupStartAppsDomainBoundary(t *testing.T) {
	for _, c := range appsDomainBoundary() {
		t.Run(c.value[:min(len(c.value), 20)], func(t *testing.T) {
			cfg, env := groupConfigFixture()
			env["PLATFORM_APPS_DOMAIN"] = c.value
			err := validateGroupEnvironment(cfg, func(k string) string { return env[k] })
			if c.valid && err != nil {
				t.Fatalf("valid apps domain refused at start: %v", err)
			}
			if !c.valid && !errors.Is(err, hostenv.ErrValue) {
				t.Fatalf("agent start: %v, want ErrValue", err)
			}
		})
	}
}
