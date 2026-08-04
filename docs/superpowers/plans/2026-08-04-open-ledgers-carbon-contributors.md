# Open Ledgers — Carbon, Contributors, and `carlos ledger check`

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 3 of the open-ledgers rollout (`docs/superpowers/specs/2026-08-03-open-ledgers-design.md` §9.3) — the two *generated* feeds. Carbon (§3.1) accrues token-usage sums from the local Claude transcripts on the machine that runs it and publishes period rows with Eleven's factors applied to output tokens; Contributors (§3.2) publishes a full-replacement snapshot of who built the four CARLOS repos, humans from GitHub commit authorship and AI from `Co-Authored-By` trailers. Both get typed pages in the viewer Plan 2 built, and `carlos ledger check` (§5.3) lands with them, because carbon is the first ledger that can be *owed*.

**Architecture:** Both feeds follow the accrual-package pattern Plan 2 established — a pure package under `internal/ledger/<name>` (strict parse of curated inputs, injectable collectors, payload contract test as the published-shape allowlist), a thin CLI verb in `cli.go` that does all the I/O, and chain reads through the console's member-gated `/entries` door because contributor machines hold no bucket credentials. Where the two differ is their idempotency shape, and that difference is the plan's spine: **milestones dedup on a set of ids; carbon dedups on non-overlapping time intervals per source; contributors dedups on "is this snapshot different from the head one".** Nothing new is added to the edge, the publisher, or the discovery index — carbon and contributors are ordinary chains under an app that already publishes, and their pages are two more entries in the client-side `RENDERERS` table.

**Tech Stack:** Go stdlib + existing repo packages (`internal/ledger`, `internal/status`, `internal/console`). Transcript reading is a bounded filesystem walk of `~/.claude/projects` with `encoding/json` decoding into a fixed narrow record. Contributor collection shells out to `gh` on the operator's machine (never on a box), through a `jq` projection that is itself the redaction. Page assets: the existing hand-written `ledgers.html`, no frameworks, no external requests, no remote images.

**This is Plan 3 of the spec's rollout.** Plan 1 (`2026-08-03-open-ledgers-primitive.md`, PR #37) shipped the primitive. Plan 2 (`2026-08-03-open-ledgers-pages.md`, PR #41) shipped `ledger.Walk`, the chain read door, `carlos ledger log`, the roadmap and milestones chains, the status-site ledger pages with typed-renderer dispatch, the `/ledgers/` discovery index, and the masthead nav — whose `NAV_LEDGERS` array already names `carbon` and `contributors`, so those links light up the moment these chains are published.

---

## Global Constraints

Carried from Plans 1–2, plus this plan's own:

- **The fleet pipeline is not touched.** `status.Fleet`, `status.Box`, `BuildFleet`, `PublishFleet`, `pageAssets`, `internal/status/snapshot.go` and `internal/status/contract_test.go` are read-only for this plan. This plan's only `internal/status` edits are to `assets/ledgers.html`, `assets/ledgers.css`, and `ledgers_test.go`.
- **Fail-closed, indistinguishably.** Unchanged: every ledger path 404s unless the manifest reads, parses, says `public: true`, and names the ledger. Carbon and contributors become public only when an operator runs `carlos ledger publish`; until then they accrue privately and serve nothing.
- **Console-API-only writes, and all-or-nothing chain accounting.** Accrual tools read chains through the member-gated read door and write through `append`. A chain scan that cannot account for every entry HEAD claims is a hard error, never a partial dedup — carried verbatim from Plan 2's milestones and now shared by carbon.
- **Wire shapes are additive forever; published payload shapes get a contract test that IS the allowlist.** Adding a field means updating the test first (§6.5).
- **Repo-local input files are strict.** `docs/ledgers/*.json` parse with `DisallowUnknownFields`.
- **Page rules, non-negotiable:** text nodes only, never `innerHTML`; every chain-supplied key prefix-pinned through `keyOK`/`pathForKey` before it becomes a URL; every URL rendered as a link goes through `safeHref`; same-origin only — no `http(s)://` literal, no `<script src>`, no protocol-relative reference. **New in this plan: and no remote images, ever.** The contributors schema carries `avatar` URLs; the page renders initials, never an `<img>`. A privacy ledger that beacons every reader's IP to a third party to draw a face is a contradiction, and the same-origin asset test would catch it anyway.
- **Transcripts are read for usage sums only, never content (§3.1, §6.1).** The transcript parser decodes into ONE fixed struct carrying `type`, `timestamp`, `sessionId`, `message.id` and the four `message.usage` token counts. It has no field for message content, `cwd`, `gitBranch`, `model`, or tool results, and a contract test proves planted secrets, paths, branch names and session ids reach no payload.
- **Every published number is an aggregate over a whole window, or it is not published.** A capped/truncated collection is a hard error, never a smaller number silently published (§6.1: "a source that can't be honestly resolved is omitted, never zeroed or guessed"). This is why both collectors refuse rather than truncate.
- **Local state written by these tools is 0600 and never published.** The carbon source salt (`~/.carlos/ledger-source`) is a secret whose only job is to make a public label reveal nothing.
- Payload cap 64 KiB, blob cap 4 MiB, ledger names `^[a-z0-9][a-z0-9-]{0,63}$`, ≤64 published ledgers, `Title` ≤120 B — all enforced at the write door; nothing here relaxes them, and the contributors snapshot proves at test time that its own cap fits inside the payload cap.
- Build gates before any commit: `go build ./... && go vet ./... && go test ./... -count=1` clean; `gofmt -l` clean for touched files. Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`.
- Commit messages area-prefixed (`ledger:`, `console:`, `status:`, `cli:`, `docs:`), ending with `Co-Authored-By: Claude Fable 5 <noreply@anthropic.com>`.

---

## Design decisions (settled here, with rationale)

1. **Carbon appends one entry per accrual run, covering a day-aligned inclusive `[period_start, period_end]`.** §3.1 says "each accrual run appends one entry per period; the page sums the chain" — so the entry is the period, not the day. Periods are whole UTC days and the default `period_end` is *yesterday*: a partly-finished day is never counted, so re-running twice in one afternoon can never produce two different answers for the same day. The operator who wants day granularity accrues daily; `check` tells them when they haven't.
2. **Carbon's dedup key is the interval, per source, and overlap is refused loudly.** There is no synthetic `id` field (the schema is Eleven's, verbatim). The accrue run walks the whole chain, collects every period belonging to *this machine's* source label, and refuses to append anything intersecting one. The next run's `period_start` is the day after this source's newest `period_end`. Per-source, because two machines legitimately publish overlapping wall-clock periods for their own separate usage; a global watermark would make the second machine unable to accrue at all. CAS on HEAD (§2.2) still handles the concurrent-write race; this handles the *semantic* race the spec names ("two long-lived branches accruing the same window").
3. **The factors and the honesty string travel in every entry, not just on the page.** `factors_mg_co2e_per_output_token` and `not_counted` are published inside each payload. A reader must be able to re-derive `kg_central` from the same entry's own numbers without trusting a viewer that ships in a binary; and if the factors are ever revised, old rows still say which numbers produced their kilograms. The `totals` block of §3.1 is the page summing the chain, which is exactly what §3.1 says it is.
4. **Factors multiply output tokens only.** `fresh_input_tokens` and `cache_read_tokens` are published because the schema publishes them and because they are the honest measure of how much reading the work took — but Eleven's factors are per *output* token, and applying them to input would be inventing a methodology while claiming comparability with Eleven's. The `not_counted` string says this in words.
5. **Contributors publishes a full snapshot as the entry payload, not a blob.** Real numbers: four repos, realistically under 50 contributors, ~350 B each worst case → ~18 KiB, and the package's own 200-contributor cap tests out at ~45 KiB, inside the 64 KiB payload cap. Roadmap uses a blob because its corpus is a file in the repo that `sha256sum` can be run against; contributors has no repo-side file, so a blob would be an extra object with nothing to compare it to and an extra round trip on the page.
6. **The carbon source label is derived from a locally-generated random secret, never from a hostname or machine id.** The label space is 40×40 = 1600 name-pairs, so a label reveals nothing on its own — but `status.Label(hostname)` would be a *confirmation oracle*: anyone with a guessed hostname can compute its label and check. `internal/status`'s box labels hash a high-entropy machine id, which is why the same function is safe there and not here. Same word lists, different input.
7. **Avatars are published in the JSON and never rendered as images.** The schema is kept verbatim (§3.2) because comparability with Eleven's feed is the reason it was adopted verbatim; the page renders initials in a CSS circle and links the contributor's profile through `safeHref`. An asset contract test bans `<img`, `.src =`, and `createElement("img")` outright.
8. **Contributors' `check` line can never set the exit code.** §3.2: "staleness costs nothing (no pruning window), so it gets a `check` line but no nag hook." The line reports how old the snapshot is; only carbon (and, in Plans 4–5, prompts and access) can make `check` exit non-zero.
9. **`check` renders an unreachable console as `unknown`, and `unknown` is not owed.** A nag hook that fires on a flaky network trains people to ignore it, which costs more honesty than the missed nag saves.
10. **Four deferred items from Plan 2 land here, in Task 1, because they are on this plan's read path.** `ledger.ErrChain`, the `Walk` byte budget, the `entries` row in the store-failure table, and the HEAD-then-zero-cursor race. The PR-title truncation lands in the sweep task. Everything else on the carry list stays carried.

---

### Task 1: The shared chain scan — `ErrChain`, a byte budget, and one all-or-nothing walker

**Goal:** Close the four Plan 2 carries that sit on the read path carbon and contributors are about to use, and hoist milestones' whole-chain scan into `internal/ledger` so carbon can dedup through the same all-or-nothing guarantee rather than a second copy of it.

**Files:**
- Create: `internal/ledger/scan.go`, `internal/ledger/scan_test.go`
- Modify: `internal/ledger/walk.go` (byte budget, `ErrChain` wrapping), `internal/ledger/walk_test.go`
- Modify: `internal/ledger/milestones/accrue.go` (`SeenIDs` reimplemented on `ledger.ScanAll`; `EntriesFunc` becomes an alias — **its tests must pass unmodified**)
- Modify: `internal/console/apiledger.go` (`ledgerStoreError` learns `ErrChain`), `internal/console/apiledger_test.go`
- Modify: `apimode.go` (`ledgerScan` generalises `ledgerSeenIDs`; seed the walk from HEAD's own cursor; `ledgerEntriesMax` follows the budget), `apimode_test.go`

**Interfaces:**

```go
package ledger

// MaxWalkBytes bounds one Walk call by SIZE as well as by count. MaxWalk
// entries of MaxPayload each is ~12.8 MiB, which is a response body no
// reader asked for and no client should have to buffer. The budget is
// checked AFTER each entry is appended, so a single oversized entry still
// comes back alone: a page that could return nothing would be a walk that
// cannot make progress.
const MaxWalkBytes = 2 << 20

// ErrChain marks a failure of the chain's own integrity — a key outside this
// ledger, bytes that don't hash to what the chain claims, an entry naming
// another ledger, an unparseable entry or HEAD. It is deliberately NOT a
// store error: "the bucket is unreachable" invites a retry and "these bytes
// are not what the chain says they are" never should.
var ErrChain = errors.New("ledger: chain integrity failure")

// PageFunc reads one page of a chain, newest first, resuming from `from`.
// Implemented by the console read door on a credential-less machine and by a
// direct Walk on a box. next is nil at genesis.
type PageFunc func(ctx context.Context, from Cursor, limit int) ([]Step, *Cursor, error)

// ScanAll walks a WHOLE chain from `from`, MaxWalk-sized page by page,
// handing every step to visit. All-or-nothing: more than maxWalk entries, a
// page error, or a visit error returns (0, err) and NO partial state — a
// dedup decision made against half a chain is not a dedup decision. Returns
// the number of entries walked, which is what lets a caller cross-check
// against HEAD's own count.
func ScanAll(ctx context.Context, page PageFunc, from Cursor, maxWalk int, visit func(Step) error) (int, error)
```

`Walk` changes: accumulate `len(eb)` per entry and stop once the total reaches `MaxWalkBytes`, returning the cursor reached (an ordinary short page — the resume contract already covers it); wrap the four integrity errors and the two corrupt-JSON errors with `%w` on `ErrChain`, leaving the `get` failure path untouched so `errors.Is(err, os.ErrNotExist)` still reaches the read door's 404.

`milestones.SeenIDs` keeps its exact signature and error strings and becomes a `ledger.ScanAll` call with an id-collecting `visit`; `type EntriesFunc = ledger.PageFunc` (alias, so `apimode.go` compiles unchanged).

`apimode.go`:

```go
// ledgerScan reads HEAD, then walks the whole chain FROM HEAD'S OWN CURSOR
// and refuses to trust the walk unless it accounted for exactly as many
// entries as that HEAD claimed. Seeding from the cursor rather than the zero
// cursor is what makes the count check honest: a chain that grows between
// the HEAD read and the walk would otherwise re-read a NEWER head and walk
// past the count, and the error would say "the chain read is incomplete"
// about a read that was, if anything, too complete.
func (s *apiSession) ledgerScan(ctx context.Context, account, app, name string, maxWalk int, visit func(ledger.Step) error) error
```

`ledgerSeenIDs` becomes a five-line wrapper over `ledgerScan` (milestones' CLI path and tests unchanged). `ledgerEntriesMax` becomes `ledger.MaxWalkBytes + 1<<20` with its comment updated to say why.

Console: `ledgerStoreError` gains, before its generic 500,

```go
if errors.Is(err, ledger.ErrChain) {
    jsonError(w, http.StatusInternalServerError,
        "this ledger's chain failed verification — its stored bytes do not match what the chain claims")
    return
}
```

Still a 500 (not the caller's fault, not retry-worthy) and still leaking no key, bucket or request id — but a member reading their own app's chain is entitled to know the difference between "we couldn't reach the store" and "the store answered and the answer was wrong."

**Test cases (by name):**
- `internal/ledger`: `TestWalkStopsAtByteBudget`, `TestWalkReturnsOneOversizeEntryRatherThanNone`, `TestWalkByteBudgetCursorResumesWithoutGaps`, `TestWalkIntegrityFailuresAreErrChain` (four sub-cases: foreign prefix, sha mismatch, corrupt entry, foreign ledger name), `TestWalkStoreFailureIsNotErrChain`, `TestVerifyWalksWholeChainUnderByteBudget`, `TestScanAllVisitsEveryEntryNewestFirst`, `TestScanAllSeedsFromGivenCursor`, `TestScanAllRefusesOverlongChain`, `TestScanAllReturnsNothingOnPageError`, `TestScanAllReturnsNothingOnVisitError`
- `internal/console`: `TestAPILedgerEntriesRespectsByteBudget`, `TestAPILedgerEntriesChainIntegrityFailureIs500AndNamesTheProblem`, `TestAPILedgerStoreFailureStatuses` (**add the `entries` row to the broken-bucket table** — the Plan 2 carry)
- root: `TestLedgerScanSeedsFromHeadCursor`, `TestLedgerScanRefusesShortWalk` (existing behaviour, re-asserted through the generalised helper)

**Done when:** `go test ./internal/ledger/... ./internal/console/ -count=1` green with **every existing milestones and verify test unmodified**; `TestAPILedgerStoreFailureStatuses` covers all four doors.

---

### Task 2: `internal/ledger/carbon` — the transcript scan, the source label, and the payload

**Goal:** Everything carbon knows how to do, with no network and no CLI: read local transcripts into per-UTC-day usage buckets, derive a stable anonymous source label, and build the one published payload shape.

**Files:**
- Create: `internal/ledger/carbon/{carbon.go, scan.go, source.go}` + `{carbon_test.go, scan_test.go, source_test.go, contract_test.go}` + `testdata/projects/…` (a miniature `~/.claude/projects` tree: one session file, one `<session>/subagents/*.jsonl`, one fork of an existing session, one malformed line, one overlong line, one planted-secret line)
- No CLI changes in this task.

**Grounded facts the fixtures must encode** (measured on this machine, 2026-08-04, and the reason the parser is shaped the way it is):

| fact | measurement |
|---|---|
| Streaming writes the same `message.id` several times with identical usage | 1131 assistant lines → 515 distinct ids in one session file; naive line-summing over-counted output tokens 2.5× |
| Resume/fork copies history into a new session file | 23 of 2248 ids appeared in two files in one project dir |
| Subagent transcripts live at `<project>/<session>/subagents/*.jsonl` | 1471 of 1596 files are below depth 2; excluding them under-counts a heavy day's output tokens by ~1.5× |
| One busy day, deduped, all projects | 2026-08-03: 20 sessions, 5.24 M output tokens, 91.9 M fresh input, 2.55 G cache-read → 2.88 kg central |

```go
// Package carbon reads token-usage SUMS from the local Claude transcripts on
// the machine it runs on — never content — and builds the published carbon
// row. Spec §3.1, §6.1.
package carbon

const Schema = 1

// Eleven's factors, adopted as-is for comparability (spec §10.2), in
// mg CO2e per OUTPUT token. They are applied to output tokens and to nothing
// else; see NotCounted.
const (FactorLowMg = 0.1; FactorCentralMg = 0.55; FactorHighMg = 3.0)

const (
    MaxNote            = 500
    MaxSourceLabel     = 64
    MaxChainWalk       = 10000
    PruneHorizonDays   = 7        // the local transcript prune horizon, per §5.3
    MaxTranscriptFiles = 20000
    MaxLineBytes       = 16 << 20
)

// Factors is published INSIDE every entry, not once per document: kg_* are
// derived numbers, and a reader must be able to re-derive them from the same
// entry's own fields without trusting a viewer.
type Factors struct {
    Low     float64 `json:"low"`
    Central float64 `json:"central"`
    High    float64 `json:"high"`
}

// Payload is the chain ENTRY payload: Eleven's row (§3.1) verbatim, plus the
// factors block and the not_counted honesty string the same section names as
// part of the published document. The totals block is the PAGE summing the
// chain, which is what §3.1 says it is.
type Payload struct {
    PeriodStart      string  `json:"period_start"` // YYYY-MM-DD UTC, inclusive
    PeriodEnd        string  `json:"period_end"`   // YYYY-MM-DD UTC, inclusive
    Source           string  `json:"source"`       // anonymous name-pair label, never a hostname
    Basis            string  `json:"basis"`        // "measured" | "extrapolated"
    Sessions         int     `json:"sessions"`
    OutputTokens     int64   `json:"output_tokens"`
    FreshInputTokens int64   `json:"fresh_input_tokens"`
    CacheReadTokens  int64   `json:"cache_read_tokens"`
    KgLow            float64 `json:"kg_low"`
    KgCentral        float64 `json:"kg_central"`
    KgHigh           float64 `json:"kg_high"`
    Note             string  `json:"note"`
    Factors          Factors `json:"factors_mg_co2e_per_output_token"`
    NotCounted       string  `json:"not_counted"`
}

// Period is an inclusive day range. Inclusive because a human reading "1st to
// 3rd" on a public page expects three days; the arithmetic below converts to
// half-open internally and says so at every boundary.
type Period struct{ Start, End string } // YYYY-MM-DD

func (p Period) Valid() error
func (p Period) Overlaps(q Period) bool
func NextStart(after Period) string          // the day after after.End
func Periods(steps []ledger.Step, source string) ([]Period, error) // hard error on any entry it cannot account for

// Usage is one period's sums plus what it took to get them.
type Usage struct {
    Sessions         int
    OutputTokens     int64
    FreshInputTokens int64
    CacheReadTokens  int64
    Messages         int
    SkippedLines     int
}

// Day is one UTC day's bucket. SessionIDs are counted and NEVER published —
// only their cardinality reaches a payload.
type Day struct {
    Date             string
    OutputTokens     int64
    FreshInputTokens int64
    CacheReadTokens  int64
    Messages         int
    sessionIDs       map[string]struct{}
}

type Scan struct {
    Days          map[string]*Day
    FilesScanned  int
    FilesSkipped  int    // mtime older than the window — cannot hold a message inside it
    SkippedLines  int    // exceeded MaxLineBytes
    DuplicateMsgs int
    OldestFileDay string // from mtimes only, no read: what the prune horizon is eating
}

// ScanTranscripts walks root recursively (subagent transcripts live two
// levels down and are most of the spend), reads only files whose mtime is at
// or after from — an append-only transcript last written before the window
// cannot hold a message inside it — and buckets every assistant message's
// usage by the UTC date of its timestamp, DEDUPED BY message.id across the
// whole scan. Streaming writes a message's line repeatedly and resuming a
// session copies its history into a new file; without the global id set both
// are silent multiple-counting.
func ScanTranscripts(ctx context.Context, root string, from, to time.Time) (*Scan, error)

func (s *Scan) Sum(p Period) Usage                       // unions session sets across the range
func (s *Scan) DaysWithUsage() []string                  // sorted YYYY-MM-DD
func UnaccruedDays(days []string, covered []Period, today string) []string

func BuildPayload(u Usage, p Period, source, basis, note string) (Payload, error)
func (p Payload) Valid() error
func ParsePayload(raw json.RawMessage) (Payload, error)
func DefaultRoot() (string, error)                       // $CLAUDE_PROJECTS_DIR, else ~/.claude/projects
```

`kg_x = round6(float64(OutputTokens) * FactorXMg / 1e6)` — mg to kg, output tokens only, rounded to six decimals so two machines computing the same period agree byte-for-byte.

`fresh_input_tokens = input_tokens + cache_creation_input_tokens`; `cache_read_tokens = cache_read_input_tokens`. Cache *creation* is fresh input the model actually read; cache *reads* are not.

The transcript record, in full — this struct is the privacy boundary:

```go
type record struct {
    Type      string `json:"type"`
    Timestamp string `json:"timestamp"`
    SessionID string `json:"sessionId"`
    Message   struct {
        ID    string `json:"id"`
        Usage struct {
            InputTokens              int64 `json:"input_tokens"`
            OutputTokens             int64 `json:"output_tokens"`
            CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
            CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
        } `json:"usage"`
    } `json:"message"`
}
```

No content, no `cwd`, no `gitBranch`, no `model`, no tool results, no `attachment`.

`NotCounted`, pinned verbatim by a contract test the way Plan 2 pinned the roadmap banner:

> Counted: token usage recorded in local Claude Code transcripts on the machines that accrue to this ledger, output tokens multiplied by the factors above. Not counted: work on machines that never accrue here; web and app sessions; anything upstream of the API — model training, datacentre construction, and the network in between; the energy of running CARLOS's own infrastructure. Input and cache-read tokens are published but never multiplied: the factors are per output token, and applying them further would be inventing a methodology while claiming someone else's.

`source.go`: the label file is `$CARLOS_LEDGER_SOURCE_FILE`, else `~/.carlos/ledger-source`, 0600, written temp-and-rename like `credentialFile.save`, containing 32 hex-encoded random bytes generated on first use. `SourceLabel()` returns `status.Label(salt)`. `$CARLOS_LEDGER_SOURCE` overrides with a literal label (validated `^[a-z]+-[a-z]+$`) for a machine that wants to carry its label somewhere else.

**Test cases (by name):** `TestScanSumsUsagePerUTCDay`, `TestScanDedupsRepeatedMessageIDs`, `TestScanDedupsAcrossForkedSessionFiles`, `TestScanCountsSubagentTranscripts`, `TestScanCountsDistinctSessionsNotMessages`, `TestScanSkipsFilesModifiedBeforeWindow`, `TestScanIgnoresNonAssistantLines`, `TestScanSurvivesMalformedLines`, `TestScanCountsOverlongLinesLoudly`, `TestScanRefusesTooManyFiles`, `TestScanRecordsOldestFileDayFromMtimesOnly`, `TestFreshInputIsInputPlusCacheCreation`, `TestKGDerivedFromOutputTokensOnly` (moving fresh/cache-read leaves every kg unchanged), `TestKGRoundingIsDeterministic`, `TestPayloadValidRejectsUnknownBasis`, `TestPayloadValidRejectsReversedPeriod`, `TestPayloadValidRejectsFuturePeriod`, `TestPayloadValidRequiresNoteOnExtrapolated`, `TestPeriodsRejectsUnaccountableEntry`, `TestPeriodsIgnoresOtherSources`, `TestOverlapsCatchesPartialIntersection`, `TestUnaccruedDaysExcludesCoveredPeriods`, `TestNextStartIsTheDayAfter`, `TestSourceLabelIsStableAcrossCalls`, `TestSourceLabelChangesWithSalt`, `TestSourceLabelFileIs0600`, `TestSourceLabelNeverDerivedFromHostname` (the salt file's bytes are not the hostname, and two runs on the same hostname with different salt files produce different labels)
Contract: `TestCarbonPayloadKeysAllowlisted` (exactly the fourteen keys), `TestCarbonPayloadCarriesFactorsAndNotCounted`, `TestNotCountedTextVerbatim`, `TestCarbonPayloadCarriesNoTranscriptContent` (the fixture plants `sk-ant-fixture-secret`, an absolute cwd, a branch name and a session UUID; none appears in the marshalled payload bytes), `TestCarbonPayloadCarriesNoSessionIdentifiers`

**Done when:** `go test ./internal/ledger/carbon/ -count=1` green; a scan of the real `~/.claude/projects` (manual, not in CI) reproduces the day table above within rounding.

---

### Task 3: `carlos ledger carbon accrue`

**Goal:** The operator-facing verb: read the chain, refuse overlap, show the row, append on confirm — and the by-hand path for a window the prune horizon already ate.

**Files:**
- Modify: `cli.go` (`RunLedger` gains `carbon`; `RunLedgerCarbon` + `runLedgerCarbonAccrue`; `ledgerUsage` and a `carbonLedgerUsage`)
- Modify: `apimode.go` if a carbon-shaped scan helper is wanted (prefer: call `ledgerScan` directly from `cli.go` with a carbon `visit`)
- Test: `cli_test.go`, `apimode_test.go`

```
carlos ledger carbon accrue -app <a> [-account ops]
  [-transcripts <dir>] [-from YYYY-MM-DD] [-to YYYY-MM-DD]
  [-source <label>] [-note <s>] [-dry-run] [-yes]
carlos ledger carbon accrue -extrapolated <row.json> -app <a> [...]
```

**Flow, exactly:**

1. Resolve the source label (`-source` > `$CARLOS_LEDGER_SOURCE` > the salt file, generating it if absent) **before** dialing the console, so a first run's file creation is visible in its own right.
2. `ledgerScan` the whole chain with `carbon.Periods`, cross-checked against HEAD's count (Task 1). No HEAD → genesis. Any entry that doesn't parse as a carbon row → hard error naming the key.
3. `period_start` = `-from` if given, else `NextStart(newest period for THIS source)`, else — at genesis — the earliest local transcript day. `period_end` = `-to` if given, else yesterday (UTC).
4. `period_start > period_end` → `nothing to accrue — this source's chain is current through <date>`, exit 0.
5. Refuse if the proposed period intersects **any** of this source's existing periods, naming both: `refusing to append <a>..<b>: it overlaps <c>..<d> already published by this source (<label>) — narrow -from, or publish a correction as a new period`.
6. Scan transcripts over the period; build the payload; `Valid()`.
7. If the chain's watermark is older than the oldest local transcript day, print the gap loudly: `warning: this source's chain is current through X, but the oldest transcript still on this machine is Y — the days between are gone from here and can only be published with -extrapolated`.
8. Print the row as a table (period, source, basis, sessions, the three token sums, kg low/central/high) plus the skipped-line count if any; `-dry-run` stops here having written nothing but the salt file; without `-yes`, confirm interactively (`confirmYes`, Plan 2's helper).
9. Append one entry. Print `appended carbon <start>..<end> (<n> sessions, <out> output tokens, <kg> kg central)`.

`-extrapolated <file>` replaces steps 6–7 with a strict parse (`DisallowUnknownFields`) of a hand-written row `{period_start, period_end, sessions, output_tokens, fresh_input_tokens, cache_read_tokens, note}`; `basis` is forced to `"extrapolated"`, `note` is **required and non-empty** (an estimate with no stated method is a number pretending to be a measurement), and the same overlap refusal applies. This is the documented answer to §5.3's "a missed week is lost and must be extrapolated by hand".

**Test cases (by name):** `TestRunLedgerCarbonAccrueRequiresApp`, `TestCarbonAccrueDryRunWritesNothing`, `TestCarbonAccrueContinuesFromThisSourcesWatermark`, `TestCarbonAccrueIgnoresAnotherSourcesWatermark`, `TestCarbonAccrueRefusesOverlappingPeriod`, `TestCarbonAccrueNothingToAccrueExitsClean`, `TestCarbonAccrueRefusesUnaccountableChainEntry`, `TestCarbonAccrueWarnsWhenTranscriptsWerePruned`, `TestCarbonAccrueExtrapolatedRequiresNote`, `TestCarbonAccrueExtrapolatedRejectsUnknownField`, `TestCarbonAccrueGeneratesSourceLabelOnce`

**Done when:** `go test ./... -count=1` green; against a fake console and the `testdata` transcript tree, a second `accrue` with no new transcript days appends nothing and says so.

---

### Task 4: `internal/ledger/contributors` — collectors, overlay, snapshot

**Goal:** Everything contributors knows how to do, with no network: turn a projected `gh` commit feed into an aggregated snapshot, apply the curated overlay, and prove the published shape carries no email and no hidden person.

**Files:**
- Create: `internal/ledger/contributors/{contributors.go, overlay.go, source_gh.go, aggregate.go}` + `{contributors_test.go, overlay_test.go, source_gh_test.go, aggregate_test.go, contract_test.go}` + `testdata/{commits.json, user.json}`
- Create: `docs/ledgers/contributors.json` (curated overlay seed)

```go
package contributors

const Schema = 1
const (
    MaxContributors   = 200
    MaxName           = 100
    MaxBio            = 280
    MaxURL            = 300
    MaxRepos          = 16
    MaxCommitsPerRepo = 5000
)

// Contributor is Eleven's row verbatim (§3.2). hidden is declared so a
// hidden overlay row round-trips and a consumer reusing this schema parses —
// this generator never emits it true, because a hidden contributor is
// dropped from the list entirely rather than published with a flag.
type Contributor struct {
    ID      string `json:"id"`   // "gh:<login>" | "ai:<slug>"
    Kind    string `json:"kind"` // "human" | "ai"
    Name    string `json:"name"`
    Bio     string `json:"bio"`
    Commits int    `json:"commits"`
    URL     string `json:"url"`
    Avatar  string `json:"avatar"` // published; NEVER rendered as an image (page rules)
    Hidden  bool   `json:"hidden,omitempty"`
}

// Payload is the whole current-state document — one entry per accrual, a
// full replacement, because that is what Eleven publishes and what a reader
// of "who built this" wants: the list, not a diff to apply.
type Payload struct {
    UpdatedAt    string        `json:"updated_at"` // RFC3339 UTC
    Repo         string        `json:"repo"`       // every repo aggregated, comma-joined, in order
    Metric       string        `json:"metric"`     // "commits" | "commits since YYYY-MM-DD"
    Contributors []Contributor `json:"contributors"`
}

// Commit is the ONLY shape a collector returns. There is no author-email
// field on it at all: the jq projection below never asks GitHub for one, and
// a trailer's address is split at the "@" inside ParseTrailer so that only
// the domain survives the function that reads it.
type Commit struct {
    SHA       string
    Login     string    // "" when GitHub cannot attribute the commit
    IsBot     bool
    CoAuthors []Trailer
}

type Trailer struct {
    Name        string // the display name as the trailer wrote it
    EmailDomain string // "anthropic.com" — the local part never leaves ParseTrailer
}

type Source interface {
    Commits(ctx context.Context, repo string, since time.Time) ([]Commit, error)
    User(ctx context.Context, login string) (Profile, error)
}
type Profile struct{ Login, Name, Bio, URL, Avatar string }

// GH shells out to `gh` on the OPERATOR's machine. Run is injectable so every
// collector test is a fixture.
type GH struct {
    Run          func(ctx context.Context, args ...string) ([]byte, error)
    MaxPerRepo   int
    AICommitOnly bool
}
func NewGH() *GH

func ParseTrailer(line string) (Trailer, bool)
func Aggregate(commits map[string][]Commit, profiles map[string]Profile, aiDomain string) ([]Contributor, error)
func ParseOverlay(raw []byte) (Overlay, error)
func (o Overlay) Apply(in []Contributor) []Contributor
func BuildPayload(rows []Contributor, repos []string, since time.Time, now time.Time) (Payload, error)
func ParsePayload(raw json.RawMessage) (Payload, error)
func Same(a, b Payload) bool // ignores updated_at
```

**The `gh` calls, and why they are the redaction:**

- commits: `gh api "repos/<r>/commits?per_page=100[&since=<RFC3339>]" --paginate --jq -c '.[]|{sha:.sha, login:(.author.login//""), bot:((.author.type//"")=="Bot"), trailers:(.commit.message|split("\n")|map(select(test("(?i)^co-authored-by:"))))}'` — NDJSON, one object per commit. The author's email, the commit title and the message body are never asked for, so they never enter the process. Over the cap → hard error (`refusing to publish counts from a truncated commit scan`), never a truncated count.
- profiles: `gh api users/<login> --jq -c '{login,name,bio,html_url,avatar_url}'`, once per surviving human login (realistically <50). GitHub's `email` field is not in the projection.

**Identity rules:**
- Humans: `id = "gh:" + login`, `kind: "human"`, name/bio/url/avatar from the profile — §6.1's "public GitHub identity + self-written bio only".
- AI: one row per **trailer display name** whose email domain is `anthropic.com`; `id = "ai:" + slug(name)`. This repo's own history carries `Claude Fable 5`, `Claude Opus 5`, `Claude Sonnet 5` across 305 trailers in two spellings (`Co-Authored-By` / `Co-authored-by`), so the match is case-insensitive and the rows stay separate: which model did the work is exactly the interesting fact, and merging them into one "Claude" would erase it. `commits` counts commits carrying at least one trailer for that identity (a commit with two trailers for the same name counts once). Default `url: "https://claude.com/claude-code"`, empty bio and avatar unless the overlay says otherwise.
- Bot accounts and commits GitHub cannot attribute are counted toward nobody and appear nowhere. The ledger publishes per-contributor counts, never a repo total, so nothing is silently zeroed by that omission.
- Sort by `(commits desc, id asc)`.

**Overlay** (`docs/ledgers/contributors.json`, strict parse):

```jsonc
{ "schema": 1,
  "contributors": [
    { "id": "ai:claude-fable-5", "bio": "…", "url": "https://claude.com/claude-code" },
    { "id": "gh:someone", "hidden": true }
  ] }
```

An overlay row may set `hidden` for **any** id, and may set `bio`/`url`/`avatar` **only for `ai:` ids**. A human's bio comes from their own GitHub profile and from nowhere else — a repo file that lets one contributor write another's public biography is a hole the tool can close in code, so it does.

**Test cases (by name):** `TestGHCommitsProjectsOnlyLoginAndTrailers` (assert the exact `--jq` argument; the fixture's author email cannot be reached by it), `TestGHCommitsRefusesOverCap`, `TestGHCommitsSurfacesCommandError`, `TestGHUserProjectionOmitsEmail`, `TestParseTrailerKeepsDomainNotEmail`, `TestParseTrailerAcceptsBothSpellings`, `TestAggregateCountsHumansByLogin`, `TestAggregateCountsAIByTrailerName`, `TestAggregateCountsACommitOncePerIdentity`, `TestAggregateSkipsBotAccounts`, `TestAggregateOmitsUnattributedCommits`, `TestAggregateSortsByCommitsThenID`, `TestAggregateRefusesOverContributorCap`, `TestParseOverlayRejectsUnknownField`, `TestParseOverlayRejectsDuplicateID`, `TestParseOverlayRejectsBioOnHumanRow`, `TestOverlayHidesContributorEntirely`, `TestBuildPayloadRepoNamesEveryRepoAggregated`, `TestBuildPayloadMetricNamesTheWindow`, `TestSameIgnoresUpdatedAt`
Contract: `TestContributorsPayloadKeysAllowlisted` (row keys exactly `id,kind,name,bio,commits,url,avatar` with `hidden` optional; payload keys exactly `updated_at,repo,metric,contributors`), `TestContributorsPayloadCarriesNoEmail` (fixture plants `octocat@example.com` and `noreply@anthropic.com`; neither appears in the marshalled bytes, and no `@` survives outside a URL), `TestHiddenContributorNeverAppearsInPayload` (their login, name and bio appear nowhere), `TestSnapshotAtCapFitsPayloadCap` (200 rows at every field's cap marshal to under `ledger.MaxPayload`)

**Done when:** `go test ./internal/ledger/contributors/ -count=1` green; `TestSnapshotAtCapFitsPayloadCap` prints the measured worst-case size in its failure message so the headroom is visible.

---

### Task 5: `carlos ledger contributors accrue`

**Goal:** The verb. Read the head snapshot, collect a new one, append only if it differs.

**Files:**
- Modify: `cli.go` (`RunLedger` gains `contributors`; `RunLedgerContributors` + `runLedgerContributorsAccrue`; usage text)
- Test: `cli_test.go`

```
carlos ledger contributors accrue -app <a> [-account ops]
  [-repos carlosframework/platform,carlosframework/rastrillo,carlosframework/website,carlosframework/skills]
  [-overlay docs/ledgers/contributors.json] [-since YYYY-MM-DD]
  [-dry-run] [-yes] [-force]
```

**Flow:** parse the overlay before dialing (Plan 2's before-dialing convention) → session → read the head entry only (`ledgerEntries` with `limit: 1`; `errNoLedgerHead` is genesis) → collect commits and profiles → aggregate → apply overlay → `BuildPayload` → marshal and refuse locally if it exceeds `ledger.MaxPayload`, naming the size (a 413 from the write door tells the operator nothing about which repo made it big) → if `Same(new, head)` and not `-force`: `contributors unchanged (<n> contributors) — nothing appended`, exit 0 → print the table → `-dry-run` stops → confirm unless `-yes` → one append.

The unchanged-check decodes the head payload into this package's own typed struct and compares field by field ignoring `updated_at`, so no digest field is added to a schema that is supposed to be Eleven's verbatim.

**Test cases (by name):** `TestRunLedgerContributorsAccrueRequiresApp`, `TestContributorsAccrueDryRunWritesNothing`, `TestContributorsAccrueUnchangedSnapshotAppendsNothing`, `TestContributorsAccrueForceAppendsUnchangedSnapshot`, `TestContributorsAccrueAppendsOnCountChange`, `TestContributorsAccrueRefusesOversizePayloadLocally`, `TestContributorsAccrueGenesisAppends`

**Done when:** `go test ./... -count=1` green; with a fixture `Run`, a second `accrue` over identical fixtures appends nothing.

---

### Task 6: `carlos ledger check` — owed work, not file age

**Goal:** §5.3's freshness verb, with the two lines this plan's feeds can produce and a shape Plans 4–5 extend by adding rows.

**Files:**
- Create: `internal/ledger/check/{check.go, check_test.go}`
- Modify: `cli.go` (`RunLedger` gains `check`; `runLedgerCheck`; usage text), `main.go` (the one-line verb summary)
- Test: `cli_test.go`

```go
package check

type State string
const (
    StateOK      State = "ok"
    StateOwed    State = "owed"
    StateWarn    State = "warn"    // owed AND near a deadline
    StateUnknown State = "unknown" // could not be determined — never owed
    StateNA      State = "n/a"
)

type Line struct {
    Ledger string `json:"ledger"`
    State  State  `json:"state"`
    Detail string `json:"detail"`
}

type Report struct{ Lines []Line `json:"lines"` }

func (r *Report) Add(l Line)
func (r Report) Owed() bool                 // any StateOwed or StateWarn
func (r Report) Write(w io.Writer) error    // ✅ / ⚠️ / — table, matching /end-session's shape
func (r Report) WriteJSON(w io.Writer) error

// Carbon is pure: the caller does the console and filesystem work and hands
// in what it found. days are local transcript days with usage; covered are
// this source's already-published periods.
func Carbon(source string, days []string, covered []carbon.Period, today string, horizonDays int) Line

// Contributors NEVER returns an owed state (§3.2: a check line, no nag).
func Contributors(updatedAt time.Time, now time.Time) Line
```

`Carbon`'s wording:
- clean → `ok`, `current through <date> (source <label>)`
- unaccrued days, none older than the horizon → `owed`, `<n> unaccrued transcript day(s): <first>…<last>`
- oldest unaccrued day at or past `horizonDays` → `warn`, `<n> unaccrued day(s); the oldest (<date>) is <k> days old — local transcripts are pruned around day <horizon>, and a pruned day can only be published with -extrapolated`

CLI: `carlos ledger check -app <a> [-account ops] [-transcripts <dir>] [-horizon 7] [-timeout 10s] [-json]`. Exit 1 when `Owed()`, 0 otherwise — including when a line is `unknown`, because a nag that fires on a flaky network is a nag people learn to skip. A chain read failure or a missing console session renders as `unknown` with the reason; only real owed work is non-zero.

Plans 4 and 5 add `prompts` and `access` by adding a `Line` producer and one call site. That extension point is the whole reason `Report` is a type and not a `fmt.Printf`.

**Test cases (by name):** `TestReportOwedWhenAnyLineOwed`, `TestReportWarnCountsAsOwed`, `TestReportUnknownIsNeverOwed`, `TestReportWriteShapesTheTable`, `TestCarbonLineCleanWhenCurrent`, `TestCarbonLineCountsUnaccruedDays`, `TestCarbonLineNeverCountsToday`, `TestCarbonLineWarnsPastPruneHorizon`, `TestContributorsLineNeverOwed`, `TestContributorsLineReportsAge`, root: `TestRunLedgerCheckExitsNonZeroWhenOwed`, `TestRunLedgerCheckCleanExitsZero`, `TestRunLedgerCheckUnknownChainExitsZero`, `TestRunLedgerCheckJSONShape`

**Done when:** `go test ./internal/ledger/check/ ./... -count=1` green; `carlos ledger check -app platform` against a fake console prints a two-line table and the exit code matches the table.

---

### Task 7: The carbon typed renderer

**Goal:** `/ledgers/<sqid>/<app>/carbon` renders as a carbon page: the factors it was computed with, the honesty string, running totals that say exactly what they cover, and one row per period.

**Files:**
- Modify: `internal/status/assets/ledgers.html` (`carbonPayload`, `renderCarbon`, `carbonView`, `emitCarbonRow`, `RENDERERS`), `internal/status/assets/ledgers.css`
- Test: `internal/status/ledgers_test.go`

**Dispatch:** `var RENDERERS = { roadmap: renderRoadmap, milestones: renderMilestones, carbon: renderCarbon, contributors: renderContributors };` — one table, one `rendererFor`, unchanged own-property lookup.

**View:** `typedHead(ctx, head, carbonPayload, …)` first, so a consumer app's differently-shaped `carbon` gets the generic browser. Then:

- header: `HEAD.count` periods · updated · `HEAD.json` link (the existing `chainScaffold`)
- a **totals strip** that accumulates as the walk proceeds, labelled honestly: while more remains, `totals over the <n> period(s) loaded so far — the chain holds <count>`; once `walkBatch` reaches genesis, `totals over the whole chain (<count> periods)`. Totals are sessions, the three token sums, and kg low/central/high. The page never auto-walks an unbounded chain to make a headline number; it says what it has.
- the factors block, from the head entry's own `factors_mg_co2e_per_output_token`, rendered as `low 0.1 · central 0.55 · high 3 mg CO₂e per output token`
- the `not_counted` string as a standing paragraph (a text node, from the payload — the honesty statement is published data, not viewer chrome)
- one row per entry: period, source chip, basis chip (`measured` / `extrapolated`), sessions, output / fresh-input / cache-read tokens, kg central with the low–high range, note, and an `entry` link. An entry that fails `carbonPayload` renders a `problem()` where its row would be — never a skip.

`carbonPayload` type-checks every rendered field, checks `basis` against the array `["measured","extrapolated"]` (an array, not an object — `constructor` is a string too), and requires `factors` to be a record of finite numbers.

**Test cases (by name):** `TestLedgerPageRegistersCarbonRenderer`, `TestCarbonRendererFallsBackToGeneric` (added to `TestTypedRenderersFallBackToGeneric`'s table), `TestCarbonPayloadValidatorChecksEveryRenderedField`, `TestCarbonTotalsLabelStatesItsCoverage` (the asset carries both the partial and the whole-chain wording, and the totals accumulate on `state`), `TestCarbonPageShowsFactorsFromThePayload` (no factor constant is hardcoded in the asset), `TestCarbonPageShowsNotCounted`, `TestCarbonBasisMatchedAgainstArray`, plus Plan 2's same-origin, no-`innerHTML`, single-`fetch`, pinned-key and em-dash assertions re-run over the grown file.

**Done when:** `go test ./internal/status/ -count=1` green; visual check against a locally served store seeded with ≥3 carbon entries, one of them `extrapolated`.

---

### Task 8: The contributors typed renderer

**Goal:** `/ledgers/<sqid>/<app>/contributors` renders the current snapshot as people, and the chain below it as the record of how that list changed — with no image ever loaded from anywhere.

**Files:**
- Modify: `internal/status/assets/ledgers.html` (`contributorsPayload`, `renderContributors`, `contributorsView`, `initials`, `emitContributorsRow`), `internal/status/assets/ledgers.css`
- Test: `internal/status/ledgers_test.go`

**View:** `typedHead` → the head entry's payload IS the current list (one fetch, no walk needed to render the page's main content):

- header: `updated <updated_at> · <n> contributors · metric <metric> · repos <repo>`
- one card per contributor: an initials disc (first letters of `name`, CSS-drawn), the name linked through `safeHref(url)`, a kind chip (`human` / `ai`), the commit count, and the bio as a text node. `avatar` is in the JSON and is **not read by the page at all** — the surest way to never render it.
- below: the change history, one row per chain entry (`ts`, sha12, contributor count, `updated_at`), paged 25 at a time through the same `chainScaffold`/`chainState`/`walkBatch` machinery every other view uses.
- a standing line: *"Names, links and biographies are public GitHub identity, published by the person they describe. Anyone listed can remove themselves; a hidden contributor appears nowhere in this feed."*

**Test cases (by name):** `TestLedgerPageRegistersContributorsRenderer`, `TestContributorsRendererFallsBackToGeneric` (table entry), `TestContributorsPayloadValidatorChecksEveryRenderedField`, `TestContributorsPageNeverLoadsARemoteImage` (`<img` absent from the whole asset; no `.src =`, no `createElement("img")`, no `"avatar"` read anywhere in the file), `TestContributorsPageLinksThroughSafeHref`, `TestContributorsPageShowsKindChips`, `TestContributorsPageCarriesSelfHideSentence`, plus the re-run guard suite.

**Done when:** `go test ./internal/status/ -count=1` green; visual check against a store seeded with a real snapshot containing both a human and an AI row.

---

### Task 9: Sweep, carried fixes, runbook, first real publish

**Goal:** Everything green, the two Plan-2 carries that belong to milestones closed, the operator sequence written down, and both chains live.

**Files:**
- Modify: `internal/ledger/milestones/source_gh.go` + `source_gh_test.go` (PR-title truncation)
- Modify: `cli.go` (table headers printed only when there is a row to print — carbon, contributors and milestones share the convention)
- Modify: `docs/ledgers/README.md` (new sections), `docs/superpowers/specs/2026-08-03-open-ledgers-design.md` if any drift is found (Plan 2's precedent for spec touch-ups)
- Modify: whatever doc enumerates the CLI verbs (`grep -rln "carlos ledger" docs/ --include="*.md"`) — add `carbon accrue`, `contributors accrue`, `check`

**Steps:**

- [ ] **Carried fix — a long PR title must not refuse a whole accrual.** `GH.MergedPRs` truncates a title over `MaxTitle` on a rune boundary at `MaxTitle-3` plus `"…"`, rather than producing a milestone that `Valid()` rejects and that refuses the entire run. The `ref` still links the full title on GitHub. Test: `TestGHMergedPRsTruncatesOverlongTitleOnRuneBoundary`, `TestGHMergedPRsTruncationStillValidates`.
- [ ] `go build ./... && go vet ./... && go test ./... -count=1` clean; `gofmt -l internal/ledger internal/status internal/console cli.go apimode.go main.go` silent.
- [ ] Runbook gains: how the carbon source label works and why it is a random salt (and that deleting `~/.carlos/ledger-source` changes the label forever, splitting the feed's history — so back it up or accept the seam); the accrual cadence and the prune horizon; the `-extrapolated` path; the contributors overlay's rules (hide anyone, biography only for AI rows); and the check table.
- [ ] Operator sequence (operator-run, needs real console credentials):

```bash
carlos ledger carbon accrue       -app platform -account ops            # review the row, confirm
carlos ledger contributors accrue -app platform -account ops            # review the list, confirm
carlos ledger publish -app platform -account ops carbon contributors    # additive; roadmap/milestones stay
carlos ledger check   -app platform -account ops                        # should be clean straight after
carlos ledger verify  -app platform -account bab \
  -url https://status.carlosframework.com carbon                        # anyone can run this
```

- [ ] Browser verification: the masthead now shows **Ledgers** (Carbon, Contributors) beside Operations and Plan; `/ledgers/bab/platform/carbon` renders typed with factors, totals and the honesty string; `/ledgers/bab/platform/contributors` renders people with no network request leaving the origin (check the network panel — zero third-party requests is the assertion).
- [ ] Re-run both accruals: carbon says `nothing to accrue`, contributors says `unchanged`.

**Done when:** both chains verify clean over public HTTPS, both pages render, `carlos ledger check` exits 0, and a second accrual of each is a no-op.

---

## Explicitly out of scope

Named here so nobody drifts into them:

- **The prompt registry, the §6 redaction engine, blob corpora, Haiku summarisation** — Plan 4. Carbon reads transcripts for *numbers*; nothing in this plan reads, redacts, or publishes transcript content, and the parser is structurally incapable of it.
- **Access ledger, SSM feasibility research, the box-side collector, `ledger-operators.json`, why-entries** — Plan 5.
- **`/end-session` skill and the SessionStart hooks** — Plan 6. This plan ships `carlos ledger check` and its exit code; nothing here installs a hook or writes a skill.
- **`check` lines for prompts and access** — Plans 4–5, by adding a `Line` producer to the report this plan defines.
- **Per-day carbon entries, model breakdowns, energy or water fields, a revised factor set** (§10.2 says revisiting the factors is content work, not design work).
- **Any edge, publisher, or discovery-index change.** Carbon and contributors are ordinary chains under an app that already publishes; the index lists them from the manifest with no code change.
- **Contributor identity beyond public GitHub facts** — no email, ever; no org affiliation; no commit-content analysis; no "lines changed" metric.
- **Remaining Plan 2 carries not named in Task 1 or 9:** `/ledgers.css` `nosniff` (wants all four `statusRoutes` tightened together), `Verify`'s O(MaxWalk) memory comment, root tests living in `apimode_test.go` rather than `cli_test.go`, the roadmap renderer's omitted empty state groups, `containsAll`'s hand-roll, the two dead `/entries` handlers in dry-run tests. Still carried; none is on this plan's path.

## Operator notes

- **Carbon accrual runs where the transcripts are.** It is a contributor-machine command, never a box command, and it reads only the machine it runs on. Two machines accruing to the same chain is normal and correct: each publishes its own source label and its own periods, and the page sums them.
- **Real numbers, so the first entry is not a surprise.** Measured on the author's machine, deduped by message id and including subagent transcripts: 2026-08-01 → 1.90 M output tokens / 1.05 kg central; 2026-08-02 → 3.22 M / 1.77 kg; 2026-08-03 → 5.24 M / 2.88 kg, across 18–24 sessions a day. A month of that is roughly 40–60 kg central — which is a number worth publishing precisely because the honest reaction to it is neither "negligible" nor "catastrophic".
- **The prune horizon is real and the check is the only thing standing between you and a hand-extrapolated week.** The oldest transcript on the author's machine at drafting time was ten days old.
- **Deleting the source salt splits your own history.** The label is stable only as long as `~/.carlos/ledger-source` survives. A new machine, or a wiped home directory, is a new source with its own periods — which is honest, and worth a line in the runbook rather than a surprise.
- **The tofu change extending the public-read prefix to `ledgers/` remains the operator's**, in the private infrastructure repo (spec §9.7). Nothing here waits on it: the edge reads with its own credentials, so pages, JSON and `verify -url` all work through the status host today.

## Rulings (spec ambiguities resolved by this plan)

Each is a decision the operator can overturn.

1. **One entry per accrual run, covering an inclusive day-aligned period** (§3.1's "one entry per period", read literally). Alternative — one entry per day, giving finer public data — rejected for v1 because it multiplies chain length by the accrual cadence for a granularity the page can't show more honestly anyway. Accruing daily produces daily entries.
2. **`period_start`/`period_end` are `YYYY-MM-DD` and inclusive.** Half-open dates on a public page invite the reader to get the arithmetic wrong; the code converts to half-open internally and says so at every boundary.
3. **The default `period_end` is yesterday (UTC).** A partly-finished day would give a different answer each time it was accrued.
4. **Carbon's dedup is per-source interval overlap, not a set of ids.** No synthetic `id` field is added — the schema is Eleven's verbatim, and unlike milestones (external facts with no ordering) a carbon row's hazard is *intersection*, not equality. Two rows for overlapping windows double-count even when neither is a duplicate of the other.
5. **The watermark is per source label, not per chain.** A global watermark would let the first machine to accrue lock out every other machine.
6. **Factors and `not_counted` are published inside every entry.** §3.1 names them as parts of the document; the chain is the document, and an honesty statement that lives only in a viewer shipped inside a binary is not published.
7. **Factors multiply output tokens only** (§3.1 + §10.2). Input and cache-read sums are published unmultiplied, and the `not_counted` string says so in words.
8. **`fresh_input_tokens = input_tokens + cache_creation_input_tokens`**, `cache_read_tokens = cache_read_input_tokens`. Cache creation is fresh input the model read; the name "fresh" is the field's own argument.
9. **Usage is deduped by `message.id` across the whole scan, and subagent transcripts count.** Measured: streaming repeats a message's line (2.5× over-count if summed naively), resume/fork copies history into a second file (~1% of ids), and subagent files are 92% of the files and most of a busy day's messages. Any of the three, unhandled, makes the published number wrong in a specific direction.
10. **A "session" is a distinct `sessionId` with at least one counted message in the period.** Session ids are never published — only their cardinality.
11. **The source label hashes a locally-generated random salt, never a hostname or machine id.** `status.Label` is reused for the word lists so the deployment has one auditable label space; the *input* differs because a 1600-wide label over a guessable input space is a confirmation oracle, while over 256 random bits it is nothing at all.
12. **Contributors is a full-replacement snapshot in the entry payload, not a blob** — measured at ~18 KiB realistic and ~45 KiB at the package's own cap, against a 64 KiB payload cap, with a test that fails if that ever stops being true.
13. **`repo` carries every repo aggregated, comma-joined in order**, because a field that says what the counts cover must not undercount them; a single-repo deployment gets exactly Eleven's shape.
14. **`metric` names its window** — `"commits"` for full history, `"commits since YYYY-MM-DD"` when `-since` narrows it. A label that says "commits" over a windowed count is a small lie that compounds.
15. **AI contributors are one row per trailer display name**, not one merged "Claude". Which model did the work is the fact worth publishing; this repo's history alone carries three.
16. **A hidden contributor is dropped from the list entirely**; `hidden` stays in the schema (optional, never emitted true here) so the shape is Eleven's and a consumer's feed parses. Publishing a row flagged hidden would be a directory of people who asked not to be in one.
17. **An overlay may hide anyone but may write a biography only for an `ai:` row.** §6.1's "self-written bio" is enforceable in code for humans by refusing to accept one from a file anyone can edit.
18. **Bot accounts and unattributable commits are counted toward nobody and appear nowhere**, and no repo total is published, so nothing is silently zeroed (§6.1).
19. **Avatars are published and never rendered.** The schema stays verbatim; the page renders initials. Loading a third-party image on a privacy ledger's own page would leak every reader's IP and user agent to draw a face.
20. **The carbon page's totals are running totals with an honest label.** A headline "total" would require walking an unbounded chain on page load; the label says exactly how many periods it covers, and says something different once the walk reaches genesis.
21. **`check`'s `unknown` never sets the exit code** (§5.3 requires non-zero *when anything is owed*; an unreachable console is not owed work). The only non-zero path is real owed work.
22. **Contributors never makes `check` exit non-zero** (§3.2, verbatim: a check line but no nag).
23. **`-dry-run` stays a boolean and fixture input comes from `-transcripts <dir>`**, keeping Plan 2's flag shape rather than §6.5's `-dry-run <dir>` spelling; `carlos status -dry-run <dir>` takes a directory because it *writes* a publish set there, which is a different operation.
24. **Four Plan-2 carries land in Task 1 and one in Task 9.** `ErrChain` and the `Walk` byte budget are on the read path both new feeds use — and a 200-entry page of *contributors* payloads is precisely the ~13 MiB worst case the budget exists for, which is why it lands with the feed that creates it rather than as housekeeping. PR-title truncation is milestones-owned and lands in the sweep because refusing an entire accrual over one long title is a live bug and this is the next plan to touch that file.

### Errata (post-review)

- **`GH.AICommitOnly` was deleted.** Task 2 (line ~410) declared it with no
  behavior anywhere behind it; review ruled an inert field out rather than
  ship it unspecified.
- **`MaxName` is 255, not 100.** 100 was this plan's original guess; review
  raised it to GitHub's own display-name limit — a published payload cap
  tighter than GitHub's own would deny the whole ledger over one contributor
  whose real, GitHub-accepted name happens to be long.
- **The payload byte-budget check moved into `BuildPayload`.** Rather than
  the CLI verb re-deriving it, `BuildPayload` itself marshals the assembled
  payload and refuses at or over `ledger.MaxPayload`, naming the measured
  size and row count in the error.
