package leakscan

import (
	"strings"
	"testing"
)

// TestLeakscanCatchesKnownRedactorBlindSpots is the proof that this package is
// not the redactor's rules under another name, and IT MUST NEVER BE DELETED.
//
// Eleven's verifier reused its redactor's RULES table, and Eleven's own source
// comments record the consequence: a personal string leaked three times,
// because the rule that was supposed to redact it could not match its own text
// and the verifier — being the same rule — could not see what the rule missed.
//
// Every case below is a confirmed miss of THIS repo's redactor, taken from the
// adversarial reviews of `internal/ledger/prompts/redact`. Each names the
// redactor property that lets the material through and the leakscan property
// that catches it. If someone ever reimplements leakscan on top of redact, this
// test goes red on the first case.
func TestLeakscanCatchesKnownRedactorBlindSpots(t *testing.T) {
	cfg := Config{
		Literals:  []string{"p*ul the FIXTURE alias"},
		Sentinels: []string{"the FIXTURE sentinel phrase"},
	}

	cases := []struct {
		name string
		// why the redactor leaves it
		redactorMisses string
		// the leakscan rule that must catch it
		wantRule string
		input    string
	}{
		{
			name:           "std base64 split by a slash",
			redactorMisses: "high-entropy rule 1's charset excludes '/', so the token splits into 22+20 runs under its 36 floor; rule 2's charset includes '/' but the whole run is 43, under its 44 floor. Eleven documents this as a known miss.",
			wantRule:       "base64-run",
			input:          "the value was Zml4dHVyZVNlY3JldEExQg/Q2hlY2tGaXh0dXJlWFla ok?",
		},
		{
			name:           "30-char mixed-case token below the 36 floor",
			redactorMisses: "high-entropy's class test only applies at length 36 and above.",
			wantRule:       "entropy",
			input:          "try Ab3xK9qW7zLm2PvRt5Ns8Yc1Ue6Ih4 next",
		},
		{
			name:           "personal literal spelled with a regex metacharacter",
			redactorMisses: "a personal entry compiled as a pattern cannot match its own text once it contains '*'.",
			wantRule:       "literal",
			input:          "ask p*ul the FIXTURE alias about it",
		},
		{
			name:           "bare TOKEN= with no name prefix",
			redactorMisses: "env-secret is anchored as [A-Z][A-Z0-9_]*(TOKEN|...), which needs at least one character BEFORE the keyword, so a bare TOKEN=/KEY= never matches.",
			wantRule:       "env-secret",
			input:          "export TOKEN=hunter2sekritFIXTURE",
		},
		{
			name:           "21-char AKIA-shaped string",
			redactorMisses: `api-key rule 7 is \b(AKIA|ASIA)[A-Z0-9]{16}\b — a 21-char id has no word boundary after 16 characters, so the anchor fails.`,
			wantRule:       "api-key-prefix",
			input:          "creds AKIAFIXTUREEXAMPLE123 rotated",
		},
		{
			name:           "zero-width space inside an sk-ant- prefix",
			redactorMisses: "every prefix rule matches bytes; a U+200B between 'sk-a' and 'nt-' breaks the literal prefix and nothing in the chain folds it away.",
			wantRule:       "api-key-prefix",
			input:          "key sk-a" + "\u200b" + "nt-FIXTURE1234 pasted from a doc", // the ZWSP is spelled as an escape on purpose
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := Scan(cfg, "corpus.json", jsonDoc(t, tc.input))
			if len(hits) == 0 {
				t.Fatalf("leakscan missed a KNOWN redactor blind spot.\nredactor misses it because: %s\ninput: %q", tc.redactorMisses, tc.input)
			}
			if !hasRule(hits, tc.wantRule) {
				t.Fatalf("want rule %q for %q, got %v\nredactor misses it because: %s", tc.wantRule, tc.input, rules(hits), tc.redactorMisses)
			}
		})
	}
}

// TestLeakscanEntropyUsesADifferentAlgorithm pins the two properties that make
// the entropy net independent rather than a copy: the floor is 24 characters
// (the redactor's is 36) and the decision is Shannon entropy over a sliding
// window, not membership of a character class over a whole run.
func TestLeakscanEntropyUsesADifferentAlgorithm(t *testing.T) {
	cfg := Config{}

	// 30 chars: the redactor's class-membership test scores this SAFE because it
	// never runs below 36. Shannon over a 24-char window scores it well above
	// 3.4 bits/char.
	const token30 = "Ab3xK9qW7zLm2PvRt5Ns8Yc1Ue6Ih4"
	if len(token30) != 30 {
		t.Fatalf("fixture drifted: %d chars", len(token30))
	}
	if got := entropyHits(token30); len(got) == 0 {
		t.Fatalf("a 30-char high-entropy token must trip the entropy rule; redact's 36 floor is exactly what it slips under")
	}

	// One character under the window and the entropy rule has nothing to slide
	// over — the floor is a real floor, not an accident of the fixture.
	short := token30
	if EntropyWindow-1 < len(short) {
		short = short[:EntropyWindow-1]
	}
	if got := entropyHits(short); len(got) != 0 {
		t.Fatalf("entropy must not fire below a full %d-char window, got %v", EntropyWindow, got)
	}

	// Shannon is doing the work, and this fixture is built so that NOTHING ELSE
	// can be what spares it: it is long enough, it mixes three character
	// classes, and it has no vowels, so the length test, the charset test and
	// the word-structure tiebreak all pass it through. Only its low variety
	// stops it. The redactor's class test — "is there an upper, a lower and a
	// digit" — would redact it.
	const lowVariety = "Xy1Xy1Xy1Xy1Xy1Xy1Xy1Xy1"
	if len(lowVariety) < EntropyWindow {
		t.Fatalf("fixture drifted: %d chars, needs at least %d", len(lowVariety), EntropyWindow)
	}
	if charClasses(lowVariety) < MinCharClasses {
		t.Fatal("fixture drifted: lowVariety no longer passes the charset test")
	}
	if looksLikeWords(lowVariety) {
		t.Fatal("fixture drifted: the word-structure tiebreak, not Shannon, is what spares lowVariety")
	}
	if shannon([]byte(lowVariety[:EntropyWindow])) >= EntropyBits {
		t.Fatal("fixture drifted: lowVariety's first window is not below the bits floor")
	}
	if got := entropyHits(lowVariety); len(got) != 0 {
		t.Fatalf("Shannon must spare a low-variety run the class test would flag, got %v", got)
	}

	// And the two nets are wired to the same string scan, so the different
	// algorithm is what actually runs.
	if !hasRule(Scan(cfg, "corpus.json", jsonDoc(t, token30)), "entropy") {
		t.Fatal("the entropy rule is not reachable from Scan")
	}
}

// TestLeakscanIsLooserThanTheRedactorsPublishedFloors pins each widening as a
// number, so narrowing one back to the redactor's value is a test failure and
// not a quiet convergence of two rule sets that are supposed to differ.
func TestLeakscanIsLooserThanTheRedactorsPublishedFloors(t *testing.T) {
	if EntropyWindow >= 36 {
		t.Fatalf("entropy floor %d must be below the redactor's 36", EntropyWindow)
	}
	if Base64MinRun >= EntropyWindow {
		t.Fatalf("base64 run floor %d must be below the entropy window %d", Base64MinRun, EntropyWindow)
	}
	cfg := Config{}
	// email with no TLD anchor
	if !hasRule(Scan(cfg, "c.json", jsonDoc(t, "write to fixture-user@internal-mailhost")), "email") {
		t.Fatal("email must match without a dotted TLD")
	}
	// any -----BEGIN line at all, not just PRIVATE KEY
	if !hasRule(Scan(cfg, "c.json", jsonDoc(t, "-----BEGIN FIXTURE CERTIFICATE-----")), "pem") {
		t.Fatal("any -----BEGIN line is a hit")
	}
	// every api-key prefix without its length floor
	for _, s := range []string{"sk-ant-F", "ghp_F", "github_pat_F", "xoxb-F", "whsec_F", "sk_live_F", "rk_test_F", "pk_live_F"} {
		if !hasRule(Scan(cfg, "c.json", jsonDoc(t, "value "+s+" here")), "api-key-prefix") {
			t.Fatalf("prefix %q must hit with no length floor", s)
		}
	}
}

// TestKnownCategoriesMatchTheSpecVocabulary keeps the unknown-marker rule
// honest. The list is duplicated here on purpose — leakscan may not import
// redact — and the duplication fails CLOSED: a category added to the redactor
// and forgotten here turns every corpus carrying it into a refusal, which
// costs a build. The reverse mistake would cost a leak.
func TestKnownCategoriesMatchTheSpecVocabulary(t *testing.T) {
	want := []string{
		"personal", "claude-local-md", "private-key", "binary-payload",
		"api-key", "jwt", "url-token", "email", "auth-header", "env-secret",
		"kv-secret", "high-entropy", "session-withheld", "crown-jewel",
	}
	got := KnownCategories()
	if len(got) != len(want) {
		t.Fatalf("spec §6.2/§6.3 publishes %d categories, KnownCategories has %d: %v", len(want), len(got), got)
	}
	set := map[string]bool{}
	for _, g := range got {
		set[g] = true
	}
	for _, w := range want {
		if !set[w] {
			t.Fatalf("category %q missing from KnownCategories: %v", w, strings.Join(got, ","))
		}
	}
}
