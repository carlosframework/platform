# Inference plan 2, the authority reader: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The gateway trusts exactly one thing from the bucket: the
console-signed authority object. This plan builds its wire format, `Sign`
for the console and `Verify` for the gateway, and the `Reader`. The Reader
reads the object once a minute with a conditional GET, holds the serving
lease, swaps the in-memory app-key map whole, refuses rollback across
restarts, folds currencies and credits exactly once by id, cuts streams on
revocation, lapse and box mismatch, and writes the heartbeat.

**Architecture:** `internal/inference/authority` is a leaf of the gateway.
It imports plan 1's `internal/inference` (for `Parent`, `Alias`, `Price`,
`VendorPrice`, `AppCredential`, `Micro`) and `internal/inference/store`
(for `CreditEntry`, `HeartbeatFacts`). Nothing in plan 1 imports it.
`*Reader` implements `inference.Authority`. The Reader reaches plan 1's
server only through `CutWhere`, and plan 1's store only through a small
consumer-side interface (`State`), so every test here runs against
`release.DirStore`, a fake state and a fake cutter. One contract test runs
against the real SQLite store.

**Tech Stack:** Go, `crypto/ed25519`, its own `Bucket` interface
(`release.ConditionalGetter`'s shape, `internal/release/store.go:243-251`,
plus `Put`; R1), `release.DirStore` in tests.

**Spec:** `docs/superpowers/specs/2026-09-21-platform-inference-design.md`,
revision 8 (approved 2026-11-30). Section numbers (§N) below are the
spec's. Rulings: §15 and §16, not reopened. **Interfaces:**
`docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md`. This
plan owns its "Plan 2" block; what it agreed with its siblings is listed
at the end under "Interfaces agreed".

**Order:** this plan runs after plan 1 on the same branch, because it
consumes plan 1's types and store, and before plan 3, which wires it into
`carlos inference serve`. Plans 1 to 3 merge together with plan 4 (§18.2,
"Order and switch-on").

## Global Constraints

- **The object.**
  - Key: `control/inference/authority.json` (`authority.Key`).
  - Domain line: `carlos inference authority v1\n` (`authority.Domain`). The signature is over `Domain + base64(payload)`, as `doorkey.go:166-168` and `apppolicy/signed.go:99-101` do.
  - Wrapper: `{"payload": <std base64>, "sig": <std base64>}`, the same `signedWrapper` shape.
  - Lifetime: `ExpiresAt - SignedAt` is greater than 0 and at most **1 hour** (§7, §16 decision 9).
  - `MaxClockSkew` is **5 minutes**, as in `doorkey.go:217`.
  - `V` is 1, and `Revision` is at least 1.
  - The wire body is at most **16 MiB** (`MaxWireBytes`). It is refused before any JSON is parsed.
- **Identifier shapes.** Every check applies in both `Sign` and `Verify`.
  - account: `controlname.ValidAccount`;
  - app: `controlname.ValidApp` (`internal/controlname`; R1: no `internal/release` import);
  - incarnation: `^[0-9a-f]{16}$`, which is `relay.NewIncarnation`'s shape (`internal/relay/record.go:117-123`);
  - generation: `^[0-9a-f]{16}$`;
  - hash: `^[0-9a-f]{64}$`;
  - credit id: `^[0-9a-f]{32}$`;
  - currency: `usd`, `eur` or `gbp`;
  - alias name: `^[a-z][a-z0-9._-]{0,63}$`, and never `version`, because it shares a JSON object with the price version (§7's `prices` shape);
  - vendor: `^[a-z][a-z0-9-]{0,31}$`;
  - model: `^[A-Za-z0-9._:/-]{1,128}$`;
  - reasoning effort: `^[a-z]{1,16}$`, at most 8 per alias;
  - box label: `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`, never containing `..`. `gateway_box` may also be `""`, which means unset (§7 step 1).
  - Limits: at most 4 credentials per app, at most 1 app entry per (account, app, environment), and every credit's account present in `accounts` with the credit's currency.
- **Money on the wire** is a decimal string of signed `int64` micro-units, for prices, credits and heartbeat balances alike. A non-integer, an exponent or an overflow is a shape error.
- **The lease** follows §5.3, and the Reader serves only while all four of these hold:
  - it holds a verified object with `now < ExpiresAt`;
  - its last successful read, a verified-and-accepted 200 or a 304 against the accepted object's ETag, satisfies `now - lastOK <= 15 min`. That is `relay.Lease.Live` (`internal/relay/authority.go:90`), and `LeaseMaxAge` is pinned equal to `relay.LeaseMaxAge`. `lastOK` is the clock sampled *before* that read's GET, so a slow read never lengthens the lease;
  - `GatewayBox == BoxLabel`;
  - the read interval is **60 s**.
  - **The lease invariant.** If at any instant t the lease condition is false (no verified unexpired object, or the last successful read older than 15 min), every flight registered before t is cut before the Reader exposes any renewed lease. One function computes the condition (`leaseLive`), one function enforces the invariant (`commit`, the only writer of the held state), and a seeded randomized simulation checks it (Task 3).
- **A refused 200 is not a successful read.** That covers an unverifiable object, an expired one, one with the wrong domain or key, a rollback, a revision that could not be persisted, and a higher revision while restore is pending. It renews nothing and replaces nothing. The remembered ETag stays the accepted object's.
- **Rollback.** The Reader refuses `Revision < max(SeenRevision, held.Revision)`. A higher revision is persisted with `RecordRevision` **before** the object is accepted. If the persist fails, the object is refused. `RecordRevision` is never called while `RestorePending` (R7).
- **Time.** Every expiry and lapse check uses a clock sampled *after* the I/O it follows, never one carried across a GET or a store call. `commit` samples its own instant after every store call of the tick. The tick's order is fixed in Task 3.
- **The heartbeat** goes to `control/inference-ack/<box>.json`.
  - It has the §7.2 fields, plus the additive `credits_refused` (R3).
  - It is written on the first tick, then whenever its content (everything except `read_at` and `written_at`) changes. Writes are at least 60 s apart, and never more than 10 min apart.
  - Each write is one conditional PUT against the ETag of the Reader's own last write. A GET happens only on the first write or after a CAS conflict.
- **`authority_error`** is a `; `-joined list of `<code>: <detail>`. The codes are fixed (Task 5). It carries no account id and no label. Plan 4 maps codes to approved copy, so this plan has no user-facing copy.
- **No vendor-key file watch.** That belongs to plan 3 (R4).
- **Go rules** (AGENTS.md "Writing Go here"):
  - pass `ctx` on;
  - wait on seams, never `time.Sleep`;
  - compare errors with `errors.Is` and wrap with `%w`;
  - no function over 300 lines and no file over 3,000;
  - leave `GOCACHE` at its default;
  - run `make code-health` before pushing.
- **Verification budget per task:**
  - targeted `-run` tests on `./internal/inference/authority` only, `-count=1`;
  - one `-race` run (Task 7);
  - mutation checks only on refusal, security, termination and lifecycle paths, about 10 at most per task;
  - CI runs the full suite.
- **Commits:**
  - subjects under 80 characters;
  - a body, ending with the trailer `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`;
  - stage by path.
- **Scope:** no AWS and no production change. CI and tests use `release.DirStore` and fakes.

## Review Focus

1. **Lease and expiry boundaries.**
   - A last good read exactly 15 min ago is live; 15 min + 1 ns is lapsed.
   - `now == ExpiresAt` is expired; 1 ns before is serving.
   - An unchanged, re-signed object keeps the lease live past 16 min.
   - Tests in Task 3 (`TestLeaseBoundaries`, `TestResignedObjectKeepsLeasePast16Min`).
2. **A refused 200 never renews the lease or replaces the ETag.** A bad signature, another domain, a scoped key or a replayed lower revision, followed by 304s on that same bad object, leaves the lease lapsing 15 min after the last *accepted* read. Test in Task 3 (`TestRefusedObjectRenewsNothing`).
3. **Rollback is durable before use.**
   - A Reader restarted with `seen = N` refuses `N-1`.
   - A `RecordRevision` failure refuses the object.
   - An equal revision is accepted.
   - A Reader holding N refuses N-1 even when the persisted floor is lower.
   - Tests in Task 3 (`TestRollbackRefusedAcrossRestart`, `TestRollbackRefusedBelowHeldRevision`, `TestRecordRevisionFailureRefuses`).
4. **Credits once by id, and only from signed objects.**
   - Replaying the same object 5 times, restarting the Reader, and resetting the fake's applied set (an `inference.db` restore) each leave every id applied exactly once per database life.
   - A credit in an account already fixed to another currency reaches `ApplyCredit` and is refused durably by the store; the box logs it once (R14).
   - A credit in an object signed by another key, or written anywhere else in the bucket, is never applied.
   - Nothing is folded, and no newer revision is recorded, while `RestorePending` (R7).
   - Tests in Task 4 (`TestCreditsAppliedOnceByID`, `TestWrongCurrencyRefusedOnce`, `TestUnsignedNeverFolded`) and the restore rows of Task 3's `TestTickOrder`.
5. **Wrong `gateway_box`: all five effects (§7).**
   - `Serving()` is `ErrWrongBox`.
   - `CutWhere` is called for every parent.
   - Nothing is folded.
   - `ErrWrongBox` is exported for plan 5's day-object writer.
   - The heartbeat is written on the first tick, under this box's label, with `wrong_box`.
   - The same holds with `gateway_box == ""`.
   - Test in Task 4 (`TestWrongBoxAllFiveEffects`).
6. **The lease invariant and the tick's order** (Task 3). A lapse or expiry at any instant, between ticks or inside a GET or a store call, is cut before any renewal or replacement is exposed; an object that expires during a GET or a store call is neither accepted nor folded; restore state is checked before any persistence. `commit` is the only writer of the held state (`TestSnapWrittenOnlyByCommit`); the invariant is checked by `TestLeaseInvariantSimulation`; the named cases are rows of `TestTickOrder`.

---

## File structure

| File | Responsibility |
|---|---|
| `internal/inference/authority/object.go` (new) | `Object` and its parts; constants; shape rules (`valid`); `ValidAlias`, `ValidVendor`, `ValidBoxLabel`, `ValidateAlias`, `ValidatePrices`; `strictUnmarshal`; the private wire structs and their mapping |
| `internal/inference/authority/sign.go` (new) | `Sign`, `Open`, `Verify`; the error values |
| `internal/inference/authority/view.go` (new) | The immutable lookup view built from an `Object`; the six `inference.Authority` lookups |
| `internal/inference/authority/reader.go` (new) | `Bucket`, `ReaderConfig`, `State`, `Cutter`, `NewReader`, `Run`, `ReadOnce`, `tick`, `candidate`, `Serving`, `leaseLive`, `commit` (the only writer of the held state, and the cuts), the `Code*` error codes |
| `internal/inference/authority/fold.go` (new) | Currencies and credits into `State`, with the box and restore gates |
| `internal/inference/authority/heartbeat.go` (new) | `Heartbeat`, `HeartbeatKey`, `DecodeHeartbeat`, the write rule |
| `internal/inference/authority/fakes_test.go` (new) | `fakeState`, `fakeCutter`, `countingStore`, `budgetBucket`, `simBucket`, `testPublisher` |
| `internal/inference/authority/object_test.go`, `sign_test.go`, `view_test.go`, `reader_test.go`, `sim_test.go`, `fold_test.go`, `heartbeat_test.go`, `budget_test.go`, `contract_test.go` (new) | Tests by task |

Nothing outside `internal/inference/authority` changes in this plan.

---

### Task 1: The object, `Sign`, `Open` and `Verify` (Opus; per-task Astra review: security gate; Fable second review)

**Files:** Create `object.go`, `sign.go`, `object_test.go`, `sign_test.go`.

**Interfaces — Consumes:** plan 1's `inference.Alias`, `inference.Price`,
`inference.VendorPrice`, `inference.Micro`. `controlname.ValidAccount`,
`controlname.ValidApp` (`internal/controlname/names.go`, which
`release.ValidAccount` and `ValidApp` wrap).

**Produces:**

```go
const (
    Domain          = "carlos inference authority v1\n"
    Key             = "control/inference/authority.json"
    HeartbeatPrefix = "control/inference-ack/"
    Lifetime        = time.Hour
    MaxClockSkew    = 5 * time.Minute
    MaxWireBytes    = 16 << 20
    MaxCredentials  = 4
)

type Object struct {
    V                   int
    Revision            uint64
    SignedAt, ExpiresAt time.Time
    GatewayBox          string
    Apps                []App
    Aliases             map[string]inference.Alias
    Prices              Prices
    Accounts            map[string]AccountState
    Credits             []Credit
}
type App struct {
    Account, App, Environment, Incarnation string
    Credentials                            []Credential
    Regions                                []string
}
type Credential struct{ Generation, Hash string }
type Prices struct {
    Version string
    ByAlias map[string]AliasPrices
}
type AliasPrices struct {
    VendorUSD inference.VendorPrice
    Sell      map[string]inference.Price // by currency; Price.Version mirrors Prices.Version
}
type AccountState struct{ Currency string }
type Credit struct {
    ID, Account, Currency string
    Amount                inference.Micro
    At                    time.Time
}

var (
    ErrInvalid      = errors.New("authority: invalid object")      // Sign refuses
    ErrUnverifiable = errors.New("authority: object unverifiable") // bad sig, domain, key, shape, size, future-dated
    ErrExpired      = errors.New("authority: object expired")
)

func ValidAlias(name string) bool
func ValidVendor(name string) bool // ^[a-z][a-z0-9-]{0,31}$ (R9); plan 4's doors call it
func ValidBoxLabel(label string) bool // non-empty label shape; "" is handled by callers
// ValidateAlias applies every alias rule Sign applies (R15): ValidAlias(a.Name),
// ValidVendor(a.Vendor), the model shape, the caps, and the efforts' count and shape.
func ValidateAlias(a inference.Alias) error // wraps ErrInvalid, naming the rule
// ValidatePrices applies every price rule Sign applies (R15): each ByAlias key is
// a key of aliases, Sell keys are currencies, every amount is at least 0.
func ValidatePrices(p Prices, aliases map[string]inference.Alias) error // wraps ErrInvalid
func Sign(priv ed25519.PrivateKey, o Object) ([]byte, error)
func Open(pub ed25519.PublicKey, wire []byte) (Object, error)              // signature + shape, no expiry: the console's read (plan 4 publish step 1, recover)
func Verify(pub ed25519.PublicKey, wire []byte, now time.Time) (Object, error) // Open + now < ExpiresAt + SignedAt <= now+MaxClockSkew
```

The JSON keys are exactly §7's. `prices` is one JSON object holding a
`version` string and one key per alias. Custom
`MarshalJSON`/`UnmarshalJSON` on a private `wirePrices` does the split,
and the reason `version` is not a valid alias name goes in a comment.
`inference.Alias`, `Price` and `VendorPrice` carry no JSON tags. They are
mapped to and from private `wireAlias` and `wirePrice` structs, so plan
1's types stay tag-free.

**Unknown fields are refused everywhere in the payload.** A newer console
with a new field must bump `v`, and a v1 gateway refuses it loudly rather
than ignoring a field that could carry authority. Every decode in the
package goes through one helper, `strictUnmarshal(data []byte, v any)
error`: a `json.Decoder` with `DisallowUnknownFields`, then a second
`Decode` that must return `io.EOF` (no trailing data). The outer decoder's
setting does not reach a custom `UnmarshalJSON`, which receives raw bytes,
so `wirePrices.UnmarshalJSON` decodes `version` and each alias's value with
`strictUnmarshal` too, never with `json.Unmarshal`. No other wire type has
a custom unmarshaler; one added later must use the helper. The `cached_input` price is always on
the wire. Its default ("equals input", §7) is set by plan 4's
`price set`, not here.

**The alias and price rules** live in the two exported validators (R15),
so plan 4's doors run exactly what `Sign` runs:

- `ValidateAlias`: the alias-name, vendor, model and effort shapes from "Identifier shapes", at most 8 efforts; `Reasoning` implies `ReasoningInCap` and a non-empty `ReasoningEfforts`; `!Reasoning` implies no efforts; `InputCap`, `MaxTokensDefault` and `MaxTokensCap` are greater than 0, with `MaxTokensDefault <= MaxTokensCap`.
- `ValidatePrices`: every `ByAlias` key is a key of `aliases`; `Sell` keys are currencies; every vendor and sell amount is at least 0.

`valid()` calls `ValidateAlias` for each alias, requires each `Aliases` key
to equal its alias's `Name` (the decoder sets `Name` from the key), and
calls `ValidatePrices(o.Prices, o.Aliases)` once. It checks the rest of
"Identifier shapes" itself, plus: credit amounts are non-zero, credit ids
are unique, and credit `At` is non-zero.

`Sign` and `Open` share `valid()`, so the console cannot publish what the
gateway would refuse. The one gateway refusal `valid()` cannot see is the
size, so `Sign` checks the length of the final wrapper bytes, the exact
bytes it returns, and returns an error wrapping `ErrInvalid` ("signed
object is N bytes, over MaxWireBytes") above `MaxWireBytes`. Many valid
apps or 90 days of credits can reach it.

- [ ] **Step 1: Failing tests** in `object_test.go`, all table-driven:
  - `TestObjectRoundTrip`: a full object with two apps, two aliases (one reasoning), prices in eur and usd, two accounts and three credits (one negative) goes through Sign, then Verify, and comes back deep-equal.
  - `TestWireShapeIsSpec7`: the decoded payload's top-level keys are exactly `v revision signed_at expires_at gateway_box apps aliases prices accounts credits`; `prices` holds `version` beside alias keys; money values are JSON strings.
  - `TestShapeRefusals`: one row per rule above, each mutating a valid object. `Sign` returns `ErrInvalid`. The same bytes, hand-signed by a test helper that skips `valid()`, make `Verify` return `ErrUnverifiable`.
  - `TestUnknownFieldRefused`: one row per place, each a valid payload with one extra field, signed correctly, and each gives `ErrUnverifiable`: top-level `grants`; `aliases.fast.tools`; `prices.fast.discount` (the alias-price object); `prices.fast.vendor_usd.batch`; `prices.fast.sell.eur.batch`; `apps[0].scopes`; `apps[0].credentials[0].scope`; `accounts.<sqid>.limit`; `credits[0].note`; and a second JSON value after the payload's object. The three `prices.*` rows are the ones a plain `json.Unmarshal` inside `wirePrices` lets through.
  - `TestValidateAlias` (R15): a valid alias gives nil. Each of these gives an error wrapping `ErrInvalid`: name `version`; name `Fast`; vendor `open_ai`; empty model; a 129-character model; 9 efforts; effort `High`; `Reasoning` without efforts; `Reasoning` without `ReasoningInCap`; efforts without `Reasoning`; `InputCap` 0; `MaxTokensDefault` above `MaxTokensCap`.
  - `TestValidatePrices` (R15): a valid table gives nil; a price for an alias not in `aliases`, a `jpy` sell key, and a negative vendor or sell amount each wrap `ErrInvalid`.
  - `TestSignUsesSharedValidators` (R15): every refusal row of the two tables above, placed in an otherwise valid object, makes `Sign` return an error wrapping `ErrInvalid` whose text contains the validator's own error text for that row. An alias whose map key differs from its `Name` is refused too.
  - `TestMicroWire`: `"12"` and `"-5"` parse; `"1.5"`, `"1e3"`, `"9223372036854775808"`, `12` (a number) and `""` are refused.
  - `TestAliasNamedVersionRefused`.
  - `TestValidVendor`: `a`, `openai`, `my-vendor2` and a 32-character name pass; empty, 33 characters, a leading digit or hyphen, upper case, `.` and `_` fail (R9).
- [ ] **Step 2: Failing tests** in `sign_test.go`:
  - `TestVerifyExpiryBoundary` (Review Focus 1): `now = ExpiresAt - 1ns` verifies; `now = ExpiresAt` gives `ErrExpired`.
  - `TestVerifyLifetimeCap`: `ExpiresAt - SignedAt` of 1h verifies; 1h+1s gives `ErrUnverifiable`; 0 and negative give `ErrUnverifiable`.
  - `TestVerifyFutureSigned`: `SignedAt = now + 5m` verifies; `now + 5m + 1s` gives `ErrUnverifiable`.
  - `TestVerifyRefusesOtherKey`: an object signed with a second key, standing in for a scoped key grant (§7), gives `ErrUnverifiable`.
  - `TestVerifyRefusesOtherDomains`: each of the following, verified against the right public key, gives `ErrUnverifiable`:
    - the same payload signed over the bare base64 (the release records' form);
    - the payload signed under `"carlos door-keys v1\n"`;
    - the payload signed under `"carlos app-policy v1\n"`.
    - In the other direction, `doorkey.Verify` and `apppolicy.Verify` both refuse a valid inference wire object.
  - `TestVerifyRefusesOversize`: a wire of `MaxWireBytes+1` bytes gives `ErrUnverifiable` without being parsed. A spy decoder is not needed: assert that the error wraps a size message.
  - `TestSignRefusesOversize` (R2 P2): one account and n `eur` credits with unique ids, a shape-valid object (`valid(o) == nil` is asserted). The test helper `signUnchecked`, which skips `valid()` and the size check, binary-searches n for the largest object whose wrapper is at most `MaxWireBytes`. Then:
    - at that n, `Sign` succeeds, its output is at most `MaxWireBytes`, and `Verify` accepts it;
    - at n+1, `len(signUnchecked(o)) > MaxWireBytes` is asserted first, so the row is not vacuous; then `Sign` returns an error wrapping `ErrInvalid` whose text names the size, and returns no bytes.
    - Checking the payload's length instead of the wrapper's passes the first bullet and fails the second; removing the check fails the second.
  - `TestOpenIgnoresExpiry`: `Open` returns an expired object's revision and credits.
  - `TestSignRefusesNoKey`: a nil or short private key gives `ErrInvalid`.
- [ ] **Step 3: Run** `go test ./internal/inference/authority -run 'Object|Wire|Shape|Unknown|Micro|Alias|Validate|Verify|Open|Sign' -count=1`. Expect FAIL (no package).
- [ ] **Step 4: Implement** `object.go` and `sign.go`.
- [ ] **Step 5: Run** the same command again. Expect PASS. `gofmt -l internal/inference/authority` prints nothing.
- [ ] **Step 6: Mutation checks** (revert each after it fails a test):
  1. drop `Domain` from the verified bytes;
  2. `!now.Before(ExpiresAt)` changed to `now.After(ExpiresAt)`;
  3. drop the lifetime cap;
  4. drop the future-skew check;
  5. drop `DisallowUnknownFields`;
  6. decode inside `wirePrices.UnmarshalJSON` with `json.Unmarshal`;
  7. `valid()` checking aliases inline instead of calling `ValidateAlias`, with the model rule left out;
  8. drop the credit-currency-equals-account rule;
  9. drop `Verify`'s size check;
  10. drop `Sign`'s size check (`TestSignRefusesOversize`).
- [ ] **Step 7: Commit** `inference: the signed authority object, Sign and Verify`.

### Task 2: The view and the `inference.Authority` lookups (Opus; per-task Astra review: security gate)

**Files:** Create `view.go`, `view_test.go`.

**Interfaces — Consumes:** Task 1's `Object`. Plan 1's `inference.Parent`,
`inference.AppCredential`, `inference.Authority`.

**Produces** (unexported, used by Tasks 3 and 4):

```go
type credKey struct{ Account, App, Generation string }
type view struct {
    obj     Object                                // immutable after build
    creds   map[credKey]inference.AppCredential   // Environment "" entries only
    parents map[inference.Parent]map[string]bool  // parent -> live generations
}
func buildView(o Object) *view
func (v *view) appCredential(account, app, generation string) (inference.AppCredential, bool)
func (v *view) parentLive(p inference.Parent) bool
func (v *view) alias(name string) (inference.Alias, bool)
func (v *view) sellPrice(alias, currency string) (inference.Price, bool) // Price.Version = obj.Prices.Version
func (v *view) vendorPrice(alias string) (inference.VendorPrice, string, bool)
func (v *view) aliasNames() []string // R3: obj.Aliases' keys, sorted
// revoked reports whether a parent held in prev must be cut under v:
// gone from v, or one of its generations in prev is gone from v.
func revoked(prev, v *view) func(inference.Parent) bool
```

**Decision (owned environments).** An `App` entry with a non-empty
`Environment` gives no credential and no live parent in v1 (§6, §16
decision 3). `buildView` skips it and counts it. The Reader logs the count
once per accepted revision. A later plan makes it additive.

**Decision (credential-level revocation).** `CutWhere` matches on `Parent`
only. Rotation is not in increment 1 (§6, §12), and every v1 path that
removes a generation also removes its parent: `disable` and `recover`
both end the incarnation. So `revoked` cuts the whole parent when any of
its generations disappears. That is conservative: it cuts that parent's
task-token streams too. Whoever builds `rotate` refines it.

`view` is built once per accepted object and never mutated, so lookups
take no lock.

- [ ] **Step 1: Failing tests** in `view_test.go`:
  - `TestAppCredentialLookup`: the right (account, app, generation) returns the parent and hash; the wrong generation, wrong app, or other account's app each return false.
  - `TestEnvironmentEntriesConferNothing`: an entry with `Environment: "team-a"` and its own credential gives `appCredential` false and `parentLive` false for its incarnation.
  - `TestParentLiveByIncarnation`: the old incarnation is false after re-enable.
  - `TestSellPriceOnlyInCurrency`: an alias priced in eur only gives `sellPrice(alias,"usd")` false (§7 "invisible").
  - `TestVendorPriceAndVersion`.
  - `TestAliasNamesSorted`: the object's alias keys, sorted; a nil view gives none.
  - `TestRevokedPredicate`, one row each:
    - parent removed: cut;
    - generation removed, parent kept: cut;
    - generation added: not cut;
    - unrelated parent: not cut;
    - prev nil: nothing cut.
  - `TestNilViewAnswersFalse`: every lookup on a nil `*view` is false and nothing panics.
- [ ] **Step 2: Run** `go test ./internal/inference/authority -run 'AppCredential|Environment|ParentLive|SellPrice|VendorPrice|AliasNames|Revoked|NilView' -count=1`. Expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same command. Expect PASS.
- [ ] **Step 5: Mutation checks:**
  1. drop the `Environment == ""` filter;
  2. `revoked` ignoring generations;
  3. `appCredential` matching on account and app without the generation.
- [ ] **Step 6: Commit** `inference: the authority view and its lookups`.

### Task 3: The Reader, the lease, rollback and the cuts (Opus; per-task Astra review: security gate, termination; Fable second review)

**Files:** Create `reader.go`, `reader_test.go`, `fakes_test.go`.

**Interfaces — Consumes:**

- Tasks 1 and 2.
- Its own `Bucket` (R1). Plan 3 adapts the deployment `release.Store` to it (`inferencebox.NewBucket`), including the `Get` fallback for a store without `GetIfChanged`. An absent object is `os.ErrNotExist`-wrapped.
- Plan 1's `Server.CutWhere` and the store calls named in the interfaces doc.

**Produces:**

```go
// State is the slice of plan 1's *store.Store the Reader uses.
type State interface {
    EnsureAccountCurrency(ctx context.Context, account, currency string) error
    ApplyCredit(ctx context.Context, e store.CreditEntry) (applied bool, refused string, err error)
    SeenRevision(ctx context.Context) (uint64, error)
    RecordRevision(ctx context.Context, rev uint64) error
    HeartbeatFacts(ctx context.Context, now time.Time) (store.HeartbeatFacts, error)
    RestorePending(ctx context.Context) (bool, error) // plan 1, R2
}
// Bucket is the deployment bucket as the Reader sees it (R1); plan 3 wires a release.Store into it.
type Bucket interface {
    GetIfChanged(ctx context.Context, key, etag string) (body []byte, newETag string, changed bool, err error) // "" etag: a plain read
    Put(ctx context.Context, key string, body []byte, ifMatch string) (newETag string, err error) // "" create-only; a lost race wraps ErrConflict
}
var ErrConflict = errors.New("authority: bucket compare-and-swap conflict")
// Cutter is *inference.Server.
type Cutter interface {
    CutWhere(reason string, match func(inference.Parent) bool) int
}
type ReaderConfig struct {
    Store    Bucket            // the deployment bucket (R1)
    Pub      ed25519.PublicKey // the deployment's root release public key (below)
    BoxLabel string            // host.BoxLabel(), resolved by plan 3
    State    State
    Now      func() time.Time  // nil = time.Now
    Logf     func(string, ...any)
}
const (
    ReadInterval = time.Minute
    LeaseMaxAge  = 15 * time.Minute // == relay.LeaseMaxAge, pinned by a test
)
var (
    ErrNoAuthority  = errors.New("authority: no verified object held")
    ErrWrongBox     = errors.New("authority: gateway_box is not this box")
    ErrLeaseLapsed  = errors.New("authority: no successful read within the lease")
    ErrRollback     = errors.New("authority: revision lower than one already seen")
    // ErrExpired (Task 1) also answers Serving when the held object's ExpiresAt has passed.
)
// authority_error codes, fixed for plan 4's copy; the tick records them and
// the heartbeat (Task 5) carries them.
const (
    CodeNoObject       = "no_object"
    CodeReadFailed     = "read_failed"
    CodeUnverifiable   = "unverifiable"
    CodeExpired        = "expired"
    CodeRollback       = "rollback"
    CodeStateFailed    = "state_failed"
    CodeWrongBox       = "wrong_box"
    CodeLeaseLapsed    = "lease_lapsed"
    CodeRestorePending = "restore_pending"
    CodeFoldFailed     = "fold_failed"
    CodeFactsFailed    = "facts_failed"
)
func NewReader(cfg ReaderConfig) (*Reader, error) // refuses: nil Store or State, len(Pub) != 32, !ValidBoxLabel(BoxLabel)
func (r *Reader) Run(ctx context.Context, cut Cutter) // tick now, then every ReadInterval until ctx ends; nil cut: log and return, Serving stays ErrNoAuthority
func (r *Reader) ReadOnce(ctx context.Context) error  // R3 test seam (plan 4): one tick with no cutter, returning its read error
func (r *Reader) Serving() error
// inference.Authority:
func (r *Reader) AppCredential(account, app, generation string) (inference.AppCredential, bool)
func (r *Reader) ParentLive(p inference.Parent) bool
func (r *Reader) Alias(name string) (inference.Alias, bool)
func (r *Reader) SellPrice(alias, currency string) (inference.Price, bool)
func (r *Reader) VendorPrice(alias string) (inference.VendorPrice, string, bool)
func (r *Reader) AliasNames() []string // R3
```

**The release public key on a box.** It is `CARLOS_RELEASE_PUBKEY` in
`/etc/carlos/host.env`, parsed with
`release.ParsePublicKey(v, "CARLOS_RELEASE_PUBKEY")`
(`internal/release/release.go:782-788`). The edge's door-key reader gets
it exactly this way:

1. `carlos-edge.service:28` loads `EnvironmentFile=-/etc/carlos/host.env`.
2. `enableStaticFromEnv` parses the variable (`internal/edge/edge.go:5559-5568`).
3. It passes the key to `EnableStatic` (`edge.go:721-723`).
4. `newDoorKeyMirror(e.staticStore, e.staticPub)` receives it (`internal/edge/door.go:240`).

Plan 3 reads it the same way and passes it as `ReaderConfig.Pub`. The
unit's `UnsetEnvironment=` list (§5.1) strips `CARLOS_RELEASE_KEY`, the
private key, and must keep `CARLOS_RELEASE_PUBKEY`.

**State.** All of it is held behind one
`atomic.Pointer[snapshot]`, `snapshot{v *view; lastOK time.Time}`. The
request path reads it lock-free and takes no lock in this package; plan
1's revalidation under `reg.mu` relies on that. `r.mu` is held by `tick`
for its whole run, so one tick runs at a time (`Run` and `ReadOnce` both
go through `tick`). It guards `etag` (the accepted object's), `foldedRev`,
the tick's codes and the heartbeat fields. The lease is computed in one
function:

```go
// leaseLive is §5.3's lease condition for a held or candidate snapshot; the
// Reader computes it nowhere else (Verify and the fold's expiry gates only
// refuse earlier). ErrNoAuthority (nil s), ErrExpired (!t.Before(ExpiresAt)),
// ErrLeaseLapsed (t.Sub(s.lastOK) > LeaseMaxAge), or nil. For a fixed s,
// once it fails at t it fails at every later t.
func leaseLive(s *snapshot, t time.Time) error
// servingOf: ErrNoAuthority, then ErrWrongBox, then leaseLive(s, t).
func (r *Reader) servingOf(s *snapshot, t time.Time) error
```

`Serving()` is `r.servingOf(r.snap.Load(), r.now())`. `reasonOf` names a
cut: `"box"`, `"expired"`, `"lease"`.

**The invariant, enforced in one place** (stopping rule 2; Review Focus
6). If at any instant t the lease condition is false, every flight
registered before t is cut before the Reader exposes any renewed lease.
`commit` is the only writer of `r.snap`, and `TestSnapWrittenOnlyByCommit`
keeps it so. Every tick calls it exactly once, after all of that tick's
I/O, with the new state or nil:

```go
// commit runs with r.mu held. next is nil when the tick has no new state
// (a failed read, or a refused 200); commit still judges the held state.
func (r *Reader) commit(cut Cutter, next *snapshot) (code string, installed bool) {
    t := r.now()   // the renewal instant, sampled after every GET and store call of the tick
    prev := r.snap.Load()
    // 1. Judge the HELD state at t, before anything replaces it. leaseLive is
    //    monotone for a fixed snapshot and only commit replaces one, so a lapse
    //    at any instant since the last commit, inside a GET or a store call
    //    included, is still a lapse at t. Serving refuses on prev while the walk
    //    runs, so no registration slips in behind the cut. prev == nil has
    //    never served, so no flight exists.
    if prev != nil { if err := r.servingOf(prev, t); err != nil { cut.CutWhere(reasonOf(err), all) } }
    if next == nil { return "", false }
    // 2. Judge the candidate at the same t: an object that expired during the
    //    store calls, or a renewal whose own lastOK has aged out, is not installed.
    if err := leaseLive(next, t); err != nil { return codeOf(err), false } // CodeExpired | CodeLeaseLapsed
    r.snap.Store(next)
    // 3. Cuts on the new state, after it is published (plan 1 relies on this order).
    if errors.Is(r.servingOf(next, t), ErrWrongBox) { cut.CutWhere("box", all) }
    else if n := cut.CutWhere("authority", revoked(prev.view(), next.v)); n > 0 { log }
    return "", true
}
```

With a nil `cut` (`ReadOnce`) every `CutWhere` is skipped. `ReadOnce` is
plan 4's seam and runs with no server, so no flight exists (R3). Plan 1's
two assumptions hold: lookups are lock-free, and a new view is published
before the cuts made on it. The one cut made before publishing runs on a
state `Serving` already refuses.

**`tick(ctx, cut)`** gathers the candidate and hands it to `commit`. It
renews nothing itself. `TestTickOrder` has a row for each ordering rule.

```
// r.mu held throughout.
t0 := r.now()                                          // the lease clock
body, etag, changed, gerr := r.bucket.GetIfChanged(ctx, Key, r.etag)
t1 := r.now()                                          // the check clock
prev := r.snap.Load()                                  // stable: only commit writes it, under r.mu
pending, perr := r.state.RestorePending(ctx)           // sampled once, before any persistence (R7)
if perr != nil || pending { pending = true; code(CodeRestorePending) }  // an error counts as pending
var next *snapshot
switch {
case errors.Is(gerr, os.ErrNotExist): code(CodeNoObject)
case gerr != nil:                     code(CodeReadFailed)  // keep previous (relay serve.go:309-312)
case !changed:                        if prev != nil { next = prev.renewedAt(t0) } // 304 on the ACCEPTED etag
default:                              next = r.candidate(ctx, body, t0, t1, pending, prev) // nil if refused; records its code
}
c, installed := r.commit(cut, next)
if c != "" { code(c) }
if installed && changed && gerr == nil { r.etag = etag } // only an installed 200 moves the ETag
r.fold(ctx, pending)                                   // Task 4, on its own fresh clock
r.heartbeat(ctx, r.now())                              // Task 5
```

`candidate` is the 200 path up to persistence. Every early return records
its code, returns nil, and is a refused 200: no swap, no renewal,
`r.etag` unchanged.

```
o, err := Verify(r.pub, body, t1)                 // t1, not t0: an object that expired during the GET is refused
    err → CodeUnverifiable | CodeExpired; return nil
seen, err := r.state.SeenRevision(ctx)            err → CodeStateFailed; return nil
if o.Revision < max(seen, prev.revision())        → CodeRollback; return nil   // both floors (Review Focus 3)
if o.Revision > seen {
    if pending                                    → CodeRestorePending; return nil  // not yet; never RecordRevision (R7)
    err := r.state.RecordRevision(ctx, o.Revision)
    errors.Is(err, store.ErrRestorePending)       → CodeRestorePending; return nil  // flag set after the sample
    errors.Is(err, store.ErrRevisionRollback)     → CodeRollback; return nil        // another writer raised the floor
    err != nil                                    → CodeStateFailed; return nil
}
return &snapshot{v: buildView(o), lastOK: t0}     // persisted before accepted; commit re-gates expiry
```

An equal revision needs no persist, so it is accepted while pending.
`ReadOnce` returns the tick's first read code, or nil on an install.

Lapse and expiry are time-based in `Serving()`, so admission stops at the
instant. In-flight streams are cut by the next `commit`, at most
`ReadInterval` plus that tick's I/O later, as the relay does
(`internal/relay/serve.go:333-345`). `commit`'s step 1 is what makes that
hold when the next read, or a store call inside it, outlasts the lapse.

**Known limit, stated not fixed:** `GetIfChanged` reads the whole body
before `Verify`'s size check (`store.go:1302-1324`). A box writer could
place a huge object and push the unit toward `MemoryMax`. Any box writer
can also delete the object, which stops the gateway within the lease, so
this adds no new power. A bounded read needs a store API change and is
out of scope. It goes on the P3 list.

**Fakes** (`fakes_test.go`):

- `fakeState`, which follows plan 1's return contract (plan 1 Task 2; pinned against the real store by Task 7's `TestStateContract`):
  - maps for currencies, applied ids, refused ids with their reason, balances, `seen` and `pending`;
  - per-method error injection (`failNext map[string]error`), call counters, and an ordered call log;
  - `hook func(method string)`, run on entry to each method, so a test can advance the clock or inspect the Reader mid-call;
  - `resetApplied()` and `setSeen(n)` to simulate an `inference.db` restore, `setPending()` and `confirm()`;
  - `EnsureAccountCurrency`: a different currency returns `fmt.Errorf("fake: %w", store.ErrCurrencyMismatch)` and changes nothing (R14);
  - `ApplyCredit`: a present id returns `(false, <its stored reason>, nil)`, which is `""` for an applied id and `"currency"` for a refused one; an absent account is created with the entry's currency; a different currency stores the id refused with `"currency"` and returns `(false, "currency", nil)`; otherwise it applies and returns `(true, "", nil)`;
  - `RecordRevision` below `seen` returns wrapped `store.ErrRevisionRollback`;
  - `EnsureAccountCurrency`, `ApplyCredit` and `RecordRevision` return wrapped `store.ErrRestorePending` while `pending`.
- `fakeCutter`: a set of live parents. `CutWhere` runs an optional `hook()`, removes the matches, records `(reason, parents)` and returns the count.
- `countingStore`: wraps `*release.DirStore`, implements `Bucket` (mapping `release.ErrCASConflict` to `ErrConflict`), counts by (op, key), can fail the next N calls per op, and runs an optional `onGet func()` inside `GetIfChanged` before it returns.
- `testPublisher{priv, store, rev}` with `publish(o Object, at time.Time)`, which signs at `rev+1` and puts to `Key`, plus `replay(wire []byte)`, and a log of every signed revision's `ExpiresAt`.
- `simBucket`: an in-memory `Bucket` (ETag is the body's hash) for the simulation. Each `GetIfChanged` takes its answer (fail, or the current body) and a latency from the simulation's script, spends the latency through the fake clock inside the call, and logs `(start, answer)`.

- [ ] **Step 1: Failing tests** in `reader_test.go`, with a fake clock and `tick` called directly (no Run, no sleep):
  - `TestNewReaderRefuses`: nil store, nil state, short key, empty label and label `a/b` each give an error.
  - `TestLeaseMaxAgeMatchesRelay`: `LeaseMaxAge == relay.LeaseMaxAge`.
  - `TestServingBeforeFirstRead`: `ErrNoAuthority`; every lookup is false.
  - `TestAcceptAndServe`: publish, tick. `Serving()` is nil and `AppCredential` finds the key.
  - `TestLeaseBoundaries` (Review Focus 1): accept at T, then make reads fail. At T+15m `Serving` is nil; at T+15m+1ns it is `ErrLeaseLapsed`. The next tick calls `CutWhere("lease", all)`, and the fake cutter has no parents left.
  - `TestExpiryBoundary`: the bucket keeps answering 304 on the same object. At `ExpiresAt - 1ns` Serving is nil; at `ExpiresAt` it is `errors.Is(err, ErrExpired)`, and the next tick cuts all.
  - `TestResignedObjectKeepsLeasePast16Min` (§17): the publisher re-signs every 15 min and ticks run every minute for 40 min. Serving is nil at every tick, the GET count is exactly 40, and the fake cutter recorded no cut.
  - `TestFailedReadKeepsPreviousMap` (§17): accept, then 10 failed reads. The key still resolves and `Serving` is nil until the lease boundary.
  - `TestRefusedObjectRenewsNothing` (Review Focus 2): accept rev 5 at T, then replace the bucket object, at T+1m, with each of the following in turn:
    - a wrong-key object;
    - an object signed under another domain;
    - a replayed rev 4.
    - Then tick each minute while the bucket keeps the bad object. Every read is a 200 (the ETag sent is rev 5's), the held revision stays 5, `Serving` lapses at T+15m+1ns, and the tick's codes carry `unverifiable` or `rollback`.
  - `TestRollbackRefusedAcrossRestart` (Review Focus 3): Reader A accepts rev 7, so the fake's `seen` is 7. Reader B, a new Reader on the same fake state with the bucket replaced by rev 6, holds nothing and answers `ErrNoAuthority`. With rev 7 put back, B accepts it, because an equal revision is fine.
  - `TestRollbackRefusedBelowHeldRevision` (Review Focus 3): Reader A accepts rev 7 at T. `setSeen(5)` lowers the persisted floor under the running Reader, and the bucket is replaced by a valid rev 6. At the next tick A still holds 7, `r.etag` is still rev 7's, `lastOK` is still T, `RecordRevision` was not called, and the code is `rollback`. Comparing with `seen` alone accepts 6, so this test is the witness for the held floor.
  - `TestRecordRevisionFailureRefuses`: `RecordRevision` fails on rev 8. Nothing is swapped, nothing is renewed, and the remembered ETag is unchanged. The next tick retries and accepts.
  - `TestSeenRevisionFailureRefuses`.
  - `TestRemovedKeyStopsWithinLeaseBound` (§18.2 plan 2's finish line):
    - Bucket readable: publish without app A. At the next tick, `AppCredential` and `ParentLive` for A are false and `CutWhere("authority")` cut exactly A's parent.
    - Bucket failing after the removal was published: A keeps working until the lease lapses, at most 15 min after the last good read, and then `Serving` fails.
  - `TestGenerationRemovedCutsParent`.
  - `TestUnchangedRenewsWithoutRebuild`: an unchanged answer renews and does not rebuild the view (pointer-equal snapshot view). The `Get` fallback is plan 3's adapter test.
  - `TestReadOnce`: one call reads, folds and heartbeats as a tick, cuts nothing, and returns the read error (`no_object` on an empty bucket).
  - `TestRunNilCutterFailsClosed`.
  - `TestRunTicksUntilCancel`: `Run` with an injected tick channel (unexported field `ticks <-chan time.Time`) handles three ticks, then returns on cancel.
  - `TestTickOrder` (Review Focus 6), one table. Each row sets up through `testPublisher`, the fakes and their hooks, runs ticks, and asserts on the snapshot, `r.etag`, the fake cutter's records, the fake state's call log and the tick's codes. Rows marked *(fold)* gain their `ApplyCredit` assertions in Task 4, when the fold exists; Task 3 writes their other assertions.

    | Row | Setup and the tick under test | Asserts | Fails if |
    |---|---|---|---|
    | lapse-then-304 | accept rev 1 at T; reads fail T+1m to T+15m; the T+16m read is a 304 | at T+16m one `CutWhere("lease", all)`, and its hook sees `lastOK == T`; after the tick `Serving` is nil and `lastOK` is T+16m | `commit` skips step 1 |
    | lapse-then-200 | as above, but T+16m is a 200 with rev 2 | the `"lease"` cut's hook sees rev 1 held; rev 2 is held after | the cut runs only on the new state |
    | lapse-during-record (R2 P1) | accept rev 1 at T; reads fail; the T+15m read is a 200 with rev 2, parents unchanged; the fake state's hook moves the clock to T+15m+1s inside `RecordRevision` | one `CutWhere("lease", all)`, whose hook sees rev 1 held and `lastOK == T`; then rev 2 held and `Serving` nil | `commit` judges the held state on a clock sampled before the store calls |
    | lapse-during-restore-check-304 (R2 P1) | as above, but the T+15m read is a 304 and the hook moves the clock inside `RestorePending` | as above, then rev 1 held with `lastOK` T+15m | as above |
    | expired-then-200 | accept rev 1, then 304s until its `ExpiresAt` passes between ticks; the next read is a 200 with a fresh rev 2 | `CutWhere("expired", all)` with rev 1 held, then rev 2 held | the cut runs only on the new state |
    | expires-during-get *(fold)* | rev 1 held; the bucket holds rev 2 with `ExpiresAt = T+30s` and two new credits; `onGet` moves the clock from T to T+30s | rev 1 still held, `r.etag` rev 1's, `RecordRevision` not called, code `expired`; Task 4: no `ApplyCredit` for rev 2's credits | `Verify` uses t0 |
    | expires-during-record *(fold)* | as above, but the fake state's hook moves the clock to T+30s inside `RecordRevision` | rev 1 still held, code `expired`; Task 4: no `ApplyCredit` for rev 2's credits | `commit` skips step 2 |
    | expires-during-fold *(fold)* | rev 2 accepted with credits a, b; the hook moves the clock past `ExpiresAt` inside `ApplyCredit(a)` | Task 4: b not applied, `foldedRev` unchanged | the fold gates once on a stale clock |
    | pending-nothing-held *(fold)* | `setPending()`; the bucket holds rev 3 | `RecordRevision` not called; `Serving` is `ErrNoAuthority`; code `restore_pending`; Task 4: no `EnsureAccountCurrency` or `ApplyCredit` | `RecordRevision` runs while pending (R7) |
    | pending-check-fails *(fold)* | flag clear, but `RestorePending` returns an error; the bucket holds rev 3 | as pending-nothing-held | an error is read as not pending |
    | pending-held | rev 5 accepted; `setPending()`; the bucket holds rev 6 | `RecordRevision` not called; rev 5 held; `r.etag` rev 5's; `lastOK` unchanged; code `restore_pending` | as above |
    | confirm-then-tick *(fold)* | continue the previous row; `confirm()` | the next tick calls `RecordRevision(6)` while the hook sees rev 5 held, then holds rev 6; Task 4: that tick's call log has `RecordRevision(6)` before its first `EnsureAccountCurrency` | acceptance before persistence |
    | pending-races-record | `pending` false at the sample; `RecordRevision` returns wrapped `store.ErrRestorePending` | code `restore_pending`, not `state_failed`; nothing swapped; the next tick, with the error cleared, accepts | a racing flag is a state failure |
    | floor-raced | `RecordRevision` returns wrapped `store.ErrRevisionRollback` | code `rollback`; nothing swapped | the store's floor is ignored |
  - `TestSnapWrittenOnlyByCommit` (guard): parses the package's non-test files with `go/parser` and finds exactly one `Store`, `Swap` or `CompareAndSwap` call on `r.snap`, inside `commit`. A second writer fails this test whatever scenario it slips through.
  - `TestLeaseInvariantSimulation` (`sim_test.go`; stopping rule 2), below.

  **The simulation.** One goroutine and a seeded `math/rand/v2` source, so a run is a function of its seed. Seeds 1 to 200 with 400 steps each (20 seeds under `-short`); `INFERENCE_SIM_SEED=n` replays one. A failure prints the seed, the step and the last 40 actions.
  - The world: a fake clock that moves only through `advance(d)`; `simBucket`; `fakeState` with its hook; the fake cutter as the flight registry; `testPublisher`; a Reader for `box-1`.
  - Each step draws one action:
    - publish: a re-sign, a change that drops an app or a generation, a short-lived object (`ExpiresAt` 1 s to 2 min after signing), `gateway_box` another box, a replay of an older wire, garbage, or a delete;
    - script the bucket's next answers: fail with a drawn probability, and a GET latency;
    - script store latencies for `RestorePending`, `SeenRevision` and `RecordRevision`, or an error from one of them; `setPending()`; `confirm()`;
    - admit a flight on a parent of the held view, under plan 1's rule: registered only if `Serving()` is nil and `ParentLive` holds at that instant;
    - advance the clock: usually 60 s, sometimes 0 to 20 min;
    - tick.
  - Latencies are drawn from 0, 1 to 10 s, and 1 to 16 min, so lapses and expiries land inside a GET, inside each store call, and on the 15-minute boundary. Every latency is spent through `advance` inside the bucket or state call, and those calls also admit flights mid-tick.
  - **The oracle** runs after every `advance` and every step. The clock moves only in `advance` and the held state only in `commit`, which makes no store call, so by monotonicity this sees every lapse:
    - `Serving()` not nil: every live flight is marked doomed;
    - `Serving()` nil: no doomed flight is live. This is the invariant;
    - `Serving()` nil: the held revision's `ExpiresAt`, from the publisher's log, is after now, and `simBucket` logged a GET that started at most 15 min ago and answered 200 or 304. This checks `leaseLive` from outside, so the oracle does not trust the function it guards.
  - **Coverage**, so the run is not vacuous. Across all seeds the test requires at least 50 each of: a lapse first seen inside a GET or a store call and followed by an install in the same tick (the R2 P1 case); a 304 renewal after a lapse; an accepted 200 after a lapse; an object expiring inside a tick; a doomed flight cut; a refused 200.
- [ ] **Step 2: Run** `go test ./internal/inference/authority -run 'NewReader|LeaseMaxAge|Serving|Accept|Lease|Expiry|Resigned|FailedRead|Refused|Rollback|RecordRevision|SeenRevision|RemovedKey|Generation|Unchanged|ReadOnce|Run|TickOrder|SnapWritten' -count=1` (`Lease` also selects the simulation). Expect FAIL.
- [ ] **Step 3: Implement** `reader.go`. The `fold` and `heartbeat` stubs do nothing until Tasks 4 and 5.
- [ ] **Step 4: Run** the same command. Expect PASS.
- [ ] **Step 5: Mutation checks:**
  1. renew on a refused 200;
  2. ignore a `RecordRevision` error;
  3. `<=` changed to `<` in the lease check;
  4. compare the new revision with `seen` only (`TestRollbackRefusedBelowHeldRevision`);
  5. skip `commit`'s step 1 (rows lapse-*, the simulation);
  6. `commit` judging `prev` at the tick's t1 instead of its own instant (rows lapse-during-*, the simulation);
  7. renew a 304 in `tick` with `r.snap.Store`, bypassing `commit` (`TestSnapWrittenOnlyByCommit`, the simulation);
  8. skip the `revoked` cut;
  9. `Verify` with t0 (row expires-during-get);
  10. drop the pending check in `candidate` (rows pending-*);
  11. map a racing `store.ErrRestorePending` to `state_failed` (row pending-races-record).
- [ ] **Step 6: Commit** `inference: the authority reader, lease and rollback refusal`.

### Task 4: The fold: currencies, credits once by id, and the box and restore gates (Opus; per-task Astra review: billing; Fable second review)

**Files:** Create `fold.go`, `fold_test.go`.

**Interfaces — Consumes:** Task 3's `State` and `Reader`, and plan 1's
`store.CreditEntry{ID, Account, Currency string; Amount Micro; At time.Time}`,
`store.ErrCurrencyMismatch` (R14) and `store.ErrRestorePending` (R6).

**Produces** (unexported): `func (r *Reader) fold(ctx context.Context, pending bool) error`.
`pending` is the tick's `RestorePending` sample. The fold reads the clock itself.

The rule:

1. **Gate.** Fold only when all of these hold:
   - a view is held;
   - `r.now()`, sampled here, is before `view.obj.ExpiresAt`;
   - `view.obj.GatewayBox == BoxLabel`;
   - `foldedRev < view.obj.Revision`;
   - `pending` is false. While it is set the tick already carries `restore_pending` (R7).

   Before each `EnsureAccountCurrency` and `ApplyCredit` call the expiry is checked again against a fresh `r.now()`. Once it has passed, the pass stops as "not yet": nothing more is applied and `foldedRev` is unchanged.

   The lease does not gate the fold. A lapsed lease with a verified, unexpired object still folds that object's credits. The object is authentic and still inside its signed life, and folding only adds what the console signed. An expired object folds nothing.
2. **Currencies.** For each account in `Accounts`, in sorted sqid order, call `EnsureAccountCurrency`. Its error decides (R14):
   - `store.ErrCurrencyMismatch`: the account is fixed to another currency. That is an outcome, not a failure. Its credits still go to `ApplyCredit`, which refuses them durably. The box log names the account once per Reader life.
   - `store.ErrRestorePending`: the flag was set after the tick's sample. The pass stops as "not yet" (R6).
   - Any other error: the account is failed for this pass and its credits are skipped. The box log names it, and the tick gains `fold_failed` with a count.
3. **Credits.** Sort by `(At, ID)`. Skip the credits of failed accounts, and call `ApplyCredit` for the rest.
   - A non-empty `refused` is logged once per id per Reader life. Plan 1 returns the stored refusal on every replay, so the return value cannot tell a first refusal from a replay. An in-memory set, `r.refusalLogged map[string]bool`, does that. After each completed pass it is pruned to the ids in the folded object, so it stays bounded by the 90-day credit list. The durable record is the store's; the heartbeat reports it through `credits_refused`.
   - `store.ErrRestorePending` stops the pass as "not yet". Any other error is `fold_failed`.
4. **Bookkeeping.** `foldedRev = Revision` only when the pass completed with no operational error. A currency mismatch and a refused credit are outcomes and do not hold it back. Otherwise the next tick retries the whole fold. That costs no bucket call, because the store skips applied ids.

`foldedRev` lives in memory and starts at 0, so a restarted Reader refolds
its first object. Folding is idempotent by id (§8.8).

- [ ] **Step 1: Failing tests** in `fold_test.go`:
  - `TestCreditsAppliedOnceByID` (Review Focus 4):
    - three credits across two accounts, the same object read and folded 5 times (forcing `foldedRev = 0` between ticks): each id is applied exactly once and the balances equal the sum;
    - a new Reader on the same fake state: no new applications;
    - `fakeState.resetApplied()` and balances (an `inference.db` restore), with the same object: each id applied once again, and the balances equal the sum.
  - `TestConsoleRestoreThenNewCredit` (§17): object N holds credits {a, b}. Object N+1 comes from a restored console and holds {a} plus a new credit c with a fresh id. Only c is applied, at the tick that accepts N+1. Folding N+1 again changes nothing.
  - `TestWrongCurrencyRefusedOnce` (R14), through published objects only: rev 1 has account X in `eur` with credit a; it folds, and X is fixed to `eur`. Rev 2 has X in `usd` with credit b (`usd`), which is consistent by shape. At its tick:
    - `EnsureAccountCurrency(X, "usd")` returned `ErrCurrencyMismatch`, and `ApplyCredit(b)` was still called;
    - the fake holds b refused with `"currency"`; X's balance is a's alone, in `eur`;
    - `foldedRev` is 2, and the tick has no `fold_failed`.
    - Revs 3 to 5 re-sign the same content. Each refold calls `ApplyCredit(b)` again, which returns the stored `(false, "currency", nil)`, and the refusal log line for b has appeared exactly once.
    - Skipping a mismatched account's credits fails the second bullet; dropping the logged set fails the last.
  - `TestEnsureCurrencyErrorSkipsAccountOnly`: `EnsureAccountCurrency` fails for account X with a plain error (not a mismatch). X's credits are not applied at that tick, and Y's are. The tick has `fold_failed` and `foldedRev` does not advance. The next tick, with the error cleared, applies X's.
  - `TestUnsignedNeverFolded` (Review Focus 4, §17 "nothing folded that the console did not sign"):
    - a credit inside an object signed by another key;
    - a well-formed but unsigned object at `Key`;
    - a credit-shaped JSON at `ledgers/<acct>/inference.json` and at `control/inference/credits.json`.
    - After 10 ticks, `ApplyCredit` was never called with those ids, and the `countingStore` shows no read of any key but `Key` and the heartbeat key, and no `List`.
  - `TestTickOrder`'s *(fold)* rows (Task 3): add their `ApplyCredit`, `EnsureAccountCurrency` and call-order assertions. They cover R7 (nothing recorded or folded while pending; record, then accept, then fold after confirm) and the expiry re-gates.
  - `TestFoldRestorePendingIsNotYet` (R6): `ApplyCredit` returns `store.ErrRestorePending` after the gate; `foldedRev` is unchanged, and the next tick, with it cleared, applies the credit.
  - `TestNoFoldOnExpiredView`.
  - `TestWrongBoxAllFiveEffects` (Review Focus 5, §7):
    - `gateway_box: "other-box"`: `Serving` is `ErrWrongBox`; `CutWhere("box", all)` emptied the fake cutter; no fold call; `errors.Is(r.Serving(), ErrWrongBox)` holds for plan 5; the heartbeat at `HeartbeatKey(BoxLabel)` was written on the first tick with `wrong_box`.
    - Repeat with `gateway_box: ""`.
    - Then publish with the right box: the next tick folds and serves.
- [ ] **Step 2: Run** `go test ./internal/inference/authority -run 'Credits|ConsoleRestore|WrongCurrency|EnsureCurrency|Unsigned|RestorePending|ExpiredView|WrongBox|TickOrder' -count=1`. Expect FAIL. The heartbeat assertion in `TestWrongBoxAllFiveEffects` is written now and passes after Task 5; mark it with `t.Skip("Task 5")`, and Task 5 removes the skip.
- [ ] **Step 3: Implement** `fold.go`.
- [ ] **Step 4: Run** the same command. Expect PASS, except the skip.
- [ ] **Step 5: Mutation checks:**
  1. fold on a wrong box;
  2. fold while pending;
  3. treat a `RestorePending` error as not pending (row pending-check-fails);
  4. advance `foldedRev` despite an error;
  5. apply credits for an account whose `EnsureAccountCurrency` failed operationally;
  6. skip `ApplyCredit` for a mismatched account;
  7. drop `refusalLogged`;
  8. gate once at the start of the pass, with no per-call re-check (row expires-during-fold);
  9. fold an expired view.
- [ ] **Step 6: Commit** `inference: fold currencies and credits once by id`.

### Task 5: The heartbeat (Opus; per-task review: none, it is display-only per §7.2 and covered by the whole-branch review)

**Files:** Create `heartbeat.go`, `heartbeat_test.go`. Remove Task 4's
skip.

**Interfaces — Consumes:** `State.HeartbeatFacts`
(`store.HeartbeatFacts{Balances, CreditsApplied, CreditsRefused, OpenGrants, AtHoldSettlements24h}`).
Relay precedent: `internal/relay/authority.go:99-156`.

**Produces:**

```go
func HeartbeatKey(box string) string // HeartbeatPrefix + box + ".json"
type Heartbeat struct {
    V                    int                       `json:"v"` // 1
    Box                  string                    `json:"box"`
    ReadAt               time.Time                 `json:"read_at"` // last SUCCESSFUL read (lease clock), zero if none
    AuthorityRevision    uint64                    `json:"authority_revision"`
    CreditsApplied       map[string][]string       `json:"credits_applied"`
    CreditsRefused       map[string][]string       `json:"credits_refused,omitempty"` // additive (R3)
    Balances             map[string]HeartbeatBalance `json:"balances"`
    OpenGrants           map[string]int            `json:"open_grants"`
    AtHoldSettlements24h int                       `json:"at_hold_settlements_24h"`
    AuthorityError       string                    `json:"authority_error"`
    WrittenAt            time.Time                 `json:"written_at"`
}
type HeartbeatBalance struct {
    Currency  string          `json:"currency"`
    Available inference.Micro `json:"available"` // decimal string on the wire
}
func DecodeHeartbeat(key string, raw []byte) (Heartbeat, error) // v==1 and Box matches the key, for plan 4
// The Code* constants are declared in reader.go (Task 3).
const HeartbeatMinGap, HeartbeatMaxGap = time.Minute, 10 * time.Minute
```

**The write rule.** On every tick, whatever the read outcome, the
heartbeat is built. That is §7's "heartbeats on every tick whatever its
read outcome", read together with §7.2's "on change". It is written when
any of these holds:

- nothing has been written yet;
- its content key differs from the last written one and `now - lastWrite >= HeartbeatMinGap`. The content key is the JSON with `read_at` and `written_at` zeroed;
- `now - lastWrite >= HeartbeatMaxGap`.

If `HeartbeatFacts` fails, the per-account maps are kept from the last
good facts and the error gains `facts_failed`.

**The write itself.** Put with `ifMatch = r.hbETag`, which is `""` before
the first write. On `ErrConflict`, or when the first create-only Put finds
the object present: `GetIfChanged(key, "")` for the ETag and Put once more.
A failed write is logged, and the next tick tries again. The relay's
`WriteHeartbeat` Gets before every Put (`relay/authority.go:128-155`);
this one does not, so §10's "heartbeat PUTs" row stays one request per
write.

**Error order** in `authority_error`: `wrong_box`, then
`no_object`/`read_failed`/`unverifiable`/`expired`/`rollback`/`state_failed`
from this tick, then `lease_lapsed` or `expired` from `Serving`, then
`restore_pending`, then `fold_failed`, then `facts_failed`. Each is
`<code>: <detail>`, and the detail never names an account, an app or a
label.

- [ ] **Step 1: Failing tests** in `heartbeat_test.go`:
  - `TestHeartbeatShapeIsSpec72`: the JSON keys equal §7.2's set plus `credits_refused`, and `available` is a string.
  - `TestHeartbeatFirstTickBeforeConfigured` (§7 step 1): no object in the bucket (`no_object`). The first tick writes `control/inference-ack/<label>.json` with box = label and revision 0.
  - `TestHeartbeatReadAtIsLeaseClock`: after reads fail for 20 min, `read_at` is still the last good read, not the wall clock.
  - `TestHeartbeatGaps`: over a simulated 2 h with a re-sign every 15 min, consecutive writes are never under 60 s apart and never over 10 min apart. A content change (a new credit applied) is written at the next tick.
  - `TestHeartbeatOnePutPerWrite`: after the first write, each write is exactly one PUT and no GET. A concurrent foreign write to the key (a CAS conflict) gives one GET and one more PUT, and the next write is back to one PUT.
  - `TestHeartbeatErrorCodes`: one row per code, with its detail free of the test's account and app names. The `restore_pending` row has no object held and still writes the code (R7).
  - `TestHeartbeatFactsFailureKeepsLastMaps`.
  - `TestDecodeHeartbeatChecksKey`: a body whose `box` differs from the key's label is an error.
- [ ] **Step 2: Run** `go test ./internal/inference/authority -run 'Heartbeat|WrongBox' -count=1`. Expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same command. Expect PASS.
- [ ] **Step 5: Commit** `inference: the gateway heartbeat`.

### Task 6: `Run` and the request budget (Opus; per-task Astra review: production storage, polling budget)

**Files:** Create `budget_test.go`. `reader.go` (`Run`) is final here.

**Interfaces — Consumes:** Tasks 3 to 5, `countingStore`, `testPublisher`.
Paul's rule of 2026-10-25 (§10).

**§10's gateway rows, which this test pins.**

- **Authority GET:** 1,440 a day. That is one conditional GET per tick, whatever the answer.
- **Heartbeat PUTs:** 144 to 1,440 a day.
- **Nothing else.** No LIST, no Delete, no other key, and no change-index scope.

The console's rows and the joint count are plan 4's (§10's last
paragraph, §17 end to end).

**Every underlying request is counted.** `countingStore` sees only the
Reader's calls, but `DirStore.Put` can make its own change-index GET and
CAS PUT on `control/changes.json` when the index is enabled and the key is
in a change scope (`store.go:536-545`, `changeindex.go:192-207`).
`DirStore.Requests` counts those too (`requestcount.go:21-28`). So the
fixture, `budgetBucket` in `fakes_test.go`, reconciles the two:

```go
type budgetBucket struct {
    gw   *release.DirStore // the Reader's: EnableChangeIndex(), Requests set
    pub  *release.DirStore // the publisher's: same root, its own Requests
    wrap *countingStore    // wraps gw; the Reader's Bucket
}
func newBudgetBucket(t *testing.T) *budgetBucket
// diff lists each (op, s3meter class), over all five ops and six classes, where
// gw.Requests differs from wrap's forwarded calls mapped through s3meter.ClassOf
// (GetIfChanged is GetObject, Put is PutObject). Empty means they reconcile.
func (b *budgetBucket) diff() []string
```

`wrap` counts an injected failure apart from forwarded calls, because it
never reaches `gw`. The publisher writes only through `pub`, between
acknowledged ticks, so its requests are never the Reader's.

- [ ] **Step 1: Failing tests** in `budget_test.go`. First the fixture's own witness, `TestBudgetFixtureSeesInternalRequests`: a `Put` through `wrap` to `control/certs/x.json`, which is in a change scope, makes `diff()` non-empty; a `Put` to `HeartbeatKey("box-1")` leaves it empty. Then the budget tests, with a fake clock, the injected tick channel, `Run` in a goroutine, and each tick acknowledged through a test hook. There is no sleep.
  - `TestRequestBudgetQuietDay`: three enabled apps in two accounts, and the publisher re-signs every 15 min (96 publishes) with no content change but the revision. Over 1,440 ticks:
    - GET at `Key` is exactly 1,440;
    - GET at the heartbeat key is at most 1;
    - PUT at the heartbeat key is between 144 and 1,440 (record the measured number in the commit body);
    - no other (op, key) pair is counted;
    - `b.diff()` is empty, `control/changes.json` does not exist, and `release.ChangeScope` reports false for `Key` and for `HeartbeatKey(label)`;
    - `pub.Requests` shows exactly 96 PUTs at class control, one per publish;
    - `Serving()` is nil at every tick.
  - `TestRequestBudgetCreditAndEnable`: the quiet day, plus at minute 300 a credit for account 1 and at minute 600 a new app enabled (each publish is a new revision). Then:
    - GET at `Key` is still exactly 1,440;
    - the credit is applied exactly once, at tick 301;
    - the new app's key resolves at tick 601;
    - the heartbeat PUTs at ticks 301 and 601 (content changed) fall inside the gap rule;
    - the PUT total stays within 144 to 1,440;
    - `b.diff()` is empty.
  - `TestRequestBudgetBucketDown`: reads fail from minute 100 to minute 130, so the last good read is at minute 99. One GET per tick is still attempted (forwarded plus injected failures), with no retry storm. `Serving` is still nil at minute 114 (exactly 15 min) and fails just after it. The tick at minute 115 cuts everything, and service resumes at the first good read, at minute 131. `b.diff()` is empty.
- [ ] **Step 2: Run** `go test ./internal/inference/authority -run 'RequestBudget|BudgetFixture' -count=1`. Expect FAIL until `Run` handles the seam, then PASS.
- [ ] **Step 3: Commit** `inference: pin the gateway's authority request budget`.

### Task 7: Contract with plan 1, race and cross-builds (Opus)

**Files:** Create `contract_test.go`.

**Interfaces — Consumes:** plan 1's `store.Open` (with `store.OpenOptions`, R2), `*store.Store` with `SetRestorePending` and `ConfirmRestore`, `inference.Authority`, and `*inference.Server` (for the `Cutter` assertion).

- [ ] **Step 1: Compile-time assertions** in `contract_test.go`:

  ```go
  var _ inference.Authority = (*Reader)(nil)
  var _ State = (*store.Store)(nil)
  var _ Cutter = (*inference.Server)(nil)
  ```
- [ ] **Step 2: `TestReaderAgainstRealStore`:** `store.Open(ctx, t.TempDir()+"/inference.db", store.OpenOptions{})`, with a `DirStore` bucket and a fake cutter.
  - Publish two accounts with three credits; tick; the store's `HeartbeatFacts` shows the balances and the applied ids.
  - Close and reopen the store, make a new Reader and tick: no id is applied twice, and `SeenRevision` refuses a replayed lower revision.
  - A wrong-currency credit, published as in `TestWrongCurrencyRefusedOnce`, is refused, stays refused across a refold, and appears in `credits_refused`.
- [ ] **Step 2b: `TestStateContract`:** one call script, run against `fakeState` and against a real `*store.Store`, with every return compared (booleans and reasons equal, errors by `errors.Is` class). The script: `EnsureAccountCurrency(X, eur)`, then `(X, usd)` (mismatch); `ApplyCredit` of a `eur` credit twice; of a `usd` credit on X twice (refused, then the stored refusal); `RecordRevision(5)`, then `(4)` (`ErrRevisionRollback`); `SetRestorePending`, then `ApplyCredit`, `RecordRevision(6)` and `EnsureAccountCurrency` (each `ErrRestorePending`); `ConfirmRestore`, then `RecordRevision(6)` (nil). This pins the fake the fold tests rely on to plan 1's contract.
- [ ] **Step 3: Run** `go test ./internal/inference/authority -count=1` (the whole package, once), then `go test -race ./internal/inference/authority -count=1` once. The race run covers `TestConcurrentLookupsDuringTicks`, added here: 8 goroutines call the six lookups and `Serving` while ticks swap views and lapse the lease.
- [ ] **Step 4:** `go vet ./internal/inference/authority`, `GOOS=darwin go build ./internal/inference/...`, `GOOS=windows go build ./internal/inference/...`.
- [ ] **Step 5: Commit** `inference: authority reader contract with the store`.

### Task 8: Census and code health (controller)

- [ ] **Step 1:** `make census-card`.
  - If `internal/inference/authority` is already in `go list -deps .`, because plan 3 has wired `carlos inference serve` on this branch, write the CLAIMS file. Each new unit reads `control/inference/authority.json` (any platform box can write it; the unit verifies the signature against `CARLOS_RELEASE_PUBKEY` and the domain before use, and refuses rollback through `inference.db`). Then `make census-propose NAME=inference-authority CLAIMS=<file>`, and commit the overlay, chain line and card.
  - If it is not yet in scope, say so on the branch. Plan 3's census task then carries this package.
- [ ] **Step 2:** Astra census review (brief from `REVIEW-BRIEF-TEMPLATE.md`), only if step 1 produced a card. Record the verdict on #280 with the tip.
- [ ] **Step 3:** `make code-health`, then `make staticcheck`, then `gofmt -l .`. If any count fell, `make code-health-record`.

### Task 9: Whole-branch review of plan 2 (controller)

- [ ] **Step 1:** Fable whole-branch review of this plan's diff (§18.1: the reader and the fold are Fable-tier), with Astra as the other-family reader. Three rounds at most, stopping at the first round with no P1 (AGENTS.md "Stopping rules"). The brief names Review Focus 1-5, §5.3, §7, §7.2, §8.8 and §10, and carries the plan's round history.
- [ ] **Step 2:** Apply the P2s. P3s, including the bounded-read limit from Task 3, go to the branch's follow-up list.
- [ ] **Step 3:** CI is green on the tip. Report to the controller. Plans 1 to 3 merge with plan 4, not on their own (§18.2).

## Interfaces agreed (controller reconciliation, 2026-11-30)

Settled by R1 to R18 (R16 to R18 ask nothing of this plan) in `2026-11-30-inference-plans-interfaces.md`.
Nothing here imports `internal/release` outside tests (R1).

**Consumes from plan 1:** `inference.Parent`, `AppCredential`, `Alias`,
`Price`, `VendorPrice`, `Micro` (`= store.Micro`), `Authority` with
`AliasNames`; `*inference.Server` as `Cutter`; `store.Open` with
`OpenOptions`, `CreditEntry`, `HeartbeatFacts` (with `CreditsRefused`),
`ErrRestorePending`, `ErrCurrencyMismatch` (R14), `ErrRevisionRollback`,
`SetRestorePending` and `ConfirmRestore` (Task 7's contract test only), and
the `State` methods, `RestorePending(ctx) (bool, error)` included (R2).
The tick and the fold treat `ErrRestorePending` as "not yet" (R6, R7).
The fold treats `ErrCurrencyMismatch` as an outcome and still calls
`ApplyCredit`, relying on its stored-refusal return on replay (R14).

**Produces for plan 3:** `Bucket` and `ErrConflict`, into which plan 3
wires a `release.Store` (R1); `ReaderConfig{Store, Pub, BoxLabel, State,
Now, Logf}` with `Pub` an `ed25519.PublicKey` plan 3 parses from
`CARLOS_RELEASE_PUBKEY` (R1); `NewReader(cfg) (*Reader, error)`, which
refuses an empty or unsafe box label, so plan 3 resolves the label
first; `Run(ctx, cut Cutter)`, started after `NewServer` (R3); `Verify`,
`Key`, `Heartbeat`, `HeartbeatKey`, `DecodeHeartbeat` for the confirm
evidence. The vendor-key watch is plan 3's, not this plan's (R4).

**Produces for plan 4:** `Sign`, `Open` (signature and shape, no expiry,
which is plan 4's `VerifyAnyAge`; R3), `Object` and its shape types
(`App`, `Credential`, `Prices`, `AliasPrices`, `AccountState`, `Credit`),
`Key`, `Domain`, `HeartbeatPrefix`, `Lifetime`, `MaxClockSkew`,
`MaxWireBytes`, `ValidAlias`, `ValidVendor`, `ValidBoxLabel`,
`ValidateAlias(inference.Alias) error` and `ValidatePrices(Prices,
map[string]inference.Alias) error` (R15); `Heartbeat` (with
`credits_refused`), `HeartbeatKey`, `DecodeHeartbeat` and the `Code*`
constants (R3); `(*Reader).ReadOnce(ctx) error` and `ReaderConfig.Now`
as the end-to-end seam (R3).

**Produces for plan 5:** `ErrWrongBox`, `ErrLeaseLapsed`,
`ErrNoAuthority`, `ErrExpired`.

## Spec ambiguities decided here

- **"Heartbeats on every tick" (§7) and "on change, at most once a minute,
  at least every 10 minutes" (§7.2, §10).** The heartbeat is built every
  tick and written on the first tick, on change and on the 10-minute
  floor. "Change" excludes `read_at` and `written_at`; otherwise every
  tick would be a change and every day would cost 1,440 PUTs.
- **A refused 200 is not a successful read** for §5.3's lease. A replayed
  older object therefore stops service at the 15-minute lease, inside the
  table's one-hour bound.
- **An equal revision is accepted.** §7 refuses only "lower".
- **`gateway_box == ""`** (the console runs before `CONSOLE_INFERENCE_BOX`
  is set) is a valid shape and a mismatch for every box.
- **Owned-environment entries** confer nothing in v1.
- **A generation leaving a parent cuts the whole parent** until `rotate`
  exists.
- **Unknown payload fields are refused.** A v1 gateway never ignores a
  signed field it does not understand.
- **Fold gates.** A lapsed lease still folds a verified, unexpired object.
  A wrong box, a pending restore, or an expired object folds nothing.
- **The lease clock is the time before the GET; expiry uses the time
  after it.** Both err towards stopping sooner.
- **A higher revision is not accepted while restore is pending**: it
  cannot be persisted (R7). A 304 on the held view still renews, and an
  equal revision is still accepted; neither claims a new floor.
- **`cached_input` is always on the wire.** Its default is plan 4's.
- **`authority_error` carries codes, not prose,** and no account ids.
  Per-account detail goes to the box log.
- **`Micro`'s home package** is wherever plan 1 defines it.
  `store.CreditEntry.Amount` and `inference.Price` must share that one
  type. This plan writes `inference.Micro`.

## Sibling requests

None beyond R14 and R15. For plan 4: R15 left `ValidatePrices`' arguments
open; they are `(p Prices, aliases map[string]inference.Alias)`, so the
price door passes the would-be full price table and alias set. Plan 4's
publisher should treat `Sign`'s size refusal (`ErrInvalid`, round 2 P2)
as a publish failure it reports, not retries.

For plan 1, no change needed: its lifecycle relies on lock-free lookups
and on a new view being published before the cuts made on it, and
`commit` keeps both. Its one new pre-publish cut (step 1) runs on a held
state `Serving` already refuses, so a racing registration is refused.

## Review history

The budget is three Astra rounds for this plan (AGENTS.md "Stopping
rules", rule 1), stopping at the first round with no P1. Each brief names
the fault families already closed in the spec: the lease and freshness
(§5.3), credits once by id (§8.8), and the signer and its rollback (§6.3,
§7). A finding that reopens one of them goes to Paul under rule 2, not
into a fourth fix.

**Round 1** (Astra, `CODEX-FINDINGS-INFERENCE-PLAN-2-R1.md`): NOT READY,
four P1s, three P2s. P1-1, P1-2 and P1-4 share one answer, the tick
rewritten as one ordered algorithm with one table test.

- P1-1 (renewal erased a lapse): tick step 2 cuts the previous view's lapse or expiry before any renewal or swap; `TestTickOrder` rows lapse-then-304, lapse-then-200 and expired-then-200.
- P1-2 (stale clock across I/O): `Verify` uses t1, sampled after the GET; `accept` re-gates expiry after its store calls; the fold samples its own clock and re-checks before each store call; rows expires-during-get, -record and -fold.
- P1-3 (wrong-currency credits never refused): per R14 the fold treats `ErrCurrencyMismatch` as an outcome and still calls `ApplyCredit`; the fake follows plan 1's stored-refusal contract, pinned by `TestStateContract`; refusal logging is deduplicated by `refusalLogged`; `TestWrongCurrencyRefusedOnce` is rebuilt from published objects.
- P1-4 (R7 not in the tick): step 3 samples `RestorePending` before persistence, `accept` never calls `RecordRevision` while pending, and a racing `ErrRestorePending` is `restore_pending`, not `state_failed`; rows pending-nothing-held, pending-held, confirm-then-tick and pending-races-record.
- P2-5 (nested unknown fields): one `strictUnmarshal` helper, used inside `wirePrices.UnmarshalJSON`; `TestUnknownFieldRefused` has a row for every nested object; mutation 6.
- P2-6 (budget missed in-store requests): `budgetBucket` enables the change index and reconciles the wrapper's counts with `DirStore.Requests`; the publisher has its own store and counter; `TestBudgetFixtureSeesInternalRequests` shows the witness fires.
- P2-7 (no held-revision witness): `TestRollbackRefusedBelowHeldRevision` lowers the persisted floor under a Reader holding 7 and replays 6.
- R15 (from plan 4's round 1): `ValidateAlias` and `ValidatePrices` added to Task 1, called by `valid()`, with `TestValidateAlias`, `TestValidatePrices` and `TestSignUsesSharedValidators`.

**Round 2** (Astra, `CODEX-FINDINGS-INFERENCE-PLAN-2-R2.md`): NOT READY,
one P1, one P2. R1 P1-1 only partly resolved; the other R1 findings resolved.

- P1 (renewal still erased a lapse during store I/O), family "a lease lapse must terminate existing streams", the second round running: **stopping rule 2, third option**, no further tick patch. The invariant (if the lease condition is false at any instant t, every flight registered before t is cut before any renewed lease is exposed) is enforced in one place, `commit`, the only writer of the held state, which judges the held state with `leaseLive` at the renewal instant under `r.mu` and cuts before installing; it is pinned by `TestSnapWrittenOnlyByCommit` and the seeded `TestLeaseInvariantSimulation`, with rows lapse-during-record and lapse-during-restore-check-304 as named witnesses.
- P2 (no witness for `Sign`'s size limit), family "signed projections must satisfy the reader's wire-size limit": `Sign` checks the final wrapper's length and returns `ErrInvalid` above `MaxWireBytes`; `TestSignRefusesOversize` brackets the limit with a shape-valid object; Task 1 mutation 10.
