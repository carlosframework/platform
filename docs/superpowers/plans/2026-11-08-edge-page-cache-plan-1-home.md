# Edge page cache, slice 1 (home box) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

Plan rev 3, after Astra plan rounds 1 and 2
(`CODEX-FINDINGS-PAGE-CACHE-PLAN1-R1.md`, `-R2.md`). Marks like
**(P1-3)** point at a round-1 finding, and **(R2-1)** at a round-2 one.

Stopping rule 2 fired after round 2 in two families. Paul chose, on
2026-11-08:
- **Release and config invalidation:** "One invariant + gate units".
  One function computes an instance's current inputs. A page is served
  only while its tag matches them, and stored only when the answering
  process started from exactly those inputs. Unit-backed instances are
  refused in v1.
- **Marker stripping:** "One list, every scrub". Every client-boundary
  scrub iterates one vocabulary list, and a guard test checks each
  scrub against every entry.

Round 3 (`CODEX-FINDINGS-PAGE-CACHE-PLAN1-R3.md`) found 4 P1s and 5 P2s,
all concrete fit-with-code fixes. Rev 4 applies Astra's own fixes; marks
like **(R3-n)** point at them. The plan's review budget is spent: building
waits on Paul's go.

**Goal:** An app marks a response with `Carlos-Page-Cache: on`, and its
home box keeps the page on disk and serves it without waking the app,
until the app clears it or the instance's installed build or delivered
config changes.

**Architecture:**
- **`internal/pageindex`** is the spec's page index (§6.1). It is the
  only code that publishes, clears, resets or looks up a page.
  - **Bytes** live in the existing `internal/assetcache` store. Each
    attempt to publish gets its own physical key, whose `Gen` begins
    `page:`.
  - **The index** maps each logical page to the one physical object it
    published.
- **The edge** looks pages up at today's LRU point. It records marked
  responses through the index, and routes both purge channels into it.
- **Opted-in instances** (holding a durable opt-in mark) skip the LRU
  entirely.
- **One invariant decides release and config freshness (Paul's
  choice; R2-1, R2-2):**
  - **The current inputs.** `currentInputs(route)` is computed from
    box-local state only: the installed build (`route.Version`) and a
    fingerprint of the instance's delivered config files.
  - **Serving.** A page is served only while its tag equals the current
    inputs. A sleeping instance whose build or config changed misses at
    once and wakes.
  - **Storing.** A page is stored only when the process answering was
    started from exactly the current inputs, both when the render began
    and when it finished. The activator publishes a process's inputs at
    the moment it becomes current (`noteCurrent`, or a non-staged spawn),
    never at staging.
  - **What follows:** a same-build, same-config wake keeps its pages,
    and an old process still serving during a staged switch never
    stores.
- **Unit-backed instances** (`route.Backing == registry.BackingUnit`)
  are refused in v1: always `bypass` and documented, with a follow-up
  for a root-to-agent inputs signal (R2-3).
- **Not in this slice:**
  - far boxes, leases and pushes;
  - single-flight: the spec's Join (§6.1) arrives with far fills in
    slice 2, so concurrent misses each render, as they do today.

**Tech Stack:** Go stdlib; existing `internal/assetcache`,
`internal/edge`, `internal/activator`, `internal/registry`,
`internal/provision`, `internal/console`, `internal/host`, CLI in the
repo root.

**Spec:** `docs/superpowers/specs/2026-11-08-edge-page-cache-design.md`
(rev 4, approved).
- **Coverage:** slice 1 is §11 item 1. The sections it builds are §4,
  §5, §6, §8.1 (home side), §8.6 and §10.
- **One change of mechanism:** §8.6's "clear on a new release or config"
  is implemented as the current-inputs invariant above. Entries tagged
  with earlier inputs are unreachable as soon as the inputs change,
  whether or not the instance is awake. That is the same guarantee
  without a hook that could fire early or late. Plan round 1 showed both
  hooks did.
- **One cut:** unit-backed instances are left out of v1 (Paul's choice).

**Branch:** `edge-page-cache-1`, cut from `main` after
`design-edge-page-cache` (spec and this plan) has merged (stopping rule
4).

## Global Constraints

**The marker and lifetimes:**
- The marker header is exactly `Carlos-Page-Cache`. Value `on`, with an
  optional `; ignore-cookies="a,b"` parameter.
- The edge strips it from every final response, every 1xx response and
  every trailer, on every box, armed or not, local or backhauled
  **(P1-7, R2-4)**.
- **One list:** every client-boundary scrub iterates
  `clientScrubVocabulary`, and nothing keeps a list of its own.
- Lifetime is `s-maxage`, else `max-age`. It must be positive and is
  capped at 365 days. `private`, `no-store` and `no-cache` refuse.

**What is kept:**
- Status 200 only.
- No `Set-Cookie`, as a header or as a trailer.
- `Vary` absent or exactly `Accept-Encoding`.
- No `Content-Range`, no `Cache-Control: no-transform`, and
  `Content-Encoding` absent or `identity`.
- Body at most 8 MiB: `pageindex.MaxBody = 8 << 20`.
- Any `Content-Type`.

**Requests:**
- **Reading the cache:** GET or HEAD; no `Range`; not an upgrade; not a
  door call; not `markedRequest(r)`; no `Authorization`; and every
  cookie name (if any) is on the hit entry's ignore list. The path must
  satisfy `canonicalAssetPath`.
- **Storing:** only a GET with no `Cookie` and no `Authorization`. A
  HEAD is never stored.

**Eligible requests** (`pageRouteEligible`):
- **The route:** `Kind == "instance"`, not `IsForward()`, not `HA`, not
  `IsSidecar()`, `Backing != registry.BackingUnit`, `Status == "ready"`,
  `Gate == ""`, `ImportGate == ""`, `!PagesOff`.
- **The account (R3-9):** no plan throttle is active for it. The edge's
  installed throttle hook says so (`e.planThrottle`, `planthrottle.go:22`),
  whether or not this request passed `planThrottleAdmit`.
- **No path rows (P1-6):** neither the requested hostname's own entry in
  `e.current()` nor its primary has path rows. The request was not
  dispatched by path to another instance.
- **Asset prefixes:** the path is not under a prefix the serving build
  declares, and the declaration is known **(P2-9)**.
- **Inputs:** `currentInputs(route)` is known.
- **Storing also needs** the answering process's published inputs to
  equal `currentInputs(route)`, both at Begin and at Finish.

**Keys and scopes:**
- A **scope** is (account, app, instance), where the instance is the
  primary `route.Host`. Aliases fold to their primary.
- A **logical key** is (host, path, raw query) exactly as sent.

**Clears:**
- A clear target `all` (bare word) clears every host of the instance.
  It works in the `Carlos-Purge` header and the control socket
  (`{"path":"all"}`).
- **Clear log bounds:** the last 256 clears or 10 minutes, whichever
  holds less.

**The opt-in mark (P1-5):** it is cleared only by the operator switch
(`PagesOff`) or the route leaving the box. Any other ineligibility
resets page contents but keeps the mark, so the LRU stays off.

**Arming and visibility:**
- **Arming:** `CARLOS_PAGE_CACHE=1` in host.env. It needs the asset
  store armed (`CARLOS_ASSET_CACHE=1`). Unarmed boxes treat the marker
  as absent (still stripped; a marked response still never enters the
  LRU).
- **`Carlos-Cache: hit|miss|bypass`** goes on every response of an
  opted-in instance, and on every marked response, whatever the method,
  eligibility or inputs, and whether or not a body was recorded
  **(P2-10, R2-6)**:
  - `hit`: served from the index;
  - `miss`: the request was storable and the response was considered;
  - `bypass`: everything else.

**Copy and commits:**
- **Copy:** every new user-facing string goes through the copy deck and
  the `copy-review` skill before it is written into code (Task 11). No
  em dashes.
- **Tests:** targeted runs only, `go test ./internal/<pkg> -run
  '<Name>' -count=1`. CI runs the full suite.
- **Socket packages** (`edge`, `activator`, `host`) need a short temp
  path. Use task-owned disk scratch, never `/tmp` **(P2-12)**:
  `export TMPDIR=$(mktemp -d "$HOME/.cache/epc.XXXX")` before the run and
  `rm -rf "$TMPDIR"` after. Leave `GOCACHE` at its default.
- **Commits:** subjects under 80 characters, prefixed by package
  (`pageindex:`, `assetcache:`, `edge:`, `activator:`, `registry:`,
  `console:`, `cli:`, `docs:`, `host:`).

## Review Focus

1. **Range, HEAD and `If-None-Match` on a page hit.** A `Range` request
   bypasses. HEAD gets headers and no body. A matching
   `If-None-Match` gets 304. Tests go in Task 7.
2. **An app that compresses its own response** (`Content-Encoding:
   gzip`). It is passed through, not stored, and never compressed
   twice. Test in Task 7.
3. **A marked response with no `Content-Length` that grows past 8 MiB.**
   The visitor still gets every byte, and nothing is stored or half
   stored. Test in Task 7.
4. **A marked response to a cookie-carrying request.** It isn't stored
   in either cache, and a later anonymous request still misses. Test in
   Task 7.
5. **Clearing through an alias or custom domain.** `Carlos-Purge: *` on
   an alias host clears that host's pages. `all` clears the primary and
   every alias. Test in Task 8.

---

### Task 1: The store gives the index what it needs

**Files:**
- Modify: `internal/assetcache/store.go` (add `Delete`). Modify:
  `internal/assetcache/key.go` (add `PageGenPrefix` and `IsPageKey`).
- Modify: `internal/edge/assetarm.go:81` (`sweepAssets` keeps page
  keys).
- Test: `internal/assetcache/store_test.go`,
  `internal/edge/assetarm_test.go`.

**Interfaces:**
- Produces:
  - `const PageGenPrefix = "page:"`;
  - `func IsPageKey(k Key) bool`;
  - `func (s *Store) Delete(k Key) bool`.

- [ ] **Step 1: Write failing tests**
  - `TestDeleteDropsEntryAndFiles`: Commit an entry, then `Delete` →
    `true`. `Get` misses, and no `<id>.*` files remain. A second
    `Delete` → `false`.
  - `TestDeleteConcurrentWithGet`: 4 goroutines alternating `Get` and
    `Delete` on 20 keys finish within 5 s under `-race`. That is the
    deadlock guard.
  - `TestSweepAssetsKeepsPageKeys`: in a `newLAScene` store, commit one
    asset key and one key with `Gen: "page:x:1:a"`, with both
    authorities ready and naming neither. `sweepAssets` drops only the
    asset key.
- [ ] **Step 2: Run them to see them fail** on the missing symbols.
- [ ] **Step 3: Implement**
  - **`Delete` (P1-2):** under `s.mu`, look up the entry pointer and
    release `s.mu`. Then call `s.drop(e)`, which takes `lockID` itself
    and keeps its identity check.
  - **`sweepAssets`'s keep predicate** returns `true` first when
    `assetcache.IsPageKey(k)`.
- [ ] **Step 4: Run them to see them pass** (`-race`).
- [ ] **Step 5: Commit:** `assetcache: Delete and page keys the asset
  sweep leaves alone`.

### Task 2: The page index core (`internal/pageindex`)

**Files:**
- Create: `internal/pageindex/index.go` (types, Open, Begin, Clear,
  Reset, Lookup).
- Create: `internal/pageindex/pending.go` (Reserve, Pending).
- Create: `internal/pageindex/optin.go` (durable marks).
- Test: `internal/pageindex/index_test.go`.

**Interfaces:**
- Consumes: `assetcache.Store` (`Reserve`, `Fill.Write/Abort/Commit`,
  `Get`, `Delete`, `Retain`), `PageGenPrefix` and `IsPageKey`.
- Produces:
```go
type Scope struct{ Account, App, Instance string }
type Key struct{ Host, Path, RawQuery string }
type TargetKind int // TargetHost, TargetPath, TargetURL
type Target struct{ Kind TargetKind; Path, RawQuery string }
type Clear struct {
	Hosts   []string // nil = every host of the scope
	Targets []Target // nil = everything on Hosts
}
type Ticket struct{ Scope Scope; Epoch, Seq uint64; Inputs string }
type Info struct{ ValidAt uint64; Ignore []string; Inputs string }
type Miss int // MissNone (a hit), MissAbsent, MissCookies, MissInputs
type Config struct {
	Store       *assetcache.Store
	MarkDir     string
	Now         func() time.Time
	LogMax      int           // 0 means 256
	LogAge      time.Duration // 0 means 10 * time.Minute
	afterCommit func()        // test seam: runs between Commit and the scope lock
}
const MaxBody = 8 << 20
func Open(cfg Config) (*Index, error)
func (x *Index) Begin(s Scope, inputs string) Ticket
func (x *Index) Reserve(t Ticket, k Key, contentLength int64) (*Pending, error)
func (p *Pending) Write(b []byte) (int, error)
func (p *Pending) Abort()
func (p *Pending) Finish(m assetcache.Meta, ignore []string) (published bool, err error)
func (x *Index) Clear(s Scope, c Clear) (seq uint64)
func (x *Index) Reset(s Scope)
func (x *Index) Lookup(s Scope, k Key, inputs string, cookieNames []string) (*assetcache.Entry, Miss)
func (x *Index) Sweep() int // drops records whose physical object the store no longer has; returns how many
func (x *Index) MarkOptIn(s Scope) error
func (x *Index) ClearOptIn(s Scope) error
func (x *Index) OptedIn(s Scope) bool
func (x *Index) Scopes() []Scope
```

**Rules the implementation must keep** (spec §6.1):
- **One `sync.Mutex` per scope.** Clear, Reset, Lookup and the indexing
  step of Finish run under it.
- **Physical keys are unique per attempt (P1-1).** `Reserve` draws a
  random 64-bit attempt id. The store key is `assetcache.Key{Account,
  App, Gen: PageGenPrefix + Instance + ":" + hex(Epoch) + ":" +
  hex(attempt), Host, Path, RawQuery}`, so no two attempts share a
  store object.
- **The index map** goes from a logical `Key` to the record {physical
  key, `Info`} under the scope.
- **The epoch** is a random 64-bit value, drawn the first time a scope
  is touched in this process. Reset draws a new one.
- **`Finish`:**
  - commits its own physical object first, outside the scope lock,
    with `gzipCopy=true`;
  - then calls `afterCommit` (when set) and takes the lock;
  - indexes the entry only if all of these hold:
    - `t.Epoch` is the scope's epoch;
    - `t.Seq` ≤ the scope's sequence;
    - the log covers every sequence in (`t.Seq`, current];
    - no clear in that range matches the logical key;
  - **if it indexes:** it replaces the logical key's record. The
    previous physical object is deleted after the lock is released.
    `Info.ValidAt` is set to the current sequence, and `Info.Inputs` to
    `t.Inputs`;
  - **if it doesn't:** it deletes only its own physical object and
    returns `false`.
- **`Clear`:**
  - increments the sequence and appends to the log (trimmed to `LogMax`
    and `LogAge`);
  - removes the matching records and deletes their physical objects
    after the lock is released;
  - returns the new sequence.
- **Matching:**
  - `TargetHost` matches every key on the host;
  - `TargetPath` matches the path with any query;
  - `TargetURL` matches the exact path and raw query;
  - `Hosts == nil` means every host;
  - `Targets == nil` means everything.
- **`Lookup`:**
  - finds the logical key's record under the current epoch;
  - requires `record.Inputs == inputs`, otherwise returns `MissInputs`;
  - requires every cookie name to be in `Ignore`, otherwise
    `MissCookies`;
  - then calls `Store.Get(physical key)`. A miss there (evicted or
    expired) removes the record and returns `MissAbsent`.
- **`Open`** runs `Store.Retain(func(k) bool { return
  !assetcache.IsPageKey(k) })` once, because an earlier process's
  epochs are gone.
- **`Sweep` (R2-8)** checks every record against `Store.Get` and drops
  the dangling ones. The edge calls it on the asset sweep's tick
  (`assetSweepEvery`). Records are then bounded by the store's own
  entries plus what was published since the last sweep.
- **Opt-in marks:**
  - each is one file per scope in `MarkDir`, named by the hex sha256
    of `Account + "\x00" + App + "\x00" + Instance`;
  - written to a temp file, fsynced, renamed, then the dir fsynced;
  - `Open` loads them;
  - `ClearOptIn` removes the file and fsyncs the dir.

- [ ] **Step 1: Write failing tests** (a temp-dir store):
  - **Publish and look up:**
    - `TestPublishThenLookup`: a hit with the same inputs, and its body
      reads back.
    - `TestLookupNeedsInputs`: publish under inputs `b1`, then Lookup
      with `b2` → `MissInputs`.
  - **Clears:**
    - `TestClearRemovesMatching`: `/a`, `/a?x=1` and `/b` with path and
      URL targets, as in rev 1.
    - `TestClearBetweenBeginAndFinishFences`: the Finish → `false`,
      Lookup misses, and the store holds no page object for the key.
    - `TestUnrelatedClearDoesNotFence`.
    - `TestLogGapRefuses`: with `LogMax: 2`.
  - **The overwrite race (P1-1):**
    `TestStaleCommitCannotReplaceFreshPage`:
    - render A begins, then a Clear of the key lands;
    - render B begins after the clear, and its Finish → `true`;
    - A's Finish runs with `afterCommit` blocking on a channel. While
      A is paused, Lookup returns B's bytes;
    - release A. A's Finish → `false`, Lookup still returns B's bytes,
      and B's physical object still exists.
  - **Replacement:** `TestRepublishDeletesPreviousObject`. Two
    successful publishes of the same key leave exactly one page object
    in the store.
  - **Reset and the store:**
    - `TestResetDropsAndChangesEpoch`.
    - `TestIgnoreCookies`: `MissCookies` for an unlisted cookie.
    - `TestEvictedObjectIsMissAbsent`: `Store.Delete` the physical key
      behind the index's back, then Lookup → `MissAbsent`, and the
      record is gone.
    - `TestOpenDropsEarlierPages`.
    - `TestSweepBoundsRecords` (R2-8): with a store budget for about 10
      entries, publish 500 distinct query keys and call `Sweep`. The
      record count is ≤ the store's page entries, with no Reset.
  - **Marks and size:**
    - `TestOptInMarkSurvivesOpen`.
    - `TestTooLargeAborts`.
- [ ] **Step 2: Run them to see them fail:** `go test
  ./internal/pageindex -count=1` fails to compile.
- [ ] **Step 3: Implement the types and rules above.**
- [ ] **Step 4: Run them to see them pass** (`-race`).
- [ ] **Step 5: Commit:** `pageindex: one index owns every page publish,
  clear, reset and lookup`.

### Task 3: The index under simulation, and its guard

**Files:**
- Test: `internal/pageindex/sim_test.go`,
  `internal/pageindex/guard_test.go`.

**Interfaces:** Task 2's API only.

- [ ] **Step 1: Write `TestSimulationInvariants` (P2-11).**
  - **The setup:** 8 goroutines run 2000 random operations (300 under
    `-short`) over 3 scopes. The scopes differ in account, app or
    instance, with 2 hosts each, overlapping host names across scopes,
    6 paths and 2 input values.
  - **The operations:** Begin + Reserve + Write + Finish, where
    `afterCommit` randomly yields or sleeps 0–2 ms; Clear with random
    targets; Reset; Lookup; MarkOptIn and ClearOptIn.
  - **Every body is unique** and encodes (scope, host, path, query,
    identity, ticket epoch, ticket seq).
  - **Ordering model:** each Clear records (scope, epoch, seq, clear) in
    a mutex-guarded model log when it returns. A Lookup snapshots the
    model log before it calls the index, and checks against that
    snapshot only.
  - **At every hit, assert:**
    - **I1:** no clear in the snapshot on the same scope and epoch, with
      seq > the body's ticket seq, matches its key;
    - **I3:** the body's scope, host, path and query equal the Lookup's
      arguments;
    - the inputs equal the Lookup's inputs.
  - **Seeding:** the seed comes from `-seed` (default the time), and is
    printed on failure.
- [ ] **Step 2: Write `TestStoreHoldsNoUnindexedPages`.** After the
  simulation and a final Reset of every scope, the store holds zero page
  keys.
- [ ] **Step 3: Write `TestOnlyPageindexBuildsPageKeys`.**
  - It walks the repo's `.go` files (from `runtime.Caller`, up to the
    module root).
  - It fails if any file outside `internal/pageindex/` and
    `internal/assetcache/` mentions `PageGenPrefix` or the literal
    `"page:"`.
  - Test files are excluded, except this guard's own fixtures.
- [ ] **Step 4: Watch each test fail under its own mutation,** then
  restore:
  - skip the fence check → the simulation fails;
  - drop the attempt id from the physical key → the simulation or
    Task 2's race test fails;
  - skip deleting the refused object → the store test fails;
  - add `"page:"` to a scratch file in `internal/edge` → the guard
    fails.
- [ ] **Step 5: Run:** `go test ./internal/pageindex -count=3 -race`
  passes.
- [ ] **Step 6: Commit:** `pageindex: randomized invariants and the
  page-key guard`.

### Task 4: The per-instance switch, `PagesOff`

**Files and sites:** every place that carries `AssetsOff` or `Assets`:
- `internal/provision/provision.go`: `Pages *bool` beside `Assets`
  (:217), and `PagesOn()` beside `AssetsOn` (:569);
- `internal/provision/reconcile.go`: `RouteFor` (:586), and
  `convergeOwned` (:1005–1016) calling `reg.SetPages`;
- `internal/registry/registry.go`:
  - the field (:120) and column `pages_off` (:747);
  - read and scan (:1111–1138), upsert keep (:1620), insert (:1708);
  - `SetPages(host string, off bool) error` beside `SetAssets` (:2520,
    `kind <> 'forward'`);
  - Fingerprint `"\x1fpages_off=1"` (:4060) and SnapshotFingerprint
    (:4407);
- `internal/registry/remote_dispatch.go` (:72, :320);
- `internal/registry/forward.go` (:115, :154, :214).
- Test: `internal/registry/registry_test.go`,
  `internal/provision/reconcile_test.go`.

**Interfaces:**
- Produces: `Record.Pages *bool`, `Record.PagesOn() bool`,
  `Route.PagesOff bool` and `Registry.SetPages(host string, off bool)
  error`.

- [ ] **Step 1: Write failing tests**
  - `TestSetPagesRoundTripsAndMovesFingerprint`.
  - `TestConvergeAppliesPagesSwitch`.
  - `TestForwardRowRefusesPagesOff`.
- [ ] **Step 2: Run them to see them fail:** `go test
  ./internal/registry ./internal/provision -run Pages -count=1`.
- [ ] **Step 3: Implement,** mirroring every site above.
- [ ] **Step 4: Run them to see them pass,** plus `-run
  'Fingerprint|Forward'` in `internal/registry`.
- [ ] **Step 5: Commit:** `registry: per-instance pages switch, mirrored
  on assets_off`.

### Task 5: One scrub list; the marker is read once, stripped everywhere, kept out of the LRU

**Files:**
- Create: `internal/edge/pagemark.go`.
- Modify `internal/edge/assetcatch.go` (Paul's choice, "One list, every
  scrub"; R2-4):
  - rename `assetVocabulary` (:966) to `clientScrubVocabulary` and add
    `pageCacheHeader` to it;
  - `stripAssetResponseHeaders`, `stripAssetTrailers`,
    `assetInformationalScrub` and `scrubBackhaulResponse` (:1362) all
    iterate it;
  - `scrubBackhaulResponse` keeps only the entries its `assetFill`
    argument names (the ack and expiry headers), by an explicit keep set
    rather than a list of its own;
  - `stripAssetFillVocabulary` (:1349) iterates the list too, with an
    explicit keep set of `{assetCacheHeader}` (R3-5).
- Modify:
  - `internal/edge/cookiescope.go:85`: in `responseModifier`, call
    `takePageMark(resp)` before the scrub;
  - `internal/edge/edge.go`:
    - wrap the local proxy and activator calls (:2707–2730) in
      `assetInformationalScrub{w}`, as `edge.go:4285` does for hops;
    - `maybeStore` (:2907) refuses when `pageMarkOf(rec.request)` is
      `Marked`.
- Test: `internal/edge/pagemark_test.go`,
  `internal/edge/scrub_guard_test.go`.

**Interfaces:**
- Produces:
```go
var clientScrubVocabulary = []string{assetFillHeader, assetAckHeader, assetExpiresHeader, assetCacheHeader, pageCacheHeader}
type pageMark struct{ Marked bool; Ignore []string; Bad bool }
func withPageMarkHolder(r *http.Request) *http.Request
func pageMarkOf(r *http.Request) *pageMark // nil when no holder
func takePageMark(resp *http.Response)     // final response header only; never trailers or 1xx
const pageCacheHeader = "Carlos-Page-Cache"
```
- **Parsing:**
  - `on` gives `Marked`;
  - `on; ignore-cookies="a,b"` adds the names;
  - anything else sets `Bad`.
- **Where the holder goes (R2-6):** ServeHTTP attaches it for **every**
  proxied request to a `Kind == "instance"` route, whatever the method,
  before the activator or proxy runs.

- [ ] **Step 1: Write failing tests**
  - **`TestEveryScrubRemovesEveryVocabularyEntry`** (the guard). For
    each scrub function and each entry in `clientScrubVocabulary`:
    - set the entry as a header, a trailer (announced and not) and on a
      1xx;
    - run the scrub, and assert it's gone. `scrubBackhaulResponse` with
      `assetFill=true` may keep only the ack and expiry headers.
    - **The table of scrub functions** is listed in the test, including
      `stripAssetFillVocabulary` (which may keep only `Carlos-Cache`). A
      comment says a new client-boundary scrub must be added to it.
  - `TestPageMarkStrippedFinalHeader`: on an edge with no page index,
    the visitor never sees the marker.
  - `TestPageMarkStrippedThroughBackhaul` (R2-4): a mock older home
    returns the marker on an ordinary backhaul. The visitor never sees
    it, with page caching armed and unarmed.
  - `TestPageMarkStripped103` (use
    `httptrace.ClientTrace.Got1xxResponse`).
  - `TestPageMarkStrippedTrailers`: announced and unannounced. Neither
    marks the page.
  - `TestPageMarkParses`.
  - `TestMarkedResponseNeverEntersLRU`.
  - `TestUnmarkedResponseStillUsesLRU`.
- [ ] **Step 2: Run them to see them fail.**
- [ ] **Step 3: Implement as above.**
- [ ] **Step 4: Watch the guard fail** when one scrub reverts to a
  private list. Restore it.
- [ ] **Step 5: Run them to see them pass,** plus `-run
  'Asset.*Scrub|Vocabulary|Trailer|Backhaul'`.
- [ ] **Step 6: Commit:** `edge: one client scrub list; read and strip
  Carlos-Page-Cache everywhere`.

### Task 6: The current inputs, and the inputs each process was started from

This is the invariant Paul chose ("One invariant + gate units"; R2-1,
R2-2, R2-3).

**Files:**
- Create: `internal/activator/inputs.go`, holding the one function both
  sides use.
- Modify: `internal/activator/genservice.go:96` (`noteCurrent`), and
  the exec spawn site that makes a process current without staging
  (`backend_exec.go:2565–2575`, the `exe == ""` branch).
  - **When a process is staged:** its inputs are captured when it
    starts, and carried with it (on `genMember`, or the `Gen` the
    staging returns).
  - **When they are published:** only when it becomes current.
- Modify: `internal/edge/cache.go`: a table of published inputs.
- Test: `internal/activator/inputs_test.go`, `internal/edge/cache_test.go`.

**Interfaces:**
- Produces:
```go
// in internal/activator. One encoding, used by both sides (R3-2):
func inputsFingerprint(build string, env map[string]string) string
// hex sha256 over the build and env in sorted key order
//
// The current side, exported for the host wiring (R3-4). It reads the
// instance's two web env layers exactly as a spawn does,
// b.instanceEnvParts(rt) then mergeEnv: paths.configEnv (the delivered
// <host>.config.env) and paths.envFile (R3-1). A missing file is a valid,
// empty layer. An unreadable file means false.
func (b *ExecBackend) CurrentInputs(rt registry.Route) (string, bool)
//
// The launch side, never a re-read: the fingerprint of the env map the
// spawn actually hands to exec (the fileEnv from launchEnvLayer at
// backend_exec.go:2392, before the platform's own CARLOS_* variables are
// added) and the build actually executed. That is g.Build for a staged
// generation (genbackend.go:274), else the version the spawn resolved.
// The value is computed once at launch and carried, immutable, to the
// point the process becomes current (R3-2).
func launchInputs(build string, fileEnv map[string]string) string // = inputsFingerprint(build, fileEnv)
// in internal/edge, all exported:
func (c *Cache) NoteProcessInputs(host, inputs string)
func (c *Cache) ProcessInputs(host string) (string, bool)
func (c *Cache) SetCurrentInputs(f func(registry.Route) (string, bool))
func (c *Cache) CurrentInputs(rt registry.Route) (string, bool)
```

**The rules:**
- **The current side's cost:** `CurrentInputs` is called on every page
  lookup. It caches per route on the (path, size, mtime, inode) of both
  env files, and re-reads and re-merges only when one changes. The
  build is `rt.Version`.
- **Mismatches are safe:**
  - a process running a build other than `rt.Version` publishes inputs
    that never equal the current ones, so it never stores;
  - so does a process launched from config bytes that have since
    changed.
- **Unit-backed routes** never reach these. `pageRouteEligible` refuses
  them (Task 7).

- [ ] **Step 1: Write failing tests**
  - **The function:**
    - `TestCurrentInputsStable`: the same version and files give the
      same value, twice.
    - `TestCurrentInputsChanges`: a version change gives a new value.
      So does each of these, through the real config delivery
      (`appconfig.SyncExec` writing `paths.configEnv`, R3-1): an edit, a
      removal, and an edit to `paths.envFile`.
    - `TestCurrentInputsStatCache`: an unchanged stat doesn't read the
      file again (count reads with a seam).
    - `TestLaunchInputsUseCapturedEnv` (R3-2): replace the config file
      between the spawn's env capture and exec (a seam in the spawn).
      The published inputs are the captured bytes' fingerprint, so they
      differ from `CurrentInputs` afterwards.
    - `TestRetainedBuildNeverMatches` (R3-2): a generation whose
      `g.Build` differs from `rt.Version` publishes inputs that don't
      equal `CurrentInputs`.
  - **Through the real exec backend:**
    - `TestNonStagedSpawnPublishesInputs`: a fresh spawn publishes
      inputs equal to `CurrentInputs` at launch.
    - `TestWakeSameInputsSameValue`: sleep, then wake with nothing
      changed. The published inputs are unchanged.
    - `TestStagedSuccessorPublishesAtSwitch`: stage a successor with new
      inputs (native nested and rootfs backends). Until the switch,
      `ProcessInputs` still returns the incumbent's inputs. After the
      switch it returns the successor's, which are its launch-time
      inputs, even if config changed again after it launched.
  - **The table:** `TestCacheProcessInputs`, a round-trip, and an
    unknown host → `false`.
- [ ] **Step 2: Run them to see them fail:** `go test
  ./internal/activator -run 'CurrentInputs|PublishesInputs|WakeSameInputs|StagedSuccessor'
  -count=1` (with the task-owned `TMPDIR`).
- [ ] **Step 3: Implement as above.**
- [ ] **Step 4: Run them to see them pass,** plus `-run
  'Purge|Gen|Swap'` in `internal/activator`.
- [ ] **Step 5: Commit:** `activator: current inputs and per-process
  launch inputs, published when current`.

### Task 7: Serving and storing pages on the home box

**Files:**
- Create: `internal/edge/pagecache.go`, `internal/edge/pagerecord.go`.
- Modify: `internal/edge/edge.go`, at the LRU gate (:2673–2690) and the
  proxy calls (:2707–2729).
- Modify: `internal/host/assetpolicy.go`: add `DeclaresPrefix` and a
  background declaration loader **(P2-9, R2-5)**.
- Modify: `internal/edge/assettypes.go`: an optional interface for
  `DeclaresPrefix`.
- Test: `internal/edge/pagecache_test.go`,
  `internal/edge/pagecache_sim_test.go`,
  `internal/host/assetpolicy_test.go`.

**Interfaces:**
- Consumes:
  - Tasks 2, 5 and 6;
  - `serveAssetEntry` (`assetserve.go:37`), `parseMaxAge`
    (`edge.go:3110`), `canonicalAssetPath` (`assetcatch.go:47`);
  - `assetManifestCache.cached` (`assetmanifests.go:64`).
- Produces:
```go
func (e *Edge) EnablePageCache(x *pageindex.Index)
func pageScopeOf(up upstream) pageindex.Scope // Account via release.RouteAccount(up.route), App, Instance = up.route.Host
func (e *Edge) pageRouteEligible(host, path string, up upstream) (inputs string, ok bool)
func pageReadable(r *http.Request) (cookieNames []string, ok bool)
func pageStorable(r *http.Request) bool
func pageAdmit(status int, h http.Header, mark *pageMark) (lifetime time.Duration, ok bool)
func (e *Edge) pagesOptedIn(up upstream) bool
type assetDeclarations interface{ DeclaresPrefix(host, build, path string) (declared, known bool) }
func (p *assetPolicy) DeclaresPrefix(host, build, path string) (declared, known bool)
func (p *assetPolicy) WantDeclarations(acct, app, build string) // queue a background manifest read
```

**Declarations (R2-5):**
- **On requests:** `DeclaresPrefix` reads only
  `p.manifests.cached(acct, app, build)`, with `build = route.Version`,
  whatever `AssetsOff` says. It never reads storage on a request.
- **Publication (R3-6):** `p.manifests` becomes an
  `atomic.Pointer[assetManifestCache]`, stored by `bindManifests`
  (`assetpolicy.go:179`). `DeclaresPrefix` returns `known=false` while
  it is nil.
- **When the cache has no entry:** it returns `known=false` and calls
  `WantDeclarations`. That queues a background `p.manifests.paths` read
  on the policy's own schedule, deduplicated and bounded.
- **After the read:** later requests know the answer. An assets-off
  instance goes from bypass to cacheable without a request-time read.

**Eligibility:**
- **Path rows (P1-6):** `pageRouteEligible` checks the requested
  hostname's own `e.current()[host]` entry for path rows, and refuses a
  path dispatch: that entry's `route.Host` differs from `up.route.Host`.
- **Unit-backed routes** are refused.
- **The inputs it returns** are `Cache.CurrentInputs(up.route)`. Not
  known means not eligible.

**At the LRU gate:**
1. **Whenever `pagesOptedIn(up)` holds,** whatever the path, eligibility
   or inputs, the LRU is off: `cacheable = false`. This is the one place
   §5.3's rule is checked.
2. **When eligible and `pageReadable`,** call `idx.Lookup(scope, key,
   inputs, cookies)`. On a hit, call `serveAssetEntry(w, r, entry, now,
   "hit")`, and return only if it returned nil. Otherwise continue down
   the miss path **(P1-8)**.
3. **When eligible and `pageStorable`,** and only when
   `Cache.ProcessInputs(host) == inputs` (the answering process started
   from the current inputs):
   - `t := idx.Begin(scope, inputs)`;
   - a `pageRecorder` reserves at WriteHeader if `pageAdmit` passes and
     `Content-Length` (when present) ≤ `MaxBody`, then tees.
   - **After the proxy returns:**
     - abort on a `Set-Cookie` trailer, an error or an overflow;
     - abort also if `CurrentInputs` or `ProcessInputs` no longer equal
       `inputs`;
     - otherwise `MarkOptIn` (durable), then `Finish`. Its meta uses
       `assetStoredHeader`, `Lifetime`, and `Expires = now + lifetime`.
4. **The diagnostic writer (R2-6, R3-7)** wraps every proxied response
   of a `Kind == "instance"` route on every box, armed or not,
   independent of eligibility and inputs. On an unarmed box only the
   marker can trigger it, and the value is always `bypass`. At WriteHeader it sets `Carlos-Cache` when the
   instance is opted in or the holder says `Marked`:
   - `miss` when step 3 recorded;
   - `bypass` otherwise.

- [ ] **Step 1: Write failing tests** (a `newLAScene`-style scene with
  an asset store, a page index, and a fake config file):
  - **The scene's inputs:** `SetCurrentInputs` wired to a test
    `CurrentInputs`, and `NoteProcessInputs(host, CurrentInputs(rt))`
    as a spawn would publish them.
  - **The core path:**
    - `TestPageMissThenHitWithoutApp`.
    - `TestPageHitOnHibernatingRouteDoesNotWake`.
  - **Responses that must not be stored:**
    - `TestPageRefusesSetCookie`, `TestPageRefusesVaryCookie`,
      `TestPageRefusesNon200`, `TestPageRefusesPrivate`.
    - `TestPageRefusesAppGzip` (Review Focus 2).
    - `TestPageOverflowStreamsAndStoresNothing` (Review Focus 3).
  - **Requests that bypass:**
    - `TestPageCookieRequestNotStoredAnywhere` (Review Focus 4).
    - `TestPageIgnoredCookieHits`, `TestPageAuthorizationBypasses`.
  - **Hit behaviour:** `TestPageHeadRangeConditional` (Review Focus 1).
  - **Inputs (R2-1, R2-2):**
    - `TestPageSleepingNewBuildMisses`:
      - cache a page, then mark the route hibernating;
      - set `route.Version` to a new build without any spawn, and
        Reload;
      - request only the cached URL. It misses, and the activator is
        asked to wake.
    - `TestPageSleepingConfigChangeMisses`: the same, editing the config
      file. A second variant removes it.
    - `TestPageSameInputsWakeKeepsHits`: a wake with nothing changed
      still hits.
    - `TestPageOldProcessDuringStagingNotStored`: the current inputs
      change while `ProcessInputs` still returns the old ones. A marked
      response is `bypass` and isn't stored.
    - `TestPageUnitBackedBypasses` (R2-3): `Backing: BackingUnit`. A
      marked response is `bypass` and isn't stored.
  - **Failed delivery:**
    `TestPageEvictedBetweenLookupAndOpenFallsThrough` (P1-8).
  - **Opt-in and the LRU:** `TestOptedInInstanceSkipsLRU`.
  - **Path routing:** `TestPagePathRoutedHostRefused` (P1-6).
  - **Asset prefixes:**
    - `TestPageAssetPrefixWinsWhenAssetsOff` (P2-9).
    - `TestPageDeclarationsLoadInBackground` (R2-5). An assets-off
      instance's first marked request is `bypass`, with no storage read
      on the request path (assert with a counting manifest store).
      After the background load, the next one is stored, and a marked
      `/assets/x` never is.
  - **Diagnostics:** `TestPageDiagnostics` (P2-10, R2-6), a table:
    - hit → `hit`;
    - stored miss → `miss`;
    - a cookie-rejected lookup → `bypass`;
    - the first marked POST on a not-yet-opted-in instance → `bypass`;
    - a marked GET with unknown inputs → `bypass`;
    - a HEAD miss → `bypass`;
    - an opted-in instance made temporarily ineligible → `bypass`;
    - a marked GET and a marked POST on an unarmed box → `bypass` (R3-7);
    - an unrelated app → no header.
  - **The account throttle:** `TestPageThrottledAccountBypasses` (R3-9).
    The throttle hook reports an active throttle and a token lets the
    request through `planThrottleAdmit`. The marked response is `bypass`
    and isn't stored, and an existing entry isn't served.
  - **Declarations under a race:**
    `TestDeclaresPrefixBeforeBindIsUnknown` (R3-6). Requests run
    concurrently with a delayed `bindManifests` under `-race`. Before the
    bind they get `known=false`, with no panic.
  - **Ineligible routes:** `TestPageIneligibleRoutes`, the table from
    rev 1 plus unit-backed.
  - **Host side:** `TestDeclaresPrefixIgnoresAssetsOff`.
- [ ] **Step 2: Run them to see them fail:** `go test ./internal/edge
  -run 'TestPage|TestOptedIn' -count=1` (with the
  task-owned `TMPDIR`), and `go test ./internal/host -run DeclaresPrefix
  -count=1`.
- [ ] **Step 3: Implement as above.**
- [ ] **Step 4: Watch each guard fail under its own mutation,** then
  restore:
  - drop `maybeStore`'s marked refusal → `TestMarkedResponseNeverEntersLRU`
    fails;
  - drop the opted-in LRU gate → `TestOptedInInstanceSkipsLRU` fails;
  - drop the inputs check in Lookup → `TestPageSleepingNewBuildMisses`
    fails.
- [ ] **Step 5: Run them to see them pass,** then `-run
  'Cache|Asset|Purge'` for the neighbours.
- [ ] **Step 6: Commit:** `edge: home-box page cache at the LRU point`.

### Task 8: Clears reach the index (header, socket and `all`)

**Files:**
- Modify: `internal/edge/purge_header.go` (`applyPurgeTargets` :606,
  the token loop :643–659).
- Modify: `internal/edge/purge.go` (`ListenControl` :126, the handler
  :134–153).
- Modify: `internal/edge/cache.go` (the bridge).
- Test: `internal/edge/pageclear_test.go`.

**Interfaces:**
- Produces:
```go
type purgeBridge interface {
	clearPages(host string, c pageindex.Clear) // host to scope through e.current(); no-op when unarmed
	instanceHosts(host string) []string        // the primary and every alias whose upstream has the same route.Host
}
func (c *Cache) setBridge(b purgeBridge) // set in EnableCache
```

**Header channel.** `applyPurgeTargets` keeps its LRU calls exactly as
today, then calls `clearPages` for each host with the same targets:
- `*` → `TargetHost`;
- a path → `TargetPath`;
- `path?query` → `TargetURL`;
- the over-limit fallback → `TargetHost`.

**The `all` token:**
- it is accepted before `validPurgeTarget`;
- for the LRU, it purges `PurgeHost` on every `instanceHosts(host)`;
- for pages, it sends `clearPages(host, Clear{})`.

**Socket channel.** `{"path":"all"}` does the same, and every other
socket path also calls `clearPages`. Activator start sites still call
only `PurgeHost`, plus Task 6's `NoteProcessInputs`. They never clear
pages.

- [ ] **Step 1: Write failing tests**
  - `TestPurgeHeaderClearsPage`.
  - `TestPurgeHeaderOnStoredResponseOrder`: a marked GET of `/post`
    whose own response carries `Carlos-Purge: /post` is not stored,
    because its ticket predates the clear. The next GET is a `miss`.
  - `TestPurgeAllClearsAliases` (Review Focus 5).
  - `TestControlSocketClearsPageAndAll`.
  - `TestSpawnPurgeKeepsPages`.
- [ ] **Step 2: Run them to see them fail.**
- [ ] **Step 3: Implement as above.**
- [ ] **Step 4: Run them to see them pass,** plus `-run Purge`.
- [ ] **Step 5: Commit:** `edge: Carlos-Purge and the control socket
  clear pages; add the all target`.

### Task 9: Route changes reset a scope; only two things clear the mark

**Files:**
- Modify: `internal/edge/pagecache.go`: a reload hook registered in
  `EnablePageCache` through `OnReload` (`edge.go:1479`).
- Test: `internal/edge/pagecache_reload_test.go`.

**Behaviour (P1-5, R3-3).** The hook compares `idx.Scopes()` with the
**complete registry route snapshot**: every row Reload read, before it
filtered out sidecars and rows that aren't ready (`edge.go:956`). Reload
keeps that snapshot for the hook. Absence from `e.current()` alone
never counts as departure.
- **The route is gone from this box** (no row for the instance host, or
  its account or app changed): `Reset` and `ClearOptIn`.
- **`PagesOff` is set:** `Reset` and `ClearOptIn`.
- **Ineligible for any other reason** (HA, forward, a gate, an import
  gate, a sidecar, a status that isn't ready): `Reset` only. The mark
  stays, so the LRU stays off.

Releases and config are not handled here. Task 6's current-inputs
invariant covers them, checked on every lookup and store.

- [ ] **Step 1: Write failing tests**
  - `TestRouteDepartureResetsAndClearsMark`.
  - `TestPagesOffResetsAndClearsMark`.
  - `TestGateKeepsMarkAndLRUStaysOff`:
    - seed an LRU entry before opt-in, then opt in;
    - add a gate, Reload, pass the gate → the seeded URL reaches the
      app, not the LRU;
    - remove the gate → same;
    - pages miss after the reset.
  - `TestHAFlipKeepsMark`: the same, with `HA` set and then cleared.
  - `TestNotReadyAndBackKeepsMark` (R3-3): seed a personalised LRU entry
    before opt-in, then opt in. Change the route's status from ready to
    something else and back, reloading each time. The mark survives, and
    the seeded URL still reaches the app.
- [ ] **Step 1b: Write `TestEdgeSimulationNoPersonalLeak` (I2; R2-7,
  R3-8).** It lives here, because it needs the reload behaviour above.
  - **The setup:** a fake app whose every body names the request's
    provenance (a request id, plus whether it carried `Cookie` or
    `Authorization`).
  - **The run:** 1000 random requests (200 under `-short`) over 2
    instances and 4 paths, mixing:
    - anonymous requests, requests with ignorable cookies, requests with
      session cookies, and requests with `Authorization`;
    - marked and unmarked `s-maxage` responses;
    - personalised LRU entries stored before opt-in (adversarial
      fixtures);
    - opt-in transitions;
    - gate, status and HA reloads;
    - clears.
  - **The oracle** tracks each instance's opt-in state. It asserts:
    - every page-cache hit has anonymous provenance (an
      ignorable-cookie request may get an anonymous body);
    - while an instance is opted in, no response comes from the LRU at
      all;
    - before opt-in, LRU behaviour is today's, and the oracle doesn't
      judge it.
  - **Seeding:** the seed is printed on failure.
  - **Mutation:** dropping the opted-in LRU gate makes it fail.
- [ ] **Step 2: Run them to see them fail.**
- [ ] **Step 3: Implement as above.**
- [ ] **Step 4: Run them to see them pass.**
- [ ] **Step 5: Commit:** `edge: route departure and switch-off reset
  pages and the mark; other changes keep the mark`.

### Task 10: Arming on the host

**Files:**
- Create: `internal/host/pagearm.go`.
- Modify: `internal/host/agent.go:1290`: after `armEdgeAssetCache`,
  call `armEdgePageCache` with the returned store.
- Test: `internal/host/pagearm_test.go`.

**Interfaces:**
- Produces:
```go
const pageCacheDirName = "page-cache" // marks; bytes stay in asset-cache
func pageCacheArmed(getenv func(string) string) bool
func armEdgePageCache(getenv func(string) string, dataDir string, store *assetcache.Store, enable func(*pageindex.Index)) *pageindex.Index
```
- **When it arms:** nil, without enabling, when the variable isn't
  `"1"` or `store == nil`. With the variable set but no store, it logs
  one line ("page cache needs the asset cache").
- **Declarations:** the asset policy's `DeclaresPrefix` reaches the edge
  through the same `LocalAssets` value already passed to
  `EnableAssetCache`.
- **Current inputs (R3-4):** the host calls
  `cache.SetCurrentInputs(execBackend.CurrentInputs)`. `cache` is the
  host-local `*edge.Cache` built at `agent.go:334` and shared with the
  activator. `execBackend` is the `*activator.ExecBackend` the agent
  builds beside it, and its exported method matches `func(registry.Route)
  (string, bool)`.
- **The sweep:** `EnablePageCache` registers `idx.Sweep` on the asset
  sweep's tick (`assetSweepEvery`).

- [ ] **Step 1: Write failing tests**
  - `TestArmPageCacheNeedsFlagAndStore`, a table.
  - `TestAgentWiresCurrentInputs`: a focused agent test. After the
    wiring, `Cache.CurrentInputs` answers for an exec route.
- [ ] **Step 2: Run it to see it fail.**
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run it to see it pass.**
- [ ] **Step 5: Commit:** `host: arm the page cache with
  CARLOS_PAGE_CACHE`.

### Task 11: The copy deck, reviewed before any string is written

**Files:**
- Create: `docs/superpowers/plans/2026-11-08-edge-page-cache-copy.md`.
  Rows `EPC-1..n`, in the asset deck's format: id | file | text |
  status.
- Create: `docs/superpowers/plans/2026-11-08-edge-page-cache-copy-approved.json`.

**Slots to draft** (the wording is the reviewer's):
- **Console:**
  - the PATCH `pages` validation message, on the model of
    `apiAssetsOnOff`;
  - the "nothing to update" key list, with `pages` added.
- **CLI:**
  - `carlos instances set-pages` usage;
  - the on and off result lines, on the model of `printSetAssets`;
  - the "console predates" line;
  - the help lines (`instances_cli.go:230`, `main.go:301`).
- **Docs:** `docs/site/cli.md`:
  - a "Caching pages at the edge" section after the `carlos ship`
    asset paragraph (:285–289). It covers the marker, lifetimes, the
    `max-age=0` advice, ignorable cookies, what is never cached,
    `Carlos-Cache`, the clear targets including `all`, that a new
    release or config stops old pages being served, that asset paths
    win, and that unit-backed instances (`carlos-app@` units) are not
    page-cached yet;
  - a `### carlos instances set-pages` section;
  - the `CARLOS_PURGE` row (:1186);
  - `docs/site/rootfs.md:46` if needed.
- **Operator log lines** are outside copy review (human text only).

- [ ] **Step 1: Draft the deck,** `pending`.
- [ ] **Step 2: Run the `copy-review` skill,** apply Paul's edits
  verbatim, and write the approved JSON.
- [ ] **Step 3: Commit:** `docs: page cache copy deck, approved`.

### Task 12: The switch door, the CLI, the docs and the copy gate

**Files:**
- Modify: `internal/console/apiinstances.go`:
  - `Pages *string \`json:"pages"\`` (:2949);
  - the empty check and message (:2965–2967);
  - `pagesSwitch` (:2991);
  - `rec.Pages = pages` (:3096);
  - audit `"pages"` (:3241).
- Create: `internal/console/apipages.go`, with `func pagesSwitch(w
  http.ResponseWriter, v *string) (*bool, bool)` and the approved
  message.
- Create: `instances_pages.go`, with `instancesSetPagesUsage`,
  `runInstancesSetPages` and `printSetPages`.
- Modify: `apimode.go` (`instanceSetPages` beside :5694), `cli.go:615`
  (`"set-pages"`), and the help lines.
- Modify: `docs/site/cli.md` and `docs/site/rootfs.md` as approved.
- Create: `approved_page_cache_copy_test.go`, with `pageCacheCopyBuilt`.
- Test: `internal/console/apiinstances_test.go`, plus a CLI test beside
  `set-assets`.

- [ ] **Step 1: Write failing tests**
  - `TestPatchInstancePagesOffAndOn`.
  - `TestSetPagesCLI`.
  - The `internal/docsite` gate.
  - `TestApprovedPageCacheCopy`.
- [ ] **Step 2: Run them to see them fail.**
- [ ] **Step 3: Implement,** mirroring `assets`.
- [ ] **Step 4: Run them to see them pass.**
- [ ] **Step 5: Commit:** `console, cli: carlos instances set-pages;
  page cache docs`.

### Task 13: The whole branch

- [ ] **Step 1:** `go build ./...`, `go vet ./...`, and `gofmt -l .`
  (which must print nothing). Then `GOOS=darwin go build ./...` and
  `GOOS=windows go build ./...`.
- [ ] **Step 2: The census,** per AGENTS.md § The census.
- [ ] **Step 3: Push and describe.** Push `edge-page-cache-1`, then run
  `amadan branch describe`. CI must be green on the tip.
- [ ] **Step 4: One whole-branch review** by a reviewer from another
  model family, under the stopping rules.
- [ ] **Step 5: Paul's go, then the merge:** `amadan branch merge
  carlos/platform edge-page-cache-1 -squash -expect <full sha>
  -message ...`.
- [ ] **Step 6:** remove every `$HOME/.cache/epc.*` scratch dir this
  work created.

**After the merge (not part of this plan; each step needs Paul's go):**
1. Release, then roll to dev.
2. Set `CARLOS_PAGE_CACHE=1` on a dev box that already has the asset
   cache.
3. Patrix sends the marker and `Carlos-Purge`.
4. Check a repeat view is `Carlos-Cache: hit` with no wake, and a
   publish clears the homepage.
