package redact

import (
	"regexp"
	"strings"
)

// reDetector is the adapter that lets plain regexps satisfy Detector: every
// match is replaced whole, and nothing is kept. That covers the six rules of
// §6.2 whose matches ARE the secret — a PEM block, a base64 blob, a key, a
// JWT, an address — and the contributor's personal budget.
//
// The other five rules cannot use it. Four are label-anchored (see labelled)
// and one is a structural block scanner (localMD); high-entropy is a run
// scan. That split is not stylistic: it is where RE2's missing lookahead,
// missing backreference and inability to treat a marker as an atom each bite.
type reDetector []*regexp.Regexp

func (d reDetector) Find(s string) []Span {
	var out []Span
	for _, re := range d {
		for _, m := range re.FindAllStringIndex(s, -1) {
			out = append(out, Span{Start: m[0], End: m[1]})
		}
	}
	return resolve(out)
}

func mustRE(pat string) *regexp.Regexp { return regexp.MustCompile(pat) }

// labelled is the shape four of §6.2's rules share: a LABEL that a regexp can
// find (a JSON field, an HTTP header, a URL parameter, an environment
// variable) followed by a VALUE that only a hand-written scan can read.
//
// The value cannot be part of the regexp, because a value may CONTAIN a
// marker — the personal budget and every earlier rule in the chain write them
// mid-value — and a regexp value class has only two options for `⟦`, both
// wrong. Include it and the rule re-wraps last build's marker forever;
// exclude it and the scan stops dead at the marker, never reaches the closing
// quote, and every byte either side of the marker publishes. scanValue takes
// the third option: a whole marker is one opaque atom, and the ≥6 floor
// applies to the MATERIAL either side of it.
//
// Spans come out strictly ordered and disjoint — a prefix that starts inside
// the previous span's value is skipped — which is what makes resolve's
// overlapping-label panic unreachable.
type labelled struct {
	prefix  *regexp.Regexp
	inValue func(byte) bool
	finish  func(s string, m []int, valEnd int, material string) (Span, bool)
}

// markerAware: a label scanner reads real markers on purpose — see scanValue.
func (labelled) markerAware() {}

func (l labelled) Find(s string) []Span {
	var out []Span
	last := 0
	for _, m := range l.prefix.FindAllStringSubmatchIndex(s, -1) {
		if m[0] < last {
			continue
		}
		valEnd, material, markers := scanValue(s, m[1], l.inValue)
		if !valueQualifies(material, markers) {
			continue
		}
		sp, ok := l.finish(s, m, valEnd, material)
		if !ok || sp.Start < last || sp.Start >= sp.End {
			continue
		}
		out = append(out, sp)
		last = sp.End
	}
	return out
}

// group returns capture group n of a FindStringSubmatchIndex result, or ""
// when the group did not participate.
func group(s string, m []int, n int) string {
	if 2*n+1 >= len(m) || m[2*n] < 0 {
		return ""
	}
	return s[m[2*n]:m[2*n+1]]
}

// §6.2 #2 — private-key. PEM blocks and AGE secret keys. RE2 has no
// lookahead, but a lazy body terminated by a LITERAL alternation is fine, so
// this one ports straight across: an unterminated block runs to end of text
// rather than being missed, which is the fail-closed direction.
var privateKey = reDetector{
	mustRE(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`),
	mustRE(`\bAGE-SECRET-KEY-1[A-Z0-9]{8,}`),
}

// §6.2 #3 — binary-payload. A base64 run long enough that it cannot be
// text-audited for secrets, with its data: URI prefix swallowed along with
// it. Runs third so ONE marker replaces an embedded image rather than the
// entropy rule shredding it into a thousand token-shaped pieces.
//
// The floor is 1024, and it is written as two 512s followed by a free run
// because Go's regexp REFUSES a repeat count above 1000 ("invalid repeat
// count"). That is a fourth RE2 limit this chain runs into, alongside the
// three the plan names; the matched language is identical.
const b64Class = `[A-Za-z0-9+/=\n]`

var binaryPayload = reDetector{
	mustRE(`(data:[a-z0-9.+/-]+;base64,)?` + b64Class + `{512}` + b64Class + `{512}` + b64Class + `*`),
}

// §6.2 #4 — api-key. Known formats, each with a length floor that keeps the
// prefix alone from matching: Anthropic, Stripe, Stripe webhook, GitHub
// (classic and fine-grained), Slack, AWS.
var apiKey = reDetector{
	mustRE(`\bsk-ant-[A-Za-z0-9_-]{8,}`),
	mustRE(`\b(sk|rk|pk)_(live|test)_[A-Za-z0-9]{8,}`),
	mustRE(`\bwhsec_[A-Za-z0-9]{8,}`),
	mustRE(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`),
	mustRE(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	mustRE(`\bxox[a-z]-[A-Za-z0-9-]{10,}`),
	mustRE(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`),
}

// §6.2 #5 — jwt. The three-segment signed bearer shape.
var jwt = reDetector{
	mustRE(`\beyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\b`),
}

// §6.2 #6 — url-token. LABEL-ANCHORED: the parameter NAME is kept, because
// `?token=` tells a reader what happened and the value is the only part that
// is a credential.
var urlToken = labelled{
	prefix:  mustRE(`(?i)[#?&](token|secret|key|auth|access_token|invite)=`),
	inValue: func(b byte) bool { return isAlnum(b) || strings.IndexByte("._~%-", b) >= 0 },
	finish: func(s string, m []int, valEnd int, material string) (Span, bool) {
		return Span{Start: m[0], End: valEnd, Keep: s[m[0]:m[1]]}, true
	},
}

// §6.2 #7 — email. Addresses stay out of the public ledger (§6.1's rule for
// contributors, applied to prompt text).
var email = reDetector{
	mustRE(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`),
}

// §6.2 #8 — auth-header. LABEL-ANCHORED and hand-written, because the rule is
// "an Authorization value that is not merely the scheme word", and RE2 has no
// (?!…). The regexp finds the header and scheme; the scanner reads the value
// and rejects one that is exactly Bearer/Basic/token. Without the rejection,
// `Authorization: Bearer` with no value redacts the word Bearer and then
// re-eats it on every later pass.
var authHeader = labelled{
	prefix:  mustRE(`(?i)(Authorization|X-Api-Key|X-Auth-Token)["']?\s*[:=]\s*["']?(Bearer\s+|Basic\s+|token\s+)?`),
	inValue: func(b byte) bool { return isAlnum(b) || strings.IndexByte("._~+/=-", b) >= 0 },
	finish: func(s string, m []int, valEnd int, material string) (Span, bool) {
		for _, w := range bareSchemes {
			if strings.EqualFold(material, w) {
				return Span{}, false
			}
		}
		return Span{Start: m[0], End: valEnd, Keep: s[m[0]:m[1]]}, true
	},
}

// bareSchemes are the values that are not values.
var bareSchemes = []string{"bearer", "basic", "token"}

// §6.2 #9 — env-secret. LABEL-ANCHORED and hand-written twice over. The rule
// the plan states ends in `\2` — the value must be closed by the SAME quote
// that opened it — and RE2 has no backreferences, so the closing quote is
// checked here and a mismatch drops the match exactly as the backreference
// would have failed.
//
// The NAME is marker-tolerant as well as the value: `ACME_API_TOKEN` with a
// personal budget entry of `acme` becomes `⟦redacted: personal⟧_API_TOKEN`,
// and a plain `[A-Z][A-Z0-9_]*` cannot start on `_`. That missed the rule
// entirely and published the assignment's value. Markers are therefore an
// alternative to a name character, which is also why the name may BEGIN with
// one.
//
// Groups: 1 = variable name (markers and all), 2 = the opening quote.
var envSecretName = `(?:\b[A-Z]|` + markerPat + `)(?:[A-Z0-9_]|` + markerPat + `)*` +
	`(?:TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIALS?|APIKEY|API_KEY|PRIVATE_KEY|KEY)`

var envSecret = labelled{
	prefix:  mustRE(`(` + envSecretName + `)=(["']?)`),
	inValue: func(b byte) bool { return !isSpace(b) && b != '"' && b != '\'' },
	finish: func(s string, m []int, valEnd int, material string) (Span, bool) {
		quote := group(s, m, 2)
		if quote == "" {
			return Span{Start: m[0], End: valEnd, Keep: s[m[0]:m[1]]}, true
		}
		if valEnd >= len(s) || s[valEnd] != quote[0] {
			return Span{}, false // the `\2` RE2 cannot write
		}
		return Span{Start: m[0], End: valEnd + 1, Keep: s[m[0]:m[1]], Tail: quote}, true
	},
}

// §6.2 #10 — kv-secret. LABEL-ANCHORED. Password/token/secret/credential
// fields in structured output; the field NAME and both quotes survive so the
// redacted object still parses as JSON, and only the value goes.
var kvSecret = labelled{
	prefix:  mustRE(`(?i)"(password|token|secret|credential|api_key|admin_token)"\s*:\s*"`),
	inValue: func(b byte) bool { return b != '"' },
	finish: func(s string, m []int, valEnd int, material string) (Span, bool) {
		if valEnd >= len(s) || s[valEnd] != '"' {
			return Span{}, false
		}
		return Span{Start: m[0], End: valEnd + 1, Keep: s[m[0]:m[1]], Tail: `"`}, true
	},
}

func isSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}
