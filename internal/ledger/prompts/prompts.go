// Package prompts assembles the prompt registry: it wires transcript, redact,
// leakscan, control and store into spec §5.2's pipeline and emits the one
// chain entry payload a publish appends.
//
// This is the package where the fail-closed guarantee is actually enforced.
// Everything published passes the redactor, and everything the redactor
// produced passes an independently-written scanner before a single byte leaves
// the machine (§6.2, §6.5): the build writes into a staging directory,
// leakscan re-scans the finished bytes, and ONE hit aborts with nothing moved
// into place. There is no --force, no --skip-scan, and no partial output for
// an upload step to find.
//
// What publishes is the human's prompts and machine-written gists of the
// replies, and nothing else (ruling 1). No raw assistant output, no thinking
// blocks, no tool inputs, no tool results, no harness wrappers. The reader
// (internal/ledger/prompts/transcript) enforces most of that; corpusTurn
// enforces the rest by having nowhere to put a reply.
package prompts

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/ledger/prompts/control"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
	"github.com/carlosframework/platform/internal/ledger/prompts/transcript"
)

const Schema = 1

const (
	MaxSessions     = 5000           // index.json refuses above this rather than truncating
	MaxPromptsShard = 2 << 20        // prompts-NNN.json shard cap, half the blob cap
	MaxCorpusFile   = ledger.MaxBlob // nothing may exceed the write door's own cap
	LedgerName      = "prompts"
)

// The three caps as variables, so the refusal paths can be exercised against
// fixtures small enough to check into a repo. Nothing outside this package's
// tests changes them, and the tests that do are not parallel — the same trick
// transcript.maxLineBytes uses, for the same reason.
var (
	maxSessions     = MaxSessions
	maxPromptsShard = MaxPromptsShard
	maxCorpusFile   = MaxCorpusFile
)

// The corpus's file names. IndexFile and ManifestFile are logical names: they
// are rendered by the page as TEXT and never become part of a URL (ruling 2),
// because every object is fetched as blobs/<sha> built from the page's own
// address.
const (
	IndexFile    = "index.json"
	ManifestFile = "manifest.json"
	sessionExt   = ".jsonl"
)

// The published text caps are the READER's, not restated numbers: a per-prompt
// cap that drifted from the one the corpus was measured against would silently
// change how much a shard holds.
const (
	promptTextCap = transcript.MaxPromptText
	snippetCap    = transcript.MaxSnippet
)

// Note is the honesty statement published INSIDE index.json (ruling 13), the
// way Plan 3 published carbon's not_counted. A note that ships inside a binary
// is not a published note. Pinned verbatim by contract test.
const Note = "Every Claude Code session on this machine that the contributor chose to publish, as the prompts they typed and one-line machine-written gists of the replies. Credentials are redacted in place and counted per category below; personal redactions are the contributor's own and are counted the same way. Withheld sessions appear as tombstones with a reason and no content; omitted sessions appear only in the omitted count. Not published: assistant replies in full, tool inputs, tool results, and anything the reader could not confirm a human typed. Local transcripts prune after roughly a week, so the registry accrues per run and sessions predating this machine's first build are lost to pruning; sessions already published stay published, because the corpus is cumulative and the chain is append-only."

// SessionRow is one row of index.json. A WITHHELD session has date, prompt
// count and reason and NOTHING else — no snippets, no summary, no file, no
// byte count, no models (§6.3's tombstone). An OMITTED session has no row at
// all; only Totals.Omitted moves.
type SessionRow struct {
	ID          string         `json:"id"`
	Source      string         `json:"source"` // anonymous machine label, never a hostname
	Contributor string         `json:"contributor"`
	Models      []string       `json:"models"`
	StartedAt   string         `json:"started_at"`
	EndedAt     string         `json:"ended_at"`
	Prompts     int            `json:"prompts"`
	Withheld    string         `json:"withheld,omitempty"` // the §6.3 reason word
	Turns       int            `json:"turns,omitempty"`
	Bytes       int            `json:"bytes,omitempty"`
	Redactions  int            `json:"redactions,omitempty"`
	Redacted    map[string]int `json:"redacted,omitempty"` // per-category counts — the honesty mechanism
	Skipped     map[string]int `json:"skipped,omitempty"`  // what the reader would not publish, by reason
	Summary     string         `json:"summary,omitempty"`
	FirstPrompt string         `json:"first_prompt,omitempty"`
	LastPrompt  string         `json:"last_prompt,omitempty"`
	Reviewed    bool           `json:"security_reviewed,omitempty"`
}

// Totals is the index's aggregate block.
//
// Sessions is the number of ROWS — published sessions plus tombstones — so
// Prompts and Redactions are the sums of their columns and a reader can add
// them up and get the same numbers. Omitted sessions have no row and are
// counted only here.
type Totals struct {
	Sessions         int `json:"sessions"`
	Prompts          int `json:"prompts"`
	Redactions       int `json:"redactions"`
	Withheld         int `json:"withheld"`
	Omitted          int `json:"omitted"`
	SecurityReviewed int `json:"security_reviewed"`
	Summarised       int `json:"summarised"` // sessions carrying a Haiku line — what check's freshness reads
}

// Index is <slug>/index.json: the session list, the published reason for every
// category, and the honesty note. `why` ships here rather than in the viewer
// because a redaction whose reason lives inside a binary is not published.
type Index struct {
	Schema       int               `json:"schema"`
	GeneratedAt  string            `json:"generated_at"`
	Source       string            `json:"source"`
	Contributor  string            `json:"contributor"`
	Slug         string            `json:"slug"`
	Note         string            `json:"note"`
	Why          map[string]string `json:"why"`
	Totals       Totals            `json:"totals"`
	Sessions     []SessionRow      `json:"sessions"`
	PromptShards int               `json:"prompt_shards"`
}

// Manifest is the corpus manifest BLOB — the object the chain commits to.
// Files maps logical name → sha256; the name is rendered as TEXT by the page
// and never becomes part of a URL (ruling 2).
type Manifest struct {
	Schema      int               `json:"schema"`
	GeneratedAt string            `json:"generated_at"`
	Contributor string            `json:"contributor"`
	Slug        string            `json:"slug"`
	Source      string            `json:"source"`
	Totals      Totals            `json:"totals"`
	Files       map[string]string `json:"files"`
}

// Payload is the CHAIN ENTRY payload: the manifest's hash plus aggregates.
// No blob key, no file names — the page builds every key from its own URL plus
// a sha (the roadmap steering rule, one level deeper).
//
// Redacted carries every published category, zeros included. Its unit is the
// category's own: a marker for the thirteen in-line rules, and a SESSION for
// session-withheld, whose redaction is a whole session rather than a mark in
// one. Redactions is the in-place marker total alone — the number the session
// rows sum to — so the two are deliberately not the same arithmetic.
type Payload struct {
	Kind             string         `json:"kind"` // always "prompts"
	Slug             string         `json:"slug"`
	Contributor      string         `json:"contributor"`
	Source           string         `json:"source"`
	ManifestSHA256   string         `json:"manifest_sha256"`
	Files            int            `json:"files"`
	Bytes            int            `json:"bytes"`
	Sessions         int            `json:"sessions"`
	Prompts          int            `json:"prompts"`
	Summarised       int            `json:"summarised"`
	Redactions       int            `json:"redactions"`
	Redacted         map[string]int `json:"redacted"` // per-category, all fourteen, zeros included
	Withheld         int            `json:"withheld"`
	Omitted          int            `json:"omitted"`
	SecurityReviewed int            `json:"security_reviewed"`
	GeneratedAt      string         `json:"generated_at"`
}

// Summariser is the §8 seam, declared HERE rather than imported from
// internal/ledger/prompts/summarise: Go interfaces are structural, so the
// concrete summarise client satisfies this without prompts depending on the
// package that dials the network. A nil Summariser IS the no-key path — the
// build succeeds, rows fall back to their first prompt, and `carlos` runs on a
// box with no key forever.
type Summariser interface {
	Session(ctx context.Context, prompts []string) (string, error)
	Gists(ctx context.Context, replies []string) ([]string, error)
}

// BuildOpts is one build's whole input. Everything a control file contributes
// arrives ALREADY PARSED — a malformed control file must be discovered before
// a transcript is opened, not halfway through a redaction pass.
type BuildOpts struct {
	Root        string // transcript root
	Contributor string
	Source      string // carbon.SourceLabel() — one label space per machine
	Personal    control.Personal
	Controls    map[string]control.Control
	CrownJewels []string
	Threshold   int
	Sentinels   []string
	Summariser  Summariser // nil ⇒ no-key fallback
	Now         func() time.Time

	// DryRun builds, scans and reports, and writes NOTHING outside the staging
	// directory: no retained session, no summary or gist cache entry, and no
	// promotion. It exists because `carlos ledger prompts build -dry-run` is
	// the step the runbook tells an operator to read the corpus at, and a
	// "preview" that had already replaced the live corpus — or that had
	// spent a first run's Haiku budget into a cache the operator then decided
	// against — would not be one. The scan still runs: a dry run that skipped
	// §6.5 would report a corpus nobody had checked.
	DryRun bool
}

// BuildResult is what a successful build produced. Dir is the PROMOTED corpus,
// resolved through the live-build symlink, because that is the directory
// leakscan and an uploader can actually walk — or, under DryRun, the staging
// directory, which is the corpus the rest of this result describes.
type BuildResult struct {
	Index    Index
	Manifest Manifest
	Payload  Payload
	Dir      string   // the staged, leakscan-verified corpus (promoted unless DryRun)
	New      []string // sessions first seen this build
}

// corpusTurn is one published line of <session>.jsonl, and it is this
// package's privacy boundary the way transcript.contentBlock is that package's:
// there is no field an assistant's reply text can land in, so
// "the corpus carries no reply text" is a property of the TYPE rather than of
// a line of code somebody has to remember not to write. An assistant turn
// carries the gist and the tool NAMES (ops narrative, which §6.2 keeps) and
// nothing else; a user turn carries the redacted prompt.
type corpusTurn struct {
	N     int      `json:"n"`
	Role  string   `json:"role"`
	TS    string   `json:"ts"`
	Text  string   `json:"text,omitempty"`  // user only
	Gist  string   `json:"gist,omitempty"`  // assistant only
	Tools []string `json:"tools,omitempty"` // assistant only
}

// promptEntry is one row of a prompts shard: the same redacted text the
// session file carries, denormalised so the page's first screen is one fetch.
type promptEntry struct {
	Session string `json:"session"`
	N       int    `json:"n"`
	TS      string `json:"ts"`
	Text    string `json:"text"`
}

type promptShard struct {
	Schema  int           `json:"schema"`
	Shard   int           `json:"shard"`
	Prompts []promptEntry `json:"prompts"`
}

func shardName(i int) string { return fmt.Sprintf("prompts-%03d.json", i) }

// skipMap publishes the reader's refusals by reason, zeros omitted. A corpus
// that silently drops lines is not a working record; a map of six zeroes on
// every clean row is noise.
func skipMap(s transcript.SkipCounts) map[string]int {
	out := map[string]int{}
	for _, f := range []struct {
		name string
		v    int
	}{
		{"tool_results", s.ToolResults},
		{"harness_lines", s.HarnessLines},
		{"no_prompt_source", s.NoPromptSource},
		{"array_content", s.ArrayContent},
		{"overlong", s.Overlong},
		{"unparseable", s.Unparseable},
	} {
		if f.v > 0 {
			out[f.name] = f.v
		}
	}
	return out
}

// tallyMap turns the redactor's tally into the published per-category map,
// zeros omitted at ROW level (a row is a fact about one session) and included
// at TOTALS level (the aggregate is a statement about the whole vocabulary).
func tallyMap(t redact.Tally) map[string]int {
	out := map[string]int{}
	for k, v := range t {
		if v > 0 {
			out[string(k)] = v
		}
	}
	return out
}

// allCategories is the published vocabulary as a zeroed map — the shape every
// aggregate count starts from, so a category with nothing to report still
// publishes as an explicit zero rather than as an absence.
func allCategories() map[string]int {
	out := make(map[string]int, len(redact.Categories()))
	for _, c := range redact.Categories() {
		out[string(c)] = 0
	}
	return out
}

func addCounts(dst, src map[string]int) map[string]int {
	if dst == nil {
		dst = map[string]int{}
	}
	for k, v := range src {
		dst[k] += v
	}
	return dst
}

func sumCounts(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// markers is the published marker vocabulary as literal strings paired with
// the category each one names, built from the redactor's own category list so
// the two can never disagree about what a marker looks like.
var markers = func() []struct{ text, category string } {
	cats := redact.Categories()
	out := make([]struct{ text, category string }, len(cats))
	for i, c := range cats {
		out[i] = struct{ text, category string }{redact.Mark(c), string(c)}
	}
	return out
}()

// markerCatAt returns the category and byte length of a marker beginning
// exactly at s[i:], or ("", 0).
func markerCatAt(s string, i int) (string, int) {
	for _, m := range markers {
		if strings.HasPrefix(s[i:], m.text) {
			return m.category, len(m.text)
		}
	}
	return "", 0
}

// markerAt returns the byte length of a marker beginning exactly at s[i:], or 0.
func markerAt(s string, i int) int {
	_, n := markerCatAt(s, i)
	return n
}

// truncate caps s at max BYTES without ever cutting a ⟦redacted: …⟧ marker in
// half and without ever cutting a rune in half.
//
// Half a marker is worse than no marker: `⟦redacted: ema` is not a marker at
// all, so leakscan reports it as forged and refuses the build — and if it ever
// stopped refusing, a reader would be shown a redaction that names no
// category. The cut therefore retreats to the marker's START, dropping the
// whole marker rather than publishing a fragment of one.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 0 {
		return ""
	}
	// The ellipsis is what tells a reader the text was cut. A cap too small to
	// hold one drops it rather than overrunning the cap — the cap is the
	// promise, the ellipsis is the courtesy.
	tail := "…"
	if max < len(tail) {
		tail = ""
	}
	cut := max - len(tail)
	for i := 0; i < cut; {
		if n := markerAt(s, i); n > 0 {
			if i+n > cut {
				cut = i // the cut lands inside this marker
				break
			}
			i += n
			continue
		}
		i++
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + tail
}

// snippet is index.json's first/last prompt window.
func snippet(s string) string { return truncate(s, snippetCap) }

// sortRows orders the index newest-first, which is the order the page reads
// and the order the prompt shards are filled in. The id is the tie-break so
// two sessions that started in the same second do not swap places between
// builds — a corpus that differs run to run cannot be content-addressed.
func sortRows(rows []SessionRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].StartedAt != rows[j].StartedAt {
			return rows[i].StartedAt > rows[j].StartedAt
		}
		return rows[i].ID < rows[j].ID
	})
}
