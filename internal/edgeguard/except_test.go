package edgeguard

import (
	"strings"
	"testing"
)

func TestParseExceptions(t *testing.T) {
	for in, want := range map[string]string{
		"":                         "",
		"/wordpress":               "/wordpress",
		"/WordPress/":              "/wordpress",
		" /wordpress , /blog/old ": "/wordpress,/blog/old",
		"/wordpress,/wordpress":    "/wordpress",
		"/caf\u00e9":               "/caf\u00e9",
		"/a//b":                    "/a/b",
	} {
		if got, err := ParseExceptions(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"/", "//", "wordpress", "https://example.com/wordpress", "/a/../b", "/..", "/a?b", "/a#b", "/a;b", "/a%2fb",
		"/a b", "/a\nb", "/a\\b", "/a,", ",", "/./", "/*", "/" + strings.Repeat("a", 100),
		"none",
	} {
		if got, err := ParseExceptions(in); err == nil {
			t.Errorf("%q = %q, want an error", in, got)
		}
	}
	var many []string
	for i := range 21 {
		many = append(many, "/p"+string(rune('a'+i)))
	}
	if _, err := ParseExceptions(strings.Join(many, ",")); err == nil {
		t.Error("21 exceptions were accepted")
	}
	if got, err := ParseExceptions(strings.Join(many[:20], ",")); err != nil || got != strings.Join(many[:20], ",") {
		t.Errorf("20 exceptions: %q, %v", got, err)
	}
}

// A path is excepted when it lies under an exception however it is read, so
// one dressed up to leave the exception once decoded or cleaned is not.
func TestExcepted(t *testing.T) {
	const list = "/wordpress,/blog/old"
	for path, want := range map[string]bool{
		"/wordpress":                     true,
		"/wordpress/":                    true,
		"/WordPress/2026/index.php":      true,
		"/blog/old/xmlrpc.php":           true,
		"/wordpressx":                    false,
		"/blog":                          false,
		"/blog/older":                    false,
		"/a/wordpress":                   false,
		"/wp-login.php":                  false,
		"/":                              false,
		"":                               false,
		"/wordpress/../wp-login.php":     false,
		"/wordpress/%2e%2e/wp-login.php": false,
		"/wordpress/..;/wp-login.php":    false,
		"/wordpress/..\\wp-login.php":    false,
		"/%77ordpress":                   false,
	} {
		if got := Excepted(path, list); got != want {
			t.Errorf("Excepted(%q) = %v, want %v", path, got, want)
		}
	}
	if Excepted("/wordpress", "") {
		t.Error("an empty list excepts a path")
	}
}
