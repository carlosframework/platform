// Package redact implements spec §6.2's detector chain and §6.3's personal
// budget. The bar is CREDENTIALS-ONLY: hostnames and ops narrative stay
// (instance hostnames are public record via Certificate Transparency);
// secrets never do. Every redaction is an in-place ⟦redacted: <category>⟧
// marker with a published per-category count.
//
// Two invariants hold the package together, and both are contract tests:
//
//   - Redaction is a FIXED POINT. A build re-passes the retained redacted
//     corpus through today's rules on every run (§5.2), so a chain that ate
//     its own markers would inflate every published count forever.
//   - No rule may SPLIT a marker. A span is applied only if every marker it
//     touches lies wholly inside it, so a structural rule can still swallow a
//     block that already contains markers while a value rule can never
//     re-wrap half of one. This is what makes idempotency structural rather
//     than a property each of thirteen regexes has to remember to have.
package redact

import (
	"regexp"
	"sort"
	"strings"
)

// Category is the published vocabulary. Fourteen names reach a corpus: the
// ELEVEN §6.2 detector categories, §6.3's `personal` (which runs FIRST, ahead
// of the chain) and `session-withheld` (a whole-session tombstone, not an
// in-line marker), and CARLOS's `crown-jewel` — the §6.3-mandatory
// centralised-service case, which this deployment names because §6.3 requires
// it and Eleven's list was Eleven's. §6.2 itself numbers only its own eleven;
// the drift between "the 11 numbered detectors" and "the 14 published
// categories" is real and this is where it is reconciled.
type Category string

const (
	Personal        Category = "personal"         // §6.3 — runs first
	ClaudeLocalMD   Category = "claude-local-md"  // §6.2 #1
	PrivateKey      Category = "private-key"      // §6.2 #2
	BinaryPayload   Category = "binary-payload"   // §6.2 #3
	APIKey          Category = "api-key"          // §6.2 #4
	JWT             Category = "jwt"              // §6.2 #5
	URLToken        Category = "url-token"        // §6.2 #6
	Email           Category = "email"            // §6.2 #7
	AuthHeader      Category = "auth-header"      // §6.2 #8
	EnvSecret       Category = "env-secret"       // §6.2 #9
	KVSecret        Category = "kv-secret"        // §6.2 #10
	HighEntropy     Category = "high-entropy"     // §6.2 #11
	SessionWithheld Category = "session-withheld" // §6.3 tombstone
	CrownJewel      Category = "crown-jewel"      // §6.3 mandatory case
)

// categories is the published vocabulary in §6.2 order, with §6.3's three
// either side of it. Order here is the order of the chain for the eleven that
// have detectors; the other three never come out of a detector at all.
var categories = []Category{
	Personal,
	ClaudeLocalMD,
	PrivateKey,
	BinaryPayload,
	APIKey,
	JWT,
	URLToken,
	Email,
	AuthHeader,
	EnvSecret,
	KVSecret,
	HighEntropy,
	SessionWithheld,
	CrownJewel,
}

// Categories returns the published vocabulary. It is the set a marker may
// name; anything else in a ⟦redacted: …⟧ shape was forged by something that
// is not this package, which is what leakscan checks for independently.
func Categories() []Category {
	out := make([]Category, len(categories))
	copy(out, categories)
	return out
}

// Why is the published reason per category — it ships INSIDE index.json, not
// in the viewer, because a redaction whose reason lives in a binary is not a
// published reason. Pinned verbatim by contract test.
var Why = map[Category]string{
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

// markOpen and markClose are the marker's brackets. They are U+27E6 and
// U+27E7 — mathematical white square brackets — because they occur in no
// programming language, no shell, and no key format, so a marker can never be
// mistaken for material and material can never be mistaken for a marker.
const (
	markOpen  = "⟦"
	markClose = "⟧"
	markLabel = "redacted: "
)

// Mark is the in-place replacement text for a category.
func Mark(c Category) string { return markOpen + markLabel + string(c) + markClose }

// markerRe matches a marker this package could have written — the bracket
// shape AND a known category name. A ⟦redacted: sk-ant-…⟧ shape is therefore
// NOT a marker: it is material wearing a costume, and the chain redacts
// straight through it.
var markerRe = func() *regexp.Regexp {
	names := make([]string, len(categories))
	for i, c := range categories {
		names[i] = regexp.QuoteMeta(string(c))
	}
	return regexp.MustCompile(markOpen + markLabel + "(?:" + strings.Join(names, "|") + ")" + markClose)
}()

// sentinelNote annotates the one redaction that is not in-place: a sentinel
// hit replaces the WHOLE string, so the marker alone would read as an
// ordinary in-line redaction of a short value.
const sentinelNote = " (sentinel)"

// Span is a half-open byte range plus what replaces it. Keep is the prefix a
// rule preserves (a param name, an env var name, a header name) so the
// LABEL survives and only the VALUE is redacted; Tail likewise (kv-secret's
// closing quote). The replacement for s[Start:End] is Keep + Mark(c) + Tail.
type Span struct {
	Start, End int
	Keep, Tail string
}

// Detector finds every span a category claims in s, in order, non-overlapping.
// It is an INTERFACE, not a *regexp.Regexp, because Go's RE2 has no lookahead
// and no lazy-with-lookahead, and THREE of Eleven's rules are built from them:
// both high-entropy rules (three lookaheads each), auth-header (negative
// lookahead rejecting a bare Bearer/Basic/token), and claude-local-md (lazy
// body terminated by a lookahead alternation). Those three are hand-written
// scanners; the rest are regexp adapters.
type Detector interface{ Find(s string) []Span }

// Rule is one link of the chain.
type Rule struct {
	Category Category
	Detector Detector
}

// Chain is the §6.2 order, verbatim: structural blocks first so ONE marker
// replaces a whole runbook or image rather than a thousand token-shaped
// shreds, the entropy backstop last so a labelled secret is named by its
// contextual rule rather than swallowed anonymously. The personal rules run
// ahead of all of it (§6.3) so a personal phrase wins whole rather than being
// shredded by a later rule that happens to overlap it.
func Chain(personal []Rule) []Rule {
	out := make([]Rule, 0, len(personal)+11)
	out = append(out, personal...)
	out = append(out,
		Rule{ClaudeLocalMD, localMD{}},     // 1
		Rule{PrivateKey, privateKey},       // 2
		Rule{BinaryPayload, binaryPayload}, // 3
		Rule{APIKey, apiKey},               // 4
		Rule{JWT, jwt},                     // 5
		Rule{URLToken, urlToken},           // 6
		Rule{Email, email},                 // 7
		Rule{AuthHeader, authHeader{}},     // 8
		Rule{EnvSecret, envSecret{}},       // 9
		Rule{KVSecret, kvSecret},           // 10
		Rule{HighEntropy, entropy{}},       // 11
	)
	return out
}

// Redactor holds the compiled chain plus the CLAUDE.local.md sentinels.
type Redactor struct {
	rules     []Rule
	sentinels []string
}

// New builds a redactor from a contributor's personal budget and their
// CLAUDE.local.md sentinel phrases.
func New(personal PersonalBudget, sentinels []string) *Redactor {
	r := &Redactor{rules: Chain(PersonalRules(personal))}
	for _, s := range sentinels {
		if s = strings.TrimSpace(s); s != "" {
			r.sentinels = append(r.sentinels, strings.ToLower(s))
		}
	}
	return r
}

// Rules exposes the chain for inspection — the order IS the spec, so it is
// testable data rather than control flow buried in a loop.
func (r *Redactor) Rules() []Rule {
	out := make([]Rule, len(r.rules))
	copy(out, r.rules)
	return out
}

// Tally is the per-category count published per session. It is §6.3's honesty
// mechanism for the personal budget and §6.2's for everything else: a row with
// three personal redactions reads very differently from one with three hundred.
type Tally map[Category]int

// Add folds one tally into another.
func (t Tally) Add(other Tally) {
	for k, v := range other {
		t[k] += v
	}
}

// Total is the sum across categories — index.json's `redactions`.
func (t Tally) Total() int {
	n := 0
	for _, v := range t {
		n += v
	}
	return n
}

// String redacts s, adding to tally. Idempotent: re-redacting redacted text is
// a fixed point, proven by contract test — no detector may split a marker, and
// kv-secret's value class explicitly excludes ⟦ so a redacted value cannot be
// re-wrapped. tally may be nil.
func (r *Redactor) String(s string, tally Tally) string {
	local := Tally{}
	out := s
	for _, rule := range r.rules {
		out = apply(out, rule, local)
	}
	// The sentinel check runs AFTER the chain: a phrase that lives only in
	// CLAUDE.local.md surviving the block scanner means the scanner missed a
	// variant, so the WHOLE containing string is replaced. Fail-closed on the
	// tool's own bug. The chain's counts for this string are discarded with
	// the text they described — what publishes is one claude-local-md.
	if r.sentinelHit(out) {
		local = Tally{ClaudeLocalMD: 1}
		out = Mark(ClaudeLocalMD) + sentinelNote
	}
	if tally != nil {
		tally.Add(local)
	}
	return out
}

// Walk redacts recursively over decoded JSON, INCLUDING object keys — tool
// output serialises hostname→stats maps and the like, and a key is content.
// Input is never mutated. Two keys that redact to the same marker collapse
// into one entry: the corpus is a record, not a reconstruction.
func (r *Redactor) Walk(v any, tally Tally) any {
	switch t := v.(type) {
	case string:
		return r.String(t, tally)
	case map[string]any:
		out := make(map[string]any, len(t))
		for _, k := range sortedKeys(t) {
			out[r.String(k, tally)] = r.Walk(t[k], tally)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = r.Walk(e, tally)
		}
		return out
	default:
		return v
	}
}

// sortedKeys makes key-collision resolution deterministic: with random map
// order, which of two colliding keys survived would differ run to run, and a
// corpus that differs run to run cannot be content-addressed.
func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (r *Redactor) sentinelHit(s string) bool {
	if len(r.sentinels) == 0 {
		return false
	}
	low := strings.ToLower(s)
	for _, sent := range r.sentinels {
		if strings.Contains(low, sent) {
			return true
		}
	}
	return false
}

// apply runs one rule over s, honouring the no-split-a-marker invariant and
// counting what it replaced.
func apply(s string, rule Rule, tally Tally) string {
	spans := rule.Detector.Find(s)
	if len(spans) == 0 {
		return s
	}
	marks := markerRe.FindAllStringIndex(s, -1)
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		if sp.Start < last || sp.End > len(s) || sp.Start >= sp.End {
			continue // a detector that returns overlap or nonsense loses the span
		}
		if splitsAMarker(sp, marks) {
			continue
		}
		b.WriteString(s[last:sp.Start])
		b.WriteString(sp.Keep)
		b.WriteString(Mark(rule.Category))
		b.WriteString(sp.Tail)
		last = sp.End
		tally[rule.Category]++
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// splitsAMarker reports whether sp would cut a marker in half. A span that
// CONTAINS a marker whole is fine — that is claude-local-md swallowing a
// block in which personal already redacted something. A span that overlaps a
// marker without containing it is not: it would either re-wrap a value that
// is already a marker (env-secret's value class can reach ⟦redacted:) or leave
// a severed bracket in published bytes.
func splitsAMarker(sp Span, marks [][]int) bool {
	for _, m := range marks {
		if sp.End <= m[0] || sp.Start >= m[1] {
			continue // disjoint
		}
		if sp.Start <= m[0] && m[1] <= sp.End {
			continue // contained whole
		}
		return true
	}
	return false
}

// resolve sorts spans into the order Detector promises — ascending, non-
// overlapping. Overlapping spans that both replace their whole match are
// UNIONED (redacting more is always the safe direction); where a Keep or Tail
// is involved the union would strand a label, so the earlier span wins.
func resolve(spans []Span) []Span {
	if len(spans) < 2 {
		return spans
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].Start != spans[j].Start {
			return spans[i].Start < spans[j].Start
		}
		return spans[i].End > spans[j].End
	})
	out := spans[:0:0]
	for _, sp := range spans {
		if len(out) == 0 {
			out = append(out, sp)
			continue
		}
		prev := &out[len(out)-1]
		if sp.Start >= prev.End {
			out = append(out, sp)
			continue
		}
		if prev.Keep == "" && prev.Tail == "" && sp.Keep == "" && sp.Tail == "" && sp.End > prev.End {
			prev.End = sp.End
		}
	}
	return out
}
