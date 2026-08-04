package redact

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The contract tests are the load-bearing ones in this package. Every other
// test in here describes one rule; these four describe the whole engine, and
// they are the reason the corpus can be published at all:
//
//   - TestRedactionIsIdempotent    — Redact(Redact(x)) == Redact(x) over the
//     whole fixture corpus, because §5.2 re-passes retained redacted material
//     through today's rules on every build.
//   - TestMarkersAreNeverRedacted  — a marker is not material.
//   - TestPlantedSecretsNeverSurvive — §6.5's contract test in the fleet-status
//     tradition: planted secrets of every shape, none in the output bytes.
//   - TestMarkerTextVerbatim       — the published marker and reason text are
//     pinned, not mirrored.

// fixture is one line of testdata/secrets.txt.
type fixture struct {
	Category Category
	Input    string
	Planted  string
	Line     int
}

// loadFixtures reads testdata/secrets.txt. The format is deliberately dumb —
// three pipe-separated fields — so that adding a planted secret is a one-line
// act with nothing to get wrong.
func loadFixtures(t *testing.T) []fixture {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "secrets.txt"))
	if err != nil {
		t.Fatalf("open fixtures: %v", err)
	}
	defer f.Close()

	var out []fixture
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, " | ")
		if len(parts) != 3 {
			t.Fatalf("testdata/secrets.txt:%d: want 3 pipe-separated fields, got %d", n, len(parts))
		}
		out = append(out, fixture{
			Category: Category(strings.TrimSpace(parts[0])),
			Input:    unescape(strings.TrimSpace(parts[1])),
			Planted:  unescape(strings.TrimSpace(parts[2])),
			Line:     n,
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("testdata/secrets.txt has no fixtures")
	}
	return out
}

func unescape(s string) string { return strings.ReplaceAll(s, `\n`, "\n") }

// testPersonal parses testdata/personal.txt the way control.ParsePersonal
// will: non-blank, non-comment lines, classified by ParsePersonalEntry so the
// two agree about what a `/re/` line is.
func testPersonal(t *testing.T) PersonalBudget {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "personal.txt"))
	if err != nil {
		t.Fatalf("open personal: %v", err)
	}
	var p PersonalBudget
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p.Entries = append(p.Entries, ParsePersonalEntry(line))
	}
	if len(p.Entries) == 0 {
		t.Fatal("testdata/personal.txt has no entries")
	}
	return p
}

const testSentinel = "fixture-sentinel-phrase"

func testRedactor(t *testing.T) *Redactor {
	t.Helper()
	r, err := New(testPersonal(t), []string{testSentinel})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

// corpus is every string the contract tests run over: each fixture input,
// all of them joined, and the two raw fixture files themselves.
func corpus(t *testing.T) []string {
	t.Helper()
	fx := loadFixtures(t)
	var all []string
	var joined []string
	for _, f := range fx {
		all = append(all, f.Input)
		joined = append(joined, f.Input)
	}
	all = append(all, strings.Join(joined, "\n"))
	for _, name := range []string{"secrets.txt", "personal.txt"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		all = append(all, string(b))
	}
	return all
}

// TestRedactionIsIdempotent is the fixed-point contract. It matters because a
// build re-passes the RETAINED REDACTED corpus through today's rules every
// time (§5.2): if redaction were not a fixed point, every rebuild would eat
// its own markers and the published counts would climb forever.
func TestRedactionIsIdempotent(t *testing.T) {
	r := testRedactor(t)
	for i, s := range corpus(t) {
		once := r.String(s, Tally{})
		twice := r.String(once, Tally{})
		if once != twice {
			t.Errorf("corpus[%d]: not a fixed point\n once: %q\ntwice: %q", i, once, twice)
		}
		second := Tally{}
		r.String(once, second)
		if len(second) != 0 {
			t.Errorf("corpus[%d]: re-redacting redacted text counted %v", i, second)
		}
	}
}

// TestMarkersAreNeverRedacted: a string of nothing but markers is already
// published output. No rule may claim any part of one.
func TestMarkersAreNeverRedacted(t *testing.T) {
	r := testRedactor(t)
	var b strings.Builder
	for _, c := range Categories() {
		b.WriteString(Mark(c))
		b.WriteString(" ")
	}
	s := b.String()
	tally := Tally{}
	if got := r.String(s, tally); got != s {
		t.Errorf("markers rewritten:\n want %q\n got  %q", s, got)
	}
	if len(tally) != 0 {
		t.Errorf("markers counted redactions: %v", tally)
	}
}

// TestPlantedSecretsNeverSurvive is §6.5's contract test. One fixture per key
// format plus an email, a PEM block, a JWT, an AKIA…, an sk-ant-… and a
// 43-char mixed-case token: none of them may appear in the output bytes, in
// its own line or in the whole corpus at once.
func TestPlantedSecretsNeverSurvive(t *testing.T) {
	r := testRedactor(t)
	fx := loadFixtures(t)

	for _, f := range fx {
		tally := Tally{}
		got := r.String(f.Input, tally)
		if strings.Contains(got, f.Planted) {
			t.Errorf("secrets.txt:%d (%s): planted secret survived: %q", f.Line, f.Category, got)
		}
		if tally[f.Category] == 0 {
			t.Errorf("secrets.txt:%d: want a %s redaction, got tally %v", f.Line, f.Category, tally)
		}
	}

	var joined []string
	for _, f := range fx {
		joined = append(joined, f.Input)
	}
	whole := r.String(strings.Join(joined, "\n"), Tally{})
	for _, f := range fx {
		if strings.Contains(whole, f.Planted) {
			t.Errorf("secrets.txt:%d (%s): planted secret survived the whole-corpus pass", f.Line, f.Category)
		}
	}
}

// TestReviewerReproductionsOfTheStrandedValueLeak is the review's own five
// reproductions, kept verbatim as regression tests. Before the label scanners
// treated markers as value atoms, each line on the right is what this package
// actually published — 4 to 24 bytes of a credential, below leakscan's floors,
// and a fixed point, so it would have published forever.
//
//	{"password":"Xy7zQq2acmeWw9pLr6t5"}   → {"password":"Xy7zQq2⟦personal⟧Ww9pLr6t5"}
//	ACME_API_TOKEN="Xy7zQq2Ww9pLr6t5"     → ⟦personal⟧_API_TOKEN="Xy7zQq2Ww9pLr6t5"
//	{"password":"pfx-sk-ant-…-sfx"}       → {"password":"pfx-⟦api-key⟧"}
//	Authorization: Bearer pfx-acme-sfx…   → Authorization: Bearer pfx-⟦personal⟧-sfxvalue
//	…?token=pfx-acme-sfxvalue             → …?token=pfx-⟦personal⟧-sfxvalue
func TestReviewerReproductionsOfTheStrandedValueLeak(t *testing.T) {
	r, err := New(PersonalBudget{Entries: []PersonalEntry{{Raw: "acme"}}}, []string{testSentinel})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, tc := range []struct {
		in       string
		stranded []string
	}{
		{`{"password":"Xy7zQq2acmeWw9pLr6t5"}`, []string{"Xy7zQq2", "Ww9pLr6t5"}},
		{`ACME_API_TOKEN="Xy7zQq2Ww9pLr6t5"`, []string{"Xy7zQq2Ww9pLr6t5"}},
		{`{"password":"pfx-sk-ant-fixture-AAAA1111-sfx"}`, []string{"pfx-"}},
		{`Authorization: Bearer pfx-acme-sfxvalue`, []string{"pfx-", "-sfxvalue"}},
		{`https://x.invalid/j?token=pfx-acme-sfxvalue`, []string{"pfx-", "-sfxvalue"}},
	} {
		got := r.String(tc.in, Tally{})
		for _, s := range tc.stranded {
			if strings.Contains(got, s) {
				t.Errorf("%q\n  stranded %q in %q", tc.in, s, got)
			}
		}
		if again := r.String(got, Tally{}); again != got {
			t.Errorf("%q: not a fixed point\n once  %q\n twice %q", tc.in, got, again)
		}
	}
}

// container is one label-anchored rule: the text that goes before a value and
// the text that closes it.
type container struct {
	name       Category
	head, tail string
	classLegal func(string) bool // may this planted secret live inside the value?
	whyIllegal string
}

// containers are the four label-anchored rules plus env-secret's unquoted
// form. `@` is in neither auth-header's nor url-token's value class, so an
// email cannot be inside one of those values at all — the scan ends at the
// `@`, the local part is redacted, and §6.2 deliberately keeps the hostname.
// That is stated here rather than silently skipped.
var containers = []container{
	{name: KVSecret, head: `{"host":"box.example.invalid","password":"`, tail: `"}`, classLegal: func(string) bool { return true }},
	{name: EnvSecret, head: `CARLOS_API_TOKEN="`, tail: `" in the unit file`, classLegal: noSpaceNoQuote},
	{name: EnvSecret, head: `DB_PASSWORD=`, tail: ` in the unit file`, classLegal: noSpaceNoQuote},
	{name: AuthHeader, head: `curl -H "Authorization: Bearer `, tail: `" https://example.invalid`,
		classLegal: func(s string) bool { return !strings.ContainsAny(s, "@ \"'") }, whyIllegal: "@ is not in auth-header's value class"},
	{name: URLToken, head: `https://example.invalid/x?token=`, tail: ` before noon`,
		classLegal: func(s string) bool { return !strings.ContainsAny(s, "@ \"'") }, whyIllegal: "@ is not in url-token's value class"},
}

func noSpaceNoQuote(s string) bool { return !strings.ContainsAny(s, " \"'") }

// TestAMarkerInsideAValueNeverStrandsMaterial is the contract test for the
// leak this package's review found: a marker ANYWHERE inside a credential
// value used to defeat the rule that owned the value, and the material either
// side published — 10 to 24 bytes, below leakscan's floors, and a fixed point,
// so it would have published forever.
//
// The grid is every planted secret shape that can appear mid-value, at the
// head, the middle and the tail of every label-anchored container. The
// assertion is absolute: no byte of the value's material survives, and the
// result is still a fixed point.
func TestAMarkerInsideAValueNeverStrandsMaterial(t *testing.T) {
	r := testRedactor(t)
	const fillA, fillB = "Aaa1bbb2", "Ccc3ddd4"

	planted := []struct{ name, text string }{
		{"personal", "fixture-personal-phrase"},
		{"api-key", "sk-ant-fixture-AAAA1111bbbb2222"},
		{"jwt", "eyJhbGciOiJub25lIn0.eyJmaXh0dXJlIjp0cnVlfQ.FIXTUREFIXTURE"},
		{"email", "fixture.person@example.invalid"},
	}
	positions := []struct {
		name  string
		build func(secret string) string
	}{
		{"head", func(s string) string { return s + fillA + fillB }},
		{"middle", func(s string) string { return fillA + s + fillB }},
		{"tail", func(s string) string { return fillA + fillB + s }},
	}

	for _, c := range containers {
		for _, p := range planted {
			if !c.classLegal(p.text) {
				t.Logf("skipping %s in %s: %s", p.name, c.name, c.whyIllegal)
				continue
			}
			for _, pos := range positions {
				name := string(c.name) + "/" + p.name + "/" + pos.name
				t.Run(name, func(t *testing.T) {
					in := c.head + pos.build(p.text) + c.tail
					tally := Tally{}
					got := r.String(in, tally)

					if strings.Contains(got, p.text) {
						t.Errorf("planted %s survived:\n in  %q\n got %q", p.name, in, got)
					}
					for _, f := range []string{fillA, fillB} {
						if strings.Contains(got, f) {
							t.Errorf("value material %q stranded outside a marker:\n in  %q\n got %q", f, in, got)
						}
					}
					// At the MIDDLE position material is guaranteed on both
					// sides of the marker, so the container rule itself must
					// fire — that is the fix under test. At head and tail the
					// earlier rule's own charset often reaches the end of the
					// value and takes it whole, leaving the container nothing
					// to claim; that is a correct outcome and the material
					// assertions above are what prove it.
					if pos.name == "middle" && tally[c.name] == 0 {
						t.Errorf("%s did not claim a value with a marker in the middle of it: %q → %q (tally %v)",
							c.name, in, got, tally)
					}
					if len(tally) == 0 {
						t.Errorf("nothing at all was redacted: %q → %q", in, got)
					}
					if again := r.String(got, Tally{}); again != got {
						t.Errorf("not a fixed point:\n once  %q\n twice %q", got, again)
					}
					if second := (Tally{}); true {
						r.String(got, second)
						if len(second) != 0 {
							t.Errorf("re-redacting counted %v", second)
						}
					}
				})
			}
		}
	}
}

// TestEmailInsideAnAuthHeaderValueLosesItsLocalPart states the one grid cell
// the class check skips, rather than leaving it unexamined. `@` ends the
// value, so the address is not "inside" the value in any sense the rule could
// act on — but its local part is still redacted, and §6.2 keeps the hostname
// on purpose.
func TestEmailInsideAnAuthHeaderValueLosesItsLocalPart(t *testing.T) {
	r := testRedactor(t)
	for _, in := range []string{
		`curl -H "Authorization: Bearer fixture.person@example.invalid"`,
		`https://example.invalid/x?token=fixture.person@example.invalid`,
	} {
		got := r.String(in, Tally{})
		if strings.Contains(got, "fixture.person") {
			t.Errorf("the local part survived: %q → %q", in, got)
		}
		if strings.Contains(got, "fixture.person@example.invalid") {
			t.Errorf("the whole address survived: %q → %q", in, got)
		}
	}
}

// TestMarkerTextVerbatim pins the published bytes. The marker is the thing a
// reader of the corpus sees; changing its text changes every published file
// and every downstream parser, so it is spelled out here rather than derived.
func TestMarkerTextVerbatim(t *testing.T) {
	want := map[Category]string{
		Personal:        "⟦redacted: personal⟧",
		ClaudeLocalMD:   "⟦redacted: claude-local-md⟧",
		PrivateKey:      "⟦redacted: private-key⟧",
		BinaryPayload:   "⟦redacted: binary-payload⟧",
		APIKey:          "⟦redacted: api-key⟧",
		JWT:             "⟦redacted: jwt⟧",
		URLToken:        "⟦redacted: url-token⟧",
		Email:           "⟦redacted: email⟧",
		AuthHeader:      "⟦redacted: auth-header⟧",
		EnvSecret:       "⟦redacted: env-secret⟧",
		KVSecret:        "⟦redacted: kv-secret⟧",
		HighEntropy:     "⟦redacted: high-entropy⟧",
		SessionWithheld: "⟦redacted: session-withheld⟧",
		CrownJewel:      "⟦redacted: crown-jewel⟧",
	}
	if len(want) != len(Categories()) {
		t.Fatalf("Categories() has %d entries, this test pins %d", len(Categories()), len(want))
	}
	for c, w := range want {
		if got := Mark(c); got != w {
			t.Errorf("Mark(%s) = %q, want %q", c, got, w)
		}
	}
}
