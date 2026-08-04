# Open Ledgers — The Prompt Registry, the §6 Redaction Engine, and Haiku Summarisation

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 4 of the open-ledgers rollout (`docs/superpowers/specs/2026-08-03-open-ledgers-design.md` §9.4) — the prompt registry (§3.3), Eleven's `tools/prompt-registry.mjs` ported to Go, with §6 implemented in full: the ordered detector chain and its `⟦redacted: <category>⟧` markers (§6.2), personal budgets and session tombstones (§6.3), the mandatory centralised-service sweep, and the fail-closed post-build re-scan (§6.5). Haiku (§8) writes the ≤90-char session lines and ≤80-char reply gists from redacted text only, cached across runs and re-passed through current rules. The corpus publishes as content-addressed blobs with one chain entry per publish carrying the corpus manifest's hash (§2.4), gets a typed page, and adds the `prompts` line to `carlos ledger check` (§5.3). This is the largest slice and the last of the ledgers.

**Architecture:** Five small pure packages under `internal/ledger/prompts/` and one that assembles them, because the §6.5 contract is an *architectural* requirement, not a testing one: `transcript` reads content (and is a deliberately separate parser from `internal/ledger/carbon`'s, which is structurally banned from content), `redact` is the ordered detector chain as data, `leakscan` is an **independently implemented, broader** scanner that must not import `redact`, `control` parses the contributor's personal/sessions files and runs the crown-jewel sweep, `store` owns `~/.carlos/prompts/` (retained *redacted* corpus + summary caches + publish record), `summarise` is a raw `net/http` Haiku client with a no-key fallback, and `prompts` itself builds the corpus, verifies it through `leakscan`, and emits the payload. The CLI (`cli.go`) does all I/O as usual; publishing is blob-upload-then-append through the console door Plan 1 built, and the page reads the corpus through `keyOK`'s existing `blobs/` allowance with roadmap's no-blob-key steering rule — **the viewer's guard system needs no change at all.**

**Tech Stack:** Go stdlib only. `encoding/json` line decoding into content-bearing structs; `regexp` (RE2) for the detectors it can express and hand-written scanners for the three Eleven rules RE2 cannot (lookahead/lazy); `net/http` against `https://api.anthropic.com/v1/messages` with `claude-haiku-4-5`; `crypto/sha256` for blob addressing. Page assets: the existing hand-written `ledgers.html`/`ledgers.css`, no frameworks, no external requests.

**This is Plan 4 of the spec's rollout.** Plan 1 (`2026-08-03-open-ledgers-primitive.md`, PR #37) shipped the primitive, the blob door, and `PutBlob`. Plan 2 (`2026-08-03-open-ledgers-pages.md`, PR #41) shipped `ledger.Walk`, the chain read door, the roadmap blob-corpus pattern this plan generalises, and the viewer's `RENDERERS` table. Plan 3 (`2026-08-04-open-ledgers-carbon-contributors.md`, PR #42) shipped `internal/ledger/carbon` (whose `ScanTranscripts` walks the same tree this plan walks, for numbers only), `ledger.ScanAll`, and `carlos ledger check` with the `Report`/`Line` extension point this plan extends.

**Controller sign-off (2026-08-04):** rulings 1 (publish scope: prompts + gists, not whole transcripts — forced by the 4 MiB blob cap against an 18.55 MiB measured session; additive widening preserved), 4 (the `reviewed` disposition), and 9 (raw net/http for Haiku) are accepted; ruling 1 must be flagged prominently in the PR body as the operator's to overturn. The calibration measurements in this plan were produced by scanning this machine's own transcript archive with the crown-jewel term list — aggregate counts only; the scan is the same one `carlos ledger prompts sweep` will perform by design.

---

## Global Constraints

Carried from Plans 1–3, plus this plan's own. The transcript-content rules are the crown constraints and override anything below them.

### The crown constraints — transcript content

- **There are two transcript parsers in this repo and they never merge.** `internal/ledger/carbon`'s `record` struct has no field for content and cannot acquire one (its contract test is the allowlist). `internal/ledger/prompts/transcript`'s `line` struct reads content on purpose. They are separate packages, separate structs, separate tests, and **neither imports the other** — enforced by a test over `go list -deps`. The reason is not tidiness: carbon's parser is a *proof* that a public carbon row cannot carry a prompt, and that proof survives only while the struct has nowhere to put one. A shared "transcript reader" would delete the proof.
- **The registry publishes the human's prompts and machine-written gists of the replies, and nothing else.** No raw assistant output, no thinking blocks, no tool inputs, no tool results, no attachments, no `<system-reminder>`/`<task-notification>`/`<command-*>` harness wrappers, no compact-continuation summaries. See ruling 1 for the measurements and for how this reads against §6.2's word "whole".
- **A published turn's provenance is an allowlist, never a denylist.** A user line is published only when `promptSource ∈ {typed, queued, suggestion_accepted}`, `isMeta` is false, `toolUseResult` is absent, and `message.content` is a plain string. Anything else — including an *absent* `promptSource` — is excluded and counted. Fail-closed on an unrecognised shape is the whole posture: over-withholding is recoverable, publication is not (§6).
- **Everything published passes the redactor, and everything the redactor produced passes an independently-written scanner before a single byte leaves the machine.** The build writes to a staging directory, `leakscan` re-scans the finished bytes, and one hit aborts the build with a non-zero exit and nothing moved into place (§6.2, §6.5). There is no `--force`, no `--skip-scan`, and no partial output for an upload step to find.
- **Redaction is idempotent and cached material re-passes.** `Redact(Redact(s)) == Redact(s)` is a contract test. Every cached summary, every cached gist, and every *retained redacted session* re-passes through today's rules on every build, so a category added later reaches material redacted before it existed (§5.2, §8).
- **Local state holds redacted material only.** `~/.carlos/prompts/` (0700, files 0600) retains the redacted corpus, the caches and the publish record. It never holds an unredacted transcript, and it is never published. Raw transcripts are read and discarded within one build.
- **Publishing a machine's registry is that contributor's choice, and the tool reads only the machine it runs on** (§3.3). No verb in this plan reads another machine, another user's home directory, or a network transcript source. A machine with no `~/.carlos/prompts/` state is not a registry machine, and `check` says nothing to it.

### Carried

- **The fleet pipeline is not touched.** `status.Fleet`, `BuildFleet`, `PublishFleet`, `pageAssets`, `snapshot.go`, `contract_test.go` are read-only. **Final-review correction — this constraint was broken as written, and the breach was accepted.** `internal/status/assets/index.html` WAS edited by Task 11 (commits `6d528e0`, `969fbf9`): `fetchJSON`'s NDJSON `lines` mode — the reader for a `<session>.jsonl`, which `res.json()` cannot parse — lives inside the shared **nav block**, and `TestNavBlockIdenticalInBothPages` compares those bytes exactly, so a change to the door in `ledgers.html` is not optional in `index.html`. The controller accepted it: the alternative was a second network door on the ledger page, which is worse than an unused branch on the fleet page (the fleet page never asks for `lines`). **No fleet-pipeline file was touched** — the read-only list above held, and `internal/status/dryrun.go`'s change on this branch is Plan 2's (`d30e29a`), not this plan's. The corrected statement: this plan's `internal/status` edits are `assets/ledgers.html`, `assets/ledgers.css`, `ledgers_test.go`, **and the nav block of `assets/index.html`**. Recorded here rather than only in a commit message, because a Global Constraint that is false and looks true is what the next plan inherits.
- **Fail-closed, indistinguishably.** Every ledger path 404s unless the manifest reads, parses, says `public: true`, and names the ledger. `prompts` serves nothing until an operator runs `carlos ledger publish`.
- **Console-API-only writes, all-or-nothing chain accounting.** Blob uploads and appends go through the member-gated door; a chain scan that cannot account for every entry HEAD claims is a hard error.
- **Wire shapes are additive forever; published payload shapes get a contract test that IS the allowlist.** Adding a field means updating the test first (§6.5).
- **Repo-local and contributor-local input files are strict.** `DisallowUnknownFields` for JSON; the line-oriented `--personal`/`--sessions` files reject any line they do not fully understand rather than skipping it (a silently-ignored `withold` typo is a leaked session).
- **Page rules, non-negotiable:** text nodes only, never `innerHTML`; every chain-supplied key prefix-pinned through `keyOK`/`pathForKey`; every rendered URL through `safeHref`; same-origin only; **no remote images, ever** (carried verbatim from Plan 3 and load-bearing again here — a prompt can contain an image URL).
- Payload cap 64 KiB, **blob cap 4 MiB**, ledger names `^[a-z0-9][a-z0-9-]{0,63}$`, ≤64 published ledgers — enforced at the write door; nothing here relaxes them. (Ruling 5's corpus sharding existed because of the blob cap and was dropped at final review; the blob cap now bites only on a single `<session>.jsonl`, which `checkCaps` enforces.)
- Build gates before any commit: `go build ./... && go vet ./... && go test ./... -count=1` clean; `gofmt -l` clean for touched files. Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`.
- Commit messages area-prefixed (`ledger:`, `console:`, `status:`, `cli:`, `docs:`), ending with `Co-Authored-By: Claude Fable 5 <noreply@anthropic.com>`.
- **No new module dependency.** `GOPROXY=off` in the build sandbox is not the only reason (see ruling 9), but it is a sufficient one.

---

## Design decisions (settled here, with rationale)

1. **The published scope is human prompts + Haiku reply gists; the corpus file is still `<session>.jsonl` and still one JSON object per turn.** Measured on this machine, 2026-08-04, over the last seven days (the live prune-horizon window, 91 transcript files):

   | material | count | bytes |
   |---|---:|---:|
   | human prompts (`typed`/`queued`/`suggestion_accepted`) | 863 | **0.15 MiB** |
   | assistant text blocks | 5 687 | 2.49 MiB |
   | assistant `tool_use` inputs | 20 510 | 18.32 MiB |
   | user `tool_result` + other user lines | 22 130 | 93.67 MiB |
   | non-message meta lines | 53 067 | 29.55 MiB |

   The whole tree is **872 MiB across 1 643 files**, with a single session at **18.55 MiB** against a **4 MiB blob cap**. Publishing redacted whole transcripts is therefore three separate failures at once: it does not fit the primitive's cap, it puts ~7.5 GiB/year into a versioned public bucket that has no delete verb, and 99.8% of those bytes are machine-generated file contents and command output — precisely the material a credential detector chain is worst at and where §6.3's "the narrative maps the defences" hazard actually lives. §6.2's "published *whole*" is making an argument about the **redaction bar** (credentials-only, not aggregate-only — "hostnames and ops narrative stay"); the *line scope* is genuinely open in the spec, and §6's own tiebreak ("over-withholding is recoverable; publication is not") resolves an open question in the withholding direction. Eleven published whole transcripts via `aws s3 sync` to an uncapped bucket with no chain; CARLOS has neither. The corpus file keeps §3.3's name and its one-object-per-line shape so a later plan can widen the scope additively with no wire change. **This is the plan's biggest ruling and the one most worth the operator overturning if they disagree** — see ruling 1.

2. **The corpus is a set of content-addressed blobs plus one chain entry carrying the manifest's hash — no blob key ever appears in a payload.** Eleven's `prompts/<slug>/<file>` tree becomes: every corpus file uploaded as `blobs/<sha256>`, a **corpus manifest** blob mapping logical name → sha (Eleven's `manifest.sha256.json`, promoted to the thing the chain commits to), and one entry whose payload carries `manifest_sha256` plus aggregate counts. The page reads `entry.manifest_sha256` → builds `ledgers/<sqid>/<app>/prompts/blobs/<sha>` **from its own URL** → `pathForKey` → manifest → each file by its sha, same construction. This is roadmap's `blob_sha256`-only steering rule (Plan 2 ruling 11) applied one level deeper: a filename out of tenant JSON is rendered as *text* and never becomes part of a URL, so a corpus can never steer a reader's browser at another object. `keyOK` already allows `blobs/`, and `CHAIN_KEY_RE`'s tail charset already accepts a bare 64-hex sha — **the guard system needs no change**, which is the strongest available evidence that Plan 2 drew the boundary in the right place.

3. **The corpus is cumulative and rebuilt from retained redacted material, not re-derived from raw transcripts.** Eleven's build re-read the raw tree every run, so a session pruned from `~/.claude/projects` silently vanished from the next corpus (and `s3 sync --delete` then deleted it from the bucket). CARLOS's chain is append-only and blobs are immutable, so a shrinking corpus would instead publish a *new manifest that lists fewer sessions than the last one* — a worse artefact, because the history would show material being withdrawn. So: each build merges newly-discovered raw sessions into `~/.carlos/prompts/<slug>/sessions/<id>.jsonl` (already redacted) and rebuilds from the retained set. The pleasant consequence is that §5.2's "cached summaries re-pass through current redaction rules" generalises to "the *whole retained corpus* re-passes", which is exactly what a fail-closed rebuild needs, and the state directory provably never holds unredacted content.

4. **Cache keys: session summaries key on `<id>:<turns>`, reply gists key on `<id>:<n>`.** §5.2's guarantee is that append-only transcripts make cache keys never go stale. A session *summary* is a function of all of that session's prompts, so it must invalidate when the session grows — the published turn count is the cheapest honest version-of-the-whole (Eleven used `id:lines`). A *gist* is a function of one turn whose bytes never change once written, so the turn ordinal alone is a permanent key and a growing session never re-pays for gists it already has. Both caches survive transcript pruning because they live in `~/.carlos/prompts/`, and both re-pass through today's redaction rules on every load.

5. **~~`prompts.json` shards~~; `index.json` refuses rather than truncating.** **Final-review ruling: the shards were dropped.** The page never reads a prompts document — it walks manifest → index.json for the session list and fetches one `<session>.jsonl` on click, which is lazy, bounded by the session the reader opened, and already the whole access pattern. A denormalised prompts.json was an inheritance from Eleven's page, not a CARLOS requirement, and publishing it would put every prompt in the corpus **twice, permanently, in a store with no delete verb**. So: no `prompts.json`, no `prompts-NNN.json`, no `MaxPromptsShard`, no `Index.PromptShards`. The corpus is the session files, `index.json` and the manifest. The `index.json` half of this ruling stands unchanged. Originally: `prompts.json` accumulates every prompt at a 1 200-byte text cap — measured, ~1 MiB per week of this machine's work, so it crosses the 4 MiB blob cap inside a quarter — written as `prompts-000.json`, `prompts-001.json`, … each capped at 2 MiB, newest-first. `index.json` (one row per session, ~400 B) crosses 2 MiB at roughly 5 000 sessions; rather than shard a document the page needs whole, `BuildCorpus` **refuses** over `MaxSessions` naming the number and the remedy (omit or archive older sessions), because §6.1's "omitted, never zeroed or guessed" applies to a truncated index just as much as to a truncated count.

6. **The detector chain is an ordered slice of `{Category, Detector}` because RE2 cannot express three of Eleven's eleven rules.** Go's `regexp` has no lookahead and no lazy-with-lookahead, so `high-entropy` (two rules built entirely from three lookaheads), `auth-header` (negative lookahead on the value), and `claude-local-md` (lazy body terminated by a lookahead alternation) cannot be ported as regexes. `Detector` is therefore an interface returning match spans, satisfied by a regexp adapter *and* by hand-written scanners — which is also what makes the chain inspectable as data, orderable, and testable rule-by-rule. This is a hard technical finding, not an aesthetic preference, and it is why "detector chain as data" is the design rather than a `[]*regexp.Regexp`.

7. **`leakscan` is a different package, a different algorithm, and a broader net — and a test proves it does not import `redact`.** Eleven's verifier reuses `RULES`, and its own source comments record the consequence: a personal string leaked three times because the rule that was supposed to redact it could not match its own text, so the verifier could not catch what the rule missed. Independence here is achieved four ways: (a) a separate package with a compile-time-checkable import graph (`TestLeakscanDoesNotImportRedact` shells `go list -deps`); (b) a **superset, deliberately looser** rule set — entropy floor 24 instead of 36, `email` without the TLD anchor, any `-----BEGIN` line at all, any 20+ char base64 run, plus literal-substring checks for every personal-file entry, every `claude-local-md` sentinel, and every crown-jewel term; (c) a different implementation of the shared idea — `redact`'s entropy detector is a charset-run + case/digit-class test, `leakscan`'s is Shannon entropy over a sliding window plus a charset test, so one bug does not reproduce in the other; (d) it scans **both** representations — parsed strings (symmetric with the redactor, so escape sequences don't manufacture matches) *and* the raw serialized bytes with the literal set (where escape artefacts are irrelevant and a `A`-encoded secret would still be caught). Its job is to *refuse*, so a false positive costs a build, never a leak. `TestLeakscanCatchesKnownRedactorBlindSpots` plants the std-base64-split case Eleven documents as a known miss and asserts the scanner catches it — that test is the proof the two are not the same code.

8. **The crown-jewel sweep is mandatory in code, and it produces a *disposition requirement*, not an automatic blackout.** §6.3 says the centralised-service case is mandatory; Eleven implemented it as an advisory `grep -c … >= 3` that a human pasted into their sessions file. Measured over 91 recent transcripts on this machine: scoring a CARLOS crown-jewel term list against **whole raw transcripts** flags **35 of 91 files**, one at 179 hits; scoring against **the published material only** flags **1 of 91**, with a single distinct term. So neither pure option works: score the published bytes and the mandatory sweep is decorative; score the raw transcript and auto-withhold and 38% of sessions vanish over material that is never published anyway. The resolution: **score the raw transcript** (the risk §6.3 names is the *narrative*, and the narrative lives in the transcript the contributor remembers writing), and make a flagged session **unpublishable until it carries an explicit disposition** in the sessions file — `withhold <id> security`, `omit <id>`, or the new `reviewed <id> <note>`. The build fails closed listing every undisposed flag. `reviewed` counts publish in the index as `security_reviewed`, so the escape hatch has the same honesty mechanism the personal budget has. And it is a **content term list, never project-name matching**: this repo *is* the console and the edge, so a project-path rule would withhold every platform session and publish only the sessions that touch nothing important — the exact inverse of a transparency ledger.

9. **Haiku goes over raw `net/http`, not the Anthropic Go SDK.** The general default is the official SDK, and it exists for Go; three things override it here. (a) `carlos` is one static binary shipped to every box; the SDK and its transitive deps would be linked into it for an optional path used by one contributor-machine subcommand. (b) The build sandbox runs `GOPROXY=off`, so a new module cannot be fetched during implementation at all. (c) The call is genuinely one shape — `POST /v1/messages`, three headers, `{model, max_tokens, messages:[{role:"user",content:"…"}]}`, read `content[].text` — and the injectable-`Do` seam it needs is the same seam every other collector in `internal/ledger` already uses for its fixture tests. If the registry ever needs streaming, batching, or tool use, that is the point to revisit; a follow-up note goes in the runbook. **The operator can overturn this**; nothing else in the plan depends on it.

10. **`check`'s prompts line reports summarised-ness, and stays silent on a machine that never opted in.** §5.3: sessions present locally but *absent or unsummarised* in the published corpus. It reads the local index and the head entry's counts — no content read, no redaction pass, no Haiku call, so it is as fast as carbon's line. A machine with no `~/.carlos/prompts/` state renders `n/a — this machine has no prompt corpus; publishing is a contributor's own choice`, never `owed`: §3.3 makes publishing opt-in, so the nag must follow that choice and never precede it.

11. **Five Plan-3 carries land here.** `chainVerificationFailedMsg` moves to `internal/ledger` (Task 1) because this plan adds a third console-reading consumer and the CLI→console import edge exists only for one string; `check -source` lands with the new check line (Task 10) since both edit the same producer set; `ledgerEntriesFunc`/`milestones.SeenIDs` retire in the sweep (no production callers since Plan 3 Task 1); `Sum()`'s missing `Period.Valid` guard becomes a doc comment plus a guard in Task 1.

12. **The build never publishes and the publish never builds.** `carlos ledger prompts build` is offline-capable, writes only local state, and is the thing that can be run repeatedly and reviewed. `carlos ledger prompts publish` uploads what the last build produced and appends one entry — and refuses if the staged corpus does not re-verify under `leakscan` at publish time, so the fail-closed gate applies to the bytes actually going up rather than to bytes that passed an hour ago.

---

### Task 1: Carries, and `internal/ledger/prompts/transcript` — the content reader

**Goal:** Close the carries that sit on this plan's path, and build the *other* transcript parser — the one that reads content — with the separation from `internal/ledger/carbon` proven mechanically rather than asserted in a comment.

**Files:**
- Create: `internal/ledger/prompts/transcript/{transcript.go, discover.go}` + `{transcript_test.go, discover_test.go, separation_test.go}` + `testdata/projects/…` (a miniature tree: one session with typed/queued/suggestion_accepted/system/meta user lines, one `<session>/subagents/*.jsonl`, one array-content user line, one `tool_result` line, one line with no `promptSource`, one compact-continuation, one torn tail line, one overlong line, one planted secret in a tool result)
- Modify: `internal/ledger/ledger.go` (add `ChainVerificationFailedMsg`), `internal/console/apiledger.go` (use it), `apimode.go` (drop the `console` import edge), + their tests
- Modify: `internal/ledger/carbon/scan.go` (`Sum` doc warning + `Period.Valid` guard — Plan 3 carry)

**Interfaces:**

```go
// Package transcript reads Claude Code transcript CONTENT — the human's
// prompts and the assistant's text — from the machine it runs on. It is
// deliberately a SEPARATE parser from internal/ledger/carbon's, which reads
// the same files for usage numbers and whose record struct has nowhere to
// put content. Two parsers, because carbon's inability to see a prompt is a
// PROOF that a public carbon row cannot carry one, and a shared reader would
// delete that proof. separation_test.go enforces that neither imports the
// other. Spec §3.3, §5.2.
package transcript

const (
    MaxLineBytes    = 16 << 20
    MaxFiles        = 20000
    MaxPromptText   = 1200 // published per-prompt cap (prompts.json)
    MaxSnippet      = 240  // index.json first/last prompt snippet
    MaxReplySource  = 1500 // assistant text handed to the gist summariser
    MinReplyChars   = 200  // below this a reply is not "substantial" (§8)
)

// PromptSources is the ALLOWLIST of promptSource values that mean "a human
// typed this". Measured over 91 recent transcripts: typed 429, queued 40,
// suggestion_accepted 42 — against system 411 (<task-notification>), absent
// 311 (slash commands, compact continuations, local-command-stdout,
// interrupt stubs) and isMeta 220. An ABSENT promptSource is excluded and
// counted, never guessed at: fail-closed is the posture, and every transcript
// inside the ~1 week prune horizon carries the field.
var PromptSources = []string{"typed", "queued", "suggestion_accepted"}

// Turn is one published turn. Text is RAW here and redacted by the caller —
// this package never redacts, so a reader of redact_test.go can see exactly
// what the redactor was handed.
type Turn struct {
    N     int      // 1-based ordinal within the session; the gist anchor key
    Role  string   // "user" | "assistant"
    TS    string   // RFC3339 as written
    Text  string   // user: the prompt. assistant: text blocks joined, gist SOURCE only
    Tools []string // assistant only: sorted DISTINCT tool NAMES used in the turn.
                   // Names are ops narrative (§6.2 keeps that); inputs and
                   // results are neither read into Text nor published.
}

// Session is one transcript file's published shape plus what it took to read.
type Session struct {
    ID        string // the file's basename — the session id
    Path      string
    StartedAt string
    EndedAt   string
    Models    []string // sorted; "<synthetic>" excluded
    Turns     []Turn
    Prompts   int
    Skipped   SkipCounts
}

// SkipCounts is what the reader refused to publish and why. Published as
// aggregate counts in index.json: a corpus that silently drops lines is not
// a working record.
type SkipCounts struct {
    ToolResults    int
    HarnessLines   int // isMeta, <system-reminder>, <task-notification>, <command-*>, compact continuations
    NoPromptSource int
    ArrayContent   int
    Overlong       int
    Unparseable    int
}

func ReadSession(path string) (*Session, error)

// Discover walks root recursively — subagent transcripts live at
// <project>/<session>/subagents/*.jsonl and 92% of files are down there —
// and returns every .jsonl path, sorted. Unlike carbon's scan there is NO
// mtime window: a build is cumulative over whatever is still on disk, and a
// file untouched since the last build still has to be diffed against the
// retained corpus.
func Discover(root string, max int) ([]string, error)

// DefaultRoot mirrors carbon.DefaultRoot's resolution ($CLAUDE_PROJECTS_DIR,
// else ~/.claude/projects) WITHOUT importing carbon — see the package doc.
func DefaultRoot() (string, error)
```

The line struct, in full — this one reads content on purpose, and every field is here because something published needs it:

```go
type line struct {
    Type          string          `json:"type"`
    Timestamp     string          `json:"timestamp"`
    IsMeta        bool            `json:"isMeta"`
    PromptSource  string          `json:"promptSource"`
    ToolUseResult json.RawMessage `json:"toolUseResult"` // presence only; never decoded
    Message       struct {
        Role    string          `json:"role"`
        Model   string          `json:"model"`
        Content json.RawMessage `json:"content"` // string OR array; shape-tested
    } `json:"message"`
}
```

Assistant content decodes into `[]struct{ Type, Text, Name string }` — `text` blocks join into `Turn.Text`, `tool_use` blocks contribute `Name` to `Turn.Tools` and nothing else, and `thinking` blocks are matched by type and discarded without their field ever being read.

`separation_test.go` runs `go list -deps ./internal/ledger/prompts/transcript` and asserts `internal/ledger/carbon` is absent, and the reverse.

**Test cases (by name):** `TestReadSessionKeepsOnlyAllowlistedPromptSources`, `TestReadSessionExcludesAbsentPromptSourceAndCountsIt`, `TestReadSessionExcludesToolResults`, `TestReadSessionExcludesIsMetaLines`, `TestReadSessionExcludesHarnessWrappers` (sub-cases: `<system-reminder>`, `<task-notification>`, `<command-name>`, `<local-command-stdout>`, `[Request interrupted`, `This session is being continued from`), `TestReadSessionExcludesArrayContentUserLines`, `TestReadSessionJoinsAssistantTextBlocksOnly`, `TestReadSessionNeverReadsThinking` (planted thinking text appears in no `Turn`), `TestReadSessionCollectsToolNamesNotInputs`, `TestReadSessionTurnOrdinalsAreContiguous`, `TestReadSessionSurvivesTornTailLine`, `TestReadSessionCountsOverlongLines`, `TestReadSessionRecordsModels`, `TestDiscoverFindsSubagentTranscripts`, `TestDiscoverRefusesTooManyFiles`, `TestDiscoverIsSorted`, `TestTranscriptAndCarbonDoNotImportEachOther`, root/console: `TestChainVerificationMessageHasOneDefinition`

**Done when:** `go test ./internal/ledger/prompts/... ./internal/ledger/... ./internal/console/ . -count=1` green; `go list -deps` shows no edge between the two parsers in either direction, and no `internal/console` import in `apimode.go` for the message constant.

---

### Task 2: `internal/ledger/prompts/redact` — the §6.2 detector chain

**Goal:** §6.2 in code: the ordered chain, the markers, the per-category tally, idempotency, and the personal budget that runs ahead of the mechanical rules.

**Files:**
- Create: `internal/ledger/prompts/redact/{redact.go, rules.go, entropy.go, localmd.go, personal.go}` + `{redact_test.go, rules_test.go, entropy_test.go, contract_test.go}` + `testdata/{secrets.txt, personal.txt}`

```go
// Package redact implements spec §6.2's detector chain and §6.3's personal
// budget. The bar is CREDENTIALS-ONLY: hostnames and ops narrative stay
// (instance hostnames are public record via Certificate Transparency);
// secrets never do. Every redaction is an in-place ⟦redacted: <category>⟧
// marker with a published per-category count.
package redact

// Category is the published vocabulary. Fourteen names reach a corpus: the
// ELEVEN §6.2 detector categories, §6.3's `personal` (which runs FIRST, ahead
// of the chain) and `session-withheld` (a whole-session tombstone, not an
// in-line marker), and CARLOS's `crown-jewel` — the §6.3-mandatory
// centralised-service case, which this deployment names because §6.3 requires
// it and Eleven's list was Eleven's. §6.2 itself numbers only its own eleven;
// the drift between "the 11 numbered detectors" and "the 14 published
// categories" is real and this is where it is reconciled.
type Category string

const (
    Personal        Category = "personal"        // §6.3 — runs first
    ClaudeLocalMD   Category = "claude-local-md" // §6.2 #1
    PrivateKey      Category = "private-key"     // §6.2 #2
    BinaryPayload   Category = "binary-payload"  // §6.2 #3
    APIKey          Category = "api-key"         // §6.2 #4
    JWT             Category = "jwt"             // §6.2 #5
    URLToken        Category = "url-token"       // §6.2 #6
    Email           Category = "email"           // §6.2 #7
    AuthHeader      Category = "auth-header"     // §6.2 #8
    EnvSecret       Category = "env-secret"      // §6.2 #9
    KVSecret        Category = "kv-secret"       // §6.2 #10
    HighEntropy     Category = "high-entropy"    // §6.2 #11
    SessionWithheld Category = "session-withheld" // §6.3 tombstone
    CrownJewel      Category = "crown-jewel"      // §6.3 mandatory case
)

// Why is the published reason per category — it ships INSIDE index.json, not
// in the viewer, because a redaction whose reason lives in a binary is not a
// published reason. Pinned verbatim by contract test.
var Why = map[Category]string{ /* … */ }

func Mark(c Category) string // "⟦redacted: " + c + "⟧"

// Span is a half-open byte range plus what replaces it. Keep is the prefix a
// rule preserves (a param name, an env var name, a header name) so the
// LABEL survives and only the VALUE is redacted; Tail likewise (kv-secret's
// closing quote).
type Span struct{ Start, End int; Keep, Tail string }

// Detector finds every span a category claims in s, in order, non-overlapping.
// It is an INTERFACE, not a *regexp.Regexp, because Go's RE2 has no lookahead
// and no lazy-with-lookahead, and THREE of Eleven's rules are built from them:
// both high-entropy rules (three lookaheads each), auth-header (negative
// lookahead rejecting a bare Bearer/Basic/token), and claude-local-md (lazy
// body terminated by a lookahead alternation). Those three are hand-written
// scanners; the rest are regexp adapters.
type Detector interface{ Find(s string) []Span }

type Rule struct {
    Category Category
    Detector Detector
}

// Chain is the §6.2 order, verbatim: structural blocks first so ONE marker
// replaces a whole runbook or image rather than a thousand token-shaped
// shreds, the entropy backstop last so a labelled secret is named by its
// contextual rule rather than swallowed anonymously.
func Chain(personal []Rule) []Rule

// Redactor holds the compiled chain plus the CLAUDE.local.md sentinels.
type Redactor struct{ rules []Rule; sentinels []string }

func New(personal PersonalBudget, sentinels []string) (*Redactor, error)
// (Final-review correction: the plan's own API block self-collided — `Personal`
// in this package is the Category constant `Personal Category = "personal"`
// above, so the budget type is `redact.PersonalBudget`. `control.Personal` is
// an alias to it. New also returns an error: it refuses a personal entry that
// collides with a label keyword, and a sentinel too short to be anything but a
// corpus-wide delete.)

// Tally is the per-category count published per session. It is §6.3's honesty
// mechanism for the personal budget and §6.2's for everything else: a row with
// three personal redactions reads very differently from one with three hundred.
type Tally map[Category]int

// String redacts s, adding to tally. Idempotent: re-redacting redacted text is
// a fixed point, proven by contract test — no detector matches a marker, and
// kv-secret's value class explicitly excludes ⟦ so a redacted value cannot be
// re-wrapped.
func (r *Redactor) String(s string, tally Tally) string

// Sentinel check runs AFTER the chain: a phrase that lives only in
// CLAUDE.local.md surviving the block scanner means the scanner missed a
// variant, so the WHOLE containing string is replaced, annotated. Fail-closed
// on the tool's own bug.
```

The chain's exact semantics, in order:

| # | category | detector | semantics |
|---|---|---|---|
| 0 | `personal` | literal + optional pattern | one entry per non-blank, non-`#` line of `--personal`; a `/re/` line yields **two** rules — the literal `/re/` text first, then the compiled pattern — so a path-shaped literal is never silently reinterpreted as a pattern it cannot match. Case-insensitive. Runs first so a personal phrase wins whole rather than being shredded by a later rule. |
| 1 | `claude-local-md` | hand-written | finds a line matching `Contents of …CLAUDE.local.md…`, then consumes forward to the next line beginning `Contents of `, `# userEmail`, `# currentDate`, or EOF. Plus post-chain sentinel substrings. |
| 2 | `private-key` | regexp ×2 | `-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)` (RE2 lazy with a *literal* alternation terminator is fine — no lookahead); `\bAGE-SECRET-KEY-1[A-Z0-9]{8,}` |
| 3 | `binary-payload` | regexp | `(data:[a-z0-9.+/-]+;base64,)?[A-Za-z0-9+/=\n]{1024,}` |
| 4 | `api-key` | regexp ×7 | `\bsk-ant-[A-Za-z0-9_-]{8,}`; `\b(sk|rk|pk)_(live|test)_[A-Za-z0-9]{8,}`; `\bwhsec_[A-Za-z0-9]{8,}`; `\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`; `\bgithub_pat_[A-Za-z0-9_]{20,}`; `\bxox[a-z]-[A-Za-z0-9-]{10,}`; `\b(AKIA|ASIA)[A-Z0-9]{16}\b` |
| 5 | `jwt` | regexp | `\beyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\b` |
| 6 | `url-token` | regexp, `Keep` group | `(?i)([#?&](token|secret|key|auth|access_token|invite)=)[A-Za-z0-9._~%-]{6,}` — keeps the param name |
| 7 | `email` | regexp | `\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b` |
| 8 | `auth-header` | **hand-written** | regexp finds `(?i)((Authorization|X-Api-Key|X-Auth-Token)["']?\s*[:=]\s*["']?(Bearer\s+|Basic\s+|token\s+)?)([A-Za-z0-9._~+/=-]{6,})`, then the scanner **drops any match whose value group is exactly `Bearer`/`Basic`/`token`** — RE2 has no `(?!…)`, so the rejection is a post-filter. Keeps the header + scheme prefix. |
| 9 | `env-secret` | regexp, `Keep`+`Tail` | `\b([A-Z][A-Z0-9_]*(TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIALS?|APIKEY|API_KEY|PRIVATE_KEY|KEY))=(["']?)[^\s"']{6,}\2` — keeps `NAME=` and the quote, redacts the value. RE2 has no backreferences: the trailing `\2` is matched by the hand-written wrapper comparing the captured quote, not by the regex. |
| 10 | `kv-secret` | regexp, `Keep`+`Tail` | `(?i)("(password|token|secret|credential|api_key|admin_token)"\s*:\s*")([^"⟦]{6,})(")` — the `⟦` exclusion is what makes re-redaction a fixed point |
| 11 | `high-entropy` | **hand-written ×2** | scan maximal runs of `[A-Za-z0-9_+-]`, redact those ≥36 chars containing ≥1 upper, ≥1 lower and ≥1 digit; and maximal runs of `[A-Za-z0-9+/]` ≥44 with the same class test. Pure hex (git SHAs) and UUIDs never mix case, so they survive. Both are documented over-redactors: ciphertext samples, wrapped keys and message ids look exactly like tokens, and losing them from a public copy costs nothing. |

`Redactor.Walk(v any, tally Tally) any` redacts recursively over decoded JSON, **including object keys** — tool output serialises hostname→stats maps and the like, and a key is content.

**Test cases (by name):** `TestChainOrderMatchesSpec62` (the exact category sequence, asserted against a literal list — the test IS the order), `TestEveryCategoryHasAWhy`, `TestWhyTextVerbatim`, one `TestRedacts<Category>` per category with positive and negative fixtures, `TestPersonalRunsBeforeMechanicalRules`, `TestPersonalSlashLineMatchesItselfLiterally`, `TestPersonalIsCaseInsensitive`, `TestAuthHeaderDoesNotRedactABareSchemeWord`, `TestEnvSecretPreservesTheVariableName`, `TestEnvSecretMatchesTheClosingQuote`, `TestKVSecretPreservesTheFieldName`, `TestURLTokenPreservesTheParamName`, `TestHighEntropySparesGitSHAsAndUUIDs`, `TestHighEntropyCatchesMixedCase36`, `TestClaudeLocalMDBlockEndsAtNextSection`, `TestClaudeLocalMDSentinelNukesTheWholeString`, `TestWalkRedactsObjectKeys`, `TestTallyCountsPerCategory`
Contract: `TestRedactionIsIdempotent` (`Redact(Redact(x)) == Redact(x)` over the whole fixture corpus), `TestMarkersAreNeverRedacted` (a string of only markers yields an empty tally), `TestPlantedSecretsNeverSurvive` (one fixture per key format, plus a planted email, a PEM block, a JWT, an `AKIA…`, an `sk-ant-…` and a 43-char mixed-case token — none appears in the output bytes), `TestMarkerTextVerbatim`

**Done when:** `go test ./internal/ledger/prompts/redact/ -count=1` green; every one of the fourteen categories has at least one positive and one negative test; the idempotency test runs over the same fixture file the leak test uses.

---

### Task 3: `internal/ledger/prompts/leakscan` — the independent fail-closed scanner

**Goal:** §6.5's re-scan, built so that it cannot share the redactor's blind spots — a different package, a different rule set, a different algorithm, and a test that proves the redactor's known misses are caught.

**Files:**
- Create: `internal/ledger/prompts/leakscan/{leakscan.go, rules.go, entropy.go}` + `{leakscan_test.go, independence_test.go, blindspot_test.go}` + `testdata/`

```go
// Package leakscan is the fail-closed post-build verifier (spec §6.2's "the
// tool re-scans its own output with the identical detector set and refuses to
// emit the corpus on any surviving hit", §6.5). It deliberately does NOT
// import internal/ledger/prompts/redact.
//
// A verifier that shares the redactor's rules cannot catch what a rule
// couldn't match — Eleven's own source records a personal string that leaked
// three times for exactly that reason. So this package re-implements the same
// IDEA with a wider net and a different algorithm: its job is to refuse, and a
// false positive costs one build while a false negative is public forever.
package leakscan

// Hit is one finding: what tripped, and where. Path is a JSON pointer-ish
// trail; Excerpt is a masked 24-char window, never the secret itself — a
// verifier that prints the credential to the terminal is its own leak.
type Hit struct {
    Rule    string
    File    string
    Path    string
    Excerpt string
}

// Literals are exact substrings this scan refuses outright: every personal-file
// entry, every CLAUDE.local.md sentinel, every crown-jewel term. Literals need
// no pattern to match themselves, which is precisely the class the redactor's
// pattern rules can miss.
type Config struct {
    Literals  []string
    Sentinels []string
}

// Scan checks one finished corpus file BOTH ways: decoded (so escape
// sequences don't manufacture matches, symmetric with how the redactor walked
// the strings) and raw (so a \u-escaped secret the decoder would have hidden
// from a parsed-string scan is still caught by the literal set). Markers are
// blanked to a single space first, so a redacted value must leave nothing
// behind that still detects, and a marker can never join two innocent runs
// into a match.
func Scan(cfg Config, name string, data []byte) []Hit

// ScanDir scans every file in a staged corpus directory. Any hit at all is a
// refusal — there is no threshold and no allowlist.
func ScanDir(cfg Config, dir string) ([]Hit, error)
```

Its rules are a **deliberately looser superset**, and the file says so rule by rule: entropy floor **24** (redactor: 36) via **Shannon entropy ≥ 3.4 bits/char over a sliding 24-char window** plus a charset test — a different algorithm from the redactor's class-membership scan, so a bug in one does not reproduce in the other; `email` without the TLD anchor; **any** line containing `-----BEGIN`; any base64-charset run ≥ 20; every `api-key` prefix without its length floor; plus the whole `Literals` set. It also flags `⟦redacted:` markers with an unknown category name — a marker the redactor never writes means something forged one.

**Test cases (by name):** `TestScanFindsEveryPlantedSecretShape`, `TestScanIgnoresRedactionMarkers`, `TestScanBlanksMarkersBeforeMatching` (two innocent runs either side of a marker must not join into a hit), `TestScanChecksObjectKeys`, `TestScanChecksRawBytesForLiterals` (a `A`-escaped literal is caught in raw mode and would be missed in decoded mode), `TestScanExcerptNeverContainsTheSecret`, `TestScanUnparseableFileIsAHit`, `TestScanUnknownMarkerCategoryIsAHit`, `TestScanDirRefusesOnASingleHit`
Independence: **`TestLeakscanDoesNotImportRedact`** (`go list -deps` over this package; `…/prompts/redact` must be absent), **`TestLeakscanCatchesKnownRedactorBlindSpots`** (the std-base64-`/`-split case Eleven documents as a known miss, plus a 30-char mixed-case token below the redactor's 36 floor, plus a personal literal spelled with a regex metacharacter — the redactor leaves all three, `leakscan` catches all three; **this test is the proof the two are not the same code and must never be deleted**), `TestLeakscanEntropyUsesADifferentAlgorithm` (a fixture that the class-membership test scores as safe and the Shannon test flags)

**Done when:** `go test ./internal/ledger/prompts/leakscan/ -count=1` green; `TestLeakscanCatchesKnownRedactorBlindSpots` fails if `leakscan` is reimplemented on top of `redact`.

---

### Task 4: `internal/ledger/prompts/control` — budgets, tombstones, and the crown-jewel sweep

**Goal:** §6.3 in code: the personal budget file, the session escape hatches and their fixed reason vocabulary, and the mandatory centralised-service sweep with its disposition requirement.

**Files:**
- Create: `internal/ledger/prompts/control/{personal.go, sessions.go, sweep.go}` + tests + `testdata/{personal.txt, sessions.txt}`
- Create: `docs/ledgers/prompts-crownjewels.txt` (the committed CARLOS term list — a repo file, PR-reviewed, so changing what counts as a crown jewel is a reviewed act)

```go
package control

// Reason is §6.3's vocabulary, VERBATIM and closed. A reason outside this set
// is a parse error, not a free-text field: the vocabulary is the published
// contract that makes tombstones comparable across contributors.
type Reason string
const (
    PersonalSafety Reason = "personal-safety" // sharing would cause or attract harm to a person
    Security       Reason = "security"        // would reveal secrets whose exposure could cause harm
    ThirdParty     Reason = "third-party"     // centres on an identifiable person who didn't opt in
    BeyondIntent   Reason = "beyond-intent"   // consequences beyond revealing the human's intent
)

// Mode is what a sessions-file line does.
//   withhold <id> <reason>  → tombstone: date, prompt count, reason. No content.
//   omit <id>               → not even a tombstone; only the aggregate count.
//   reviewed <id> <note>    → CARLOS addition (ruling 4): the contributor read a
//                             crown-jewel-flagged session and judged its PUBLISHED
//                             material safe. Counted publicly as security_reviewed.
type Mode string
const (ModeWithhold Mode = "withhold"; ModeOmit Mode = "omit"; ModeReviewed Mode = "reviewed")

type Control struct { Mode Mode; Reason Reason; Note string }

// ParseSessions is STRICT: an unrecognised verb, an unknown reason, a
// withhold with no reason, a duplicate id, or a malformed session id is a
// hard error naming the line. A silently-skipped `withold` typo publishes the
// session the contributor meant to withhold.
func ParseSessions(r io.Reader) (map[string]Control, error)

// Personal is the contributor's redaction budget (§6.3). No justification is
// owed for an entry; the per-session count is the honesty mechanism.
// (Final-review correction: as shipped this is `type Personal =
// redact.PersonalBudget`, an ALIAS — the budget is declared in redact, because
// redact is what compiles it into rules, and `redact.Personal` was already
// taken by the Category constant. An alias keeps this package's signature
// reading as `Personal` without a second type the caller has to convert.)
type Personal = redact.PersonalBudget
type PersonalEntry struct{ Raw string; IsPattern bool }
func ParsePersonal(r io.Reader) (Personal, error) // strict: a /re/ that won't compile is an error

// Sweep is §6.3's mandatory centralised-service check. It scores the RAW
// transcript, not the published material, because the hazard §6.3 names is
// the narrative, and the narrative lives in the session the contributor
// remembers having. Measured 2026-08-04 over 91 recent transcripts: scored
// against raw transcripts, 35 files hit at least one term (max 179); scored
// against published prompts only, ONE file hit ONE term. Scoring the published
// bytes makes a mandatory check decorative; auto-withholding on the raw score
// blacks out 38% of sessions over material that never publishes. So the sweep
// FLAGS and the build REFUSES until every flag carries a disposition.
type Flag struct { SessionID string; Terms []string } // distinct terms, sorted; counts are NOT published
func Sweep(terms []string, paths []string, threshold int) ([]Flag, error)

// Undisposed returns flagged sessions with no line in the sessions file. A
// non-empty result is a hard build failure listing every one, with the three
// dispositions spelled out. There is no --force.
func Undisposed(flags []Flag, ctl map[string]Control) []Flag
```

`docs/ledgers/prompts-crownjewels.txt` ships the CARLOS list, one term per line, `#` comments — and its header comment states the rule that makes it work: **terms are secret-location shaped, never component-name shaped.** `console`, `edge`, `host agent` as terms would flag every platform session, because this repo *is* those things; the shipped terms name where key material and defences actually live (release-key names, SSM path prefixes, credential-loading mechanisms, session-cookie names, signing-tool names — every term must already appear in this public repo's own code or docs, which the Task 4 review verifies term by term). Default `threshold` is **3 distinct terms**, matching Eleven's deliberately conservative bar; Task 12 calibrates it against the real corpus and records the measured distribution in the runbook.

**Test cases (by name):** `TestParseSessionsAcceptsAllThreeVerbs`, `TestParseSessionsRejectsUnknownVerb`, `TestParseSessionsRejectsUnknownReason`, `TestParseSessionsRejectsWithholdWithNoReason`, `TestParseSessionsRejectsDuplicateID`, `TestParseSessionsKeepsCommentsAndBlanksOut`, `TestReasonVocabularyIsExactlyFour`, `TestParsePersonalYieldsLiteralAndPatternForSlashLine`, `TestParsePersonalRejectsUncompilablePattern`, `TestParsePersonalRejectsAnEmptyEntry`, `TestSweepCountsDistinctTermsNotOccurrences`, `TestSweepFlagsAtThreshold`, `TestSweepDoesNotFlagBelowThreshold`, `TestSweepReadsRawTranscriptsNotPublishedTurns`, `TestUndisposedReturnsFlagsWithNoControlLine`, `TestUndisposedAcceptsReviewedAsADisposition`, `TestCrownJewelListHasNoComponentNameTerms` (asserts the committed file contains none of `console`, `edge`, `host agent`, `bucket` as bare terms — the file is data, and this test is the rule about the data)

**Done when:** `go test ./internal/ledger/prompts/control/ -count=1` green; `docs/ledgers/prompts-crownjewels.txt` parses and its guard test passes.

---

### Task 5: `internal/ledger/prompts/store` — local state that survives pruning

**Goal:** `~/.carlos/prompts/`: the retained redacted corpus, the summary and gist caches, and the publish record — the thing that makes the corpus cumulative rather than a shrinking mirror of a pruning directory.

**Files:**
- Create: `internal/ledger/prompts/store/{store.go, cache.go, published.go}` + tests

```go
// Package store owns this machine's registry state. Layout, under
// $CARLOS_PROMPTS_DIR else ~/.carlos/prompts (0700, files 0600):
//
//   state.json                     {schema, contributor, slug, created_at}
//   <slug>/sessions/<id>.jsonl     the RETAINED REDACTED session, one turn per line
//   <slug>/summaries.json          {"<id>:<turns>": "…"} session lines
//   <slug>/gists/<id>.json         {"<n>": "…"} reply gists
//   <slug>/published.json          {account, app, ledger, entries:[{ts, manifest_sha256, files:{name:sha}}]}
//   <slug>/staging/                the in-progress build; moved into place only after leakscan passes
//
// NOTHING here is unredacted. Raw transcripts are read and discarded inside one
// build; what is retained has already been through the chain — which is what
// lets a rebuild re-pass the WHOLE corpus through today's rules (§5.2) after
// the raw material has been pruned, and what makes this directory safe to back
// up. A session pruned from ~/.claude/projects therefore stays in the corpus
// instead of silently disappearing from the next manifest.
package store

type Store struct{ Root, Slug string }

func Open(dir, contributor string) (*Store, error) // creates state.json + slug on first use
func Slugify(contributor string) string            // kebab; falls back to the source label

func (s *Store) LoadSession(id string) ([]transcript.Turn, error)
func (s *Store) SaveSession(id string, turns []transcript.Turn) error
func (s *Store) SessionIDs() ([]string, error)

// Summaries key on "<id>:<turns>" — a session summary is a function of ALL its
// prompts, so it must invalidate when the session grows. Gists key on "<id>:<n>"
// alone — one turn's bytes never change once appended, so its gist is
// permanently valid and a growing session never re-pays for gists it has.
// Spec §5.2: append-only transcripts, cache keys that never go stale.
func (s *Store) Summaries() (map[string]string, error)
func (s *Store) SaveSummaries(map[string]string) error
func (s *Store) Gists(id string) (map[string]string, error)
func (s *Store) SaveGists(id string, g map[string]string) error

// Published is the record of what this machine last put up. Its file-sha set
// is the upload skip list: blob PUT is create-only and idempotent, so a lost
// record costs bandwidth and never correctness — which is why it is an
// optimisation with no consistency requirement rather than a source of truth.
type Published struct {
    Account, App, Ledger string
    Entries []PublishedEntry `json:"entries"`
}
type PublishedEntry struct {
    TS, ManifestSHA256 string
    Files map[string]string // logical name → sha256
}
func (s *Store) Published() (Published, error)
func (s *Store) RecordPublish(PublishedEntry) error

func (s *Store) Staging() (string, error) // fresh empty dir
func (s *Store) Promote() error           // atomic rename of staging over the live build
func (s *Store) Exists() bool             // "is this a registry machine?" — check's silence gate
```

**Test cases (by name):** `TestOpenCreatesStateAndSlug`, `TestStoreDirIs0700AndFilesAre0600`, `TestStoreRefusesAWorldReadableExistingDir`, `TestSlugifyKebabsAContributorName`, `TestSlugifyFallsBackWhenNameHasNoAlnum`, `TestSaveAndLoadSessionRoundTripsTurns`, `TestRetainedSessionSurvivesSourceDeletion` (delete the fixture transcript; the session is still in the corpus), `TestSummaryKeyIncludesTurnCount`, `TestGistKeyIsTurnOrdinalOnly`, `TestGistsSurviveSessionGrowth`, `TestPromoteIsAtomicAndReplacesTheLiveBuild`, `TestPromoteLeavesLiveBuildIntactOnFailure`, `TestExistsIsFalseOnAFreshMachine`, `TestPublishedRecordRoundTrips`

**Done when:** `go test ./internal/ledger/prompts/store/ -count=1` green; a permissions test asserts nothing under the root is group- or world-readable.

---

### Task 6: `internal/ledger/prompts` — the corpus build and the payload

**Goal:** Assemble everything into the published corpus and the one entry payload, with the payload contract test as the allowlist.

**Files:**
- Create: `internal/ledger/prompts/{prompts.go, corpus.go, manifest.go, payload.go}` + `{prompts_test.go, corpus_test.go, payload_test.go, contract_test.go}` + `testdata/`

```go
package prompts

const Schema = 1
const (
    MaxSessions     = 5000            // index.json refuses above this rather than truncating
    MaxCorpusFile   = ledger.MaxBlob  // nothing may exceed the write door's own cap
    LedgerName      = "prompts"
)

// SessionRow is one row of index.json. A WITHHELD session has date, prompt
// count and reason and NOTHING else — no snippets, no summary, no file, no
// byte count (§6.3's tombstone). An OMITTED session has no row at all; only
// Totals.Omitted moves.
type SessionRow struct {
    ID          string            `json:"id"`
    Source      string            `json:"source"`      // anonymous machine label, never a hostname
    Contributor string            `json:"contributor"`
    Models      []string          `json:"models"`
    StartedAt   string            `json:"started_at"`
    EndedAt     string            `json:"ended_at"`
    Prompts     int               `json:"prompts"`
    Withheld    string            `json:"withheld,omitempty"` // the §6.3 reason word
    Turns       int               `json:"turns,omitempty"`
    Bytes       int               `json:"bytes,omitempty"`
    Redactions  int               `json:"redactions,omitempty"`
    Redacted    map[string]int    `json:"redacted,omitempty"` // per-category counts — the honesty mechanism
    Skipped     map[string]int    `json:"skipped,omitempty"`  // what the reader would not publish, by reason
    Summary     string            `json:"summary,omitempty"`
    FirstPrompt string            `json:"first_prompt,omitempty"`
    LastPrompt  string            `json:"last_prompt,omitempty"`
    Reviewed    bool              `json:"security_reviewed,omitempty"`
}

type Totals struct {
    Sessions, Prompts, Redactions, Withheld, Omitted, SecurityReviewed int
    Summarised int // sessions carrying a Haiku line — what check's freshness reads
}

// Index is <slug>/index.json: the session list, the published reason for every
// category, and the honesty note. `why` ships here rather than in the viewer
// because a redaction whose reason lives inside a binary is not published.
// Final-review correction: there is NO generated_at on Index (nor on Manifest
// below) as shipped, and the absence is load-bearing. Both are content-
// addressed BLOBS, so a wall clock inside them makes every rebuild a new sha
// for a corpus that has not changed — new blobs uploaded into a versioned
// bucket with no delete verb, once per build, forever — and it makes
// `publish`'s "the head entry's manifest_sha256 equals this corpus's"
// short-circuit structurally incapable of ever being true. Payload KEEPS its
// generated_at: it is a per-publish row, not a hashed object. The corpus's
// timestamp of record is the chain entry's signed ts.
type Index struct {
    Schema       int               `json:"schema"`
    Source       string            `json:"source"`
    Contributor  string            `json:"contributor"`
    Slug         string            `json:"slug"`
    Note         string            `json:"note"`
    Why          map[string]string `json:"why"`
    Totals       Totals            `json:"totals"`
    Sessions     []SessionRow      `json:"sessions"`
}

// Manifest is the corpus manifest BLOB — the object the chain commits to.
// Files maps logical name → sha256; the name is rendered as TEXT by the page
// and never becomes part of a URL (ruling 2).
type Manifest struct {
    Schema      int               `json:"schema"`
    Contributor string            `json:"contributor"`
    Slug        string            `json:"slug"`
    Source      string            `json:"source"`
    Totals      Totals            `json:"totals"`
    Files       map[string]string `json:"files"`
}

// Payload is the CHAIN ENTRY payload: the manifest's hash plus aggregates.
// No blob key, no file names — the page builds every key from its own URL plus
// a sha (the roadmap steering rule, one level deeper).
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

type BuildOpts struct {
    Root        string   // transcript root
    Contributor string
    Source      string   // carbon.SourceLabel() — one label space per machine
    Personal    control.Personal
    Controls    map[string]control.Control
    CrownJewels []string
    Threshold   int
    Sentinels   []string
    Summariser  summarise.Summariser // nil ⇒ no-key fallback
    Now         func() time.Time
}

type BuildResult struct {
    Index    Index
    Manifest Manifest
    Payload  Payload
    Dir      string   // the staged, leakscan-verified corpus
    New      []string // sessions first seen this build
}

// BuildCorpus is the whole §5.2 pipeline: discover → read content → redact →
// merge into the retained corpus → re-pass the WHOLE retained corpus through
// today's rules → summarise (cache-first) → write staging → leakscan →
// promote. It returns an error and promotes NOTHING on any leakscan hit, on
// any undisposed crown-jewel flag, and on any corpus file over the blob cap.
func BuildCorpus(ctx context.Context, st *store.Store, o BuildOpts) (*BuildResult, error)

func ParsePayload(raw json.RawMessage) (Payload, error)
func (p Payload) Valid() error
```

`<session>.jsonl` line shape — one object per published turn, §3.3's "original shape" preserved:

```json
{"n":1,"role":"user","ts":"2026-08-03T09:14:02Z","text":"…redacted prompt…"}
{"n":2,"role":"assistant","ts":"2026-08-03T09:14:31Z","gist":"…","tools":["Bash","Read"]}
```

The assistant line carries the gist and the tool *names* and no reply text: never raw assistant output. Tool names are ops narrative, which §6.2 explicitly keeps.

The `note`, pinned verbatim by contract test the way Plan 3 pinned `not_counted`:

> Every Claude Code session on this machine that the contributor chose to publish, as the prompts they typed and one-line machine-written gists of the replies. Credentials are redacted in place and counted per category below; personal redactions are the contributor's own and are counted the same way. Withheld sessions appear as tombstones with a reason and no content; omitted sessions appear only in the omitted count. Not published: assistant replies in full, tool inputs, tool results, and anything the reader could not confirm a human typed. Local transcripts prune after roughly a week, so the registry accrues per run and sessions predating this machine's first build are lost to pruning; sessions already published stay published, because the corpus is cumulative and the chain is append-only.

**Test cases (by name):** `TestBuildRedactsEveryPublishedTurn`, `TestBuildMergesNewSessionsIntoRetainedCorpus`, `TestBuildRePassesRetainedCorpusThroughNewRules` (add a category between two builds; a string redacted only by the new rule is gone from the second build's output), `TestBuildKeepsPrunedSessions`, `TestBuildWithheldSessionEmitsTombstoneOnly` (no `.jsonl`, no snippets, no summary, no bytes), `TestBuildOmittedSessionHasNoRow`, `TestBuildRefusesUndisposedCrownJewelFlag`, `TestBuildAcceptsReviewedDisposition`, `TestBuildPromotesNothingOnLeakscanHit` (plant a secret the redactor misses; staging survives for inspection, the live corpus is untouched, the error names the file), `TestBuildPublishesEveryPromptExactlyOnce` (replaced `TestBuildShardsPromptsAtCap` when the shards were dropped: the staged set is exactly the session files, index.json and the manifest, and a prompt's text appears in one file), `TestBuildRefusesOverMaxSessions`, `TestBuildRefusesAnyCorpusFileOverBlobCap`, `TestBuildIsDeterministic` (two builds over identical inputs at a fixed clock produce byte-identical files and the same manifest sha), `TestManifestNamesEveryStagedFile`
Contract: `TestPromptsPayloadKeysAllowlisted` (exactly the sixteen keys — final-review correction: the plan said seventeen; `contract_test.go` is the record and the shipped `Payload` has sixteen), `TestPromptsPayloadCarriesNoBlobKey` (no `/` and no `ledgers/` anywhere in the marshalled bytes), `TestPromptsPayloadRedactedCarriesAllFourteenCategories`, `TestIndexNoteVerbatim`, `TestIndexCarriesEveryWhy`, `TestCorpusCarriesNoAssistantReplyText` (the fixture's assistant text is 400 chars of a distinctive marker string; it appears in no staged file), `TestCorpusCarriesNoToolResults`, `TestCorpusCarriesNoThinking`, `TestCorpusCarriesNoHarnessWrappers`, `TestPayloadFitsPayloadCap` (at `MaxSessions`-shaped totals)

**Done when:** `go test ./internal/ledger/prompts/ -count=1` green; a build of the real `~/.claude/projects` (manual, not in CI) with `-dry-run` produces a staged corpus that `leakscan` passes and whose largest file is under 2 MiB.

---

### Task 7: `internal/ledger/prompts/summarise` — Haiku over raw net/http

**Goal:** §8: ≤90-char session lines from redacted prompts only, ≤80-char reply gists batched per call, cached across runs with a redaction re-pass, and a no-key fallback that means the tool never *requires* AI.

**Files:**
- Create: `internal/ledger/prompts/summarise/{summarise.go, haiku.go, prompt.go}` + `{summarise_test.go, haiku_test.go, prompt_test.go}` + `testdata/`

```go
// Package summarise turns REDACTED prompts and REDACTED assistant text into
// the one-line summaries the registry publishes (spec §8). Nothing unredacted
// ever leaves this machine: the redactor runs before this package is called,
// and everything this package returns is re-passed through the redactor before
// it is written.
package summarise

// Model is spec §8's model, by its bare current id — no date suffix.
const Model = "claude-haiku-4-5"

const (
    Endpoint        = "https://api.anthropic.com/v1/messages"
    APIVersion      = "2023-06-01"
    MaxSessionChars = 90
    MaxGistChars    = 80
    GistBatch       = 12   // replies per call, matching Eleven's batching
    Concurrency     = 4
    SummaryTokens   = 120
    GistTokens      = 800
    PromptWindow    = 8000 // chars of prompts handed to one session summary
    MaxRetries      = 3
)

// Summariser is the seam. A nil Summariser IS the no-key path: the caller
// falls back to first-line text and the build succeeds. `carlos` must build
// and run with no key, on a box, forever.
type Summariser interface {
    Session(ctx context.Context, prompts []string) (string, error)
    Gists(ctx context.Context, replies []string) ([]string, error)
}

// Haiku is the raw net/http client. Do is injectable so every test is a
// fixture and no test touches the network. Raw net/http rather than the
// official Go SDK: `carlos` is one static binary on every box, the build
// sandbox runs GOPROXY=off, and this is one request shape (ruling 9).
type Haiku struct {
    Do     func(*http.Request) (*http.Response, error)
    APIKey string
    Sleep  func(time.Duration)
}

// NewHaiku returns nil when ANTHROPIC_API_KEY is unset — the no-key fallback
// is the absence of a client, not a flag inside one.
func NewHaiku() *Haiku
```

Request body, verbatim: `{"model":"claude-haiku-4-5","max_tokens":N,"messages":[{"role":"user","content":"…"}]}`. Headers: `x-api-key`, `anthropic-version: 2023-06-01`, `content-type: application/json`. Response: first `content[]` block of `type:"text"`, `.text` trimmed. `429` and `5xx`/`529` retry with exponential backoff honouring `retry-after`; `4xx` other than 429 fails that item and only that item — a failed summary means a row falls back to its first prompt, never a failed build.

The two prompts, designed here and pinned by test:

```
Session line (max_tokens 120):
  One line, at most 90 characters, plain text, no quotes, no trailing period:
  what was this coding session about? Base it ONLY on the user's prompts below.
  Do not quote, restate or paraphrase any credential, token, key, password,
  email address or personal name that appears in them, and do not reproduce any
  ⟦redacted: …⟧ marker. If the prompts reference a GitHub issue or pull-request
  URL, append the single most relevant one verbatim (full https://github.com/…
  URL) to the end of the line — it does not count toward the length limit.

  <the session's redacted prompts, oldest first, each capped at 400 chars,
   joined by "\n---\n", the whole window capped at 8000 chars>

Reply gists (max_tokens 800):
  Each numbered block below is one assistant reply from a coding session. For
  each, write one line, at most 80 characters, plain text, saying what the reply
  does or concludes. Do not quote, restate or paraphrase any credential, token,
  key, password, email address or personal name, and do not reproduce any
  ⟦redacted: …⟧ marker. Return ONLY a JSON array of strings, one per block, in
  the same order.

  <12 redacted replies, each capped at 1500 chars, numbered>
```

The anti-quoting clause is belt-and-braces, not the mechanism: the input is already redacted and the output is re-redacted and then re-scanned by `leakscan`. It is there because a model asked not to echo a marker produces a better line than one that echoes it.

Post-processing is defensive and pinned: take the first line only, hard-truncate at the char limit **on a rune boundary** (the URL suffix measured separately), re-redact, and drop a result that is empty after redaction. A gist batch whose JSON array is missing or the wrong length fails the whole batch — the viewer falls back to the reply's first line for those twelve, and the build continues.

**Cost and bounds, measured:** Haiku 4.5 is $1/MTok input, $5/MTok output, 200K context. A first run over this machine's full retained corpus — call it 300 sessions × ~2K prompt tokens, plus ~3 000 gistable replies at 12/call × ~4.5K tokens — is roughly **1.7 M input tokens, under $2**. Cost is not the constraint; wall-clock is, so `Concurrency` is 4 and the build is **resumable by construction**: every result is written to the cache as it lands, so an interrupted first run resumes where it stopped and re-pays for nothing. `-max-calls N` bounds a first run explicitly for an operator who wants to spread it.

**Test cases (by name):** `TestSessionPromptCarriesTheLengthLimit`, `TestSessionPromptForbidsQuotingSensitiveContent`, `TestSessionPromptCarriesTheGitHubURLRule`, `TestGistPromptRequestsAJSONArray`, `TestHaikuRequestShape` (method, URL, all three headers, model id, `max_tokens`, single user message — asserted against the recorded body), `TestHaikuModelIDHasNoDateSuffix`, `TestHaikuReadsFirstTextBlock`, `TestHaikuRetriesOn429HonouringRetryAfter`, `TestHaikuRetriesOn529`, `TestHaikuDoesNotRetryOn400`, `TestHaikuGivesUpAfterMaxRetries`, `TestSessionLineTruncatedOnRuneBoundary`, `TestSessionLineURLDoesNotCountTowardTheLimit`, `TestGistBatchWrongLengthFailsTheWholeBatch`, `TestGistBatchToleratesProseAroundTheJSONArray`, `TestNoKeyMeansNilSummariser`, `TestNilSummariserProducesNoError`, `TestNoTestTouchesTheNetwork` (every test supplies `Do`)

**Done when:** `go test ./internal/ledger/prompts/summarise/ -count=1` green with no network access; the request-shape test would fail if the model id, endpoint or any header changed.

---

### Task 8: `carlos ledger prompts sweep` and `carlos ledger prompts build`

**Goal:** The two offline verbs: the security sweep that produces reviewable lines, and the build that redacts, summarises, verifies fail-closed, and writes only local state.

**Files:**
- Modify: `cli.go` (`RunLedger` gains `prompts`; `RunLedgerPrompts`, `runLedgerPromptsSweep`, `runLedgerPromptsBuild`; usage text), `main.go` (verb summary)
- Test: `cli_test.go` (root tests live in `apimode_test.go` per repo convention)

```
carlos ledger prompts sweep  [-transcripts <dir>] [-terms docs/ledgers/prompts-crownjewels.txt]
                             [-threshold 3] [-sessions <file>]
carlos ledger prompts build  -contributor <name>
                             [-transcripts <dir>] [-personal <file>] [-sessions <file>]
                             [-terms <file>] [-threshold 3] [-source <label>]
                             [-no-summaries] [-max-calls N] [-dry-run]
```

**`sweep` flow:** read the term list → `Discover` → `control.Sweep` → print one proposed line per flag, in sessions-file syntax, to stdout, with the distinct terms as a comment on the line **preceding** the disposition (Task 12 correction: `control.ParseSessions` is strict and refuses any field trailing a `withhold`'s reason, so a same-line trailing comment would make this output unappendable — the terms comment has to come first), and a header explaining the three dispositions. It appends nothing itself: `>>` into the sessions file is the operator's own act, and a tool that edits a contributor's withholding decisions is the wrong tool. With `-sessions` it prints only flags that have **no** disposition yet, so a second sweep after review is silent.

**`build` flow, exactly:**

1. Resolve the source label (`carbon.SourceLabel()` — one label space per machine, so carbon and prompts agree about which machine this is) and the contributor slug **before** anything else; `-contributor` is required on a first build and remembered in `state.json` after.
2. Parse `-personal`, `-sessions`, `-terms` — **before** any transcript is opened. A malformed control file must not be discovered halfway through a redaction pass (Plan 2's before-dialing convention, applied to before-reading).
3. `Discover` + `control.Sweep`; `control.Undisposed` non-empty → hard exit naming every flagged session and the three dispositions, having read no content into a corpus.
4. `prompts.BuildCorpus` — redact, merge, re-pass, summarise (skipped entirely under `-no-summaries` or with no key; a keyless run still carries every cached summary and gist forward through today's rules), stage.
5. `leakscan` over the staged directory. Any hit → print each hit's rule, file and path (never the excerpt's raw bytes — the masked window only), leave staging in place for inspection, exit non-zero, promote nothing.
6. Print the table: sessions / prompts / summarised / redactions with the per-category breakdown / withheld / omitted / security-reviewed / corpus bytes / largest file, plus the skipped-line counts by reason. `-dry-run` stops here having written nothing outside staging.
7. Promote. Print `built corpus <slug>: <n> sessions, <p> prompts, <s> summarised, <r> redactions — manifest <sha12>` and, when anything is unsummarised, the exact `carlos ledger prompts build` line that would fill them in.

**Test cases (by name):** `TestRunLedgerPromptsBuildRequiresContributorOnFirstRun`, `TestPromptsBuildRemembersContributor`, `TestPromptsSweepPrintsSessionsFileSyntax`, `TestPromptsSweepIsSilentWhenAllFlagsAreDisposed`, `TestPromptsBuildRefusesUndisposedFlagBeforeReadingContent`, `TestPromptsBuildRefusesMalformedSessionsFileBeforeReadingTranscripts`, `TestPromptsBuildFailsClosedOnLeakscanHit`, `TestPromptsBuildLeavesStagingOnFailure`, `TestPromptsBuildNeverPrintsASecret`, `TestPromptsBuildDryRunPromotesNothing`, `TestPromptsBuildWithoutKeyStillBuilds`, `TestPromptsBuildWithoutKeyCarriesCachedSummariesForward`, `TestPromptsBuildRespectsMaxCalls`, `TestPromptsBuildSecondRunAddsOnlyNewSessions`

**Done when:** `go test ./... -count=1` green; against the `testdata` tree, a second `build` with no new sessions promotes an identical manifest sha and makes zero Haiku calls.

---

### Task 9: `carlos ledger prompts publish`

**Goal:** The one networked verb: re-verify the staged corpus, upload every new blob, append one entry carrying the manifest hash.

**Files:**
- Modify: `cli.go` (`runLedgerPromptsPublish`), `apimode.go` if a prompts-shaped helper is wanted (prefer: call `ledgerBlob` and `ledgerAppend` directly)
- Test: `cli_test.go`, `apimode_test.go`

```
carlos ledger prompts publish -app <a> [-account ops] [-yes] [-dry-run]
```

**Flow, exactly:**

1. Open the store; no built corpus → `nothing to publish — run carlos ledger prompts build first`, exit 0.
2. **Re-run `leakscan` over the live corpus** before dialing anything. The gate is on the bytes going up, not on bytes that passed an hour ago; a hand-edited corpus, a partially-restored backup or a `build` from a stale binary all fail here. This is the one duplicated check in the plan and it is deliberate.
3. Session; read the head entry (`ledgerEntries` limit 1; `errNoLedgerHead` is genesis). If the head payload's `manifest_sha256` equals this corpus's, `prompts unchanged (manifest <sha12>) — nothing appended`, exit 0. Roadmap's precedent, one field over.
4. Diff the corpus's file shas against `published.json`'s last entry to get the upload set; print `uploading <k> of <n> blobs (<bytes>)`.
5. Print the row: slug, sessions, prompts, summarised, redaction totals by category, withheld, omitted, security-reviewed, blob count and bytes. `-dry-run` stops here having sent nothing. Without `-yes`, `confirmYes`.
6. **Blobs first, every one, then the manifest blob, then the append.** The chain must only ever commit to objects that are already stored — roadmap's ordering rule, and here it also means a partial publish leaves orphan blobs (harmless, unreferenced, content-addressed) rather than an entry pointing at objects that do not exist.
7. `RecordPublish`. Print `published prompts: entry #<n> (sha <sha12>), manifest <sha12>, <k> new blobs`.

Blob upload is create-only and idempotent, so a re-run after a network failure is safe and cheap — stated in the runbook, and the reason `published.json` is an optimisation rather than a source of truth.

**Test cases (by name):** `TestPromptsPublishRequiresApp`, `TestPromptsPublishRefusesWithoutABuild`, `TestPromptsPublishReVerifiesBeforeDialing` (plant a secret into the live corpus after a clean build; publish refuses and no HTTP request is made), `TestPromptsPublishUnchangedManifestAppendsNothing`, `TestPromptsPublishSkipsAlreadyUploadedBlobs`, `TestPromptsPublishUploadsManifestBeforeAppending`, `TestPromptsPublishAppendsAfterEveryBlob`, `TestPromptsPublishDryRunSendsNothing`, `TestPromptsPublishRecordsWhatItPublished`, `TestPromptsPublishSurfacesBlobCapRefusal`

**Done when:** `go test ./... -count=1` green; against a fake console, a second `publish` with no rebuild appends nothing and uploads nothing.

---

### Task 10: `check`'s prompts line, and the `-source` carry

**Goal:** §5.3's third line — summarised-ness, not age — plus the Plan-3 `check -source` carry that lands with it.

**Files:**
- Modify: `internal/ledger/check/{check.go, check_test.go}`
- Modify: `cli.go` (`runLedgerCheck` gains the prompts producer and `-source`), root tests

```go
// Prompts is §5.3's freshness for the registry: sessions present locally but
// ABSENT or UNSUMMARISED in the published corpus — closing Eleven's documented
// gap where a recently published corpus with skipped summaries passed silently
// because the check only looked at a build timestamp.
//
// hasStore is the opt-in gate. §3.3 makes publishing a contributor's own
// choice, so a machine with no registry state hears NOTHING — the nudge
// follows that choice and never precedes it. Every failure the caller might
// hit reading the head entry belongs to StateUnknown, which this function
// never produces: only the caller knows whether a failure was that kind.
func Prompts(hasStore bool, localIDs, publishedIDs []string, unsummarised int) Line
```

Wording:
- no store → `n/a`, `this machine has no prompt corpus — publishing is a contributor's own choice`
- store, nothing local → `ok`, `no local sessions to publish`
- clean → `ok`, `<n> session(s) published and summarised`
- unpublished only → `owed`, `<k> local session(s) not in the published corpus`
- unsummarised only → `owed`, `<k> published session(s) have no summary — rebuild with ANTHROPIC_API_KEY set, then publish`
- both → `owed`, both clauses joined

Note what this line **does not** do: it never reads transcript content, never redacts, never calls Haiku. Local ids come from `store.SessionIDs()` plus a bounded `transcript.Discover`; published ids and the unsummarised count come from the local index cross-checked against the head payload's `sessions`/`summarised` counts. A head that disagrees with the local index renders `owed` naming the drift — a corpus published from another machine's build is a real thing to know about.

`-source` (the carry): overrides the carbon source label the check reports and scans against, matching `carlos ledger carbon accrue -source`, so a machine carrying its label elsewhere gets a truthful carbon line instead of a spurious `owed`.

**Test cases (by name):** `TestPromptsLineSilentWithoutAStore`, `TestPromptsLineCleanWhenAllPublishedAndSummarised`, `TestPromptsLineOwedOnUnpublishedSessions`, `TestPromptsLineOwedOnUnsummarisedSessions`, `TestPromptsLineOwedOnBoth`, `TestPromptsLineNeverReadsTranscriptContent` (the producer is pure and takes ids), `TestPromptsLineReportsHeadIndexDrift`, root: `TestRunLedgerCheckIncludesPromptsLine`, `TestRunLedgerCheckPromptsUnknownExitsZero`, `TestRunLedgerCheckSourceFlagOverridesLabel`, `TestRunLedgerCheckJSONShapeHasThreeLines`

**Done when:** `go test ./internal/ledger/check/ ./... -count=1` green; `carlos ledger check -app platform` on a machine with no `~/.carlos/prompts/` prints a `—` prompts row and exits by carbon's verdict alone.

---

### Task 11: The prompts typed renderer

**Goal:** `/ledgers/<sqid>/<app>/prompts` renders the corpus as a working record — sessions with their summaries and redaction counts, tombstones that read differently from silence, and one session's turns on demand — with no change to the guard system.

**Files:**
- Modify: `internal/status/assets/ledgers.html` (`promptsPayload`, `renderPrompts`, `promptsView`, `corpusManifest`, `promptsIndex`, `emitSessionRow`, `sessionView`, `RENDERERS`), `internal/status/assets/ledgers.css`
- Modify (final-review correction — not in the original list, and it breaks the Global Constraint above): `internal/status/assets/index.html`, **nav block only**. `fetchJSON` gains an NDJSON `lines` mode for `<session>.jsonl`, and `fetchJSON` lives in the nav block that `TestNavBlockIdenticalInBothPages` requires to be byte-identical in both assets — so the edit is forced, not optional. Accepted rather than adding a second network door to the ledger page. The fleet page never requests `lines`. No fleet-pipeline file (`status.Fleet`, `BuildFleet`, `PublishFleet`, `pageAssets`, `snapshot.go`, `contract_test.go`) was touched.
- Test: `internal/status/ledgers_test.go`

**Dispatch:** `RENDERERS` gains `prompts: renderPrompts`. One table, one `rendererFor`, unchanged own-property lookup.

**View:** `typedHead(ctx, head, promptsPayload, …)` first, so a consumer app's differently-shaped `prompts` gets the generic browser. Then a three-hop fetch, each hop through `pathForKey`:

1. `blobs/<payload.manifest_sha256>` → the manifest → `files`
2. `blobs/<files["index.json"]>` → the index
3. on click, `blobs/<files["<id>.jsonl"]>` (+ optional `.sum.json`) → one session's turns

Every key is built from **this page's own `sqid`/`app`/`ledger` plus a sha out of the fetched JSON** and pinned by `keyOK` before it becomes a URL — the roadmap rule, applied to a map of shas. A file name from the manifest is rendered as a text node and never concatenated into a path. A sha that fails `SHA256_RE` renders a `problem()` where its row would be, never a skip.

- **Header:** contributor · source chip · `<n>` sessions · `<p>` prompts · `<s>` summarised · `<r>` redactions · manifest sha12 · `HEAD.json`
- **The honesty block:** the index's `note` as a standing paragraph and the `why` map as a definition list, both **text nodes from the payload** — the published reasons render from published data, never from viewer chrome.
- **The redaction strip:** every category with its count, zeros included, so the personal budget is visible beside the mechanical categories exactly as §6.3 intends.
- **Session list:** one row per index row — date, models chip, prompt count, redaction count, and the summary (or the first prompt when there is none, labelled so the reader knows which they are looking at). A row with a GitHub URL at the end of its summary renders that URL through `safeHref` and the rest as text.
- **Tombstones render differently from silence.** A withheld row shows the date, the prompt count, a `withheld` chip and the reason word, with no link and no snippet, above the line *"This session is on the record and its content is not published. The reason is the contributor's, from a fixed four-word vocabulary."* Omitted sessions have no row and are named once, as a count: *"`<n>` session(s) omitted entirely — only this count is published."* §6.4's principle, carried across: unexplained absence and declared absence must not look the same.
- **Session view:** turns in order — a user turn as its redacted text, an assistant turn as its gist plus tool-name chips. `⟦redacted: …⟧` markers render as a styled inline token with the category as a `title`, so a reader sees *what* was removed without the page inventing an explanation. Never `innerHTML`: the marker split is a text-node walk.
- **Change history** below, one row per chain entry (`ts`, sha12, sessions, prompts, redactions), through the same `chainScaffold`/`chainState`/`walkBatch` machinery, with Plan 3's whole-chain-coverage label hardening.

`promptsPayload` type-checks every rendered field and requires `manifest_sha256` to pass `SHA256_RE` and `redacted` to be a record of finite numbers.

**Test cases (by name):** `TestLedgerPageRegistersPromptsRenderer`, `TestPromptsRendererFallsBackToGeneric` (table entry), `TestPromptsPayloadValidatorChecksEveryRenderedField`, `TestPromptsPageBuildsBlobKeysFromItsOwnContext` (a manifest carrying an absolute path or a foreign key produces no fetch), `TestPromptsPageRefusesANonSHAManifestEntry`, `TestPromptsPageRendersTombstonesDistinctly`, `TestPromptsPageNamesTheOmittedCount`, `TestPromptsPageShowsWhyFromThePayload` (no reason string is hardcoded in the asset), `TestPromptsPageShowsEveryRedactionCategory`, `TestPromptsPageRendersMarkersAsTextNodes` (no `innerHTML`, no `insertAdjacentHTML`), `TestPromptsPageNeverLoadsARemoteImage` (re-run: a prompt can carry an image URL), `TestPromptsPageLinksThroughSafeHref`, plus Plan 2/3's same-origin, no-`innerHTML`, pinned-key, single-`fetch` and em-dash assertions re-run over the grown file
Guard: `TestKeyOKUnchangedByPromptsRenderer` (the `CHAIN_KEY_RE` and `keyOK` source text is byte-identical to Plan 2's — the renderer needed no widening, and a future one that does must argue for it)

**Done when:** `go test ./internal/status/ -count=1` green; visual check against a locally served store seeded with a real corpus containing at least one withheld session, one omitted session, one unsummarised session and one prompt with a surviving redaction marker.

---

### Task 12: Sweep, threshold calibration, runbook, first real publish

**Goal:** Everything green, the remaining carries closed, the threshold calibrated against real data rather than guessed, the operator sequence written down, and the registry live.

**Files:**
- Modify: `apimode.go`, `internal/ledger/milestones/accrue.go` (retire `ledgerEntriesFunc` / `SeenIDs` — no production callers since Plan 3 Task 1)
- Modify: `docs/ledgers/README.md` (new sections), `docs/ledgers/prompts-crownjewels.txt` (calibrated), the spec if drift is found
- Modify: whatever doc enumerates the CLI verbs — add `prompts sweep|build|publish`

**Steps:**

- [x] **Calibrate the crown-jewel threshold against the real corpus.** Run `carlos ledger prompts sweep` over the author's actual tree at thresholds 2, 3, 4 and 5; record the distribution in the runbook alongside the measured baseline in this plan (35 of 91 files hit ≥1 term when scored raw; 1 of 91 when scored against published prompts). Keep 3 unless the data says otherwise, and write down *why* whichever number wins. **Done:** ran over the full local `~/.claude/projects` archive (1 778 `.jsonl` files) — 249/193/135/84 flagged at thresholds 2/3/4/5 (14.0%/10.9%/7.6%/4.7%). Smooth curve, no elbow; default kept at 3. Table and rationale in `docs/ledgers/README.md`.
- [x] Retire `ledgerEntriesFunc` and `milestones.SeenIDs`; `milestones.EntriesFunc` stays as the `ledger.PageFunc` alias its tests use.
- [x] `go build ./... && go vet ./... && go test ./... -count=1` clean; `gofmt -l internal/ledger internal/status internal/console cli.go apimode.go main.go` silent. (`TestAccountsCLI` fails identically at the branch point — pre-existing, unrelated, see Task 12 report.)
- [x] Runbook gains: what the registry publishes and what it does not, with the byte table from ruling 1; the sweep → review → build → publish loop; the three sessions-file dispositions and when each is right; the personal budget and why its count is public; where local state lives, that it holds redacted material only, that it is what makes the corpus survive pruning, and that **backing it up is backing up redacted local state that is strictly larger than what publishes — full reply text and every withheld session's content — so the backup gets `~/.claude/projects`-grade protection, not publishable-material treatment** (final-review correction: this step originally said "backing it up is backing up a publishable corpus", which was wrong; the runbook carries the corrected wording); that deleting it loses every session already pruned from `~/.claude/projects`; the no-key path and what a keyless build does and does not carry forward; the ~$2 first-run cost and `-max-calls`; that blob upload is idempotent so a failed publish is safe to re-run; that `leakscan` runs twice on purpose; and the SDK-vs-net/http note from ruling 9 as a named revisit point.
- [x] Operator sequence documented (operator-run, needs real console credentials and a real key — NOT run by this task):

```bash
carlos ledger prompts sweep                                             # review every flag by hand
#   → append withhold/omit/reviewed lines to ~/.carlos/prompts-sessions.txt
carlos ledger prompts build -contributor "Paul Campbell" \
  -personal ~/.carlos/prompts-personal.txt \
  -sessions ~/.carlos/prompts-sessions.txt -dry-run                     # read the table, read the corpus
carlos ledger prompts build -contributor "Paul Campbell" \
  -personal ~/.carlos/prompts-personal.txt \
  -sessions ~/.carlos/prompts-sessions.txt                              # with ANTHROPIC_API_KEY set
carlos ledger prompts publish -app platform -account ops                # review, confirm
carlos ledger publish -app platform -account ops prompts                # additive; the others stay
carlos ledger check   -app platform -account ops                        # clean straight after
carlos ledger verify  -app platform -account bab \
  -url https://status.carlosframework.com prompts                       # anyone can run this
```

- [ ] **Read the corpus before publishing it.** Open the staged `index.json` and at least five `<session>.jsonl` files by hand. The fail-closed scanner is the floor, not the ceiling — it catches credential shapes, and only a person catches "this prompt names a third party who did not opt in."
- [ ] Browser verification: the masthead's **Ledgers** group shows Prompts; `/ledgers/bab/platform/prompts` renders the session list, the `why` block and the redaction strip; a tombstone renders distinctly from an ordinary row; opening a session shows prompts and gists and no reply text; the network panel shows zero third-party requests.
- [ ] Re-run `build` (no new sessions → identical manifest sha, zero Haiku calls) and `publish` (`prompts unchanged`).

**Done when:** the chain verifies clean over public HTTPS, the page renders, `carlos ledger check` exits 0, a second build and publish are both no-ops, and the calibrated threshold plus its measured distribution are in the runbook.

---

## Explicitly out of scope

- **Access ledger, SSM feasibility research, the box-side collector, `ledger-operators.json`, why-entries** — Plan 5. §6.4 is named in this plan only where the tombstone-vs-silence principle is borrowed for the page.
- **`/end-session` skill and the SessionStart hooks** — Plan 6. This plan ships `check`'s prompts line and its exit code; nothing here installs a hook or writes a skill.
- **Publishing whole redacted transcripts** — ruling 1. The file name and line shape are chosen so a later plan can widen the scope additively, but nothing in this plan reads a tool result into a corpus, and the blob cap would have to be revisited first.
- **Multi-contributor merge.** `contributors.json` is written from **this machine's entry alone**. Eleven merged into a live manifest fetched over the network; here every contributor publishes their own slug's blobs and their own chain entries, and the page unions the slugs it finds across the chain — so there is no shared mutable object to clobber and no offline-manifest hazard to warn about. A second contributor joining is a runbook exercise, not code.
- **Issue-title resolution.** Eleven resolves GitHub issue/PR titles via `gh` because its repo is private and viewers cannot. CARLOS's repos are public: the page renders the URL through `safeHref` and the reader's own browser resolves it. No `issues.json`, no `gh` dependency on the build path.
- **Haiku subagent dispatch as an alternative summariser** (§8's second path). The `Summariser` interface is the seam a later plan would implement it behind; v1 ships the direct API client and the no-key fallback only.
- **Any edge, publisher, or discovery-index change.** `prompts` is an ordinary chain under an app that already publishes.
- **Streaming, batching, prompt caching, or tool use against the Messages API.** One request shape, no beta headers.
- **Remaining Plan-2 carries not named here:** `/ledgers.css` `nosniff`, `Verify`'s O(MaxWalk) memory comment, root tests living in `apimode_test.go`, the roadmap renderer's omitted empty-state groups, `containsAll`'s hand-roll, the two dead `/entries` handlers in dry-run tests. Still carried; none is on this plan's path.

## Operator notes

- **This verb runs where the transcripts are, and only there.** It is a contributor-machine command. Running it on a box would be both useless (no transcripts) and wrong (a box holds no one's working record).
- **The security sweep is a judgment call and the tool refuses to make it for you.** That is the design, not a gap. Eleven's own doc says the same thing about its nudge: "the security sweep and the withhold decisions are judgment calls." What CARLOS adds is that the build *stops* until you have made them.
- **`reviewed` is the disposition you will use most, and it is on the record.** Its count publishes as `security_reviewed`, so a corpus where the number is large is a corpus that says so.
- **The prune horizon is real, and this is the ledger it bites hardest.** Carbon can be extrapolated from memory; a prompt cannot. A session pruned before its first build is gone from the registry forever. Once built, it is retained locally and stays in the corpus — but the first build is the deadline, which is exactly what the `check` line exists to make un-silent.
- **Back up `~/.carlos/prompts/` — and protect the backup the way you protect `~/.claude/projects`.** (Final-review correction: this line said "treat the backup as publishable material… it holds nothing you have not already decided to publish", which is false in the exact direction this plan exists to prevent. `store.SaveSession` retains whole `transcript.Turn` values, and an assistant turn's `Text` is the **full joined reply text** — the thing ruling 1 and `corpusTurn` keep OUT of the corpus, redacted but retained. And retention runs BEFORE the withheld check, deliberately, so a later `reviewed` can still publish a pruned session — which means `<slug>/sessions/` holds the complete content of every session the contributor chose to WITHHOLD. It is redacted LOCAL STATE, strictly larger than what publishes.) It is also the only copy of sessions the prune horizon has eaten.
- **Cost is not the reason to skip summaries.** A full first run is under $2 at Haiku 4.5's $1/$5 per MTok. Skip them because you have no key, not because of the bill — and know that a keyless build carries every summary you already have forward through today's rules.
- **Two `leakscan` passes is deliberate.** The build gates what it produced; the publish gates the bytes actually going up. They are the same code and different moments, and the second one is the one that catches a hand-edited corpus.
- **The tofu change extending the public-read prefix to `ledgers/` remains the operator's**, in the private infra repo (spec §9.7).

## Rulings (spec ambiguities resolved by this plan)

Each is a decision the operator can overturn.

1. **The registry publishes human prompts and machine-written reply gists — not whole redacted transcripts.** §3.3 names the corpus files; §6.2 says transcripts publish "whole," which this plan reads as a claim about the *redaction bar* (credentials-only, hostnames and ops narrative stay) rather than about line scope, because the sentence's own argument is about what stays rather than which lines ship. The measurements decide it: 872 MiB on disk, an 18.55 MiB single session against a 4 MiB blob cap, and a 1000:1 ratio between the bytes a human typed (0.15 MiB/week) and the bytes a transcript holds (144 MiB/week), of which 99.8% is tool output and file contents — the material a detector chain is worst at and where §6.3's narrative hazard lives. **This is the ruling most worth overturning if the operator disagrees**; doing so means raising `ledger.MaxBlob`, splitting sessions across blobs, and accepting multi-GB-per-year publication to a bucket with no delete verb, and it should be its own decision rather than a side effect of this plan.
2. **`promptSource ∈ {typed, queued, suggestion_accepted}` is an allowlist, and an absent value excludes.** Measured over 91 files: 511 allowlisted human prompts against 411 `system` (`<task-notification>`), 311 absent (slash commands, compact continuations, interrupt stubs) and 220 `isMeta`. Every transcript inside the prune horizon carries the field. A denylist would publish tomorrow's new machine-injected line shape by default; an allowlist withholds it.
3. **The corpus is cumulative from retained *redacted* material.** Eleven rebuilt from raw and its corpus shrank as transcripts pruned. Here the chain is append-only, so a shrinking manifest would publish a record of material being withdrawn. Retaining the redacted build output also means §5.2's cached-summary re-pass generalises to the whole corpus, and the local state directory provably never holds unredacted content.
4. **The crown-jewel sweep scores raw transcripts, and produces a disposition requirement rather than an auto-withhold — with a third verb, `reviewed`.** Measured: 35 of 91 files flag when scored raw, 1 of 91 when scored against published prompts. Scoring published bytes makes a §6.3-mandatory check decorative; auto-withholding on the raw score blacks out 38% of sessions over material that never publishes. `reviewed <id> <note>` is a CARLOS addition to Eleven's two-verb sessions file, and its count publishes so the escape hatch carries the same honesty mechanism the personal budget does. The term list is **secret-location shaped, never component-name shaped**: this repo *is* the console and the edge, so a component-name rule would publish only the sessions that touch nothing.
5. **~~`prompts.json` shards at 2 MiB~~; `index.json` refuses above `MaxSessions` rather than truncating.** **Final-review ruling: the shards were dropped.** The page never reads a prompts document — it walks manifest → index.json for the session list and fetches one `<session>.jsonl` on click, which is lazy, bounded by the session the reader opened, and already the whole access pattern. A denormalised prompts.json was an inheritance from Eleven's page, not a CARLOS requirement, and publishing it would put every prompt in the corpus **twice, permanently, in a store with no delete verb**. So: no `prompts.json`, no `prompts-NNN.json`, no `MaxPromptsShard`, no `Index.PromptShards`. The corpus is the session files, `index.json` and the manifest. The `index.json` half of this ruling stands unchanged. ~1 MiB of prompts per week would have crossed the 4 MiB blob cap inside a quarter, which is why sharding was designed; nothing consumes the document, so nothing is published. §6.1's "omitted, never zeroed or guessed" applies to a truncated index as much as to a truncated count, so the index refuses loudly and names the remedy.
6. **The chain entry carries `manifest_sha256` and aggregate counts; no blob key, no file name.** Roadmap's steering rule one level deeper. The page builds every key from its own URL plus a sha, so `keyOK` and `CHAIN_KEY_RE` are untouched — a guard system that absorbs the largest feed without widening is evidence the boundary was drawn right.
7. **Summary cache keys on `<id>:<turns>`, gist cache keys on `<id>:<n>`.** A summary is a function of the whole session and must invalidate as it grows; a gist is a function of one immutable turn and never needs to.
8. **The detector chain is an ordered slice of `{Category, Detector}` with an interface, not a `[]*regexp.Regexp`** — Go's RE2 has no lookahead, and three of Eleven's rules (`high-entropy` ×2, `auth-header`, `claude-local-md`) are built from lookaheads or lazy-with-lookahead. Hand-written scanners for those three, regexp adapters for the rest.
9. **Haiku goes over raw `net/http`, not the official Go SDK.** The SDK is the general default and it exists for Go; overridden here by three specifics — one static binary shipped to every box, a `GOPROXY=off` build sandbox, and a single request shape whose injectable seam matches every other collector in `internal/ledger`. Revisit if streaming, batching or tool use is ever wanted.
10. **`leakscan` is a separate package with a broader rule set and a different entropy algorithm, and a test proves it does not import `redact`.** Eleven's verifier shared its redactor's rules and its own comments record the leak that followed. `TestLeakscanCatchesKnownRedactorBlindSpots` is the load-bearing test and must never be deleted.
11. **The build never publishes and the publish never builds, and `leakscan` runs in both.** The second pass gates the bytes actually going up, which is the only pass that catches a hand-edited or stale corpus.
12. **`check`'s prompts line is silent on a machine with no registry state.** §3.3 makes publishing a contributor's choice; a nudge that precedes that choice is the tool telling someone to publish their transcripts.
13. **The redaction `why` map and the honesty `note` publish inside `index.json`, not in the viewer.** §6.2 requires "a published per-category reason"; a reason that ships inside a binary is not published. Same argument Plan 3 made for carbon's `not_counted`.
14. **Tombstones render differently from silence, and omissions are named as a count.** §6.4's principle, borrowed: unexplained absence and declared absence must not look the same, and a corpus that quietly contains fewer sessions than it did is worse than one that says how many it withheld.
15. **Assistant turns publish a gist and tool *names*; user turns publish redacted text.** Tool names are ops narrative, which §6.2 explicitly keeps, and they make the record legible without publishing a single tool input or result.
16. **Five Plan-3 carries land here** (`chainVerificationFailedMsg` → `internal/ledger` in Task 1; `check -source` in Task 10; `ledgerEntriesFunc`/`SeenIDs` retirement in Task 12; the `Sum()` guard in Task 1).
