# Inference gateway: cross-plan interfaces

Written by the controller before plans 1 to 4 are drafted, so the four
plans agree on packages, types and the calls between them. Spec:
`docs/superpowers/specs/2026-09-21-platform-inference-design.md`,
revision 8 (approved 2026-11-30). §N below are the spec's.

The rules for using this document:

- **A plan may refine a body or a field list.** It may not rename, move
  or re-sign anything here without saying so in its "Interface changes"
  note. The controller then updates this file and the affected plans.
- **Money** is `int64` micro-units of a currency, named `Micro`.
  **Currency** is a lower-case ISO code, `usd`, `eur` or `gbp`.
- **Times** are `time.Time` in Go and RFC 3339 on the wire.

## Packages and owners

| Package | Owner plan | Role |
|---|---|---|
| `internal/inference/creds` | 1 | app-key and task-token formats, hashing |
| `internal/inference/vendor` | 1 | `Vendor` interface, OpenAI-compatible HTTP adapter, `vendortest` fake |
| `internal/inference/wire` | 1 | strict request parser (§2.2), error envelope (§2.3), SSE rewrite |
| `internal/inference/store` | 1 | SQLite store: accounts, holds, settlements, grants, tokens, credits applied, seen revision |
| `internal/inference` (root) | 1 | `Server`: model plane, management plane, admission, grant gate, cut and drain, sweeper |
| `internal/inference/authority` | 2 | signed object wire format, `Sign` (console), `Verify` (gateway), `Reader` (lease, fold, heartbeat) |
| root `main` / clireg node `inference` | 3 | `carlos inference serve` wiring, box-local |
| `internal/host` units and bootstrap | 3 | units, user, dirs, replicator, isolation tables |
| `internal/console` `inference*.go` | 4 | tables, lifecycle, fenced publish, recover, doors |
| clireg `inference` customer and operator verbs | 4 | CLI |

Plan 5 (meters, day objects, the economics fold) is not in this set. Plan
1 must keep settlements rich enough for plan 5 (§8.2's columns).

## Plan 1: core (`internal/inference/...`)

```go
// package creds
type AppKey struct{ Account, App, Generation, Secret string }   // cik1.<acct>.<app>.<gen16hex>.<secret43>
func NewAppKey(account, app string) (token string, k AppKey, hashHex string, err error) // random 16-hex generation, random 32-byte secret
func ParseAppKey(token string) (AppKey, error)
type TaskToken struct{ Grant, Secret string }                    // cit1.<grant16hex>.<secret43>
func NewTaskToken(grant string) (token string, hashHex string, err error)
func ParseTaskToken(token string) (TaskToken, error)
func Hash(secret string) string                                   // hex sha256
func Equal(hashHex, secret string) bool                           // constant time

// package inference
type Parent struct{ Account, App, Incarnation string }
type AppCredential struct{ Parent Parent; Generation, HashHex string }
type Alias struct {
    Name, Vendor, Model string
    InputCap, MaxTokensDefault, MaxTokensCap int64
    Reasoning bool; ReasoningEfforts []string; ReasoningInCap bool
}
type Price struct{ Version string; Input, CachedInput, Output Micro } // per 1M tokens
type VendorPrice struct{ Input, CachedInput, Output Micro }          // USD, per 1M tokens

// Authority is what the server needs from the signed object. Plan 1 ships
// StaticAuthority (tests, injected); plan 2's *authority.Reader implements it.
type Authority interface {
    AppCredential(account, app, generation string) (AppCredential, bool)
    ParentLive(p Parent) bool
    Alias(name string) (Alias, bool)
    SellPrice(alias, currency string) (Price, bool)
    VendorPrice(alias string) (VendorPrice, string /*prices version*/, bool)
    Serving() error // nil while the lease is live and the box label matches
}

type Config struct {
    Authority Authority
    Store     *store.Store
    Vendors   map[string]vendor.Vendor  // by Alias.Vendor
    Now       func() time.Time
    BoxLabel  string
    // limits (§8.6, §4.2, §8.3): zero means the spec's starting value
    AccountInflight, MintsPerSecond, OpenGrantsPerApp int
    FirstByte, IdleGap, MaxStream, HoldTTL time.Duration
    MaxBody int64
}
func NewServer(cfg Config) (*Server, error)
func (s *Server) Handler() http.Handler        // model plane + /carlos/v1/ management plane
func (s *Server) CutWhere(reason string, match func(Parent) bool) int // revocation, lease lapse, box mismatch
func (s *Server) Recover(ctx context.Context) error   // startup rule §8.5
func (s *Server) RunSweeper(ctx context.Context)      // §8.6
func (s *Server) Drain(ctx context.Context)           // SIGTERM §5.4
```

**The store** (`package store`). It is single-writer, uses
`modernc.org/sqlite`, and every call takes a `ctx`. Plan 2 calls:

```go
func Open(ctx context.Context, path string) (*Store, error)
func (s *Store) EnsureAccountCurrency(ctx context.Context, account, currency string) error // immutable once set
func (s *Store) ApplyCredit(ctx context.Context, e CreditEntry) (applied bool, refused string, err error) // exactly once by e.ID
func (s *Store) SeenRevision(ctx context.Context) (uint64, error)
func (s *Store) RecordRevision(ctx context.Context, rev uint64) error
func (s *Store) HeartbeatFacts(ctx context.Context, now time.Time) (HeartbeatFacts, error)
type CreditEntry struct{ ID, Account, Currency string; Amount Micro; At time.Time }
type HeartbeatFacts struct {
    Balances map[string]Balance            // account -> {Currency, Available}
    CreditsApplied map[string][]string     // account -> ids, last 90 days
    OpenGrants map[string]int
    AtHoldSettlements24h int
}
```

**The restore gate** (§5.1) also belongs to plan 1's store. It is a
`restore_pending` flag the store sets when it opens a database restored
from a replica, and the server refuses to serve while it is set. Plan 3's
restore tooling sets the flag. `carlos inference restore confirm` clears
it, and is wired by plan 3.

## Plan 2: authority (`internal/inference/authority`)

```go
const Domain = "carlos inference authority v1\n"
const Key = "control/inference/authority.json"
const HeartbeatPrefix = "control/inference-ack/"   // + <box>.json
type Object struct {
    V int; Revision uint64; SignedAt, ExpiresAt time.Time
    GatewayBox string
    Apps     []App                      // {Account, App, Environment, Incarnation, Credentials []Credential{Generation, Hash}, Regions []string}
    Aliases  map[string]inference.Alias
    Prices   Prices                     // {Version string; ByAlias map[string]AliasPrices{VendorUSD inference.VendorPrice; Sell map[currency]inference.Price}}
    Accounts map[string]AccountState    // {Currency}
    Credits  []Credit                   // {ID, Account, Currency, Amount, At}, last 90 days
}
func Sign(priv ed25519.PrivateKey, o Object) ([]byte, error)     // console (plan 4)
func Verify(pub ed25519.PublicKey, wire []byte, now time.Time) (Object, error) // refuses expired, wrong domain
type Reader struct{ /* ... */ }
func NewReader(cfg ReaderConfig) *Reader   // Store release.Store-like getter with conditional GET, Pub, BoxLabel, Server hooks, inference store
func (r *Reader) Run(ctx context.Context)  // 60 s conditional GET, lease, fold, heartbeat
// *Reader implements inference.Authority.
```

The release public key comes from wherever the edge's door-key reader gets
it. Plan 2 names the source.

## Plan 3: box

- `carlos inference serve` is a box-local clireg node. It opens the store,
  builds the vendor adapters from `/etc/carlos-inference/vendor-key`,
  starts `authority.Reader`, `Server.Recover`, `RunSweeper` and HTTP on
  localhost, and drains on SIGTERM.
- `carlos inference restore confirm` is box-local.
- The units are `carlos-inference.service` and
  `carlos-inference-litestream.service`. The user is `carlos-inference`.
  The directories are `/var/lib/carlos-inference` and
  `/etc/carlos-inference`.

## Plan 4: console

- **Tables** (§6.1). `inference_apps` is keyed by app lifetime.
- **The signer.** `publishInference(ctx)` runs under
  `policyWriter`/`policyAttempt`. It calls `authority.Sign` and writes
  `authority.Key` with an ETag CAS (§6.3), and re-signs every 15 minutes.
- **Doors and verbs** (§12): customer verbs, operator verbs, and
  `authority recover`.
- **`CARLOS_INFERENCE`** is rendered through `appconfig.Apply`, and
  `InferenceIdentity` is added to the config acknowledgement.
- **The end-to-end test** (§17) belongs to plan 4. It runs the console and
  an in-process gateway from plans 1 to 3, the vendor fake and a
  `release.DirStore` bucket.

## Reconciliation after the four drafts (controller, 2026-11-30)

These decisions override anything above and anything in the drafts.

**R1. No package under `internal/inference/...` imports
`internal/release`.** That package imports the AWS SDK
(`internal/release/conditional_delete.go:10-11`), and plan 3's Task 7
boundary test enforces the rule. Two consequences:

- `authority` declares its own store interface. Plan 3 wires a
  `release.Store` into it. The interface has `release.ConditionalGetter`'s
  shape, `GetIfChanged(ctx, key, etag) (body []byte, newETag string,
  changed bool, err error)`, plus a `Put` that `authority` declares
  itself.
- `authority` takes an `ed25519.PublicKey`. Plan 3's `inferencebox`
  parses `CARLOS_RELEASE_PUBKEY` from `/etc/carlos/host.env` with
  `release.ParsePublicKey` (`internal/release/release.go:782-788`). The
  unit keeps that variable and strips `CARLOS_RELEASE_KEY`.

The console (plan 4) may import both `release` and `authority`.

**R2. One restore-detection design.**

- **Plan 1's store detects a restore.** The database holds a random
  marker. A sidecar file `<db>.home` beside it, which is not replicated,
  holds the same value. At `Open`, a missing sidecar or a mismatch means
  restore-pending. Plan 1 owns the flag and its API:
  - `OpenOptions{NewIsPending bool}`;
  - `RestorePending`, `SetRestorePending`, `RestoreFacts`;
  - `ConfirmRestore`, which rewrites the sidecar to match;
  - `ErrRestorePending`, which `ApplyCredit` and `RecordRevision` return
    while the flag is set.
- **Plan 3 owns the policy.**
  - `serve` opens a newly created database with `NewIsPending: true`.
    The first switch-on therefore needs one confirm, and a moved gateway
    started empty is caught.
  - `serve` never creates an empty database while the replica holds data,
    or when listing the replica fails.
  - Plan 3 also owns the root-only control socket, `restore confirm
    -accept <fingerprint>`, and replicating only a confirmed database.
- **Plan 3's identity check is dropped.** Device, inode and birth time
  give way to the marker and sidecar, which are pure Go and cross-compile.

**R3. Names.**

| Name | Meaning |
|---|---|
| `authority.Open` | checks the signature but not expiry; satisfies plan 4's request for `VerifyAnyAge` |
| `(*authority.Reader).ReadOnce(ctx) error`, `ReaderConfig.Now` | the test seam |
| `NewReader(cfg) (*Reader, error)` | constructor |
| `Run(ctx, cut Cutter)` | starts the reader; `*inference.Server` satisfies `Cutter` |
| `Micro` | defined in `store`, aliased as `inference.Micro` |
| `ParseMicro`, `FormatMicro` | in `store`, re-exported by `inference` |
| `AliasNames() []string` | added to `Authority`; `*Reader` implements it |
| `Heartbeat`, `HeartbeatKey(box)`, `DecodeHeartbeat` | in `authority`, with `credits_refused` |

**R4. Ownership.**

- The vendor-key file watch is plan 3's. It copies `relay.WatchMasters`,
  and plan 1's `vendor.HTTPConfig.Key` is a `func() string`.
- The `inference` clireg node is plan 3's, with audience customer. Plan 4
  adds its verbs under it.
- The gateway listens on `127.0.0.1:8470` (`inferencebox.ListenAddr`).

**R5. Enable and disable are person-only.** Plan 4's reading stands. They
mint or retire a spending credential, so under AGENTS.md no service role
reaches them. That is stricter than the relay's doors and needs no
ruling.

**R6. Plan 2's fold treats `ErrRestorePending` as "not yet".** It retries
on the next tick and marks nothing folded.

**R7. While restore-pending, the Reader neither records revisions nor
folds.** It keeps verifying and heartbeating, and its error code is
`restore_pending`. It does not serve, because the server refuses anyway.
Plan 2's tests expect a newer revision to be not-yet-recorded while the
flag is set, and recorded on the first tick after `ConfirmRestore`.

**R8. `internal/inference/boundary_test.go` is plan 3's (Task 7).** Plan 1
Task 9 does not create it.

**R9. Plan 2's name rules are authoritative.** `authority.ValidAlias`, and
a new `authority.ValidVendor` (`^[a-z][a-z0-9-]{0,31}$`), are what plan
4's doors call. Plan 4 drops its own regexes, so the publisher can never
sign something `Sign` refuses.

**R10. The registry route row is not a code task.** Spec §5.1 and §18.1
make it platform work under production approval. Plan 3's hand-off task
lists the step for the coordinator: a route row pointing at
`127.0.0.1:8470`, `Kind: "service"`, `-unit carlos-inference.service`,
hibernation off.

**R11. Vendor capabilities live in the key file.** Plan 3's key-file
format, D6, gives each adapter `base_url`, `key` and `caps` (plan 1's
`wire.Caps` as JSON). Plan 1's adapter takes them from plan 3.

**R12. `serve` waits for a non-empty, valid box label.** It retries with
backoff, never starts with an empty label, and logs while it waits.

### After Astra round 1 of the plans

**R13. Restore detection also catches a rollback on the same box (plan 3
R1-P1-1).**

- The database keeps a `write_seq`. It is bumped in the same transaction
  as every commit that moves money or grant state.
- The sidecar records `{marker, seq}`. It is rewritten at most every 10
  seconds, and at `Close`.
- `Open` marks the database restore-pending in three cases: the sidecar is
  missing, the marker differs, or the database's `write_seq` is lower than
  the sidecar's.
- Every supported restore path, `serve`'s restore-on-start included,
  deletes the sidecar before it replaces the database.
- What remains undetected: a hand restore of a snapshot taken within 10
  seconds of the last sidecar write. Plan 3 states that window.

Plan 1 owns the mechanism, and plan 3 owns the procedure and the test of a
snapshot taken after confirmation.

**R14. A currency mismatch is a durable refusal (plan 2 R1-P1-3).**

- Plan 1's `EnsureAccountCurrency` returns `store.ErrCurrencyMismatch`,
  wrapped, when the account already has another currency. It never changes
  the currency.
- `ApplyCredit` on an entry whose currency differs from the account's
  records the id as refused with reason `currency`, exactly once, and
  returns `(false, "currency", nil)`. A replay returns the stored refusal.
- Plan 2's fold treats `ErrCurrencyMismatch` as "account established in
  another currency". It still calls `ApplyCredit` for that account's
  entries, so they are refused durably. Any other error skips the account
  until the next tick.

**R15. One alias validator (plan 4 R1-P1-5).**

- Plan 2 exports `authority.ValidateAlias(a inference.Alias) error`. It
  applies every rule `Sign` applies to an alias: name, vendor, the model
  regex, caps, the number of efforts and their values.
- Plan 2 also exports `authority.ValidatePrices(...)` for the price rules.
- `Sign` calls both.
- Plan 4's doors call them before committing, so an operator setting that
  is committed is always signable.
- `ValidatePrices` takes `(p Prices, aliases map[string]inference.Alias)`,
  the full would-be table.

**R16. Inference is off on a host-claim console (plan 4, decision 14).**
The claim boundary has no classifier for `control/inference/`. Plan 4
therefore leaves its doors unregistered there (`gateNoHostClaim`), and
the publisher returns at start. This follows media conversion's
precedent, and host claims are shelved. Supporting claims later means a
classifier and per-app permits, as the relay has.

**R17. Plan 4's publisher signature** is `publishInference(ctx, hold
policyHolding, force bool)`.

**R18. Plan 1 provides a read-only `store.Check(ctx, path) (pending bool,
err error)`** for plan 3's replicator gate. `wire.Caps` has snake_case
JSON tags: `developer_role`, `prompt_cache_key`,
`prompt_cache_retention`, `store_false`, `reasoning_echo` and
`max_tokens_field`.

**R19. The vendor fake is `internal/inference/vendortest` (build, plan 1 Task 8).** It is not `internal/inference/vendor/vendortest`: Go treats any directory under one named `vendor` as vendored code, and `./...` skips it. Every plan reference to `vendor/vendortest` means `internal/inference/vendortest`. `Script.Gate: 1` means the client has read the first content chunk and nothing more. `vendortest.BeforeHeaders` (-1) holds before the headers are sent. A zero value means off.

**R20. The published Pi block sets `maxTokens` and `supportsStore` (build, plan 1 Task 15a).** The bodies recorded from Pi 1.7.0 show `max_completion_tokens: 16384` by default. So the published `models.json` block (spec §2.2, revision 8.1 edit) sets `maxTokens` per alias, at or below the alias cap, and `supportsStore: true`. Plan 3's docs page publishes the block with both.

**R21. Drain's context contract (built, plan 1 final fix wave).** Plan 3's `serve` calls `srv.Drain(ctx)` with `ctx, cancel := context.WithTimeout(context.Background(), inference.DrainBudget)` (34 s), which fits inside `TimeoutStopSec=35`. While Drain runs, the HTTP listener keeps serving and the store stays open. Only after Drain returns does serve shut HTTP down and close the store. A shorter or cancelled ctx shortens only the wait for upstreams; outcomes are still written. This supersedes the earlier "about 5 s" note.

**R22. `Authority.Offer(alias, currency) (inference.Offer, bool)` (built, plan 1 final fix wave).** It returns the alias, its sell price and its vendor price from one authority view, so a request is never priced from two different views. Plan 2's view implements it. Plan 1 no longer calls `VendorPrice`; plan 2 may keep it for the heartbeat or drop it.
