package redact

import (
	"regexp"
	"strings"
)

// reRule is one regexp plus how to turn its match into a Span. span may be
// nil, which means "replace the whole match, keep nothing".
type reRule struct {
	re   *regexp.Regexp
	span func(s string, m []int) (Span, bool)
}

// reDetector is the adapter that lets a plain regexp satisfy Detector. Most
// of §6.2 is expressible this way; the three that are not live in
// authHeader, envSecret, entropy and localMD.
type reDetector []reRule

func (d reDetector) Find(s string) []Span {
	var out []Span
	for _, r := range d {
		for _, m := range r.re.FindAllStringSubmatchIndex(s, -1) {
			sp := Span{Start: m[0], End: m[1]}
			if r.span != nil {
				var ok bool
				if sp, ok = r.span(s, m); !ok {
					continue
				}
			}
			out = append(out, sp)
		}
	}
	return resolve(out)
}

func mustRE(pat string) *regexp.Regexp { return regexp.MustCompile(pat) }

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
	{re: mustRE(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`)},
	{re: mustRE(`\bAGE-SECRET-KEY-1[A-Z0-9]{8,}`)},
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
	{re: mustRE(`(data:[a-z0-9.+/-]+;base64,)?` + b64Class + `{512}` + b64Class + `{512}` + b64Class + `*`)},
}

// §6.2 #4 — api-key. Known formats, each with a length floor that keeps the
// prefix alone from matching: Anthropic, Stripe, Stripe webhook, GitHub
// (classic and fine-grained), Slack, AWS.
var apiKey = reDetector{
	{re: mustRE(`\bsk-ant-[A-Za-z0-9_-]{8,}`)},
	{re: mustRE(`\b(sk|rk|pk)_(live|test)_[A-Za-z0-9]{8,}`)},
	{re: mustRE(`\bwhsec_[A-Za-z0-9]{8,}`)},
	{re: mustRE(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`)},
	{re: mustRE(`\bgithub_pat_[A-Za-z0-9_]{20,}`)},
	{re: mustRE(`\bxox[a-z]-[A-Za-z0-9-]{10,}`)},
	{re: mustRE(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`)},
}

// §6.2 #5 — jwt. The three-segment signed bearer shape.
var jwt = reDetector{
	{re: mustRE(`\beyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\b`)},
}

// §6.2 #6 — url-token. The parameter NAME is kept, because `?token=` tells a
// reader what happened and the value is the only part that is a credential.
// The value class excludes ⟦, so a marker can never be re-wrapped.
var urlTokenRe = mustRE(`(?i)([#?&](token|secret|key|auth|access_token|invite)=)[A-Za-z0-9._~%-]{6,}`)

var urlToken = reDetector{{
	re: urlTokenRe,
	span: func(s string, m []int) (Span, bool) {
		return Span{Start: m[0], End: m[1], Keep: group(s, m, 1)}, true
	},
}}

// §6.2 #7 — email. Addresses stay out of the public ledger (§6.1's rule for
// contributors, applied to prompt text).
var email = reDetector{
	{re: mustRE(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)},
}

// §6.2 #8 — auth-header. HAND-WRITTEN, because the rule is "an Authorization
// value that is not merely the scheme word", and RE2 has no (?!…). The regexp
// finds the shape; the scanner rejects a match whose value group is exactly
// Bearer/Basic/token. Without the rejection, `Authorization: Bearer` with no
// value redacts the word Bearer and, worse, RE2 would happily re-match the
// word Bearer left behind by a previous pass.
type authHeader struct{}

var authHeaderRe = mustRE(`(?i)((Authorization|X-Api-Key|X-Auth-Token)["']?\s*[:=]\s*["']?(Bearer\s+|Basic\s+|token\s+)?)([A-Za-z0-9._~+/=-]{6,})`)

// bareSchemes are the values that are not values. Compared case-insensitively
// because the regexp that found them was.
var bareSchemes = []string{"bearer", "basic", "token"}

func (authHeader) Find(s string) []Span {
	var out []Span
	for _, m := range authHeaderRe.FindAllStringSubmatchIndex(s, -1) {
		val := strings.ToLower(group(s, m, 4))
		bare := false
		for _, w := range bareSchemes {
			if val == w {
				bare = true
				break
			}
		}
		if bare {
			continue
		}
		out = append(out, Span{Start: m[0], End: m[1], Keep: group(s, m, 1)})
	}
	return resolve(out)
}

// §6.2 #9 — env-secret. HAND-WRITTEN wrapper around a regexp, because the
// rule the plan states ends in `\2` — the value must be closed by the SAME
// quote that opened it — and RE2 has no backreferences. The regexp below is
// that rule with its final `\2` removed; this scanner supplies it by
// comparing the captured quote to the byte after the value, and DROPS the
// match when they differ, exactly as the backreference would have failed.
//
// The value class also excludes `⟦`, exactly as kv-secret's does and for
// exactly the same reason. This is the ONE rule in the chain whose value
// class is NEGATED, so without the exclusion it is the one rule that can
// reach into `⟦redacted: …` — which is what the previous build wrote — and
// re-wrap it. With the exclusion it stops cleanly AT a marker instead, so
// `TOKEN=fixturefixture⟦redacted: personal⟧` still redacts the part of the
// value the personal rule did not take. The plan states the exclusion only
// for kv-secret; the fixed-point contract needs it here too.
//
// Groups: 1 = variable name, 2 = the secret-ish suffix it ended with, 3 = the
// opening quote (possibly empty).
type envSecret struct{}

var envSecretRe = mustRE(`\b([A-Z][A-Z0-9_]*(TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIALS?|APIKEY|API_KEY|PRIVATE_KEY|KEY))=(["']?)[^\s"'` + markOpen + `]{6,}`)

func (envSecret) Find(s string) []Span {
	var out []Span
	for _, m := range envSecretRe.FindAllStringSubmatchIndex(s, -1) {
		name := group(s, m, 1)
		quote := group(s, m, 3)
		end := m[1]
		keep, tail := name+"=", ""
		if quote != "" {
			if end >= len(s) || s[end] != quote[0] {
				continue // the `\2` RE2 cannot write: no closing quote, no match
			}
			end++
			keep += quote
			tail = quote
		}
		out = append(out, Span{Start: m[0], End: end, Keep: keep, Tail: tail})
	}
	return resolve(out)
}

// §6.2 #10 — kv-secret. Password/token/secret/credential fields in structured
// output. The field NAME and both quotes survive so the shape still parses as
// JSON; only the value goes. The `⟦` exclusion in the value class is what
// makes re-redaction a fixed point: a value that is already a marker cannot
// be wrapped a second time.
var kvSecret = reDetector{{
	re: mustRE(`(?i)("(password|token|secret|credential|api_key|admin_token)"\s*:\s*")([^"⟦]{6,})(")`),
	span: func(s string, m []int) (Span, bool) {
		return Span{Start: m[0], End: m[1], Keep: group(s, m, 1), Tail: group(s, m, 4)}, true
	},
}}
