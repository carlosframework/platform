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
	return New(testPersonal(t), []string{testSentinel})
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
