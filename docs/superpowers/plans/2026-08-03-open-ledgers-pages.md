# Open Ledgers — Status-Site Pages, Roadmap + Milestones Chains, Discovery

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 2 of the open-ledgers rollout (`docs/superpowers/specs/2026-08-03-open-ledgers-design.md` §9.2) — the first real chains. `docs/ledgers/roadmap.json` (§3.5) and generated milestones (§3.6) publish to `status.carlosframework.com` through the primitive Plan 1 built; the status site gains the ledger pages (§4.3), the `/ledgers/` discovery index (§4.4), and the masthead nav groups Operations / Ledgers / Plan (§3). This is the end-to-end proof: a curated file and a generated feed go in through the console API, come out on a public page, and can be re-verified byte-for-byte by anyone with `carlos ledger verify -url`.

**Architecture:** Follows the fleet page exactly — *the viewer rides the binary, the data rides the bucket, the edge joins them.* Page assets (`ledgers.html`, `ledgers.css`) are embedded in the carlos binary and written to the `status/` prefix by the box holding the status lease, on the same 5-minute tick that publishes `fleet.json`, but through a **separate publisher function** so `PublishFleet` and its needle-discipline contract tests are untouched. The discovery index is *generated* on that publisher tick (bounded, delimiter-aware listing) and *served* through the edge's existing 60s cache — the edge never enumerates bucket prefixes per request. Chain browsing happens **client-side**: the page fetches `HEAD.json` (60s-cached, mutable class) and then walks `entries/*.json` (immutable, `max-age=31536000`, never cached in edge memory) 25 at a time. There is no renderer service and no new per-request bucket fan-out.

**Tech Stack:** Go stdlib + existing repo packages (`internal/ledger`, `internal/status`, `internal/edge`, `internal/console`, `internal/release`). Page assets: hand-written HTML/CSS with one inline script, no frameworks, no external requests. Milestone collection shells out to `gh` on the operator's machine (never on a box).

**This is Plan 2 of the spec's rollout.** Plan 1 (`docs/superpowers/plans/2026-08-03-open-ledgers-primitive.md`, merged in PR #37) shipped the primitive: `internal/ledger` (Append/Verify/PutBlob/manifests), the console CLI API, `carlos ledger append|head|list|publish|blob|verify`, and fail-closed edge serving of `/ledgers/<sqid>/<app>/...`.

---

## Global Constraints

Carried from Plan 1, plus this plan's own:

- **The fleet pipeline is not touched.** `status.Fleet`, `status.Box`, `BuildFleet`, `PublishFleet`, `pageAssets`, and `internal/status/contract_test.go` are read-only for this plan. Ledger publishing is a *separate* exported function called *beside* `PublishFleet`, never inside it. Any diff that changes what `fleet.json` contains is out of scope and wrong.
- **Fail-closed, indistinguishably.** Every ledger path — object *or* page — 404s unless the app's manifest reads, parses, says `public: true`, and (below app level) names that ledger in `ledgers`. "No such app", "not public", "that chain isn't published" and "unreadable manifest" are the same bare 404. A page route must never be a probe oracle that the JSON routes aren't.
- **Bounded work, bounded memory.** No per-request bucket enumeration anywhere. `ListDirs` (delimiter-aware) only, only on the publisher tick, only under explicit caps, and truncation is announced in the published JSON and the log — never silent. The edge's positive cache stays keyed to objects that exist; the negative cache keeps its `statusMissCacheMax` bound; entries and blobs stay out of edge memory.
- **Console-API-only writes.** Accrual tools run on contributor/operator machines with **no bucket credentials**: they read chains through the console read door and write through append/blobs. `ledgerAPISession` refusing direct-bucket mode stays as-is.
- **Wire shapes are additive forever.** Every published JSON carries `"schema": 1`; anything written before a change must still parse. Published payload shapes get a **contract test that is the allowlist** — adding a field means updating the test first (§6.5, applied to ledger payloads).
- **Repo-local input files are strict.** `docs/ledgers/*.json` parse with `DisallowUnknownFields`: a typo in a curated file must fail loudly at publish time, not publish silently-wrong. (Strictness on *input*, additivity on *output*.)
- **Page rules, non-negotiable** (the payloads are arbitrary tenant content): text nodes only, never `innerHTML`; every chain key the page follows is prefix-pinned to `ledgers/<sqid>/<app>/<ledger>/entries/` before it is fetched, exactly as `ledger.Verify` pins its walk; every `ref`/URL rendered as a link is `https:`/`http:` or it renders as inert text; same-origin only — no `http(s)://` literal, no `<script src>`, no protocol-relative reference in any asset.
- **Privacy boundary (§6.1) applies to the new feeds.** Milestones publish public GitHub facts only: repo, title, merge/tag date, public URL. Never an email, never a local filesystem path, never a private repo.
- Payload cap 64 KiB, blob cap 4 MiB, ledger names `^[a-z0-9][a-z0-9-]{0,63}$`, ≤64 published ledgers, `Title` ≤120 B — all already enforced at the write door; nothing here relaxes them.
- Build gates before any commit: `go build ./... && go vet ./... && go test ./... -count=1` clean; `gofmt -l` clean for touched files. Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`.
- Commit messages area-prefixed (`ledger:`, `console:`, `edge:`, `status:`, `cli:`, `docs:`), ending with `Co-Authored-By: Claude Fable 5 <noreply@anthropic.com>`.

---

## Design decisions (settled here, with rationale)

1. **Pages are generated-and-pushed, not edge-rendered.** The fleet page embeds assets in the binary and the lease holder writes them to `status/` each pass (`internal/status/page.go`, `PublishFleet`); the edge serves them from a fixed allowlist with a 60s cache. Ledger pages do exactly that. The spec's §2.7 ("no renderer service — static HTML + JS that walk the chain client-side") and §2.6 ("the static ledger pages ship inside the status site's existing page set") both point the same way, and it keeps the incident-fallback property: page bytes live in the bucket, not only in a running process.
2. **One HTML shell, routed client-side.** `status/ledgers.html` is served for *every* human-facing ledger path (`/ledgers`, `/ledgers/<sqid>/<app>`, `/ledgers/<sqid>/<app>/<ledger>`). One bucket key, one cache entry, no per-app asset fan-out. The shell reads `location.pathname` to decide what to fetch. Chain data arrives as immutable, individually-cacheable entry objects — the unbounded set stays in browsers and CDNs, which is precisely the split `serveLedger` already documents.
3. **Discovery is published, not enumerated.** `GET /ledgers/index.json` serves a *pre-built* `status/ledgers-index.json`, generated on the 5-minute publisher tick from `ListDirs("ledgers/")` → `ListDirs("ledgers/<sqid>/")` → one manifest `Get` per app, under hard caps. The edge does zero listing; it serves one cached object. (§4.4's "cached on the 60s tick" is the *serving* cache; generation rides the publisher that already holds the lease.)
4. **Nav renders only what exists.** The nav is built client-side from the discovery index: a group with no present ledgers is omitted entirely, so Carbon/Contributors/Prompts/Access simply don't appear until Plans 3–5 create them. Which app is "this deployment's own" is an explicit operator choice (`CARLOS_STATUS_LEDGER_APP=<sqid>/<app>`), stamped into the index as `self`; unset degrades to a single "Ledgers" link to the discovery page. No hardcoded `bab/platform` in an asset that self-hosters also ship.
5. **Typed renderers key off the ledger name, and validate before rendering.** `roadmap` and `milestones` get typed pages; everything else gets the generic chain browser. A consumer app that names a ledger `roadmap` but publishes a different payload shape falls back to the generic browser rather than being mis-rendered.
6. **Accrual needs a chain read door.** Idempotent milestone accrual must know what's already appended, from a machine with no bucket credentials and possibly before anything is public. Plan 2 adds one additive, member-gated read route (`GET .../ledgers/{ledger}/entries`) plus `carlos ledger log`, backed by a `ledger.Walk` extracted from `Verify` so the prefix-pin and re-hash live in exactly one place.

---

### Task 1: `ledger.Walk`, the chain read door, and `carlos ledger log`

**Goal:** One bounded, verifying, resumable chain walk — shared by `Verify`, by the console's new read route, and by every accrual tool that must dedup against what it already appended.

**Files:**
- Create: `internal/ledger/walk.go`, `internal/ledger/walk_test.go`
- Modify: `internal/ledger/verify.go` (reimplement `Verify` on `Walk`; behaviour and error meanings unchanged)
- Modify: `internal/console/apiledger.go` (add `handleAPILedgerEntries`), `internal/console/authcli.go` (register the route beside `head`)
- Modify: `apimode.go` (add `ledgerEntries`), `cli.go` (add `log` to `RunLedger` + `ledgerUsage`)
- Test: `internal/console/apiledger_test.go`, `apimode_test.go`, `cli_test.go`

**Interfaces:**

```go
package ledger

// MaxWalk bounds one Walk call — and therefore one read-door response.
const MaxWalk = 200

// Cursor names a position in a chain: a key plus the sha the CHAIN claims
// for it. Both halves are required; a key without its expected sha cannot
// be integrity-checked, and this package never returns unchecked bytes.
type Cursor struct {
    Key    string `json:"key"`
    SHA256 string `json:"sha256"`
}

type Step struct {
    Key    string `json:"key"`
    SHA256 string `json:"sha256"`
    Entry  Entry  `json:"entry"`
}

// Walk returns up to limit entries walking BACK from `from` (or from HEAD
// when from is the zero Cursor), plus the cursor to continue from (zero at
// genesis). Every key is pinned to Prefix(sqid,app,name)+"entries/", every
// entry's bytes are re-hashed against the sha the chain claims, and every
// entry must name this ledger — the same three checks Verify makes, because
// they now ARE Verify's checks.
func Walk(ctx context.Context, get Getter, sqid, app, name string, from Cursor, limit int) ([]Step, Cursor, error)
```

`Verify` becomes: read HEAD, `Walk` in pages of `MaxWalk` until the returned cursor is zero, assert `walked == head.Count`. Its error strings keep their current meanings.

Console route (registered beside `head`, no collision: `entries` sits after the `{ledger}` wildcard):

```
GET /api/cli/apps/{account}/{app}/ledgers/{ledger}/entries?from=<key>&from_sha256=<hex>&limit=<n>
200 {"entries":[{"key","sha256","entry":{...}}], "next":{"key","sha256"}|null, "count":N}
```

- `limit` default 50, max `ledger.MaxWalk`; out of range → 400.
- `from` without `from_sha256` (or vice versa) → 400. No HEAD → 404. Store failures → `ledgerStoreError` with the 15s `ledgerStoreTimeout`.
- Read door: `apiAccountApp` gate only, no write budget (matches `head`/`list`).

CLI: `carlos ledger log -app <a> [-account <acct>] [-n 20] [-json] <ledger>` — newest first, `ts  writer  key  payload(one line)`; `-json` emits the raw page objects for scripts.

**Test cases (by name):**
- `internal/ledger`: `TestWalkFromHeadPagesBackwards`, `TestWalkResumesFromCursor`, `TestWalkStopsAtGenesis`, `TestWalkRejectsForeignPrefix`, `TestWalkRejectsForeignLedgerName`, `TestWalkDetectsTamperedBytes`, `TestWalkRejectsCursorSHAMismatch`, `TestWalkRejectsBadLimit`
- `internal/console`: `TestAPILedgerEntriesWalksBackFromHead`, `TestAPILedgerEntriesPagesWithCursor`, `TestAPILedgerEntriesRejectsBadLimit`, `TestAPILedgerEntriesRequiresCursorSHA`, `TestAPILedgerEntries404sUnknownChain`, `TestAPILedgerEntriesIdentical404ForForeignApp`, `TestAPILedgerEntriesIgnoresPublicFlag` (accrual reads private chains)
- root: `TestLedgerEntriesDecodesPage`, `TestLedgerEntriesSurfacesAPIError`, `TestRunLedgerLogRequiresApp`

**Done when:** all existing `internal/ledger` verify tests pass unmodified against the refactored `Verify`; `go test ./internal/ledger/ ./internal/console/ -count=1` green; `go run . ledger -h` lists `log`.

---

### Task 2: Roadmap — the curated file, its schema, and `carlos ledger roadmap publish`

**Goal:** `docs/ledgers/roadmap.json` in-repo, edited by ordinary PRs; publishing uploads the file bytes as a blob and appends one entry carrying that blob's hash, so the chain is a history of roadmap *changes* (§3.5).

**Files:**
- Create: `docs/ledgers/roadmap.json` (seed)
- Create: `internal/ledger/roadmap/roadmap.go`, `roadmap_test.go`, `contract_test.go`
- Modify: `cli.go` (`RunLedger` gains `roadmap`; `ledgerUsage` gains the sub-verb)
- Test: `cli_test.go`

**Schemas:**

```jsonc
// docs/ledgers/roadmap.json
{
  "schema": 1,
  "updated": "2026-08-03",
  "note": "Roadmap items are intentions, not commitments — states change, and every change is recorded in this chain.",
  "items": [
    { "title": "Fleet status page",
      "state": "shipped",                       // planned | building | shipped | deferred
      "note": "Aggregates only; band words, never needles.",
      "refs": ["docs/superpowers/specs/2026-08-01-fleet-status-page-design.md"] }
  ]
}
```

```go
package roadmap

const Schema = 1
const (MaxItems = 200; MaxTitle = 200; MaxNote = 500; MaxRefs = 8; MaxRef = 300)

var States = []string{"planned", "building", "shipped", "deferred"}

type Item struct {
    Title string   `json:"title"`
    State string   `json:"state"`
    Note  string   `json:"note,omitempty"`
    Refs  []string `json:"refs,omitempty"`
}

type File struct {
    Schema  int    `json:"schema"`
    Updated string `json:"updated"` // YYYY-MM-DD
    Note    string `json:"note,omitempty"`
    Items   []Item `json:"items"`
}

// Payload is the CHAIN ENTRY payload for one publish. It carries the file's
// hash, never the file's bytes: the corpus is the blob, the chain commits to
// it, and the page fetches it by sha. blob KEY is deliberately absent — the
// renderer builds the key from its own URL plus this sha, so a payload can
// never steer a reader at another object.
type Payload struct {
    Kind       string         `json:"kind"`        // always "roadmap"
    Source     string         `json:"source"`      // repo-relative path, e.g. "docs/ledgers/roadmap.json"
    BlobSHA256 string         `json:"blob_sha256"`
    Bytes      int            `json:"bytes"`
    Items      int            `json:"items"`
    Counts     map[string]int `json:"counts"`      // all four states, always present, zeros included
    Updated    string         `json:"updated"`
    Note       string         `json:"note,omitempty"`
}

func Parse(raw []byte) (File, error)                          // DisallowUnknownFields; validates schema, states, caps
func BuildPayload(raw []byte, source string) (Payload, error) // sha256 of raw VERBATIM; rejects absolute/escaping source paths
```

CLI:

```
carlos ledger roadmap publish -app <a> [-account ops] [-file docs/ledgers/roadmap.json]
                              [-note <s>] [-dry-run] [-force]
```

Flow: parse+validate → `BuildPayload` → (unless `-dry-run`) read the chain head via Task 1's `entries?limit=1`; if the head payload's `blob_sha256` equals this file's sha and `-force` is unset → print `roadmap unchanged (sha256 <12>) — nothing appended` and exit 0 → else upload the blob (create-only; re-upload of identical bytes is a no-op) **then** append the entry (never the other way round: the chain must only ever commit to a blob that is already stored). `-dry-run` is fully offline: print the payload JSON and the sha, touch nothing.

The published `blob_sha256` equals `sha256sum docs/ledgers/roadmap.json` — anyone can check the published corpus against the repo with one shell command.

**Seed content:** drafted from `docs/superpowers/plans/2026-08-01-roadmap.md` and the `docs/superpowers/specs/` inventory, one item per shipped-or-planned capability, each with `refs` naming its spec/plan file: platform core; flagship deployment + Kass migration; Tito self-hosted; fleet status page; host process monitoring; app config + secrets; custom domains; environments; multi-account; pipelines/canaries; edge cache-before-wake; exec config delivery; CLI console API; scoped signing keys; rastrillo UI component library; rastrillo blog example; platform dev environment; external socket advisory; unit tenant purge channel; open ledgers (this work). Deferred items lifted verbatim from the roadmap plan's "Deliberately deferred" list (mergeable stores, attached databases, `svc/mail` fronting, replicated/multi-edge, root-domain identity, Money and Music ledgers, per-app minted-domain ledger serving). **States are editorial: the implementer drafts them, the operator confirms them before the first publish.**

**Test cases (by name):** `TestSeedFileParses` (parses the real `docs/ledgers/roadmap.json`), `TestParseRejectsUnknownField`, `TestParseRejectsWrongSchema`, `TestParseRejectsUnknownState`, `TestParseRejectsEmptyTitle`, `TestParseRejectsOversizeItemCount`, `TestParseRejectsOversizeRef`, `TestBuildPayloadHashesFileBytesVerbatim`, `TestBuildPayloadCountsEveryState`, `TestBuildPayloadRejectsAbsoluteSource`, `TestBuildPayloadRejectsEscapingSource`, `TestRoadmapPayloadKeysAllowlisted` (contract), `TestRoadmapPayloadHasNoBlobKey` (contract), `TestRunLedgerRoadmapDryRunWritesNothing`

**Done when:** `go test ./internal/ledger/... -count=1` green; `go run . ledger roadmap publish -dry-run -app platform -file docs/ledgers/roadmap.json` prints a payload whose `blob_sha256` matches `sha256sum` of the file.

---

### Task 3: Milestones — collectors, curated overlay, and idempotent accrual

**Goal:** `carlos ledger milestones accrue` collects git tags and merged PRs across the four repos plus a curated overlay, and appends **only what the chain doesn't already have** (§3.6).

**Files:**
- Create: `internal/ledger/milestones/{milestones.go, overlay.go, source_gh.go, accrue.go}` + `{milestones_test.go, overlay_test.go, source_gh_test.go, contract_test.go}` + `testdata/{tags.json, pulls.json, commit.json}`
- Create: `docs/ledgers/milestones.json` (curated overlay seed)
- Modify: `cli.go` (`RunLedger` gains `milestones`; usage text), `apimode.go` (chain-scan helper on `apiSession`)

**Schemas:**

```go
package milestones

const Schema = 1
const (MaxTitle = 200; MaxRef = 300; DefaultMax = 200; MaxChainWalk = 10000)

// Milestone is the entry PAYLOAD, one entry per milestone. The spec's shape
// {date, repo, title, ref} plus two fields it needs to be operable:
//   id   — the dedup key, stable across runs and machines; without it,
//          "append only what's new" is guesswork.
//   kind — what sort of milestone this is, so the page can group and label
//          without re-parsing refs.
type Milestone struct {
    ID    string `json:"id"`    // "tag:<owner>/<repo>:<name>" | "pr:<owner>/<repo>:<number>" | "curated:<slug>"
    Date  string `json:"date"`  // YYYY-MM-DD, UTC
    Repo  string `json:"repo"`  // "carlosframework/platform"; "" for curated non-repo milestones
    Title string `json:"title"`
    Ref   string `json:"ref"`   // https URL, or a repo-relative doc path for curated entries
    Kind  string `json:"kind"`  // "tag" | "pr" | "curated"
}

func (m Milestone) Valid() error  // date shape, kind ∈ set, caps, ref is https:// or a clean relative path,
                                  // and NEVER an email or an absolute filesystem path

type Source interface {
    Tags(ctx context.Context, repo string) ([]Milestone, error)
    MergedPRs(ctx context.Context, repo string, since time.Time) ([]Milestone, error)
}

// GH shells out to `gh` on the OPERATOR's machine. Run is injectable so
// every collector test is a fixture, not a network call.
type GH struct {
    Run        func(ctx context.Context, args ...string) ([]byte, error)
    MaxPerRepo int // default DefaultMax
}
func NewGH() *GH

func Collect(ctx context.Context, src Source, repos []string, overlay []Milestone, since time.Time) ([]Milestone, error)
func Pending(all []Milestone, seen map[string]bool) []Milestone   // sorted (date, id) ascending
```

```jsonc
// docs/ledgers/milestones.json — the non-tag, non-PR milestones
{ "schema": 1,
  "milestones": [
    { "slug": "first-real-deploy", "date": "2026-08-02",
      "title": "First real deploy on flagship infrastructure",
      "ref": "docs/superpowers/plans/2026-08-01-plan-b-flagship-kass.md" }
  ] }
```

`gh` calls (bounded, and dates fetched only for tags that survive dedup, so a re-run costs two calls per repo):
- tags: `gh api repos/<r>/tags --paginate --jq '.[]|[.name,.commit.sha]|@tsv'`, capped at `MaxPerRepo`
- tag dates: `gh api repos/<r>/commits/<sha> --jq .commit.committer.date` — **only for new ids**
- merged PRs: `gh api "repos/<r>/pulls?state=closed&per_page=100&sort=updated&direction=desc" --paginate --jq '.[]|select(.merged_at!=null)|[.merged_at,.number,.title,.html_url]|@tsv'`, filtered by `since`, capped at `MaxPerRepo`

**Idempotency, exactly:**
1. Walk the whole chain newest→oldest through Task 1's read door in pages of `ledger.MaxWalk`, collecting `payload.id` into a set. Payloads decode non-strictly (additive fields tolerated) but an entry with an empty `id` is a **hard error naming the key** — a chain we cannot fully account for must never be partially deduped.
2. More than `MaxChainWalk` entries → hard error telling the operator the chain outgrew safe deduplication. Never a partial scan.
3. Collect candidates; assign ids; drop ids in the seen set; drop duplicates within the run (first wins).
4. Sort ascending by `(date, id)`, so chain order matches history order and a re-run is a pure suffix append.
5. More than `-max` pending → refuse, print the count, tell the operator to raise `-max` or narrow `-since`.
6. Print the table; append one entry per milestone in order unless `-dry-run`; without `-yes`, confirm interactively.
7. A failure mid-run reports exactly how many landed. Re-running is always safe, because step 1 re-reads the chain.

CLI:

```
carlos ledger milestones accrue -app <a> [-account ops]
  [-repos carlosframework/platform,carlosframework/rastrillo,carlosframework/website,carlosframework/skills]
  [-overlay docs/ledgers/milestones.json] [-since YYYY-MM-DD] [-max 200]
  [-tags-only] [-dry-run] [-yes]
```

`-since` defaults to 730 days ago (covers the project's life; dedup, not the window, is what prevents duplicates). `-dry-run` reads (HEAD + entries) and writes nothing.

**Test cases (by name):** `TestParseOverlayAssignsCuratedIDs`, `TestParseOverlayRejectsDuplicateSlug`, `TestParseOverlayRejectsUnknownField`, `TestMilestoneValidRejectsBadDate`, `TestMilestoneValidRejectsBadKind`, `TestMilestoneValidRejectsNonHTTPSRef`, `TestMilestoneValidRejectsAbsolutePathRef`, `TestGHTagsParsesFixture`, `TestGHTagDatesFetchedOnlyForNewIDs`, `TestGHMergedPRsSkipsUnmerged`, `TestGHMergedPRsRespectsSince`, `TestGHCapsPerRepo`, `TestGHSurfacesCommandError`, `TestCollectSortsByDateThenID`, `TestCollectDedupsWithinRun`, `TestPendingSkipsSeenIDs`, `TestSeenIDsWalksWholeChain`, `TestSeenIDsRefusesEntryWithoutID`, `TestSeenIDsRefusesOverlongChain`, `TestMilestonePayloadKeysAllowlisted` (contract: exactly `id,date,repo,title,ref,kind`), `TestMilestonePayloadCarriesNoEmail` (fixture PR author email must not survive into any payload)

**Done when:** `go test ./internal/ledger/... -count=1` green; with a fake `Run`, a second `accrue` over the same fixtures yields zero pending milestones.

---

### Task 4: Discovery index + the ledger page publisher

**Goal:** One bounded, deterministic `status/ledgers-index.json` built on the publisher tick, and the ledger page assets published beside it — without `PublishFleet` changing at all.

**Files:**
- Create: `internal/status/ledgers.go`, `internal/status/ledgers_test.go`
- Create: `internal/status/assets/ledgers.html`, `internal/status/assets/ledgers.css` (skeletons here; Tasks 6–7 fill them)
- Modify: `internal/host/agent.go` (`statusTick` calls the new publisher when `publish` is true; `statusLoop` reads `CARLOS_STATUS_LEDGER_APP`; the file's config-surface doc comment gains the var)
- Modify: `internal/status/dryrun.go` (one added call, so "what would I publish?" shows the ledger objects too)
- Test: `internal/host/host_test.go` (or the agent's existing test file)

**Interfaces:**

```go
package status

type LedgerApp struct {
    Account string   `json:"account"` // sqid
    App     string   `json:"app"`
    Title   string   `json:"title,omitempty"` // ≤120B, capped at the write door
    Ledgers []string `json:"ledgers"`         // the manifest's allowlist, verbatim
    Path    string   `json:"path"`            // "/ledgers/<sqid>/<app>/"
}

type LedgerIndex struct {
    Schema      int         `json:"schema"`
    GeneratedAt time.Time   `json:"generated_at"`
    Self        string      `json:"self,omitempty"`  // "<sqid>/<app>" — this deployment's own ledgers
    Apps        []LedgerApp `json:"apps"`
    Truncated   bool        `json:"truncated"`       // caps hit; never silent
}

// Caps. The listing is delimiter-aware and only ever runs on the lease
// holder's 5-minute tick, but a bucket's account/app space is tenant-shaped,
// so it gets explicit ceilings rather than "surely not that many".
const (maxIndexAccounts = 512; maxIndexAppsPerAccount = 256; maxIndexApps = 1024)

func BuildLedgerIndex(ctx context.Context, s release.Store, now time.Time, self string) (*LedgerIndex, error)

// PublishLedgers writes the ledger viewer and the index: assets first, index
// last (the same styles-before-data order PublishFleet uses). Deliberately a
// SEPARATE function from PublishFleet — the fleet feed's contract tests and
// needle discipline own that one, and this must never be able to change what
// fleet.json contains.
func PublishLedgers(ctx context.Context, s release.Store, ix *LedgerIndex) error
```

Published keys: `status/ledgers.css`, `status/ledgers.html`, `status/ledgers-index.json`, all through the existing `putOverwrite`.

Build rules: `ListDirs("ledgers/")` → account prefixes; per account `ListDirs("ledgers/<sqid>/")` → app prefixes; per app `ledger.ReadManifest`. Missing manifest → skip silently; unreadable/corrupt → `log.Printf` and skip (the `loadBoxes` precedent: one app's bad write never takes the index down). Only `public: true` apps are listed; `Ledgers` is the manifest's array verbatim (an empty array publishes only `ledgers.json`, and the app's page says so). Sorted by `(account, app)`. Caps hit → `Truncated: true` plus one log line naming the cap.

Host wiring: `CARLOS_STATUS_LEDGER_APP="<account-sqid>/<app>"` (flagship: `bab/platform`). Malformed → one log line and treated as unset. Unset is a valid deployment shape: the nav then offers a single "Ledgers" link instead of named ledgers.

**Test cases (by name):** `TestBuildLedgerIndexListsOnlyPublicApps`, `TestBuildLedgerIndexUsesManifestAllowlist`, `TestBuildLedgerIndexSkipsUnreadableManifest`, `TestBuildLedgerIndexIsDeterministic`, `TestBuildLedgerIndexTruncatesLoudly`, `TestBuildLedgerIndexNeverFlatListsLedgersPrefix` (counting store: `ListDirs` used, `List("ledgers/")` never called), `TestBuildLedgerIndexCarriesSelf`, `TestPublishLedgersWritesPagesAndIndex`, `TestPublishLedgersRepublishesOverExistingKeys`, `TestPublishLedgersLeavesFleetKeysUntouched` (etags of `status/fleet.json`, `status/index.html`, `status/status.css` unchanged), `TestStatusTickPublishesLedgersOnlyWhenPublishing`, `TestDryRunPublishesLedgerPagesAndStaysClean`

**Done when:** `go test ./internal/status/ ./internal/host/ -count=1` green, including every pre-existing fleet contract test unmodified; `go run . status -dry-run <tmpdir>` lists the three new keys and still ends `dry-run: no leaks`.

---

### Task 5: Edge — page shapes, the discovery index, and the ledger stylesheet

**Goal:** The status host serves the human-facing ledger paths and `/ledgers/index.json`, under the same fail-closed gate and the same cache discipline as the JSON objects.

**Files:**
- Modify: `internal/edge/status.go`
- Test: `internal/edge/status_test.go`

**Changes:**

- `ServeHTTP`: `if p == ledgerRoot || strings.HasPrefix(p, ledgerPrefix)` (`ledgerRoot = "/ledgers"` — `path.Clean` strips the trailing slash, so the bare discovery path never reaches the prefix test on its own).
- `statusRoutes` gains `"/ledgers.css": {"status/ledgers.css", "text/css; charset=utf-8"}`. Note it is a *different path* from the `/ledgers/` prefix; no ambiguity.
- `serveLedger` dispatch, in this order:

| shape | serves | gate |
|---|---|---|
| `/ledgers` | `status/ledgers.html` | none — it lists only what the publisher already published |
| `/ledgers/index.json` | `status/ledgers-index.json` | none, same reason |
| `/ledgers/<sqid>` | 404 | — (never confirm an account exists) |
| `/ledgers/<sqid>/<app>/…` matching `ledgerShape` | as today | manifest public + per-ledger allowlist (unchanged) |
| `/ledgers/<sqid>/<app>` | `status/ledgers.html` | manifest public |
| `/ledgers/<sqid>/<app>/<ledger>` (`ValidName`) | `status/ledgers.html` | manifest public **and** allowlist contains `<ledger>` |
| anything else | 404 | — |

- Page responses: `Content-Type: text/html; charset=utf-8`, `X-Content-Type-Options: nosniff`, **no** `Cache-Control` (mutable class — the 60s server-side TTL owns freshness, exactly like `HEAD.json`).
- Object shapes are checked **before** page shapes, so `ledgers.json` stays the JSON object (and `ValidName` rejects dotted names anyway — there is no ledger named `ledgers.json`).
- `index.json` becomes a reserved segment in the account position; sqid alphabets are alphanumeric, so this can never shadow a real account. Documented in the code comment.
- Page gating goes through the existing `missFresh`/`markMiss` path, so probing page URLs costs at most one bucket GET per app per TTL — the page routes must not be a cheaper oracle than the JSON ones.

**Test cases (by name):** `TestLedgerDiscoveryPageServed` (`/ledgers` and `/ledgers/`), `TestLedgerDiscoveryIndexServed`, `TestLedgerAppPageGatedOnManifest`, `TestLedgerChainPageGatedOnAllowlist`, `TestLedgerChainPageRejectsInvalidName`, `TestLedgerAccountLevelPathIs404`, `TestLedgerObjectsStillServedUnchanged`, `TestLedgerPagesCarryNoImmutableCacheControl`, `TestLedgerPageProbeUsesNegativeCache`, `TestLedgerPageAssetReadOncePerTTLAcrossApps`, `TestLedgerCSSRouteServed`, `TestLedgerPageTraversalStillRefused`

**Done when:** `go test ./internal/edge/ -count=1` green, including every pre-existing fleet-route and fail-closed test.

---

### Task 6: The page shell — nav, discovery, app index, generic chain browser

**Goal:** One self-contained `ledgers.html` that renders every ledger path client-side, and the masthead nav groups on both it and the fleet page.

**Files:**
- Modify: `internal/status/assets/ledgers.html`, `internal/status/assets/ledgers.css` (fill the Task-4 skeletons)
- Modify: `internal/status/assets/index.html` (nav element, `<link rel="stylesheet" href="ledgers.css">`, the shared inline nav block)
- Test: `internal/status/ledgers_test.go`

**Page contract:**

- Routing from `location.pathname`: `/ledgers` → index; `/ledgers/<sqid>/<app>` → app; `/ledgers/<sqid>/<app>/<ledger>` → chain.
- Index view: `GET /ledgers/index.json` → table of public apps (title, account/app, ledger chips linking to each chain), plus a "truncated" note when the index says so.
- App view: `GET /ledgers/<sqid>/<app>/ledgers.json` → title + one row per published ledger, each row fetching that ledger's `HEAD.json` for `count` and `updated_at`. Bounded by the manifest's 64-ledger cap and each object's 60s edge cache.
- Chain view (generic): `HEAD.json` → follow `head_key`, then each entry's `prev_key`, **25 at a time**, "Load more" for the rest. Each entry renders as a card: `ts`, `writer`, key + sha (first 12), and the payload as pre-formatted text.
- Guards, all enforced in code and asserted by the asset contract tests:
  - exactly **one** `fetch(` in the file, inside `fetchJSON(path)`; every caller goes through it
  - `fetchJSON` accepts only same-origin absolute paths under `/ledgers/` or `/ledgers/index.json`
  - `keyOK(key)` pins any chain-supplied key to `ledgers/<sqid>/<app>/<ledger>/entries/` (or `/blobs/` for the roadmap corpus) before it becomes a URL; a key that fails renders a loud "chain leaves this ledger" error and stops the walk — the page must not become a same-origin fetch gadget for a tenant's payload
  - `safeHref(u)` returns a link only for `https:`/`http:`; everything else renders as inert text
  - text nodes only; no `innerHTML`, `outerHTML`, `document.write`, `eval`, `new Function`
  - unknown values render as the fleet page's titled em-dash, never a blank or a JS `undefined`
- Footer: the ledger commitments sentence, plus the exact verify command built from `location` at view time (`carlos ledger verify -app <app> -account <sqid> -url <origin> <ledger>`) — no `http(s)://` literal in the asset.
- Nav (shared block, byte-identical in both files, between `// ---- nav block (keep byte-identical with assets/ledgers.html) ----` sentinels): fetch `/ledgers/index.json`; **Operations** → Fleet (`/`); **Plan** → `roadmap`, `milestones`; **Ledgers** → `carbon`, `contributors`, `prompts`, `access`, then any other published ledger name alphabetically. A group with no present ledgers is omitted entirely — no empty headings, no dead links. Links point at `self`'s app when the index names one; otherwise the nav shows a single "Ledgers" link to `/ledgers/`. Index fetch failure → nav renders Operations only (the fleet page never depends on the ledger index to work).

`ledgers.html` uses root-absolute asset paths (`/status.css`, `/ledgers.css`) because it is served at many depths; `index.html` keeps its relative paths so the raw-bucket fallback keeps working.

**Test cases (by name):** `TestLedgerPageIsSameOrigin` (bans `http://`, `https://`, `<script src`, `src="//`, `href="//`, `url(//`), `TestLedgerPageNeverUsesInnerHTML`, `TestLedgerPageHasExactlyOneFetchCallSite`, `TestLedgerPagePinsChainKeys` (`keyOK` defined and used on every walk path), `TestLedgerPageSanitizesLinks` (`safeHref` defined; no raw `.href =` assignment outside it), `TestNavBlockIdenticalInBothPages`, `TestIndexPageStillSameOrigin` (the existing fleet assertion, unchanged), `TestPublishedAssetsMatchEmbeddedBytes`

**Done when:** `go test ./internal/status/ -count=1` green including `TestPublishWritesPageAssets`; a `DirStore` dry-run's `status/ledgers.html` opened against a locally-served store renders the index, an app, and a chain.

---

### Task 7: Typed renderers for roadmap and milestones

**Goal:** The two CARLOS schemas get purpose-built pages; everything else keeps the generic browser; a mismatched payload falls back rather than mis-renders (§4.3).

**Files:**
- Modify: `internal/status/assets/ledgers.html` (renderers + dispatch table), `internal/status/assets/ledgers.css`
- Test: `internal/status/ledgers_test.go`

**Dispatch:** `var RENDERERS = { roadmap: renderRoadmap, milestones: renderMilestones };` keyed on the **ledger name**. Each renderer validates the payload's shape first and returns `false` on mismatch, which routes the view to `renderGeneric` — a consumer app's differently-shaped `roadmap` is never rendered as CARLOS's.

**Roadmap view:** head entry → `payload.blob_sha256` → build the blob URL **locally** from the page's own `<sqid>/<app>/<ledger>` plus that sha (never from a payload-supplied key) → fetch and parse the corpus → header line "updated `<date>` · `<n>` items · file sha256 `<12>`" with a link to the raw corpus and the verify command; the standing banner **"Roadmap items are intentions, not commitments — every change to this file is recorded in the chain below."**; items grouped `building`, `planned`, `shipped`, `deferred`, each with note and refs (https → link, repo-relative path → inert `<code>`); below, the change history: one row per chain entry (`ts`, sha12, item count, state counts), paged 25 at a time.

**Milestones view:** walk the chain newest-first, 25 at a time; group by `YYYY-MM`; each row is `date`, a kind chip (`tag` / `pr` / `curated`), the repo, and the title (linked via `safeHref(ref)`); "Load more" continues the walk; header shows `HEAD.count` and `updated_at`.

**Test cases (by name):** `TestLedgerPageRegistersTypedRenderers`, `TestTypedRenderersFallBackToGeneric` (each renderer's guard routes to `renderGeneric`), `TestRoadmapRendererBuildsBlobKeyLocally` (the asset contains no `blob_key`), `TestRoadmapPageCarriesIntentionsBanner`, `TestMilestonesRendererGroupsByMonth`, plus Task 6's same-origin/no-innerHTML/single-fetch assertions re-run over the grown file.

**Done when:** `go test ./internal/status/ -count=1` green; visual check against a locally-served store seeded with a real roadmap publish and ≥3 milestone entries.

---

### Task 8: Full sweep, operator runbook, first real publish

**Goal:** Everything green, the operator sequence written down, and the two chains live.

**Files:**
- Create: `docs/ledgers/README.md` (operator runbook)
- Modify: whatever doc enumerates the CLI verbs (`grep -rln "carlos promote" docs/ --include="*.md"`) — add `roadmap publish`, `milestones accrue`, `log`
- No code files.

**Steps:**

- [ ] `go build ./... && go vet ./... && go test ./... -count=1` all clean; `gofmt -l internal/ledger internal/status internal/edge internal/console cli.go apimode.go` silent.
- [ ] Runbook documents the operator sequence (run by the operator, not the implementer — it needs real console credentials):

```bash
carlos ledger roadmap publish   -app platform -account ops        # blob + chain entry
carlos ledger milestones accrue -app platform -account ops        # review, confirm
carlos ledger publish -app platform -account ops -title "CARLOS" roadmap milestones
carlos ledger log     -app platform -account ops -n 5 milestones  # sanity
carlos ledger verify  -app platform -account bab \
  -url https://status.carlosframework.com roadmap                 # anyone can run this
```

- [ ] Verify in a browser: `https://status.carlosframework.com/` shows the nav with Operations + Plan (no Ledgers group yet — Carbon and friends don't exist); `/ledgers/` lists the one public app; `/ledgers/bab/platform/roadmap` and `/ledgers/bab/platform/milestones` render typed; an unpublished chain 404s.
- [ ] Re-run `carlos ledger milestones accrue`: it must append **nothing**.

**Done when:** both chains verify clean over public HTTPS, the pages render, and a second accrual is a no-op.

---

## Explicitly out of scope

Named here so nobody drifts into them:

- **Carbon and Contributors accrual and their typed pages** — Plan 3 (spec §3.1, §3.2). This plan's typed-renderer table has room for them; it does not fill it.
- **The prompt registry, the §6 redaction engine, blob corpora, Haiku summarisation** — Plan 4. Nothing in this plan touches transcripts; roadmap and milestones need no redaction machinery, which is exactly why §9 put them first.
- **Access ledger, SSM feasibility research, the box-side collector, `ledger-operators.json`, why-entries** — Plan 5.
- **`/end-session` skill and the SessionStart hooks** — Plan 6.
- **`carlos ledger check`** (§5.3 freshness/owed reporting) — lands with the feeds that can be owed (Plans 3–5); roadmap and milestones are never "owed" on a clock.
- **Per-app minted-domain serving** of ledgers (§1) — status host only in v1.
- **Money and Music ledgers, entry signing, a consumer schema registry** (§1, §2.7, §10.3).
- **Enriching the discovery index with per-chain counts** — deferred; the app page fetches HEADs client-side instead.
- **A JavaScript test runner.** The page's guards are enforced by asset-grep contract tests and review; adding a JS harness to this repo is its own decision, not a side effect of this plan.

## Operator-gated flagship note

The tofu change extending the deployment bucket's public-read prefix from `status/` to `ledgers/`, and any DNS work, live in the **private infrastructure repo** and are the operator's to apply — not part of this plan (spec §9.7). Nothing here waits on them: the edge reads ledger objects with its own credentials, so the pages, the JSON, and `carlos ledger verify -url https://status.carlosframework.com` all work through the status host today. The public-prefix change adds only the raw-bucket fallback path — the ability to verify a chain straight from the bucket when the deployment is unreachable. Worth doing; not a blocker for this plan's done-criteria.

## Rulings (spec ambiguities resolved by this plan)

Each is a decision the operator can overturn.

1. **§4.4 "cached on the 60s tick"** — read as the *edge serving* cache, not the generation cadence. The index is **generated** on the publisher's 5-minute lease tick and **served** through the existing 60s cache. Alternative (edge builds it itself every 60s) would put unbounded bucket enumeration on every edge box; rejected.
2. **A chain read door isn't in §2.3's route list.** Idempotent accrual needs it, and the spec's own additive-wire-shapes rule permits it, so Plan 2 adds `GET .../ledgers/{ledger}/entries` (member-gated, bounded, prefix-pinned). It creates no new reserved ledger name — `entries` sits after the `{ledger}` wildcard.
3. **Milestone granularity: one entry per milestone** (reading §3.6's "dated `{date, repo, title, ref}` entries" literally), not one batched entry per accrual run. Pages walk incrementally; entries are immutable and CDN-cached.
4. **Two fields added to the spec's milestone shape:** `id` (dedup key — without it "append only what's new" is guesswork) and `kind` (`tag`/`pr`/`curated`, so the page can group without re-parsing refs). Both additive.
5. **Merged-PR volume.** §3.6 says "merged PRs" flatly, which on four repos is noisy. Bounded with `-since` (default 730 days), `-max` (default 200, refuses rather than truncating), and `-tags-only` for the quiet variant. No label filter invented.
6. **Dedup is all-or-nothing.** A chain longer than `MaxChainWalk` (10 000) or an entry with no `id` is a hard error, not a partial scan. Silently double-appending a milestone is worse than refusing to accrue.
7. **The nav script is duplicated inline in both pages.** `internal/status/status_test.go`'s same-origin assertion bans `<script src` in `index.html`, and we will not weaken a fleet-page privacy test to save 35 lines. Guarded instead by `TestNavBlockIdenticalInBothPages` (sentinel-delimited byte comparison).
8. **"Which app is ours" needs config.** The nav cannot know the deployment's own ops account/app from the bucket alone, so `CARLOS_STATUS_LEDGER_APP=<sqid>/<app>` (flagship `bab/platform`) is added, optional, fail-soft. The alternative — hardcoding `bab/platform` in an asset self-hosters also ship — is wrong.
9. **Discovery data is published under `status/`, served at `/ledgers/index.json`.** Keeps the publisher's "only ever writes under `status/`" invariant, and keeps `ledgers/` purely path-for-key so `verify -url` stays a 1:1 mapping. Cost: `index.json` becomes a reserved segment in the account position (harmless — sqid alphabets have no dot).
10. **Page routes are manifest-gated exactly like JSON routes**, so a page URL is never a cheaper existence oracle. The discovery page and index are ungated — they publish only what is already public.
11. **The roadmap payload carries `blob_sha256` only, never a `blob_key`.** The renderer builds the key from its own URL plus the sha, so a payload can never steer a reader at another object. Asserted by a contract test.
12. **Typed renderer selection is by ledger name, with shape validation and generic fallback** — the safe reading of §4.3 for consumer apps that reuse a CARLOS ledger name with a different schema.
13. **`DryRun` gains one call** so `carlos status -dry-run` previews the ledger objects too. Additive; leaves the leak scan green.
14. **Roadmap seed states are editorial.** The implementer drafts them from the plans/specs inventory with `refs`; the operator confirms before the first publish. Publishing is an operator step, never an implementation step.
