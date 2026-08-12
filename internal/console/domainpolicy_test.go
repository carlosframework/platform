// internal/console/domainpolicy_test.go
package console

import "testing"

func TestAttachHostRefusal(t *testing.T) {
	cases := []struct {
		name, host, appsDomain string
		wantAllowed            bool
	}{
		{"plain custom fqdn", "www.example.com", "oncarlos.com", true},
		{"apex", "example.com", "oncarlos.com", true},
		{"uppercase rejected", "WWW.example.com", "oncarlos.com", false},
		{"empty host", "", "oncarlos.com", false},
		{"traversal shape", "../control/serial", "oncarlos.com", false},
		{"apps domain itself", "oncarlos.com", "oncarlos.com", false},
		{"under apps domain", "story.bdj.oncarlos.com", "oncarlos.com", false},
		{"apps domain unset allows customs", "www.example.com", "", true},
		{"suffix but not label boundary", "notoncarlos.com", "oncarlos.com", true},
	}
	for _, c := range cases {
		got := attachHostRefusal(c.host, c.appsDomain)
		if (got == "") != c.wantAllowed {
			t.Errorf("%s: attachHostRefusal(%q,%q) = %q, want allowed=%v", c.name, c.host, c.appsDomain, got, c.wantAllowed)
		}
	}
}
