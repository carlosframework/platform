package prompts

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/ledger/prompts/control"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
)

// allowedPayloadKeys IS the wire schema for a prompts chain entry payload.
// Same allowlist pattern as carbon, roadmap and milestones (Global Constraints
// §6.5): adding a field means updating this list FIRST.
//
// Two absences are the point of the shape rather than oversights: there is no
// blob KEY and no file NAME anywhere in it (ruling 6). The page builds every
// key from its own URL plus a sha out of the manifest, so a payload can never
// steer a reader's browser at another object.
//
// generated_at is HERE and in neither hashed document. A chain entry is written
// once per publish, so a clock in it costs nothing; a clock inside index.json
// or the manifest would re-address both blobs on every rebuild of an unchanged
// corpus. TestManifestAndIndexCarryNoClock pins the other half of that.
var allowedPayloadKeys = []string{
	"kind", "slug", "contributor", "source", "manifest_sha256",
	"files", "bytes", "sessions", "prompts", "summarised",
	"redactions", "redacted", "withheld", "omitted", "security_reviewed",
	"generated_at",
}

func contractPayload(t *testing.T) Payload {
	t.Helper()
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	st := newStore(t)
	return mustBuild(t, st, testOpts(root)).Payload
}

func TestPromptsPayloadKeysAllowlisted(t *testing.T) {
	raw, err := json.Marshal(contractPayload(t))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}

	allowed := make(map[string]bool, len(allowedPayloadKeys))
	for _, k := range allowedPayloadKeys {
		allowed[k] = true
	}
	for k := range got {
		if !allowed[k] {
			t.Fatalf("payload key %q is not in the allowlist %v — a new field needs a deliberate allowlist update", k, allowedPayloadKeys)
		}
	}
	// The loop above only catches an UNEXPECTED key; every allowlisted key must
	// also be PRESENT, or a field silently dropped from the wire passes clean.
	for _, k := range allowedPayloadKeys {
		if _, ok := got[k]; !ok {
			t.Fatalf("allowlisted key %q is absent from the payload: %s", k, raw)
		}
	}
	if len(got) != len(allowedPayloadKeys) {
		keys := make([]string, 0, len(got))
		for k := range got {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		t.Fatalf("payload has %d keys %v, want exactly %d", len(got), keys, len(allowedPayloadKeys))
	}
}

// TestPromptsPayloadCarriesNoBlobKey is ruling 6 as an assertion over the
// bytes: not one path separator, not one `ledgers/` prefix, not one file name.
func TestPromptsPayloadCarriesNoBlobKey(t *testing.T) {
	raw, err := json.Marshal(contractPayload(t))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, bad := range []string{"/", "ledgers", "blobs", ".json", ".jsonl"} {
		if strings.Contains(s, bad) {
			t.Fatalf("payload contains %q — the page must build every key from its own URL plus a sha, so no key, prefix or file name may travel in a payload: %s", bad, s)
		}
	}
}

func TestPromptsPayloadRedactedCarriesAllFourteenCategories(t *testing.T) {
	p := contractPayload(t)
	cats := redact.Categories()
	if len(cats) != 14 {
		t.Fatalf("the published vocabulary is %d categories, want 14 — this test is the count", len(cats))
	}
	if len(p.Redacted) != len(cats) {
		t.Fatalf("redacted has %d categories, want %d: %v", len(p.Redacted), len(cats), p.Redacted)
	}
	for _, c := range cats {
		if _, ok := p.Redacted[string(c)]; !ok {
			t.Fatalf("redacted is missing %q — every category publishes, zeros included: %v", c, p.Redacted)
		}
	}
	// Zeros must survive marshalling: a category dropped because it was zero
	// reads as "this corpus has no such rule", which is a different claim.
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"crown-jewel":0`) {
		t.Fatalf("a zero category vanished from the wire: %s", raw)
	}
}

func TestPayloadFitsPayloadCap(t *testing.T) {
	// MaxSessions-shaped totals: the payload is aggregate-only, so its size is
	// a function of its KEYS, not of the corpus. This test is what says so.
	p := contractPayload(t)
	p.Sessions = MaxSessions
	p.Prompts = MaxSessions * 200
	p.Files = MaxSessions + 8
	p.Bytes = MaxSessions * MaxPromptsShard
	p.Redactions = MaxSessions * 1000
	for k := range p.Redacted {
		p.Redacted[k] = MaxSessions * 1000
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > ledger.MaxPayload {
		t.Fatalf("payload is %d bytes at MaxSessions-shaped totals, over the %d cap", len(raw), ledger.MaxPayload)
	}
}

// TestIndexNoteVerbatim pins the honesty note the way Plan 3 pinned carbon's
// not_counted. The note is published data; changing it is changing what the
// corpus claims about itself, and that is a deliberate edit in two places.
func TestIndexNoteVerbatim(t *testing.T) {
	const want = "Every Claude Code session on this machine that the contributor chose to publish, as the prompts they typed and one-line machine-written gists of the replies. Credentials are redacted in place and counted per category below; personal redactions are the contributor's own and are counted the same way. Withheld sessions appear as tombstones with a reason and no content; omitted sessions appear only in the omitted count. Not published: assistant replies in full, tool inputs, tool results, and anything the reader could not confirm a human typed. Local transcripts prune after roughly a week, so the registry accrues per run and sessions predating this machine's first build are lost to pruning; sessions already published stay published, because the corpus is cumulative and the chain is append-only."
	if Note != want {
		t.Fatalf("Note drifted:\n got: %q\nwant: %q", Note, want)
	}
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	if res.Index.Note != want {
		t.Fatalf("index.json's note is not the pinned note: %q", res.Index.Note)
	}
}

// TestIndexCarriesEveryWhy is ruling 13: a redaction whose reason lives inside
// a binary is not a published reason.
func TestIndexCarriesEveryWhy(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))

	cats := redact.Categories()
	if len(res.Index.Why) != len(cats) {
		t.Fatalf("why has %d entries, want %d: %v", len(res.Index.Why), len(cats), res.Index.Why)
	}
	for _, c := range cats {
		got, ok := res.Index.Why[string(c)]
		if !ok {
			t.Fatalf("why is missing %q", c)
		}
		if got != redact.Why[c] {
			t.Fatalf("why[%q] is %q, want the redactor's own reason %q", c, got, redact.Why[c])
		}
	}
}

// corpusText is every staged byte of a build, concatenated — the search space
// for "this never reaches the corpus".
func corpusText(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	for name, body := range stagedFiles(t, dir) {
		b.WriteString(name)
		b.WriteString("\n")
		b.WriteString(body)
		b.WriteString("\n")
	}
	return b.String()
}

func TestCorpusCarriesNoAssistantReplyText(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	if !strings.Contains(longReply(), replyMarker) || len(longReply()) < 400 {
		t.Fatal("the fixture stopped being 400 chars of a distinctive marker")
	}
	if strings.Contains(corpusText(t, res.Dir), replyMarker) {
		t.Fatal("the assistant's reply text reached the corpus — an assistant turn publishes a gist and tool names, never the reply")
	}
}

func TestCorpusCarriesNoToolResults(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	if strings.Contains(corpusText(t, res.Dir), toolMarker) {
		t.Fatal("a tool input or result reached the corpus")
	}
}

func TestCorpusCarriesNoThinking(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	if strings.Contains(corpusText(t, res.Dir), thinkMarker) {
		t.Fatal("a thinking block reached the corpus")
	}
}

func TestCorpusCarriesNoHarnessWrappers(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	text := corpusText(t, res.Dir)
	if strings.Contains(text, harnessTag) || strings.Contains(text, "<system-reminder>") {
		t.Fatal("a harness wrapper reached the corpus")
	}
}

// TestCorpusFileNamesNeverReachThePayload is the same rule as the no-blob-key
// test, from the other side: the MANIFEST names files, and the manifest is a
// blob the chain commits to by hash.
func TestCorpusManifestNamesEveryStagedFile(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))

	staged := stagedFiles(t, res.Dir)
	for name := range staged {
		if name == ManifestFile {
			continue // the manifest cannot name its own hash
		}
		if _, ok := res.Manifest.Files[name]; !ok {
			t.Fatalf("staged file %q is not in the manifest %v", name, res.Manifest.Files)
		}
	}
	for name := range res.Manifest.Files {
		if _, ok := staged[name]; !ok {
			t.Fatalf("the manifest names %q, which is not in the corpus", name)
		}
	}
}

// TestWithheldSessionIsATombstoneEverywhere re-runs the tombstone rule over
// the whole staged corpus rather than one row.
func TestWithheldSessionIsATombstoneEverywhere(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, sessionOne, userLine("2026-08-03T09:14:02Z", "ZZWITHHELDPROMPTZZ"))
	o := testOpts(root)
	o.Controls = map[string]control.Control{
		sessionOne: {Mode: control.ModeWithhold, Reason: control.Security},
	}
	res := mustBuild(t, newStore(t), o)
	if strings.Contains(corpusText(t, res.Dir), "ZZWITHHELDPROMPTZZ") {
		t.Fatal("a withheld session's prompt text reached the corpus")
	}
}
