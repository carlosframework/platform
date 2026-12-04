package identity

import "testing"

func TestCanonical(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"sam@keymail.dev", "sam@keymail.dev", true},
		{"  Sam@Keymail.DEV ", "sam@keymail.dev", true},
		{"paul@localhost:6245", "paul@localhost:6245", true},
		{"ſam@keymail.dev", "", false}, // U+017F: EqualFold makes it "s"
		{"Kim@keymail.dev", "", false}, // Kelvin sign: ToLower makes it "k"
		{"sİm@keymail.dev", "", false}, // dotted capital I
		{"sam@keymail.dev\x00", "", false},
		{"sam keymail.dev", "", false},
		{"sam@", "", false},
		{"@keymail.dev", "", false},
		{"", "", false},
	} {
		got, ok := Canonical(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Canonical(%q) = %q %v, want %q %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	if IsCanonical("Sam@keymail.dev") || IsCanonical("ſam@keymail.dev") || !IsCanonical("sam@keymail.dev") {
		t.Error("IsCanonical must accept only an already-canonical address")
	}
}
