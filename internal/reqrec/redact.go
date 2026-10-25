// Package reqrec holds the pure rules for edge request records: what may be
// stored about a request, and how a client and a user agent are summarised.
// A record never carries a password, a token, a cookie value or a full client
// address, so everything here either masks, drops or coarsens its input.
// It imports only the standard library so the edge, host and console can all
// share it.
package reqrec

import (
	"math/bits"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	// MaskToken replaces anything that looks like a secret or an opaque id.
	MaskToken = "[masked]"
	// MaxPath is the most bytes of a request path a record keeps.
	MaxPath = 512
	// MaxQueryNames is the most bytes of the comma-joined parameter names a
	// record keeps.
	MaxQueryNames = 256
	// MaxFragment is the most bytes of one evidence fragment a record keeps.
	MaxFragment = 64
	// MaxMaskInput is the most bytes of a path, query string or fragment
	// value that masking reads. Request text can be any length; cutting it
	// first bounds the work and memory of every record, and whatever lies
	// past the cut is never stored.
	MaxMaskInput = 2048
)

// minRun is the shortest run that can be a token or an id. Hyphenated slugs
// are split at the hyphens into short words, so they never reach it.
const minRun = 24

func isRunByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '='
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func isCompoundByte(c byte) bool { return isRunByte(c) || c == '-' || c == '_' }

// isBase64Byte is the standard base64 alphabet, which has '/' in it.
func isBase64Byte(c byte) bool { return isRunByte(c) || c == '/' }

// The character classes a run can mix, as bits.
const (
	classUpper = 1 << iota
	classLower
	classDigit
	classAll = classUpper | classLower | classDigit
)

func classesOf(s string) int {
	var c int
	for i := 0; i < len(s); i++ {
		switch b := s[i]; {
		case b >= 'A' && b <= 'Z':
			c |= classUpper
		case b >= 'a' && b <= 'z':
			c |= classLower
		case b >= '0' && b <= '9':
			c |= classDigit
		}
	}
	return c
}

// maskableCompound reports whether a maximal run of [A-Za-z0-9+=_-] is a
// token that happens to contain - or _: a UUID, or a base64url string. With
// the - and _ removed it must have at least minRun characters and be either
// all hex with a digit, or mixed case with a digit. Requiring mixed case is
// what lets a plain lower-case slug such as "export-attendees-2023" through.
func maskableCompound(run string) bool {
	var n int
	var upper, lower, digit, hex bool
	hex = true
	for i := 0; i < len(run); i++ {
		c := run[i]
		if c == '-' || c == '_' {
			continue
		}
		n++
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		}
		if !isHexByte(c) {
			hex = false
		}
	}
	return n >= minRun && digit && (hex || upper && lower)
}

// maskMatching replaces each maximal run of bytes accepted by in that the test
// accepts with MaskToken.
func maskMatching(s string, in func(byte) bool, test func(string) bool) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		if !in(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && in(s[j]) {
			j++
		}
		if test(s[i:j]) {
			b.WriteString(s[last:i])
			b.WriteString(MaskToken)
			last = j
		}
		i = j
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// maskSplitTokens masks standard base64 tokens that a '/' has cut into short
// path segments. Within each run of [A-Za-z0-9+=/] it finds the stretches of
// consecutive segments that each mix at least two of upper case, lower case
// and digits, and masks a stretch as one span when, joined, it holds all
// three and at least minRun characters. A segment of one class ("reset",
// "2023") or an empty one ("//") ends a stretch, so the path words around a
// token are kept; Title Case words hold no digit, so a path of them is kept.
func maskSplitTokens(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		if !isBase64Byte(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && isBase64Byte(s[j]) {
			j++
		}
		// The run's segments as [start, end) offsets into s.
		var segs [][2]int
		for p := i; p <= j; {
			q := p
			for q < j && s[q] != '/' {
				q++
			}
			segs = append(segs, [2]int{p, q})
			p = q + 1
		}
		mixed := func(k int) (int, bool) {
			c := classesOf(s[segs[k][0]:segs[k][1]])
			return c, bits.OnesCount(uint(c)) >= 2
		}
		for a := 0; a < len(segs); {
			if _, ok := mixed(a); !ok {
				a++
				continue
			}
			z, cls, n := a, 0, 0
			for z < len(segs) {
				c, ok := mixed(z)
				if !ok {
					break
				}
				cls |= c
				n += segs[z][1] - segs[z][0]
				z++
			}
			if cls == classAll && n >= minRun {
				b.WriteString(s[last:segs[a][0]])
				b.WriteString(MaskToken)
				last = segs[z-1][1]
			}
			a = z
		}
		i = j
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// maskRuns masks secret-looking tokens in s. The rule leans to masking: a
// masked word costs a little evidence, a kept token is a secret in a log.
// Three passes, in order:
//
//  1. Each compound of [A-Za-z0-9+=_-] is judged whole (maskableCompound),
//     which catches UUIDs and base64url strings that a - or _ would
//     otherwise split into short pieces.
//  2. Standard base64 split into path segments at '/' is judged joined
//     (maskSplitTokens).
//  3. Every run of [A-Za-z0-9+=] of minRun or more characters is masked,
//     whatever it holds: mixed case with no digit, digits only, hex beside
//     a non-hex letter. Words that long are rare in a path; ids, hashes and
//     tokens are common. This also masks a long token inside a hyphenated
//     name (application-<hash>.js) and leaves the name.
func maskRuns(s string) string {
	s = maskMatching(s, isCompoundByte, maskableCompound)
	s = maskSplitTokens(s)
	return maskMatching(s, isRunByte, func(run string) bool { return len(run) >= minRun })
}

// isControl reports whether r is a C0 control, DEL or a C1 control: the
// characters a terminal acts on rather than prints.
func isControl(r rune) bool { return r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f }

// escapeControls writes every control character in s as \xNN (its code
// point in hex), so request text in a record cannot forge a log line or
// drive the terminal of whoever prints it. JSON alone does not do this:
// it escapes controls on the way into a chunk and decoding restores them.
func escapeControls(s string) string {
	if strings.IndexFunc(s, isControl) < 0 {
		return s
	}
	const hexDigits = "0123456789abcdef"
	var b strings.Builder
	for _, r := range s {
		if isControl(r) {
			b.WriteString(`\x`)
			b.WriteByte(hexDigits[r>>4])
			b.WriteByte(hexDigits[r&0xf])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// truncate cuts s to at most n bytes without splitting a rune. s must already
// be valid UTF-8.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clean makes s valid UTF-8, masks secret-looking runs, escapes controls and
// caps the length. Fragments use it. The input is cut to MaxMaskInput first,
// and the cap comes last so escaping cannot push s past it.
func clean(s string, max int) string {
	s = strings.ToValidUTF8(truncate(s, MaxMaskInput), "�")
	return truncate(escapeControls(maskRuns(s)), max)
}

// Stored paths and query names do not try to detect tokens: every segment
// whose shape is not plainly harmless is masked whole (spec §7, "what can't
// be classified is masked, not kept"). Detection kept a split base64 token
// about a third of the time, because no length or character-class test can
// tell a short random piece from a word. The harmless shapes:
//
//   - short: at most maxShortSegment bytes, whatever it holds (after
//     control escaping). A piece that short cannot carry a usable secret on
//     its own, and probes are full of such names (.env, HNAP1, GponForm).
//   - lower-case words: only [a-z0-9._~@+-], at most maxWordSegment bytes,
//     and every word between '.', '-', '_' and '~' is letters only (at most
//     20), digits only (at most 8), or a mix of at most 6 (v2, mp4, h264).
//     That is a slug, a file name or a version. A word holding '@' or '+'
//     is none of these, so such a segment is kept only when it is short.
//     A segment whose groups are each short words but which together hold
//     24 or more hex characters with a digit (maskableCompound, as for
//     fragments) is a grouped token, not a slug, and is masked.
//
// A short piece is harmless alone, not beside the rest of its token, so
// three guards look at a short segment's neighbours. They only ever mask
// segments of at most maxShortSegment bytes; the first two only those kept
// for being short rather than word-shaped:
//
//  1. Two or more consecutive short segments that each mix letters with
//     digits or upper with lower case, with minSplitToken or more bytes
//     between them, are masked together: a token split at '/'.
//  2. A short segment that is opaque (anything but letters in one case or
//     Title Case: PHP and Util are words, e6Hzgpqw, ON2++A== and HNAP1 are
//     not) is masked when a neighbour is masked, or is short and not a
//     lower-case or Title Case word (opaque, ALL CAPS, or with digits:
//     r4v/UxSrhmBt/LNR is a token, @fs/etc a probe). A base64
//     token split at '/' leaves its short pieces beside its masked long
//     ones; without this, "[masked]/ON2++A==" kept eight characters of the
//     token and its '/'. A probe name alone (/HNAP1, /GponForm) is kept.
//  3. After a masked segment, each following segment of at most
//     maxShortSegment bytes is masked too, until one that is a plain word
//     (lower-case words of letters only, three letters or more: items,
//     x.png). A token's later pieces follow its first masked piece through
//     short bridges such as "c", "K" or "m3y6"; a path's own words after a
//     masked id are kept. Backwards from a masked segment the same runs,
//     but it also stops at any lower-case word (the u in /u/<id>) or Title
//     Case word, so /Account/[masked] keeps Account, while /oIddqq/8/[masked]
//     and /d7cG/DOPC/[masked] lose both pieces.
//
// Measured on 10,000 random tokens of each kind (TestMaskPathTokensProperty):
// the guards bring the share of standard-base64 tokens leaving a 9-character
// piece of themselves from 4-5% (the shapes alone) to 3-12 in 10,000, every
// one of them through a piece that is itself a word (vqk, Wwhjj). Hex,
// UUID and base64url tokens leave none.
const (
	maxShortSegment = 8
	maxWordSegment  = 64
	maxWordLetters  = 20
	maxWordDigits   = 8
	maxWordMixed    = 6
	minSplitToken   = 16
)

// hasMaskableCompound reports whether any maximal compound of
// [A-Za-z0-9+=_-] in seg passes maskableCompound: hex or digits grouped by -
// or _ (9f3a-c1d2-e4b5-a697-8877-6655, 12345678-87654321-...), whose every
// group is a short word but which together are a token. It scans in place.
func hasMaskableCompound(seg string) bool {
	for i := 0; i < len(seg); {
		if !isCompoundByte(seg[i]) {
			i++
			continue
		}
		j := i
		for j < len(seg) && isCompoundByte(seg[j]) {
			j++
		}
		if maskableCompound(seg[i:j]) {
			return true
		}
		i = j
	}
	return false
}

// wordShaped reports whether seg is the lower-case word shape above, and is
// not a grouped token (hasMaskableCompound).
func wordShaped(seg string) bool {
	if len(seg) > maxWordSegment || hasMaskableCompound(seg) {
		return false
	}
	letters, digits, other := 0, 0, false
	word := func() bool {
		n := letters + digits
		ok := n == 0 || !other && (digits == 0 && letters <= maxWordLetters ||
			letters == 0 && digits <= maxWordDigits || n <= maxWordMixed)
		letters, digits, other = 0, 0, false
		return ok
	}
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; {
		case c >= 'a' && c <= 'z':
			letters++
		case c >= '0' && c <= '9':
			digits++
		case c == '.' || c == '-' || c == '_' || c == '~':
			if !word() {
				return false
			}
		case c == '@' || c == '+':
			other = true
		default:
			return false
		}
	}
	return word()
}

// mixedShort reports whether seg mixes letters with digits or upper case
// with lower case: guard 1's test.
func mixedShort(seg string) bool {
	c := classesOf(seg)
	return c&classDigit != 0 && c&(classUpper|classLower) != 0 || c&classUpper != 0 && c&classLower != 0
}

// opaqueShort reports whether a non-empty seg is anything but ASCII letters
// in one case or in Title Case: guard 2's test.
func opaqueShort(seg string) bool {
	if seg == "" {
		return false
	}
	upperAfterFirst, lower := false, false
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			if i > 0 {
				upperAfterFirst = true
			}
		default:
			return true
		}
	}
	// One case throughout, or one capital then lower case.
	return upperAfterFirst && lower
}

// keepSegment reports whether one path segment or query name has a harmless
// shape on its own. "", "." and ".." are short, so they are kept.
func keepSegment(seg string) bool { return len(seg) <= maxShortSegment || wordShaped(seg) }

// Per-segment marks for MaskPath's walk.
const (
	segMask   = 1 << iota // masked
	segMixed              // kept for being short, and guard 1's mix
	segOpaque             // kept for being short, and guard 2's opaque
	segPlain              // a plain word: guard 3 stops there
	segTitle              // a lower-case or Title Case word: guard 3 also stops there going back
)

// lowerWord reports whether seg is word-shaped and holds lower-case letters
// but no digits (c, mh, x.png).
func lowerWord(seg string) bool {
	return wordShaped(seg) && strings.ContainsAny(seg, "abcdefghijklmnopqrstuvwxyz") && !strings.ContainsAny(seg, "0123456789")
}

// titleWord reports whether seg is one capital and two or more lower-case
// letters (Account, Util).
func titleWord(seg string) bool {
	if len(seg) < 3 || seg[0] < 'A' || seg[0] > 'Z' {
		return false
	}
	for i := 1; i < len(seg); i++ {
		if seg[i] < 'a' || seg[i] > 'z' {
			return false
		}
	}
	return true
}

// plainWord reports whether seg is word-shaped with letters only and at
// least three of them: guard 3's stop.
func plainWord(seg string) bool {
	letters := 0
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; {
		case c >= 'a' && c <= 'z':
			letters++
		case c == '.' || c == '-' || c == '_' || c == '~':
		default:
			return false
		}
	}
	return letters >= 3 && wordShaped(seg)
}

// MaskPath returns a request path that is safe to store: valid UTF-8, with
// every segment of an unclassified shape masked whole (see wordShaped),
// controls escaped, and at most MaxPath bytes. Only the first MaxMaskInput
// bytes are read. The walk marks each segment in a fixed array (the cut
// bounds how many there can be), applies the guards, then writes the
// result once; nothing is allocated per segment.
func MaskPath(p string) string {
	p = escapeControls(strings.ToValidUTF8(truncate(p, MaxMaskInput), "\ufffd"))
	if len(p) > 4*MaxMaskInput {
		// Escaping can quadruple the bytes; the marks array covers that.
		p = truncate(p, 4*MaxMaskInput)
	}
	var marks [4*MaxMaskInput + 1]uint8
	var lens [4*MaxMaskInput + 1]uint16
	n := 0
	for start, i := 0, 0; i <= len(p); i++ {
		if i < len(p) && p[i] != '/' {
			continue
		}
		seg := p[start:i]
		var m uint8
		switch {
		case wordShaped(seg):
			if plainWord(seg) {
				m = segPlain
			}
		case len(seg) <= maxShortSegment:
			if mixedShort(seg) {
				m |= segMixed
			}
			if opaqueShort(seg) {
				m |= segOpaque
			}
		default:
			m = segMask
		}
		if titleWord(seg) || lowerWord(seg) {
			m |= segTitle
		}
		marks[n], lens[n] = m, uint16(len(seg))
		n++
		start = i + 1
	}
	// Guard 1: runs of mixed short segments.
	for i := 0; i < n; {
		if marks[i]&segMixed == 0 {
			i++
			continue
		}
		j, total := i, 0
		for j < n && marks[j]&segMixed != 0 {
			total += int(lens[j])
			j++
		}
		if j-i >= 2 && total >= minSplitToken {
			for k := i; k < j; k++ {
				marks[k] |= segMask
			}
		}
		i = j
	}
	// Guard 2: an opaque short segment beside a masked one or a weak one: a
	// non-empty segment of at most maxShortSegment bytes that is not a
	// lower-case or Title Case word (opaque, ALL CAPS, or holding digits).
	// It reads the marks as guard 1 left them, so it does not cascade.
	weak := func(k int) bool {
		return lens[k] > 0 && lens[k] <= maxShortSegment && marks[k]&segTitle == 0
	}
	var opaqueMasked [4*MaxMaskInput + 1]bool
	for i := 0; i < n; i++ {
		if marks[i]&segOpaque == 0 || marks[i]&segMask != 0 {
			continue
		}
		for _, k := range [2]int{i - 1, i + 1} {
			if k >= 0 && k < n && (marks[k]&segMask != 0 || weak(k)) {
				opaqueMasked[i] = true
			}
		}
	}
	// Guard 3: forwards from a masked segment through short segments that
	// are not plain words, then backwards, where lower-case and Title Case
	// words (u, Account) also stop.
	// Empty segments are passed over and kept: base64 can hold "//".
	masked := func(i int) bool { return marks[i]&segMask != 0 || opaqueMasked[i] }
	carry := false
	for i := 0; i < n; i++ {
		if lens[i] == 0 {
			continue
		}
		if carry && lens[i] <= maxShortSegment && marks[i]&segPlain == 0 {
			marks[i] |= segMask
		}
		carry = masked(i)
	}
	carry = false
	for i := n - 1; i >= 0; i-- {
		if lens[i] == 0 {
			continue
		}
		if carry && lens[i] <= maxShortSegment && marks[i]&(segPlain|segTitle) == 0 {
			marks[i] |= segMask
		}
		carry = masked(i)
	}
	var b strings.Builder
	b.Grow(min(len(p), MaxPath) + len(MaskToken))
	for k, start, i := 0, 0, 0; i <= len(p) && b.Len() <= MaxPath; i++ {
		if i < len(p) && p[i] != '/' {
			continue
		}
		if k > 0 {
			b.WriteByte('/')
		}
		if marks[k]&segMask != 0 || opaqueMasked[k] {
			b.WriteString(MaskToken)
		} else {
			b.WriteString(p[start:i])
		}
		k++
		start = i + 1
	}
	return truncate(b.String(), MaxPath)
}

// QueryNames returns the parameter names of a raw query string, comma-joined,
// in first-seen order and without repeats. Values are never kept. A component
// with no '=' (?hunter2) is left out: it has no name, and what it carries may
// be the value itself. Each name has its controls escaped and is kept only
// when it has a path segment's harmless shape (keepSegment), else it becomes
// [masked]. Only the first MaxMaskInput bytes of the query are read. A name
// that would push the result past MaxQueryNames bytes is dropped whole.
func QueryNames(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	rest := truncate(rawQuery, MaxMaskInput)
	seen := map[string]bool{}
	var out strings.Builder
	for rest != "" && out.Len() < MaxQueryNames {
		var pair string
		if i := strings.IndexAny(rest, "&;"); i >= 0 {
			pair, rest = rest[:i], rest[i+1:]
		} else {
			pair, rest = rest, ""
		}
		name, _, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		if un, err := url.QueryUnescape(name); err == nil {
			name = un
		}
		name = escapeControls(strings.ToValidUTF8(name, "�"))
		if !keepSegment(name) {
			name = MaskToken
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		need := len(name)
		if out.Len() > 0 {
			need++
		}
		if out.Len()+need > MaxQueryNames {
			continue
		}
		if out.Len() > 0 {
			out.WriteByte(',')
		}
		out.WriteString(name)
	}
	return out.String()
}

// Source says where a fragment of evidence came from.
type Source string

const (
	SourcePath   Source = "path"
	SourceQuery  Source = "query"
	SourceHeader Source = "header"
	SourceBody   Source = "body"
	SourceCookie Source = "cookie"
)

// safeHeaders are the only request headers whose values a record may keep.
var safeHeaders = []string{"User-Agent", "Referer", "Content-Type", "Accept", "Accept-Language", "Accept-Encoding"}

// secretNames are the substrings that mark a parameter name as carrying a
// secret. The match is deliberately broad: dropping a harmless value costs a
// little evidence, keeping a secret costs much more.
var secretNames = []string{
	"password", "passwd", "pwd", "token", "secret", "key", "session",
	"auth", "sig", "signature", "credential", "otp", "code",
	"pass", "pw", "pin", "jwt", "bearer", "ticket", "cvv", "cvc", "card",
}

// IsSecretName reports whether a parameter or field name looks like it holds a
// secret, by case-insensitive substring match.
func IsSecretName(name string) bool {
	lower := strings.ToLower(name)
	for _, s := range secretNames {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

// Fragment returns the part of a request value a record may keep as evidence,
// and whether it may be kept at all. Cookies are never kept, headers only from
// the safe list, and query and body values only when the name is not secret.
// Anything kept is run-masked and capped at MaxFragment bytes.
func Fragment(src Source, name, value string) (string, bool) {
	switch src {
	case SourcePath:
	case SourceQuery, SourceBody:
		// A fragment with no name cannot be judged, and a form body or query
		// string passed whole would carry its secrets with it.
		if strings.TrimSpace(name) == "" || IsSecretName(name) {
			return "", false
		}
	case SourceHeader:
		ok := false
		for _, h := range safeHeaders {
			if strings.EqualFold(name, h) {
				ok = true
				break
			}
		}
		if !ok {
			return "", false
		}
		if strings.EqualFold(name, "Referer") {
			return referer(value)
		}
	default:
		// Cookies, and any source this code does not know about.
		return "", false
	}
	return clean(value, MaxFragment), true
}

// referer reduces a Referer value to its scheme, host and masked path, with
// the query cut down to parameter names: a referring page's query string often
// holds a password or an OAuth code. The path goes through MaskPath and the
// names through QueryNames, as a request's own would. Userinfo and fragment
// are dropped. A value that does not parse is omitted.
func referer(value string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(truncate(value, MaxMaskInput)))
	if err != nil {
		return "", false
	}
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme)
		b.WriteString(":")
	}
	if u.Host != "" {
		b.WriteString("//")
		b.WriteString(u.Host)
	}
	b.WriteString(MaskPath(u.Path))
	if names := QueryNames(u.RawQuery); names != "" {
		b.WriteString("?")
		b.WriteString(names)
	}
	return clean(b.String(), MaxFragment), true
}
