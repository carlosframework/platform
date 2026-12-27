package edgeguard

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// The most exceptions an app may have, and the longest one, in bytes.
const (
	maxExceptions   = 20
	maxExceptionLen = 100
)

// ParseExceptions reads a comma-separated list of addresses an app's owner
// excepts from block probes (probe-burst spec 5c), and returns it as Excepted
// compares it: each one cleaned and case-folded as the rules read a path,
// repeats dropped. An empty list is no exceptions. Each covers itself and
// everything under it, whole segments only, as a prefix rule does, so "/" is
// refused: it would except the whole app.
func ParseExceptions(list string) (string, error) {
	if strings.TrimSpace(list) == "" {
		return "", nil
	}
	var out []string
	seen := map[string]bool{}
	for one := range strings.SplitSeq(list, ",") {
		one = strings.TrimSpace(one)
		c, err := cleanException(one)
		if err != nil {
			return "", fmt.Errorf("%q: %w", one, err)
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if len(out) > maxExceptions {
		return "", fmt.Errorf("%d addresses, and the most is %d", len(out), maxExceptions)
	}
	return strings.Join(out, ","), nil
}

func cleanException(p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		return "", errors.New("want an address on the app that starts with /, such as /blog")
	}
	if len(p) > maxExceptionLen {
		return "", fmt.Errorf("longer than %d bytes", maxExceptionLen)
	}
	// Characters the rules read as something other than themselves, a list or
	// query separator, and a "*" that looks like a wildcard and is not one.
	if strings.ContainsAny(p, `%?#;\*`) || strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return "", errors.New(`want a plain address: no spaces, and none of % ? # ; \ *`)
	}
	if hasDotDot(p) {
		return "", errors.New("want an address without ..")
	}
	c := path.Clean(fold(p))
	if c == "/" {
		return "", errors.New("that is the whole app; turn block probes off instead")
	}
	return c, nil
}

// Excepted reports whether urlPath, which is r.URL.Path, lies under an
// address on list (ParseExceptions' answer). A path holding a "%" is read
// again once decoded, as Check reads it, and must lie under one both ways, so
// "/wordpress/%2e%2e/wp-login.php" is not under "/wordpress".
func Excepted(urlPath, list string) bool {
	if list == "" || !under(urlPath, list) {
		return false
	}
	if strings.IndexByte(urlPath, '%') >= 0 {
		return under(unescapeLenient(urlPath), list)
	}
	return true
}

func under(form, list string) bool {
	c := fold(spell(form))
	for p := range strings.SplitSeq(list, ",") {
		if isPrefixPath(c, p) {
			return true
		}
	}
	return false
}
