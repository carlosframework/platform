package demo

import "testing"

func TestDemoAPIOrigin(t *testing.T) {
	for _, origin := range []string{"https://example.com", "https://123.example.com", "https://0x7f.example.com", "https://xn--bcher-kva.example.com", "https://example.c0ffee", "https://example.0xshop"} {
		if !ValidAPIOrigin(origin) {
			t.Errorf("rejected DNS origin %q", origin)
		}
	}
	for _, origin := range []string{"", "http://example.com", "https://example.com/", "https://example.com:443", "https://example.com?", "https://example.com#", "https://Example.com", "https://example.com.", "https://127.1", "https://0x7f.1", "https://1.2.3", "https://1.2.3.4.5", "https://2130706433.0", "https://example.123", "https://example.0x", "https://example.0x7f", "https://example.0xabcdef", "https://example.0001", "https://[::1]"} {
		if ValidAPIOrigin(origin) {
			t.Errorf("accepted invalid origin %q", origin)
		}
	}
}
