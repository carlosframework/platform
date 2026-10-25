package edgeguard

import (
	"net/url"
	"path"
	"strings"

	"github.com/carlosframework/platform/internal/reqrec"
)

// Check reports the first catalogue rule the request matches. urlPath is
// r.URL.Path, which has already been decoded once; rawQuery is r.URL.RawQuery.
// Hard rules are tried before probe rules and each tier in file order, so the
// answer is the same as scanning the catalogue from the top.
//
// The path is read in a few forms so that dressing a probe up does not hide
// it. Case and "\" are folded, ";params" on a segment are dropped, and when
// the path holds a "%" it is decoded once more and read again. Rules other
// than dotdot then look at the cleaned path, but dotdot looks at the segments
// before cleaning, because "/static/../.env" is the request, not "/.env".
//
// A request under /.well-known/ is exempt from every path rule except dotdot:
// that tree is where certificate issuers and security contacts look, and some
// of what they fetch has names the rules would otherwise catch.
//
// An ordinary path allocates nothing.
func Check(urlPath, rawQuery string) (Hit, bool) {
	return check(urlPath, rawQuery, 0, len(rules))
}

// CheckTier is Check limited to the rules of one tier.
func CheckTier(urlPath, rawQuery string, tier reqrec.Tier) (Hit, bool) {
	switch tier {
	case reqrec.TierHard:
		return check(urlPath, rawQuery, 0, idx.hardEnd)
	case reqrec.TierProbe:
		return check(urlPath, rawQuery, idx.hardEnd, len(rules))
	}
	return Hit{}, false
}

// best is the earliest matching rule so far. pos is the rule's place in file
// order, or the end of the range being checked while nothing has matched.
//
// A path match is kept as a place, not as text: form is the form of the path
// it was found in, as the request spelled it, and from and to are where the
// match lies in that form's cleaned, folded text. check spells the fragment
// out of form only once the search is over (spell), so the evidence is the
// request's own text and never the case-folded copy the rules compare, and a
// path that matches nothing pays for none of it. text is the fragment of a
// match that is not a span of the path: ".." or a query value.
type best struct {
	lo, pos  int
	span     bool
	form     string
	from, to int
	text     string
	query    string
	fromQ    bool
}

// offer records a match on the span [from, to) of form's cleaned text when it
// is in range and earlier than the best so far, and reports whether it did.
func (b *best) offer(pos int, form string, from, to int) bool {
	if pos < b.lo || pos >= b.pos {
		return false
	}
	*b = best{lo: b.lo, pos: pos, span: true, form: form, from: from, to: to}
	return true
}

// offerText is offer for a match whose fragment is text rather than a span.
func (b *best) offerText(pos int, text string) bool {
	if pos < b.lo || pos >= b.pos {
		return false
	}
	*b = best{lo: b.lo, pos: pos, text: text}
	return true
}

// first returns the first position at or after lo from an ascending list, or
// -1 when there is none.
func (b *best) first(positions []int) int {
	for _, p := range positions {
		if p >= b.lo {
			return p
		}
	}
	return -1
}

func check(urlPath, rawQuery string, lo, hi int) (Hit, bool) {
	b := best{lo: lo, pos: hi}
	exempt := scanPath(urlPath, &b)
	if strings.IndexByte(urlPath, '%') >= 0 {
		if dec := unescapeLenient(urlPath); dec != urlPath {
			if scanPath(dec, &b) {
				exempt = true
			}
		}
	}
	if rawQuery != "" && !exempt {
		scanQuery(rawQuery, &b)
	}
	if b.pos >= hi {
		return Hit{}, false
	}
	h := Hit{Rule: &rules[b.pos], Fragment: b.text, FromQuery: b.fromQ, QueryName: b.query}
	if b.span {
		h.Fragment = spell(b.form)[b.from:b.to]
	}
	return h, true
}

// scanPath offers every path rule that matches one form of the path. It
// reports whether the form lies under /.well-known/, which exempts the
// request from every rule but dotdot, query rules included.
func scanPath(form string, b *best) (exempt bool) {
	p := fold(form)
	if strings.IndexByte(p, ';') >= 0 {
		p = stripParams(p)
	}
	if len(idx.dotdots) > 0 && hasDotDot(p) {
		if pos := b.first(idx.dotdots); pos >= 0 {
			b.offerText(pos, "..")
		}
	}
	if p == "" || p[0] != '/' {
		p = "/" + p
	}
	c := path.Clean(p)
	rest := c[1:]
	if first, _, _ := strings.Cut(rest, "/"); first == ".well-known" {
		return true
	}

	if pos, ok := idx.exact[c]; ok {
		if pos := b.first(pos); pos >= 0 {
			b.offer(pos, form, 0, len(c))
		}
	}
	if rest != "" {
		first, _, _ := strings.Cut(rest, "/")
		for _, e := range idx.prefix[first] {
			// A rule outside the requested tier must not end the search.
			if e.pos < b.lo {
				continue
			}
			if isPrefixPath(c, e.pattern) {
				// The pattern's span only: what lies under it is the
				// request's own text, and may be a token.
				b.offer(e.pos, form, 0, len(e.pattern))
				break
			}
		}
	}
	// at is where seg starts in c. A cleaned path has no empty segment, so
	// each one starts just past the "/" that ends the one before.
	last, lastAt := "", 0
	for at := 1; rest != ""; {
		var seg string
		seg, rest, _ = strings.Cut(rest, "/")
		last, lastAt = seg, at
		if len(seg) >= idx.minSeg && len(seg) <= idx.maxSeg {
			if pos, ok := idx.segment[seg]; ok {
				if pos := b.first(pos); pos >= 0 {
					b.offer(pos, form, at, at+len(seg))
				}
			}
		}
		for _, g := range idx.globs {
			if g.pos >= b.lo && g.pos < b.pos && len(seg) >= len(g.prefix)+len(g.suffix) &&
				strings.HasPrefix(seg, g.prefix) && strings.HasSuffix(seg, g.suffix) {
				b.offer(g.pos, form, at, at+len(seg))
			}
		}
		at += len(seg) + 1
	}
	for _, e := range idx.exts {
		if e.pos >= b.lo && e.pos < b.pos && len(last) > len(e.suffix) && strings.HasSuffix(last, e.suffix) {
			b.offer(e.pos, form, lastAt, lastAt+len(last))
		}
	}
	for _, e := range idx.segseqs {
		if e.pos >= b.lo && e.pos < b.pos {
			if at := segmentsAt(c, e.segs); at >= 0 {
				b.offer(e.pos, form, at, at+len(e.segs))
			}
		}
	}
	return false
}

// spell is the cleaned path scanPath compares, made from form with its case
// left as the request sent it. Folding case changes no "/", ";" or ".", which
// are all that stripping parameters and cleaning look at, so the result lines
// up byte for byte with the folded text: a match's place in one is its place
// in the other. It runs only for a match, so its allocations are a match's.
func spell(form string) string {
	p := form
	if strings.IndexByte(p, '\\') >= 0 {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	if strings.IndexByte(p, ';') >= 0 {
		p = stripParams(p)
	}
	if p == "" || p[0] != '/' {
		p = "/" + p
	}
	return path.Clean(p)
}

// unescapeLenient decodes every valid %XX in s and leaves an invalid escape
// as it is. url.PathUnescape refuses the whole string over one bad escape,
// which would let "/%zz/%2eenv" hide the second escape from the rules. It
// returns s itself when nothing was decoded.
func unescapeLenient(s string) string {
	var sb strings.Builder
	decoded := false
	start := 0 // the start of the text not yet copied to sb
	for i := 0; i+2 < len(s); i++ {
		if s[i] != '%' {
			continue
		}
		hi, lo := unhex(s[i+1]), unhex(s[i+2])
		if hi < 0 || lo < 0 {
			continue
		}
		if !decoded {
			sb.Grow(len(s))
			decoded = true
		}
		sb.WriteString(s[start:i])
		sb.WriteByte(byte(hi<<4 | lo))
		i += 2
		start = i + 1
	}
	if !decoded {
		return s
	}
	sb.WriteString(s[start:])
	return sb.String()
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// isPrefixPath reports whether the cleaned path is the pattern or lies under
// it. "/wp-json" covers "/wp-json/wp/v2" but not "/wp-jsonx".
func isPrefixPath(c, pattern string) bool {
	return strings.HasPrefix(c, pattern) && (len(c) == len(pattern) || c[len(pattern)] == '/')
}

// segmentsAt reports where segs, a run of whole segments such as
// "proc/self", first appears in the cleaned path, or -1 when it does not.
func segmentsAt(c, segs string) int {
	for from := 0; ; {
		i := strings.Index(c[from:], segs)
		if i < 0 {
			return -1
		}
		start := from + i
		end := start + len(segs)
		if c[start-1] == '/' && (end == len(c) || c[end] == '/') {
			return start
		}
		from = start + 1
	}
}

// hasDotDot reports whether any segment of the path is "..".
func hasDotDot(p string) bool {
	for p != "" {
		var seg string
		seg, p, _ = strings.Cut(p, "/")
		if seg == ".." {
			return true
		}
	}
	return false
}

// fold lower-cases ASCII and turns "\" into "/", returning s itself when it
// needs neither. Only ASCII is folded: the patterns are ASCII, and full
// Unicode folding would let a Kelvin sign pass for a "k".
func fold(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' || c == '\\' {
			return foldFrom(s, i)
		}
	}
	return s
}

func foldFrom(s string, i int) string {
	var sb strings.Builder
	sb.Grow(len(s))
	sb.WriteString(s[:i])
	for ; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 'A' && c <= 'Z':
			sb.WriteByte(c + 'a' - 'A')
		case c == '\\':
			sb.WriteByte('/')
		default:
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

// stripParams drops ";..." from the end of every segment, the way servlet
// containers read "/..;/" and "/.env;x=1".
func stripParams(p string) string {
	var sb strings.Builder
	sb.Grow(len(p))
	for {
		seg, rest, more := strings.Cut(p, "/")
		if i := strings.IndexByte(seg, ';'); i >= 0 {
			seg = seg[:i]
		}
		sb.WriteString(seg)
		if !more {
			return sb.String()
		}
		sb.WriteByte('/')
		p = rest
	}
}

// hasParam reports whether rawQuery has a parameter called name, judged on
// the raw text. nameEq is the name followed by "=": it must be at the start
// or right after "&". ";" is not treated as a separator, because
// url.ParseQuery does not treat it as one. A name that is percent-encoded in
// the query is not found here; escapedName is the check for that.
func hasParam(rawQuery, nameEq string) bool {
	for from := 0; ; {
		i := strings.Index(rawQuery[from:], nameEq)
		if i < 0 {
			return false
		}
		i += from
		if i == 0 || rawQuery[i-1] == '&' {
			return true
		}
		from = i + 1
	}
}

// escapedName reports whether any parameter name in rawQuery holds a "%".
// url.ParseQuery decodes names as well as values, so "%73=..." is the
// parameter "s", which hasParam cannot see on the raw text. It looks at the
// names only: an escape in a value, the ordinary case, does not count.
func escapedName(rawQuery string) bool {
	for rawQuery != "" {
		var pair string
		pair, rawQuery, _ = strings.Cut(rawQuery, "&")
		name, _, _ := strings.Cut(pair, "=")
		if strings.IndexByte(name, '%') >= 0 {
			return true
		}
	}
	return false
}

// scanQuery offers the query parameter rules. The query is only parsed when
// it has a parameter by a rule's name, or a name with an escape in it that
// might decode to one, so an ordinary request pays for a substring search
// and nothing more.
func scanQuery(rawQuery string, b *best) {
	var vals url.Values
	parsed := false
	// escaped is escapedName(rawQuery), worked out the first time a rule's
	// name is not found plainly: 0 not yet, 1 no, 2 yes.
	escaped := 0
	for _, e := range idx.qparams {
		if e.pos < b.lo || e.pos >= b.pos {
			continue
		}
		if !hasParam(rawQuery, e.nameEq) {
			if escaped == 0 {
				escaped = 1
				if strings.IndexByte(rawQuery, '%') >= 0 && escapedName(rawQuery) {
					escaped = 2
				}
			}
			if escaped == 1 {
				continue
			}
		}
		if !parsed {
			// A parse error still returns the pairs that did parse.
			vals, _ = url.ParseQuery(rawQuery)
			parsed = true
		}
		for _, v := range vals[e.name] {
			if hasPrefixFold(v, e.valuePrefix) {
				if b.offerText(e.pos, v) {
					b.fromQ, b.query = true, e.name
				}
				break
			}
		}
	}
}

// hasPrefixFold reports whether s, lower-cased, starts with the lower-case
// prefix.
func hasPrefixFold(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != prefix[i] {
			return false
		}
	}
	return true
}
