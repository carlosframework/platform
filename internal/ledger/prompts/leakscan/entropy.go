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
		// Without this, a 2 MiB corpus file of lowercase content hashes — two classes,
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
// ---------------------------------------------------------------------------
// THE ONE BLIND SPOT THIS PACKAGE SHARES WITH THE REDACTOR. Read this before
// changing MinCharClasses, and carry it into the runbook rather than rely on
// anyone finding it here.
//
// Independence is real everywhere else — different floors, different charsets,
// a different algorithm, no import edge. But BOTH packages gate their entropy
// rules on a multi-class character test, and that is a shared assumption, not
// two independent ones. Anything SINGLE-CASE and alphanumeric is therefore
// invisible to both, at ANY length:
//
//   - lowercase-hex API keys and tokens (many providers issue exactly this)
//   - base32 secrets: TOTP seeds, recovery codes, some AWS-adjacent formats
//   - all-uppercase or all-lowercase alphanumeric keys of any length
//
// The redactor spares them because its class test wants an upper, a lower and
// a digit. This package spares them because MinCharClasses is 3. A 64-character
// lowercase hex secret passes both without being seen once.
//
// It is not fixable here at an acceptable price: dropping to two classes would
// refuse every git SHA, every content hash in the manifest and every session
// UUID — which are exactly what a prompt corpus and its own index are full of,
// so the verifier would refuse every build and be switched off. The honest
// mitigations live elsewhere and none of them is this function: the literal
// set (a contributor who knows the format can name it), the api-key prefix
// rules (which are class-blind and catch the labelled formats), and the
// contributor's own eyes at review time.
//
// If a provider CARLOS uses ever issues single-case alphanumeric credentials,
// the answer is a named prefix rule in rules.go, not a lower class floor.
// ---------------------------------------------------------------------------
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

// isTokenChar is the entropy rule's run charset, and it must COVER the
// redactor's own ([A-Za-z0-9_+-]) character for character. '-' is here because
// leaving it out falsified the superset claim outright: a hyphenated urlsafe
// token split into segments shorter than the window, so the redactor caught it
// at 36 and this package caught it not at all. Adding a character to a run
// charset only ever JOINS runs, so it can only ever find more.
//
// '-' is safe to join on because it costs nothing at the class test: a UUID
// becomes one 36-character run and is still two character classes, and a
// date-stamped slug like 2026-08-04-open-ledgers-prompts is still two.
func isTokenChar(c byte) bool {
	return isBase64Char(c) || c == '_' || c == '-'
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

// stripInvisible removes Unicode FORMAT characters — category Cf, which is
// zero-width spaces and joiners, the byte-order mark, soft hyphens and the bidi
// controls. They render as nothing and break every byte-matching rule in both
// implementations, so a scan that only sees the bytes as pasted has a hole in
// it.
//
// It is category Cf and nothing more, and the difference matters. Characters
// that also render as nothing or near-nothing but are NOT Cf survive this
// untouched — U+3164 HANGUL FILLER (Lo), U+2800 BRAILLE PATTERN BLANK (So),
// the variation selectors U+FE00–U+FE0F (Mn), U+115F and U+1160. Any of them
// placed inside `sk-ant-` would still defeat the prefix rules. Closing that
// properly is NFKC plus a confusables fold, which needs golang.org/x/text and
// therefore a module dependency this plan does not take; Cf is what the
// standard library can express, and it covers the paste-a-zero-width-space
// case that has actually been seen.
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
