// Response headers by path for static sites: a `_headers` file at the root of
// a shipped tree, in the format Netlify introduced and Cloudflare Pages
// adopted. A path line at column 0, then indented "Name: value" lines:
//
//	# Exact releases never change.
//	/1.0.0/*
//	  Cache-Control: public, max-age=31536000, immutable
//	  Access-Control-Allow-Origin: *
//
// The subset served here:
//
//   - A path line is a `_redirects` source (parsePattern) and nothing else: a
//     path, or an http(s) URL whose host must match the request's, with
//     ":name" and a final "*" as there. A header line belongs to the nearest
//     path line above it.
//   - A blank line, and a line whose first non-space character is "#", are
//     ignored. A "#" inside a value is part of the value.
//   - Only the headers in headerChecks are accepted, each with the values its
//     check allows. Any other name is refused, so a site never ships a header
//     the edge would not send, and never one the platform owns.
//   - Every matching rule applies, in file order; for a name set twice the
//     last rule wins. Values are never joined.
//
// Netlify's "! Name" detach lines and Cloudflare's ":placeholder" values are
// not supported. `carlos ship` refuses a tree whose _headers has a line it
// cannot use (PackDir); a line that still reaches the edge is skipped there.
package edge

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// headersFile is the rules file's name at the root of a static tree. The file
// is configuration, not content: the edge never serves it.
const headersFile = "_headers"

// Limits on one _headers file, as Cloudflare Pages bounds it. Unlike
// _redirects, whose rules are scanned only for paths no file answers, these
// are matched on every file served, so the count is kept small.
const (
	headersMaxBytes = 256 << 10
	headersMaxRules = 100
	headersMaxLine  = 2048
)

// headerRule is one path line of a _headers file with the headers under it.
type headerRule struct {
	line int // 1-based line number of the path line, for logs
	pathPattern
	set http.Header // canonical name to its one validated value
}

// headerRules is a parsed _headers file, immutable once built.
type headerRules struct {
	rules []headerRule
}

// headerChecks are the headers a site may set, by canonical name, each with
// the check its value must pass. Widening the list is additive.
var headerChecks = map[string]func(value string) error{
	"Cache-Control":                 checkCacheControl,
	"Access-Control-Allow-Origin":   checkWildcard,
	"Access-Control-Expose-Headers": checkNameList,
	"Cross-Origin-Resource-Policy":  checkResourcePolicy,
	"Timing-Allow-Origin":           checkWildcard,
	// The security headers a page sets for itself (discussion 1323). Each
	// value is the same for every visitor on a path, so none changes what
	// the shared response cache may store.
	"Content-Security-Policy": checkContentSecurityPolicy,
	"X-Content-Type-Options":  checkNosniff,
	"Referrer-Policy":         checkReferrerPolicy,
	"X-Dns-Prefetch-Control":  checkOnOff,
}

// pagePolicyHeaders are the headerChecks names that are a page's own policy
// rather than a caching or cross-origin rule. A site's _redirects error page
// takes these and no others (serveFile): its HTML needs the policy as much as
// a 200's does, but an immutable 404 would pin a typo for a year.
var pagePolicyHeaders = []string{
	"Content-Security-Policy",
	"X-Content-Type-Options",
	"Referrer-Policy",
	"X-Dns-Prefetch-Control",
}

// parseHeaders parses a _headers file. It returns the rules it could use and
// an error naming every line it could not; callers decide which matters. Ship
// refuses on any error, and the edge serves the usable rules. A path line that
// cannot be used takes its header lines with it, so they never attach to the
// path line above.
func parseHeaders(data []byte) (*headerRules, error) {
	if len(data) > headersMaxBytes {
		return nil, fmt.Errorf("%s is %d bytes; the limit is %d", headersFile, len(data), headersMaxBytes)
	}
	hs := &headerRules{}
	var errs []error
	bad := func(n int, err error) { errs = append(errs, fmt.Errorf("line %d: %v", n, err)) }

	var (
		cur       *headerRule // the path line being read; nil before one, or after a bad one
		curPath   string      // cur's text, for the error naming it
		seenPath  bool        // a path line, good or bad, has been read
		pathLines int         // path lines read, good or bad, against the limit
		hadHeader bool        // cur has had at least one header line, good or bad
	)
	// finish closes the current path line: a rule only if a header survived.
	finish := func() {
		if cur == nil {
			return
		}
		switch {
		case len(cur.set) > 0:
			hs.rules = append(hs.rules, *cur)
		case !hadHeader:
			bad(cur.line, fmt.Errorf("path %q has no headers under it; indent them", curPath))
		}
		cur, hadHeader = nil, false
	}

	// A byte-order mark is what some editors save at the front; it is not
	// part of the first path.
	text := strings.TrimPrefix(string(data), "\ufeff")
	for i, line := range strings.Split(text, "\n") {
		n := i + 1
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.Trim(line, " \t")
		// The line limit holds for every line, comments and blanks included.
		long := len(line) > headersMaxLine
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			if long {
				bad(n, fmt.Errorf("longer than %d characters", headersMaxLine))
			}
			continue
		}
		indented := line[0] == ' ' || line[0] == '\t'

		if !indented {
			finish()
			seenPath = true
			pathLines++
			if long {
				bad(n, fmt.Errorf("longer than %d characters", headersMaxLine))
				continue
			}
			if strings.ContainsAny(trimmed, " \t") {
				bad(n, fmt.Errorf("path line %q: want a path and nothing else", trimmed))
				continue
			}
			if pathLines > headersMaxRules {
				// Counted whether or not the earlier lines were usable, so
				// the cap is on the file, not on the rules that survived.
				bad(n, fmt.Errorf("more than %d path lines", headersMaxRules))
				continue
			}
			pp, err := parsePattern(trimmed)
			if err != nil {
				bad(n, err)
				continue
			}
			cur, curPath = &headerRule{line: n, pathPattern: pp, set: http.Header{}}, trimmed
			continue
		}

		switch {
		case !seenPath:
			bad(n, errors.New("header line before a path line"))
			continue
		case cur == nil:
			continue // under a path line that was refused
		}
		hadHeader = true
		if long {
			bad(n, fmt.Errorf("longer than %d characters", headersMaxLine))
			continue
		}
		name, value, err := parseHeaderLine(trimmed)
		if err != nil {
			bad(n, err)
			continue
		}
		cur.set.Set(name, value)
	}
	finish()
	return hs, errors.Join(errs...)
}

// parseHeaderLine splits and checks one "Name: value" line. It returns the
// canonical name and the trimmed value.
func parseHeaderLine(line string) (name, value string, err error) {
	if strings.HasPrefix(line, "!") {
		return "", "", fmt.Errorf("%q: removing a header with ! is not supported", line)
	}
	n, v, ok := strings.Cut(line, ":")
	n = strings.Trim(n, " \t")
	if !ok || n == "" {
		return "", "", fmt.Errorf("%q: want a header line like \"Name: value\"", line)
	}
	name = http.CanonicalHeaderKey(n)
	check, ok := headerChecks[name]
	if !ok {
		return "", "", fmt.Errorf("header %q is not supported yet", name)
	}
	value = strings.Trim(v, " \t")
	if value == "" {
		return "", "", fmt.Errorf("%s: the value is empty", name)
	}
	for i := 0; i < len(value); i++ {
		if value[i] < ' ' || value[i] > '~' {
			return "", "", fmt.Errorf("%s: the value may hold only visible ASCII and spaces", name)
		}
	}
	if err := check(value); err != nil {
		return "", "", fmt.Errorf("%s: %v", name, err)
	}
	return name, value, nil
}

// lookup returns the headers the file sets on a response for host and the
// cleaned path p: every matching rule's headers in file order, so the last
// rule to name a header wins. It returns nil when nothing matches, and for a
// nil set. The result is the caller's to change.
func (hs *headerRules) lookup(host, p string) http.Header {
	if hs == nil {
		return nil
	}
	segs := pathSegs(p)
	var out http.Header
	for i := range hs.rules {
		rule := &hs.rules[i]
		if _, ok := rule.match(host, segs); !ok {
			continue
		}
		if out == nil {
			out = http.Header{}
		}
		for name := range rule.set {
			out.Set(name, rule.set.Get(name))
		}
	}
	return out
}

// isToken reports whether s is an HTTP token (RFC 9110): one or more of the
// characters a header or directive name may hold.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0) {
			return false
		}
	}
	return true
}

// splitOutsideQuotes splits v at the commas that are not inside a quoted
// string, so no-cache="X-One, X-Two" stays one directive. An unterminated
// quote leaves the rest of v in one piece, which the caller then refuses.
func splitOutsideQuotes(v string) []string {
	var parts []string
	start, quoted := 0, false
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				parts = append(parts, v[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, v[start:])
}

// checkCacheControl: a comma-separated list of directives, each a token or
// "token=value" where the value is a token or a quoted string.
func checkCacheControl(v string) error {
	for _, d := range splitOutsideQuotes(v) {
		d = strings.Trim(d, " \t")
		name, val, hasVal := strings.Cut(d, "=")
		if !isToken(name) {
			return fmt.Errorf("want a comma-separated list of directives such as \"public, max-age=60\", not %q", v)
		}
		if !hasVal {
			continue
		}
		quoted := len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' &&
			!strings.ContainsAny(val[1:len(val)-1], `"\`)
		if !isToken(val) && !quoted {
			return fmt.Errorf("directive %q: want a token or a quoted string after =", d)
		}
	}
	return nil
}

// checkWildcard: the value is "*" and nothing else. Any other origin would
// need the edge to echo the request's Origin and send Vary: Origin.
func checkWildcard(v string) error {
	if v != "*" {
		return fmt.Errorf("want * only, not %q", v)
	}
	return nil
}

// checkNameList: a comma-separated list of header names.
func checkNameList(v string) error {
	for _, n := range strings.Split(v, ",") {
		if !isToken(strings.Trim(n, " \t")) {
			return fmt.Errorf("want a comma-separated list of header names, not %q", v)
		}
	}
	return nil
}

// checkResourcePolicy: one of the three Cross-Origin-Resource-Policy values.
func checkResourcePolicy(v string) error {
	switch v {
	case "same-origin", "same-site", "cross-origin":
		return nil
	}
	return fmt.Errorf("want same-origin, same-site or cross-origin, not %q", v)
}

// checkContentSecurityPolicy: one or more policies separated by commas, each
// a list of directives separated by semicolons. A directive is a name of
// letters, digits and hyphens, then its sources. A trailing semicolon is
// allowed, as browsers allow it; a policy with no directive is not. Sources
// are not checked: the value is already visible ASCII, and a browser ignores
// a source it does not understand.
func checkContentSecurityPolicy(v string) error {
	for _, policy := range strings.Split(v, ",") {
		directives := 0
		for _, d := range strings.Split(policy, ";") {
			d = strings.Trim(d, " \t")
			if d == "" {
				continue
			}
			name, _, _ := strings.Cut(d, " ")
			if !isDirectiveName(name) {
				return fmt.Errorf("want directives separated by semicolons, such as \"default-src 'self'\"; %q is not a directive name", name)
			}
			directives++
		}
		if directives == 0 {
			return fmt.Errorf("want directives separated by semicolons, such as \"default-src 'self'\", not %q", v)
		}
	}
	return nil
}

// isDirectiveName reports whether s is a CSP directive name: letters, digits
// and hyphens (CSP3, section 2.2.1).
func isDirectiveName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-') {
			return false
		}
	}
	return true
}

// checkNosniff: the one value X-Content-Type-Options has.
func checkNosniff(v string) error {
	if !strings.EqualFold(v, "nosniff") {
		return fmt.Errorf("want nosniff only, not %q", v)
	}
	return nil
}

// referrerPolicies are the policies Referrer-Policy names.
var referrerPolicies = []string{
	"no-referrer", "no-referrer-when-downgrade", "origin", "origin-when-cross-origin",
	"same-origin", "strict-origin", "strict-origin-when-cross-origin", "unsafe-url",
}

// checkReferrerPolicy: a comma-separated list of policies, the last one a
// browser knows taking effect, so older browsers can be given a fallback.
func checkReferrerPolicy(v string) error {
	for _, p := range strings.Split(v, ",") {
		p = strings.Trim(p, " \t")
		known := false
		for _, rp := range referrerPolicies {
			if strings.EqualFold(p, rp) {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("want a referrer policy such as no-referrer or strict-origin-when-cross-origin, not %q", p)
		}
	}
	return nil
}

// checkOnOff: on or off, as X-DNS-Prefetch-Control takes.
func checkOnOff(v string) error {
	if !strings.EqualFold(v, "on") && !strings.EqualFold(v, "off") {
		return fmt.Errorf("want on or off, not %q", v)
	}
	return nil
}
