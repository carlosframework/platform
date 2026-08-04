package redact

import (
	"encoding/json"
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
	r := mustNew(t, PersonalBudget{Entries: []PersonalEntry{{Raw: "fixture.person@example.invalid"}}}, nil)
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

	r := mustNew(t, PersonalBudget{Entries: []PersonalEntry{e}}, nil)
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
	r := mustNew(t, PersonalBudget{Entries: []PersonalEntry{e}}, nil)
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
		r := mustNew(t, PersonalBudget{Entries: []PersonalEntry{e}}, nil)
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

// TestWalkHandlesTheGoContainersTheCorpusActuallyUses: []string is not a JSON
// shape but a Go one, and transcript.Turn.Tools is a []string that publishes.
func TestWalkHandlesTheGoContainersTheCorpusActuallyUses(t *testing.T) {
	r := testRedactor(t)
	tally := Tally{}

	tools := r.Walk([]string{"Bash", "mail fixture.person@example.invalid"}, tally).([]string)
	if tools[0] != "Bash" || !strings.Contains(tools[1], Mark(Email)) {
		t.Errorf("[]string → %q", tools)
	}
	m := r.Walk(map[string]string{"fixture.person@example.invalid": "sk-ant-fixture-AAAA1111"}, tally).(map[string]string)
	if _, bad := m["fixture.person@example.invalid"]; bad {
		t.Error("map[string]string key survived")
	}
	if got := m[Mark(Email)]; got != Mark(APIKey) {
		t.Errorf("map[string]string value → %q", got)
	}
	if got := r.Walk(json.Number("429"), tally); got != json.Number("429") {
		t.Errorf("json.Number → %#v", got)
	}
	if got := r.Walk(nil, tally); got != nil {
		t.Errorf("nil → %#v", got)
	}
}

// TestWalkRefusesAContainerItCannotRedact is the fail-closed posture applied
// to the walker itself. Returning an unrecognised container VERBATIM — which
// is what a bare `default: return v` does — hands the caller its own
// unredacted value back and lets it publish, with nothing in the build
// saying so. []byte and a struct are the two shapes most likely to arrive.
func TestWalkRefusesAContainerItCannotRedact(t *testing.T) {
	r := testRedactor(t)
	for _, v := range []any{
		[]byte("sk-ant-fixture-AAAA1111bbbb2222"),
		struct{ Text string }{"sk-ant-fixture-AAAA1111bbbb2222"},
		map[string][]string{"k": {"sk-ant-fixture-AAAA1111bbbb2222"}},
		[]map[string]any{{"k": "v"}},
	} {
		func() {
			defer func() {
				got := recover()
				if got == nil {
					t.Errorf("Walk(%T) returned instead of refusing", v)
					return
				}
				if msg, ok := got.(string); !ok || !strings.Contains(msg, "cannot redact") {
					t.Errorf("Walk(%T) panicked with %v, want the UnwalkableMsg text", v, got)
				}
			}()
			r.Walk(v, Tally{})
		}()
	}
}

// TestNewRefusesADangerousSentinel: a sentinel blanks the WHOLE string that
// contains it. Two shapes turn that from a safety net into a corpus-wide
// delete, and both are silent at build time — the tool would report a
// successful build of a corpus that says nothing at all.
func TestNewRefusesADangerousSentinel(t *testing.T) {
	for _, tc := range []struct{ name, sentinel, wantSubstr string }{
		{"too short", "carlos", "minimum is 8"},
		{"empty", "   ", "minimum is 8"},
		{"inside a marker", "redacted", "occurs inside the marker"},
		{"inside a marker, cased", "REDACTED: personal", "occurs inside the marker"},
		{"a whole marker", Mark(Personal), "occurs inside the marker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := New(PersonalBudget{}, []string{tc.sentinel})
			if err == nil {
				t.Fatalf("New accepted sentinel %q", tc.sentinel)
			}
			if r != nil {
				t.Error("New returned a redactor alongside its error")
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error %q does not mention %q", err, tc.wantSubstr)
			}
		})
	}

	// The confirmed catastrophe: without the check, `redacted` blanks every
	// string the chain has redacted anything in.
	if _, err := New(PersonalBudget{}, []string{"redacted"}); err == nil {
		t.Fatal("the sentinel that blanks every marker-bearing string was accepted")
	}

	// And a real sentinel still works.
	if _, err := New(PersonalBudget{}, []string{"fixture-sentinel-phrase"}); err != nil {
		t.Errorf("a legitimate sentinel was refused: %v", err)
	}
}

// badDetector breaks the Detector contract on purpose.
type badDetector []Span

func (b badDetector) Find(string) []Span { return []Span(b) }

// TestApplyRefusesASpanItWouldHaveToDrop pins where the SILENT drop actually
// was. apply used to `continue` past a span that overlapped the previous one,
// ran past the end of the input, or was empty — and a dropped span publishes
// the material it covered. resolve's own guard was on a path nothing reaches;
// this is the one on the path everything reaches.
func TestApplyRefusesASpanItWouldHaveToDrop(t *testing.T) {
	const in = "aaaabbbbccccdddd"
	for _, tc := range []struct {
		name  string
		spans []Span
	}{
		{"overlapping", []Span{{Start: 0, End: 10}, {Start: 5, End: 12}}},
		{"out of order", []Span{{Start: 8, End: 12}, {Start: 0, End: 4}}},
		{"past the end", []Span{{Start: 0, End: len(in) + 1}}},
		{"empty", []Span{{Start: 4, End: 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				got := recover()
				if got == nil {
					t.Fatal("apply silently dropped the span")
				}
				if msg, ok := got.(string); !ok || !strings.Contains(msg, "Skipping it would silently publish") {
					t.Fatalf("panicked with %v, want the DetectorContractMsg text", got)
				}
			}()
			apply(in, Rule{Personal, badDetector(tc.spans)}, Tally{})
		})
	}
}

// TestEveryLabelScannerEmitsDisjointSpans is what makes that panic safe to
// add: the four label scanners hold to the Detector contract by construction,
// including on the malformed structured output where they are likeliest not
// to. If this test fails, apply panics on real input.
func TestEveryLabelScannerEmitsDisjointSpans(t *testing.T) {
	inputs := []string{
		`{"password":"aaaaaaa,"token":"bbbbbbb","secret":"ccccccc"}`,
		`{"password":"aaaaaaa","password":"bbbbbbb"}`,
		`A_TOKEN="aaaaaaaB_SECRET="bbbbbbb"`,
		`A_TOKEN=aaaaaaa B_SECRET=bbbbbbb`,
		`Authorization: Bearer aaaaaaa X-Api-Key: bbbbbbb`,
		`?token=aaaaaaa&secret=bbbbbbb#key=ccccccc`,
	}
	for _, d := range []struct {
		name string
		det  Detector
	}{{"kv-secret", kvSecret}, {"env-secret", envSecret}, {"auth-header", authHeader}, {"url-token", urlToken}} {
		for _, in := range inputs {
			last := 0
			for i, sp := range d.det.Find(in) {
				if sp.Start < last {
					t.Errorf("%s span %d (%d-%d) overlaps the previous (ends %d) in %q",
						d.name, i, sp.Start, sp.End, last, in)
				}
				last = sp.End
			}
		}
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
		marks := len(findMarkers(out))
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

// TestEnvSecretClaimsAValueThatAlreadyContainsAMarker: the personal budget
// redacted the tail of this value, so the value now contains a marker.
// env-secret must still claim the WHOLE value — material and marker — rather
// than stopping at the `⟦` and publishing `fixturefixture`.
func TestEnvSecretClaimsAValueThatAlreadyContainsAMarker(t *testing.T) {
	r := mustNew(t, PersonalBudget{Entries: []PersonalEntry{{Raw: "fixture-personal-phrase"}}}, nil)
	tally := Tally{}
	got := r.String("API_TOKEN=fixturefixture-personal-phrase", tally)
	want := "API_TOKEN=" + Mark(EnvSecret)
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

// TestASpanThatStraddlesAMarkerIsClippedNotDropped is the second half of the
// review's Critical. A rule with no label to keep — an api-key, a jwt, an
// email, a personal PATTERN — can match material that runs right up to a
// marker an earlier rule wrote. Dropping the whole span (which is what the
// invariant did before) published every byte it had matched; clipping it to
// the material either side redacts what the rule found and leaves the marker
// whole.
//
// The fixture: entry 1 redacts `bbbb`, then entry 2's pattern `aaaa.` matches
// `aaaa` plus the marker's opening bracket.
func TestASpanThatStraddlesAMarkerIsClippedNotDropped(t *testing.T) {
	r := mustNew(t, PersonalBudget{Entries: []PersonalEntry{
		{Raw: "bbbb"},
		ParsePersonalEntry("/aaaa./"),
	}}, nil)

	tally := Tally{}
	got := r.String("aaaabbbbcccc", tally)
	if strings.Contains(got, "aaaa") {
		t.Errorf("material matched up to a marker was published: %q", got)
	}
	if want := Mark(Personal) + Mark(Personal) + "cccc"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if tally[Personal] != 2 {
		t.Errorf("tally = %v, want two personal redactions", tally)
	}
	if again := r.String(got, Tally{}); again != got {
		t.Errorf("not a fixed point: %q → %q", got, again)
	}
	if n := len(findMarkers(got)); n != 2 {
		t.Errorf("%d well-formed markers in %q, want 2", n, got)
	}
}

// TestASpanThatContainsAMarkerWholeStillSwallowsIt is the branch clipping must
// NOT take. §6.2 puts the structural rules first so ONE marker replaces a
// whole runbook; if a personal redaction inside the block caused it to be
// clipped into pieces, the block would publish as a row of markers and the
// "one marker per runbook" property would be gone.
func TestASpanThatContainsAMarkerWholeStillSwallowsIt(t *testing.T) {
	r := mustNew(t, PersonalBudget{Entries: []PersonalEntry{{Raw: "fixture-personal-phrase"}}}, nil)
	in := "Contents of /home/fixture/CLAUDE.local.md (local runbook):\n" +
		"step one mentions fixture-personal-phrase\nstep two\n" +
		"# userEmail\nkept"
	tally := Tally{}
	got := r.String(in, tally)
	want := Mark(ClaudeLocalMD) + "\n# userEmail\nkept"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if tally[ClaudeLocalMD] != 1 {
		t.Errorf("tally = %v, want exactly one claude-local-md marker for the whole block", tally)
	}
}

// TestAPersonalLiteralInsideAMarkerIsNotRedacted is the second case the
// invariant exists for, and the one that would have bitten hardest: personal
// rules are contributor-supplied text, and a budget entry as ordinary as
// "key" is a substring of `⟦redacted: private-key⟧`. Since §5.2 re-passes the
// retained redacted corpus through today's rules on every build, without the
// invariant a contributor's own budget would slowly digest their own markers.
func TestAPersonalLiteralInsideAMarkerIsNotRedacted(t *testing.T) {
	r := mustNew(t, PersonalBudget{Entries: []PersonalEntry{{Raw: "redacted"}, {Raw: "personal"}}}, nil)
	in := Mark(Personal) + " and " + Mark(APIKey)
	tally := Tally{}
	if got := r.String(in, tally); got != in || len(tally) != 0 {
		t.Errorf("%q → %q (tally %v), want it untouched", in, got, tally)
	}
	// The same entry still redacts real material.
	tally = Tally{}
	if got := r.String("the personal note is here", tally); tally[Personal] != 1 {
		t.Errorf("%q (tally %v), want the literal redacted", got, tally)
	}
}

// TestAForgedMarkerIsNotAMarker: only the fourteen published category names
// make a marker. A ⟦redacted: …⟧ shape wrapped round something else is
// material wearing a costume, and the chain redacts straight through it —
// which is also why leakscan can treat an unknown category name as a hit.
func TestAForgedMarkerIsNotAMarker(t *testing.T) {
	// No personal budget: this is about what the CHAIN considers a marker,
	// and a contributor pattern claiming the forged text first would prove
	// nothing about that.
	r := mustNew(t, PersonalBudget{}, nil)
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

// mustNew is New for the tests that build a bespoke redactor. New returns an
// error now because a bad sentinel is a corpus-wide delete, not a warning.
func mustNew(t *testing.T, p PersonalBudget, sentinels []string) *Redactor {
	t.Helper()
	r, err := New(p, sentinels)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

// TestNewRefusesAPersonalEntryThatCollidesWithALabelKeyword. The personal
// budget runs FIRST. An entry that matches inside a word the rest of the
// chain has to read redacts part of that label, and the rule that owned the
// value then never fires — while the tally reports `personal: 1` and the
// build looks clean. Silent, not loud.
//
// The four confirmed leaks, each reproduced before this check existed:
//
//	ken   → {"to⟦personal⟧":"Xy7zQq2Ww9pLr6t5"}                  kv-secret disarmed
//	ken   → ?to⟦personal⟧=Xy7zQq2Ww9pLr6t5                        url-token disarmed
//	ken   → API_TO⟦personal⟧="Xy7zQq2Ww9pLr6t5"                   env-secret disarmed
//	thor  → Au⟦personal⟧ization: Bearer Xy7zQq2Ww9pLr6t5          auth-header disarmed
//	sword → {"pas⟦personal⟧":"Xy7zQq2Ww9pLr6t5"}                  kv-secret disarmed
//	aude  → Contents of …/CL⟦personal⟧.local.md … RUNBOOK PUBLISHES
func TestNewRefusesAPersonalEntryThatCollidesWithALabelKeyword(t *testing.T) {
	for _, tc := range []struct{ entry, keyword string }{
		{"ken", "token"},
		{"thor", "authorization"},
		{"sword", "password"},
		{"aude", "claude.local.md"},
		{"local", "claude.local.md"},
		{"tents", "contents of"},
		{"claude", "claude.local.md"},
		{"/[a-z]ecret/", "secret"}, // a PATTERN that reaches inside a keyword
		{"/b.arer/", "bearer"},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			r, err := New(PersonalBudget{Entries: []PersonalEntry{ParsePersonalEntry(tc.entry)}}, nil)
			if err == nil {
				t.Fatalf("New accepted %q, which disarms the rule that reads %q", tc.entry, tc.keyword)
			}
			if r != nil {
				t.Error("New returned a redactor alongside its error")
			}
			if !strings.Contains(err.Error(), tc.entry) || !strings.Contains(err.Error(), tc.keyword) {
				t.Errorf("error %q names neither the entry nor %q", err, tc.keyword)
			}
		})
	}

	// Entries that collide with nothing are accepted, including the ones the
	// shared fixture budget uses.
	for _, ok := range []string{
		"fixture-personal-phrase", "/srv/fixture+data/", "/fixture-pattern-[0-9]+/",
		"/dacted.{0,20}/", "redacted", "personal", "Ada Lovelace", "22 Acacia Avenue",
	} {
		if _, err := New(PersonalBudget{Entries: []PersonalEntry{ParsePersonalEntry(ok)}}, nil); err != nil {
			t.Errorf("New refused the harmless entry %q: %v", ok, err)
		}
	}
}

// TestAPersonalPatternCannotAnchorOnMarkerLetters is the fixed-point bug the
// re-review found, and the proof that masking fixes it INDEPENDENTLY of the
// keyword check above: `/n.{0,4}/` is refused by New (an `n` lives inside
// `token`), so this builds the chain directly to get a redactor that the
// validation would never hand out.
//
// Before masking, the `n` in `⟦redacted: personal⟧` anchored the match, the
// span ran past the marker into `TAIL`, clipping redacted the material either
// side, and the next rebuild did it again: counts [1 1 1 1 0]. §5.2 re-passes
// the retained corpus on every build, so the published bytes never settled.
func TestAPersonalPatternCannotAnchorOnMarkerLetters(t *testing.T) {
	for _, pat := range []string{"/n.{0,4}/", "/dacted.{0,20}/", "/[a-z]al.{0,8}/", "/ersona./"} {
		t.Run(pat, func(t *testing.T) {
			r := &Redactor{rules: Chain(PersonalRules(
				PersonalBudget{Entries: []PersonalEntry{ParsePersonalEntry(pat)}}))}

			in := Mark(Personal) + "TAIL"
			s := in
			var counts []int
			for i := 0; i < 5; i++ {
				tally := Tally{}
				s = r.String(s, tally)
				counts = append(counts, tally.Total())
			}
			if s != in {
				t.Errorf("a pattern that can only match marker text rewrote the string:\n from %q\n to   %q", in, s)
			}
			for i, n := range counts {
				if n != 0 {
					t.Errorf("rebuild %d redacted %d time(s) — counts %v, want all zero", i+1, n, counts)
				}
			}
		})
	}
}

// TestMaskingDoesNotWeakenAnyRule: markers are masked out for the detectors
// that must not read them, and the mask must not become material, join two
// runs into a match, or hide one.
func TestMaskingDoesNotWeakenAnyRule(t *testing.T) {
	r := testRedactor(t)

	// A secret abutting a marker on each side is still found.
	for _, in := range []string{
		Mark(Personal) + "sk-ant-fixture-AAAA1111bbbb2222",
		"sk-ant-fixture-AAAA1111bbbb2222" + Mark(Personal),
		Mark(Personal) + "fixture.person@example.invalid" + Mark(Email),
	} {
		tally := Tally{}
		got := r.String(in, tally)
		if strings.Contains(got, "sk-ant-fixture") || strings.Contains(got, "fixture.person") {
			t.Errorf("%q → %q: a secret abutting a marker survived", in, got)
		}
	}

	// The mask must not JOIN two innocent runs into a high-entropy hit: 20
	// chars either side of a marker is 40 together, over the 36 floor.
	side := "Fixture0Fixture1Fix1"
	in := side + Mark(Personal) + side
	tally := Tally{}
	if got := r.String(in, tally); tally[HighEntropy] != 0 {
		t.Errorf("%q → %q (tally %v): the mask joined two runs into a match", in, got, tally)
	}
}
