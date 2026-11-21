package edge

import (
	"strings"
	"testing"
)

func TestParseHeadersAcceptsTheSupportedForms(t *testing.T) {
	file := "\ufeff# Exact releases never change.\r\n" +
		"/1.0.0/*\r\n" +
		"  Cache-Control: public, max-age=31536000, immutable\r\n" +
		"  Access-Control-Allow-Origin: *\r\n" +
		"\r\n" +
		"# The floating major moves to each new 1.x.\r\n" +
		"/1/*\r\n" +
		"  Cache-Control: public, max-age=300\r\n" +
		"  Access-Control-Allow-Origin: *\r\n" +
		"https://www.example.com/docs/:page\r\n" +
		"\tTiming-Allow-Origin: *\r\n" +
		"/lower\r\n" +
		"  cache-control: no-store\r\n"
	hs, err := parseHeaders([]byte(file))
	if err != nil {
		t.Fatalf("parseHeaders: %v", err)
	}
	if len(hs.rules) != 4 {
		t.Fatalf("%d rules, want 4", len(hs.rules))
	}
	if got := hs.rules[0].set.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("rules[0] Cache-Control = %q", got)
	}
	if got := hs.rules[0].set.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("rules[0] Access-Control-Allow-Origin = %q", got)
	}
	if hs.rules[2].host != "www.example.com" || hs.rules[2].set.Get("Timing-Allow-Origin") != "*" {
		t.Errorf("rules[2] = %+v, want the www.example.com host and a tab-indented header", hs.rules[2])
	}
	if _, ok := hs.rules[3].set["Cache-Control"]; !ok || hs.rules[3].set.Get("Cache-Control") != "no-store" {
		t.Errorf("rules[3].set = %v, want the lowercase name stored as Cache-Control", hs.rules[3].set)
	}
}

func TestParseHeadersRefusesWhatItCannotServe(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"cookie", "/a\n  Set-Cookie: a=b\n", "not supported yet"},
		{"platform header", "/a\n  X-Carlos-Version: x\n", "not supported yet"},
		{"other origin", "/a\n  Access-Control-Allow-Origin: https://a.example\n", "*"},
		{"policy", "/a\n  Cross-Origin-Resource-Policy: anywhere\n", "cross-origin"},
		{"cache directives", "/a\n  Cache-Control: max-age=1, ,\n", "Cache-Control"},
		{"header first", "  Cache-Control: no-store\n/a\n  Cache-Control: no-store\n", "before a path"},
		{"path alone", "/a\n", "no headers"},
		{"bad path", "/a/*/b\n  Cache-Control: no-store\n", "* must be the last segment"},
		{"detach", "/a\n  ! Cache-Control\n", "not supported"},
		{"control byte", "/a\n  Cache-Control: no-store\x01\n", "value"},
		{"no colon", "/a\n  Cache-Control no-store\n", "Name: value"},
		{"empty value", "/a\n  Cache-Control:\n", "empty"},
		{"path and more", "/a /b\n  Cache-Control: no-store\n", "nothing else"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseHeaders([]byte(tc.in))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "line ") {
				t.Fatalf("parseHeaders(%q) = %v, want an error naming a line and containing %q", tc.in, err, tc.want)
			}
		})
	}
}

func TestParseHeadersKeepsTheGoodLinesAroundABadOne(t *testing.T) {
	file := "/a\n  Cache-Control: no-store\n" +
		"/b/*/c\n  Access-Control-Allow-Origin: *\n  Timing-Allow-Origin: *\n" +
		"/d\n  Set-Cookie: x=y\n  Cache-Control: max-age=60\n"
	hs, err := parseHeaders([]byte(file))
	if err == nil || !strings.Contains(err.Error(), "line 3:") || !strings.Contains(err.Error(), "line 7:") {
		t.Fatalf("err = %v, want lines 3 and 7 named", err)
	}
	if len(hs.rules) != 2 {
		t.Fatalf("%d rules, want 2", len(hs.rules))
	}
	if a := hs.rules[0]; len(a.set) != 1 || a.set.Get("Cache-Control") != "no-store" {
		t.Errorf("/a set = %v, want only its own Cache-Control", a.set)
	}
	if d := hs.rules[1]; len(d.set) != 1 || d.set.Get("Cache-Control") != "max-age=60" {
		t.Errorf("/d set = %v, want only the good Cache-Control", d.set)
	}
}

func TestParseHeadersLimits(t *testing.T) {
	var b strings.Builder
	for range headersMaxRules + 1 {
		b.WriteString("/a\n  Cache-Control: no-store\n")
	}
	hs, err := parseHeaders([]byte(b.String()))
	if err == nil || !strings.Contains(err.Error(), "more than 100") || len(hs.rules) != headersMaxRules {
		t.Errorf("101 path lines: %d rules, err %v; want 100 rules and \"more than 100\"", len(hs.rules), err)
	}

	long := "/a\n  Cache-Control: no-store" + strings.Repeat("x", headersMaxLine+1-len("  Cache-Control: no-store")) + "\n"
	if _, err := parseHeaders([]byte(long)); err == nil || !strings.Contains(err.Error(), "longer than 2048") {
		t.Errorf("a 2,049-character line: %v, want \"longer than 2048\"", err)
	}
	longPath := "/" + strings.Repeat("a", headersMaxLine) + "\n  Cache-Control: no-store\n"
	if _, err := parseHeaders([]byte(longPath)); err == nil || !strings.Contains(err.Error(), "longer than 2048") {
		t.Errorf("a 2,049-character path line: %v, want \"longer than 2048\"", err)
	}

	// The line limit holds for comments and blank lines too.
	for name, line := range map[string]string{
		"comment":      "# " + strings.Repeat("x", headersMaxLine-1),
		"blank":        strings.Repeat(" ", headersMaxLine+1),
		"indented one": "  # " + strings.Repeat("x", headersMaxLine-3),
	} {
		if len(line) != headersMaxLine+1 {
			t.Fatalf("%s: test line is %d characters, want %d", name, len(line), headersMaxLine+1)
		}
		file := "/a\n  Cache-Control: no-store\n" + line + "\n"
		if _, err := parseHeaders([]byte(file)); err == nil || !strings.Contains(err.Error(), "line 3: longer than 2048") {
			t.Errorf("a 2,049-character %s line: %v, want \"line 3: longer than 2048\"", name, err)
		}
	}

	// The path-line cap counts every path line, usable or not: a valid path
	// after 100 refused ones is the 101st and is not an active rule.
	b.Reset()
	for range headersMaxRules {
		b.WriteString("/a/*/b\n  Cache-Control: no-store\n")
	}
	b.WriteString("/late\n  Cache-Control: no-store\n")
	hs, err = parseHeaders([]byte(b.String()))
	if err == nil || !strings.Contains(err.Error(), "line 201: more than 100") || len(hs.rules) != 0 {
		t.Errorf("a valid path after 100 refused ones: %d rules, err %v; want no rules and \"line 201: more than 100\"", len(hs.rules), err)
	}
	b.Reset()
	for range headersMaxRules {
		b.WriteString("/h\n")
	}
	b.WriteString("/late\n  Cache-Control: no-store\n")
	hs, err = parseHeaders([]byte(b.String()))
	if err == nil || !strings.Contains(err.Error(), "more than 100") || len(hs.rules) != 0 {
		t.Errorf("a valid path after 100 headerless ones: %d rules, err %v; want no rules and \"more than 100\"", len(hs.rules), err)
	}

	big := strings.Repeat("# filler\n", headersMaxBytes/len("# filler\n")+1)
	if _, err := parseHeaders([]byte(big)); err == nil || !strings.Contains(err.Error(), "the limit is") {
		t.Errorf("a file over 256 KiB: %v, want \"the limit is\"", err)
	}
}

func TestHeaderLookupLastRuleWins(t *testing.T) {
	hs, err := parseHeaders([]byte("/*\n  Access-Control-Allow-Origin: *\n  Cache-Control: no-store\n" +
		"/1.0.0/*\n  Cache-Control: public, max-age=31536000, immutable\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := hs.lookup("h", "/1.0.0/a.css")
	if got.Get("Access-Control-Allow-Origin") != "*" || got.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("lookup /1.0.0/a.css = %v, want both headers with the immutable Cache-Control", got)
	}
	if got := hs.lookup("h", "/x"); got.Get("Cache-Control") != "no-store" {
		t.Errorf("lookup /x = %v, want no-store", got)
	}
	// The result is the caller's: changing it must not change the rules.
	hs.lookup("h", "/x").Set("Cache-Control", "changed")
	if got := hs.lookup("h", "/x"); got.Get("Cache-Control") != "no-store" {
		t.Errorf("lookup after a caller's edit = %v, want no-store", got)
	}
	if got := (*headerRules)(nil).lookup("h", "/x"); got != nil {
		t.Errorf("nil set lookup = %v, want nil", got)
	}
	only, _ := parseHeaders([]byte("/docs/*\n  Cache-Control: no-store\nhttps://other.example/*\n  Cache-Control: no-cache\n"))
	if got := only.lookup("h", "/x"); got != nil {
		t.Errorf("lookup with no match = %v, want nil", got)
	}
	if got := only.lookup("other.example", "/x"); got.Get("Cache-Control") != "no-cache" {
		t.Errorf("lookup on the named host = %v, want no-cache", got)
	}
}

func TestParseHeadersCacheControlQuotes(t *testing.T) {
	for _, ok := range []string{
		`no-cache="X-One, X-Two"`,
		`private="Set-Cookie", max-age=60`,
		`public, no-cache="a,b,c", immutable`,
	} {
		if _, err := parseHeaders([]byte("/a\n  Cache-Control: " + ok + "\n")); err != nil {
			t.Errorf("Cache-Control: %s refused: %v", ok, err)
		}
	}
	hs, _ := parseHeaders([]byte("/a\n  Cache-Control: no-cache=\"X-One, X-Two\"\n"))
	if got := hs.rules[0].set.Get("Cache-Control"); got != `no-cache="X-One, X-Two"` {
		t.Errorf("quoted comma stored as %q", got)
	}
	for _, bad := range []string{
		`no-cache="X-One`,
		`no-cache="X-One, X-Two`,
		`no-cache=X-One"`,
		`no-cache="a"b"`,
		`no-cache="a\\b"`,
		`no-cache="a", , public`,
		`max-age=`,
	} {
		if _, err := parseHeaders([]byte("/a\n  Cache-Control: " + bad + "\n")); err == nil || !strings.Contains(err.Error(), "Cache-Control") {
			t.Errorf("Cache-Control: %s = %v, want a Cache-Control refusal", bad, err)
		}
	}
}

func TestParseHeadersComments(t *testing.T) {
	hs, err := parseHeaders([]byte("/a\n  Cache-Control: no-store\n  # note\n  Timing-Allow-Origin: *\n"))
	if err != nil || len(hs.rules) != 1 || len(hs.rules[0].set) != 2 {
		t.Fatalf("indented comment: %v, %+v; want one rule with both headers", err, hs)
	}
	// A "#" in a value is part of the value, which these headers never take.
	_, err = parseHeaders([]byte("/a\n  Cache-Control: max-age=60 # note\n"))
	if err == nil || !strings.Contains(err.Error(), "Cache-Control") {
		t.Fatalf("value with a trailing comment: %v, want a Cache-Control refusal", err)
	}
}

func TestPackDirRefusesABadHeadersFile(t *testing.T) {
	var many strings.Builder
	for range headersMaxRules + 1 {
		many.WriteString("/a\n  Cache-Control: no-store\n")
	}
	for _, tc := range []struct{ name, file, want string }{
		{"unsupported header", "/a\n  Set-Cookie: a=b\n", "line 2:"},
		{"bad value", "/a\n  Access-Control-Allow-Origin: https://a.example\n", "line 2:"},
		{"header before a path", "  Cache-Control: no-store\n", "line 1:"},
		{"path with no headers", "/a\n", "line 1:"},
		{"bad path", "/a/*/b\n  Cache-Control: no-store\n", "line 1:"},
		{"too many paths", many.String(), "more than 100"},
		{"long line", "/a\n  Cache-Control: no-store" + strings.Repeat("x", headersMaxLine) + "\n", "line 2:"},
		{"big file", strings.Repeat("# filler\n", headersMaxBytes/len("# filler\n")+1), "limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := PackDir(writeTree(t, map[string]string{"index.html": "home", "_headers": tc.file}))
			if err == nil || !strings.Contains(err.Error(), "_headers") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("PackDir = %v, want a refusal naming _headers and %q", err, tc.want)
			}
		})
	}

	good := "/a\n  Cache-Control: no-store\n"
	if _, err := PackDir(writeTree(t, map[string]string{"index.html": "home", "_headers": good})); err != nil {
		t.Fatalf("PackDir with a good _headers: %v", err)
	}
	// Only the root file is the rules file; one deeper is content.
	if _, err := PackDir(writeTree(t, map[string]string{"sub/_headers": "not rules"})); err != nil {
		t.Fatalf("PackDir with a nested _headers: %v", err)
	}
}

// Equipo's devbox previews ship these four on every path (discussion 1323).
func TestParseHeadersSecurityHeaders(t *testing.T) {
	file := "/*\n" +
		"  Content-Security-Policy: default-src 'none'; connect-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; media-src 'self'; form-action 'none'; frame-src 'none'; base-uri 'none'; object-src 'none'; frame-ancestors https://equipo.example\n" +
		"  X-Content-Type-Options: nosniff\n" +
		"  Referrer-Policy: no-referrer\n" +
		"  X-DNS-Prefetch-Control: off\n"
	hs, err := parseHeaders([]byte(file))
	if err != nil {
		t.Fatalf("parseHeaders: %v", err)
	}
	got := hs.lookup("a.example", "/index.html")
	for name, want := range map[string]string{
		"Content-Security-Policy": "default-src 'none'; connect-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; media-src 'self'; form-action 'none'; frame-src 'none'; base-uri 'none'; object-src 'none'; frame-ancestors https://equipo.example",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"X-Dns-Prefetch-Control":  "off",
	} {
		if got.Get(name) != want {
			t.Errorf("%s = %q, want %q", name, got.Get(name), want)
		}
	}
}

func TestParseHeadersSecurityHeaderValues(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		ok          bool
	}{
		{"Content-Security-Policy", "default-src 'self'", true},
		{"Content-Security-Policy", "default-src 'self';", true},
		{"Content-Security-Policy", "upgrade-insecure-requests; default-src https: 'nonce-abc+/='", true},
		{"Content-Security-Policy", "default-src 'self', frame-ancestors 'none'", true},
		{"Content-Security-Policy", "Default-Src 'self'", true},
		{"Content-Security-Policy", ";", false},
		{"Content-Security-Policy", "default-src 'self',", false},
		{"Content-Security-Policy", "'self' default-src", false},
		{"Content-Security-Policy", "default_src 'self'", false},
		{"X-Content-Type-Options", "nosniff", true},
		{"X-Content-Type-Options", "NoSniff", true},
		{"X-Content-Type-Options", "sniff", false},
		{"Referrer-Policy", "no-referrer", true},
		{"Referrer-Policy", "no-referrer, strict-origin-when-cross-origin", true},
		{"Referrer-Policy", "unsafe-url", true},
		{"Referrer-Policy", "never", false},
		{"Referrer-Policy", "no-referrer,", false},
		{"X-DNS-Prefetch-Control", "off", true},
		{"X-DNS-Prefetch-Control", "on", true},
		{"X-DNS-Prefetch-Control", "no", false},
	} {
		t.Run(tc.name+"/"+tc.value, func(t *testing.T) {
			_, err := parseHeaders([]byte("/a\n  " + tc.name + ": " + tc.value + "\n"))
			if tc.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.ok && (err == nil || strings.Contains(err.Error(), "not supported yet")) {
				t.Fatalf("err = %v, want the value refused", err)
			}
		})
	}
}
