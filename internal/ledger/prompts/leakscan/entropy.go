package leakscan

import (
	"math"
	"strings"
	"unicode"
)

// This file is independence (c): a DIFFERENT algorithm for the shared idea.
//
// The redactor decides "is this a secret?" by taking a maximal run of a charset
// and asking whether it is at least 36 (or 44) characters and contains at least
// one upper, one lower and one digit — membership of character classes over a
// whole run. This file asks a different question: over a sliding 24-character
// window, is the Shannon entropy of the characters at least 3.4 bits each?
//
// Two questions, two implementations, two sets of bugs. A run that repeats a
// handful of symbols passes the redactor's class test and fails this one; a
// 30-character random token fails the redactor's length floor and passes this
// one. The second case is the one that matters, because it is the one that
// reaches a published corpus.
const (
	// EntropyWindow is the sliding window, in characters. The redactor's floor
	// is 36; this is deliberately two thirds of it.
	EntropyWindow = 24

	// EntropyBits is the Shannon floor, in bits per character. Random base64
	// scores near 4.5 over 24 samples; ordinary identifiers, lowercase hex and
	// UUID fragments score below it or fail the class test outright.
	EntropyBits = 3.4

	// Base64MinRun is the length at which an unbroken base64-charset run is a
	// hit on its own. The redactor's equivalents are 44 (its base64 entropy
	// rule) and 1024 (its binary-payload rule).
	Base64MinRun = 20

	// MinVowelFraction is where a run stops reading as a payload and starts
	// reading as words — see looksLikeWords for the measurement behind it.
	MinVowelFraction = 0.28

	// MinCharClasses is how many of {lower, upper, digit, base64 symbol} a run
	// must mix before either length rule fires. It is what spares a 40-character
	// lowercase git SHA, a screaming-snake environment variable NAME and a long
	// CamelCase Go identifier — all of which a public prompt corpus is full of,
	// and none of which is a credential.
	MinCharClasses = 3
)

// base64Hits reports maximal runs of the base64 alphabet MINUS '/' that are at
// least Base64MinRun long and mix enough character classes.
//
// Excluding '/' is not an oversight, it is the point of blind-spot #1. Standard
// base64 emits '/' as a payload character, so a token containing one is SPLIT
// into fragments — and the redactor's two entropy rules straddle exactly that
// gap: one excludes '/' and needs 36 unbroken characters, the other includes
// '/' and needs 44. A 43-character token with a '/' in the middle clears
// neither. Scanning the fragments at 20 catches it. Including '/' here would
// also flag every filesystem path longer than twenty characters, which is the
// fastest way to get a fail-closed verifier switched off.
func base64Hits(s string) []finding {
	var out []finding
	for _, run := range maximalRuns(s, isBase64Char) {
		if len(run) < Base64MinRun {
			continue
		}
		if charClasses(run) < MinCharClasses {
			continue
		}
		if looksLikeWords(run) {
			continue
		}
		out = append(out, finding{"base64-run", run})
	}
	return out
}

// entropyHits reports runs of token characters that contain at least one
// EntropyWindow-wide window scoring EntropyBits or more.
//
// The run charset adds '_' (urlsafe tokens and env-shaped material carry it)
// but '_' counts towards no character class, so SOME_LONG_CONSTANT_NAME stays
// clean. '-' is excluded from the run charset entirely, which is what keeps a
// UUID from ever presenting a 24-character window: its longest segment is 12.
func entropyHits(s string) []finding {
	var out []finding
	for _, run := range maximalRuns(s, isTokenChar) {
		if len(run) < EntropyWindow {
			continue
		}
		// Hoisted out of the window loop: a window is a SUBSET of its run, so a
		// run that does not mix MinCharClasses classes has no window that does.
		// Without this, a 2 MiB shard of lowercase content hashes — two classes,
		// nothing it could ever match — costs 1.3 seconds of sliding windows to
		// decide, twice, because the corpus is scanned again at publish.
		if charClasses(run) < MinCharClasses {
			continue
		}
		b := []byte(run)
		for i := 0; i+EntropyWindow <= len(b); i++ {
			w := b[i : i+EntropyWindow]
			if shannon(w) < EntropyBits {
				continue
			}
			if charClasses(string(w)) < MinCharClasses {
				continue
			}
			if looksLikeWords(string(w)) {
				continue
			}
			// One finding per run: an operator needs to know the run is there,
			// not which of its four hundred windows scored highest.
			out = append(out, finding{"entropy", string(w)})
			break
		}
	}
	return out
}

// shannon is the empirical Shannon entropy of a window, in bits per character.
// Over a short window this is a measure of variety rather than of true
// randomness, which is exactly the property wanted: a credential is varied and
// a word is not.
func shannon(w []byte) float64 {
	if len(w) == 0 {
		return 0
	}
	var counts [256]int
	for _, c := range w {
		counts[c]++
	}
	n := float64(len(w))
	var h float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h
}

// charClasses counts how many of lower, upper, digit and base64 symbol appear.
//
// Two characters are deliberately in the run charsets but count towards no
// class, both for the same measured reason: '_' would make every
// Mixed_Case_Identifier_Like_This a refusal, and '=' would make every
// `ProtectSystem=strict`-shaped assignment one — real base64 uses '=' only as
// trailing padding, so it carries no evidence of a payload while joining two
// ordinary words into a single long run. Scanning this repo's own design docs
// as if they were prompts is where both showed up.
func charClasses(s string) int {
	var lower, upper, digit, sym bool
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= '0' && c <= '9':
			digit = true
		case c == '+' || c == '/':
			sym = true
		}
	}
	n := 0
	for _, b := range []bool{lower, upper, digit, sym} {
		if b {
			n++
		}
	}
	return n
}

// looksLikeWords is the last tiebreak before either length rule fires, and the
// only heuristic in this package that is not a hard property. It exists because
// the material this scanner runs over is a software team's prompts, and the
// class it kept refusing was Go identifiers with a status code in them:
// TestUnmatchedGETsAre404NotTheHomepage, TestStoreDirIs0700AndFilesAre0600,
// TestAPILedgerEntriesChainIntegrityFailureIs500AndNamesTheProblem. Each clears
// the length floor, mixes three character classes and scores high Shannon,
// because a short window of ANY varied text does.
//
// English words are about a third vowels; base64 of random bytes is about a
// sixth, and in practice far less. Measured over this repo's docs and plans:
// at this threshold every one of the 31 observed identifier false positives is
// spared, and 6.9% of random 24-character base64 windows are spared with it.
//
// That 6.9% is the price, and it is affordable only because this is the LAST
// test: a payload it spares must also have escaped the literal set, every
// api-key prefix, the PEM, JWT, env-secret, url-token, kv-secret and
// auth-header rules, and the redactor's own chain before it. It is a tiebreak
// on an already-weak signal, not a gate in front of a strong one.
func looksLikeWords(s string) bool {
	if len(s) == 0 {
		return false
	}
	v := 0
	for _, c := range []byte(s) {
		switch c {
		case 'a', 'e', 'i', 'o', 'u', 'A', 'E', 'I', 'O', 'U':
			v++
		}
	}
	return float64(v)/float64(len(s)) >= MinVowelFraction
}

func isBase64Char(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '='
}

func isTokenChar(c byte) bool {
	return isBase64Char(c) || c == '_'
}

// maximalRuns splits s into the longest stretches of bytes satisfying keep.
// Multi-byte UTF-8 never satisfies keep, so non-ASCII text breaks runs, which
// is correct: a credential is ASCII.
func maximalRuns(s string, keep func(byte) bool) []string {
	var out []string
	start := -1
	for i := 0; i < len(s); i++ {
		if keep(s[i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			out = append(out, s[start:i])
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

// stripInvisible removes Unicode format characters — zero-width spaces, joiners,
// the byte-order mark, soft hyphens, the bidi controls. They render as nothing
// and break every byte-matching rule in both implementations, so a scan that
// only sees the bytes as pasted is a scan with a documented hole in it.
func stripInvisible(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
