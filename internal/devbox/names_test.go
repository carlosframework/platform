package devbox

import (
	"errors"
	"strings"
	"testing"
)

func TestValidName(t *testing.T) {
	for _, ok := range []string{"shop", "a", "x-1", strings.Repeat("a", 63)} {
		if err := ValidName(ok); err != nil {
			t.Errorf("ValidName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "a-", "A", "a_b", "a.b", strings.Repeat("a", 64)} {
		err := ValidName(bad)
		if !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidName(%q) = %v, want ErrInvalidName", bad, err)
		}
	}
}

func TestNameFromBranch(t *testing.T) {
	long := strings.Repeat("a", 62) + "/" + strings.Repeat("b", 17) // 80 chars
	cases := []struct{ in, want string }{
		{"Feature/Widget_GTM", "feature-widget-gtm"},
		{"a///b___c...d", "a-b-c-d"},
		{"--main--", "main"},
		{long, strings.Repeat("a", 62)},
		{strings.Repeat("a", 62) + "-" + strings.Repeat("b", 17), strings.Repeat("a", 62)},
	}
	for _, c := range cases {
		got, err := NameFromBranch(c.in)
		if err != nil || got != c.want {
			t.Errorf("NameFromBranch(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
		if err == nil && ValidName(got) != nil {
			t.Errorf("NameFromBranch(%q) = %q is not a valid name", c.in, got)
		}
	}
	// 80 characters, cut lands on a hyphen: no trailing hyphen.
	b := strings.Repeat("a", 63) + "-" + strings.Repeat("b", 16)
	if len(b) != 80 {
		t.Fatalf("setup: len %d", len(b))
	}
	if got, err := NameFromBranch(b); err != nil || got != strings.Repeat("a", 63) {
		t.Errorf("long branch = %q, %v", got, err)
	}
	b = strings.Repeat("a", 62) + "-" + strings.Repeat("b", 17)
	if got, err := NameFromBranch(b); err != nil || len(got) != 62 || strings.HasSuffix(got, "-") {
		t.Errorf("hyphen at cut = %q, %v", got, err)
	}
	for _, none := range []string{"///", "", "___", "éü"} {
		if _, err := NameFromBranch(none); !errors.Is(err, ErrNoNameInBranch) {
			t.Errorf("NameFromBranch(%q) err = %v, want ErrNoNameInBranch", none, err)
		}
	}
}
