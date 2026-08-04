package prompts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger/prompts/control"
	"github.com/carlosframework/platform/internal/ledger/prompts/leakscan"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
)

func TestBuildRedactsEveryPublishedTurn(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "mail me at ada@example.com about it"),
		assistantLine("2026-08-03T09:14:31Z", longReply()+" ada@example.com", "Bash"),
	)
	res := mustBuild(t, newStore(t), testOpts(root))

	text := corpusText(t, res.Dir)
	if strings.Contains(text, "ada@example.com") {
		t.Fatalf("an unredacted email reached the corpus:\n%s", text)
	}
	if !strings.Contains(text, redact.Mark(redact.Email)) {
		t.Fatal("the redaction left no marker — the corpus must say what was removed")
	}
	row := rowFor(t, res.Index, sessionOne)
	if row.Redacted[string(redact.Email)] < 1 {
		t.Fatalf("the row does not count the email redaction: %v", row.Redacted)
	}
	if row.Redactions < 1 {
		t.Fatalf("row redactions is %d", row.Redactions)
	}
}

func TestBuildMergesNewSessionsIntoRetainedCorpus(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	defaultSession(t, root, sessionOne)

	first := mustBuild(t, st, testOpts(root))
	if len(first.New) != 1 || first.New[0] != sessionOne {
		t.Fatalf("first build's new sessions: %v", first.New)
	}

	defaultSession(t, root, sessionTwo)
	second := mustBuild(t, st, testOpts(root))
	if len(second.New) != 1 || second.New[0] != sessionTwo {
		t.Fatalf("second build's new sessions: %v", second.New)
	}
	if second.Index.Totals.Sessions != 2 {
		t.Fatalf("the corpus has %d sessions, want both", second.Index.Totals.Sessions)
	}
	if !hasRow(second.Index, sessionOne) || !hasRow(second.Index, sessionTwo) {
		t.Fatal("the merged corpus lost a session")
	}
}

// TestBuildRePassesRetainedCorpusThroughNewRules is §5.2's whole point: a
// category added between two builds reaches material redacted before it
// existed. The raw transcript is PRUNED between the builds, so the only path
// to the string is the retained redacted corpus.
func TestBuildRePassesRetainedCorpusThroughNewRules(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	path := writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "the codename is bletchley and it matters"),
	)

	first := mustBuild(t, st, testOpts(root))
	if !strings.Contains(corpusText(t, first.Dir), "bletchley") {
		t.Fatal("the first build was supposed to publish the string")
	}

	// The transcript prunes, and the contributor adds a personal entry.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	o := testOpts(root)
	o.Personal = control.Personal{Entries: []control.PersonalEntry{{Raw: "bletchley"}}}
	second := mustBuild(t, st, o)

	text := corpusText(t, second.Dir)
	if strings.Contains(text, "bletchley") {
		t.Fatalf("a rule added after the material was retained did not reach it:\n%s", text)
	}
	if !strings.Contains(text, redact.Mark(redact.Personal)) {
		t.Fatal("the re-pass redacted the string without leaving a marker")
	}
	row := rowFor(t, second.Index, sessionOne)
	if row.Redacted[string(redact.Personal)] < 1 {
		t.Fatalf("the re-pass's redaction was not counted: %v", row.Redacted)
	}
}

func TestBuildKeepsPrunedSessions(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	path := defaultSession(t, root, sessionOne)
	first := mustBuild(t, st, testOpts(root))
	firstRow := rowFor(t, first.Index, sessionOne)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	defaultSession(t, root, sessionTwo)
	second := mustBuild(t, st, testOpts(root))

	if !hasRow(second.Index, sessionOne) {
		t.Fatal("a pruned session vanished from the corpus — the chain is append-only, so a shrinking manifest publishes a record of material being withdrawn")
	}
	row := rowFor(t, second.Index, sessionOne)
	if row.StartedAt != firstRow.StartedAt || row.EndedAt != firstRow.EndedAt {
		t.Fatalf("the pruned session lost its dates: %+v", row)
	}
	if row.Prompts != firstRow.Prompts {
		t.Fatalf("the pruned session's prompt count changed: %d then %d", firstRow.Prompts, row.Prompts)
	}
	if len(row.Models) != len(firstRow.Models) {
		t.Fatalf("the pruned session lost its models: %v", row.Models)
	}
}

func TestBuildWithheldSessionEmitsTombstoneOnly(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	o := testOpts(root)
	o.Controls = map[string]control.Control{
		sessionOne: {Mode: control.ModeWithhold, Reason: control.ThirdParty},
	}
	res := mustBuild(t, newStore(t), o)

	row := rowFor(t, res.Index, sessionOne)
	if row.Withheld != string(control.ThirdParty) {
		t.Fatalf("the tombstone's reason is %q", row.Withheld)
	}
	if row.StartedAt == "" || row.Prompts == 0 {
		t.Fatalf("the tombstone lost its date or prompt count: %+v", row)
	}
	if row.Summary != "" || row.FirstPrompt != "" || row.LastPrompt != "" {
		t.Fatalf("the tombstone carries content: %+v", row)
	}
	if row.Bytes != 0 || row.Turns != 0 || row.Redactions != 0 || len(row.Redacted) != 0 {
		t.Fatalf("the tombstone carries a byte or redaction count: %+v", row)
	}
	if _, ok := stagedFiles(t, res.Dir)[sessionOne+".jsonl"]; ok {
		t.Fatal("a withheld session got a corpus file")
	}
	if _, ok := res.Manifest.Files[sessionOne+".jsonl"]; ok {
		t.Fatal("the manifest names a withheld session's file")
	}
	if res.Index.Totals.Withheld != 1 {
		t.Fatalf("totals.withheld is %d", res.Index.Totals.Withheld)
	}
	if got := res.Payload.Redacted[string(redact.SessionWithheld)]; got != 1 {
		t.Fatalf("session-withheld counts %d, want the withheld session — a category published as a permanent zero beside a non-zero withheld count reads as a lie", got)
	}
}

func TestBuildOmittedSessionHasNoRow(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	defaultSession(t, root, sessionTwo)
	o := testOpts(root)
	o.Controls = map[string]control.Control{sessionTwo: {Mode: control.ModeOmit}}
	res := mustBuild(t, newStore(t), o)

	if hasRow(res.Index, sessionTwo) {
		t.Fatal("an omitted session has a row — only the omitted count moves")
	}
	if res.Index.Totals.Omitted != 1 {
		t.Fatalf("totals.omitted is %d", res.Index.Totals.Omitted)
	}
	if strings.Contains(corpusText(t, res.Dir), sessionTwo) {
		t.Fatal("an omitted session's id reached the corpus")
	}
}

func TestBuildRefusesUndisposedCrownJewelFlag(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "run ship-app.sh then check the signing key and the ssm parameter"),
	)
	o := testOpts(root)
	o.CrownJewels = []string{"ship-app.sh", "signing key", "ssm parameter"}
	o.Threshold = 3

	_, err := BuildCorpus(t.Context(), newStore(t), o)
	if err == nil {
		t.Fatal("a flagged session with no disposition built")
	}
	msg := err.Error()
	for _, want := range []string{sessionOne, "withhold", "omit", "reviewed"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the refusal does not name %q — an operator has to be told what to do: %s", want, msg)
		}
	}
}

func TestBuildAcceptsReviewedDisposition(t *testing.T) {
	root := t.TempDir()
	// The terms live where the sweep looks (the RAW transcript) and where the
	// corpus never does (a tool result), which is the realistic shape: §6.3's
	// hazard is the narrative, and the narrative is not the published material.
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "have another look at that"),
		toolResultLine("2026-08-03T09:14:10Z", "ship-app.sh + signing key + ssm parameter"),
	)
	o := testOpts(root)
	o.CrownJewels = []string{"ship-app.sh", "signing key", "ssm parameter"}
	o.Threshold = 3
	o.Controls = map[string]control.Control{
		sessionOne: {Mode: control.ModeReviewed, Note: "no defence detail"},
	}

	res := mustBuild(t, newStore(t), o)
	row := rowFor(t, res.Index, sessionOne)
	if !row.Reviewed {
		t.Fatal("a reviewed session does not publish its security_reviewed flag — the escape hatch carries the same honesty mechanism the personal budget does")
	}
	if res.Index.Totals.SecurityReviewed != 1 {
		t.Fatalf("totals.security_reviewed is %d", res.Index.Totals.SecurityReviewed)
	}
}

// TestBuildPromotesNothingOnLeakscanHit plants material the redactor has no
// rule for and the scanner does: a crown-jewel term in a published prompt.
func TestBuildPromotesNothingOnLeakscanHit(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	defaultSession(t, root, sessionOne)
	clean := mustBuild(t, st, testOpts(root))
	cleanFiles := stagedFiles(t, clean.Dir)

	writeSession(t, root, sessionTwo,
		userLine("2026-08-03T10:14:02Z", "remember to run ship-app.sh when the tag lands"),
	)
	o := testOpts(root)
	o.CrownJewels = []string{"ship-app.sh"}
	o.NameCrownJewels = true // the repo's own reviewed list: the term is quotable
	o.Threshold = 3          // one term: NOT flagged by the sweep, but still scanned

	_, err := BuildCorpus(t.Context(), st, o)
	if err == nil {
		t.Fatal("a corpus carrying a crown-jewel term was promoted")
	}
	msg := err.Error()
	for _, want := range []string{"ship-app.sh", sessionTwo, "withhold", "omit"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the leakscan refusal does not name %q — without it an operator reads this as the tool being broken:\n%s", want, msg)
		}
	}
	// `reviewed` answers the SWEEP's question and does not clear a scan hit:
	// the term is still in the bytes. Offering it as a remedy sends the
	// operator round a loop that cannot terminate.
	if !strings.Contains(msg, "`reviewed` is not one of them") {
		t.Fatalf("the scan refusal reuses the sweep's dispositions — but a session already marked reviewed still refuses here:\n%s", msg)
	}
	if !strings.Contains(msg, "crown-jewel term list") {
		t.Fatalf("the scan refusal does not offer the term-list remedy:\n%s", msg)
	}

	// The live corpus is untouched…
	live, err := st.Build()
	if err != nil {
		t.Fatal(err)
	}
	if live != clean.Dir {
		t.Fatalf("the live build moved: %s then %s", clean.Dir, live)
	}
	got := stagedFiles(t, live)
	if len(got) != len(cleanFiles) {
		t.Fatalf("the live corpus changed: %d files, want %d", len(got), len(cleanFiles))
	}
	for name, body := range cleanFiles {
		if got[name] != body {
			t.Fatalf("the live corpus's %s changed under a failed build", name)
		}
	}
	// …and staging survives for inspection.
	staging := filepath.Join(filepath.Dir(live), "staging")
	if _, serr := os.Stat(staging); serr != nil {
		t.Fatalf("staging was cleaned up, leaving nothing to inspect: %v", serr)
	}
}

// TestBuildPublishesEveryPromptExactlyOnce is the ruling that dropped Eleven's
// denormalised prompts.json: the page walks manifest → index.json → one
// <session>.jsonl on click and never asked for a whole-corpus prompt list, so
// publishing one would put every prompt in the corpus TWICE, permanently, in a
// store that has no delete verb. The staged set is exactly the session files,
// index.json and the manifest — and each prompt's text appears in one file.
func TestBuildPublishesEveryPromptExactlyOnce(t *testing.T) {
	root := t.TempDir()
	// Padded past snippetCap so index.json's first/last-prompt snippets cannot
	// carry it: the only thing that should hold this string is the session file.
	const needle = "kkarnaugh-distinctive-prompt-text"
	writeSession(t, root, sessionOne, userLine("2026-08-03T09:00:02Z", strings.Repeat("y", 300)+needle))
	writeSession(t, root, sessionTwo, userLine("2026-08-03T11:00:00Z", "second"))

	res := mustBuild(t, newStore(t), testOpts(root))
	staged := stagedFiles(t, res.Dir)

	want := map[string]bool{
		IndexFile: true, ManifestFile: true,
		sessionOne + sessionExt: true, sessionTwo + sessionExt: true,
	}
	for name := range staged {
		if !want[name] {
			t.Fatalf("the corpus staged %q — the published set is the session files, %s and %s, and nothing else: %v",
				name, IndexFile, ManifestFile, keysOf(staged))
		}
	}
	for name := range want {
		if _, ok := staged[name]; !ok {
			t.Fatalf("the corpus is missing %q: %v", name, keysOf(staged))
		}
	}
	carrying := 0
	for _, body := range staged {
		carrying += strings.Count(body, needle)
	}
	if carrying != 1 {
		t.Fatalf("a prompt's text appears %d times across the corpus, want 1 — a second copy is a byte published twice into a bucket with no delete verb", carrying)
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestBuildRefusesOverMaxSessions(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	defaultSession(t, root, sessionTwo)

	old := maxSessions
	maxSessions = 1
	defer func() { maxSessions = old }()

	_, err := BuildCorpus(t.Context(), newStore(t), testOpts(root))
	if err == nil {
		t.Fatal("the index truncated rather than refusing")
	}
	for _, want := range []string{"1", "omit"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not name %q (the number and the remedy): %v", want, err)
		}
	}
}

func TestBuildRefusesAnyCorpusFileOverBlobCap(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)

	old := maxCorpusFile
	maxCorpusFile = 200
	defer func() { maxCorpusFile = old }()

	st := newStore(t)
	_, err := BuildCorpus(t.Context(), st, testOpts(root))
	if err == nil {
		t.Fatal("a corpus file over the blob cap was promoted — the write door would refuse it and the chain would already be committed")
	}
	if !strings.Contains(err.Error(), "200") {
		t.Fatalf("the refusal does not name the cap: %v", err)
	}
	if _, berr := st.Build(); berr == nil {
		t.Fatal("something was promoted")
	}
}

func TestBuildIsDeterministic(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	defaultSession(t, root, sessionTwo)

	st := newStore(t)
	first := mustBuild(t, st, testOpts(root))
	firstFiles := stagedFiles(t, first.Dir)
	firstSHA := first.Payload.ManifestSHA256

	second := mustBuild(t, st, testOpts(root))
	secondFiles := stagedFiles(t, second.Dir)

	if second.Payload.ManifestSHA256 != firstSHA {
		t.Fatalf("two builds over identical inputs produced different manifests: %s vs %s", firstSHA, second.Payload.ManifestSHA256)
	}
	if len(secondFiles) != len(firstFiles) {
		t.Fatalf("file count changed: %d then %d", len(firstFiles), len(secondFiles))
	}
	for name, body := range firstFiles {
		if secondFiles[name] != body {
			t.Fatalf("%s is not byte-identical between two builds", name)
		}
	}
}

func TestManifestNamesEveryStagedFile(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	defaultSession(t, root, sessionTwo)
	res := mustBuild(t, newStore(t), testOpts(root))

	want := []string{IndexFile, sessionOne + ".jsonl", sessionTwo + ".jsonl"}
	for _, name := range want {
		sha, ok := res.Manifest.Files[name]
		if !ok {
			t.Fatalf("the manifest does not name %q: %v", name, res.Manifest.Files)
		}
		if len(sha) != 64 {
			t.Fatalf("the manifest's sha for %q is %q", name, sha)
		}
	}
	if res.Payload.Files != len(res.Manifest.Files) {
		t.Fatalf("the payload claims %d files, the manifest names %d", res.Payload.Files, len(res.Manifest.Files))
	}
}

// TestBuildRefusesASessionsFileIDThatNamesNoSession is the typo guard: a
// well-shaped but wrong id silently publishes the session it meant to withhold.
func TestBuildRefusesASessionsFileIDThatNamesNoSession(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	o := testOpts(root)
	o.Controls = map[string]control.Control{
		sessionThree: {Mode: control.ModeWithhold, Reason: control.Security},
	}
	_, err := BuildCorpus(t.Context(), newStore(t), o)
	if err == nil {
		t.Fatal("a sessions-file id matching no session built silently")
	}
	if !strings.Contains(err.Error(), sessionThree) {
		t.Fatalf("the refusal does not name the id: %v", err)
	}
}

// A control line for a session that has been PRUNED but is still retained is
// not a typo, and must not be refused.
func TestBuildAcceptsAControlLineForARetainedPrunedSession(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	path := defaultSession(t, root, sessionOne)
	mustBuild(t, st, testOpts(root))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	o := testOpts(root)
	o.Controls = map[string]control.Control{
		sessionOne: {Mode: control.ModeWithhold, Reason: control.Security},
	}
	res := mustBuild(t, st, o)
	if rowFor(t, res.Index, sessionOne).Withheld == "" {
		t.Fatal("a pruned-but-retained session could not be withheld")
	}
}

func TestBuildRefusesALabelCollidingPersonalEntry(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	o := testOpts(root)
	o.Personal = control.Personal{Entries: []control.PersonalEntry{{Raw: "thor"}}}
	_, err := BuildCorpus(t.Context(), newStore(t), o)
	if err == nil {
		t.Fatal("a personal entry that disarms the auth-header rule built")
	}
	if !strings.Contains(err.Error(), "authorization") {
		t.Fatalf("the refusal does not name the label keyword: %v", err)
	}
}

// TestBuildFeedsPersonalPatternsToLeakscanWithoutTheirSlashes is the binding
// note: a literal of "/ada/" does not match the bare text a pattern rule
// leaves behind.
func TestBuildFeedsPersonalPatternsToLeakscanWithoutTheirSlashes(t *testing.T) {
	cfg := LeakConfig(control.Personal{Entries: []control.PersonalEntry{
		{Raw: "/blet.hley/", IsPattern: true},
		{Raw: "plain", IsPattern: false},
	}}, []string{"ship-app.sh"}, []string{"a sentinel phrase"})

	want := map[string]bool{"/blet.hley/": false, "blet.hley": false, "plain": false, "ship-app.sh": false}
	for _, l := range cfg.Literals {
		if _, ok := want[l]; !ok {
			t.Fatalf("unexpected literal %q in %v", l, cfg.Literals)
		}
		want[l] = true
	}
	for l, seen := range want {
		if !seen {
			t.Fatalf("literal %q is missing from %v — a /re/ line matches itself literally AND as its bare pattern text", l, cfg.Literals)
		}
	}
	if len(cfg.Sentinels) != 1 || cfg.Sentinels[0] != "a sentinel phrase" {
		t.Fatalf("sentinels: %v", cfg.Sentinels)
	}
}

func TestBuildPublishesGistsAndToolNamesButNoReplyText(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	o := testOpts(root)
	o.Summariser = &fakeSummariser{}
	res := mustBuild(t, newStore(t), o)

	body := stagedFiles(t, res.Dir)[sessionOne+".jsonl"]
	var sawGist, sawTools bool
	for _, l := range strings.Split(strings.TrimSpace(body), "\n") {
		var turn map[string]any
		mustJSON(t, l, &turn)
		if turn["role"] != "assistant" {
			continue
		}
		if _, ok := turn["text"]; ok {
			t.Fatalf("an assistant turn carries text: %s", l)
		}
		if g, ok := turn["gist"].(string); ok && g != "" {
			sawGist = true
		}
		if tl, ok := turn["tools"].([]any); ok && len(tl) > 0 {
			sawTools = true
		}
	}
	if !sawGist {
		t.Fatal("no assistant turn carries a gist")
	}
	if !sawTools {
		t.Fatal("no assistant turn carries tool names — they are ops narrative, which §6.2 keeps")
	}
	if res.Index.Totals.Summarised != 1 {
		t.Fatalf("totals.summarised is %d", res.Index.Totals.Summarised)
	}
}

func TestBuildWithNoSummariserStillBuilds(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	if res.Index.Totals.Summarised != 0 {
		t.Fatalf("a keyless build claims %d summarised sessions", res.Index.Totals.Summarised)
	}
	row := rowFor(t, res.Index, sessionOne)
	if row.Summary != "" {
		t.Fatalf("a keyless build invented a summary: %q", row.Summary)
	}
	if row.FirstPrompt == "" {
		t.Fatal("a keyless row has no first prompt to fall back to")
	}
}

func TestBuildCachesSummariesAndGistsAcrossRuns(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	defaultSession(t, root, sessionOne)

	fake := &fakeSummariser{}
	o := testOpts(root)
	o.Summariser = fake
	mustBuild(t, st, o)
	calls := fake.sessionCalls + fake.gistCalls
	if calls == 0 {
		t.Fatal("the first build summarised nothing")
	}
	mustBuild(t, st, o)
	if fake.sessionCalls+fake.gistCalls != calls {
		t.Fatalf("a second build over unchanged input paid again: %d calls, want %d", fake.sessionCalls+fake.gistCalls, calls)
	}
}

func TestBuildPrunesStaleSummaryKeys(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	defaultSession(t, root, sessionOne)
	o := testOpts(root)
	o.Summariser = &fakeSummariser{}
	mustBuild(t, st, o)

	// The session grows: its turn count changes, so its summary key does.
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "add a ledger for prompts"),
		assistantLine("2026-08-03T09:14:31Z", longReply(), "Bash", "Read"),
		userLine("2026-08-03T09:15:02Z", "now write the tests"),
		assistantLine("2026-08-03T09:15:31Z", longReply(), "Write"),
		userLine("2026-08-03T09:16:02Z", "and the docs"),
	)
	mustBuild(t, st, o)

	sums, err := st.Summaries()
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 1 {
		t.Fatalf("the cache holds %d keys after the session grew, want only the live one: %v", len(sums), sums)
	}
}

func TestBuildSummaryFailureDoesNotFailTheBuild(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	o := testOpts(root)
	o.Summariser = &fakeSummariser{fail: true}
	res := mustBuild(t, newStore(t), o)
	if rowFor(t, res.Index, sessionOne).FirstPrompt == "" {
		t.Fatal("a failed summary must fall back to the first prompt, never fail the build")
	}
}

func TestBuildSnippetTruncationNeverSplitsAMarker(t *testing.T) {
	mark := redact.Mark(redact.Email)
	s := strings.Repeat("a", 235) + mark + strings.Repeat("b", 50)
	got := snippet(s)
	if len(got) > 240 {
		t.Fatalf("snippet is %d bytes, over the %d cap", len(got), 240)
	}
	if strings.Contains(got, "⟦") && !strings.Contains(got, mark) {
		t.Fatalf("the snippet cut a marker in half: %q", got)
	}
	if !strings.HasPrefix(s, got[:len(got)-len("…")]) {
		t.Fatalf("the snippet is not a prefix of the text: %q", got)
	}
}

func TestBuildIndexTotalsAgreeWithTheRows(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	defaultSession(t, root, sessionTwo)
	writeSession(t, root, sessionThree, userLine("2026-08-03T11:00:00Z", "third"))
	o := testOpts(root)
	o.Controls = map[string]control.Control{
		sessionThree: {Mode: control.ModeWithhold, Reason: control.BeyondIntent},
	}
	res := mustBuild(t, newStore(t), o)

	prompts, redactions := 0, 0
	for _, r := range res.Index.Sessions {
		prompts += r.Prompts
		redactions += r.Redactions
	}
	if res.Index.Totals.Prompts != prompts {
		t.Fatalf("totals.prompts is %d, the rows sum to %d — a reader must be able to add the column", res.Index.Totals.Prompts, prompts)
	}
	if res.Index.Totals.Redactions != redactions {
		t.Fatalf("totals.redactions is %d, the rows sum to %d", res.Index.Totals.Redactions, redactions)
	}
	if res.Index.Totals.Sessions != len(res.Index.Sessions) {
		t.Fatalf("totals.sessions is %d, the index has %d rows", res.Index.Totals.Sessions, len(res.Index.Sessions))
	}
}

func TestBuildPayloadMatchesTheIndex(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))

	if res.Payload.Kind != LedgerName {
		t.Fatalf("kind is %q", res.Payload.Kind)
	}
	if res.Payload.Sessions != res.Index.Totals.Sessions ||
		res.Payload.Prompts != res.Index.Totals.Prompts ||
		res.Payload.Redactions != res.Index.Totals.Redactions {
		t.Fatalf("the payload disagrees with the index: %+v vs %+v", res.Payload, res.Index.Totals)
	}
	// The payload is the ONLY published object carrying a build clock; the
	// index and the manifest are hashed blobs and deliberately carry none.
	if res.Payload.GeneratedAt == "" {
		t.Fatal("the payload carries no generated_at — the chain row is where a build's clock publishes")
	}
	// The manifest sha the payload carries must be the sha of the manifest
	// BLOB the corpus actually holds.
	raw, err := os.ReadFile(filepath.Join(res.Dir, ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256Hex(raw); got != res.Payload.ManifestSHA256 {
		t.Fatalf("manifest_sha256 is %s, the staged manifest hashes to %s", res.Payload.ManifestSHA256, got)
	}
	var m Manifest
	mustJSON(t, string(raw), &m)
	if m.Slug != res.Manifest.Slug || len(m.Files) != len(res.Manifest.Files) {
		t.Fatalf("the staged manifest is not the returned one: %+v", m)
	}
}

func TestBuildStagedFilesAreOwnerOnly(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	entries, err := os.ReadDir(res.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s is mode %04o, want 0600", e.Name(), perm)
		}
	}
}

func TestBuildEmptyTurnTextIsToolOnlyNotMissing(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "run it"),
		// An assistant turn with tools and no text at all.
		`{"type":"assistant","timestamp":"2026-08-03T09:14:31Z","message":{"role":"assistant","model":"claude-opus-4-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"`+toolMarker+`"}}]}}`,
	)
	res := mustBuild(t, newStore(t), testOpts(root))
	body := stagedFiles(t, res.Dir)[sessionOne+".jsonl"]
	if !strings.Contains(body, `"tools":["Bash"]`) {
		t.Fatalf("a tool-only assistant turn lost its tool names — the ordinals are the permanent gist cache key:\n%s", body)
	}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 2 {
		t.Fatalf("the corpus has %d turns, want both:\n%s", len(lines), body)
	}
}

// The harness writes an error line in the assistant's voice under the model
// name <synthetic>. It IS a turn — something happened at that ordinal — and
// the MinReplyChars gate is what keeps it out of the gist pipeline, rather
// than a special case that would have to know what an error line looks like.
func TestBuildSyntheticErrorTurnIsATurnWithNoGist(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "go on"),
		`{"type":"assistant","timestamp":"2026-08-03T09:14:31Z","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: overloaded"}]}}`,
	)
	fake := &fakeSummariser{}
	o := testOpts(root)
	o.Summariser = fake
	res := mustBuild(t, newStore(t), o)

	body := stagedFiles(t, res.Dir)[sessionOne+".jsonl"]
	if !strings.Contains(body, `"n":2,"role":"assistant"`) {
		t.Fatalf("the synthetic line did not become a turn — the ordinals are the permanent gist cache key and a hole in them shifts every later one:\n%s", body)
	}
	if strings.Contains(body, `"gist"`) {
		t.Fatalf("a 20-character error line was sent for a gist:\n%s", body)
	}
	if fake.gistCalls != 0 {
		t.Fatalf("the summariser was called %d time(s) for a reply under the substantiality floor", fake.gistCalls)
	}
	if row := rowFor(t, res.Index, sessionOne); len(row.Models) != 0 {
		t.Fatalf("<synthetic> published as a model that ran: %v", row.Models)
	}
}

// A refusal is printed in a terminal, and terminals get pasted. The crown
// jewel terms are a PR-reviewed file in this repo and naming one saves the
// build; a personal-budget entry is the contributor's own string and is named
// only by the list it came from.
func TestLeakErrNeverEchoesAPersonalEntry(t *testing.T) {
	s := newStaging(t.TempDir())
	if err := s.add("x.jsonl", []byte(`{"text":"my-secret-nickname and ship-app.sh"}`)); err != nil {
		t.Fatal(err)
	}
	hits := []leakscan.Hit{{Rule: "literal", File: "x.jsonl", Path: "text", Excerpt: "aa.aaaaaa.aaaaaaaa"}}
	err := leakErr(hits, s, []string{"ship-app.sh"}, true)
	msg := err.Error()

	if strings.Contains(msg, "my-secret-nickname") {
		t.Fatalf("the refusal echoed a personal-budget entry:\n%s", msg)
	}
	if !strings.Contains(msg, "ship-app.sh") {
		t.Fatalf("the refusal does not name the crown-jewel term that caused it:\n%s", msg)
	}
	for _, want := range []string{"withhold", "omit", "NOTHING was promoted"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the refusal does not say %q:\n%s", want, msg)
		}
	}
}

// A session whose every line the reader refused still gets a row — the skip
// counts are what explain it — but it stages no file: a zero-byte blob is an
// object uploaded and committed to by an append-only chain for the sake of
// holding nothing.
func TestBuildSessionWithNothingPublishableStagesNoFile(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		toolResultLine("2026-08-03T09:14:02Z", toolMarker),
		metaUserLine("2026-08-03T09:14:10Z", harnessTag),
	)
	res := mustBuild(t, newStore(t), testOpts(root))

	row := rowFor(t, res.Index, sessionOne)
	if row.Prompts != 0 || row.Bytes != 0 {
		t.Fatalf("a session that published nothing claims content: %+v", row)
	}
	if row.Skipped["tool_results"] != 1 || row.Skipped["harness_lines"] != 1 {
		t.Fatalf("the row does not explain itself: %v", row.Skipped)
	}
	if _, ok := stagedFiles(t, res.Dir)[sessionOne+".jsonl"]; ok {
		t.Fatal("an empty corpus file was staged — the manifest would name a zero-byte blob the chain then commits to forever")
	}
}

// A .jsonl under the transcript root that is not a session must not take the
// whole build down.
func TestBuildWalksPastAStrayJSONLFile(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	writeSession(t, root, "notes", userLine("2026-08-03T09:14:02Z", "ZZSTRAYZZ"))

	res := mustBuild(t, newStore(t), testOpts(root))
	if len(res.Index.Sessions) != 1 {
		t.Fatalf("the corpus has %d rows, want only the real session", len(res.Index.Sessions))
	}
	if strings.Contains(corpusText(t, res.Dir), "ZZSTRAYZZ") {
		t.Fatal("a file that is not a session was published as one")
	}
}

func TestBuildWithNoSessionsAtAllStillProducesACorpus(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	res := mustBuild(t, newStore(t), testOpts(root))
	if res.Index.Totals.Sessions != 0 {
		t.Fatalf("totals: %+v", res.Index.Totals)
	}
	if err := res.Payload.Valid(); err != nil {
		t.Fatalf("an empty corpus produced an invalid payload: %v", err)
	}
	// index.json is the corpus's own first screen — the page's second hop and
	// the only document it needs whole — so a session-less corpus still
	// publishes one, and the manifest still names it.
	if _, ok := res.Manifest.Files[IndexFile]; !ok {
		t.Fatalf("%s is missing — the page reads it for its session list: %v", IndexFile, res.Manifest.Files)
	}
	staged := stagedFiles(t, res.Dir)
	if strings.Contains(staged[IndexFile], "null") {
		t.Fatalf("%s publishes a null array — a page that iterates it throws where an empty list would render nothing:\n%s", IndexFile, staged[IndexFile])
	}
}

// No published array is ever null, empty corpus or not: a tombstone's models,
// an empty shard's prompts and a session-less index all render as [].
func TestBuildNeverPublishesANullArray(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	writeSession(t, root, sessionTwo, userLine("2026-08-03T11:00:00Z", "second"))
	o := testOpts(root)
	o.Controls = map[string]control.Control{
		sessionTwo: {Mode: control.ModeWithhold, Reason: control.Security},
	}
	res := mustBuild(t, newStore(t), o)
	for name, body := range stagedFiles(t, res.Dir) {
		if strings.Contains(body, ": null") {
			t.Fatalf("%s publishes a null:\n%s", name, body)
		}
	}
}

// A withheld session's content is not published, so it is not summarised
// either: its prompts must never be handed to an API. An omitted session is
// not even read.
func TestBuildNeverSummarisesWithheldOrOmittedSessions(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	defaultSession(t, root, sessionTwo)
	fake := &fakeSummariser{}
	o := testOpts(root)
	o.Summariser = fake
	o.Controls = map[string]control.Control{
		sessionOne: {Mode: control.ModeWithhold, Reason: control.PersonalSafety},
		sessionTwo: {Mode: control.ModeOmit},
	}
	res := mustBuild(t, newStore(t), o)

	if fake.sessionCalls != 0 || fake.gistCalls != 0 {
		t.Fatalf("withheld or omitted material was sent for summarisation: %d session call(s), %d gist call(s)", fake.sessionCalls, fake.gistCalls)
	}
	if res.Index.Totals.Summarised != 0 {
		t.Fatalf("totals.summarised is %d", res.Index.Totals.Summarised)
	}
}

func TestBuildResultDirIsThePromotedCorpus(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	st := newStore(t)
	res := mustBuild(t, st, testOpts(root))
	live, err := st.Build()
	if err != nil {
		t.Fatal(err)
	}
	if res.Dir != live {
		t.Fatalf("BuildResult.Dir is %s, the promoted corpus is %s", res.Dir, live)
	}
	fi, err := os.Stat(res.Dir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("the promoted corpus is not a real directory leakscan can walk: %v", err)
	}
}

func TestIndexRoundTripsThroughItsOwnFile(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	var idx Index
	mustJSON(t, stagedFiles(t, res.Dir)[IndexFile], &idx)
	if idx.Schema != Schema {
		t.Fatalf("index schema is %d", idx.Schema)
	}
	want, err := json.Marshal(res.Index)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Fatalf("the staged index is not the returned one:\n%s\n%s", want, got)
	}
}

// TestBuildRefusesAnEmptyCrownJewelList is design decision 8's "mandatory in
// code". An empty term list used to skip the sweep AND contribute no literals
// to the scanner, so a corpus naming three crown jewels in a published prompt
// promoted cleanly — the mandatory check was mandatory only in a CLI that does
// not exist yet.
func TestBuildRefusesAnEmptyCrownJewelList(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "run ship-app.sh, grab the signing key from the ssm parameter"),
	)
	o := testOpts(root)
	o.CrownJewels = nil

	_, err := BuildCorpus(t.Context(), newStore(t), o)
	if err == nil {
		t.Fatal("a build with no crown-jewel term list promoted a corpus — §6.3's sweep is mandatory in code, not in a caller")
	}
	if !strings.Contains(err.Error(), "crown-jewel") {
		t.Fatalf("the refusal does not name what is missing: %v", err)
	}
}

// A session already marked `reviewed` still refuses at the scan, which is why
// the two refusals cannot share a remedies paragraph.
func TestReviewedDoesNotClearALeakscanHit(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "remember to run ship-app.sh when the tag lands"),
	)
	o := testOpts(root)
	o.CrownJewels = []string{"ship-app.sh"}
	o.Controls = map[string]control.Control{
		sessionOne: {Mode: control.ModeReviewed, Note: "looked at it"},
	}
	_, err := BuildCorpus(t.Context(), newStore(t), o)
	if err == nil {
		t.Fatal("a reviewed session published a crown-jewel term — the scanner asks a different question from the sweep")
	}
	if strings.Contains(err.Error(), "reviewed <id> <note>") {
		t.Fatalf("the refusal offers the disposition the session already has:\n%s", err)
	}
}

// The sweep must not flag a file no sessions-file verb can name: control's
// parser rejects every id that is not a UUID or an agent-<hex>, so a flagged
// "notes" would leave the build stuck behind a refusal whose own remedy the
// parser refuses to accept.
func TestSweepIgnoresAStrayJSONLFile(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	writeSession(t, root, "notes",
		userLine("2026-08-03T09:14:02Z", "ZZCROWNAZZ ZZCROWNBZZ ZZCROWNCZZ"),
	)
	o := testOpts(root)
	o.Threshold = 3

	res := mustBuild(t, newStore(t), o)
	if len(res.Index.Sessions) != 1 {
		t.Fatalf("the corpus has %d rows, want only the real session", len(res.Index.Sessions))
	}
}

// TestWithheldThenPrunedThenReviewedNeverContradictsItself is the artefact the
// review caught: a row reading `redactions: 0` in the same file as a
// `first_prompt` that visibly carries a marker.
func TestWithheldThenPrunedThenReviewedNeverContradictsItself(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	path := writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "mail me at ada@example.com about the plan"),
	)

	withheld := testOpts(root)
	withheld.Controls = map[string]control.Control{
		sessionOne: {Mode: control.ModeWithhold, Reason: control.Security},
	}
	mustBuild(t, st, withheld)

	if err := os.Remove(path); err != nil { // the transcript prunes
		t.Fatal(err)
	}
	reviewed := testOpts(root)
	reviewed.Controls = map[string]control.Control{
		sessionOne: {Mode: control.ModeReviewed, Note: "fine to publish"},
	}
	res := mustBuild(t, st, reviewed)

	row := rowFor(t, res.Index, sessionOne)
	mark := redact.Mark(redact.Email)
	if !strings.Contains(row.FirstPrompt, mark) {
		t.Fatalf("the fixture no longer shows a marker in the row: %q", row.FirstPrompt)
	}
	if row.Redactions < 1 {
		t.Fatalf("the row shows %q and claims %d redactions — a reader sees a marker beside a number that denies it", row.FirstPrompt, row.Redactions)
	}
	if row.Redacted[string(redact.Email)] < 1 {
		t.Fatalf("the visible email marker is not counted in its own category: %v", row.Redacted)
	}
}

// No row may ever claim fewer redactions than its own published material
// shows. This is the general invariant markerFloor enforces.
func TestNoRowClaimsFewerRedactionsThanItShows(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "mail ada@example.com and bob@example.com"),
		assistantLine("2026-08-03T09:14:31Z", longReply(), "Bash"),
	)
	res := mustBuild(t, newStore(t), testOpts(root))

	for _, row := range res.Index.Sessions {
		body := stagedFiles(t, res.Dir)[row.ID+".jsonl"]
		shown := strings.Count(body, "⟦redacted: ") +
			strings.Count(row.Summary, "⟦redacted: ") +
			strings.Count(row.FirstPrompt, "⟦redacted: ") +
			strings.Count(row.LastPrompt, "⟦redacted: ")
		if shown > 0 && row.Redactions < 1 {
			t.Fatalf("%s shows %d marker(s) and claims %d redactions", row.ID, shown, row.Redactions)
		}
	}
}

// Models are published, so they pass the chain like every other published
// value. The one published field that skipped it would be the field an odd
// value could ride out on.
func TestModelsPassThroughTheRedactor(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "go"),
		`{"type":"assistant","timestamp":"2026-08-03T09:14:31Z","message":{"role":"assistant","model":"ada@example.com","content":[{"type":"text","text":"ok"}]}}`,
	)
	res := mustBuild(t, newStore(t), testOpts(root))

	row := rowFor(t, res.Index, sessionOne)
	if len(row.Models) != 1 || !strings.Contains(row.Models[0], redact.Mark(redact.Email)) {
		t.Fatalf("a model string skipped the chain: %v", row.Models)
	}
	if row.Redacted[string(redact.Email)] < 1 {
		t.Fatalf("the model's redaction was not counted: %v", row.Redacted)
	}
}

// A summariser is not a trusted source: what it returns is published, so it is
// redacted — and a redaction the row does not count is a marker shown beside a
// number that denies it.
func TestSummaryRedactionsAreCounted(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	o := testOpts(root)
	o.Summariser = &leakySummariser{}
	res := mustBuild(t, newStore(t), o)

	row := rowFor(t, res.Index, sessionOne)
	if strings.Contains(row.Summary, "ada@example.com") {
		t.Fatalf("a summariser's output reached the corpus unredacted: %q", row.Summary)
	}
	if !strings.Contains(row.Summary, redact.Mark(redact.Email)) {
		t.Fatalf("the summary lost its marker: %q", row.Summary)
	}
	if row.Redacted[string(redact.Email)] < 1 {
		t.Fatalf("the summary's redaction was not counted: %v", row.Redacted)
	}
}

// TestBuildDryRunChangesNothingItBuilt: DryRun is what makes `carlos ledger
// prompts build -dry-run` a preview rather than a fait accompli. It still
// redacts, still stages and still SCANS — a dry run that skipped §6.5 would
// report a corpus nobody had checked — and it changes nothing about what this
// machine has built: no retained session, no promotion.
//
// It DOES write the summary and gist caches, which is why this test asserts
// their presence rather than their absence. An earlier draft suppressed them
// and asserted the cache was empty, which read as tidy and was the expensive
// mistake: the API budget is spent when the request goes out, so a dry run that
// discarded its answers made the runbook's own dry-run-then-build sequence pay
// for every summary twice and quietly defeated -max-calls. Nothing about a
// cached summary publishes it.
func TestBuildDryRunChangesNothingItBuilt(t *testing.T) {
	root := t.TempDir()
	st := newStore(t)
	defaultSession(t, root, sessionOne)

	o := testOpts(root)
	o.Summariser = &fakeSummariser{}
	o.DryRun = true
	res := mustBuild(t, st, o)

	if _, err := st.Build(); !os.IsNotExist(err) {
		t.Fatalf("a dry run promoted a corpus (Build err = %v)", err)
	}
	if res.Dir != filepath.Join(st.Root, st.Slug, "staging") {
		t.Fatalf("a dry run reported %s, want the staging directory the numbers describe", res.Dir)
	}
	if files := stagedFiles(t, res.Dir); len(files) == 0 {
		t.Fatal("a dry run staged nothing — there is nothing to read before committing to it")
	}
	ids, err := st.SessionIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("a dry run retained %v — the corpus must not grow on a preview", ids)
	}
	cached, err := st.Summaries()
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) == 0 {
		t.Fatal("a dry run threw its summary cache away — the call was already paid for, so the next build would buy the same answer again")
	}

	// The very next real build still treats the session as new (nothing was
	// retained) and must not re-pay for the summary the dry run already bought.
	o.DryRun = false
	fake := o.Summariser.(*fakeSummariser)
	spent := fake.sessionCalls
	real := mustBuild(t, st, o)
	if len(real.New) != 1 || real.New[0] != sessionOne {
		t.Fatalf("the real build saw New = %v, want the session the dry run previewed", real.New)
	}
	if fake.sessionCalls != spent {
		t.Fatalf("the build after a dry run made %d further session call(s) — the dry run's spend must carry", fake.sessionCalls-spent)
	}
	if real.Index.Totals.Summarised != 1 {
		t.Fatalf("summarised = %d after a dry run then a build, want the cached line carried into the promoted corpus", real.Index.Totals.Summarised)
	}
}

// TestPromptsBuildIsByteIdenticalAcrossTheClock is TestBuildIsDeterministic's
// harder half. That test freezes the clock and proves the build has no other
// source of nondeterminism; this one ADVANCES the clock a minute between two
// builds over an unchanged tree and requires the manifest sha not to move.
//
// It is the assertion the whole no-clock-in-a-hashed-document rule exists for.
// With a generated_at inside index.json and the manifest, an unchanged corpus
// re-addresses both blobs on every rebuild — so `carlos ledger prompts publish`
// can never take its "manifest unchanged, nothing appended" branch, and every
// no-op build uploads a fresh index and manifest into a versioned bucket that
// has no delete verb. Freezing the clock would hide exactly that.
func TestPromptsBuildIsByteIdenticalAcrossTheClock(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	st := newStore(t)

	at := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	o := testOpts(root)
	o.Now = func() time.Time { return at }
	first := mustBuild(t, st, o)
	firstFiles := stagedFiles(t, first.Dir)

	at = at.Add(time.Minute)
	second := mustBuild(t, st, o)
	secondFiles := stagedFiles(t, second.Dir)

	if second.Payload.ManifestSHA256 != first.Payload.ManifestSHA256 {
		t.Fatalf("a minute on the clock moved the manifest sha (%s then %s) — an unchanged corpus must address the same blobs however long the operator waited between builds",
			first.Payload.ManifestSHA256, second.Payload.ManifestSHA256)
	}
	for name, body := range firstFiles {
		if secondFiles[name] != body {
			t.Fatalf("%s is not byte-identical across a clock advance", name)
		}
	}
	// The payload is the one place the clock still shows, and it MUST move:
	// the chain entry is the corpus's timestamp of record.
	if second.Payload.GeneratedAt == first.Payload.GeneratedAt {
		t.Fatal("the payload's generated_at did not move — the chain row is where a build's clock is supposed to publish")
	}
}

// TestManifestAndIndexCarryNoClock pins the absence itself, at the JSON level,
// on the staged bytes. The struct-level absence is easy to undo by hand; this
// is the test that goes red when someone does.
func TestManifestAndIndexCarryNoClock(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))

	for _, name := range []string{ManifestFile, IndexFile} {
		raw, err := os.ReadFile(filepath.Join(res.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		mustJSON(t, string(raw), &doc)
		if _, ok := doc["generated_at"]; ok {
			t.Fatalf("%s carries a generated_at — it is a content-addressed blob, so a wall clock in it re-addresses the whole corpus on every rebuild and defeats publish's unchanged-manifest short-circuit", name)
		}
	}
}

// TestLeakscanRefusalMasksACallerSuppliedCrownJewelTerm: naming the term back
// to the operator is what turns a correct fail-closed stop into an actionable
// one, and it is safe for the repo's committed, PR-reviewed list — everyone who
// can read the refusal can already read the file. A CALLER-supplied list is a
// different kind of file: it is the contributor's, it may hold their own
// strings, and a terminal is a place output gets pasted. So it is masked by
// character class, which is still enough to recognise your own entry.
func TestLeakscanRefusalMasksACallerSuppliedCrownJewelTerm(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T10:14:02Z", "remember to run ship-app.sh when the tag lands"),
	)
	o := testOpts(root)
	o.CrownJewels = []string{"ship-app.sh"}
	o.NameCrownJewels = false

	_, err := BuildCorpus(t.Context(), newStore(t), o)
	if err == nil {
		t.Fatal("a corpus carrying a crown-jewel term was promoted")
	}
	msg := err.Error()
	if strings.Contains(msg, "ship-app.sh") {
		t.Fatalf("a caller-supplied term was printed verbatim:\n%s", msg)
	}
	if !strings.Contains(msg, `"aaaa.aaa.aa"`) {
		t.Fatalf("the refusal does not carry the masked term, so the operator cannot tell WHICH of their entries tripped:\n%s", msg)
	}
	// Masking must not cost the rest of the refusal.
	for _, want := range []string{"crown-jewel term list", "withhold", "omit"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the masked refusal lost %q:\n%s", want, msg)
		}
	}
}
