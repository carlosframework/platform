package console

import "testing"

func TestKeymailOrigin(t *testing.T) {
	for _, tt := range []struct{ base, want string }{
		{"https://keymail.dev", "https://keymail.dev"},
		{"http://127.0.0.1:12345", "http://127.0.0.1:12345"},
		{"https://mail-2.example.com:8443/path?q=1#fragment", "https://mail-2.example.com:8443"},
		{"https://KEYMAIL.dev.", "https://KEYMAIL.dev."},
		{"http://[::1]:12345", "http://[::1]:12345"},
		{"https://[2001:db8::1]", "https://[2001:db8::1]"},
		{"https://keymail.dev:", "https://keymail.dev:"},
		{"https://*.example.com", ""},
		{"https://*", ""},
		{"https://keymail.dev;sandbox", ""},
		{"https://a'b", ""},
		{"https://a,b", ""},
		{"https://:443", ""},
		{"https://mail_example.com", ""},
		{"https://[keymail.dev]", ""},
		{"https://[127.0.0.1]", ""},
		{"https://::1", ""},
		{"https://[fe80::1%25eth0]", ""},
		{"https://keymail.dev:port", ""},
		{"https://keymail.dev:*", ""},
		{"https://keymail.dev:12;script-src", ""},
		{"https://keymail.dev:12:34", ""},
		{"https://keymail.dev bad", ""},
		{"https://keymail.dev\r\nX-Test: bad", ""},
		{"https://%2a.example.com", ""},
		{"https://[::1", ""},
		{"https:///path", ""},
		{"//keymail.dev", ""},
		{"ftp://keymail.dev", ""},
		{"javascript:alert(1)", ""},
		{"", ""},
	} {
		t.Run(tt.base, func(t *testing.T) {
			if got := NewKeymail(tt.base, "").Origin(); got != tt.want {
				t.Errorf("Origin() = %q, want %q", got, tt.want)
			}
		})
	}
	if got := (*Keymail)(nil).Origin(); got != "" {
		t.Errorf("nil Origin() = %q", got)
	}
}
