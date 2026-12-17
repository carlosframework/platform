package host

import (
	"strings"
	"testing"
)

// TestDomainsLoopArms: the domains loop arms on a box with the apps domain,
// except a region HA group member (#1091): a member carries the apps domain
// only so its edge derives the per-account wildcard parents, and its DNS and
// TLS health stamps stay off, as before it carried it.
func TestDomainsLoopArms(t *testing.T) {
	for _, c := range []struct {
		name   string
		env    map[string]string
		arms   bool
		reason string
	}{
		{"no apps domain", map[string]string{}, false, "PLATFORM_APPS_DOMAIN is not set"},
		{"blank apps domain", map[string]string{"PLATFORM_APPS_DOMAIN": "  "}, false, "PLATFORM_APPS_DOMAIN is not set"},
		{"fixed box", map[string]string{"PLATFORM_APPS_DOMAIN": "apps.example.test"}, true, ""},
		{"group member", map[string]string{"PLATFORM_APPS_DOMAIN": "apps.example.test", "CARLOS_BOX_REFERENCE": "group"}, false, "group member"},
		{"group member, no apps domain", map[string]string{"CARLOS_BOX_REFERENCE": "group"}, false, "PLATFORM_APPS_DOMAIN is not set"},
	} {
		t.Run(c.name, func(t *testing.T) {
			arms, reason := domainsLoopArms(func(k string) string { return c.env[k] })
			if arms != c.arms || (c.reason != "" && !strings.Contains(reason, c.reason)) || (c.arms && reason != "") {
				t.Fatalf("domainsLoopArms = %v, %q; want %v, containing %q", arms, reason, c.arms, c.reason)
			}
		})
	}
}
