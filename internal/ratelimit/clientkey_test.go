package ratelimit

import "testing"

func TestClientKey(t *testing.T) {
	for _, c := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"203.0.113.9", "203.0.113.9/32", true},
		{"::ffff:203.0.113.9", "203.0.113.9/32", true},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64", true},
		{"fe80::1%eth0", "fe80::/64", true},
		{"not-an-ip", "", false},
		{"", "", false},
	} {
		p, ok := ClientKey(c.in)
		if ok != c.ok {
			t.Errorf("ClientKey(%q) ok = %v, want %v", c.in, ok, c.ok)
			continue
		}
		if ok && p.String() != c.want {
			t.Errorf("ClientKey(%q) = %s, want %s", c.in, p, c.want)
		}
	}
}
