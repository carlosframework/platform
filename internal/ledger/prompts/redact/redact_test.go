package redact

import (
	"reflect"
	"strings"
	"testing"
)

// TestChainOrderMatchesSpec62 — the test IS the order. §6.2 lists eleven
// detectors and the list is normative: structural blocks first so one marker
// replaces a whole runbook or image, the entropy backstop last so a labelled
// secret is named by its contextual rule instead of being swallowed
// anonymously. Reordering this slice is a spec change, and it has to fail
// here before it can happen.
func TestChainOrderMatchesSpec62(t *testing.T) {
	want := []Category{
		ClaudeLocalMD, // 1
		PrivateKey,    // 2
		BinaryPayload, // 3
		APIKey,        // 4
		JWT,           // 5
		URLToken,      // 6
		Email,         // 7
		AuthHeader,    // 8
		EnvSecret,     // 9
		KVSecret,      // 10
		HighEntropy,   // 11
	}
	if got := chainCategories(Chain(nil)); !reflect.DeepEqual(got, want) {
		t.Errorf("chain order:\n got  %v\n want %v", got, want)
	}
	for _, c := range want {
		if Why[c] == "" {
			t.Errorf("%s is in the chain with no published reason", c)
		}
	}
}

// TestPersonalRunsBeforeMechanicalRules — §6.3's budget runs ahead of §6.2's
// chain so a personal phrase wins WHOLE. Here the phrase is also an email:
// redacted as `personal` it tells a reader the contributor chose to withhold
// it; redacted as `email` it would say the tool found an address, which is a
// different and less honest claim.
func TestPersonalRunsBeforeMechanicalRules(t *testing.T) {
	r := New(PersonalBudget{Entries: []PersonalEntry{{Raw: "fixture.person@example.invalid"}}}, nil)
	tally := Tally{}
	got := r.String("mail fixture.person@example.invalid about it", tally)
	if want := "mail " + Mark(Personal) + " about it"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if tally[Personal] != 1 || tally[Email] != 0 {
		t.Errorf("tally = %v, want one personal and no email", tally)
	}
	// And the personal rules really are at the front of the chain.
	rules := r.Rules()
	if len(rules) == 0 || rules[0].Category != Personal {
		t.Fatalf("chain starts with %v, want personal first", chainCategories(rules))
	}
}

// TestPersonalSlashLineMatchesItselfLiterally — §6.3, verbatim: "a /regex/
// line also matches itself literally, so a path-shaped literal is never
// silently reinterpreted as a pattern it cannot match". `/srv/fixture+data/`
// as a pattern means "srv/fixtur, one or more e, data", which does not match
// its own text. Both rules exist, and the literal one comes first.
func TestPersonalSlashLineMatchesItselfLiterally(t *testing.T) {
	e := ParsePersonalEntry("/srv/fixture+data/")
	if !e.IsPattern || e.Pattern() != "srv/fixture+data" {
		t.Fatalf("ParsePersonalEntry = %+v, pattern %q", e, e.Pattern())
	}
	rules := PersonalRules(PersonalBudget{Entries: []PersonalEntry{e}})
	if len(rules) != 2 {
		t.Fatalf("a /re/ line yielded %d rules, want 2 (literal then pattern)", len(rules))
	}

	r := New(PersonalBudget{Entries: []PersonalEntry{e}}, nil)
	// The literal, which the pattern cannot match.
	tally := Tally{}
	if got := r.String("see /srv/fixture+data/ for the copy", tally); tally[Personal] != 1 {
		t.Errorf("literal: %q (tally %v)", got, tally)
	}
	// The pattern, which the literal cannot match.
	tally = Tally{}
	if got := r.String("see srv/fixturedata for the copy", tally); tally[Personal] != 1 {
		t.Errorf("pattern: %q (tally %v)", got, tally)
	}
}

// TestPersonalIsCaseInsensitive: a budget entry is a phrase a person typed,
// and people do not type consistent case.
func TestPersonalIsCaseInsensitive(t *testing.T) {
	r := testRedactor(t)
	for _, s := range []string{
		"the FIXTURE-PERSONAL-PHRASE came up",
		"the Fixture-Personal-Phrase came up",
		"the fixture-personal-phrase came up",
		"TICKET FIXTURE-PATTERN-4471 REOPENED",
	} {
		tally := Tally{}
		if got := r.String(s, tally); tally[Personal] == 0 {
			t.Errorf("%q → %q (tally %v), want a personal redaction", s, got, tally)
		}
	}
}

// TestPersonalPatternThatWontCompileDegradesToItsLiteral: the strict parser
// in control rejects one long before here. If one ever arrives anyway, the
// contributor's text is still redacted by the literal rule — silently
// publishing it is the one outcome not on offer.
func TestPersonalPatternThatWontCompileDegradesToItsLiteral(t *testing.T) {
	e := PersonalEntry{Raw: "/fixture[/", IsPattern: true}
	rules := PersonalRules(PersonalBudget{Entries: []PersonalEntry{e}})
	if len(rules) != 1 {
		t.Fatalf("got %d rules, want just the literal", len(rules))
	}
	r := New(PersonalBudget{Entries: []PersonalEntry{e}}, nil)
	tally := Tally{}
	if got := r.String("wrote /fixture[/ down", tally); tally[Personal] != 1 {
		t.Errorf("%q (tally %v), want the literal redacted", got, tally)
	}
}

// TestPersonalEmptyPatternIsRefused: `//` and `/.*/ `-shaped entries that
// match the empty string would mark every offset in every string. That is not
// a redaction, it is a corrupted corpus.
func TestPersonalEmptyPatternIsRefused(t *testing.T) {
	for _, raw := range []string{"//", "/x*/"} {
		e := ParsePersonalEntry(raw)
		r := New(PersonalBudget{Entries: []PersonalEntry{e}}, nil)
		tally := Tally{}
		got := r.String("an ordinary sentence", tally)
		if strings.Contains(got, Mark(Personal)) {
			t.Errorf("%q redacted an unrelated sentence: %q", raw, got)
		}
	}
}

// TestEveryCategoryHasAWhy — the reason ships in index.json, so a category
// with no reason is a published redaction nobody explained.
func TestEveryCategoryHasAWhy(t *testing.T) {
	for _, c := range Categories() {
		if strings.TrimSpace(Why[c]) == "" {
			t.Errorf("%s has no published reason", c)
		}
	}
	if len(Why) != len(Categories()) {
		t.Errorf("Why has %d entries for %d categories — an unpublished name is in the map", len(Why), len(Categories()))
	}
}

// TestWhyTextVerbatim pins the published reasons. They are bytes in
// index.json, not documentation: changing one changes what every reader of
// the corpus is told, so it changes here first.
func TestWhyTextVerbatim(t *testing.T) {
	want := map[Category]string{
		Personal:        "a string on the contributor's personal redaction budget; no justification is owed and the per-session count is the honesty mechanism",
		ClaudeLocalMD:   "gitignored local runbook content, excluded wholesale, with sentinel phrases re-checked after the chain",
		PrivateKey:      "PEM private-key blocks and AGE secret keys",
		BinaryPayload:   "a long base64 run, which cannot be text-audited for secrets",
		APIKey:          "a known key format (Anthropic, Stripe, GitHub, Slack, AWS)",
		JWT:             "a signed bearer-token shape",
		URLToken:        "a credential-bearing URL parameter or fragment; the parameter name is kept and only the value goes",
		Email:           "an email address; addresses stay out of the public ledger",
		AuthHeader:      "an Authorization, X-Api-Key or X-Auth-Token value; the header name and scheme word are kept",
		EnvSecret:       "an assignment named for a token, secret, password, credential or key; the variable name is kept",
		KVSecret:        "a password, token, secret, credential or api_key field in structured output; the field name is kept",
		HighEntropy:     "a long mixed-case-and-digit run, redacted fail-closed — this rule over-redacts on purpose, because losing a ciphertext sample from a public copy costs nothing",
		SessionWithheld: "the whole session is withheld under §6.3; its date, prompt count and reason publish, its content does not",
		CrownJewel:      "content that maps the platform's centralised defences, withheld whole rather than credential-redacted (§6.3's mandatory case)",
	}
	if !reflect.DeepEqual(Why, want) {
		for c, w := range want {
			if Why[c] != w {
				t.Errorf("Why[%s]:\n got  %q\n want %q", c, Why[c], w)
			}
		}
		for c := range Why {
			if _, ok := want[c]; !ok {
				t.Errorf("Why has an unpinned category %s", c)
			}
		}
	}
}

// TestTallyCountsPerCategory — the per-session count is §6.3's honesty
// mechanism. Three personal redactions read very differently from three
// hundred, and that only works if the count is per category and exact.
func TestTallyCountsPerCategory(t *testing.T) {
	r := testRedactor(t)
	tally := Tally{}
	r.String("mail a@example.invalid and b@example.invalid about sk-ant-fixture-AAAA1111", tally)
	want := Tally{Email: 2, APIKey: 1}
	if !reflect.DeepEqual(tally, want) {
		t.Errorf("tally = %v, want %v", tally, want)
	}
	if tally.Total() != 3 {
		t.Errorf("Total() = %d, want 3", tally.Total())
	}

	// Tallies accumulate across strings — a session's count is the sum of its
	// turns', not the last turn's.
	r.String("and c@example.invalid too", tally)
	if tally[Email] != 3 {
		t.Errorf("tally[email] = %d after a second string, want 3", tally[Email])
	}
}

// TestWalkRedactsObjectKeys — tool output serialises hostname→stats maps and
// the like, and a KEY is content. A walker that only redacted values would
// publish every one of them.
func TestWalkRedactsObjectKeys(t *testing.T) {
	r := testRedactor(t)
	in := map[string]any{
		"fixture.person@example.invalid": "ok",
		"note":                           "key sk-ant-fixture-AAAA1111 rotated",
		"nested": []any{
			map[string]any{"AKIAFIXTUREFIXTURE00": float64(3)},
			"plain",
		},
	}
	tally := Tally{}
	out, ok := r.Walk(in, tally).(map[string]any)
	if !ok {
		t.Fatalf("Walk returned %T", out)
	}
	if _, bad := out["fixture.person@example.invalid"]; bad {
		t.Error("the email key survived")
	}
	if _, good := out[Mark(Email)]; !good {
		t.Errorf("no redacted key in %v", out)
	}
	nested := out["nested"].([]any)[0].(map[string]any)
	if _, bad := nested["AKIAFIXTUREFIXTURE00"]; bad {
		t.Error("the key id key survived a nested map")
	}
	if tally[Email] != 1 || tally[APIKey] != 2 {
		t.Errorf("tally = %v, want one email and two api-keys", tally)
	}
	// The input is not mutated: a caller that keeps the raw value for a
	// second purpose must not find it already rewritten.
	if _, still := in["fixture.person@example.invalid"]; !still {
		t.Error("Walk mutated its input")
	}
	// Non-string leaves pass through untouched.
	if got := out["nested"].([]any)[0].(map[string]any)[Mark(APIKey)]; got != float64(3) {
		t.Errorf("numeric leaf became %#v", got)
	}
}

// TestOutputMarkersAreAlwaysWellFormed is the no-split-a-marker invariant,
// checked over the whole fixture corpus. A severed bracket in published bytes
// would break every downstream reader — and, worse, would mean a rule had
// eaten half of a redaction and left the other half in place.
func TestOutputMarkersAreAlwaysWellFormed(t *testing.T) {
	r := testRedactor(t)
	for i, s := range corpus(t) {
		out := r.String(s, Tally{})
		opens := strings.Count(out, markOpen)
		closes := strings.Count(out, markClose)
		marks := len(markerRe.FindAllString(out, -1))
		if opens != marks || closes != marks {
			t.Errorf("corpus[%d]: %d ⟦ and %d ⟧ but only %d well-formed markers:\n%q", i, opens, closes, marks, out)
		}
	}
}

// TestEnvSecretDoesNotRewrapAnExistingMarker is the concrete case the
// invariant exists for. env-secret's value class is a NEGATED class, so
// unlike every other value rule it can reach into `⟦redacted:` — and
// `TOKEN=⟦redacted: env-secret⟧` is exactly what the previous pass wrote.
// Without the invariant, every rebuild would wrap the last one again.
func TestEnvSecretDoesNotRewrapAnExistingMarker(t *testing.T) {
	r := testRedactor(t)
	for _, s := range []string{
		"API_TOKEN=" + Mark(EnvSecret),
		`API_TOKEN="` + Mark(EnvSecret) + `"`,
		"API_TOKEN=" + Mark(HighEntropy),
	} {
		tally := Tally{}
		if got := r.String(s, tally); got != s || len(tally) != 0 {
			t.Errorf("%q → %q (tally %v), want it untouched", s, got, tally)
		}
	}
}

// TestEnvSecretStopsAtAMarkerRatherThanGivingUp: with the `⟦` exclusion the
// rule ends its value AT a marker, so material the personal rule did not take
// is still redacted. Dropping the whole match here — which is what the
// no-split invariant alone would do — would publish that material.
func TestEnvSecretStopsAtAMarkerRatherThanGivingUp(t *testing.T) {
	r := New(PersonalBudget{Entries: []PersonalEntry{{Raw: "fixture-personal-phrase"}}}, nil)
	tally := Tally{}
	got := r.String("API_TOKEN=fixturefixture-personal-phrase", tally)
	want := "API_TOKEN=" + Mark(EnvSecret) + Mark(Personal)
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if tally[EnvSecret] != 1 || tally[Personal] != 1 {
		t.Errorf("tally = %v, want one of each", tally)
	}
	if again := r.String(got, Tally{}); again != got {
		t.Errorf("not a fixed point: %q → %q", got, again)
	}
}

// TestAPersonalLiteralInsideAMarkerIsNotRedacted is the second case the
// invariant exists for, and the one that would have bitten hardest: personal
// rules are contributor-supplied text, and a budget entry as ordinary as
// "key" is a substring of `⟦redacted: private-key⟧`. Since §5.2 re-passes the
// retained redacted corpus through today's rules on every build, without the
// invariant a contributor's own budget would slowly digest their own markers.
func TestAPersonalLiteralInsideAMarkerIsNotRedacted(t *testing.T) {
	r := New(PersonalBudget{Entries: []PersonalEntry{{Raw: "key"}, {Raw: "redacted"}}}, nil)
	in := Mark(PrivateKey) + " and " + Mark(APIKey)
	tally := Tally{}
	if got := r.String(in, tally); got != in || len(tally) != 0 {
		t.Errorf("%q → %q (tally %v), want it untouched", in, got, tally)
	}
	// The same entry still redacts real material.
	tally = Tally{}
	if got := r.String("the key is here", tally); tally[Personal] != 1 {
		t.Errorf("%q (tally %v), want the literal redacted", got, tally)
	}
}

// TestAForgedMarkerIsNotAMarker: only the fourteen published category names
// make a marker. A ⟦redacted: …⟧ shape wrapped round something else is
// material wearing a costume, and the chain redacts straight through it —
// which is also why leakscan can treat an unknown category name as a hit.
func TestAForgedMarkerIsNotAMarker(t *testing.T) {
	r := testRedactor(t)
	in := "⟦redacted: sk-ant-fixture-AAAA1111bbbb2222⟧"
	tally := Tally{}
	got := r.String(in, tally)
	if strings.Contains(got, "sk-ant-fixture-AAAA1111bbbb2222") {
		t.Errorf("a secret hid inside a forged marker: %q", got)
	}
	if tally[APIKey] != 1 {
		t.Errorf("tally = %v, want one api-key", tally)
	}
}

// TestStringToleratesANilTally: the tally is optional at call sites that only
// want the text.
func TestStringToleratesANilTally(t *testing.T) {
	r := testRedactor(t)
	if got := r.String("mail fixture.person@example.invalid", nil); !strings.Contains(got, Mark(Email)) {
		t.Errorf("got %q", got)
	}
}

func chainCategories(rules []Rule) []Category {
	out := make([]Category, len(rules))
	for i, r := range rules {
		out[i] = r.Category
	}
	return out
}
