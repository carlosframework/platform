package reqrec

import (
	"bytes"
	"testing"
)

func TestUAFamily(t *testing.T) {
	cases := map[string]string{
		"":                      "empty",
		"Mozilla/5.0 zgrab/0.x": "scanner",
		"Expanse, a Palo Alto Networks company, searches across the global IPv4 space": "scanner",
		"curl/8.7.1":           "tool",
		"python-requests/2.31": "tool",
		"Go-http-client/1.1":   "tool",
		"Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)":                                          "crawler",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36": "browser",
		"SomethingElse/1.0": "other",
	}
	for ua, want := range cases {
		if got := UAFamily(ua); got != want {
			t.Errorf("UAFamily(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestClientKeyAndPrefix(t *testing.T) {
	cases := []struct{ ip, key, prefix string }{
		{"203.0.113.7", "203.0.113.7/32", "203.0.113.0/24"},
		{"::ffff:203.0.113.7", "203.0.113.7/32", "203.0.113.0/24"},
		{"2001:db8:1234:5678:9abc::1", "2001:db8:1234:5678::/64", "2001:db8:1234::/48"},
		{"not-an-ip", "", ""},
	}
	for _, c := range cases {
		if got := ClientKey(c.ip); got != c.key {
			t.Errorf("ClientKey(%q) = %q, want %q", c.ip, got, c.key)
		}
		if got := ClientPrefix(c.ip); got != c.prefix {
			t.Errorf("ClientPrefix(%q) = %q, want %q", c.ip, got, c.prefix)
		}
	}
}

func TestClientHash(t *testing.T) {
	salt := bytes.Repeat([]byte{7}, 32)
	a, b := ClientHash(salt, "203.0.113.7/32"), ClientHash(salt, "203.0.113.8/32")
	if len(a) != 12 || a == b || a != ClientHash(salt, "203.0.113.7/32") {
		t.Errorf("hash not stable, distinct and 12 hex: %q %q", a, b)
	}
	if ClientHash(nil, "203.0.113.7/32") != "" || ClientHash(salt, "") != "" {
		t.Error("nil salt or empty key must give an empty hash")
	}
}
