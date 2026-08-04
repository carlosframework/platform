package redact

import (
	"strings"
	"testing"
)

// Every category gets a positive and a negative fixture. The negative half is
// the half that keeps the corpus worth reading: §6.2's bar is CREDENTIALS
// ONLY, so a rule that eats hostnames, commit hashes or ops narrative has
// failed just as surely as one that misses a key.

// wantRedacted asserts that each positive input produces at least one
// redaction of c, and that each negative input produces NO redaction at all —
// not merely none of c, because an over-eager neighbour is the same bug.
func wantRedacted(t *testing.T, c Category, positive, negative []string) {
	t.Helper()
	r := testRedactor(t)
	for _, s := range positive {
		tally := Tally{}
		got := r.String(s, tally)
		if tally[c] == 0 {
			t.Errorf("%s positive: %q\n  got %q, tally %v — wanted a %s redaction", c, s, got, tally, c)
		}
	}
	for _, s := range negative {
		tally := Tally{}
		got := r.String(s, tally)
		if len(tally) != 0 {
			t.Errorf("%s negative: %q\n  got %q, tally %v — wanted nothing redacted", c, s, got, tally)
		}
	}
}

func TestRedactsPersonal(t *testing.T) {
	wantRedacted(t, Personal,
		[]string{
			"the fixture-personal-phrase came up again",
			"see /srv/fixture+data/ for the copy",
			"ticket fixture-pattern-4471 reopened",
		},
		[]string{
			"the fixture pattern was discussed at length",
			"srv holds the copy",
		})
}

func TestRedactsClaudeLocalMD(t *testing.T) {
	wantRedacted(t, ClaudeLocalMD,
		[]string{
			"Contents of /home/fixture/CLAUDE.local.md (local runbook):\nrotate FIXTURE-RUNBOOK-STEP monthly",
			"contents of ./CLAUDE.local.md\nthe local one",
		},
		[]string{
			"Contents of /home/fixture/CLAUDE.md (project instructions):\nplain project instructions, committed and public",
			"the runbook lives in a gitignored file",
		})
}

func TestRedactsPrivateKey(t *testing.T) {
	wantRedacted(t, PrivateKey,
		[]string{
			"-----BEGIN OPENSSH PRIVATE KEY-----\nRklYVFVSRQ\n-----END OPENSSH PRIVATE KEY-----",
			"-----BEGIN RSA PRIVATE KEY-----\nRklYVFVSRQ", // unterminated: runs to end of text
			"age key AGE-SECRET-KEY-1FIXTUREFIXTURE stored offline",
		},
		[]string{
			"-----BEGIN PUBLIC KEY-----\nRklYVFVSRQ\n-----END PUBLIC KEY-----",
			"recipient age1fixturefixture is fine to publish",
		})
}

func TestRedactsBinaryPayload(t *testing.T) {
	long := strings.Repeat("FIXTUREfixture0123", 58) // 1044 chars
	wantRedacted(t, BinaryPayload,
		[]string{
			long,
			"data:image/png;base64," + long,
		},
		[]string{
			// 200 chars of base64 charset: under the floor, and no uppercase,
			// so the entropy backstop leaves it alone too.
			strings.Repeat("fixture0", 25),
		})
}

func TestRedactsAPIKey(t *testing.T) {
	wantRedacted(t, APIKey,
		[]string{
			"sk-ant-fixture-AAAA1111bbbb2222",
			"sk_live_FIXTUREFIXTURE00",
			"pk_test_FIXTUREFIXTURE11",
			"whsec_FIXTUREFIXTURE00",
			"ghp_FIXTUREFIXTUREFIXTUREFIXTURE00",
			"github_pat_FIXTUREFIXTUREFIXTURE00",
			"xoxb-FIXTURE-FIXTURE-0000",
			"AKIAFIXTUREFIXTURE00",
			"ASIAFIXTUREFIXTURE11",
		},
		[]string{
			"the prefix sk-ant- means anthropic",
			"AKIASHORT is not a key id",
			"ghp_short",
			"an xoxb- token would be slack's",
		})
}

func TestRedactsJWT(t *testing.T) {
	wantRedacted(t, JWT,
		[]string{"eyJhbGciOiJub25lIn0.eyJmaXh0dXJlIjp0cnVlfQ.FIXTUREFIXTURE"},
		[]string{
			"eyJhbGciOiJub25lIn0.short.x",
			"the header decodes to eyJ plus base64",
		})
}

func TestRedactsURLToken(t *testing.T) {
	wantRedacted(t, URLToken,
		[]string{
			"https://example.invalid/x?token=FIXTUREFIXTURE00",
			"https://example.invalid/x#access_token=FIXTUREFIXTURE00",
			"https://example.invalid/x?a=1&invite=FIXTUREFIXTURE00",
		},
		[]string{
			"https://example.invalid/x?page=2&sort=name",
			"https://box.example.invalid/health",
		})
}

// TestURLTokenPreservesTheParamName: the parameter name is what tells a
// reader of the corpus what was redacted, so it stays.
func TestURLTokenPreservesTheParamName(t *testing.T) {
	r := testRedactor(t)
	got := r.String("open https://example.invalid/x?token=FIXTUREFIXTURE00 now", Tally{})
	want := "open https://example.invalid/x?token=" + Mark(URLToken) + " now"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRedactsEmail(t *testing.T) {
	wantRedacted(t, Email,
		[]string{
			"mail fixture.person@example.invalid about it",
			"fixture+tag@sub.example.invalid",
		},
		[]string{
			"ping @fixture on chat",
			"the box is box.example.invalid and stays", // §6.2: hostnames stay
		})
}

func TestRedactsAuthHeader(t *testing.T) {
	wantRedacted(t, AuthHeader,
		[]string{
			`curl -H "Authorization: Bearer FIXTUREFIXTUREFIXTURE00"`,
			`{"Authorization":"Basic RklYVFVSRUZJWFRVUkU="}`,
			"X-Api-Key: FIXTUREFIXTURE00",
			"X-Auth-Token = FIXTUREFIXTURE00",
		},
		[]string{
			"the Authorization model is documented in the spec",
			"X-Api-Key is the header name",
		})
}

// TestAuthHeaderDoesNotRedactABareSchemeWord is the negative lookahead RE2
// cannot write, made a post-filter: `Authorization: Bearer` with no value
// must come out unchanged, or the chain would publish a marker where there
// was never a secret AND would re-eat the scheme word on the next pass.
func TestAuthHeaderDoesNotRedactABareSchemeWord(t *testing.T) {
	r := testRedactor(t)
	for _, s := range []string{
		"Authorization: Bearer",
		"Authorization: Basic",
		"X-Auth-Token: token",
		"Authorization: Bearer " + Mark(AuthHeader), // an already-redacted header
	} {
		tally := Tally{}
		if got := r.String(s, tally); got != s || len(tally) != 0 {
			t.Errorf("%q → %q (tally %v), want it untouched", s, got, tally)
		}
	}
}

func TestRedactsEnvSecret(t *testing.T) {
	wantRedacted(t, EnvSecret,
		[]string{
			`CARLOS_API_TOKEN="fixturefixture00"`,
			"DB_PASSWORD=fixturefixture00",
			"SIGNING_PRIVATE_KEY='fixturefixture00'",
			"AWS_CREDENTIALS=fixturefixture00",
		},
		[]string{
			"PATH=/usr/local/bin",
			`API_TOKEN="short"`,
			"the TOKEN variable is read at boot",
		})
}

// TestEnvSecretPreservesTheVariableName: the NAME is ops narrative (§6.2
// keeps that) and the value is the credential. Both quotes survive so the
// line still reads as an assignment.
func TestEnvSecretPreservesTheVariableName(t *testing.T) {
	r := testRedactor(t)
	for _, tc := range []struct{ in, want string }{
		{`CARLOS_API_TOKEN="fixturefixture00"`, `CARLOS_API_TOKEN="` + Mark(EnvSecret) + `"`},
		{`DB_PASSWORD=fixturefixture00`, `DB_PASSWORD=` + Mark(EnvSecret)},
		{`X_SECRET='fixturefixture00'`, `X_SECRET='` + Mark(EnvSecret) + `'`},
	} {
		if got := r.String(tc.in, Tally{}); got != tc.want {
			t.Errorf("%q\n got  %q\n want %q", tc.in, got, tc.want)
		}
	}
}

// TestEnvSecretMatchesTheClosingQuote is the `\2` RE2 has no way to express.
// An opening quote with no matching close is not an assignment this rule
// understands, so the match is dropped rather than guessed at.
func TestEnvSecretMatchesTheClosingQuote(t *testing.T) {
	r := testRedactor(t)
	for _, s := range []string{
		`API_TOKEN="fixturefixture00`,  // never closed
		`API_TOKEN="fixturefixture00'`, // closed with the other quote
		`API_TOKEN='fixturefixture00"`, // ditto, mirrored
	} {
		tally := Tally{}
		if got := r.String(s, tally); tally[EnvSecret] != 0 {
			t.Errorf("%q → %q (tally %v), want no env-secret match", s, got, tally)
		}
	}
}

func TestRedactsKVSecret(t *testing.T) {
	wantRedacted(t, KVSecret,
		[]string{
			`{"host":"box.example.invalid","password":"fixturefixture11"}`,
			`{"admin_token": "fixturefixture11"}`,
			`{"API_KEY":"fixturefixture11"}`,
		},
		[]string{
			`{"note":"fixturefixture11"}`,
			`{"password":"short"}`,
			`{"password":"` + Mark(KVSecret) + `"}`, // the ⟦ exclusion
		})
}

// TestKVSecretPreservesTheFieldName: the redacted object must still parse as
// JSON, so the field name and both quotes stay put.
func TestKVSecretPreservesTheFieldName(t *testing.T) {
	r := testRedactor(t)
	in := `{"host":"box.example.invalid","password":"fixturefixture11"}`
	want := `{"host":"box.example.invalid","password":"` + Mark(KVSecret) + `"}`
	if got := r.String(in, Tally{}); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// TestClaudeLocalMDBlockEndsAtNextSection: the block scanner consumes forward
// to the next section header and no further. Eating the rest of the string
// would be safe but useless; stopping early would publish a runbook.
func TestClaudeLocalMDBlockEndsAtNextSection(t *testing.T) {
	r := testRedactor(t)
	in := "before the block\n" +
		"Contents of /home/fixture/CLAUDE.local.md (local runbook):\n" +
		"FIXTURE-RUNBOOK-STEP one\nFIXTURE-RUNBOOK-STEP two\n" +
		"# userEmail\nfixture keeps this line"
	want := "before the block\n" + Mark(ClaudeLocalMD) + "\n# userEmail\nfixture keeps this line"
	tally := Tally{}
	got := r.String(in, tally)
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if tally[ClaudeLocalMD] != 1 {
		t.Errorf("tally = %v, want exactly one claude-local-md", tally)
	}

	// The other two terminators, and end-of-text.
	for _, term := range []string{"# currentDate\ntail", "Contents of /home/fixture/CLAUDE.md\ntail"} {
		out := r.String("Contents of x/CLAUDE.local.md\nFIXTURE-RUNBOOK-STEP\n"+term, Tally{})
		if strings.Contains(out, "FIXTURE-RUNBOOK-STEP") {
			t.Errorf("terminator %q: runbook body survived: %q", term, out)
		}
		if !strings.Contains(out, "tail") {
			t.Errorf("terminator %q: swallowed the following section: %q", term, out)
		}
	}
}

// TestClaudeLocalMDSentinelNukesTheWholeString: a phrase that lives only in
// CLAUDE.local.md surviving the block scanner means the scanner missed a
// variant. The tool fails closed on its own bug — the whole containing string
// goes, annotated, and the chain's counts for it go with the text.
func TestClaudeLocalMDSentinelNukesTheWholeString(t *testing.T) {
	r := testRedactor(t)
	in := "an ordinary sentence that happens to contain FIXTURE-SENTINEL-PHRASE inline"
	tally := Tally{}
	got := r.String(in, tally)
	want := Mark(ClaudeLocalMD) + " (sentinel)"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if len(tally) != 1 || tally[ClaudeLocalMD] != 1 {
		t.Errorf("tally = %v, want exactly one claude-local-md", tally)
	}
	// Negative: no sentinel, no nuke.
	if got := r.String("an ordinary sentence", Tally{}); got != "an ordinary sentence" {
		t.Errorf("sentinel-free string was nuked: %q", got)
	}
}

// TestRedactsSessionWithheld and TestRedactsCrownJewel cover the two
// published categories that have no detector: they are whole-session
// dispositions (§6.3), written by the corpus builder, never by the chain.
// Positive: both are published vocabulary with a marker and a reason.
// Negative: no input can make the chain emit one.
func TestRedactsSessionWithheld(t *testing.T) {
	assertDispositionOnly(t, SessionWithheld)
}

func TestRedactsCrownJewel(t *testing.T) {
	assertDispositionOnly(t, CrownJewel)
}

func assertDispositionOnly(t *testing.T, c Category) {
	t.Helper()
	if Mark(c) == "" || Why[c] == "" {
		t.Fatalf("%s is published vocabulary and needs a marker and a reason", c)
	}
	r := testRedactor(t)
	for _, rule := range r.Rules() {
		if rule.Category == c {
			t.Fatalf("%s must not be a chain rule: it is a whole-session disposition", c)
		}
	}
	tally := Tally{}
	for _, s := range corpus(t) {
		r.String(s, tally)
	}
	if tally[c] != 0 {
		t.Errorf("the chain emitted %d %s markers over the fixture corpus", tally[c], c)
	}
}
