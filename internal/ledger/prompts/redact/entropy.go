package redact

// §6.2 #11 — high-entropy, the backstop. HAND-WRITTEN, because Eleven's two
// rules are built entirely out of lookaheads (`(?=.*[a-z])(?=.*[A-Z])(?=.*\d)`
// applied to a length-floored run) and RE2 has none. Expressed directly, the
// rule is: take every MAXIMAL run of the charset, and redact it if it is long
// enough and mixes character classes.
//
// Both rules are documented OVER-redactors. Ciphertext samples, wrapped keys,
// content-addressed blob names and message ids look exactly like tokens, and
// losing one from a public copy costs nothing while missing a real credential
// costs forever. What the class test buys is the two false positives that
// would have hurt: a pure-hex git SHA and a UUID never mix case, so both
// survive intact — commit hashes are most of what makes an ops narrative
// legible, and §6.2 keeps ops narrative on purpose.
//
// This runs LAST so a secret with a label — an api-key, an auth header, an
// env assignment — is named by its contextual rule rather than swallowed
// anonymously here.
type entropy struct{}

const (
	// entropyMinToken is the floor for the token charset. 36 is Eleven's,
	// and it is exactly the length of a UUID — which the class test spares
	// anyway, twice over.
	entropyMinToken = 36
	// entropyMinBase64 is the floor for the strict-base64 charset. Higher,
	// because that charset is a subset of English text's alphabet and a long
	// run of it inside prose is likelier to be prose.
	entropyMinBase64 = 44
)

func (entropy) Find(s string) []Span {
	spans := runsOf(s, inTokenSet, entropyMinToken)
	spans = append(spans, runsOf(s, inBase64Set, entropyMinBase64)...)
	return resolve(spans)
}

// inTokenSet is `[A-Za-z0-9_+-]` — url-safe base64, JWT segments, most opaque
// API tokens.
func inTokenSet(b byte) bool {
	return isAlnum(b) || b == '_' || b == '+' || b == '-'
}

// inBase64Set is `[A-Za-z0-9+/]` — standard base64. It exists separately
// because `/` is not in the token set and `_`/`-` are not in base64's, so a
// std-base64 blob split by neither charset alone would be missed.
func inBase64Set(b byte) bool { return isAlnum(b) || b == '+' || b == '/' }

func isAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// runsOf returns every maximal run of the charset that is at least min bytes
// and passes the class test. The scan is byte-wise, which is safe because
// every member of both charsets is ASCII: a multi-byte rune's bytes are all
// ≥ 0x80, so they end a run and never split one mid-rune.
func runsOf(s string, in func(byte) bool, min int) []Span {
	var out []Span
	for i := 0; i < len(s); {
		if !in(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && in(s[j]) {
			j++
		}
		if j-i >= min && mixesClasses(s[i:j]) {
			out = append(out, Span{Start: i, End: j})
		}
		i = j
	}
	return out
}

// mixesClasses is the lookahead trio, written out: at least one upper, one
// lower and one digit. Pure hex (git SHAs), all-caps constants and lowercase
// UUIDs all fail it, which is the whole point.
func mixesClasses(s string) bool {
	var upper, lower, digit bool
	for i := 0; i < len(s); i++ {
		switch b := s[i]; {
		case b >= 'A' && b <= 'Z':
			upper = true
		case b >= 'a' && b <= 'z':
			lower = true
		case b >= '0' && b <= '9':
			digit = true
		}
		if upper && lower && digit {
			return true
		}
	}
	return false
}
