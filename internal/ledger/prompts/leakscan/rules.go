package leakscan

import (
	"regexp"
	"strings"
)

// The rule set is a deliberately looser SUPERSET of the redactor's, and each
// widening is written down here against the redactor floor it beats. The
// asymmetry is the design: a false positive costs one build, a false negative
// is public forever and the ledger has no delete verb.
//
// Nothing in this file was written by reading the redactor's source. The rules
// come from the spec's §6.2 category list and this plan's ruling 7, so a
// mistake in one implementation does not reproduce in the other.

const markerOpen = "⟦redacted"

// reMarker matches the redactor's marker EXACTLY — "⟦redacted: " with one
// space, then a category, then "⟧". Anything marker-shaped that this misses is
// reported rather than blanked; see blankMarkers.
var reMarker = regexp.MustCompile(`⟦redacted: ([^⟧]{0,64})⟧`)

type finding struct{ rule, text string }

type patternRule struct {
	name string
	re   *regexp.Regexp
	// reject drops a match after the fact. RE2 has no lookahead, and exactly
	// one rule needs one — see reAuthHeader.
	reject func(value string) bool
}

var patternRules = []patternRule{
	{
		// WIDER: the redactor matches -----BEGIN [A-Z ]*PRIVATE KEY-----. This
		// matches ANY -----BEGIN line — certificates, CSRs, PGP blocks, and the
		// key formats nobody added a rule for yet.
		name: "pem",
		re:   regexp.MustCompile(`-----BEGIN[^\n]*`),
	},
	{
		// WIDER: no TLD anchor. The redactor requires \.[A-Za-z]{2,}\b, so an
		// intranet address (user@mailhost) or a trailing-dot form slips past it.
		// The domain must still START with an alphanumeric, because no address's
		// does not — and without that, every systemd template unit in this repo's
		// prompts (`carlos-app@.service`) is a refusal.
		name: "email",
		re:   regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9][A-Za-z0-9.\-]*`),
	},
	{
		// WIDER: every known key prefix with NO length floor and NO word-boundary
		// anchor. The redactor spells these as \bsk-ant-…{8,}, \bghp_…{20,} and
		// \b(AKIA|ASIA)[A-Z0-9]{16}\b; each floor and each \b is a place a
		// real-but-oddly-sized credential walks through. A 21-character
		// AKIA-shaped id has no boundary after its sixteenth character at all.
		//
		// AKIA/ASIA keep a short floor for one reason: "ASIA" is an English word
		// in a shouty heading, and 8 trailing base32-ish characters is still half
		// the redactor's 16 and unanchored at both ends.
		//
		// One trailing character is required — not eight, not twenty, one. A
		// prefix with nothing after it is prose about the format, which is what
		// this repo's own §6.2 docs are full of, and it is not a credential.
		name: "api-key-prefix",
		re: regexp.MustCompile(`(?:sk-ant-|sk_live_|sk_test_|rk_live_|rk_test_|pk_live_|pk_test_|whsec_|ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|xox[a-z]-|AGE-SECRET-KEY-1)[A-Za-z0-9_\-]+` +
			`|(?:AKIA|ASIA)[A-Z0-9]{8,}`),
	},
	{
		// WIDER: segments of 4 rather than 6, and no trailing \b.
		name: "jwt",
		re:   regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{4,}\.[A-Za-z0-9_\-]{4,}\.?`),
	},
	{
		// WIDER, and this is blind-spot #4: the redactor's rule is
		// \b[A-Z][A-Z0-9_]*(TOKEN|SECRET|…)=, which needs at least one character
		// BEFORE the keyword — so a bare `TOKEN=…` or `KEY=…` never matches it.
		// Here the keyword may stand alone and the comparison is
		// case-insensitive.
		//
		// The separator stays `=` with no surrounding space, because that is what
		// an environment assignment IS. Accepting `:` or ` = ` instead turns
		// ordinary English — "the deeper credentials: shipping still requires",
		// "cache key = request URL" — into build failures, measured on this
		// repo's own docs. The colon-separated forms have their own rules:
		// kv-secret for structured output, auth-header for headers.
		name: "env-secret",
		re:   regexp.MustCompile(`(?i)\b(?:TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIALS?|APIKEY|API_KEY|PRIVATE_KEY|KEY)=["']?([^\s"']{6,})`),
	},
	{
		// WIDER: value floor 4 rather than 6.
		name: "url-token",
		re:   regexp.MustCompile(`(?i)[#?&](?:token|secret|key|auth|access_token|invite)=([^\s&"']{4,})`),
	},
	{
		// WIDER: value floor 4 rather than 6, and the value class is not narrowed
		// to exclude the marker character — a marker inside a kv value is blanked
		// before this runs, so it cannot reach here anyway.
		name: "kv-secret",
		re:   regexp.MustCompile(`(?i)"(?:password|token|secret|credential|api_key|admin_token)"\s*:\s*"([^"]{4,})"`),
	},
	{
		// WIDER: value floor 4 rather than 6.
		//
		// The one place this scanner must AGREE with the redactor: a correctly
		// redacted header reads `Authorization: Bearer ⟦redacted: auth-header⟧`,
		// which blanks to `Authorization: Bearer ` — and a rule that accepted a
		// bare scheme word as a value would fail every build that ever redacted a
		// header. The agreement is forced by marker blanking, not copied.
		name: "auth-header",
		re:   regexp.MustCompile(`(?i)\b(?:authorization|x-api-key|x-auth-token)["']?\s*[:=]\s*["']?(?:bearer\s+|basic\s+|token\s+)?([^\s"']{4,})`),
		reject: func(v string) bool {
			switch strings.ToLower(v) {
			case "bearer", "basic", "token":
				return true
			}
			return false
		},
	},
}

// literalFindings is the class no pattern rule can be trusted with: the
// contributor's personal entries, the CLAUDE.local.md sentinels and the
// crown-jewel terms, matched as exact substrings, case-insensitively.
//
// This is blind-spot #3. A personal entry containing a regex metacharacter
// compiles into a pattern that cannot match its own text — Eleven's leak,
// three times. A substring check has nothing to compile and therefore nothing
// to get wrong.
//
// Empty and whitespace-only entries are skipped: an empty literal matches
// every file, which is not a fail-closed scanner but a broken one.
func literalFindings(cfg Config, s string) []finding {
	var out []finding
	// One lowering site, then one fold: matching is case-insensitive because the
	// personal budget is (§6.3), and invisible-blind because a zero-width space
	// pasted into the middle of a name defeats substring matching exactly as it
	// defeats a prefix rule.
	low := strings.ToLower(s)
	lowStripped := stripInvisible(low)
	for _, group := range []struct {
		rule string
		list []string
	}{
		{"literal", cfg.Literals},
		{"sentinel", cfg.Sentinels},
	} {
		for _, lit := range group.list {
			if strings.TrimSpace(lit) == "" {
				continue
			}
			l := strings.ToLower(stripInvisible(lit))
			if strings.Contains(low, l) || strings.Contains(lowStripped, l) {
				out = append(out, finding{group.rule, lit})
			}
		}
	}
	return out
}

// allFindings runs every rule over a string, and then over the same string with
// invisible formatting characters removed.
//
// The second pass is blind-spot #6: a U+200B inside `sk-ant-` breaks every
// byte-matching prefix rule in both implementations, and folding it away costs
// one pass over the string. Full NFKC normalisation would catch more — the
// compatibility forms, the fullwidth Latin block — but it needs
// golang.org/x/text, and this plan takes no new module dependency; the
// invisible strip is the part that is reachable from the standard library and
// it covers the attack that has actually been seen in a paste.
func allFindings(cfg Config, s string) []finding {
	out := literalFindings(cfg, s)
	out = append(out, patternFindings(s)...)
	if st := stripInvisible(s); st != s {
		out = append(out, patternFindings(st)...)
	}
	return out
}

func patternFindings(s string) []finding {
	var out []finding
	for _, r := range patternRules {
		for _, m := range r.re.FindAllStringSubmatch(s, -1) {
			text := m[0]
			if len(m) > 1 {
				// The capture is the VALUE; the label around it is not the secret
				// and masking it would only make the excerpt harder to read.
				text = m[1]
			}
			if r.reject != nil && r.reject(text) {
				continue
			}
			out = append(out, finding{r.name, text})
		}
	}
	out = append(out, base64Hits(s)...)
	out = append(out, entropyHits(s)...)
	return out
}
