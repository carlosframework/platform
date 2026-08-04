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
//   - No rule may SPLIT a marker. A span that contains a marker whole
//     swallows it, so a structural rule can still replace a runbook in one
//     go; a span that straddles one is CLIPPED to the material either side,
//     so a rule that ran up to a marker still redacts what it matched. A
//     label-anchored value goes further and treats a whole marker as an
//     opaque atom, so a marker dropped mid-value by an earlier rule cannot
//     stop the later one reaching its closing quote. Together these make
//     idempotency structural rather than a property each of thirteen regexes
//     has to remember to have.
package redact

import (
	"encoding/json"
	"fmt"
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

// markerHead is everything before a marker's category name.
const markerHead = markOpen + markLabel

// knownCategory is the marker vocabulary as a set. A ⟦redacted: sk-ant-…⟧
// shape is NOT a marker: it is material wearing a costume, and the chain
// redacts straight through it.
var knownCategory = func() map[string]bool {
	m := make(map[string]bool, len(categories))
	for _, c := range categories {
		m[string(c)] = true
	}
	return m
}()

// markerPat is the same vocabulary as a regexp fragment, for the label
// scanners that have to tolerate a marker INSIDE a variable name. It and
// knownCategory are generated from the one `categories` slice, so there is
// exactly one definition of what a marker is.
var markerPat = func() string {
	names := make([]string, len(categories))
	for i, c := range categories {
		names[i] = regexp.QuoteMeta(string(c))
	}
	return "(?:" + markOpen + markLabel + "(?:" + strings.Join(names, "|") + ")" + markClose + ")"
}()

// markerAt returns the byte length of a marker beginning exactly at s[i:], or
// 0. It is the primitive behind BOTH halves of the marker contract: markers
// are found with it, and the label-anchored value scanners consume them with
// it as opaque atoms.
func markerAt(s string, i int) int {
	if !strings.HasPrefix(s[i:], markerHead) {
		return 0
	}
	rest := s[i+len(markerHead):]
	j := strings.Index(rest, markClose)
	if j < 0 || !knownCategory[rest[:j]] {
		return 0
	}
	return len(markerHead) + j + len(markClose)
}

// findMarkers returns every marker range in s, ascending and disjoint.
func findMarkers(s string) [][2]int {
	var out [][2]int
	for i := 0; i < len(s); {
		if n := markerAt(s, i); n > 0 {
			out = append(out, [2]int{i, i + n})
			i += n
			continue
		}
		i++
	}
	return out
}

// maskByte is what a marker looks like to a detector that has no business
// reading one. Markers are replaced by an equal number of NUL bytes before a
// non-marker-aware detector sees the text, so offsets stay exactly aligned
// while the marker's LETTERS disappear.
//
// This is not belt-and-braces for the no-split invariant; it fixes a distinct
// bug. A personal PATTERN can anchor on a marker's own letters — `/n.{0,4}/`
// finds the `n` in `⟦redacted: personal⟧` — and then run past the marker into
// real material. Clipping that span to the material either side redacts a
// little more of the text on EVERY rebuild, so the published bytes never
// settle: measured at one extra marker per pass, counts [1 1 1 1 0]. That
// breaks this package's first invariant, and §5.2 re-passes the retained
// corpus on every build, so it breaks it in production rather than in theory.
//
// NUL is the placeholder because it is in no detector's character class, it
// is not a base64, hex, identifier or URL byte, and it cannot appear in the
// JSON-decoded strings this package is handed.
const maskByte = 0x00

// maskMarkers replaces every marker's bytes with maskByte, preserving length.
func maskMarkers(s string, marks [][2]int) string {
	if len(marks) == 0 {
		return s
	}
	b := []byte(s)
	for _, m := range marks {
		for i := m[0]; i < m[1]; i++ {
			b[i] = maskByte
		}
	}
	return string(b)
}

// markerAware is implemented by the detectors that MUST see real markers: the
// label-anchored scanners, which treat a whole marker as an opaque value atom
// and would otherwise mistake the mask for material. Every other detector —
// including any added later, which is the point of defaulting this way — is
// handed the masked view and cannot anchor on a marker's letters.
type markerAware interface{ markerAware() }

// minValueBytes is how many NON-MARKER bytes a label-anchored value must have
// before its rule will claim it. It is Eleven's `{6,}` floor, restated in
// terms of material rather than characters — which is what stops
// `TOKEN="⟦redacted: env-secret⟧"` from being re-wrapped on the next build
// while still letting `TOKEN="abcdef⟦redacted: personal⟧"` be claimed whole.
const minValueBytes = 6

// scanValue advances from i over a label-anchored value, treating a WHOLE
// marker as one opaque atom and every other in-class byte as material. It
// returns the end offset and the material — the bytes that actually have to
// be redacted.
//
// This is the fix for the leak that a marker anywhere inside a credential
// value used to cause. When the value class merely excluded `⟦`, a marker
// dropped in the middle of a value — by the personal budget, or by an earlier
// mechanical rule — stopped the scan dead, the rule could never reach its
// closing quote, and the 10-to-24 residual bytes either side of the marker
// published. Below leakscan's floors, and a fixed point: forever.
func scanValue(s string, i int, in func(byte) bool) (end int, material string, markers int) {
	var b strings.Builder
	for i < len(s) {
		if n := markerAt(s, i); n > 0 {
			i += n
			markers++
			continue
		}
		if !in(s[i]) {
			break
		}
		b.WriteByte(s[i])
		i++
	}
	return i, b.String(), markers
}

// valueQualifies is Eleven's `{6,}` floor, restated for a value that may
// already contain markers.
//
// With NO marker present the floor is unchanged: fewer than six bytes is not
// a credential, and `{"password":"abc"}` publishes as it always did.
//
// With a marker present the floor drops to ONE byte of material, because the
// marker is proof that the value HAD more content — an earlier rule took it —
// and the residue either side is a fragment of that same credential. Holding
// the six-byte floor there was the last of the leak: `"password":"pfx-` +
// marker left `pfx-` in the corpus forever.
//
// Zero material still never qualifies, and that is what keeps redaction a
// fixed point: `TOKEN="⟦redacted: env-secret⟧"` is a value of nothing but
// marker, so no rule re-wraps it on the next build.
func valueQualifies(material string, markers int) bool {
	if markers > 0 {
		return len(material) > 0
	}
	return len(material) >= minValueBytes
}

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
// It is an INTERFACE, not a *regexp.Regexp, because five of §6.2's eleven
// rules cannot be a regexp at all:
//
//   - high-entropy — two rules built entirely from three lookaheads each, and
//     RE2 has no lookahead. A run scan.
//   - claude-local-md — a lazy body terminated by a lookahead alternation. A
//     line scan.
//   - auth-header, env-secret, kv-secret, url-token — LABEL-ANCHORED. Their
//     values may contain a marker an earlier rule wrote, and a regexp value
//     class can only include `⟦` (and re-wrap last build's marker forever) or
//     exclude it (and strand the material either side of it in the corpus
//     forever). Both fail; see labelled and scanValue for the third option.
//     env-secret additionally ends in a backreference RE2 cannot write.
//
// The rest are regexp adapters.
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
		Rule{AuthHeader, authHeader},       // 8
		Rule{EnvSecret, envSecret},         // 9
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

// MinSentinelLen is the shortest phrase that may be a CLAUDE.local.md
// sentinel. A sentinel blanks the WHOLE string that contains it, so a short
// one is not a safety net, it is a corpus-wide delete: "the" would withhold
// every session on the machine and the tool would report it as a successful
// build.
const MinSentinelLen = 8

// New builds a redactor from a contributor's personal budget and their
// CLAUDE.local.md sentinel phrases. It is the package's validation gate, and
// it ERRORS rather than building a redactor that would fail SILENTLY:
//
//   - a personal entry that matches inside one of the label keywords the rest
//     of the chain reads (see labelKeywords) — it would redact part of a
//     label and disarm the rule that owns the value, while reporting a
//     successful personal redaction;
//   - a sentinel that is too short, or that occurs inside a redaction marker — `redacted` is the
//
// obvious one, and it would blank every string the chain had already
// redacted anything in, which is most of a corpus. Both are silent
// catastrophes at build time and loud ones here.
func New(personal PersonalBudget, sentinels []string) (*Redactor, error) {
	for _, e := range personal.Entries {
		if err := checkPersonalEntry(e); err != nil {
			return nil, err
		}
	}
	r := &Redactor{rules: Chain(PersonalRules(personal))}
	for _, raw := range sentinels {
		s := strings.TrimSpace(raw)
		if len(s) < MinSentinelLen {
			return nil, fmt.Errorf("redact: sentinel %q is %d bytes: a sentinel blanks every string containing it, so the minimum is %d", raw, len(s), MinSentinelLen)
		}
		low := strings.ToLower(s)
		for _, c := range categories {
			if strings.Contains(strings.ToLower(Mark(c)), low) {
				return nil, fmt.Errorf("redact: sentinel %q occurs inside the marker %s: it would blank every string this chain has already redacted", raw, Mark(c))
			}
		}
		r.sentinels = append(r.sentinels, low)
	}
	return r, nil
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

// UnwalkableMsg is the panic Walk raises on a container it does not know how
// to redact. It is a panic rather than a silent pass-through because the
// alternative fails OPEN: a caller that hands Walk a []byte, a struct or a
// map[string][]string would get its own value back unredacted and publish it,
// and nothing in the build would say so. Over-withholding is recoverable;
// publication is not (§6).
const UnwalkableMsg = "redact: Walk cannot redact %T — every published value must pass the chain, " +
	"so an unrecognised container fails closed rather than publishing unwalked. " +
	"Add an explicit case here, or convert it to a walkable shape first."

// Walk redacts recursively over decoded JSON, INCLUDING object keys — tool
// output serialises hostname→stats maps and the like, and a key is content.
// []string and map[string]string are handled explicitly because they are not
// JSON shapes but Go ones: transcript.Turn.Tools is a []string, and it is
// published.
//
// Input is never mutated. Two keys that redact to the same marker collapse
// into one entry: the corpus is a record, not a reconstruction. Anything not
// listed panics — see UnwalkableMsg.
func (r *Redactor) Walk(v any, tally Tally) any {
	switch t := v.(type) {
	case nil:
		return nil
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
	case []string:
		out := make([]string, len(t))
		for i, e := range t {
			out[i] = r.String(e, tally)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(t))
		for _, k := range sortedKeys(t) {
			out[r.String(k, tally)] = r.String(t[k], tally)
		}
		return out
	case bool, float32, float64,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		json.Number:
		// Scalars carry no text to redact. json.Number is listed because a
		// decoder in UseNumber mode produces it for every number, and it is
		// digits by construction.
		return v
	default:
		panic(fmt.Sprintf(UnwalkableMsg, v))
	}
}

// sortedKeys makes key-collision resolution deterministic: with random map
// order, which of two colliding keys survived would differ run to run, and a
// corpus that differs run to run cannot be content-addressed.
func sortedKeys[V any](m map[string]V) []string {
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

// apply runs one rule over s, honouring the marker invariant and counting
// what it replaced.
func apply(s string, rule Rule, tally Tally) string {
	marks := findMarkers(s)
	probe := s
	if _, ok := rule.Detector.(markerAware); !ok {
		probe = maskMarkers(s, marks)
	}
	spans := rule.Detector.Find(probe)
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	wrote := false
	for _, sp := range spans {
		if sp.Start < last || sp.End > len(s) || sp.Start >= sp.End {
			panic(fmt.Sprintf(DetectorContractMsg, rule.Category, sp.Start, sp.End, last, len(s)))
		}
		for _, piece := range clipToMarkers(sp, marks) {
			if piece.Start < last || piece.Start >= piece.End {
				continue
			}
			b.WriteString(s[last:piece.Start])
			b.WriteString(piece.Keep)
			b.WriteString(Mark(rule.Category))
			b.WriteString(piece.Tail)
			last = piece.End
			wrote = true
			tally[rule.Category]++
		}
	}
	if !wrote {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// clipToMarkers resolves a span against the markers already in the text. The
// invariant is that no rule may SPLIT a marker, and there are three ways to
// honour it:
//
//   - A span that touches no marker, or CONTAINS every marker it touches
//     whole, applies as-is. That is claude-local-md swallowing a runbook in
//     which the personal budget already redacted something, and it is why one
//     marker can still replace a whole block.
//   - A span that STRADDLES a marker and keeps a label cannot be clipped
//     without stranding the label from its value, so it is dropped. After the
//     label scanners learned to treat markers as value atoms this is close to
//     unreachable; it stays as the conservative floor.
//   - A span that straddles a marker and keeps nothing is CLIPPED into the
//     pieces either side. Dropping it instead was a fail-open bug: an
//     api-key, jwt, email or personal-pattern match that ran up to a marker
//     used to publish every byte it had matched.
func clipToMarkers(sp Span, marks [][2]int) []Span {
	var straddling [][2]int
	for _, m := range marks {
		if sp.End <= m[0] || sp.Start >= m[1] {
			continue // disjoint
		}
		if sp.Start <= m[0] && m[1] <= sp.End {
			continue // contained whole: swallowed with the rest of the span
		}
		straddling = append(straddling, m)
	}
	if len(straddling) == 0 {
		return []Span{sp}
	}
	if sp.Keep != "" || sp.Tail != "" {
		return nil
	}
	var out []Span
	cur := sp.Start
	for _, m := range straddling { // ascending, from findMarkers
		if m[0] > cur {
			end := m[0]
			if end > sp.End {
				end = sp.End
			}
			out = append(out, Span{Start: cur, End: end})
		}
		if m[1] > cur {
			cur = m[1]
		}
	}
	if cur < sp.End {
		out = append(out, Span{Start: cur, End: sp.End})
	}
	return out
}

// DetectorContractMsg is the panic apply raises when a Detector breaks its
// contract — ascending, disjoint, in-range, non-empty spans. It panics rather
// than skipping the span, because skipping is a SILENT drop and a dropped
// span publishes the material it covered. This is the real guard; the label
// scanners hold to the contract by construction and
// TestEveryLabelScannerEmitsDisjointSpans is what proves they do, including
// on malformed structured output.
const DetectorContractMsg = "redact: the %s detector returned a span (%d-%d) that is out of order, " +
	"empty, or past the end of the input (previous span ended at %d, input is %d bytes). " +
	"Skipping it would silently publish the material it covers."

// resolve sorts a detector's own spans into the order Detector promises —
// ascending, disjoint. Overlapping spans are UNIONED, because redacting more
// is always the safe direction and a half-redacted token is the one outcome
// worse than either. Only whole-match detectors call it; the label scanners
// emit ordered spans directly, because a union of two labelled spans would
// strand a label from its value.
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
		if sp.End > prev.End {
			prev.End = sp.End
		}
	}
	return out
}
