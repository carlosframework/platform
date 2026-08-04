package leakscan

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// testConfig is the contributor-supplied half of the scanner: the personal
// budget's entries, the CLAUDE.local.md sentinels and the crown-jewel terms all
// arrive as Literals/Sentinels. Both literals here are spelled with regex
// metacharacters on purpose — that is the class a pattern rule mis-compiles and
// a substring check cannot.
func testConfig() Config {
	return Config{
		Literals:  []string{"Rushed Sunlight (FIXTURE)", "p*ul the FIXTURE alias"},
		Sentinels: []string{"the FIXTURE sentinel phrase"},
	}
}

// jsonDoc wraps a raw string in the corpus's real shape — one JSON object with
// a text field — so every test scans what the build actually writes rather than
// a bare string the decoded walk would never see.
func jsonDoc(t *testing.T, s string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"n": 1, "role": "user", "text": s})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return b
}

func rules(hits []Hit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, h.Rule)
	}
	return out
}

func hasRule(hits []Hit, rule string) bool {
	for _, h := range hits {
		if h.Rule == rule {
			return true
		}
	}
	return false
}

// readFixtures parses testdata's "<rule> | <input>" files.
func readFixtures(t *testing.T, name string) []struct{ Rule, Input string } {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer f.Close()
	var out []struct{ Rule, Input string }
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		ln := sc.Text()
		if strings.TrimSpace(ln) == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		rule, input, ok := strings.Cut(ln, " | ")
		if !ok {
			out = append(out, struct{ Rule, Input string }{"", ln})
			continue
		}
		out = append(out, struct{ Rule, Input string }{rule, input})
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if len(out) == 0 {
		t.Fatalf("%s has no fixtures", name)
	}
	return out
}

func TestScanFindsEveryPlantedSecretShape(t *testing.T) {
	for _, fx := range readFixtures(t, "shapes.txt") {
		t.Run(fx.Rule+"/"+fx.Input, func(t *testing.T) {
			hits := Scan(testConfig(), "corpus.json", jsonDoc(t, fx.Input))
			if len(hits) == 0 {
				t.Fatalf("no hit for %q — a shape the verifier must refuse got through", fx.Input)
			}
			if !hasRule(hits, fx.Rule) {
				t.Fatalf("%q: want rule %q among hits, got %v", fx.Input, fx.Rule, rules(hits))
			}
		})
	}
}

func TestScanIgnoresInnocentMaterial(t *testing.T) {
	for _, fx := range readFixtures(t, "innocent.txt") {
		t.Run(fx.Input, func(t *testing.T) {
			hits := Scan(testConfig(), "corpus.json", jsonDoc(t, fx.Input))
			if len(hits) != 0 {
				t.Fatalf("false positive on %q: %v", fx.Input, hits)
			}
		})
	}
}

func TestScanIgnoresRedactionMarkers(t *testing.T) {
	var b strings.Builder
	for _, c := range KnownCategories() {
		b.WriteString("⟦redacted: " + c + "⟧ ")
	}
	hits := Scan(testConfig(), "corpus.json", jsonDoc(t, b.String()))
	if len(hits) != 0 {
		t.Fatalf("a string of nothing but well-formed markers must be clean, got %v", hits)
	}
}

func TestScanBlanksMarkersBeforeMatching(t *testing.T) {
	// Neither side is long enough for the base64 or entropy floors; concatenated
	// they clear both. If the marker were dropped rather than blanked, a
	// correctly redacted corpus would manufacture its own hits.
	left, right := "FIXTUREaBcDeF12", "34567890abcXY"
	joined := left + right
	if h := Scan(testConfig(), "corpus.json", jsonDoc(t, joined)); len(h) == 0 {
		t.Fatalf("fixture is not sharp: %q must hit when the two runs are joined", joined)
	}
	split := left + "⟦redacted: high-entropy⟧" + right
	if h := Scan(testConfig(), "corpus.json", jsonDoc(t, split)); len(h) != 0 {
		t.Fatalf("marker joined two innocent runs into a hit: %v", h)
	}
}

func TestScanChecksObjectKeys(t *testing.T) {
	// Tool output serialises hostname→stats maps; a key is content.
	doc := []byte(`{"counts":{"AKIAFIXTUREEXAMPLE123":3}}`)
	hits := Scan(testConfig(), "corpus.json", doc)
	if !hasRule(hits, "api-key-prefix") {
		t.Fatalf("a secret spelled as an object KEY must be a hit, got %v", hits)
	}
	var keyed bool
	for _, h := range hits {
		if strings.HasSuffix(h.Path, KeySuffix) {
			keyed = true
		}
		if strings.Contains(h.Path, "AKIAFIXTURE") {
			t.Fatalf("the path leaked the key's own text: %q", h.Path)
		}
	}
	if !keyed {
		t.Fatalf("no hit was reported against a key path (%s suffix): %v", KeySuffix, hits)
	}
}

func TestScanChecksRawBytesForLiterals(t *testing.T) {
	// A duplicate JSON key: encoding/json keeps the LAST, so the decoded walk
	// never sees the first value at all. The raw pass does not depend on the
	// file parsing, which is the whole reason it exists.
	doc := []byte(`{"note":"about Rushed Sunlight (FIXTURE) here","note":"clean"}`)
	hits := Scan(testConfig(), "corpus.json", doc)
	if !hasRule(hits, "literal") {
		t.Fatalf("a literal hidden behind a duplicate key must still be caught, got %v", hits)
	}
	for _, h := range hits {
		if h.Rule == "literal" && h.Path != RawPath {
			t.Fatalf("expected the raw pass to find it (path %q), got path %q", RawPath, h.Path)
		}
	}
}

// A duplicate JSON key is a BYPASS, not a curiosity: encoding/json keeps the
// last value, so everything behind the first one is invisible to the decoded
// walk — and the raw pass runs literals only, so a secret with no literal
// behind it produced ZERO hits. A Go-marshalled corpus can never emit a
// repeated key, so refusing on one costs nothing and closes the hole.
func TestScanDuplicateKeyIsAHit(t *testing.T) {
	for _, secret := range []string{
		"AKIAFIXTUREEXAMPLE123",
		"sk-ant-FIXTURE",
		"-----BEGIN FIXTURE PRIVATE KEY-----",
		"TOKEN=hunter2sekritFIXTURE",
		"Zml4dHVyZVNlY3JldEExQg/Q2hlY2tGaXh0dXJlWFla",
	} {
		t.Run(secret, func(t *testing.T) {
			doc := []byte(`{"note":` + strconv.Quote(secret) + `,"note":"clean"}`)
			// The bypass is real: prove the decoded walk cannot see it.
			var m map[string]any
			if err := json.Unmarshal(doc, &m); err != nil {
				t.Fatalf("fixture must parse: %v", err)
			}
			if got := m["note"]; got != "clean" {
				t.Fatalf("fixture is not sharp: the decoder kept %q, so nothing was hidden", got)
			}
			hits := Scan(testConfig(), "corpus.json", doc)
			if !hasRule(hits, "duplicate-key") {
				t.Fatalf("a repeated key hid %q from the walk and was not refused: %v", secret, rules(hits))
			}
		})
	}
}

func TestScanDuplicateKeyOnlyWithinOneObject(t *testing.T) {
	// The same key at different levels, and in sibling array elements, is
	// ordinary JSON. Refusing on those would refuse every corpus file there is.
	for _, doc := range []string{
		`{"text":"a","inner":{"text":"b"}}`,
		`[{"text":"a"},{"text":"b"}]`,
		`{"turns":[{"n":1,"text":"a"},{"n":2,"text":"b"}]}`,
		`{"a":{"x":1},"b":{"x":2}}`,
	} {
		if hits := Scan(testConfig(), "corpus.json", []byte(doc)); len(hits) != 0 {
			t.Fatalf("%s must scan clean, got %v", doc, hits)
		}
	}
}

func TestScanDuplicateKeyFoundAtDepth(t *testing.T) {
	doc := []byte(`{"turns":[{"n":1},{"n":2,"text":"a","text":"b"}]}`)
	hits := Scan(testConfig(), "s1.jsonl", doc)
	if !hasRule(hits, "duplicate-key") {
		t.Fatalf("a repeated key nested in an array element must be found, got %v", rules(hits))
	}
	for _, h := range hits {
		if h.Rule == "duplicate-key" && h.Path != "/turns/1/text" {
			t.Fatalf("want the repeated key's own path, got %q", h.Path)
		}
	}
}

func TestScanPathNeverCarriesARiskyKeyVerbatim(t *testing.T) {
	// Excerpts are masked; paths were not, and Hit.Path is printed to the
	// operator's terminal too. A key that trips no rule can still be secret.
	// The key trips no rule of its own (19 chars, under every floor), so the
	// old code emitted it into the path verbatim. The VALUE is what hits.
	doc := []byte(`{"Kf3xQ9zRt5NsYc1UeIh":"AKIAFIXTUREEXAMPLE123"}`)
	hits := Scan(testConfig(), "corpus.json", doc)
	if len(hits) == 0 {
		t.Fatal("fixture is not sharp: nothing hit, so no path was ever built")
	}
	for _, h := range hits {
		if strings.Contains(h.Path, "Kf3xQ9") {
			t.Fatalf("path leaked a mixed-class key verbatim: %q", h.Path)
		}
	}
	// And an ordinary schema key stays readable, or the paths are useless.
	for _, h := range Scan(testConfig(), "corpus.json", []byte(`{"text":"AKIAFIXTUREEXAMPLE123"}`)) {
		if h.Path != "/text" {
			t.Fatalf("an ordinary key must stay readable in the path, got %q", h.Path)
		}
	}
}

func TestScanExcerptNeverContainsTheSecret(t *testing.T) {
	for _, fx := range readFixtures(t, "shapes.txt") {
		for _, h := range Scan(testConfig(), "corpus.json", jsonDoc(t, fx.Input)) {
			for _, ch := range h.Excerpt {
				if !strings.ContainsRune("Aa0.", ch) {
					t.Fatalf("%s excerpt %q carries un-masked rune %q — a verifier that prints the credential is its own leak", h.Rule, h.Excerpt, ch)
				}
			}
			if len([]rune(h.Excerpt)) > ExcerptRunes {
				t.Fatalf("%s excerpt is %d runes, cap is %d", h.Rule, len([]rune(h.Excerpt)), ExcerptRunes)
			}
		}
	}
}

func TestScanUnparseableFileIsAHit(t *testing.T) {
	hits := Scan(testConfig(), "corpus.json", []byte(`{"text":`))
	if !hasRule(hits, "unparseable") {
		t.Fatalf("a staged file the scanner cannot decode is a refusal, got %v", hits)
	}
}

func TestScanUnparseablePathNamesThePositionAndNothingElse(t *testing.T) {
	// The operator needs to find the broken line; they do not need the decoder's
	// message, which quotes the offending character back at them.
	hits := Scan(testConfig(), "s1.jsonl", []byte("{\"n\":1}\n{\"n\":\n"))
	var got string
	for _, h := range hits {
		if h.Rule == "unparseable" {
			got = h.Path
		}
	}
	if got != RawPath+":line=2" {
		t.Fatalf("want the failing line named, got %q from %v", got, hits)
	}

	// A single-document file that does not parse is retried as one line and
	// fails there, so it too reports a line rather than an offset.
	for _, h := range Scan(testConfig(), "index.json", []byte(`{"a":`)) {
		if h.Rule == "unparseable" && h.Path != RawPath+":line=1" {
			t.Fatalf("want the failing line named, got %q", h.Path)
		}
	}
}

func TestScanUnparseableFileStillGetsTheFullRuleSet(t *testing.T) {
	// Refusing on the parse error alone would leave the bytes unscanned; a
	// truncated file is exactly where a half-written secret sits.
	hits := Scan(testConfig(), "corpus.json", []byte(`{"text":"AKIAFIXTUREEXAMPLE123`))
	if !hasRule(hits, "api-key-prefix") {
		t.Fatalf("an unparseable file must still be scanned by every rule, got %v", rules(hits))
	}
}

func TestScanUnknownMarkerCategoryIsAHit(t *testing.T) {
	hits := Scan(testConfig(), "corpus.json", jsonDoc(t, "⟦redacted: made-up⟧"))
	if !hasRule(hits, "unknown-marker") {
		t.Fatalf("a marker the redactor never writes means something forged one, got %v", hits)
	}
	for _, h := range hits {
		if strings.Contains(h.Excerpt, "made-up") || strings.Contains(h.Path, "made-up") {
			t.Fatalf("the forged category was echoed unmasked: %+v", h)
		}
	}
}

func TestScanMalformedMarkerIsAHit(t *testing.T) {
	hits := Scan(testConfig(), "corpus.json", jsonDoc(t, "⟦redacted:personal⟧"))
	if !hasRule(hits, "unknown-marker") {
		t.Fatalf("a marker that is not byte-identical to the redactor's is forged or a bug, got %v", hits)
	}
}

func TestScanIgnoresEmptyLiterals(t *testing.T) {
	cfg := Config{Literals: []string{"", "   ", "\t"}, Sentinels: []string{""}}
	if hits := Scan(cfg, "corpus.json", jsonDoc(t, "an entirely ordinary sentence")); len(hits) != 0 {
		t.Fatalf("an empty literal must not match everything: %v", hits)
	}
}

func TestScanLiteralsAreCaseInsensitive(t *testing.T) {
	// The personal budget is case-insensitive in the redactor (§6.3), so a
	// case-sensitive verifier would be narrower than the thing it verifies —
	// which is the one direction this package may never be.
	cfg := Config{Literals: []string{"Rushed Sunlight (FIXTURE)"}}
	if hits := Scan(cfg, "c.json", jsonDoc(t, "mentioning rushed sunlight (fixture) in passing")); !hasRule(hits, "literal") {
		t.Fatalf("a literal must match regardless of case, got %v", hits)
	}
	cfg = Config{Sentinels: []string{"the FIXTURE Sentinel Phrase"}}
	if hits := Scan(cfg, "c.json", jsonDoc(t, "quoting THE FIXTURE SENTINEL PHRASE verbatim")); !hasRule(hits, "sentinel") {
		t.Fatalf("a sentinel must match regardless of case, got %v", hits)
	}
}

func TestScanLiteralsSurviveAZeroWidthSplit(t *testing.T) {
	// Same fold as the api-key prefixes: an invisible character pasted into the
	// middle of a personal string defeats substring matching too.
	cfg := Config{Literals: []string{"Rushed Sunlight (FIXTURE)"}}
	split := "about Rushed Sun" + "\u200b" + "light (FIXTURE) here"
	if hits := Scan(cfg, "c.json", jsonDoc(t, split)); !hasRule(hits, "literal") {
		t.Fatalf("a literal split by a zero-width space must still be caught, got %v", hits)
	}
}

func TestScanReportsTheFileName(t *testing.T) {
	hits := Scan(testConfig(), "prompts-000.json", jsonDoc(t, "AKIAFIXTUREEXAMPLE123"))
	if len(hits) == 0 || hits[0].File != "prompts-000.json" {
		t.Fatalf("hits must name their file, got %+v", hits)
	}
}

func TestScanDirRefusesOnASingleHit(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("index.json", `{"sessions":[{"id":"dddddddd-0000-0000-0000-000000000004","prompts":3}]}`)
	write("manifest.json", `{"index.json":"b57e751a1c9e4f2d8a3b6c5d0e7f8a9b0c1d2e3fb57e751a1c9e4f2d8a3b6c5d"}`)
	write("clean.jsonl", "{\"n\":1,\"text\":\"nothing to see\"}\n{\"n\":2,\"gist\":\"a gist\"}\n")

	hits, err := ScanDir(testConfig(), dir)
	if err != nil {
		t.Fatalf("ScanDir: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("a clean staged corpus must scan clean — a shipped manifest of sha256s and a UUID index cannot be a refusal: %v", hits)
	}

	write("prompts-000.json", `[{"text":"call it with TOKEN=hunter2sekritFIXTURE"}]`)
	hits, err = ScanDir(testConfig(), dir)
	if err != nil {
		t.Fatalf("ScanDir: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("one hit anywhere in the staged directory is a refusal; got none")
	}
	for _, h := range hits {
		if h.File != "prompts-000.json" {
			t.Fatalf("hit named the wrong file: %+v", h)
		}
	}
}

func TestScanDirWalksSubdirectories(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "s1.jsonl"), []byte(`{"text":"sk-ant-FIXTURE"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hits, err := ScanDir(testConfig(), dir)
	if err != nil {
		t.Fatalf("ScanDir: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("ScanDir must descend into the staged corpus's subdirectories")
	}
	if got := hits[0].File; got != "sessions/s1.jsonl" {
		t.Fatalf("file name should be relative and slash-separated, got %q", got)
	}
}

func TestScanReadsJSONLLineByLine(t *testing.T) {
	doc := []byte("{\"n\":1,\"text\":\"clean\"}\n{\"n\":2,\"text\":\"AKIAFIXTUREEXAMPLE123\"}\n")
	hits := Scan(testConfig(), "s1.jsonl", doc)
	if !hasRule(hits, "api-key-prefix") {
		t.Fatalf("JSONL must decode per line, got %v", rules(hits))
	}
	var found bool
	for _, h := range hits {
		if strings.HasPrefix(h.Path, "/1/") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a JSONL hit's path must name its line, got %+v", hits)
	}
}

// Benchmarks pin the cost of the two shapes a 2 MiB corpus shard actually
// takes: a wall of content hashes that can never match, and a wall of base64
// that matches immediately. The first is why entropyHits checks the character
// classes of the whole RUN before it slides a single window.
func BenchmarkScanHexBlob(b *testing.B) {
	// 2 MiB of lowercase hex in one unbroken run — a shard full of content
	// hashes. Two character classes, so nothing can ever match; the question is
	// how long it takes to decide that.
	blob := strings.Repeat("0123456789abcdef", 2<<20/16)
	doc, _ := json.Marshal(map[string]any{"text": blob})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Scan(Config{}, "prompts-000.json", doc)
	}
}

func BenchmarkScanBase64Blob(b *testing.B) {
	// 2 MiB of real-shaped base64 in one run: the case that DOES match, so the
	// per-run break is what has to keep it cheap.
	blob := strings.Repeat("aG7xQ2mZ9pR4tB6vN1kL8sD3wF5yJ0", 2<<20/30)
	doc, _ := json.Marshal(map[string]any{"text": blob})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Scan(Config{}, "prompts-000.json", doc)
	}
}

func BenchmarkScanProse(b *testing.B) {
	blob := strings.Repeat("please fix the failing test in internal/ledger and push it. ", 2<<20/60)
	doc, _ := json.Marshal(map[string]any{"text": blob})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Scan(Config{Literals: []string{"Rushed Sunlight (FIXTURE)"}}, "prompts-000.json", doc)
	}
}
