package signin

import (
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/gate"
)

// MaxNext bounds next (spec §3.3 step 3, "at most 2 KB") as it is
// encoded in JSON, where "&", "<" and ">" take six bytes each, so every
// next Next returns fits the attempt token, its cookie and the sealed box.
const MaxNext = 2048

// maxNextInput is the longest input Next reads at all.
const maxNextInput = 64 << 10

// LegPrefix is the sign-in legs' reserved path (spec §9).
const LegPrefix = "/.carlos/signin"

// Next is the sign-in flow's one rule for next (spec §3.3 step 3, §3.6):
// gate.SafeNext (control bytes, "//", "/\" and the login path refused);
// then anything not valid UTF-8, or whose path is under /.carlos/,
// becomes "/". "Under" is judged generously: on the path as given,
// percent-decoded, with backslashes as slashes and dot segments resolved,
// in any letter case, because a browser or the edge may read it any of
// those ways. Last, a next whose JSON-encoded form is over MaxNext loses
// its query and fragment, and if the path alone is still over, becomes
// "/". Next is idempotent.
func Next(s string) string {
	if len(s) > maxNextInput || !utf8.ValidString(s) {
		return "/"
	}
	s = gate.SafeNext(s)
	p := s
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if under, bad := underPath(p, "/.carlos"); under || bad {
		return "/"
	}
	switch {
	case jsonLen(s) <= MaxNext:
		return s
	case jsonLen(p) <= MaxNext:
		return p
	default:
		return "/"
	}
}

// IsLegPath reports whether p, a request path, is under /.carlos/signin/
// (or is /.carlos/signin itself), judged as generously as Next judges
// /.carlos/. Every such path is answered by the edge, never by tenant code.
func IsLegPath(p string) bool {
	under, _ := underPath(p, LegPrefix)
	return under
}

// underPath reports whether p, read any of the ways above, is prefix or
// below it; bad reports a percent-escape that does not decode.
func underPath(p, prefix string) (under, bad bool) {
	forms := []string{p}
	if strings.Contains(p, "%") {
		d, err := url.PathUnescape(p)
		if err != nil {
			bad = true
		} else {
			forms = append(forms, d)
		}
	}
	for _, f := range forms {
		for _, g := range []string{f, strings.ReplaceAll(f, `\`, "/")} {
			for _, h := range []string{g, path.Clean("/" + g)} {
				h = strings.ToLower(h)
				if h == prefix || strings.HasPrefix(h, prefix+"/") {
					return true, bad
				}
			}
		}
	}
	return false, bad
}
