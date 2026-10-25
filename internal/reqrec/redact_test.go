package reqrec

import (
	"encoding/base64"
	"encoding/hex"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestMaskPath: a stored path keeps only segments of a plainly harmless shape
// (short, or lower-case words) and masks every other segment whole.
func TestMaskPath(t *testing.T) {
	kept := []string{
		"/wp-login.php",
		"/.env",
		"/.git/config",
		"/phpinfo.php",
		"/vendor/phpunit/phpunit/src/Util/PHP/eval-stdin.php",
		"/_ignition/execute-solution",
		"/@fs/etc/passwd",
		"/HNAP1",
		"/GponForm",
		"/en/articles/how-do-i-access-the-admin-pane-2023",
		"/export-attendees-from-all-events-2023",
		"/blog/export-attendees-from-all-events-2023",
		"/api/v2/customers",
		"/api/v2/users/12345/orders/67890",
		"/cgi-bin/luci",
		"/server-status",
		"/actuator/health",
		"/wp-content/uploads/2023/08/logo-gold.png",
		"/static/../.env", // /static/..%2f.env, decoded
		"/a//b/./c/",
		"/video/h264/utf8/mp4",
	}
	for _, in := range kept {
		if got := MaskPath(in); got != in {
			t.Errorf("MaskPath(%q) = %q, want it kept", in, got)
		}
	}
	masked := map[string]string{
		// The final review's C1 cases.
		"/reset/rKpWmTzQvLsNxYhJbCfDaGeS":         "/reset/[masked]",
		"/reset/Xq3vB9kLmN2pQr7s/T1uVwYz4aBcDeFg": "/reset/[masked]/[masked]",
		"/zabcdefabcdefabcdefabcdefabcdefab":      "/[masked]",
		// The re-review's: the long pieces go, a short piece may stay.
		"/reset/xRL0/6P75ck6doc6ArQGG1qK":         "/reset/[masked]/[masked]",
		"/reset/YwvwSAJbdGtF/r/qYePZZbJxpVBrDWtE": "/reset/[masked]/[masked]/[masked]",
		// Hex, UUID, base32, and the original reset link.
		"/t/0123456789abcdef0123456789abcdef":           "/t/[masked]",
		"/reset/3f9a0c1d-2e4b-5a69-7887-766554433221":   "/reset/[masked]",
		"/f/3f9a0c1d-2e4b-5a69-7887-766554433221.png":   "/f/[masked]",
		"/c/mfrggzdfmztwq2lknnwg23tpoa":                 "/c/[masked]",
		"/reset/3f9a0c1d2e4b5a6978877665544332211":      "/reset/[masked]",
		"/i/eyJhbGciOiJIUzI1NiJ9xQ2w9pLmNb7Ks4Ua/x.png": "/i/[masked]/x.png",
		"/a/Xq3vB9kL+mN2pQr7s/T1uVwYz4aBcDeFg=/b.js":    "/a/[masked]/[masked]/b.js",
		"/r/Xq3vB9kLmN2pQr7sT1uVw-Yz4aBcDeFgHiJkLmNoPq": "/r/[masked]",
		// Grouped hex and digits: lower-case word shapes, but the compound
		// judgement (24+ hex characters once - and _ are dropped) masks them.
		"/key/9f3a-c1d2-e4b5-a697-8877-6655":          "/key/[masked]",
		"/key/9f3a_c1d2_e4b5_a697_8877_6655":          "/key/[masked]",
		"/activate/3f9a0c-1d2e4b-5a6978-877665":       "/activate/[masked]",
		"/n/12345678-87654321-11223344-55667788":      "/n/[masked]",
		"/d/report.9f3a-c1d2-e4b5-a697-8877-6655.pdf": "/d/[masked]",
		// Short pieces that only together could be a token (rule 5).
		"/s/aB3dE6/f6GhI7/j9KlM8/x": "/s/[masked]/[masked]/[masked]/[masked]",
	}
	for in, want := range masked {
		if got := MaskPath(in); got != want {
			t.Errorf("MaskPath(%q) = %q, want %q", in, got, want)
		}
	}
	// Over-masking the rule accepts on purpose: no shape test can tell these
	// from tokens, so they cost their evidence.
	over := map[string]string{
		"/Account/ForgotPasswordConfirmation":    "/Account/[masked]",
		"/Dockerfile":                            "/[masked]",
		"/short1234abcd":                         "/[masked]",
		"/blog/Export-Attendees-From-All-Events": "/blog/[masked]",
		"/assets/admin/application-0123456789abcdef0123456789abcdef.js": "/assets/admin/[masked]",
	}
	for in, want := range over {
		if got := MaskPath(in); got != want {
			t.Errorf("MaskPath(%q) = %q, want %q (accepted over-masking)", in, got, want)
		}
	}
	long := "/" + strings.Repeat("a/", 600)
	if got := MaskPath(long); len(got) > MaxPath || !utf8.ValidString(got) {
		t.Errorf("long path not truncated to a valid string of at most %d bytes", MaxPath)
	}
	if got := MaskPath("/\xff\xfe/x"); !utf8.ValidString(got) {
		t.Errorf("invalid UTF-8 survived: %q", got)
	}
	// The input is cut to 2048 bytes before masking: what lies past that is
	// never judged, so it cannot reappear.
	if got := MaskPath(strings.Repeat("/a", 1024) + "/tail"); strings.Contains(got, "tail") {
		t.Errorf("text past the input bound reached the output: %q", got[len(got)-20:])
	}
}

// TestMaskPathTokensProperty: no 9-character piece of a random token survives
// MaskPath, for the token shapes that carry secrets in URLs, with one
// measured exception. Standard base64 is cut into path segments by its own
// '/', and a piece that happens to be a word ("aeaucltfe", "vqk", "Wwhjj")
// is exactly what the allowlist keeps and the guards stop at, so a few
// tokens in ten thousand keep a window through such a piece. The test
// allows those (at most maxWordLeaks per 10,000 per kind, each with such a
// word piece kept) and fails any other leak. The counts are logged.
func TestMaskPathTokensProperty(t *testing.T) {
	// Over four seeds (this one, 7, 99, 123456) the word-bridge leaks ran 3
	// to 12 per 10,000 per kind; the ceiling is about twice the worst, so
	// a guard that stops working fails here while the seed stays fixed.
	const n, maxWordLeaks = 10000, 20
	rng := rand.New(rand.NewPCG(20261025, 1))
	raw := func(k int) []byte {
		b := make([]byte, k)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}
	uuid := func() string {
		h := hex.EncodeToString(raw(16))
		return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
	}
	kinds := []struct {
		name  string
		split bool // the alphabet has '/', so the token arrives as segments
		tok   func() string
	}{
		{"base64-16", true, func() string { return base64.StdEncoding.EncodeToString(raw(16)) }},
		{"base64-18", true, func() string { return base64.StdEncoding.EncodeToString(raw(18)) }},
		{"base64-24", true, func() string { return base64.StdEncoding.EncodeToString(raw(24)) }},
		{"base64-32", true, func() string { return base64.StdEncoding.EncodeToString(raw(32)) }},
		{"base64url-32", false, func() string { return base64.RawURLEncoding.EncodeToString(raw(32)) }},
		{"hex-16", false, func() string { return hex.EncodeToString(raw(16)) }},
		{"uuid", false, uuid},
		{"grouped-hex", false, func() string {
			h := hex.EncodeToString(raw(12))
			return h[:4] + "-" + h[4:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
		}},
		{"grouped-digits", false, func() string {
			var b strings.Builder
			for g := 0; g < 4; g++ {
				if g > 0 {
					b.WriteByte('-')
				}
				for d := 0; d < 8; d++ {
					b.WriteByte(byte('0' + rng.IntN(10)))
				}
			}
			return b.String()
		}},
	}
	// throughWord reports whether a token kept a piece of itself that is a
	// word to the guards (lower-case letters, or Title Case like Account)
	// whole in out: the bridge they stop at, which lets a window survive.
	throughWord := func(tok, out string) bool {
		for _, piece := range strings.Split(tok, "/") {
			word := piece
			if len(word) >= 3 && word[0] >= 'A' && word[0] <= 'Z' {
				word = word[1:]
			}
			if word != "" && strings.Trim(word, "abcdefghijklmnopqrstuvwxyz") == "" &&
				(strings.Contains(out, "/"+piece+"/") || strings.HasSuffix(out, "/"+piece)) {
				return true
			}
		}
		return false
	}
	for _, k := range kinds {
		leaks, slashed := 0, 0
		var example string
		for i := 0; i < n; i++ {
			tok := k.tok()
			if strings.Contains(tok, "/") {
				slashed++
			}
			out := MaskPath("/reset/" + tok)
			for j := 0; j+9 <= len(tok); j++ {
				w := tok[j : j+9]
				if !strings.Contains(out, w) {
					continue
				}
				leaks++
				if example == "" {
					example = tok + " -> " + out
				}
				if !k.split || !throughWord(tok, out) {
					t.Errorf("%s: %q kept the window %q, not through a lower-case word: %s", k.name, tok, w, out)
				}
				break
			}
		}
		t.Logf("%s: %d of %d tokens kept a 9-character window (%d contained '/'); first: %s", k.name, leaks, n, slashed, example)
		if leaks > maxWordLeaks {
			t.Errorf("%s: %d of %d tokens kept a 9-character window, want at most %d", k.name, leaks, n, maxWordLeaks)
		}
	}
}

// TestMaskBoundedAllocation: an unbounded request path, query or fragment
// costs a bounded amount of memory, because the input is cut before it is
// walked.
func TestMaskBoundedAllocation(t *testing.T) {
	huge := strings.Repeat("/", 1<<20)
	hugeQuery := strings.Repeat("a=1&", 1<<18)
	hugeFrag := strings.Repeat("ab/", 1<<18)
	for what, f := range map[string]func(){
		"MaskPath":   func() { MaskPath(huge) },
		"QueryNames": func() { QueryNames(hugeQuery) },
		"Fragment":   func() { Fragment(SourceQuery, "q", hugeFrag) },
	} {
		r := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				f()
			}
		})
		if got := r.AllocedBytesPerOp(); got >= 64<<10 {
			t.Errorf("%s of a 1 MiB input allocated %d bytes per call, want under 64 KiB", what, got)
		} else {
			t.Logf("%s of a 1 MiB input: %d bytes, %d allocations per call", what, got, r.AllocsPerOp())
		}
	}
}

func TestQueryNames(t *testing.T) {
	if got := QueryNames("q=reports'+UNION+ALL&page=2&q=x&token=abc"); got != "q,page,token" {
		t.Errorf("got %q", got)
	}
	if got := QueryNames(""); got != "" {
		t.Errorf("got %q", got)
	}
	// A name is kept on the same shapes as a path segment, else masked.
	for in, want := range map[string]string{
		"utm_source=x&page=2":                         "utm_source,page",
		"reset_token_3f9a0c1d2e4b5a69788776655=1&q=2": "[masked],q",
		"Filter%5BName%5D=a&FilterName=b&x=1":         "[masked],x",
		"9f3a-c1d2-e4b5-a697-8877-6655=1&q=2":         "[masked],q",
	} {
		if got := QueryNames(in); got != want {
			t.Errorf("QueryNames(%q) = %q, want %q", in, got, want)
		}
	}
	// A bare component has no name to keep: it may be the value itself.
	for in, want := range map[string]string{"hunter2": "", "a=1&hunter2&b=": "a,b", "hunter2;x=1": "x"} {
		if got := QueryNames(in); got != want {
			t.Errorf("QueryNames(%q) = %q, want %q", in, got, want)
		}
	}
	many := strings.Repeat("abcdefgh=1&", 2000)
	if got := QueryNames(many); len(got) > MaxQueryNames {
		t.Errorf("not capped: %d bytes", len(got))
	}
}

func TestFragment(t *testing.T) {
	if _, ok := Fragment(SourceCookie, "sid", "x"); ok {
		t.Error("cookie fragment kept")
	}
	if _, ok := Fragment(SourceHeader, "Authorization", "Bearer x"); ok {
		t.Error("authorization kept")
	}
	if _, ok := Fragment(SourceHeader, "X-Api-Key", "x"); ok {
		t.Error("header off the safe list kept")
	}
	if _, ok := Fragment(SourceQuery, "reset_token", "x"); ok {
		t.Error("secret-named parameter kept")
	}
	got, ok := Fragment(SourceQuery, "q", "reports' UNION ALL SELECT "+strings.Repeat("N", 100))
	if !ok || len(got) > MaxFragment || !strings.HasPrefix(got, "reports' UNION ALL SELECT") {
		t.Errorf("query fragment = %q, %v", got, ok)
	}
	if got, ok := Fragment(SourceHeader, "User-Agent", "sqlmap/1.7"); !ok || got != "sqlmap/1.7" {
		t.Errorf("user-agent fragment = %q, %v", got, ok)
	}
}

func TestFragmentReferer(t *testing.T) {
	cases := map[string]string{
		"https://shop.example.com/login?password=hunter2":         "https://shop.example.com/login?password",
		"https://app.example.com/cb?code=4%2F0AfJohXn&state=xyz":  "https://app.example.com/cb?code,state",
		"https://shop.example.com/items/42":                       "https://shop.example.com/items/42",
		"https://shop.example.com/items#access_token=abc":         "https://shop.example.com/items",
		"https://user:hunter2@shop.example.com/items?a=1":         "https://shop.example.com/items?a",
		"https://shop.example.com/reset/3f9a0c1d2e4b5a6978877665": "https://shop.example.com/reset/[masked]",
		"https://shop.example.com/r?hunter2":                      "https://shop.example.com/r",
		"https://shop.example.com/r?a=1&hunter2":                  "https://shop.example.com/r?a",
	}
	for in, want := range cases {
		got, ok := Fragment(SourceHeader, "Referer", in)
		if !ok || got != want {
			t.Errorf("Referer %q = %q, %v; want %q", in, got, ok, want)
		}
		if strings.Contains(got, "hunter2") || strings.Contains(got, "AfJohXn") {
			t.Errorf("Referer %q leaked a value: %q", in, got)
		}
	}
	if got, ok := Fragment(SourceHeader, "referer", "http://%zz/\x7f"); ok {
		t.Errorf("unparseable referer kept: %q", got)
	}
}

func TestIsSecretNameBroad(t *testing.T) {
	for _, name := range []string{"pass", "pw", "pin", "jwt", "bearer", "ticket", "cvv", "cvc", "card", "PASSWORD", "reset_token"} {
		if !IsSecretName(name) {
			t.Errorf("%q not treated as secret", name)
		}
		if _, ok := Fragment(SourceBody, name, "x"); ok {
			t.Errorf("body field %q kept", name)
		}
	}
	for _, name := range []string{"q", "page", "name"} {
		if IsSecretName(name) {
			t.Errorf("%q treated as secret", name)
		}
	}
}

func TestFragmentEmptyName(t *testing.T) {
	if got, ok := Fragment(SourceBody, "", "name=bob&password=hunter2"); ok {
		t.Errorf("unnamed body fragment kept: %q", got)
	}
	if got, ok := Fragment(SourceQuery, "", "token=x"); ok {
		t.Errorf("unnamed query fragment kept: %q", got)
	}
	if got, ok := Fragment(SourceQuery, "  ", "token=x"); ok {
		t.Errorf("blank-named query fragment kept: %q", got)
	}
}

// TestControlsEscaped: request text a record keeps never carries a C0
// control, DEL or a C1 control, which a terminal would act on when the record
// is printed. Each becomes \xNN.
func TestControlsEscaped(t *testing.T) {
	bad := func(s string) bool {
		for _, r := range s {
			if r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f {
				return true
			}
		}
		return false
	}
	if got, want := MaskPath("/x\x1b[2J/p/\n/q/f\r/r/\x7f\u009b"), `/x\x1b[2J/p/\x0a/q/f\x0d/r/\x7f\x9b`; got != want {
		t.Errorf("MaskPath = %q, want %q", got, want)
	}
	// A long segment with controls in it is not word-shaped: masked whole.
	if got := MaskPath("/x\x1b[2J\nforged-log-line"); got != "/[masked]" {
		t.Errorf("MaskPath = %q, want /[masked]", got)
	}
	if got, want := QueryNames("a%0Ab=1&c%1b=2"), `a\x0ab,c\x1b`; got != want {
		t.Errorf("QueryNames = %q, want %q", got, want)
	}
	for _, in := range []struct {
		src       Source
		name, val string
	}{
		{SourceQuery, "q", "x\ny\x1bz"},
		{SourceHeader, "User-Agent", "ua\r\n\x9b"},
		{SourceHeader, "Referer", "https://h.example/p%0a%1b?x%0d=1"},
		{SourcePath, "", "/p\x07"},
	} {
		got, ok := Fragment(in.src, in.name, in.val)
		if !ok || bad(got) || !strings.Contains(got, `\x`) {
			t.Errorf("Fragment(%s, %q, %q) = %q, %v", in.src, in.name, in.val, got, ok)
		}
	}
	// Escaping happens before the cap, so a path of controls is still capped.
	if got := MaskPath(strings.Repeat("\x1b", 1000)); len(got) > MaxPath || bad(got) {
		t.Errorf("escaped path %d bytes, controls=%v", len(got), bad(got))
	}
}
