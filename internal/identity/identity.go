// Package identity is the platform's one identity contract (H4-M11).
//
// An identity is an address in canonical form: trimmed, printable ASCII
// only, ASCII letters lower-cased, and <local>@<host>. Every place that
// GRANTS authority to an address (the console's allowlists, invites and
// member admin, `console grant`, and account minting's owner) takes typed
// input through Canonical, which refuses anything that cannot be canonical
// BEFORE it is normalised or written anywhere. Every place that accepts an
// identity provider's PROOF uses IsCanonical and refuses rather than
// rewrites. Stored principals are matched exactly and never re-canonicalised:
// a legacy row is the principal it names, not its lower-case twin.
//
// Never Unicode folding or Unicode lower-casing: strings.EqualFold makes
// U+017F (long s) equal "s", and strings.ToLower maps U+212A (Kelvin sign)
// to an ASCII "k". Either turns a different identity into this one, so
// non-ASCII is refused outright and only ASCII A-Z is ever lower-cased.
//
// Keymail issues mailbox names that are already lowercase ASCII. The host
// half of its addresses is its KEYMAIL_HOST setting, so a deployment whose
// KEYMAIL_HOST is not lowercase ASCII produces addresses this contract
// refuses: that setting is a deployment prerequisite.
package identity

import "strings"

// Canonical returns raw in canonical form, or false when raw cannot be one:
// a non-ASCII or control byte, or not <local>@<host>.
func Canonical(raw string) (string, bool) {
	a := strings.TrimSpace(raw)
	b := []byte(a)
	for i, c := range b {
		switch {
		case c < 0x21 || c > 0x7e:
			return "", false
		case 'A' <= c && c <= 'Z':
			b[i] = c + ('a' - 'A')
		}
	}
	at := strings.LastIndexByte(a, '@')
	if at <= 0 || at == len(a)-1 {
		return "", false
	}
	return string(b), true
}

// IsCanonical reports whether a is ALREADY canonical: the test for an address
// an identity provider vouched for, or a stored principal, which must be
// refused or skipped rather than rewritten into somebody else.
func IsCanonical(a string) bool {
	c, ok := Canonical(a)
	return ok && c == a
}
