# Inference gateway, plan 1: the gateway core, no platform

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build `internal/inference` as a library that runs in tests with
no platform around it. It covers the OpenAI-compatible model plane, the
`/carlos/v1/` management plane with grants and task tokens, admission,
hold and settle, cut-and-drain-to-end, the sweeper and startup recovery.
It is driven by an injected `StaticAuthority`, a SQLite store and an
`httptest` vendor fake.

**Architecture:** There are five packages. `creds` formats and hashes
credentials. `wire` is the strict §2.2 parser, the §2.3 envelope and the
SSE and JSON rewriting. `vendor` is the vendor interface, the plain-HTTP
adapter and `vendortest`. `store` is the single-writer SQLite ledger with
the restore gate. The root package holds the `Server`.

Each model-plane request has two goroutines. **The handler** owns the
client stream through one downstream writer, which enforces the request's
deadline before every write. **A pump** owns the vendor stream and the
settlement: it survives a cut, reads the vendor to the end, and settles
through one path. Each open grant has one in-memory gate (§4.2), whose
mutex admission, mint, renew and revoke all take. **One `flight` object
owns each request's slots, hold, registration and deadline** from
registration to the handler's end ("The request lifecycle", below).

**Tech Stack:** Go 1.26; `modernc.org/sqlite` v1.55.0 (`go.mod:35`); `net/http`, `httptest`.

**Spec:** `docs/superpowers/specs/2026-09-21-platform-inference-design.md`,
revision 8 (approved 2026-11-30). §N below are the spec's. Paul's rulings
(§15, §16) are not reopened. Cross-plan interfaces:
`docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md` ("the
interfaces note"). This is spec §18.2 item 1, **Fable-tier** (§18.1).

**Out of scope:** the signed-object reader, lease, fold loop and heartbeat
writer (plan 2); `carlos inference serve`, the units, `restore confirm`
wiring and the key-file watch (plan 3); the console (plan 4); meters and
day objects (plan 5).

## Global Constraints

- **Credentials** (§4.1, §4.2): app key
  `cik1.<account>.<app>.<generation 16 hex>.<secret 43 base64url>`; task
  token `cit1.<grant 16 hex>.<secret 43 base64url>`; secrets are 32 random
  bytes, stored only as hex SHA-256, compared in constant time; account
  and app checked with `controlname.ValidAccount`/`ValidApp`
  (`launchctx/controlname/names.go:10-11`, neither allows a dot).
- **Statuses** are §2.3's table and nothing else: `invalid_request_error`,
  `invalid_api_key`, `token_expired`, `insufficient_balance`,
  `spend_cap_reached`, `permission_denied`, `model_not_found`,
  `not_found`, `grant_closed`, `request_too_large`, `rate_limit_exceeded`,
  `vendor_error`, `service_unavailable`. Every refusal is
  `{"error":{"message","type","code","param"}}`. No path answers 3xx,
  ever (§3).
- **Limits** (§4.2, §8.3, §8.6; the `Config` defaults when zero): body
  4 MiB → 413; account in-flight 32; grant `max_inflight` default 2, at
  most 16; 20 mints/s per app and 2,000 open grants per app → 429; first
  byte 60 s; idle gap 120 s; maximum stream 20 min; hold TTL 30 min;
  SIGTERM drain 30 s (§5.4).
- **Grants** (§4.2): `cap` required, a decimal string in the account's
  currency; labels at most 64 bytes of `[A-Za-z0-9._:-]`, kept 90 days
  then nulled; `models` defaults to every alias; `expires_in` at most and
  by default 86,400 s; `token_ttl` at most and by default 900 s; at most
  two live tokens, a third mint retires the oldest; a token never outlives
  its grant; usage spans at most 35 days.
- **The request deadline** is the earliest of the admitting token's
  expiry, its retirement, the grant's revocation or deadline, and start
  + 20 min (§4.2). One place enforces it: the downstream writer, before
  every write.
- **Money** is `int64` micro-units, never float (§8.2). Hold =
  `ceil((est_input × input + max_output × output) / 1e6)`, `est_input =
  ceil(body bytes / 4)` (§8.3). Settlement charges the vendor's figures,
  completion tokens including reasoning (§8.4). A charge may overdraw by
  the estimate error; no zero floor is claimed.
- **Settlement** is first-wins by request id through one `settle`
  (§8.4, §8.6). At the hold: `no_usage`, `restart`, `sweep`,
  `max_stream`, `idle`, `exit`, `vendor_error`. Released (charge 0):
  `vendor_refused`, `restart_release`, `sweep_release`. `usage` charges
  the vendor's figures.
- **No log line carries a body byte, a label, an error `param` or a vendor
  response body** (§17). Logs carry request id, account, app, grant id,
  status, code and reason only.
- **Provider boundary** (§11): nothing under `internal/inference` imports
  a cloud SDK, nor `internal/release` (the `release-importers` ratchet
  total, `.amadan/code-health.tsv:2223`); use `internal/controlname`.
- **Go rules** (AGENTS.md "Writing Go here"): ctx passed on; the vendor
  request's context is the server's lifetime context, with a comment
  saying why it is not the client's; `errors.Is`/`errors.As`; tests wait
  on seams (hooks, the fake clock, the fake's `Finished`), never
  `time.Sleep`; no function over 300 lines, no file over 3,000;
  `make code-health` before pushing.
- **Verification budget:** targeted `-run` on touched packages;
  `-count=1` once, plus one `-race` run on tasks with concurrency;
  mutation checks only on refusal, security, termination and lifecycle
  paths, about 10 per task, each reverted; CI runs the full suite;
  `GOCACHE` at its default; scratch in `t.TempDir()`.
- **Secrets in tests** are minted at run time; a literal a test needs is
  allowed by exact value in `.gitleaks.toml`.
- **Commits:** subject under 80 characters, a body, trailer
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`; stage by
  path. Dev only: no AWS, no production change.

## Review Focus

1. **Revocation's 200 against a write in progress.** A slow client is
   blocked mid-write when `DELETE` runs: the 200 arrives within the
   per-write deadline, and after it the connection receives no further
   byte. `TestRevokeNoByteAfterAck`, Task 12.
2. **A stream outlives no token.** Token A admits a stream; token B is
   minted and stays live; the stream is cut at A's expiry, and with the
   deadline timer disabled the writer alone still refuses the next write.
   `TestTokenExpiryCutsStream`, `TestWriterRefusesAfterDeadline`, Task 12.
3. **A cut between the last content chunk and the usage chunk** settles
   `usage` on the vendor's figures, never the hold or bytes/4.
   `TestCutBeforeUsageChunkChargesActual`, Task 12.
4. **A settlement whose commit fails:** the hold stays in `available`, the
   sweeper skips it, the retry charges the vendor's figures, and a restart
   with it still queued charges at the hold (`restart`).
   `TestSettlementQueueRetries` (Task 11),
   `TestRestartWithQueuedSettlement` (Task 13).
5. **Credits once by id across a gateway restore:** restore a copy taken
   before two of four entries applied, replay all four, and exactly the
   missing two apply; a wrong-currency entry is refused once and never
   retried. `TestApplyCreditAfterRestore`,
   `TestApplyCreditWrongCurrencyRefusedOnce`, Task 3.
6. **The request lifecycle:** every slot released exactly once, every
   unfinished response cuttable, no registration escaping a cut.
   `TestFlightLifecycle`, rows L1-L15 (Tasks 11-13).

## Spec readings this plan decides

The spec leaves these open. Each is named so a reviewer can disagree in
one place.

1. **Admission order (§8.3).** The alias is in the body, so step 1 splits
   around the parse: bearer (401/403) → 413 → parse 400 → alias 404 and
   alias-dependent 400s → under the grant mutex: token live, grant open,
   parent live, alias allowed (403), account slot then grant slot (429),
   registration → hold (402) → dial. Both of the spec's orders hold:
   account before grant, registration under the gate. For both
   credentials the last authority check and the registration are one
   critical section against `CutWhere` ("The request lifecycle").
2. **"First byte"** is the vendor's 2xx headers, committed to
   `holds.first_byte` before any byte is relayed, **as a barrier**:
   `MarkFirstByte` is tried three times (0, 100, 200 ms); if all fail
   the client gets 503 `Retry-After: 5` and no vendor byte, and the pump
   reads the vendor to the end and settles `usage`. A crash first
   recovers as `restart_release`, correctly: nothing was delivered. The
   60 s limit applies to streaming; a non-streaming request is bounded by
   the 20-minute maximum only, since vendors send its headers when it
   completes.
3. **Vendor non-2xx before the first byte:** 400 or 422 becomes our 400
   (with the vendor's `param` if it names a top-level field); anything
   else becomes 503 with `Retry-After` (the vendor's, or 5). Both release.
   A vendor body is never forwarded or logged.
4. **The idle gap after the first byte** cuts, cancels upstream and
   settles at the hold (`idle`): a stalled vendor has no end to read to.
5. **A vendor failure after the first byte** settles at the hold
   (`vendor_error`), since it ended without usage. Streams get the
   in-stream error event; non-streaming gets 502.
6. **A cut sends nothing:** it aborts the connection with
   `http.ErrAbortHandler`, headers sent or not (precedent
   `internal/edge/demo_traffic.go:557`). The in-stream error event is for
   vendor failures only.
7. **Each downstream write and flush has the write deadline
   `min(request deadline, now + 10 s)`**
   (`http.ResponseController.SetWriteDeadline`), so a write in progress
   never outlives the admitting token, and a cut, and so a revocation's
   200, waits at most 10 s for it. If setting the deadline fails (for
   example `http.ErrNotSupported`), the write is refused: no write without
   a deadline.
8. **A revocation whose commit fails still cuts** before its 503; the
   tombstone already refuses everything, so cutting loses nothing.
9. **Grant `DELETE` and `GET` work while `Authority.Serving()` errors**,
   checking the app key against the last map held: revocation only makes
   things safer. Every other path answers 503.
10. **Money strings** on the management plane are decimal major units
    with six places (`"12.500000"`). Input: up to six places, no sign or
    exponent, 0.000001 to 1,000,000. Charges and vendor costs round **up**
    to the micro-unit, once per request.
11. **Labels:** keys are exactly `person` and `task`. Labels and `models`
    are nulled 90 days after the grant's **deadline**; the row and totals
    stay. An expired token row is deleted 15 minutes after expiry, so a
    late caller still reads `token_expired` for one token lifetime.
12. **An account with no inference currency** (never credited) sees an
    empty `/v1/models`; a completion is 404 `model_not_found`; a mint is
    402 `insufficient_balance` with `available` `"0"`.
13. **Mints per second** count grant creations and renewals together.
14. **Usage dates** `from`/`to` are required `YYYY-MM-DD`, inclusive, at
    most 35 days; `group_by` defaults to `grant`; app-key settlements
    group under `""`.
15. **Restore detection (R2, R13, Task 2):** a database without a
    matching non-replicated sidecar, or behind its `seq`, was restored,
    copied or rolled back: `Open` sets `restore_pending`. Undetected: a
    snapshot within 10 s of the last sidecar write (plan 3 states it).
    While set, every store write except
    `ConfirmRestore` returns `ErrRestorePending`, the server serves
    nothing and recovery waits. Plan 3's tooling may also set it.
16. **Drain:** after 30 s, open upstreams are cancelled and settled at the
    hold (`exit`) as stop time allows; the rest is left for `Recover`.
17. **Grant `models`** must each be an alias priced in the account's
    currency at mint, else 400 `models`.
18. **Purging an account's grants** (§4.2) is not built: no signal reaches
    the gateway in increment 1. Listed for the controller.
19. **The Pi fixtures are recorded** from a pinned Pi version (§17) in
    Task 15a, a controller step that needs the operator's approval to
    install Pi. Task 6's hand-written bodies stay as supplemental cases.
    Conformance (G4) is not complete until Task 15a lands.
20. **A flight cut between its hold and the dial is never dialled.** The
    pump checks the cut just before `Send` and settles `vendor_refused`
    (charge 0), the release reason for "the vendor did no work", so the
    closed reason set does not grow.
21. **A client disconnect is a cut** (§8.5's first bullet), seen through
    `r.Context().Done()`. `net/http` cancels it when the connection
    closes once the body has been read, which admission always does
    (`net/http/server.go:2074-2076`, Go 1.26.10).

## The request lifecycle (one owner)

Round 1's P1-1 to P1-6 were one fault: nothing owned a request's
resources from admission to the end of its handler. **The invariant:**
every model-plane request is one `flight` (`flight.go`, Task 10). From
registration until its handler returns it is in the server's registry, so
every cut finds it. Each resource it takes has exactly one release, and
only the methods below take or release one. No byte reaches the client
after the flight's deadline or its cut.

```go
type flight struct {
    id string; parent Parent; key creds.AppKey  // key: the app key that authenticated, zero for a token
    gate *gate; tokenHash string                // a task token's; nil and "" for an app key
    deadline time.Time                          // fixed at registration: min(token expiry, grant deadline, start+MaxStream); app key start+MaxStream
    dw *downstream                              // every byte after registration, error envelopes included
    cutCh, done chan struct{}                   // closed once, by cut and by finish
    held atomic.Bool                            // the hold committed: the account slot is now settlement's
}
type readiness int // starting → recovering → ready → draining; also starting/recovering → draining; never backwards except a failed recovery, recovering → starting; draining is terminal
type registry struct{ mu sync.Mutex; flights map[*flight]struct{}; state readiness } // state changes only under mu
type slots struct{ mu sync.Mutex; taken map[string]int; owner map[string]string } // account slots, keyed by request id
func (c *slots) take(id, account string, max int) bool
func (c *slots) give(id string) // frees id's slot if it holds one; a repeat is a no-op
```

| Transition | Called by | Takes | Releases |
|---|---|---|---|
| `s.register(f, alias)` | handler, after the parse | under `g.mu` (token) then `reg.mu`: revalidate, account slot, grant slot, registry entry | on any refusal, whatever it took, before unlocking |
| `s.hold(ctx, f, h)` | handler, unless cut | the hold row; on commit `held`, and the request joins `s.pumps` | nothing |
| `f.cut(reason)` | revoke, retirement, the deadline timer, `CutWhere`, sweeper, idle, max stream, client gone | closes `cutCh`; takes `dw.mu` and marks it cut | nothing |
| `s.finish(f)` | the handler's one `defer`, on return or abort | | `f.cut`; registry entry and grant slot; `slots.give(id)` unless `held`; closes `done` |
| `s.settle(ctx, o)` | pump, `recoverOnce`, sweeper, `Drain`, queue retry | | on commit `slots.give(id)` and the `s.pumps` entry |

**Revalidation** in `register`, under `reg.mu`: `reg.state == ready`;
`Serving()` nil; for an app key, `AppCredential(account, app,
generation)` still present with the same hash, and `ParentLive`; for a
token, the token still live, the gate open, `now < g.Deadline`,
`ParentLive` and the alias allowed. `CutWhere` and `Drain` take `reg.mu`
only to snapshot the registry (`Drain` also sets `draining`), then cut
outside it. Plan 2's `tick` publishes the new view before calling
`CutWhere`, and its `Authority` reads are lock-free (plan 2, "tick"). So
a registration either finishes before the walk and is cut by it, or
starts after it and sees the new view. Lock order: `g.mu`, then
`reg.mu`, then `slots.mu`; `dw.mu` is never taken while holding any of
them.

**Readiness (round 2, P1).** The invariant: **recovery's steps run
only in `recovering`, with no flight registered, and complete before
any admission.** One function enforces it, `s.recoverOnce(ctx)` (Task
13), which `Recover`, `ConfirmRestore` and a `starting` sweeper tick
call; nothing else calls `OpenHolds`. It holds `s.recoverMu` throughout
and: under `reg.mu`, state not `starting` → nil; restore flag set → nil;
else `recovering`, asserting `len(reg.flights) == 0`; the steps; under
`reg.mu`, `recovering` → `ready` (a `Drain` meanwhile leaves
`draining`). A failed step, under `reg.mu`, sets `starting` only from
`recovering` (a `Drain` meanwhile leaves `draining`; R3 P1-2) and returns
the error; a retry is safe (no flight, first-wins). `register` admits only in
`ready`, which never goes back, so recovery never sees a live hold.

**Waiting.** The handler selects on: a pump event (written through
`dw`), `cutCh`, the deadline timer (which calls `cut`), the pump's
result, and `r.Context().Done()` (which calls `cut("client")`). A cut
aborts with `http.ErrAbortHandler`; a client gone returns. The pump sends
with `select { case events <- ev: case <-f.done: }` and, once `done` is
closed, sends nothing more and reads the vendor to the end.

**One table tests it.** `TestFlightLifecycle` (`flight_test.go`): each
row pauses a request at a hook, injects an event, checks the row's
outcome, then checks quiescence: registry empty, `slots` zero for every
account, every gate's flights empty, no hold row, `s.pumps` and the queue
empty. Bytes are per row (R3 P2-3): a refusal row (L1, L3, L4, L7, L9)
asserts its responses exactly as the row codes them, no vendor byte in a
refusal; every other row asserts the client's raw-connection byte counter
unchanged from its cut's return (L10-L11: from the client's cancel). The
task that builds a pause point adds its rows.

| Row | Pause | Event | Outcome | Task |
|---|---|---|---|---|
| L1 | `afterAuth`, app key, half the body sent through a pipe | `RemoveApp`; `CutWhere` returns; the rest sent | 401, the fake records nothing | 11 |
| L2 | `afterRevalidate` (inside `reg.mu`), app key; then `beforeSend` | `RemoveApp`; `CutWhere` started (it blocks); pause released; held at `beforeSend` until `CutWhere` returns, then released (R3 P2-4) | `CutWhere` returns 1; aborted, nothing dialled | 11 |
| L3 | `beforeRegister` | `SetServing(lapsed)`; `CutWhere(all)` | 503, nothing dialled | 11 |
| L4 | `beforeRegister`, token | `DELETE` to 200 | 401, nothing dialled | 11 |
| L5 | `beforeOpenHold` (after the `cutCh` check), token | `DELETE` to 200; pause released | `ledger.OpenHold` was called and refused `grant_revoked`; no hold and no settlement row; no byte | 11 |
| L6 | `beforeSend` | `CutWhere` | aborted, never dialled, `vendor_refused` charge 0 | 11 |
| L7 | none: 40 each of grant slot 429, 402 balance (a hold over `available`), 402 cap (a small-cap grant), `OpenHold` fault, missing vendor; `AccountInflight` 2, one request gated | after each, an ordinary small request | each refusal as coded; each ordinary request 200 | 11 |
| L8 | `afterSettle`, non-streaming app key | `RemoveApp`; `CutWhere` | `usage` settlement stands; aborted with no body byte | 11 |
| L9 | `MarkFirstByte` failing every try; pump paused at `beforeSettle` | server dropped; new server; `Recover` | 503 with no vendor byte; recovered `restart_release` | 11, 13 |
| L10 | fake gated before headers | client cancels its request | a second request on the `max_inflight: 1` grant reaches the fake before the gate opens; then `usage` | 12 |
| L11 | fake gated after chunk 2 | the same | the same | 12 |
| L12 | client reader paused, a write blocked, 300 ms of token life left | fake clock past the token's expiry | the blocked write and the cut return within 2 s, not `writeTimeout`; `usage` | 12 |
| L13 | client reader paused, a write blocked | `DELETE` | 200 within `writeTimeout` (Review Focus 1) | 12 |
| L14 | stream after chunk 2 | `CutWhere` | aborted, `usage` | 13 |
| L15 | stream gated | `Drain` past `DrainFor` | `exit` at the hold | 13 |

Defects caught: L1, L3 no revalidation; L2 an insert outside `reg.mu`;
L5 `OpenHold` without its revoked check (a `vendor_refused` row
appears); L6 a dial after a cut; L7 a slot never given (two slots: the
first leak refuses the next request); L8 deregistering at settle; L9
relaying after a failed `MarkFirstByte`; L10-L11 ignoring
`r.Context()`; L12 a deadline of `now + writeTimeout`.

---

## File structure

| File | Responsibility |
|---|---|
| `internal/inference/creds/creds.go` (new) | Credential formats, `Hash`, `Equal` |
| `internal/inference/store/store.go` (new) | `Open`, schema, pragmas, the one write gate, restore marker and flag |
| `internal/inference/store/money.go` (new) | `Micro`, `ParseDecimal`, `Decimal`, `HoldAmount`, `Charge` |
| `internal/inference/store/accounts.go` (new) | Currencies, credits once by id, seen revision, heartbeat and restore facts |
| `internal/inference/store/holds.go` (new) | Holds, settlements, expired and open holds |
| `internal/inference/store/grants.go` (new) | Grants, tokens, usage, label retention, sweep |
| `internal/inference/wire/parse.go`, `message.go` (new) | The strict §2.2 parser |
| `internal/inference/wire/errors.go` (new) | §2.3 envelope, status table, in-stream error |
| `internal/inference/wire/upstream.go`, `sse.go` (new) | Upstream body, SSE reader, rewriting, usage |
| `internal/inference/vendor/vendor.go`, `http.go` (new) | `Vendor`, the HTTP adapter |
| `internal/inference/vendortest/fake.go` (new) | Scripted `httptest` vendor |
| `internal/inference/inference.go`, `static.go` (new) | Shared types, `Authority`, `Config`, defaults; `StaticAuthority` |
| `internal/inference/server.go` (new) | `NewServer`, `Handler`, routing, auth, readiness, models |
| `internal/inference/gate.go`, `grants.go` (new) | Per-grant gate and flights; management plane, mint limiter |
| `internal/inference/flight.go` (new) | The request lifecycle: `flight`, `registry`, `slots`, `register`, `finish` |
| `internal/inference/admit.go`, `relay.go`, `downstream.go` (new) | Admission, hold, pump and relay, downstream writer |
| `internal/inference/settle.go`, `lifecycle.go`, `usage.go` (new) | One settle path and queue; `Recover`, sweeper, `Drain`, `CutWhere`; usage endpoint |
| `internal/inference/testdata/pi/` (new) | Pi fixtures, `refused/`, `expect.tsv`, `PROVENANCE`; `recorded/` (Task 15a) |
| `*_test.go` beside each (new) | Including `flight_test.go`, `conformance_test.go`, `properties_test.go`, `pirecord_test.go`, `wire/approved_copy_test.go` |
| `AGENTS.md` | Second exception to "A credential never mints a credential" (Task 10); 70-race package list (Task 16) |
| `.amadan/test-gate.sh`, `.amadan/ci.d/70-race` | `./internal/inference` joins `RACE_SPLIT` (Task 16) |
| `docs/superpowers/notes/inference-gateway-copy.md` (new) | Approved error messages (Task 0) |

---

### Task 0: Error-message copy (controller, no subagent)

The envelope's `message` strings are read by developers and agents.

- [ ] **Step 1:** Draft one message per §2.3 row, plus the 400 variants
  (unknown field; refused field, one per §2.2 refused group; empty
  assistant message; over the input cap; over the token cap;
  `reasoning_effort` refused; `max_tokens` disagreeing), the
  management-plane 400s (cap, labels, models, `max_inflight`,
  `expires_in`, `token_ttl`, `from`/`to`/`group_by`) and the in-stream
  `vendor_error` message. Templates name the field through `%s` only. No
  em dashes.
- [ ] **Step 2:** Luna copy review (`codex exec -m gpt-6-luna ...`).
  Record the approved strings in
  `docs/superpowers/notes/inference-gateway-copy.md`. Tasks 6, 9, 10, 11
  and 14 use them verbatim; `wire/approved_copy_test.go` pins them.
- [ ] **Step 3:** Commit `inference: approved error-message copy`.

### Task 1: Credentials (Sonnet)

**Files:** Create `internal/inference/creds/creds.go`, `creds_test.go`.

**Interfaces — Consumes:** `internal/controlname`. **Produces** (the
interfaces note, plus `NewGrantID`):

```go
type AppKey struct{ Account, App, Generation, Secret string }
func NewAppKey(account, app string) (token string, k AppKey, hashHex string, err error)
func ParseAppKey(token string) (AppKey, error)
type TaskToken struct{ Grant, Secret string }
func NewTaskToken(grant string) (token string, hashHex string, err error)
func ParseTaskToken(token string) (TaskToken, error)
func NewGrantID() (string, error)        // 16 hex, crypto/rand
func Hash(secret string) string          // hex sha256
func Equal(hashHex, secret string) bool  // subtle.ConstantTimeCompare(Hash(secret), hashHex)
var ErrMalformed = errors.New("inference: malformed credential")
```

Follow `internal/doorkey/doorkey.go:93-120`: exactly five (or three)
dot-separated parts, each matched by its own regex.

- [ ] **Step 1: Failing tests:** `TestAppKeyRoundTrip` (mint, parse,
  `Equal(hash, k.Secret)`); `TestAppKeyShape` (matches
  `^cik1\.[a-z]{3,16}\.[a-z][a-z0-9-]{0,31}\.[0-9a-f]{16}\.[A-Za-z0-9_-]{43}$`);
  `TestParseAppKeyRefuses` (wrong scheme, a `cit1` token, four or six
  parts, upper case, 15-hex generation, 42-char secret, trailing newline:
  each `ErrMalformed`); `TestTaskTokenRoundTrip`,
  `TestParseTaskTokenRefuses` (same cases); `TestHashVector`
  (`Hash("abc")` is the known digest); `TestEqual` (match true; one byte
  changed, wrong length, upper-case hex, empty: false); `TestMintsDiffer`
  (1,000 mints, no repeat); `TestNewAppKeyRefusesBadNames`.
- [ ] **Step 2: Run** `go test ./internal/inference/creds -count=1`: FAIL (compile).
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS.
- [ ] **Step 5: Mutation checks:** `Equal` comparing to the shorter
  length; `ParseAppKey` accepting six parts. Both must fail a test.
- [ ] **Step 6: Commit** `inference: app-key and task-token formats`.

### Task 2: The store, money and the restore gate (Opus; per-task Astra review: billing, production storage; Fable second review)

**Files:** Create `internal/inference/store/store.go`, `money.go`,
`store_test.go`, `money_test.go`.

**Interfaces — Produces:**

```go
type Micro int64
const MaxAmount Micro = 1_000_000_000_000           // 1,000,000 major units
var ErrAmount = errors.New("inference: not an amount")
func ParseDecimal(s string) (Micro, error)          // <= 6 places; no sign, exponent or space; 0 < m <= MaxAmount
func (m Micro) Decimal() string                     // six places; "-" when negative
func ParseMicro(s string) (Micro, error)            // R3, plan 4: as ParseDecimal, but an optional leading "-" and 0 allowed; |m| <= MaxAmount
func FormatMicro(m Micro) string                    // R3, plan 4: m.Decimal()
type Balance struct{ Currency string; Available Micro }

type Store struct{ /* db, path */ }
type OpenOptions struct{ NewIsPending bool }        // R2: a database Open creates starts restore-pending (plan 3's serve)
func Open(ctx context.Context, path string, opt OpenOptions) (*Store, error)
func (s *Store) Close() error
var ErrRestorePending = errors.New("inference store: restored database awaits restore confirm")
var ErrNewerSchema = errors.New("inference store: database written by a newer gateway")
func (s *Store) RestorePending(ctx context.Context) (bool, error)
func (s *Store) SetRestorePending(ctx context.Context) error
func (s *Store) ConfirmRestore(ctx context.Context) error // clears the flag, rotates the marker, rewrites the sidecar
func Check(ctx context.Context, path string) (pending bool, err error) // read-only; controller request for plan 3's replicator
func (s *Store) write(ctx context.Context, op string, fn func(*sql.Tx) error) error // THE write gate
```

`Open`: create the file 0600 if absent before `sql.Open` (SQLite gives
`-wal`/`-shm` the main file's mode); DSN `_txlock=immediate` with pragmas
`busy_timeout(5000)` first, then `journal_mode(WAL)`, `synchronous(FULL)`
(money), `foreign_keys(1)`; `SetMaxOpenConns(1)` (patterns:
`internal/team/store.go:85-90`, `internal/console/store.go:118-130`);
`user_version` 1 on create, higher is `ErrNewerSchema`. All §8.2 tables
are created here:

- `meta(key, value)`: `home`, `restore_pending`, `write_seq`; `seen(id=1, revision)`;
  `accounts(account PK, currency, balance)`;
  `credits_applied(id PK, account, currency, amount, applied_at, refused)`.
- `holds(request_id PK, account, app, grant_id NULL, alias, vendor,
  vendor_model, currency, amount, est_input_tokens, max_output_tokens,
  price_version, price_input, price_cached_input, price_output,
  vendor_prices_version, vendor_input, vendor_cached_input, vendor_output,
  first_byte, first_byte_at, opened_at, expires_at)`, indexed on
  `expires_at`, `account`, `grant_id`.
- `settlements(request_id PK, account, app, grant_id, alias, vendor,
  vendor_model, vendor_request_id, currency, input_tokens,
  cached_input_tokens, output_tokens, reasoning_tokens, est_input_tokens,
  max_output_tokens, the eight price-snapshot columns, hold, charge,
  vendor_cost_usd, reason, opened_at, first_byte_at, settled_at)`, indexed
  on `(account, app, settled_at)` and `grant_id`. Plan 5 builds meters and
  day objects from this table alone.
- `grants(id PK, account, app, incarnation, label_person, label_task,
  models, cap, spent, max_inflight, deadline, created_at, revoked_at,
  box)`; `grant_tokens(grant_id, hash PK, expires_at, created_at)`.

Home marker (R2, R13): a new database gets a random 16-hex `meta.home`,
`write_seq` 0, and the sidecar `<path>.home` (0600),
`{"marker":"<16 hex>","seq":<n>}`, written by temp file, fsync, rename,
directory fsync. `Open` sets `restore_pending=1`, leaving the sidecar
alone, when the sidecar is absent or unreadable, its marker differs, or
`meta.write_seq` is below its `seq` (a same-box rollback); a higher
`write_seq` is normal. With `NewIsPending`, a database `Open` creates
starts pending too. **`write` bumps `write_seq` inside the transaction
it commits**, so every money or grant commit bumps it. After a commit
`write` rewrites the sidecar if 10 s have passed since the last rewrite,
else arms one `AfterFunc` for the rest; `Close` stops it and rewrites
(interval and clock are unexported test seams).
**The gate is enforced in one place:** every mutating method
runs through `write`, which reads the flag inside its own transaction;
only `ConfirmRestore` and `SetRestorePending` skip the check (same
transaction helper). While the flag is set nothing rewrites the sidecar,
the timer and `Close` included; `ConfirmRestore` clears it and writes
`{new marker, write_seq}` at once.

**`Check`** (controller request, for plan 3's replicator process) answers
what `Open` would decide without changing anything: pending when the flag
is already set, or by the three R13 rules. It opens
`file:<path>?mode=ro` (not `immutable`, so it sees the WAL), never
creates the file (a missing database is an error), and writes neither
the flag, the sidecar nor `write_seq`.

- [ ] **Step 1: Failing tests:** `TestOpenCreatesPrivateFiles` (database
  and sidecar 0600); `TestFreshDatabaseNotPending`;
  `TestReopenSameHomeNotPending`; `TestCopiedDatabaseIsPending` (close,
  copy the `.db` alone elsewhere, open: pending);
  `TestMismatchedSidecarIsPending`; `TestSameBoxRollbackIsPending` (R13:
  write, close, copy the `.db` aside; reopen, write, close; put the copy
  back beside the newer sidecar; open: pending, though the marker
  matches); `TestSidecarSeqLagsAtMostInterval` (fake clock: commits at
  0 s and 1 s; the sidecar seq is the first until the timer fires at
  10 s, then the second; `Close` writes the latest);
  `TestWriteSeqInSameTx` (a `write` whose function fails leaves
  `write_seq` unchanged; every mutating method in the gate table bumps
  it); `TestNewerSeqNotPending` (a crash after a commit, before the
  sidecar write: not pending); `TestPendingNeverRewritesSidecar`;
  `TestCheckReadOnly` (a live `Store` with committed writes: `Check` is
  false and the database and sidecar bytes are unchanged; after the
  rollback and marker cases above it is true and still writes nothing;
  a missing path errors and creates no file);
  `TestNewIsPendingOnCreateOnly` (a
  database created with it is pending, also after a reopen; an existing
  confirmed one ignores it); `TestConfirmRestoreClears` (flag
  cleared, marker rotated, reopen not pending, a second copy of the
  pre-confirm file pending again); `TestSetRestorePendingIdempotent`;
  `TestNewerSchemaRefused`; `TestSynchronousFull` (pragma read back);
  `TestEveryWriteChecksRestoreGate` (a table of every exported mutating
  method, extended by Tasks 3-5: with the flag set each returns
  `ErrRestorePending` and the database bytes are unchanged);
  `TestWritesGoThroughOneGate` (`go/parser`: nothing but `write` and
  `Open` calls `BeginTx`/`ExecContext`/`Exec` on the `*sql.DB`);
  `TestParseDecimal` (accepts `"1"`, `"0.000001"`, `"12.5"`, `"1000000"`;
  refuses `"0"`, `"-1"`, `"1e3"`, `" 1"`, `"1.0000001"`,
  `"1000000.000001"`, `""`, `"."`, `"1."`); `TestDecimalFormat`
  (`12_500_000` → `"12.500000"`, `-1` → `"-0.000001"`); `TestParseMicro`
  (accepts `"0"`, `"-1.5"`, `"1000000"`; refuses `"+1"`, `"--1"`, `"1e3"`,
  `"1.0000001"`, `"-1000000.000001"`; `FormatMicro` equals `Decimal`).
- [ ] **Step 2: Run** `go test ./internal/inference/store -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS.
- [ ] **Step 5: Mutation checks** (9): `write` skipping the flag; the flag
  read outside the transaction; a missing sidecar treated as fresh;
  `ConfirmRestore` not rotating; `synchronous(NORMAL)`; seven places
  accepted; `Open` ignoring a lower `write_seq`; the seq bumped after
  the commit; `Check` opening read-write.
- [ ] **Step 6: Commit** `inference: the gateway store, money and the restore gate`.

### Task 3: Currencies, credits once by id, the seen revision (Opus; per-task Astra review: billing; Fable second review)

**Files:** Create `internal/inference/store/accounts.go`, `accounts_test.go`.

**Interfaces — Consumes:** Task 2. **Produces** (the interfaces note, plus
the additions below):

```go
var ErrCurrencyMismatch = errors.New("inference store: account currency is fixed")
var ErrRevisionRollback = errors.New("inference store: authority revision lower than seen")
const RefusedCurrency = "currency"
var Currencies = []string{"usd", "eur", "gbp"}
type CreditEntry struct{ ID, Account, Currency string; Amount Micro; At time.Time }
func (s *Store) EnsureAccountCurrency(ctx context.Context, account, currency string) error
func (s *Store) ApplyCredit(ctx context.Context, e CreditEntry) (applied bool, refused string, err error)
func (s *Store) Currency(ctx context.Context, account string) (string, bool, error)
func (s *Store) Available(ctx context.Context, account string) (Balance, bool, error) // balance - sum(open holds)
func (s *Store) SeenRevision(ctx context.Context) (uint64, error)
func (s *Store) RecordRevision(ctx context.Context, rev uint64) error
```

`ApplyCredit` is one transaction (§8.8): a present id returns
`(false, <stored refused>, nil)`; an absent account row is created with
the entry's currency; a different currency inserts the id with
`refused="currency"` and leaves the balance; otherwise insert the id and
add the signed amount. Nothing is computed from totals. An id that is
not 32 lower-case hex, or a currency outside `Currencies`, is an error
and records nothing.

**R14, a currency mismatch is durable.** `EnsureAccountCurrency` on an
account already in another currency returns
`fmt.Errorf("%w: ...", ErrCurrencyMismatch)` and never changes the row.
`ApplyCredit`'s mismatch is the `refused="currency"` row above: recorded
once, `(false, "currency", nil)` on that call and on every replay, the
balance untouched. Plan 2's fold relies on both: after the mismatch it
still calls `ApplyCredit`, so the refusal is stored and reaches the
heartbeat's `CreditsRefused`.

- [ ] **Step 1: Failing tests:** `TestEnsureAccountCurrencyImmutable`
  (same again nil; different: `errors.Is(err, ErrCurrencyMismatch)` on
  the wrapped error, `err != ErrCurrencyMismatch`, row unchanged);
  `TestMismatchThenCreditRefusedDurably` (R14, plan 2's fold sequence:
  a `eur` account; `EnsureAccountCurrency(gbp)` is the mismatch;
  `ApplyCredit` of a `gbp` entry is `(false, "currency", nil)`; a reopen
  and a replay return the same; the balance is unchanged; Task 5's
  `TestHeartbeatFacts` covers `CreditsRefused`);
  `TestEnsureAccountCurrencyRefusesUnknown` (`"jpy"`, `"EUR"`);
  `TestApplyCreditOnceByID` (three times, balance once, calls two and
  three `applied=false`); `TestApplyCreditNegative` (a correction below
  0); `TestApplyCreditCreatesAccount`;
  `TestApplyCreditWrongCurrencyRefusedOnce` (Review Focus 5: a `gbp`
  entry on a `eur` account returns `(false, "currency")`, balance
  unchanged; a replay returns the same and still does not apply);
  `TestApplyCreditAfterRestore` (Review Focus 5: apply A, B; close; copy
  database and sidecar aside; apply C, D; restore the copy; replay A-D:
  exactly C and D apply, balance is the sum of A-D once);
  `TestApplyCreditAcrossReopen`; `TestRecordRevisionRefusesRollback` (5,
  then 4 is `ErrRevisionRollback`, 5 and 6 nil, also across a reopen);
  `TestAvailableSubtractsOpenHolds` (a hold row from a test helper);
  restore-gate rows for `EnsureAccountCurrency`, `ApplyCredit`,
  `RecordRevision`.
- [ ] **Step 2: Run** `go test ./internal/inference/store -run 'Currency|Credit|Revision|Available|RestoreGate' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS.
- [ ] **Step 5: Mutation checks** (7): the id check removed; a refused
  entry retried on replay; the currency check skipped; a rollback
  accepted; the amount added outside the id's transaction; `Available`
  ignoring holds; `EnsureAccountCurrency` overwriting the currency.
- [ ] **Step 6: Commit** `inference: currencies and credits applied once by id`.

### Task 4: Holds and settlements (Opus; per-task Astra review: billing, production storage; Fable second review)

**Files:** Create `internal/inference/store/holds.go`, `holds_test.go`;
add `HoldAmount` and `Charge` to `money.go`.

**Interfaces — Consumes:** Tasks 2, 3. **Produces:**

```go
type PriceSnapshot struct {
    Version string; Input, CachedInput, Output Micro                          // sell, per 1M, account currency
    VendorVersion string; VendorInput, VendorCachedInput, VendorOutput Micro // USD per 1M
}
func HoldAmount(estInput, maxOutput int64, p PriceSnapshot) (Micro, error) // ceil; overflow-checked (math/bits)
type Usage struct{ Input, CachedInput, Output, Reasoning int64 }            // Output includes Reasoning
func Charge(p PriceSnapshot, u Usage) (charge, vendorUSD Micro, err error)  // uncached = max(Input-CachedInput, 0); ceil once each
type Hold struct {
    RequestID, Account, App, Grant, Alias, Vendor, VendorModel, Currency string // Grant "" for an app key
    Amount Micro; EstInputTokens, MaxOutputTokens int64; Price PriceSnapshot; OpenedAt, ExpiresAt time.Time
}
type Refusal struct{ Code string; Remaining Micro; Currency string } // insufficient_balance | spend_cap_reached | grant_revoked
func (s *Store) OpenHold(ctx context.Context, h Hold) error          // *Refusal via errors.As
func (s *Store) MarkFirstByte(ctx context.Context, requestID string, at time.Time) error
const ( ReasonUsage = "usage"; ReasonNoUsage = "no_usage"; ReasonRestart = "restart"; ReasonSweep = "sweep"
        ReasonMaxStream = "max_stream"; ReasonIdle = "idle"; ReasonExit = "exit"; ReasonVendorError = "vendor_error"
        ReasonVendorRefused = "vendor_refused"; ReasonRestartRelease = "restart_release"; ReasonSweepRelease = "sweep_release" )
func AtHold(reason string) bool
type Outcome struct{ RequestID, VendorRequestID, Reason string; Usage *Usage; At time.Time } // Usage only with ReasonUsage
type Settlement struct{ /* every settlements column */ }
var ErrNoHold = errors.New("inference store: no open hold for request")
func (s *Store) Settle(ctx context.Context, o Outcome) (Settlement, bool, error) // first wins
type OpenHold struct{ RequestID string; FirstByte bool; ExpiresAt time.Time }
func (s *Store) OpenHolds(ctx context.Context) ([]OpenHold, error)
func (s *Store) ExpiredHolds(ctx context.Context, now time.Time) ([]OpenHold, error)
```

`OpenHold`, one transaction in §8.3's order: with a grant, `revoked_at IS
NULL` else `grant_revoked`; `balance - sum(account holds) >= amount` else
`insufficient_balance` with that available amount (no account row is 0);
with a grant, `cap - spent - sum(grant holds) >= amount` else
`spend_cap_reached` with the remainder; insert. `Settle`, one transaction:
an existing settlement returns `(row, false, nil)`; no hold is
`ErrNoHold`; the charge is `Charge` for `usage`, the hold amount for
`AtHold` reasons (tokens recorded 0, vendor cost = `Charge` of the
estimate at vendor prices), 0 for release reasons; insert the
settlement, delete the hold, subtract from `accounts.balance`, add to
`grants.spent`.

- [ ] **Step 1: Failing tests:** `TestHoldBoundaryBalance` (available
  equal to the amount accepted; one micro more refused with the right
  `Remaining`); `TestHoldCountsOpenHolds`; `TestHoldRefusesRevokedGrant`;
  `TestHoldSpendCapBoundary`; `TestHoldNoAccountRow`;
  `TestSettleFirstWins` (second is `false`, balance moved once);
  `TestSettleUsageCharge` (1,000 input with 400 cached, 200 output with
  50 reasoning, at 2.5 / 1.25 / 10 per 1M: exactly
  `ceil((600×2_500_000 + 400×1_250_000 + 200×10_000_000) / 1e6)`;
  reasoning not added again; vendor cost on vendor prices);
  `TestSettleAtHoldReasons` (each: charge = hold, tokens 0);
  `TestSettleReleaseReasons` (each: charge 0, hold gone);
  `TestSettleMayOverdraw`; `TestSettleUpdatesGrantSpent`;
  `TestSettleUnknownRequest`; `TestSettlementColumnsForMeters` (every
  §8.2 column read back, `vendor_request_id`, both price versions and the
  three times included); `TestChargeRoundsUp` (1 token at 1 micro/1M is
  1); `TestHoldAmountOverflow` (an error, never a wrap);
  `TestExpiredHolds` (at `expires_at` not expired, one second later
  expired); `TestConcurrentHoldsNeverExceedBalance` (property: 64
  goroutines, random amounts, the accepted sum ≤ balance); restore-gate
  rows for `OpenHold`, `MarkFirstByte`, `Settle`.
- [ ] **Step 2: Run** `go test ./internal/inference/store -run 'Hold|Settle|Charge|RestoreGate' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS; then
  `go test -race ./internal/inference/store -run 'Concurrent' -count=1` once.
- [ ] **Step 5: Mutation checks** (9): the revoked check removed; `>` for
  `>=` on balance or cap; `Settle` not deleting the hold; the conflict
  clause dropped (charges twice); reasoning added to output; floor for
  ceil; `ExpiredHolds` with `<=`; an at-hold reason charging 0; `spent`
  not updated.
- [ ] **Step 6: Commit** `inference: holds and first-wins settlement`.

### Task 5: Grants, tokens, usage, retention, heartbeat facts (Opus; per-task Astra review: security gate, billing; Fable second review)

**Files:** Create `internal/inference/store/grants.go`, `grants_test.go`;
add `HeartbeatFacts`, `RestoreFacts` to `accounts.go`.

**Interfaces — Consumes:** Tasks 2-4. **Produces:**

```go
type Labels struct{ Person, Task string }
type Grant struct {
    ID, Account, App, Incarnation, Box string; Labels Labels; Models []string
    Cap, Spent Micro; MaxInflight int; Deadline, CreatedAt, RevokedAt time.Time // RevokedAt zero: not revoked
}
type Token struct{ Grant, Hash string; ExpiresAt, CreatedAt time.Time }
var ErrOpenGrantLimit = errors.New("inference store: app at its open-grant limit")
func (s *Store) CreateGrant(ctx context.Context, g Grant, first Token, maxOpen int) error // ErrOpenGrantLimit; count and insert in one tx
func (s *Store) AddToken(ctx context.Context, t Token, retireHash string) error // one tx
func (s *Store) RevokeGrant(ctx context.Context, id string, at time.Time) (time.Time, error) // idempotent, keeps the first
type GrantState struct{ Grant Grant; Tokens []Token }
func (s *Store) LiveGrants(ctx context.Context, now time.Time) ([]GrantState, error) // not revoked, deadline > now
func (s *Store) Grant(ctx context.Context, id string) (Grant, Micro /*held*/, bool, error)
type UsageQuery struct{ Account, App string; From, To time.Time; GroupBy string } // person|task|grant; To exclusive
type UsageRow struct{ Key string; Requests, Input, CachedInput, Output int64; Charge Micro }
var ErrUsageWindow = errors.New("inference store: usage window over 35 days")
func (s *Store) Usage(ctx context.Context, q UsageQuery) ([]UsageRow, error) // keys sorted
type SweepCounts struct{ TokensDeleted, LabelsNulled int }
func (s *Store) SweepGrants(ctx context.Context, now time.Time) (SweepCounts, error)
type HeartbeatFacts struct {
    Balances map[string]Balance; CreditsApplied, CreditsRefused map[string][]string // last 90 days
    OpenGrants map[string]int; AtHoldSettlements24h int
}
func (s *Store) HeartbeatFacts(ctx context.Context, now time.Time) (HeartbeatFacts, error)
type RestoreFacts struct{ LastSettlementAt time.Time; Balances map[string]Balance; CreditsApplied map[string][]string; SeenRevision uint64 }
func (s *Store) RestoreFacts(ctx context.Context) (RestoreFacts, error) // every id, not 90 days
```

`CreateGrant` counts the app's open grants (`revoked_at IS NULL AND
deadline > g.CreatedAt`) **inside its `write` transaction**, the single
writer, and refuses at `maxOpen`: the only enforcement of the limit.

- [ ] **Step 1: Failing tests:** `TestCreateGrantWithToken`;
  `TestCreateGrantLimitConcurrent` (round 2, P2: `maxOpen` 3 with 2
  open; 16 goroutines released together by a barrier each call
  `CreateGrant`: exactly one nil, 15 `ErrOpenGrantLimit`, 3 open rows);
  `TestAddTokenRetiresInSameTx` (a failure after the insert leaves the old
  state whole); `TestRevokeGrantIdempotentKeepsFirst`;
  `TestLiveGrantsExcludesRevokedAndExpired`; `TestUsageGroupsByLabel`
  (person, task, grant; app-key rows under `""`; exact sums);
  `TestUsageOnlyCallingApp` (another app in the account and the same app
  name in another account never appear); `TestUsageWindowMax35Days`;
  `TestLabelsNulledAfter90Days` (deadline + 90 days kept, one second more
  nulled; by grant unchanged; by person moves to `""`; `spent` kept);
  `TestTokenRowsDeletedAfterGrace` (expiry + 15 min kept, one second more
  deleted); `TestHeartbeatFacts` (available net of holds; an id applied
  91 days ago absent; a refused id in `CreditsRefused`; revoked and
  expired grants not counted; `AtHoldSettlements24h` counts at-hold
  reasons with charge > 0 inside 24 h and no release reason);
  `TestRestoreFacts`; restore-gate rows for `CreateGrant`, `AddToken`,
  `RevokeGrant`, `SweepGrants`.
- [ ] **Step 2: Run** `go test ./internal/inference/store -run 'Grant|Token|Usage|Labels|Heartbeat|RestoreFacts|RestoreGate' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS.
- [ ] **Step 5: Mutation checks** (7): `Usage` without the app filter;
  the count read in its own transaction before the insert's;
  labels nulled at the deadline; `AddToken` not deleting the retired
  token; `RevokeGrant` overwriting; `LiveGrants` including revoked; the
  heartbeat counting release reasons.
- [ ] **Step 6: Commit** `inference: grants, tokens, usage and label retention`.

### Task 6: The strict parser, the envelope and the Pi fixtures (Opus; per-task Astra review: security gate)

**Files:** Create `internal/inference/wire/parse.go`, `message.go`,
`errors.go`, `parse_test.go`, `errors_test.go`, `approved_copy_test.go`,
and `internal/inference/testdata/pi/` (below).

**Interfaces — Consumes:** Task 0 copy. **Produces:**

```go
type Request struct {
    Model string; Messages []Message
    MaxTokens *int64; MaxTokensParam string // "max_completion_tokens" | "max_tokens" | ""
    Temperature, TopP, PresencePenalty, FrequencyPenalty *float64; Seed *int64; Stop json.RawMessage
    Stream, ClientUsage bool                 // ClientUsage: stream_options.include_usage as the client sent it
    ResponseFormat, ToolChoice json.RawMessage; Tools []Tool; ParallelToolCalls *bool
    ReasoningEffort, PromptCacheKey, PromptCacheRetention string
    BodyBytes int
}
type Message struct {
    Role string; Content *Content            // nil: null or absent
    ToolCalls []ToolCall; ReasoningField, Reasoning string // which of the three spellings, and its text
    ToolCallID, Name string
}
type Content struct{ Text *string; Parts []string } // a string, or text parts
type Tool struct{ Name, Description string; Parameters json.RawMessage; Strict *bool }
type ToolCall struct{ ID, Name, Arguments string }
type FieldError struct{ Param, Message string }
func Parse(body []byte) (*Request, error) // *FieldError via errors.As; never echoes a value

type Error struct{ Status int; Code, Message, Param string; RetryAfter time.Duration; Extra map[string]string }
func (e Error) Type() string // 400/409/413 invalid_request_error, 401 authentication_error, 402 insufficient_quota,
                             // 403 permission_error, 404 not_found_error, 429 rate_limit_error, 502/503 api_error
func WriteError(w http.ResponseWriter, e Error) // param null when ""; Retry-After seconds; Extra inside "error"
func StreamError(e Error) []byte                // "data: {\"error\":{...}}\n\n"
var StatusOf = map[string]int{ /* §2.3's thirteen codes */ }
```

The parse decodes each object level as `map[string]json.RawMessage` and
checks every key against §2.2's three groups; an unknown key is a 400
whose `param` is its path (`messages[2].reasoning_details`,
`tools[0].function.foo`). The upstream body is always re-encoded from
`Request` (Task 7), never forwarded raw, so a duplicate key cannot
smuggle a value. `n: 1` and `store: false` are accepted and dropped.
`max_tokens` is the deprecated spelling; both present and different is
400 `max_tokens`. An assistant `content` may be `null`, `""` or absent
with `tool_calls` or one reasoning field; with neither it is 400
`messages[i].content`; two reasoning fields are 400. `name` is allowed on
tool messages only.

**The fixtures** (`internal/inference/testdata/pi/`): JSON request bodies
hand-written from §2.2's account of Pi's `openai-completions` provider as
§2.2 publishes it. They are supplemental: they cannot catch a mismatch
between §2.2's field list and what Pi really sends, so Task 15a adds
bodies recorded from a pinned Pi in `testdata/pi/recorded/`. Aliases: `fast` (plain), `think` (reasoning, efforts
`low,medium,high`).

| Fixture | Contents |
|---|---|
| `plain.json` | `model: fast`; a `system` message (Pi with `supportsDeveloperRole: false`) and a `user` string; `stream: true`; `stream_options: {"include_usage": true}`; `store: false`; `max_completion_tokens: 4096` |
| `tools-request.json` | As `plain`, `user` content as `text` parts, `tools: [{"type":"function","function":{"name":"read_file","description":"...","parameters":{schema},"strict":false}}]`, `tool_choice: "auto"`, `parallel_tool_calls: true` |
| `tools-result.json` | The follow-up: that history, then `{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"}}]}`, `{"role":"tool","tool_call_id":"call_1","content":"..."}`, a new `user` turn |
| `reasoning.json` | `model: think`, `reasoning_effort: "medium"`, an earlier assistant turn with text `content` and echoed `reasoning_content`; `stream`, `stream_options`, `store: false` |
| `reasoning-echo-reasoning.json`, `reasoning-echo-text.json` | As `reasoning`, echoing in `reasoning` and in `reasoning_text` |
| `reasoning-tool-null.json` | An assistant turn with `content` absent, `reasoning_content` and `tool_calls` |
| `cache-key.json` | As `plain`, plus `prompt_cache_key: "session-1"`, `prompt_cache_retention: "24h"`, `metadata: {}`, `user: "u1"` |
| `refused/<name>.json` | `plain.json` plus one refused thing: `n-2`, `logprobs`, `top_logprobs`, `image-part`, `audio-part`, `custom-tool`, `functions`, `function_call`, `thinking`, `enable_thinking`, `chat_template_kwargs`, `chat_template_args`, `reasoning-object` (top-level `reasoning: {"effort":"high"}`), `thinking_budget`, `provider`, `providerOptions`, `tool_stream`, `priority`, `modalities`, `audio`, `prediction`, `service_tier`, `web_search_options`, `store-true`, `reasoning_details` and `reasoning_opaque` (on an assistant message), `assistant-empty` |
| `refused/expect.tsv` | `<file>\t<param>`, e.g. `image-part.json\tmessages[1].content[0].type`, `store-true.json\tstore`, `custom-tool.json\ttools[0].type` |
| `PROVENANCE` | "Hand-written 2026-11-30 from spec §2.2 (Pi `packages/ai/src/api/openai-completions.ts`, main, read 2026-11-30). Supplemental cases; the §17 evidence is `recorded/` (Task 15a)." |

- [ ] **Step 1: Failing tests:** `TestParseAcceptsForwardedFields`;
  `TestParseDropsAccepted` (`metadata`, `user`, `store:false`, `n:1`,
  `prompt_cache_retention` parsed, not carried);
  `TestParseRefusesUnknownField` (top level, in a message, in
  `tools[0].function`, in `stream_options`; exact paths);
  `TestParseMessages` (every role incl. `developer`; string and text
  parts; assistant `null`/`""`/absent with `tool_calls` and with each
  reasoning field; neither → 400 `messages[i].content`; two reasoning
  fields 400; tool without `tool_call_id` 400; `name` on user 400;
  unknown role 400); `TestParseMaxTokensSpellings`;
  `TestParseRefusesNonObject` (array, trailing data, invalid JSON: 400,
  `param` `""`); `TestPiFixturesParse` (every `pi/*.json` parses);
  `TestPiRefusedFixtures` (every `refused/*.json` gives the TSV's param;
  every file has a row and every row a file);
  `TestFieldErrorNeverEchoesValues` (a canary in string values is in
  neither message nor param); `TestStatusTableIsClosed` (`StatusOf`
  equals §2.3's thirteen pairs); `TestErrorEnvelopeShape` (per code:
  status; exactly four keys; null `param`; `Retry-After` on 503;
  `available`/`remaining` and `currency` inside `error` on 402);
  `TestStreamErrorEvent`; `FuzzParse` (fixtures as seed corpus; never
  panics; runs as a unit test); `approved_copy_test.go`.
- [ ] **Step 2: Run** `go test ./internal/inference/wire -count=1`: FAIL.
- [ ] **Step 3: Implement;** write the fixtures. **Step 4: Run** the same: PASS.
- [ ] **Step 5: Mutation checks** (8): unknown keys allowed in a message;
  `store: true` accepted; `n: 2` accepted; `image_url` parts accepted; null
  assistant content refused (must fail `TestPiFixturesParse` on
  `tools-result`); `reasoning_details` accepted; 503 without
  `Retry-After`; `param` echoing a value.
- [ ] **Step 6: Commit** `inference: the strict request parser and Pi fixtures`.

### Task 7: Upstream bodies and response rewriting (Sonnet)

**Files:** Create `internal/inference/wire/upstream.go`, `sse.go`,
`upstream_test.go`, `sse_test.go`.

**Interfaces — Consumes:** Task 6. **Produces:**

```go
type Caps struct { // JSON tags: plan 3's key file encodes caps (R11; controller request)
    DeveloperRole        bool     `json:"developer_role"`
    PromptCacheKey       bool     `json:"prompt_cache_key"`
    PromptCacheRetention bool     `json:"prompt_cache_retention"`
    StoreFalse           bool     `json:"store_false"`
    ReasoningEcho        []string `json:"reasoning_echo"`   // of reasoning_content, reasoning, reasoning_text
    MaxTokensField       string   `json:"max_tokens_field"` // "max_completion_tokens" or "max_tokens"
}
func (r *Request) Upstream(vendorModel string, maxTokens int64, reasoningEffort string, caps Caps) ([]byte, error)
type Usage struct{ Prompt, Cached, Completion, Reasoning int64 }
func NewSSEReader(r io.Reader, maxEvent int) *SSEReader
func (r *SSEReader) Next() ([]byte, error) // one event's joined data; "[DONE]" as data; io.EOF at the end
type StreamRewriter struct{ Alias string; ClientUsage bool }
func (sr *StreamRewriter) Event(data []byte) (out []byte, u *Usage, err error) // out nil: drop
func RewriteResponse(body []byte, alias string) ([]byte, *Usage, error)
```

`Upstream`: `model` is the vendor model; the token field (per caps) is
always set to the caller's effective maximum; with `stream`,
`stream_options` is `{"include_usage": true}` whatever the client sent;
`developer` becomes `system` unless the vendor takes it; dropped fields
are absent; prompt-cache fields only per caps; `"store": false` when
`StoreFalse`; a reasoning echo only in a field the caps list; a null
assistant `content` stays `null`. `Event`: `model` → alias on every
chunk; when the client did not ask, drops the usage-only chunk (empty
`choices`, non-null `usage`) and removes `usage` keys elsewhere, returning
the usage either way; reads `prompt_tokens_details.cached_tokens` and
`completion_tokens_details.reasoning_tokens`; a vendor `error` event is
returned as an error, never forwarded.

- [ ] **Step 1: Failing tests:** `TestCapsJSONTags` (`json.Marshal` of a
  full `Caps` has exactly the six snake_case keys above); `TestUpstreamForcesIncludeUsage` (client
  absent, false, true: upstream true); `TestUpstreamRewritesModel`;
  `TestUpstreamAlwaysCapsTokens`; `TestUpstreamMaxTokensField`;
  `TestUpstreamDeveloperRole`; `TestUpstreamDropsAccepted` (per caps);
  `TestUpstreamReasoningEcho` (per caps);
  `TestUpstreamKeepsNullAssistantContent`;
  `TestUpstreamCarriesNoClientFields` (`metadata`, `user`, `n` never
  appear); `TestUpstreamDeterministic`; `TestStreamRewriterModelEverywhere`
  (the vendor model string in no output byte);
  `TestStreamRewriterStripsUsage`; `TestStreamRewriterKeepsUsageWhenAsked`;
  `TestStreamRewriterUsageFields`; `TestStreamRewriterVendorErrorEvent`;
  `TestRewriteResponse` (with usage; absent gives nil); `TestSSEReader`
  (CRLF; `:` comments; multi-line data; over-size event an error; EOF
  mid-event `io.ErrUnexpectedEOF`).
- [ ] **Step 2: Run** `go test ./internal/inference/wire -run 'Upstream|Stream|Rewrite|SSE' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS.
- [ ] **Step 5: Commit** `inference: upstream bodies, usage forcing and model rewriting`.

### Task 8: The vendor interface, the HTTP adapter, the fake (Sonnet)

**Files:** Create `internal/inference/vendor/vendor.go`, `http.go`,
`http_test.go`; `internal/inference/vendortest/fake.go`,
`fake_test.go` (R19).

**Interfaces — Consumes:** `wire.Caps`, `wire.Usage`. **Produces:**

```go
type Request struct{ Body []byte; Stream bool }
type Response struct{ Body io.ReadCloser; RequestID string } // 2xx only
type RefusedError struct{ Status int; RetryAfter time.Duration; Param string } // body drained and dropped
var ErrUnreachable = errors.New("inference vendor: unreachable")
type Vendor interface {
    Caps() wire.Caps
    Send(ctx context.Context, req Request) (*Response, error) // ctx bounds the whole exchange
}
type HTTPConfig struct{ BaseURL string; Key func() string; Caps wire.Caps; Client *http.Client } // Key: R4, plan 3's key file
func NewHTTP(cfg HTTPConfig) (*HTTP, error) // default client: dial 10 s, TLS 10 s, no overall timeout (ctx bounds it)

// package vendortest
type Script struct {
    Status int; RetryAfter string                       // non-2xx before any body
    NonStream bool; Chunks []string; ToolCall *wire.ToolCall
    Usage *wire.Usage; OmitUsage bool
    FailAfter int                                       // close after N chunks; -1 never
    Gate int; Release chan struct{}                     // block after chunk Gate (0: before headers; -1 none)
    ErrorEvent bool                                     // a data: {"error":...} event after the chunks
}
func New(t testing.TB) *Fake
func (f *Fake) Push(s Script)                 // FIFO; empty queue: a default stream with usage
func (f *Fake) Requests() []Recorded          // {Header http.Header; Body []byte}
func (f *Fake) Finished() <-chan string       // request id once its response is fully written
func (f *Fake) Vendor(caps wire.Caps) vendor.Vendor // a real NewHTTP aimed at the fake
```

The adapter sends `Authorization: Bearer <Key()>`, `Content-Type:
application/json`, and `Accept: text/event-stream` when streaming, and no
other header. The vendor request id is `x-request-id`. The key is read on
every send, so the key-file watch (plan 3) rotates it without a
restart (§5.1).

- [ ] **Step 1: Failing tests:** `TestHTTPSendsOnlyItsHeaders`;
  `TestHTTPKeyRotates`; `TestHTTPRefusedBeforeBody` (429 with
  `Retry-After: 7` → `RefusedError{429, 7s}`; 500; 400 with
  `{"error":{"param":"temperature"}}` → `Param`); `TestHTTPUnreachable`
  (`errors.Is(err, ErrUnreachable)`); `TestHTTPErrorCarriesNoBody` (a
  vendor-body canary is not in `err.Error()`); `TestHTTPRequestID`;
  `TestFakeScripts` (with and without usage, non-stream, fail-after-N,
  gate and release, error event; `Finished` fires only after the last
  byte).
- [ ] **Step 2: Run** `go test ./internal/inference/vendor ./internal/inference/vendortest -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS.
- [ ] **Step 5: Commit** `inference: the vendor interface, HTTP adapter and fake`.

### Task 9: The server, authentication, routing, models, StaticAuthority (Opus; per-task Astra review: security gate)

**Files:** Create `internal/inference/inference.go`, `static.go`,
`server.go`, `server_test.go`, `helpers_test.go` (fake
clock, `faultLedger`, locked log capture, server builder). Plan 3 Task 7 owns
`internal/inference/boundary_test.go` (R8); this task does not create it.

**Interfaces — Consumes:** Tasks 1-8. **Produces** (the interfaces note;
`Micro` aliased; `AliasNames` and `Logf` added; `ParseMicro` and
`FormatMicro` re-exported):

```go
type Micro = store.Micro
var ParseMicro, FormatMicro = store.ParseMicro, store.FormatMicro // R3, plan 4
type Parent struct{ Account, App, Incarnation string }
type AppCredential struct{ Parent Parent; Generation, HashHex string }
type Alias struct{ Name, Vendor, Model string; InputCap, MaxTokensDefault, MaxTokensCap int64
                   Reasoning bool; ReasoningEfforts []string; ReasoningInCap bool }
type Price struct{ Version string; Input, CachedInput, Output Micro }
type VendorPrice struct{ Input, CachedInput, Output Micro }
type Authority interface {
    AppCredential(account, app, generation string) (AppCredential, bool)
    ParentLive(p Parent) bool
    Alias(name string) (Alias, bool)
    AliasNames() []string
    SellPrice(alias, currency string) (Price, bool)
    VendorPrice(alias string) (VendorPrice, string, bool)
    Serving() error
}
type Config struct { /* the interfaces note */ ; Logf func(format string, args ...any) } // nil: log.Printf
const ( DefaultAccountInflight = 32; DefaultMintsPerSecond = 20; DefaultOpenGrantsPerApp = 2000
        DefaultFirstByte = 60 * time.Second; DefaultIdleGap = 120 * time.Second; DefaultMaxStream = 20 * time.Minute
        DefaultHoldTTL = 30 * time.Minute; DefaultMaxBody = 4 << 20; DrainFor = 30 * time.Second; writeTimeout = 10 * time.Second )
func NewServer(cfg Config) (*Server, error) // nil Authority or Store refused; an alias whose vendor is missing is 503 at use, logged
func (s *Server) Handler() http.Handler
func NewStaticAuthority() *StaticAuthority
func (a *StaticAuthority) AddApp(c AppCredential)
func (a *StaticAuthority) RemoveApp(account, app string)
func (a *StaticAuthority) SetAlias(al Alias, vendor VendorPrice, sell map[string]Price, version string)
func (a *StaticAuthority) SetServing(err error)
```

The server holds an unexported `ledger` interface (the store methods it
calls), set to `cfg.Store`; internal tests wrap it with `faultLedger`. It
holds an unexported `clock` (`Now`, `AfterFunc`) from `cfg.Now`, and
`hooks` for the race tests (nil in production).

**Routing** is an exact switch on method and `r.URL.Path`, never
`http.ServeMux`, which answers 301 to clean `//`, `..` and trailing-slash
paths (§3: no 3xx). Only `/carlos/v1/grants/{16 hex}` and `.../tokens`
are split by hand. Anything else is 404 `not_found`. In front of
everything, from `reg.state` ("Readiness"): `starting` or `recovering` → 503
`Retry-After: 60`; `draining` → 503 `Retry-After: 5`; `Serving()` error →
503 `Retry-After: 60`, except grant `DELETE` and `GET` (reading 9).

**The bearer** is read from `Authorization` only; missing or malformed is
401 `invalid_api_key`. A `cit1` token on any `/carlos/v1/` path is 403
`permission_denied` before any lookup. An app key is `ParseAppKey` →
`AppCredential(account, app, generation)` → `creds.Equal`; any failure is
401. Besides `Authorization`, only `Content-Type` and `Accept` are read.
`GET /v1/models` lists `AliasNames` priced in the account's currency
(cached; immutable once set), sorted, as
`{"object":"list","data":[{"id","object":"model","created":0,"owned_by":"carlos"}]}`.

- [ ] **Step 1: Failing tests:** `TestNewServerDefaults`; `TestRoutes`;
  `TestNoRedirectEver` (`/v1//models`, `/v1/models/`, `/./v1/models`,
  `/carlos/v1`, `/carlos/v1/grants/`, `/carlos/v1/grants/x/../y`, every
  method on every path: none 3xx); `TestBearerMissingOrMalformed401`;
  `TestAppKeyWrongSecret401`; `TestAppKeyUnknownGeneration401`;
  `TestAppKeyRemovedFromAuthority401`;
  `TestTaskTokenOnManagementPlane403` (every `/carlos/v1/` path and
  method); `TestAuthorityStale503`; `TestNotReady503`;
  `TestModelsListByCurrency` (a eur account sees only eur-priced aliases;
  no currency sees `[]`); `TestBoundaryImports` (every package under
  `internal/inference`: no production import of `github.com/aws`,
  `cloud.google.com`, `github.com/Azure`, `internal/release`,
  `internal/console`, `internal/rootaws`; pattern
  `internal/registrar/boundary_test.go:13-66`).
- [ ] **Step 2: Run** `go test ./internal/inference -run 'NewServer|Routes|Redirect|Bearer|AppKey|Management|Stale|NotReady|Models|Boundary' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS.
- [ ] **Step 5: Mutation checks** (6): `http.ServeMux` swapped in (must
  fail `TestNoRedirectEver`); the `cit1` check after the lookup; the
  `Serving` exemption widened to POST; the not-ready check removed; the
  models list unfiltered; `Equal` replaced by `==` on hex (a source check
  in `TestAppKeyWrongSecret401`).
- [ ] **Step 6: Commit** `inference: the gateway server, authentication and routing`.

### Task 10: Grants, task tokens, the per-grant gate, revocation (Opus; per-task Astra review: security gate; Fable second review)

**Files:** Create `internal/inference/gate.go`, `grants.go`, `flight.go`,
`gate_test.go`, `grants_test.go`, `flight_test.go`; modify `AGENTS.md`.

**Interfaces — Consumes:** Tasks 1, 5, 9. **Produces** the lifecycle's
`flight`, `registry`, `slots`, `register` and `finish` ("The request
lifecycle"), and:

```go
type gateState int // gateOpen; gateClosing (tombstone, revoke not yet durable); gateClosed (revoked or expired)
type gate struct {
    mu sync.Mutex; g store.Grant; state gateState
    tokens []store.Token         // newest last; live, and expired ones awaiting deletion
    flights map[*flight]struct{} // the grant slots: registered flights whose handler has not returned
}
func (g *gate) openAt(now time.Time) bool // under g.mu: state == gateOpen && now < g.Deadline; an open gate past it becomes gateClosed
func (s *Server) authToken(tok creds.TaskToken) (*gate, *wire.Error)  // steps 1-3 below, before the body is read
type mintLimiter struct{ /* token bucket per (account, app), cfg.MintsPerSecond, the clock */ }
```

Token checks, under `g.mu`: (1) the hash matches a token (an expired
match is 401 `token_expired`, none is 401 `invalid_api_key`); (2)
`openAt(now)`, else 401; (3) `Authority.ParentLive`, else 401; (4) the
alias is in `Models` (or `Models` is empty), else 403; (5) the account
slot, then the grant slot (`len(flights) < MaxInflight`), each 429; (6)
register. `authToken` runs (1)-(3) before the body is read; `register`
runs all six again under `g.mu` and `reg.mu`. A grant id not in memory
is 401 `invalid_api_key`. A grant past its deadline is closed by
`openAt` the moment anyone looks, never only by the sweep.

- **Mint** `POST /carlos/v1/grants` (app key, limiter): validate (Global
  Constraints, readings 10, 11, 17); 402 without a currency (reading 12);
  `NewGrantID`, `NewTaskToken`, `store.CreateGrant(..., cfg.OpenGrantsPerApp)`,
  whose `ErrOpenGrantLimit` is 429 (no count before it); install the gate; 201 with §4.2's body,
  `token_expires_at = min(now+token_ttl, deadline)`.
- **Renew** `POST /carlos/v1/grants/{grant}/tokens`, under `g.mu`:
  `openAt(now)` or 409 `grant_closed`; with two live tokens the oldest is retired;
  `store.AddToken(new, retire)` commits with the mutex held; swap the
  list; cut every flight whose `tokenHash` is the retired one.
- **Revoke** `DELETE /carlos/v1/grants/{grant}`, §4.2's order: (1) under
  `g.mu` set closing and snapshot the flights; (2) `store.RevokeGrant`;
  (3) cut every snapshot flight, each `cut` returning only once it holds
  the writer's lock; (4) set closed and answer 200
  `{"revoked_at","cut":n,"settling":m}`, `settling` being the grant's
  requests still in a pump or the queue. If (2) fails: cut anyway
  (reading 8), answer 503 `Retry-After: 5`, stay closing; a repeat
  `DELETE` retries the commit. An already revoked grant answers 200 with
  the stored `revoked_at`.
- **Get** `GET /carlos/v1/grants/{grant}`: `state`, `cap`, `spent`,
  `held`, `in_flight`, `settling`, `labels`, `models`,
  `tokens: [{"expires_at"}]`, never a hash. State from the gate, or from
  `deadline` and `revoked_at` once evicted.
- **Another app's grant** on any verb is 404 `not_found`, byte-identical
  to an unknown one.
- **Hooks:** `afterAuth`, `beforeRegister`, `afterRevalidate`,
  `beforeOpenHold`, `beforeSend`, `afterSettle`, `beforeSettle`,
  `afterRevokeClose`, `afterRevokeCommit`, `beforeRenewCommit`.

**AGENTS.md**, "Rules this repo has paid for": the bullet's first sentence
becomes "**A credential never mints a credential, with two exceptions.**";
"The one exception is" becomes "The first exception is"; and this
paragraph follows in the same bullet:

> The second exception is the inference gateway's task tokens (inference
> spec §4.3, accepted by Paul 2026-11-30). They are not console
> credentials: never `cli_tokens` rows, never a `svcrole`, and they reach
> no console door. Their limits: only an app's own inference key mints or
> renews one, at the gateway's `POST /carlos/v1/grants` and
> `POST /carlos/v1/grants/{grant}/tokens`; what it mints is bound to that
> app's account, app and incarnation, to a subset of its models and to a
> spend cap charged against the same balance; it lives at most 15 minutes
> and never past its grant's deadline of at most 24 hours, and a stream it
> admitted ends when it does; it can mint, renew, revoke or read nothing,
> and on any `/carlos/v1/` path it is a 403; and disabling the app, or
> ending its incarnation, ends every grant the app minted. Widening any of
> these needs Paul.

Admission (Task 11) and streaming (Task 12) come later, so the token
tests here authenticate through `GET /v1/models` (steps 1-3, no alias).
Tasks 11 and 12 add the interleavings and stream assertions that need a
live request.

- [ ] **Step 1: Failing tests:** `TestMintValidation` (table, each 400
  naming its param: `cap` missing, `"0"`, `"-1"`, seven places, over the
  maximum; label key `team`, a 65-byte label, `a@b.example`; an unknown
  alias in `models`; `max_inflight` 0 or 17; `expires_in` 86,401;
  `token_ttl` 901; an unknown field); `TestMintResponseShape` (201, a
  16-hex grant, a `cit1` token, both expiries, `currency`);
  `TestMintNoCurrency402`; `TestTokenExpiryNeverPastGrantDeadline`;
  `TestRenewMintsNewSecret` (the old token still authenticates);
  `TestThirdMintRetiresOldest` (the oldest 401 `invalid_api_key`, the
  other two authenticate); `TestRenewOnlyFromOpen` (closing, revoked,
  expired: 409 `grant_closed`); `TestRenewAtDeadlineWithoutSweep`
  (P2-7: no sweeper runs; the fake clock at the deadline less 1 ns:
  201 with `token_expires_at` at the deadline; at the deadline exactly:
  409 `grant_closed`, `GET` shows `expired`, no token row added);
  `TestSlotsGiveOnce` (take; give twice; count 0; an unknown id is a
  no-op; a take over `max` records nothing); `TestTokenExpired401`;
  `TestRevokedToken401`; `TestTokenAliasNotAllowed403` (through
  `register` directly); `TestParentGone401` (`RemoveApp`);
  `TestOtherAppsGrant404` (`GET`, renew, `DELETE`: bytes identical to an
  unknown id); `TestMintRateLimit` (fake clock: the 21st mint, grants and
  renewals mixed, in one second is 429; the next second admits);
  `TestOpenGrantLimit` (the 2,001st is 429; a revoke frees a place;
  then, at 1,999 open, 8 mints released together by a barrier: exactly
  one 201, seven 429, 2,000 open);
  `TestRevokeSteps` (hooks record closing → commit → each cut → 200
  written; body carries `cut` and `settling`); `TestRevokeIdempotent`;
  `TestRevokeCommitFails` (`faultLedger` fails `RevokeGrant`: 503 with
  `Retry-After`; `GET` shows `closing`; tokens 401, renewal 409; a retry
  with the fault cleared is 200); `TestRevokeRenewRace` (a renewal paused
  at `beforeRenewCommit` against `DELETE`, both orders: either 201 and
  its token refused after the 200, or 409; after every 200 no token of
  the grant authenticates); `TestRevokeSurvivesRestart` (a new server on
  the same store, after `Recover`: tokens 401);
  `TestGetGrantShowsNoSecrets`.
- [ ] **Step 2: Run** `go test ./internal/inference -run 'Mint|Renew|Token|Revoke|Grant|Parent|Alias' -count=1`: FAIL.
- [ ] **Step 3: Implement;** edit `AGENTS.md`. **Step 4: Run** the same:
  PASS; then `go test -race ./internal/inference -run 'Revoke|Renew' -count=1` once.
- [ ] **Step 5: Mutation checks** (10): renewal from closing; the state
  check skipped; the parent check skipped; 200 on a failed commit; no cut
  after a failed commit; the tombstone cleared on failure; retirement not
  cutting; the other-app 404 differing in body; the limiter not counting
  renewals; `openAt` with `>` for `>=` on the deadline.
- [ ] **Step 6: Commit** `inference: grants, task tokens and synchronous revocation`.

### Task 11: Admission, the hold, the non-streaming relay, the settlement queue (Opus; per-task Astra review: billing, termination; Fable second review)

**Files:** Create `internal/inference/admit.go`, `relay.go`, `settle.go`,
`admit_test.go`, `settle_test.go`.

**Interfaces — Consumes:** Tasks 4, 6-10. **Produces:**

```go
type admitted struct{ f *flight; hold store.Hold; alias Alias; req *wire.Request; maxTokens int64; v vendor.Vendor }
func (s *Server) admit(w http.ResponseWriter, r *http.Request) (*admitted, *wire.Error) // reading 1's order; the caller defers s.finish(f) once f exists
func (s *Server) hold(ctx context.Context, f *flight, h store.Hold) *wire.Error   // the lifecycle's hold transition
func (s *Server) settle(ctx context.Context, o store.Outcome) // THE settle path: ledger.Settle(ctx, o); commit or queue; on commit slots.give(id) and the s.pumps entry
type settleQueue struct{ /* pending by request id; retry every 1 s, doubling to 30 s */ }
func (s *Server) liveIDs() map[string]bool // registry flights, s.pumps, queued settlements
```

**Admission**, first failure answers (reading 1): bearer 401/403;
`http.MaxBytesReader(cfg.MaxBody)` 413; `wire.Parse` 400; the alias:
unknown or not priced in the account's currency 404, `reasoning_effort`
on an alias without `Reasoning && ReasoningInCap` or with an unlisted
value 400, `ceil(BodyBytes/4) > InputCap` 400 `messages`, the effective
maximum (the client's, else `MaxTokensDefault`) over `MaxTokensCap` 400
naming the field the client used, never clamped; the alias's vendor
missing from `Config.Vendors` 503; `register` for both credentials
(revalidation 401/403/503, account then grant slot 429); unless `cutCh`
is closed, `hold`: `HoldAmount` with the price snapshot taken now (sell
and vendor) and `store.OpenHold`, 402 with `available` or `remaining`
and the currency, any other error 503 `Retry-After: 5` (an ambiguous
commit leaves at worst a row the sweeper releases). Refusals after
`register` go through `f.dw`; `finish` frees their slots.

**The relay.** Request ids are 16 random hex. The pump's context derives
from the server's lifetime context, **not** `r.Context()`, so a client
cut never cancels the vendor; it is bounded by `start + MaxStream`. Body
from `req.Upstream(alias.Model, maxTokens, effort, v.Caps())`, then
`v.Send`, unless `cutCh` is already closed (reading 20). A
`*RefusedError` or `ErrUnreachable` settles `vendor_refused` and answers
per reading 3. On a 2xx, `MarkFirstByte` is the barrier of reading 2:
the pump forwards nothing to the handler until it commits, and after the
third failure it tells the handler to answer 503 and reads the vendor to
the end. Non-streaming: the pump reads at most 32 MiB, settles `usage`
through `RewriteResponse` (or `no_usage` without it, or `vendor_error`
on a read failure, answered 502), and hands the body to the handler,
which writes it through `f.dw`. The settlement never waits for the
client; the flight stays registered, so cuttable, until the handler
returns (P1-4).
**`settle(ctx, o)`** calls `ledger.Settle(ctx, o)`; on any error,
`ctx`'s included, the outcome is queued and the hold stays, counted in
`available`, until a retry commits; the commit gives the account slot
back by request id. Contexts (round 2, P2): the pump passes `s.life`
(made by `NewServer`, cancelled by `Drain` on return; a cut, idle or
max-stream cancel touches only the vendor request's child);
`recoverOnce`, the sweeper and `Drain` pass theirs; a queue retry,
`context.WithTimeout(s.life, 5*time.Second)`.

- [ ] **Step 1: Failing tests:** `TestAdmissionOrder` (pairs where the
  first must win: bad key + oversize → 401; oversize + unknown field →
  413; unknown field + unknown alias → 400; unknown alias + full account
  cap → 404; full account cap + no balance → 429); `TestBodyCapBoundary`
  (exactly 4 MiB reaches the parser, one more byte 413);
  `TestInputCapEstimate`; `TestMaxTokensDefaultAndCap` (the default
  reaches hold and upstream; over the cap 400 and the fake sees nothing);
  `TestReasoningEffortRules`; `TestModelNotPricedInCurrency404`;
  `TestAccountInflightCap` (the 33rd concurrent is 429);
  `TestHoldFormula`; `TestInsufficientBalance402Body`;
  `TestSpendCap402Body`; `TestVendorRefusedReleases` (429, 500, dial
  failure: 503 with `Retry-After`, `vendor_refused` with charge 0,
  balance and `available` unchanged); `TestVendor400Maps400`;
  `TestNonStreamingSettlesOnUsage` (vendor figures; the vendor model
  absent from the body); `TestNonStreamingNoUsageAtHold`;
  `TestNonStreamingVendorFailure502` (`vendor_error`);
  `TestPricesPinnedAtAdmission` (`SetAlias` between hold and settle: the
  snapshot is charged); `TestNoClientHeaderForwarded` (`session_id`,
  `x-client-request-id`, `Cookie`, `X-Forwarded-For` absent at the fake);
  `TestFirstByteCommittedBeforeRelay`; `TestFirstByteRetried`
  (`MarkFirstByte` fails twice then commits: the stream is delivered and
  `first_byte` is set); `TestFlightLifecycle` rows L1-L9 (the lifecycle
  table; L4 and L5 replace the draft's `TestRevokeRaceInterleavings`);
  `TestSettlementQueueRetries` (Review Focus 4: `faultLedger`
  fails `Settle` three times; meanwhile a second request sees `available`
  reduced by the first hold, a sweep tick skips it, the account slot
  stays taken; the fourth commits `usage` on the vendor's figures and
  frees the slot); `TestSettleHonoursCallerContext` (`faultLedger`'s
  `Settle` blocks until its `ctx` is done: cancelling the caller's
  context returns `settle` within 2 s, the ledger saw
  `context.Canceled`, the outcome is queued and the hold stays; the
  retry's context has a deadline at most 5 s out).
- [ ] **Step 2: Run** `go test ./internal/inference -run 'Admission|BodyCap|InputCap|MaxTokens|Reasoning|Priced|Inflight|Hold|402|Vendor|NonStreaming|Prices|Header|FirstByte|FlightLifecycle|SettlementQueue|SettleHonours' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS; then
  `go test -race ./internal/inference -run 'Inflight|FlightLifecycle|SettlementQueue' -count=1` once.
- [ ] **Step 5: Mutation checks** (13): the vendor context from
  `r.Context()`; `settle` calling the ledger with `s.life` instead of its
  `ctx`; the account slot given at handler exit when held; the
  queue giving up after N tries; the sweeper not consulting `liveIDs`; a
  vendor refusal charging the hold; the token cap clamped; the estimate
  floored; the price snapshot read at settle; relaying after a failed
  `MarkFirstByte` (L9); the hold transaction's revoked check removed
  (Task 4; L5); `register` not revalidating an app key (L1, L2); the
  flight deregistered at settle (L8).
- [ ] **Step 6: Commit** `inference: admission, the hold and the settlement queue`.

### Task 12: Streaming, the downstream writer, cuts and token-bound deadlines (Opus; per-task Astra review: billing, termination; Fable second review)

**Files:** Create `internal/inference/downstream.go`, `stream_test.go`,
`downstream_test.go`; modify `relay.go`.

**Interfaces — Consumes:** Tasks 7, 10, 11. **Produces:**

```go
type downstream struct {
    mu sync.Mutex; w http.ResponseWriter; rc *http.ResponseController
    deadline time.Time; now func() time.Time; cut, wrote bool // now: the server clock; deadline: the flight's
}
var errCut = errors.New("inference: client stream cut")
func (d *downstream) Write(p []byte) error // stream bytes; the first sends 200 and the SSE headers
func (d *downstream) Respond(status int, h http.Header, body []byte) error // non-streaming bodies and every post-registration refusal
func (d *downstream) Cut()                  // takes mu, so it waits out a write in progress; sets cut
```

`Write` and `Respond`, under `mu`: if `cut`, `errCut`; `left :=
deadline.Sub(now())`, and `left <= 0` marks cut, `errCut`;
`rc.SetWriteDeadline(time.Now().Add(min(left, writeTimeout)))`, whose
error marks cut, `errCut`, nothing written; write; flush (same deadline);
a write or flush error marks cut. On the fake clock the remaining token
life maps onto real time, which L12 measures.

The pump reads with `SSEReader` (1 MiB per event) and `StreamRewriter`,
sends rewritten events on a channel and keeps the last usage. The handler
waits as "The request lifecycle" says (the deadline timer is
`clock.AfterFunc(deadline - now)`); the pump's end writes `[DONE]` or the
in-stream error event. After `done` the pump **reads the vendor to the
end** and settles `usage` (or `no_usage`). Pump limits: no 2xx within `FirstByte` →
cancel, `vendor_refused`, handler 503; no vendor byte for `IdleGap` after
the first → cut, cancel, `idle`; `start + MaxStream` → cut, cancel,
`max_stream`; a vendor error event or read failure after the first byte →
`vendor_error`, the client gets `wire.StreamError` and a clean close.
**The writer is the one place the deadline is enforced;** the timer only
makes the cut prompt.

- [ ] **Step 1: Failing tests** (fake clock, fake gates):
  `TestStreamRelaysAndSettles` (usage forwarded when asked, stripped when
  not; vendor figures charged); `TestModelRewrittenInEveryChunk`;
  `TestStreamNoUsageAtHold`; `TestStreamVendorFailureInStreamError` (the
  client reads `data: {"error":...}` then EOF; `vendor_error` at the
  hold); `TestFlightLifecycle` rows L10-L13 (the disconnect rows L10
  and L11 assert the second request reaches the fake while the first's
  vendor gate is still closed, and L11 also that the account slot stays
  taken until `Finished` fires and `usage` commits on the vendor's
  figures); `TestWriterDeadlineUnsupported` (a writer over
  `httptest.ResponseRecorder`, whose `SetWriteDeadline` is
  `http.ErrNotSupported`: `errCut`, nothing written);
  `TestCutBeforeUsageChunkChargesActual` (Review Focus 3);
  `TestTokenExpiryCutsStream` (Review Focus 2: token A admits stream 1,
  token B is minted; at A's expiry stream 1's connection aborts; stream
  2, admitted by B, continues; stream 1's upstream is read to the end
  and settled `usage`); `TestRetirementCutsStream` (a third mint retires
  A: only A's streams cut); `TestRenewalNeverExtends`;
  `TestGrantDeadlineCutsStream`; `TestWriterRefusesAfterDeadline` (Review
  Focus 2: timer hook disabled; the first write at or past the deadline
  returns `errCut` and the client receives nothing more);
  `TestRevokeNoByteAfterAck` (Review Focus 1: a client whose reader is
  paused so the writer blocks; `DELETE` returns 200 within
  `writeTimeout`; after it a byte counter on the client's raw connection
  does not grow; the request settles on the vendor's figures; a revoke
  whose commit fails cuts the same way before its 503);
  `TestCutAbortsConnection` (a transport error, not a clean `[DONE]`);
  `TestFirstByteTimeout`; `TestIdleGapAtHold`;
  `TestMaxStreamCancelsAtHold`; `TestConcurrentStreamsOneGrant` (8
  streams and a revoke under `-race`: no flight remains, every hold
  settled).
- [ ] **Step 2: Run** `go test ./internal/inference -run 'Stream|Model|FlightLifecycle|Cut|Token|Retirement|Renewal|Deadline|Writer|Revoke|Timeout|Idle|MaxStream' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS; then
  `go test -race ./internal/inference -run 'Concurrent|FlightLifecycle|Revoke' -count=1` once.
- [ ] **Step 5: Mutation checks** (12): the writer's deadline check removed
  (`TestWriterRefusesAfterDeadline` must fail); `Cut` without the mutex;
  no per-write deadline; the write deadline `now + writeTimeout` (L12);
  a failed `SetWriteDeadline` ignored; `r.Context()` left out of the
  select (L10, L11); the pump cancelled on a client cut; the grant slot
  freed at settle; the account slot freed at a cut; the deadline taken
  from the newest token; the usage chunk dropped before it is read; a cut
  writing the in-stream error.
- [ ] **Step 6: Commit** `inference: streaming, cut-and-drain and token-bound deadlines`.

### Task 13: Recover, the sweeper, drain and CutWhere (Opus; per-task Astra review: billing, termination; Fable second review)

**Files:** Create `internal/inference/lifecycle.go`, `lifecycle_test.go`.

**Interfaces — Consumes:** Tasks 4, 5, 10-12. **Produces** (the
interfaces note):

```go
func (s *Server) Recover(ctx context.Context) error // restore pending: returns nil, stays not ready
func (s *Server) RunSweeper(ctx context.Context)    // every 30 s (sweepEvery)
func (s *Server) Drain(ctx context.Context)
func (s *Server) CutWhere(reason string, match func(Parent) bool) int // *Server is plan 2's authority.Cutter
func (s *Server) RestorePending() bool                  // R2, plan 3's control socket: not ready on a pending restore
func (s *Server) ConfirmRestore(ctx context.Context) error // store.ConfirmRestore, then recoverOnce; no restart
func (s *Server) recoverOnce(ctx context.Context) error   // "Readiness": the one recovery path
```

**One recovery path** ("Readiness"). `Recover(ctx)` is
`recoverOnce(ctx)` (restore pending: logs, writes nothing, returns nil).
`ConfirmRestore(ctx)` is `store.ConfirmRestore`, the
`afterConfirmCommit` hook, then `recoverOnce(ctx)`. A sweeper tick in
`starting` calls `recoverOnce(tickCtx)` and does nothing else. In
`recovering`, after the `duringRecover` hook: (1) settle every
`OpenHolds` row through `settle(ctx, …)`: `restart` with a first byte,
`restart_release` without; then `ctx.Err()`, if set, is returned;
(2) load `LiveGrants` into gates, warm the currency cache; then `ready`.
**A sweeper tick in `ready`:** settle every `ExpiredHolds` row not in
`liveIDs` (`sweep` with a first byte, `sweep_release` without); close
and evict gates past their deadline, cutting their flights;
`SweepGrants`; retry the queue. In `recovering` or `draining` a tick
does nothing. **`Drain`:** set `draining` under `reg.mu`, from any
state, so no registration follows (503 `Retry-After: 5`); wait up to
`DrainFor` or `ctx` for the pumps; then, per remaining `s.pumps` entry,
under `s.pumpsMu` (R3 P1-1): an entry whose pump already selected an
outcome (`e.o`, set once under `s.pumpsMu` before its first `settle`;
queued `usage`, `vendor_refused` and the rest) is left to the flush,
unchanged; only an unfinished upstream with `e.o == nil` gets `e.o =
exit`, is settled `exit` at the hold through `settle(ctx, …)` (first wins
over the pump's own; a pump finding `e.o` set settles that) and has its
vendor request cancelled; flush the queue once with `ctx`; cancel
`s.life` on return.
**`CutWhere`** snapshots, under `reg.mu`, every registered flight, app-key
and token alike, whose parent matches; releases `reg.mu`; cuts each; and
returns the count. That is the walk `register` is serialized against
("The request lifecycle"). Upstreams are read to the end as on any cut
(as `internal/relay/serve.go:334` `EndAll` and `:339` `EndWhere`).

- [ ] **Step 1: Failing tests:** `TestRecoverChargesFirstByteHolds`;
  `TestRecoverReleasesOthers`; `TestRestartWithQueuedSettlement` (Review
  Focus 4: a request whose settlement fails is queued; drop the server
  without `Drain`; a new server on the same path recovers it at the hold
  (`restart`), exactly once); `TestKillBetweenHoldAndSettle` (property,
  seeded, 100 runs under `-short`: kill before the hold, after it, after
  the first byte, mid-stream, or after usage with the settle failing,
  with `MarkFirstByte` failing in a seeded share of runs; after `Recover`
  every hold is settled exactly once, none remains, the balance is the
  start less the charges, and no request whose client received a vendor
  byte is `restart_release`); `TestRecoverLoadsGates` (live tokens
  work after a restart; revoked grants stay refused);
  `TestRecoverWaitsForRestoreConfirm` (flag set: 503, holds and balances
  unchanged after `Recover` and two ticks; after `store.ConfirmRestore`
  the next tick recovers and serves); `TestServerConfirmRestoreServesAtOnce`
  (`RestorePending()` true and 503; after `ConfirmRestore` returns, false
  and served with no sweeper tick); `TestSweeperChargesExpiredFirstByte`;
  `TestSweeperReleasesExpiredBeforeFirstByte`; `TestSweeperSkipsLive` (a
  live handler, a draining pump and a queued settlement past TTL are left
  alone); `TestSweeperNeverDropsRow`; `TestSweeperClosesExpiredGrants`
  (flights cut, gate evicted, tokens past grace deleted);
  `TestFlightLifecycle` rows L9 (the recovery half), L14, L15;
  `TestRecoveryOnceAgainstLiveTraffic` (round 2, P1; both orders):
  hold H0 with a first byte and the flag set; `Recover` nil. (a)
  `ConfirmRestore` in goroutine A pauses at `afterConfirmCommit`; (b) a
  tick in B pauses at `duringRecover`, request R0 is then 503 and the
  fake records nothing, and B is released (H0 `restart`); (c) R is
  admitted, its stream gated after chunk 1; (d) A released returns nil,
  the steps ran once (counter hook), R's hold open with no settlement;
  (e) the gate opens: R settles `usage` on the vendor's figures, its
  account slot given only then, H0 one row. Other order: B pauses at
  `beforeRecoverLock` (having seen `starting`), A recovers, (c), B
  released, same assertions; `TestSettleBoundByDrainAndRecover` (round
  2, P2; `faultLedger`'s `Settle` blocks until its `ctx` is done):
  `Recover` with a 50 ms deadline returns `context.DeadlineExceeded`
  within 2 s, state `starting`; `Drain` with a cancelled `ctx` and a
  stream gated after chunk 1 returns within 2 s, `exit` queued; a new server's
  `Recover` settles it `restart` once; `TestDrainKeepsSelectedOutcome`
  (R3 P1-1; `faultLedger` fails `Settle`): A finishes with usage below
  its hold (`usage` queued), B's vendor refuses (`vendor_refused`
  queued), both still in `s.pumps`; `Drain` past `DrainFor`, storage
  restored at a new `afterDrainWait` hook: A is charged its usage
  figures, not the hold, B 0, one settlement row each, no `exit`;
  `TestFailedRecoveryStaysDraining` (R3 P1-2): `recoverOnce` paused at
  `duringRecover`; `Drain` sets `draining`; `OpenHolds` then fails:
  state stays `draining`, and a later `Recover`, `ConfirmRestore` and
  sweeper tick each leave it `draining`, every request 503;
  `TestDrainStopsAdmitting`; `TestDrainWaitsThenSettlesExit` (a gated
  stream still open after `DrainFor` settles `exit` at the hold);
  `TestCutWhereByParent` (two apps; only the match is cut; right count;
  each settles `usage`); `TestCutWhereAll`; `TestOneSettlePath`
  (`go/parser`: only `settle.go` calls the ledger's `Settle`, and only
  `recoverOnce` calls `OpenHolds`).
- [ ] **Step 2: Run** `go test ./internal/inference -run 'Recover|Restart|Kill|Sweeper|Drain|CutWhere|OneSettle|ConfirmRestore|FlightLifecycle|SettleBound' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS; then
  `go test -race ./internal/inference -run 'Sweeper|Drain|CutWhere|RecoveryOnce' -count=1` once.
- [ ] **Step 5: Mutation checks** (15): `recoverOnce` without its state
  recheck (A's pass settles R `restart`); the sweeper running the steps
  without `recoverOnce`; `ready` set before step 1 (R0 admitted);
  `Drain` settling with `s.life`; `Drain` settling `exit` over a
  selected outcome; a failed recovery setting `starting` from
  `draining`; `Recover` releasing first-byte
  holds; `Recover` writing while restore is pending; the sweeper ignoring
  `liveIDs`; the sweeper deleting a hold with no settlement row; `Drain`
  not refusing; `CutWhere` skipping app-key flights; `CutWhere` walking
  without `reg.mu` (L1); an expired gate not cutting; ready set before
  the gates load.
- [ ] **Step 6: Commit** `inference: startup recovery, the sweeper and drain`.

### Task 14: The usage endpoint (Sonnet)

**Files:** Create `internal/inference/usage.go`, `usage_test.go`.

**Interfaces — Consumes:** `store.Usage` (Task 5), app-key auth (Task 9).
**Produces:** the `GET /carlos/v1/usage` handler: `from`/`to` required
`YYYY-MM-DD`, inclusive (reading 14; the store gets `To` + 1 day); at most
35 days, else 400 `to`; `group_by` `person|task|grant`, default `grant`,
else 400; answer
`{"currency","rows":[{"key","requests","input_tokens","cached_input_tokens","output_tokens","charge"}]}`
with `charge` as `Decimal`; always the calling key's account and app.

- [ ] **Step 1: Failing tests:** `TestUsageEndpointShape`;
  `TestUsageWindow` (35 days 200, 36 days 400 `to`); `TestUsageBadDates`
  (`to` before `from`, `2026-13-01`); `TestUsageGroupByInvalid`;
  `TestUsageCallingAppOnly`; `TestUsageTaskToken403`;
  `TestUsageAfterLabelRetention` (fake clock + 91 days: by person reads
  `""`, totals unchanged).
- [ ] **Step 2: Run** `go test ./internal/inference -run 'Usage' -count=1`: FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the same: PASS.
- [ ] **Step 5: Commit** `inference: usage by person, task and grant`.

### Task 15: §17 conformance, the fake matrix and properties (Opus)

**Files:** Create `internal/inference/conformance_test.go`,
`properties_test.go`.

**Interfaces — Consumes:** everything above.

- [ ] **Step 1: Tests:**
  - `TestPiConformance`: each `testdata/pi/*.json` (and, from Task 15a,
    `recorded/*.json`), through an app key
    and through a task token, to the fake with OpenAI-compatible
    `wire.Caps`: 200, every chunk's `model` the alias; in the fake's
    recorded body `model` is the vendor model,
    `stream_options.include_usage` true, `store` false, `tools-result`'s
    assistant `content` `null`, reasoning echoes only where the caps
    allow, `metadata` and `user` absent.
  - `TestPiRefusedThroughServer`: each `refused/*.json` is 400 with the
    TSV's param; the fake records nothing; no hold or settlement row.
  - `TestFakeMatrix`, one row per §17 fake item, asserting reason, charge
    and balance: usage present and absent; streaming with and without the
    usage chunk; disconnect mid-stream (`usage`); disconnect before the
    first byte (`usage`); 5xx after partial output (`vendor_error`); 429
    before the first byte (`vendor_refused`, 503); cached and reasoning
    accounting.
  - `TestConcurrentHoldsNeverExceedBalancePlusBound` (seeded): 32
    concurrent requests, random body sizes, the fake's prompt tokens up to
    twice the bytes/4 estimate; the final balance is at least
    `-(per-request bound × AccountInflight)` by §8.3's formula with
    `true_ratio` 0.5; every hold settled.
  - `TestConcurrentGrantNeverExceedsCapPlusBound`: the same against a
    grant cap, bound times `max_inflight` plus draining requests.
  - `TestNoBodyOrLabelInLogs`: a canary in every message, a label, an
    unknown field's name and the fake's vendor error body; drive every
    §2.3 code, a cut, a revoke, a failed revoke, a sweep, `Recover` and
    `Drain`; `Logf`'s locked capture holds no canary.
- [ ] **Step 2: Run** `go test ./internal/inference -run 'Conformance|PiRefused|FakeMatrix|Concurrent|NoBody' -count=1`,
  then `go test -race ./internal/inference -run 'Concurrent' -count=1`
  once. A failure is a defect in the owning task: fix it there, not in
  the test.
- [ ] **Step 3: Commit** `inference: Pi conformance, the fake matrix and properties`.

### Task 15a: Record the Pi fixtures from a pinned Pi (controller; needs the operator's approval)

§17 wants bodies recorded from a pinned Pi: hand-written ones share the
parser's field list, so they cannot show that list is wrong. Installing
Pi is a download, so this waits for Paul. **G4 conformance is not
complete until this task lands;** without approval Task 17 reports it
open.

- [ ] **Step 1: Ask Paul,** naming the npm package `earendil-works/pi`
  publishes for its CLI (from its `package.json` at a release tag), the
  exact version and the install: `npm install --prefix "$(mktemp -d
  "$TMPDIR/pi-rec.XXXXXX")" <package>@<version>`, never global or sudo.
- [ ] **Step 2: The recorder,** `pirecord_test.go`'s `TestRecordPi`,
  skipped unless `CARLOS_PI_RECORD_DIR` is set: on `127.0.0.1:0` it saves
  each request body verbatim as `<dir>/<n>.json`, logs no header, and
  answers each turn with a scripted stream ending in a usage chunk (text;
  a `read` tool call, then text; `reasoning_content`, then text).
- [ ] **Step 3: Run Pi** in the scratch directory with its config there,
  a `models.json` exactly as §2.2 publishes, aliases `fast` and `think`,
  base URL the recorder. §17's turns: plain; a tool call and its result;
  `think` at effort `medium` and a follow-up echoing `reasoning_content`.
- [ ] **Step 4:** Keep the bodies byte for byte in
  `testdata/pi/recorded/` (`plain`, `tools-request`, `tools-result`,
  `reasoning`, `reasoning-echo`, `.json`); `make gitleaks`;
  `recorded/PROVENANCE` names package, version, npm integrity hash, date,
  `models.json` and commands.
- [ ] **Step 5: Tests:** `TestPiFixturesParse` and `TestPiConformance`
  cover `recorded/`; `TestPiRecordedTurns` requires the five files and
  §17's shapes in them (`tool_calls` with `content: null`,
  `reasoning_effort`, an echoed `reasoning_content`, `store: false`,
  `stream_options`). A body that fails to parse is a finding against §2.2
  for the controller; never edit it.
- [ ] **Step 6:** Delete the scratch directory. Commit
  `inference: Pi fixtures recorded from a pinned Pi`.

### Task 16: Census, code health, the gate (controller)

- [ ] **Step 1:** `make census-card`. Plan 1 adds nothing to the root
  binary (`internal/inference` joins `go list -deps .` only with plan 3's
  `serve` node) and changes no in-scope file, so expect an empty card. If
  it is not, write the CLAIMS file, `make census-propose
  NAME=inference-core CLAIMS=<file>`, and follow AGENTS.md "Getting a
  change approved".
- [ ] **Step 2:** Add `./internal/inference=1` to `RACE_SPLIT`
  (`.amadan/test-gate.sh:72`) and name it in `.amadan/ci.d/70-race`'s
  header and AGENTS.md's `70-race` bullet: gates, pumps and the queue are
  real concurrency.
- [ ] **Step 3:** `make code-health` (`make code-health-record` for any
  lowered count); `make staticcheck`; `gofmt -l .`.
- [ ] **Step 4:** Full gate once: `go build ./... && go vet ./... && make test`,
  `make race`, `make gitleaks`, `GOOS=darwin go build ./internal/inference/...`,
  `GOOS=windows go build ./internal/inference/...`. Push to the build
  branch and read `amadan ci status`.

### Task 17: Whole-branch review and hand-off (controller)

- [ ] **Step 1:** Whole-branch Astra review (brief from
  `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`; round history
  carried; three rounds at most; stops at the first round with no P1).
  The brief names §4.3 and §16 decisions 1 and 13 as revision-8 text, and
  this plan's "Spec readings" as decisions to check.
- [ ] **Step 2:** Fable second review of Tasks 2-5 and 10-13 as one read:
  hold, settle, cut and drain, sweep, recovery, revocation, the restore
  gate (§18.1 Fable-tier).
- [ ] **Step 3:** Apply P2s. P3s to a follow-up list on the branch, which
  also carries reading 18 (account purge).
- [ ] **Step 4:** CI green on the tip; report to the controller, saying
  whether Task 15a landed: without it, G4 conformance is open and blocks
  switch-on. **No
  merge:** plans 1-3 land on one branch and merge with plan 4 (§18.2,
  "Order and switch-on").

## Review history

Drafted 2026-11-30 against spec revision 8 and the controller's interfaces
note. The plan review follows stopping rule 1 (three Astra rounds at
most, stopping at the first with no P1), and rule 2 per fault family,
with the invariant named beside each finding.

**Round 1** (`CODEX-FINDINGS-INFERENCE-PLAN-1-R1.md`, NOT READY). P1-1
to P1-6 were one family, answered by one owner ("The request lifecycle")
and one table (`TestFlightLifecycle`):

- P1-1: write and flush deadline `min(request deadline, now + 10 s)`; a failed `SetWriteDeadline` refuses the write (reading 7); L12, `TestWriterDeadlineUnsupported`.
- P1-2: `slots` keyed by request id, given back by `register` on refusal, `finish` unless held, `settle` on commit; L7.
- P1-3: `register` revalidates under `reg.mu`, the lock `CutWhere` and `Drain` walk under; no dial after a cut (reading 20); L1-L3, L6.
- P1-4: the registry entry is removed only by `finish`; settlement gives back the account slot only; L8.
- P1-5: `MarkFirstByte` is a barrier, three tries then 503 with nothing relayed (reading 2); L9, the kill property.
- P1-6: `r.Context().Done()` cuts; pump sends select on `f.done` (reading 21); L10, L11.
- P2-7: `gate.openAt(now)` checks the deadline under `g.mu`; `TestRenewAtDeadlineWithoutSweep`.
- P2-8: Task 15a records the fixtures from a pinned Pi, with approval to install it; hand-written bodies stay supplemental (reading 19).

Also folded in: R13 (Task 2, `write_seq` and the `{marker, seq}`
sidecar) and R14 (Task 3, wrapped `ErrCurrencyMismatch`, durable
refusal). Controller requests from plan 3's review: read-only
`store.Check(ctx, path)` (Task 2, `TestCheckReadOnly`) and snake_case
JSON tags on `wire.Caps` (Task 7, `TestCapsJSONTags`).

**Round 2** (`CODEX-FINDINGS-INFERENCE-PLAN-1-R2.md`, NOT READY; R1's eight resolved):

- P1: one readiness state in `reg.state`; `recoverOnce` is the only recovery path, serialized and rechecking state, before any `ready` ("Readiness"); `TestRecoveryOnceAgainstLiveTraffic`, Task 13.
- P2 (open-grant limit): counted inside `CreateGrant`'s write transaction, `CountOpenGrants` removed; `TestCreateGrantLimitConcurrent`, `TestOpenGrantLimit`'s barrier mints.
- P2 (settle context): `settle(ctx, o)`; pumps `s.life`, others their own, retries 5 s; `TestSettleHonoursCallerContext`, `TestSettleBoundByDrainAndRecover`.
- P2 (L5): pauses at `beforeOpenHold`, after the cut check, so the transaction's revoked check is what refuses; no settlement row.

**Round 3** (`CODEX-FINDINGS-INFERENCE-PLAN-1-R3.md`, NOT READY; R2's four resolved). Fixes applied per Astra R3; no R4, coordinator ruling 2026-11-30. The per-task build reviews re-check these areas specifically.

- P1-1: each `s.pumps` entry keeps its selected outcome; `Drain` synthesizes `exit` only for an unfinished upstream without one; `TestDrainKeepsSelectedOutcome`, Task 13.
- P1-2: a failed recovery moves only `recovering` to `starting`, so `draining` is terminal; `TestFailedRecoveryStaysDraining`, Task 13.
- P2-3: byte assertions per row: refusal rows assert their response, cut rows no byte after the cut.
- P2-4: L2 also holds at `beforeSend` until `CutWhere` returns.

**Whole-branch build review** (`.superpowers/sdd/2026-11-30-inference-plan-1-core/final-{astra,fable}.md`, fix wave 2026-12-01). The drain moved; `Drain`'s doc comment states its invariants D1-D5 and `drain_test.go` pins each:

- D1: a pump selects its outcome the moment it is known; a stream at `[DONE]` selects before it sends `[DONE]` and before it reads the vendor's trailing bytes (bounded by `trailFor`).
- D2, D3: `register` records each admission in `s.admitting`; `Drain` waits for admissions as for pumps; a hold joins `s.pumps` only through `publish`, under the lock where `drainSelect` sets `decided`; a hold committing after the decision is released by its own admission (`vendor_refused`, 0) and answered 503 draining.
- D4: `ctx` only shortens `Drain`'s wait (ending `drainReserve` before its deadline); the flush runs detached under `drainFlush`, the join under `drainJoin`. Plan 3 passes `DrainBudget` (34 s). This replaces the ledger's earlier "about 5 s" note.
- D5: grant GET and DELETE are served while draining; `loadGates` installs only in `recovering`.
- `Authority` gains `Offer(alias, currency) (Offer, bool)`: the alias, its sell price and its vendor price with version from one view. Admission reads it once and holds, dials and settles by it (Astra final 2). Plan 2's `*authority.Reader` implements it from its one published view; the interfaces doc needs an R-line.

## Interfaces agreed (controller reconciliation, 2026-11-30)

As R1 to R18 of `2026-11-30-inference-plans-interfaces.md` settle them;
nothing here imports `internal/release` (R1).

- **Plan 2:** `inference.Parent`, `AppCredential`, `Alias`, `Price`,
  `VendorPrice`, `Micro` (R3), `Authority` with `AliasNames` (R3);
  `*Server` as `authority.Cutter` (Task 13). From `store`: `Open(ctx,
  path, OpenOptions)`, `CreditEntry`, `EnsureAccountCurrency` with wrapped
  `ErrCurrencyMismatch` and `ApplyCredit` with a durable
  `RefusedCurrency` (R14), `SeenRevision`, `RecordRevision`,
  `RestorePending`, `ErrRestorePending` (R2, R6), `HeartbeatFacts` with
  `CreditsRefused`.
- **Plan 3:** the marker, `write_seq` and the `{marker, seq}` sidecar
  (R13: restore paths delete it first), the flag, `OpenOptions{NewIsPending}`
  (R2), read-only `store.Check` (Task 2); `RestoreFacts`,
  `store.ConfirmRestore`, `Server.RestorePending()`,
  `Server.ConfirmRestore(ctx)` (Tasks 5, 13); `NewServer`, `Config` with
  `Logf`, `Recover` (nil while pending), `RunSweeper`, `Drain`;
  `vendor.NewHTTP` with `HTTPConfig.Key func() string` (R4); `wire.Caps`
  with JSON tags, from plan 3's key file (R11, Task 7).
- **Plan 4:** `creds.NewAppKey`, `ParseAppKey`; `inference.ParseMicro`,
  `FormatMicro` (R3); `NewServer`, `store.Open`, `vendortest`.
- **Consumes** nothing at compile time; plan 2's `*authority.Reader`
  implements `Authority` at run time.
- **Own refinements:** `creds.NewGrantID`; the `vendor` API; `Close`,
  `SetRestorePending(ctx) error`, `RestoreFacts`'s fields.

## Sibling requests

None. The lifecycle relies on one property plan 2 already has: `tick`
publishes the new view before calling `CutWhere`, and its `Authority`
reads are lock-free (plan 2, "tick"). If plan 2 changes either, rows
L1-L3 stop proving P1-3, and the controller should tell this plan.
