# Inference plan 4, console tables, signing, doors and CLI: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give the console the inference gateway's whole write side. It
holds per-app enablement keyed by the app's lifetime, mints and delivers
`CARLOS_INFERENCE`, and keeps aliases, prices, credits and the inference
currency. It signs one fenced, revisioned authority object from those
tables every 15 minutes and on change. It stops when it is behind the
bucket, and `carlos inference authority recover` is the way out. Each verb
gets its door and its `carlos inference` command.

**Architecture:** Six console tables (§6.1) are the only source of
authority. `publishInference` projects `authority.Object` from them in the
transaction that also records the revision, signs it with `s.cfg.Key`, and
writes `control/inference/authority.json` with an ETag compare-and-swap.
Every attempt is bound to a policy-writer holding (`policyWriter`,
`policyAttempt`). Enable and disable walk the relay's three phases
(`config`, `publish`, `done`) in `inference_apps` rows, not bucket records.
A one-minute worker (one state machine, Task 4) takes the holding, resumes
unfinished rows, each failure its own, and publishes while the durable
obligation `publish_due` is owed; every trigger raises it and only a
successful fenced Put lowers it. It checks drift when a scope moves. Customer doors follow the relay family,
operator doors `apiSystemOperator`. Off on host-claim consoles.

**Tech Stack:** Go; console SQLite migrations; `release.Store`
(`release.DirStore` in tests); `internal/appconfig`;
`internal/inference/authority` (plan 2) and `internal/inference/creds`
(plan 1); `clireg`.

**Spec:** `docs/superpowers/specs/2026-09-21-platform-inference-design.md`,
revision 8 (approved 2026-11-30). §N below are the spec's; §16 decisions 11
and 12 are rulings and are not reopened. Cross-plan interfaces:
`docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md`. This is
spec §18.2 item 4. It lands on the branch after plans 1 to 3 and merges
with them (§18.2 "Order and switch-on").

## Global Constraints

- **Nothing the console signs is read from the bucket first** (§6, astra
  R1-1). The projection's inputs are console tables only. The bucket's
  object is read for its ETag and verified revision (the CAS and the behind
  gate, §6.3 steps 1-2) and, in `recover` only, for its `accounts` and
  `credits` (§6.3 recover steps 2-3).
- **The projection signs only live identities** (§6, decision 12). A row
  is signed only when `enabled = 1` and an `apps` row has the same
  lifetime, `account_id` and name with `deleted_at = 0`, in an account with
  `deleted_at = 0`. That join is the one place the invariant is enforced.
- **Behind means stop** (§6.3 step 2). While `inference_publish.behind_since`
  is set, nothing but `recover` signs or writes `authority.Key`; enable and
  new credits are refused up front.
- **Every bucket write of an inference operation runs under a policy-writer
  holding**, with `policyAttempt` before each signing and each write,
  retries included (`policylease.go:22-44`). A write that outlived its
  holding is never reported as published.
- **The revision is recorded before the Put**, in the transaction that read
  the tables. A crash between leaves the database ahead of the bucket,
  which is harmless; the other order would make a healthy console read as
  behind. The recorded `content_hash` is the attempt's; only a fenced Put
  that succeeded sets `published_hash` and lowers `publish_due`.
- **A failed publication never suppresses its own retry**, and one app's
  failing bundle never blocks publication for the rest (Task 4's
  obligation, Task 5's row isolation).
- **Off on a host-claim console** (`cfg.HostClaim`), as media conversion is
  (`apimedia.go:167`): the doors carry `gateNoHostClaim`
  (`routedecls.go:56`) and the publisher returns at start (decision 14).
  Claims support would need a classifier and a permit per app entry, as
  `relayPublishGated` has (`claim_relay.go:48-55`); not this plan.
- **Every new entry joins the inventories the gates read**
  (`claimSQLTables`, `claim-routes.txt`, claim fixtures and probes,
  `jobPassFuncs`, `jobLabels`, `startClaimWorker`); the task that adds it
  runs that gate.
- **The app key's secret is never stored, logged or returned.** The console
  keeps its SHA-256 (`creds.NewAppKey`), seals the value to the app's
  sealer, and writes it once through `appconfig.Apply`.
- **Credits:** refused while behind; each id is 128 bits from `crypto/rand`
  (32 hex); the first credit fixes `inference_accounts.currency` in its own
  transaction. `billing_accounts` is read only for the first credit's
  default and never written (§8.1).
- **Request budget** (§10): steady state at the console is one GET plus one
  conditional PUT of `authority.Key` per 15 minutes and no LIST. No bundle
  reads on a timer, no `bumpSerial`, heartbeat reads only on `status` and
  `credit`. Lease renewals are the policy writer's own.
- **Switch:** `CONSOLE_INFERENCE_URL`, an `https://` origin with no path, is
  the readiness fact (§5.2); `CONSOLE_INFERENCE_BOX` names the gateway box.
  With either unset the publisher idles and `enable` refuses with Task 0
  copy. Dev first (§18.2). No production change in this plan.
- Go rules (AGENTS.md "Writing Go here"): ctx passed on; CLI functions
  return errors, never `log.Fatal` or `os.Exit`; tests wait on a seam
  (`s.inferenceNow`, `s.inferenceTick`, plan 2's `ReadOnce`), never
  `time.Sleep`; `errors.Is`/`errors.As`; no function over 300 lines, no
  file over 3,000, one concern per new console file. `make code-health`
  before pushing.
- Copy (CLI output, door refusals, the docs section) is the text approved
  in Task 0, pinned by `approved_inference_copy_test.go`. No em dashes.
- **Verification budget, every task:** targeted `-run` tests on the touched
  packages only (never the whole `internal/console` package locally);
  `-count=1` once plus one `-race` run of the same selection; mutation
  checks only on refusal, security, termination and lifecycle paths, about
  10 at most per task; `GOCACHE` at its default; CI runs the full suite.
- Commit subjects under 80 characters, a body, trailer
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`; stage by path.

## Review Focus

1. **The behind gate at its edge.** A bucket revision equal to
   `inference_publish.revision` re-signs at +1; one higher sets
   `behind_since` and writes nothing; an unverifiable object at any
   revision counts as 0 and is overwritten. Test in Task 4
   (`TestInferencePublishBehindEdge`).
2. **Only live identities are signed.** A trashed app, an app purged
   through `forgetAppTx`, a reaped account, a row orphaned by a delete that
   skips both, and a same-name app recreated with a new lifetime: none is
   signed. A restored trashed app returns with its existing key. Tests in
   Tasks 2 and 4.
3. **Recover is final for old keys.** After `recover`, no credential that
   existed before it ran appears in any object the console signs, and a
   gateway that has seen the new revision refuses an older object replayed
   into the bucket. A currency conflict writes nothing. Tests in Tasks 7
   and 11.
4. **The publisher's lifecycle.** No bundle write or Put before the tick
   holds a holding; a Put cut off by its holding, failed a minute after a
   good one, or forced by `recover` and failed, lowers no `publish_due` and
   is retried next tick (`TestInferencePublishObligationSim`); one app's
   permanently failing bundle delays no other app's publication; a disable
   racing a re-sign wins. Tests in Tasks 4, 5 and 7.
5. **Identity changes are refused in the store transaction**, not only by
   the handler. `RenameAppIn`, `UndoRenameAppIn`, `MoveAppChecked` and
   `console move-app` on an app whose row is enabled or not `done` write
   nothing; after a finished disable they proceed. Test in Task 2.

---

## File structure

| File | Responsibility |
|---|---|
| `internal/console/inference_store.go` (new) | `migrateInference`, the six tables, row types, reads and writes, the currency rule, credit insert, orphan cleanup |
| `internal/console/inference_identity.go` (new) | `errInferenceEnabled`; `inferenceIdentityHeldTx`, called by rename and move |
| `internal/console/inference_publish.go` (new) | Projection, content hash, `publishInference`, `StartInferencePublisher` |
| `internal/console/inference_ops.go` (new) | Readiness, enable, disable, resume, drift |
| `internal/console/inference_recover.go` (new) | `inferenceRecoverPlan`, `inferenceRecover` |
| `internal/console/apiinference.go` (new) | Customer doors: enable, disable, app status, account status, models |
| `internal/console/apiinference_ops.go` (new) | Operator doors: credit, credit wait, alias, price, recover; `apiInferenceOperator` |
| `internal/console/inference_copy.go` (new) | Task 0 approved door copy as constants |
| `internal/console/store.go` | `forgetAppTx`, `ReapAccount`, `renameAppIn`, `moveApp`, `migrateFeatures` |
| `internal/console/appsettings.go` | `renameAdvice` and `moveAdvice` learn `errInferenceEnabled` |
| `internal/console/fleetsecretskey.go`, `teamenv.go` | `CARLOS_INFERENCE` is a minted, platform-managed var |
| `internal/console/server.go`, `cmd/console/main.go` | `Config.InferenceURL`, `Config.InferenceBox`; seams and locks |
| `internal/console/routedecls.go`, `svcroutes_test.go` | Ten doors, each `gateNoHostClaim`; `closedDoors`, `mintDoors` |
| `internal/console/claim_workers.go`, `jobs.go`, `cmd/console/main.go` | The publisher worker, its label, its `startClaimWorker` line |
| `internal/console/store_gate.go`, `claim_invariant_test.go` | `claimSQLTables` for the six tables; `claimWriterReasons["sql/inference_apps"]` |
| `internal/console/jobs_test.go`, `testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`, `claim_invariant_probes_worker_test.go` | The worker's `jobPassFuncs` entry, census line, fixture and probe |
| `internal/appconfig/configack.go`, `sync.go`, `syncexec.go`, `renderheld.go` | `InferenceIdentity` in the ack |
| `inference_console_cmd.go` (new, root), plan 3's `inferenceCommand()` | Customer and operator verbs |
| `approved_inference_copy_test.go` (new, root) | Pins the approved strings |
| `parity/parity.tsv`, `parity/packages.tsv`, `parity/cli.tsv`, `docs/parity.md`, `docs/site/cli.md` | Rows, package, docs |
| `internal/console/inference_*_test.go`, `apiinference*_test.go` (new) | Witnesses, the budget test and the end-to-end test |

**There is no browser UI in this plan.** Inference has no console page, so
the AGENTS.md UX pass covers the CLI's human output only (Task 0).

### Doors

| Door | Allow | Gate in handler | Verb |
|---|---|---|---|
| `POST /api/cli/apps/{account}/{app}/inference/enable` | `svcrole.Set{}` | `apiPerson`, `apiAccountApp` | `enable` |
| `POST /api/cli/apps/{account}/{app}/inference/disable` | `svcrole.Set{}` | `apiPerson`, `apiAccountApp` | `disable` |
| `GET /api/cli/apps/{account}/{app}/inference` | `svcrole.Allow(svcrole.Admin)` | `apiAccountApp` | `status -app` |
| `GET /api/cli/accounts/{account}/inference` | `svcrole.Set{}` | `apiAccount` | `status` |
| `GET /api/cli/accounts/{account}/inference/models` | `svcrole.Set{}` | `apiAccount` | `models` |
| `POST /api/cli/system/inference/credits` | `svcrole.Set{}` | `apiInferenceOperator` | `credit` |
| `GET /api/cli/system/inference/credits/{id}` | `svcrole.Set{}` | `apiInferenceOperator` | `credit` (wait) |
| `PUT /api/cli/system/inference/aliases/{name}` | `svcrole.Set{}` | `apiInferenceOperator` | `alias set` |
| `PUT /api/cli/system/inference/prices/{alias}` | `svcrole.Set{}` | `apiInferenceOperator` | `price set` |
| `POST /api/cli/system/inference/authority/recover` | `svcrole.Set{}` | `apiInferenceOperator` | `authority recover` |

Enable and disable mint and retire a credential that spends money, so they
are person-only: in `closedDoors`, with `/inference/enable` and
`/inference/disable` added to `mintDoors` (`svcroutes_test.go:96`, `:112`).
This departs from the relay's `Allow(Admin)` (`routedecls.go:1220-1223`) on
purpose; see "Spec ambiguities decided". `apiInferenceOperator` is
`apiSystemOperator`'s shape (`apisystem.go:49-64`) with the deployment
operator list, `s.systemOperator` (`apisystemupdate.go:168`): a person off
the list gets a 403 with Task 0 copy. A service credential never reaches a
closed door's handler: the role gate answers the closed-door 403 first
(`authcli.go:523-540`); the handlers keep their person checks (R3 P1-2).

Every door carries `Gate: gateNoHostClaim`, as the domain buy doors do
(`routedecls.go:216-220`). `claim-routes.txt` (`claim_routes_test.go:24`)
censuses the host-claim console, so no door joins it or needs a claim
fixture; `TestInferenceDoorsOffOnHostClaim` pins that.

---

### Task 0: UX pass and copy review (controller, no subagent)

The CLI's human output, the door refusals and the docs section are
user-facing (AGENTS.md "Every UI change gets a UX pass"). There is no
browser screen.

- [ ] **Step 1: UX pass.** Mock each human output at 80 columns, state
  first, then label and value pairs:
  - `enable` done (app, enabled, identity, how to use it); `disable` done
    (the three §5.3 cut-off tiers as a small table);
  - app `status` in seven states: enabled and adopted, a route hibernating,
    a route whose restart failed, drifted, console behind, no gateway,
    config cleanup failing (the row's `resume_error`);
  - account `status`: balance, currency, open grants, credits not yet
    applied, older entries unknown, heartbeat age, last `recover`, last
    detected restore, box label seen against expected;
  - `models` (aliases with prices per million in the account's currency);
    `credit` (applied, pending, refused); `alias set` and `price set`
    echoes;
  - `authority recover`: the dry-run plan (apps to retire, credits to
    import, currencies, aliases and prices as they stand, the revision to
    publish) and the confirmed result.
- [ ] **Step 2: Copy review.** Use the copy-review skill: extract every
  string before any is written into a file, launch the review server, wait
  for Paul's edits and apply them verbatim. The strings:
  - **A.** Each human output from Step 1 and each verb's usage text.
  - **B.** Door refusals: no gateway (URL unset or invalid); no gateway box;
    no signing key; no bucket; console behind (`enable`, `credit`); lease
    held, unavailable or lost (inference wording, not the policy writer's);
    an undeliverable route; no sealing key, or a keyless fleet; not an
    operator (403); currency needed, fixed, or not offered; amount invalid,
    zero or too large; alias or price refused by the signer's rules
    (naming the field); reasoning without
    `-reasoning-in-cap`; price for an unknown alias; recover refused for a
    currency conflict and for a credit id clash; unknown account; "saved,
    the publisher retries"; "enabled, not yet published"; "disabled, the
    app's config cleanup retries"; "authority object too large" (`Sign`
    refused the content; the publisher waits for a table change); disable
    while behind ("the old object expires within an hour").
  - **C.** Rename and move refusals while enabled (`renameAdvice`,
    `moveAdvice`); the fleet stale-value line naming `CARLOS_INFERENCE`.
  - **D.** `bundle drifted: run disable then enable` (§6.2) and `console
    behind the bucket: run carlos inference authority recover` (§12), the
    spec's own words, still reviewed in layout.
  - **E.** The jobs label for `StartInferencePublisher`.
  - **F.** The `docs/site/cli.md` prose under plan 3's `### carlos
    inference` heading: the customer and operator verbs; the management
    plane (§4.2); the Pi `models.json` block (§2.2); "a request lives no
    longer than its token" and the 7.5-minute note (§4.2); SDK retries are
    new charges (§8.6); labels must be pseudonyms (§4.2); cross-region
    prompts (§16 Q6); the retention claim, exactly "the CARLOS gateway
    retains no prompt or completion" (§16 Q8); `recover` as a mandatory
    step after any `console.db` restore or console move (§6.3).

  Record the approved strings in
  `docs/superpowers/notes/inference-console-copy.md`, sections A to F.
  Tasks 2 and 4 to 9 use them verbatim.
- [ ] **Step 3: Commit** `inference: approved console and CLI copy`.

### Task 1: The six tables and their store (Opus; per-task Astra review: money)

**Files:** Create `internal/console/inference_store.go`,
`internal/console/inference_store_test.go`. Modify `internal/console/store.go`:
`s.migrateInference` joins `migrateFeatures` (`store.go:729-783`) after
`s.migrateBilling`, before `s.migratePlatformAccounts`. Modify
`store_gate.go` (`claimSQLTables`, :210) and `claim_invariant_test.go`
(`claimWriterReasons`, :220).

**Interfaces — Produces:**

```go
// Tables (§6.1). Additive and idempotent, as migrateDoorKeys (doorkeys_store.go:33).
// inference_apps(lifetime TEXT PRIMARY KEY, account_id INTEGER NOT NULL, app TEXT NOT NULL,
//   enabled INTEGER NOT NULL DEFAULT 0, incarnation TEXT NOT NULL DEFAULT '',
//   credentials TEXT NOT NULL DEFAULT '[]',   -- [{generation,hash,issued_at,retire_after}]
//   op INTEGER NOT NULL DEFAULT 0, phase TEXT NOT NULL DEFAULT 'done',
//   issued_digest TEXT NOT NULL DEFAULT '', sealed_to TEXT NOT NULL DEFAULT '',
//   resume_error TEXT NOT NULL DEFAULT '',     -- the last failed resume of this row (Task 5)
//   enabled_at, disabled_at, drifted_at, resume_failed_at INTEGER NOT NULL DEFAULT 0) + INDEX(account_id, app)
// inference_aliases(name PRIMARY KEY, vendor, model, input_cap, max_tokens_default,
//   max_tokens_cap, reasoning, reasoning_efforts TEXT '[]', reasoning_in_cap, updated_at, updated_by)
// inference_prices(alias, currency, input, cached_input, output INTEGER -- micro per 1M,
//   version INTEGER, updated_at, updated_by, PRIMARY KEY(alias, currency)) -- currency 'vendor' = USD cost
// inference_credits(id TEXT PRIMARY KEY CHECK(length(id)=32), account_sqid, amount INTEGER,
//   currency, operator, note, created_at INTEGER, imported_from INTEGER NOT NULL DEFAULT 0)
// inference_accounts(account_sqid TEXT PRIMARY KEY, currency TEXT NOT NULL, fixed_at INTEGER)
// inference_publish(id INTEGER PRIMARY KEY CHECK(id=1), revision, content_hash, holding,
//   published_hash, published_at, behind_since, behind_seen_at, recovered_at, price_version,
//   publish_due INTEGER NOT NULL DEFAULT 0, unsignable_hash TEXT NOT NULL DEFAULT '',
//   unsignable_at INTEGER NOT NULL DEFAULT 0) -- one row
//   content_hash: the last attempt's; published_hash: the last object a fenced Put wrote
//   publish_due: the publication obligation, > 0 while owed (Task 4)

const inferencePhaseConfig, inferencePhasePublish, inferencePhaseDone = "config", "publish", "done"
type inferenceCredential struct{ Generation, Hash string; IssuedAt, RetireAfter int64 }
type inferenceAppRow struct {
    Lifetime string; AccountID int64; Sqid, App string
    Enabled bool; Incarnation string; Credentials []inferenceCredential
    Op int64; Phase, IssuedDigest, SealedTo, ResumeError string
    EnabledAt, DisabledAt, DriftedAt, ResumeFailedAt int64
}
type inferencePublishState struct {
    Revision uint64; ContentHash, Holding, PublishedHash, UnsignableHash string
    PublishedAt, BehindSince, BehindSeenAt, RecoveredAt, PriceVersion, PublishDue, UnsignableAt int64
}
func (s *Store) inferenceAppByName(ctx context.Context, accountID int64, app string) (*inferenceAppRow, string /*live lifetime*/, error)
func (s *Store) inferenceAppsNotDone(ctx context.Context) ([]inferenceAppRow, error)
func (s *Store) inferenceEnabledApps(ctx context.Context) ([]inferenceAppRow, error)
func (s *Store) inferencePublishStateContext(ctx context.Context) (inferencePublishState, error)
func (s *Store) inferenceDeleteOrphansContext(ctx context.Context) (int, error) // lifetime names no apps row at all
var errInferenceCurrencyNeeded, errInferenceCurrencyFixed, errInferenceCurrencyUnoffered, errInferenceBehind error
func newInferenceCreditID() (string, error) // 16 bytes from crypto/rand, hex
func insertInferenceCreditTx(ctx context.Context, tx *sql.Tx, c inferenceCreditIn, billingCurrency string, now time.Time) (inferenceCredit, error)
```

The currency rule, in one transaction (§8.1): `behind_since != 0` is
`errInferenceBehind`. If `inference_accounts.currency` is set, a requested
currency that differs is `errInferenceCurrencyFixed`, otherwise the entry
takes it. If unset, the currency is the requested one, else the billing
currency (read before the transaction), else `errInferenceCurrencyNeeded`;
it must be `usd`, `eur` or `gbp` (`errInferenceCurrencyUnoffered`); insert
the `inference_accounts` row, then the credit. Amounts are non-zero with
absolute value at most `1e12` micro (one million units), so no sum nears
`int64`.

**Claim SQL classification.** An unlisted table refuses arming
(`store_gate.go:204-209`; every console opens with `OpenGated`,
`main.go:1037`). `inference_apps` is gated, `{Account: "account_id", App:
"app"}` as `door_keys` (:245); on a host-claim console nothing writes it,
so Task 2's deletes find no row there. The other five are `NonApp`, each
with its reason; none has an app-looking column (`claimAppish`, :353).
`claimWriterReasons["sql/inference_apps"]` says no door reaches it on a
host-claim console (`gateNoHostClaim`).

- [ ] **Step 1: Failing tests** (`inference_store_test.go`):
  - `TestMigrateInferenceIdempotent`: opening twice keeps every table and
    the one publish row.
  - `TestInferenceTablesClassified`: on `openGatedStore`, the census
    returns `inference_apps` gated on `account_id`/`app` and the other five
    `NonApp`.
  - `TestInferenceCreditFirstFixesCurrency`: billing `eur` and no
    `-currency` gives `eur`; then `-currency usd` is
    `errInferenceCurrencyFixed` with nothing written; an account with no
    billing currency and no `-currency` is `errInferenceCurrencyNeeded`;
    `-currency gbp` against billing `eur` on a fresh account gives `gbp`,
    with the `billing_accounts` row bytes unchanged.
  - `TestInferenceCreditNeverWritesBilling`: a statement recorder sees no
    statement naming `billing_accounts` inside the transaction.
  - `TestInferenceCreditRefusedWhileBehind`.
  - `TestInferenceCreditID`: 32 lowercase hex; 10,000 draws, no duplicate;
    a 31-character id fails the `CHECK`.
  - `TestInferenceCreditBounds`: `0`, `1e12+1`, `-(1e12+1)` refused.
  - `TestInferenceDeleteOrphans`: a row whose lifetime matches no `apps`
    row is deleted; a trashed app's row (`deleted_at != 0`) is kept.
- [ ] **Step 2: Run** `go test ./internal/console -run 'MigrateInference|InferenceTablesClassified|InferenceCredit|InferenceDeleteOrphans' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, `-race` once, then the table gates once:
  `go test ./internal/console -run 'TestClaimSQLTablesClassified|TestClaimConsoleMutationInvariant$' -count=1`
  (the second checks `claimWriterReasons`, `claim_invariant_test.go:763`):
  PASS. Mutation checks (5), each failing a test: drop the behind check;
  drop the fixed-currency comparison; drop the `CHECK`; let the orphan
  delete take trashed rows; drop the `inference_apps` classification.
- [ ] **Step 5: Commit** `console: inference tables and the inference currency rule`.

### Task 2: Identity dies with its app (Opus; per-task Astra review: security gate)

**Files:** Create `internal/console/inference_identity.go`,
`internal/console/inference_identity_test.go`. Modify
`internal/console/store.go` (`ReapAccount` :1934-1983, `forgetAppTx`
:2347-2380, `renameAppIn` :2762-2839, `moveApp` :2595), `appsettings.go`
(`renameAdvice`, `moveAdvice`), `fleetsecretskey.go` (`mintedVarNames`
:665), `teamenv.go` (`platformManagedKeys` :34-35).

**The identity-changing operations, enumerated from the code.** An app's
`(account, app)` changes in place in exactly two store functions, each one
`UPDATE` that keeps the lifetime:

| Operation | Store write | Reached from |
|---|---|---|
| Rename | `renameAppIn`, `UPDATE apps SET app = ?` (`store.go:2808`) | `RenameAppIn`, `UndoRenameAppIn` (`store.go:2749`, `:2758`), from `handleAppRename` (`appsettings.go:1028`, `:1056`) |
| Move to another account | `moveApp`, `UPDATE apps SET account_id = ?` (`store.go:2681`) | `MoveAppChecked` (`store.go:2580`), from `handleAppMoveAccount` (`appsettings.go:1841`) and `console move-app` (`cmd/console/main.go:344`) |

Both are refused while the row is enabled or not `done`, by a check inside
each store transaction before its `UPDATE`, so all three entry points meet
it. No other `UPDATE apps SET` in `internal/console` writes `app` or
`account_id`; the rest write `claim_op`, `placement`, `app_id`, `demo_id`,
`restoring`, `deleted_at`, the `lifetime` backfill and column flags. A
guard test pins that.

Two operations change what the key depends on without changing the
identity. **Placement onto a target with another sealing key**
(`store.go:2172`, `claim_app_identity.go:84`) is refused by the existing
stale-value check (`staleForTarget`, `fleetsecretskey.go:490`) once
`CARLOS_INFERENCE` is a minted var. Unlike `CARLOS_RELAY` it is not
exempted, because a random secret cannot be re-sealed (§6.2). **A fleet key
change for an app already on the fleet** shows as drift (Task 5).

**Deletion paths.** `PurgeAppRow` (`store.go:2324`) and
`deleteLinkedAppRow` (`links_store.go:491`) call `forgetAppTx`;
`ReapAccount` deletes `apps` directly (`store.go:1950`). Three more sites
delete an `apps` row with neither: `claim_app_identity.go:164`,
`demo_expiry.go:383`, `demo_claim_transfer.go:949`. Their rows become
orphans, which the projection join never signs (Task 4) and the publisher
deletes (`inferenceDeleteOrphansContext`). A guard test pins this list, so
a new `DELETE FROM apps` has to choose a side.

**Interfaces — Produces:**

```go
var errInferenceEnabled = errors.New("console: inference is enabled for this app") // Task 0 C via the advice funcs
// inferenceIdentityHeldTx: (accountID, app)'s live row has an inference_apps row with enabled=1 or phase!='done'.
func inferenceIdentityHeldTx(ctx context.Context, tx *sql.Tx, accountID int64, app string) (bool, error)
const inferenceVar = "CARLOS_INFERENCE"
```

- `forgetAppTx` runs `DELETE FROM inference_apps WHERE account_id = ? AND
  app = ?` in its transaction, after the caller's `apps` DELETE
  (`store.go:2329-2333`).
- `ReapAccount` adds `DELETE FROM inference_apps WHERE account_id = ?` to
  its statement list (`store.go:1943-1955`), same transaction.
- `inference_credits` and `inference_accounts` stay: they are money
  history, and `accounts` in the signed object is permanent (§7).
- `renameAppIn` and `moveApp` call `inferenceIdentityHeldTx` for the source
  name and return `errInferenceEnabled` before the `UPDATE`.
- `mintedVarNames` and `platformManagedKeys` gain `inferenceVar`: the fleet
  stale report files it as minted, and a team's `PUT /config` refuses it.

- [ ] **Step 1: Failing tests** (`inference_identity_test.go`):
  - `TestPurgeForgetsInferenceIdentity`: enable an app (rows written
    directly; Task 5 is not needed), trash and purge it: the row is gone in
    the same transaction; a same-name app created next has none.
  - `TestReapAccountForgetsInference`: two enabled apps in a tombstoned
    account; both rows gone; a failure injected after the delete rolls it
    back with the rest.
  - `TestRenameRefusedWhileInferenceHeld`: a table over `{enabled, phase}`;
    `(1,done)`, `(1,publish)`, `(0,config)`, `(0,publish)` refuse with
    `errors.Is(err, errInferenceEnabled)` and leave the apps, audit and
    token rows unchanged; `(0,done)` renames. `UndoRenameAppIn` takes the
    same table.
  - `TestMoveRefusedWhileInferenceHeld`: the same table through
    `MoveAppChecked` and through `MoveApp` (the `console move-app` path).
  - `TestRenameAdviceNamesInference`: the browser rename and move pages
    show the Task 0 C sentence.
  - `TestNoOtherIdentityWrite`: an AST scan of non-test `internal/console`
    files finds every literal containing `UPDATE apps SET`; those assigning
    `app` or `account_id` are exactly the two above.
  - `TestEveryAppsDeleteIsCovered`: the same scan for `DELETE FROM apps`;
    each site is in `forgetAppTx`'s callers, `ReapAccount`, or the
    three-entry orphan list; a new site fails naming `forgetAppTx` and
    `inferenceDeleteOrphansContext` (after `mediaretire_guard_test.go`).
  - `TestInferenceVarIsMinted`: in both name sets; `staleForTarget` lists
    it for a fleet target with another key, so `apps place` refuses.
- [ ] **Step 2: Run** `go test ./internal/console -run 'ForgetsInference|InferenceHeld|RenameAdvice|NoOtherIdentityWrite|EveryAppsDelete|InferenceVarIsMinted' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, `-race` once, then
  `go test ./internal/console -run 'Rename|MoveApp|Purge|ReapAccount|FleetSecretsKey|Stale' -count=1`: PASS.
  Mutation checks (6): drop the call in `renameAppIn`; in `moveApp`; drop
  either DELETE; check `enabled` but not `phase`; exempt `inferenceVar` in
  `staleForTarget`.
- [ ] **Step 5: Commit** `console: inference identity dies with its app`.

### Task 3: `InferenceIdentity` in the config acknowledgement (Sonnet)

**Files:** Modify `internal/appconfig/configack.go` (`ConfigAck`
:65-117; the parser beside `relaySuffixesFromRelayVar` :336),
`sync.go:814-823`, `syncexec.go:1382-1386`, `renderheld.go:139-143`. Test
`internal/appconfig/configack_inference_test.go` (new). These files are in
the root binary, so Task 12's census covers them.

**Interfaces — Produces:**

```go
// ConfigAck gains:
InferenceIdentity string `json:"inference_identity,omitempty"` // "<account>:<app>:<incarnation>:<generation>"
const carlosInferenceVar = "CARLOS_INFERENCE"
const inferenceIdentitySchema = <ConfigAckSchema after the bump> // the first schema carrying it
func inferenceIdentityFromVar(m *Manifest, priv *ecdh.PrivateKey, b Binding) (string, error)
```

The parser decodes the var as `relaySuffixesFromRelayVar` does (`env` or
`secret`, opened with `Open`), then standard base64 and JSON
`{"url","key","identity"}`. The identity needs four non-empty
`:`-separated parts whose first two equal the binding's account and app,
or it is an error. The key field is never kept, logged or copied.
`ConfigAckSchema` goes up by one, and a reader treats an ack below
`inferenceIdentitySchema` as "agent too old to say", never as "not
adopted". The three call sites set `a.InferenceIdentity` beside
`a.RelaySuffixes`; a decode error prints the relay's line with
`CARLOS_INFERENCE`, and the ack is still written.

- [ ] **Step 1: Failing tests:** `TestInferenceIdentityFromVar` (a sealed
  value gives its identity; no var gives `""`, nil; bad base64, bad JSON,
  three parts, another app's identity each give an error; the result never
  contains the fixture key's secret); `TestAckCarriesInferenceIdentity`
  (through the unit-shape sync harness: `inference_identity` present, no
  `cik1.` substring anywhere in the ack); `TestAckSchemaBumped`.
- [ ] **Step 2: Run** `go test ./internal/appconfig -run 'InferenceIdentity|AckCarriesInference|AckSchema' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, then
  `go test ./internal/appconfig -run 'ConfigAck|RenderHeld|SyncExec' -count=1`
  and `GOOS=darwin go build ./... && GOOS=windows go build ./...`: PASS.
- [ ] **Step 5: Commit** `appconfig: name the inference identity in the config ack`.

### Task 4: The projection and the fenced publisher (Opus; per-task Astra review: security gate, production storage; Fable second review)

**Files:** Create `internal/console/inference_publish.go`,
`internal/console/inference_publish_test.go`. Modify `server.go`
(`Config.InferenceURL`, `Config.InferenceBox`; fields `inferencePublishMu
sync.Mutex`, `inferenceNow func() time.Time`, `inferenceProc string` drawn
like `relayHolderID`, `inferenceTick chan time.Time` for tests),
`cmd/console/main.go` (`applyInferenceConfig` beside
`applyInstanceUsageSwitch` :2316; `startClaimWorker("StartInferencePublisher")`
after `StartDoorKeyResign` :971), `claim_workers.go` (registration),
`jobs.go` (`jobLabels` :299, Task 0 E). Gate inventories: `jobPassFuncs`
(`jobs_test.go:36`) gains `{"inferencePublisherPass", "publishInference"}`
(Task 5 adds its four; the test refuses names that are not functions yet,
:521-523, so `inferenceResume` is a `nil` stub until then);
`claim-routes.txt` gains `worker StartInferencePublisher`; the claim
fixtures gain `claimRead("off on a host-claim console: it logs that and
returns, reading and writing nothing")` (as :2687) and the worker probes
`claimLogWorkerProbe("StartInferencePublisher", nil, "inference
publisher", "host-claim console")` (as :88).

**Interfaces — Consumes:** `authority.Object`, `Sign`, `Key`, `Domain` and
`Open` (signature and shape, no expiry; R3) from plan 2. **Produces:**

```go
const inferenceResignEvery = 15 * time.Minute
const inferenceLifetime = time.Hour // §16 Q9
const inferencePublishAttempts = 3
const inferenceTickEvery = time.Minute
const inferenceCreditWindow = 90 * 24 * time.Hour
// inferenceProjectTx builds the object from tables only; no Releases call is reachable from it.
func inferenceProjectTx(ctx context.Context, tx *sql.Tx, now time.Time, box string) (authority.Object, error)
func inferenceContentHash(o authority.Object) string // sha256 of the JSON with Revision, SignedAt, ExpiresAt zeroed
func (s *Server) inferenceConfigured() error // !HostClaim, Releases, 64-byte Key, InferenceURL, InferenceBox,
                                             // PolicyLease when Bucket is set; Task 0 B
// inferenceOweTx raises the obligation: publish_due = publish_due + 1. Its only raiser.
func inferenceOweTx(ctx context.Context, tx *sql.Tx, reason string) error
// inferenceDueTx: the tick's and the record transaction's check; raises when the
// projection hash != published_hash or published_at is 15 minutes old; returns publish_due.
func inferenceDueTx(ctx context.Context, tx *sql.Tx, now time.Time, box string) (int64, error)
type inferencePublishResult struct{ Revision uint64; Wrote bool }
func (s *Server) publishInference(ctx context.Context, hold policyHolding, force bool) (inferencePublishResult, error)
var errInferenceLeaseLost error // an attempt cut off by its holding; never "published"
var errInferenceTooLarge error  // Sign refused the content (authority.ErrInvalid); Task 0 B line
func (s *Server) StartInferencePublisher(ctx context.Context)
func (s *Server) inferencePublisherPass(ctx context.Context) error // one tick, inside jobs.Run
func applyInferenceConfig(cfg *console.Config, getenv func(string) string) // cmd/console
```

**The projection**, in one read transaction. Apps come from the decision
12 join:

```sql
SELECT ia.*, acc.sqid FROM inference_apps ia
JOIN apps a ON a.lifetime = ia.lifetime AND a.account_id = ia.account_id
            AND a.app = ia.app AND a.deleted_at = 0
JOIN accounts acc ON acc.id = a.account_id AND acc.deleted_at = 0
WHERE ia.enabled = 1 ORDER BY acc.sqid, ia.app
```

Each becomes `{Account: sqid, App, Environment: "", Incarnation,
Credentials: [{Generation, Hash}], Regions: []}`. Aliases and prices come
from their tables (`Prices.Version` is the highest row version; the
`vendor` row is `VendorUSD`). `Accounts` is every `inference_accounts` row.
`Credits` is every credit with `created_at >= now - 90 days`, sorted by
`(created_at, id)`. `V: 1`, `GatewayBox: s.cfg.InferenceBox`, `SignedAt:
now`, `ExpiresAt: now + 1h`; the publisher sets the revision.

**`publishInference`** holds `s.inferencePublishMu` and loops up to three
times:

1. `policyAttempt`, then `Get(authority.Key)`. Absent: `etag = ""`
   (create-only), bucket revision 0. Present: `authority.Open`; an error
   counts as revision 0 and is logged as overwriting an unverifiable object
   (`apidoorkeys.go:116-120`). Other errors return.
2. One write transaction. If `bucketRev > state.Revision`, set
   `behind_since` (if 0) and `behind_seen_at`, commit, and return
   `errInferenceBehind`, signing nothing. If `behind_since != 0`, return
   `errInferenceBehind`. Otherwise, with `force` on the first attempt only,
   `inferenceOweTx(tx, "force")`; then `due := inferenceDueTx(...)`. If
   `due == 0`, commit and return `{Wrote: false}`: nothing is owed. Else
   project, and in the same transaction capture `pending`, every
   `(lifetime, op, phase)` with `phase = 'publish'`, disabled rows
   included (R3 P1-1); a hash equal to `unsignable_hash` returns
   `errInferenceTooLarge`, recording nothing. Else record `revision =
   state.Revision + 1`, `content_hash`, `holding = inferenceProc + "/" +
   hold.n`, keep `seen = due`, and commit. An owed publication always
   Puts, even on a hash equal to `published_hash`.
3. `policyAttempt`, then `authority.Sign(s.cfg.Key, o)`. `ErrInvalid` (a
   wire over `MaxWireBytes`, plan 2 round 2; R15 keeps other causes out)
   sets `unsignable_hash` and `unsignable_at` in one transaction, leaves
   `publish_due` alone, and returns `errInferenceTooLarge` wrapping it.
4. `policyAttempt`, then `Put(actx, authority.Key, wire, etag)`, with
   `ended := !hold.sole && actx.Err() != nil` as at `apipolicy.go:1026`.
   Ended: `errInferenceLeaseLost`. `ErrCASConflict` or `os.ErrNotExist`:
   loop, rebuilding from the tables and never reusing signed bytes. Other
   errors return. Success: one transaction, `WHERE revision = <this
   attempt's revision>`, sets `published_hash` to this attempt's hash,
   `published_at = now` and `publish_due = publish_due - seen`, and marks
   `done` each captured `pending` row still matching it (`UPDATE ... SET
   phase = 'done' WHERE lifetime = ? AND op = ? AND phase = 'publish'`);
   return `{rev, true}`. If the
   `WHERE` matches nothing (a later attempt recorded), nothing is lowered
   and the next tick Puts again.

**The publication obligation** (stopping rule 2; R1 P1-1, R2 P1-1). The
invariant: *whenever the signed content the tables imply differs from
`published_hash`, or a forced publication was asked for and has not
succeeded, the next tick that is not behind attempts a publication; no
failure path clears that obligation.* One counter enforces it,
`inference_publish.publish_due`, owed while above 0:

- **Raised** only by `inferenceOweTx`, in the transaction of the fact that
  owes. `inferenceDueTx` calls it on a projection hash other than
  `published_hash`, which covers every table change (`forgetAppTx`,
  `ReapAccount`, orphaning deletes, credits leaving the window) with no
  writer having to remember, and on a `published_at` 15 minutes old.
  Called explicitly: any transaction moving a row to `publish`,
  `recover`'s write transaction, and `force`.
- **Lowered** only by a fenced Put's success transaction, by its own
  `seen`, so a raise after the attempt read the tables survives. A refused
  lease, a lost holding, a failed `Get`, `Sign` or `Put`, a CAS loss,
  behind and a crash leave it alone.
- **Read** by the tick's decision, which is `due > 0` and nothing else.
  While behind it stays owed until `recover`. One exception, by content:
  a projection hash equal to `unsignable_hash` is owed but not attempted
  (Too large) until the hash changes, re-sign deadline included.

`TestInferenceObligationWriters` (an AST scan of non-test
`internal/console` SQL literals) finds `publish_due` written only in
`inferenceOweTx` and the success transaction.

**The publisher, one state machine.** Every trigger is a database fact, so
a failed step leaves it standing and the next tick retries (only the drift
watch's last-seen generations live in memory). `StartInferencePublisher`
ticks every minute (or on `s.inferenceTick`); each tick is one
`s.jobs.Run(ctx, "StartInferencePublisher", s.inferencePublisherPass)`. It
first deletes orphans, so no resume ever selects one. Then one transaction
gives `due` (`inferenceDueTx`; a write only when it raises), `resumable`
(a row not `done` whose `resume_failed_at` is 0 or 5 minutes old) and
`behind` (`behind_since != 0`). These are tables only, with no bucket call.

| State | Entered when | Does | Next |
|---|---|---|---|
| Off | `inferenceConfigured()` fails at worker start | logs one line naming the reason (`inference publisher: off on a host-claim console`, or the missing setting); returns, so `RunClaimWorker` drops the job (`claim_workers.go:68-77`), as `StartRelay` does with no regions | none |
| Quiet | `due == 0`, nothing `resumable` | drift reads (Task 5); no lease call, no bucket write | Quiet or Due |
| Too large | `due > 0`, projection hash == `unsignable_hash`, nothing `resumable` | logs the Task 0 B "authority object too large" line once per hash; run failed with it; no lease call, no `Get`, no sign, no Put | Due when the hash changes |
| Due | `due > 0` (hash not refused) or `resumable` | `hold, ref := s.policyWriter(ctx)` before any write | Held or Refused |
| Refused | `ref != nil` | logs `ref.Msg` and ends the run with no write (`apipolicy.go:803-806`) | Due at the next tick |
| Held | a holding | `rerr := inferenceResume(ctx, hold, behind)`, one row at a time, each row's failure its own (Task 5); then, unless `behind` or `rerr` is `errInferenceLeaseLost`, `publishInference(ctx, hold, false)`, whatever other row errors `rerr` holds | Published, Lost, Behind or Failed |
| Published | the fenced Put succeeded | `published_hash`, `published_at`, `publish_due` lowered, rows `done`; row errors from `rerr` still fail the run, naming each app | Quiet |
| Lost | `errInferenceLeaseLost` from any attempt | run failed; rows keep their phase; `publish_due` unchanged | Due; `policyWriter` sees `lease.Err()` and takes holding n+1 (`policylease.go:161-167`) |
| Behind | `behind`, or `publishInference` found the bucket ahead | resume of disabled rows only (an unset is always safe); no `Get`, no sign, no Put; run failed with the Task 0 D line | Behind until `recover` |
| Failed | any other error (`errInferenceTooLarge` included, recorded as above) | run failed with it and the row errors (`jobFailed`); `publish_due` unchanged | Due at the next tick, or Too large |

The holding comes before the resume: every bundle write, sign and Put runs
under `policyAttempt` of the holding the tick passes in, and neither
`inferenceResume` nor `publishInference` calls `policyWriter` (with no
bucket it returns the sole holding, `policylease.go:143-145`).

**Started in production** by the `startClaimWorker` line, on `work`'s
context; registration only stores it (`claim_workers.go:38-46`), and
`TestEveryRegisteredClaimWorkerIsStarted` (`claimworkers_started_test.go:13`)
fails without the line.

**`applyInferenceConfig`.** `CONSOLE_INFERENCE_URL` must parse as
`https://host[:443]` with an empty or `/` path, no query and no userinfo;
anything else is logged as invalid at start and left empty.
`CONSOLE_INFERENCE_BOX` must be a plain key segment, or it is left empty
and logged.

- [ ] **Step 1: Failing tests** (`inference_publish_test.go`; `storeFixture`
  with a 64-byte key, a fake clock through `s.inferenceNow`, a `DirStore`):
  - `TestInferenceProjectionReadsOnlyTables` (signing test 1, astra R1-1):
    a counting store fails on any `Get` of a key other than
    `authority.Key` during `publishInference`; a planted, validly signed
    lower-revision object carrying an extra app and credit, and a planted
    `apps/<sqid>/<app>/inference.json`, both appear nowhere in the next
    object; `inferenceProjectTx` takes no `release.Store` and has no
    `*Server` receiver (reflection).
  - `TestInferencePublishBehindEdge` (Review Focus 1): equal revision
    publishes at +1; bucket at +1 writes nothing, sets `behind_since` and
    `behind_seen_at`, bucket bytes unchanged; a later tick writes nothing;
    an unverifiable object at revision 1,000 (wrong key; wrong domain line)
    is overwritten at the database's revision + 1.
  - `TestInferenceProjectionLiveOnly` (Review Focus 2), one enabled row
    each: a live app (signed); a trashed app (not signed, then signed with
    the same hash after restore); a purged app; an orphan from
    `demo_claim_transfer.go:949`'s delete; a same-name app recreated with a
    new lifetime; a disabled row. Two rows, written by direct SQL, each
    isolate one predicate: **a tombstoned account** whose `apps` row and
    enabled row are left in place (only `acc.deleted_at = 0` excludes it),
    and **a renamed app**, a row whose lifetime and account match a live
    `apps` row with another name (only `a.app = ia.app` excludes it). The
    test names each excluded identity, so a dropped predicate fails naming
    its fixture.
  - `TestInferencePublishRecordsBeforePut`: a failed Put leaves the
    revision and `content_hash` advanced, `published_hash` and
    `published_at` unchanged; nothing reads as behind.
  - `TestInferencePublisherStateMachine` (Review Focus 4; `cfg.Bucket`,
    `fakePolicyLeaser`, an event log of lease calls, bundle writes and
    `authority.Key` reads and writes, the job registry; ticks through
    `s.inferenceTick`), one row per transition:
    1. **Off** (`HostClaim`; URL, box, key or leaser missing): returns at
       once, one log line, no lease or store call, no job listed.
    2. **Quiet**, tick at t0+1m: no lease call, no `Get`, no `Put`.
    3. **Stale**, tick at t0+15m: events exactly `lease, get, put`.
    4. **Failed Put after a good one** (P1-1): published at t0, a credit at
       t0+30s, the t0+1m Put fails, `published_hash` stays t0's and
       `publish_due > 0`; the t0+2m tick writes the credit and lowers it to 0.
    4b. **Forced, equal hash, failed** (R2 P1-1): `publishInference(hold,
       true)` with tables equal to `published_hash` and its Put failing;
       `publish_due > 0`; the next tick's events are exactly `lease, get,
       put`.
    4c. **Too large** (plan 2's `MaxWireBytes`): credits at t0 overflow
       the wire; events `lease, get`, no Put; `unsignable_hash` set,
       `publish_due > 0`, run failed with the B line. 20 more minutes of
       ticks (re-sign deadline included) make no lease call or `Get`; at
       t0+91 days the credits leave the window and the tick publishes.
    5. **Refused** (`*lease.HeldError`, dirty table): no `Get` or `Put`;
       the next tick with the lease free publishes.
    6. **Lost** in the Put hook: run failed, `published_hash` unchanged;
       the next tick takes holding 2 and publishes.
    7. **Behind**: no `Get` or `Put`, run failed with the D line.
    8. **Failed** `Get`: run failed; the next tick publishes.
  - `TestInferencePublishObligationSim` (stopping rule 2, the invariant):
    seeded from `INFERENCE_SIM_SEED` or the clock, the seed in every
    failure message; 2,000 steps over two `Server`s on one store and
    `DirStore`, a fake clock, `fakePolicyLeaser`. Steps: a table change
    (credit, alias, price, enable or disable by SQL, trash or restore, an
    orphaning delete); a change and its undo; a row moved to `publish`; a
    jump past 15 minutes; a forced publish; a tick on either server; a
    restart (a fresh `Server`). Faults per tick: failed `Get` or `Put`; CAS
    loss; lease loss or a table change in the `Put` hook; refused lease.
    Tasks 5 and 7 add a row whose resume always fails and `recover`. The
    model's `owed` is set only by the explicit obligations, at their
    commits (a row moved to `publish`, `recover`, a forced publish), and
    cleared only by a successful Put recorded after it; ordinary table
    changes and elapsed deadlines are recorded by the tick's detection,
    not their writers (R3 P1-3). After every step: (1) `publish_due`
    fell only in a step with a successful `authority.Key` Put; (2) `owed`
    implies `publish_due > 0`; (3) after a tick's first transaction, a
    hash other than `published_hash`, or a `published_at` 15 minutes old,
    implies `publish_due > 0`; (4) a
    fault-free, held, not-behind tick ends at `publish_due == 0` with an
    object that opens to the projection. Failing seeds become fixed cases.
  - `TestInferenceObligationWriters`: the AST scan above.
  - `TestInferencePublisherStartsAndStops`: `RunClaimWorker(ctx,
    "StartInferencePublisher")` in a goroutine, as
    `TestWorkerRunsReachTheRegistry` (`jobs_test.go:715`); one tick gives
    one recorded run and one `Put`; cancelling `ctx` returns it within 5 s.
  - `TestInferencePublishCASRebuilds`: a hook changes the object between
    Get and Put; the second attempt re-reads, rebuilds and wins; no two Puts
    carry the same bytes.
  - `TestInferencePublishHoldingLost` (Review Focus 4; `fakePolicyLeaser`,
    `cfg.Bucket` set): the lease is lost in the Put hook, giving
    `errInferenceLeaseLost`, `published_at` unchanged, the row still in
    `publish`; a second `Server` on the same store takes a new holding and
    finishes it.
  - `TestInferenceDisableBeatsResign` (§17): two `Server`s share store and
    bucket; A builds a re-sign with the app present and its Put is held; B
    disables and publishes; A's Put is released, fails its ETag, rebuilds
    and writes; the final object lacks the app at a revision above B's.
  - `TestInferenceResignEvery15Minutes`: unchanged tables over 60 ticks
    give exactly 4 Puts; a table change gives one at the next tick.
  - `TestInferenceSignedWithUnscopedKey`: the wire verifies under
    `s.cfg.Key.Public()` with `authority.Domain`; `GatewayBox` is
    `CONSOLE_INFERENCE_BOX`.
  - `TestApplyInferenceConfig` (`cmd/console`): a valid origin is set;
    `http://`, a path, a query, userinfo, a non-443 port, and a box with
    `/` are left empty.
  - `TestInferenceAuthorityKeyMovesNoScope`:
    `release.ChangeScope(authority.Key)` is `ok == false` (§10).
- [ ] **Step 2: Run** `go test ./internal/console ./cmd/console -run 'InferenceProjection|InferencePublish|InferenceObligation|InferenceDisableBeats|InferenceResign|InferenceSigned|InferencePublisher|ApplyInferenceConfig|InferenceAuthorityKey' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, `-race` once, then the worker's gates once:
  `go test ./internal/console -run 'PolicyWriter|PolicyAttempt|TestEveryWorkerReportsItsRuns|TestPassFailureLogsAlsoFailTheJob|TestWorkerRunsReachTheRegistry|TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant' -count=1`
  (`Invariant` also selects `...InvariantProbes`) and
  `go test ./cmd/console -run 'TestEveryRegisteredClaimWorkerIsStarted' -count=1`: PASS.
  Mutation checks (13): `>=` for `>` in the behind check; record after the
  Put; lower `publish_due` on a failed Put (row 4, the simulation); set it
  to 0 instead of subtracting `seen` (the simulation's in-hook change);
  skip an owed Put whose hash equals `published_hash` (row 4b); retry an
  `unsignable_hash` every tick (row 4c counts `Get`s); reuse
  signed bytes on a lost CAS; drop each of `a.deleted_at = 0`,
  `acc.deleted_at = 0`, `a.app = ia.app` (each its own fixture); ignore
  `ended`; drop the `startClaimWorker` line; drop the `jobPassFuncs` entry.
- [ ] **Step 5: Commit** `console: sign and publish the inference authority, fenced`.

### Task 5: Enable, disable, delivery, resume and drift (Opus; per-task Astra review: security gate)

**Files:** Create `internal/console/inference_ops.go`,
`internal/console/inference_ops_test.go`. Modify `jobs_test.go` (Task 4's
deferred `jobPassFuncs` names), `inference_publish_test.go` (rows 9-12,
the simulation's failing-row draw).

**Interfaces — Consumes:** `creds.NewAppKey` (plan 1); Tasks 1 and 4;
`s.sealKeyFor`, `sealKeyAbsent` (`sealkey.go:99`); `s.relayAppRoutes`,
`s.relayNoDelivery` (`relayops.go:1055`, `:1167`); `relayEnvelopeDigest`,
`s.relaySealedToCurrent` (`relayops.go:695`, `:615`); `s.lockAccount`
(`applocks.go:67`); `s.appMutation` (`claim_route_writes.go:23`);
`release.ChangeWatch.Gen` (`changewatch.go:160`). **Produces:**

```go
type inferenceConfigValue struct{ URL, Key, Identity string } // JSON url, key, identity
func inferenceIdentity(sqid, app, incarnation, generation string) string
func (s *Server) inferenceReady() error // inferenceConfigured(), then not behind
func (s *Server) inferenceEnable(ctx context.Context, acct *Account, app, by string) (*inferenceAppRow, error)
func (s *Server) inferenceDisable(ctx context.Context, acct *Account, app, by string) (*inferenceAppRow, error)
func (s *Server) inferenceResume(ctx context.Context, hold policyHolding, behind bool) error // never signs or Puts
func (s *Server) inferenceResumeRow(ctx context.Context, hold policyHolding, row inferenceAppRow) error
func (s *Server) inferenceDrift(ctx context.Context, row inferenceAppRow) (drifted bool, err error) // one bundle GET
func (s *Server) inferenceDriftTick(ctx context.Context) error // enabled, done rows whose scope moved
func (s *Server) inferenceAppLock(lifetime string) *sync.Mutex
var errInferenceNotEnabled, errInferenceUndelivered, errInferenceNoApp, errInferenceDrifted error
```

**Enable** (the shape of `relayEnable`, `relayops.go:1212-1308`):

1. `inferenceReady()`: no gateway, box, key or bucket, or behind, refuses up
   front.
2. Locks in order: `lockAccount(sqid)`; the sealer through `sealKeyFor`,
   its absent-key refusals mapped to Task 0 B as `relaySealKey` maps them
   (`relayops.go:590-606`); `inferenceAppLock`; `appMutation(...,
   "inference-enable", ...)`; then `policyWriter`.
3. Every route passes `relayNoDelivery`, or `errInferenceUndelivered`
   naming the route.
4. Read the live lifetime; none is `errInferenceNoApp`.
5. **Transition.** The incarnation changes only on disable followed by
   enable (§6 "Incarnation"). Enabled and `done`: enable reads drift once
   (one bundle GET); not drifted returns the row with no write; drifted
   sets `drifted_at` if zero and refuses with `errInferenceDrifted`, the
   Task 0 D line, changing nothing else. Enabled and not `done`: same
   incarnation. Disabled or no row: a new incarnation (16 hex,
   `crypto/rand`). Every mint is a new generation and secret from
   `creds.NewAppKey(sqid, app)`; a resumed `config` phase cannot reuse a
   secret it no longer has (§6.2).
6. Transaction: upsert `enabled = 1`, `credentials = [{gen, hash, now,
   0}]`, `op++`, `phase = config`, `enabled_at = now`; clear `drifted_at`,
   `issued_digest`, `sealed_to`; re-check that the live `apps` row still
   has this lifetime, else `errInferenceNoApp`.
7. Value `base64(json{url: InferenceURL + "/v1", key: token, identity})`,
   sealed with the sealer; under `policyAttempt`, `appconfig.Apply(...,
   {inferenceVar: v}, nil)`. Drop the token.
8. Transaction guarded by `op`: `issued_digest =
   relayEnvelopeDigest(v.Envelope)`, `sealed_to = sealer.Fingerprint()`,
   `phase = publish`, `resume_error = ''`, `resume_failed_at = 0`, and
   `inferenceOweTx(tx, "publish phase")`.
9. `publishInference(hold, false)` marks it `done`. `errInferenceBehind` or
   a lease loss returns the Task 0 B "enabled, not yet published" answer;
   the worker finishes the row.
10. Audit `inference-enable` with the identity, never the key.

**Disable** (the shape of `relayDisableWalk`, `relayops.go:1334-1382`): no
row is `errInferenceNotEnabled`; disabled and `done` is a no-op. Otherwise
one transaction sets `enabled = 0`, `op++`, `phase = config`, `disabled_at
= now`, `credentials = []`, `issued_digest = ''`, `sealed_to = ''`; then
the var is unset, reading first as `relayUnsetConfig` does
(`relayops.go:742-755`), under `policyAttempt`; then `phase = publish`
with `inferenceOweTx`, publish, `done`. **A failed unset does not stop
the revocation** (R2 P1-2): the row stays `config` with `resume_error`,
the door still publishes (the credential is out of the tables, so the
obligation is owed) and answers the Task 0 B "config cleanup retries"
text; the worker retries the unset. Disable is allowed while behind:
publication waits for `recover`, and the answer says the bucket's object
expires within an hour (Task 0 B).

**`inferenceResume(ctx, hold, behind)`** takes the holding its caller
already took (the tick, or `recover`) and never calls `policyWriter`. It
decides from the console database only (§6). Each row runs in
`inferenceResumeRow` under `lockAccount`, `inferenceAppLock` and
`appMutation(..., "inference-resume", ...)`, on a context bounded to 20
seconds; each bundle write follows `policyAttempt(ctx, hold)` on the
attempt's context, and a refusal returns `errInferenceLeaseLost` with the
row's phase unchanged. An enabled row in `config` re-runs enable steps 5
to 8 (fresh generation, same incarnation; the earlier secret was never
confirmed delivered) and ends in `publish`; it is skipped while `behind`.
A disabled row in `config` re-runs the unset and ends in `publish`.
Resume never signs or writes `authority.Key`; the tick's one
`publishInference` marks rows `done`.

**Rows fail alone** (R2 P1-2). A row's error (a malformed bundle, say)
goes to its `resume_error` and `resume_failed_at` in its own transaction,
is logged with the app, and the loop moves on. The row waits 5 minutes
before it is selected again, so a failing enable does not mint and
publish every minute. Only `errInferenceLeaseLost` stops the loop. The
joined row errors fail the run after the tick has published (Task 4,
Held); a later success clears them; app status shows them (Task 8).

**Drift** (§6.2) is compared on demand only: on a tick, for an enabled,
`done` row whose `s.changeWatch.Gen("apps/<sqid>/<app>")` differs from the
last value acted on (in memory per lifetime, kept on a failed read so the
next tick retries; the shared watch is never polled here), and when
`status` or enable asks. `inferenceDrift` reads the default bundle
once. It is drifted when the var is absent, its envelope digest differs
from `issued_digest`, or `relaySealedToCurrent(v, sealer)` is false (the
app's sealer changed, a fleet key change for instance). Drift sets
`drifted_at` only if zero, advances no `op` or `phase`, and publishes
nothing. A successful enable clears it.

- [ ] **Step 1: Failing tests** (`inference_ops_test.go`; `armRelay`'s
  sealing setup, `sealedFor`, `appconfig.Open` with the test's private key):
  - `TestInferenceEnableDeliversAndPublishes`: the bundle var opens to
    `{url, key, identity}`; `url` is the origin plus `/v1`; the key parses
    with `creds.ParseAppKey` and its hash is the row's credential; the
    identity matches; the object signs that hash; the phase is `done`.
  - `TestInferenceEnableRepeatWritesNothing`: zero bucket writes, `op`
    unchanged.
  - `TestInferenceReenableNewIncarnation`: disable then enable gives a new
    incarnation and generation; the old hash is in no later object.
  - `TestInferenceEnableRefusals`: no URL, no box, no key, behind, an
    undeliverable TCP route, a keyless fleet, a trashed app: each refuses
    with Task 0 B text and writes nothing to the bundle or tables.
  - `TestInferenceEnableInterrupted`: a hook fails after `Apply` lands; the
    row stays in `config`; the resume mints a fresh generation; the
    published hash matches the bundle's key, and the first key is in no
    object.
  - `TestInferenceDisableRetiresFirst`, through the door and real worker
    ticks: the bundle unset fails; the door answers the "config cleanup
    retries" text and the object it published already lacks the
    credential; the row is `config` with `resume_error`; once the bundle
    reads again, the tick 5 minutes on unsets and marks `done`.
  - `TestInferenceResumeFailureIsolated` (R2 P1-2; `cfg.Bucket`,
    `fakePolicyLeaser`, ticks through `s.inferenceTick`): apps A, B and C
    enabled and published; A's bundle is malformed JSON; A and B are
    disabled rows left in `config` (a crash past disable's first
    transaction). Tick 1's events: `lease`, A's failed read, B's unset,
    `get`, `put`; the object lacks A and B and carries C; B `done`, A
    `config` with `resume_error`; the run failed naming A only. Ticks 2-5
    read no A bundle; over 30 ticks A fails every 5 minutes while `Put`s
    land at minutes 15 and 30. Again with A an enabled `config` row: no
    new generation between retries.
  - `TestInferenceDisableWhileBehind`: the credential leaves the tables, no
    object is written, the answer is the Task 0 B text.
  - `TestInferenceDisableCompletes` (R3 P1-1): enable and publish `shop`;
    disable through the door: the row is `done` at disable's `op`, and
    `inferenceIdentityHeldTx` is false, so rename and move pass.
  - `TestInferenceDriftOnScopeMove` (stub watch): a member overwrites the
    var with `appconfig.Apply`; `drifted_at` is set once and kept by later
    ticks; no `op`, `phase` or publish change; a tick with no scope move
    reads no bundle; disable then enable clears it.
  - `TestInferenceEnableOnDriftRefuses` (P2-7): a drifted, `done` app;
    enable answers the D line with incarnation, generation, credentials and
    `op` unchanged and no `Apply`; disable then enable gives a new
    incarnation and clears `drifted_at`.
  - `TestInferenceDriftOnSealerChange`: a changed sealer is drift.
  - `TestInferenceDriftNeverRepairs`: 10 ticks after drift make no `Apply`.
  - `TestInferencePublisherStateMachine` gains:
    9. **Interrupted enable, no holding yet** (P1-3; `cfg.Bucket`,
       `s.policyCur == nil`, an enabled row in `config`): events exactly
       `lease, apply apps/<sqid>/<app>/..., get, put`; the `Apply` ran on
       holding 1's attempt context; the row ends `done`, same incarnation,
       the object carrying the new generation.
    10. **Refused** with that row: no `Apply` or `Put`, the row still
        `config`; the next tick finishes it.
    11. **Lost** in the `Apply` hook: no `Put`, the row not `done`; holding
        2 finishes it at the next tick.
    12. **Behind** with an enabled and a disabled row in `config`: only the
        disabled row's var is unset; no mint, no `Get`, no `Put`.
  - `TestInferencePublishObligationSim` gains its failing-row draw.
- [ ] **Step 2: Run** `go test ./internal/console -run 'InferenceEnable|InferenceReenable|InferenceDisable|InferenceResumeFailure|InferenceDrift|InferencePublisherStateMachine|InferencePublishObligation' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, `-race` once, then
  `go test ./internal/console -run 'TestPassFailureLogsAlsoFailTheJob|TestEveryWorkerReportsItsRuns' -count=1`: PASS.
  Mutation checks (13): publish before retiring on disable; keep the
  credential on disable; return from the resume loop at the first row
  error (B waits behind A); skip the tick's publish when resume returned
  any error; mark `done` only rows the enabled projection read; reuse the generation on resume; skip
  `relayNoDelivery`; skip the sealed-to comparison; let drift advance
  `phase`; drop the behind check in `inferenceReady`; mint on a drifted
  `done` row; resume before `policyWriter` (row 9; a zero holding is
  refused, `policylease.go:237-239`); resume enabled rows while behind
  (row 12).
- [ ] **Step 5: Commit** `console: enable and disable inference, deliver the key, detect drift`.

### Task 6: Operator doors for aliases, prices and credits (Opus; per-task Astra review: money, security gate)

**Files:** Create `internal/console/apiinference_ops.go`,
`internal/console/inference_copy.go`,
`internal/console/apiinference_ops_test.go`. Modify `routedecls.go`
(beside the relay family, `routedecls.go:1213-1229`, each with
`Gate: gateNoHostClaim`) and
`svcroutes_test.go` (`closedDoors`).

**Interfaces — Consumes:** `inference.ParseMicro`, `FormatMicro` (plan 1,
re-exported from `store`; R3); `authority.ValidateAlias(a inference.Alias)
error` and `authority.ValidatePrices(p authority.Prices, aliases
map[string]inference.Alias) error` (plan 2; R15), which `Sign` also calls;
Tasks 1 and 4; `authority.Heartbeat`,
`HeartbeatKey`, `DecodeHeartbeat` (plan 2; R3). **Produces:**

```go
func (s *Server) apiInferenceOperator(w http.ResponseWriter, r *http.Request) (addr string, ok bool)
func (s *Server) handleAPIInferenceCredit(w, r)    // POST {account, amount, currency?, note?} -> 201 {id, account, amount, currency, revision}
func (s *Server) handleAPIInferenceCreditGet(w, r) // GET .../credits/{id} -> {id, state: applied|pending|refused, balance?, currency, read_at?}
func (s *Server) handleAPIInferenceAliasSet(w, r)  // PUT {vendor, model, input_cap, max_tokens_default, max_tokens_cap, reasoning, efforts[], reasoning_in_cap}
func (s *Server) handleAPIInferencePriceSet(w, r)  // PUT {currency | vendor:true, input, output, cached_input?} decimal per 1M
func (s *Server) inferenceHeartbeat(ctx context.Context) (*authority.Heartbeat, error) // one Get of HeartbeatKey(InferenceBox); absent = nil
```

Each operator door runs `apiInferenceOperator`, `allowWrite`, a strict
body parse (unknown fields refused), validation, the transaction,
`auditSystem`, then a detached publish under `doorKeyPublishBudget`
(`apidoorkeys.go:162-166`) with `policyWriter`. A publish failure after
the commit answers 202 with the Task 0 B "saved, the publisher retries"
text; the worker publishes at its next tick.

**Validation: the signer's rules, before the commit (R15).** A committed
setting `Sign` refuses would stop every later publication until the last
object expired for every app. So the doors call plan 2's validators inside
the write transaction, after writing the candidate row and before
`Commit`, on values read back from it; an error rolls back and answers 400
with the Task 0 B text naming the field, and nothing is published.

- **Alias set**: `inference.Alias` with `Name` from the path, so map key
  and `Name` agree (plan 2's `valid()` refuses otherwise);
  `authority.ValidateAlias(a)` (name, vendor, model regex, caps, efforts);
  then `authority.ValidatePrices` on the tables' prices with the new alias
  map. The door adds only §7's effort vocabulary (`low`, `medium`, `high`)
  and the `-reasoning-in-cap` wording.
- **Price set**: an existing alias (404 otherwise); currency `usd`, `eur`
  or `gbp`, or `vendor: true` with none; amounts from `ParseMicro`;
  `cached_input` defaults to `input` (§7); then
  `authority.ValidatePrices(p, aliases)` on the whole would-be
  `authority.Prices`, `Version` included, and the full alias map keyed by
  `Name`. Each set increments `inference_publish.price_version` and stamps
  the row.

**Credits.** A credit names a live sqid (`AccountBySqid`, not
tombstoned; else 404 naming nothing), an amount from `ParseMicro`, an
optional currency, and a note of at most 200 printable bytes. The billing
currency comes from `BillingAccount(acct.ID)` (`billingstore.go:387`)
before `insertInferenceCreditTx`; refusals map to Task 0 B, and
`errInferenceBehind` is a 409 with the D line. The credit wait reads one
heartbeat: `applied` with the balance when the id is in
`credits_applied[account]`, `refused` when the heartbeat lists it refused,
`pending` otherwise, a missing heartbeat included.

- [ ] **Step 1: Failing tests** (`apiinference_ops_test.go`):
  - `TestInferenceOperatorGate`, each operator door: a service credential
    at any role gets the closed-door 403 (the door is in `closedDoors`);
    the handler called directly with a service principal answers 404 (R3
    P1-2); a member who
    is not an operator gets 403 with Task 0 copy; an address on
    `CARLOS_STORE_OPERATORS` only gets 403; one on `SystemOperators` passes.
  - `TestInferenceAliasValidation`: one case per door rule; the reasoning
    refusal names `-reasoning-in-cap`.
  - `TestInferenceRejectedSettingKeepsSigning` (P1-5): an empty, spaced
    or 129-character model; nine efforts; vendor `Open_AI`; alias
    `version`; default above cap; a negative price; currency `jpy`. Each
    is 400 with `inference_aliases`, `inference_prices` and
    `inference_publish` byte-identical and no `Put`; then a forced publish
    and a tick 15 minutes later each write an object `authority.Open`
    verifies.
  - `TestInferencePriceSet`: `cached_input` defaults; unknown alias 404;
    one version increment per set; `Prices.Version` is the maximum.
  - `TestInferenceCreditDoor`: 201 with a 32-hex id; the object signs the
    entry and `accounts[sqid].currency`; `auditSystem` names operator and
    id; a second credit in another currency is 409 with no row; a
    tombstoned account is 404; `1.0000001` is refused.
  - `TestInferenceCreditFrozenWhileBehind`: 409, nothing in the tables, no
    Put.
  - `TestInferenceCreditPublishFails`: a failed Put answers 202, the row
    persists, the next tick publishes it.
  - `TestInferenceCreditWait`: absent heartbeat `pending`; applied
    `applied` with the balance; refused `refused`; each poll is one `Get`.
  - `TestInferenceOperatorDoorsClosed`: the four patterns are in
    `closedDoors`; `TestNoRoleReachesAMintFleetOrPolicyDoor` and
    `TestEveryClosedDoorRefusesAServiceCredential` pass. `walkClosedDoors`
    (`svcroutes_test.go:1915`) gains `"{alias}", "fast"` in its replacer,
    and its pinned count (123 today, `:1946`) rises by four, the message
    naming the four inference operator doors; Task 7 adds one (recover),
    Task 8 four (enable, disable, account status, models) (R3 P1-2).
  - `TestInferenceDoorsOffOnHostClaim` (P1-4): no pattern is in
    `newClaimCase`'s `claimEntries` (each 404s there); each is registered
    on `newConsoleFixture`. Tasks 7 and 8 extend its list.
- [ ] **Step 2: Run** `go test ./internal/console -run 'InferenceOperator|InferenceAlias|InferenceRejectedSetting|InferencePrice|InferenceCredit|InferenceDoorsOffOnHostClaim|NoRoleReachesAMint|EveryClosedDoor|AdminIsRefused' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, `-race` once, then
  `go test ./internal/console -run 'Svc|Route|Parity' -count=1` (the route
  census passes on an unchanged `claim-routes.txt`): PASS. Mutation checks (7): admit
  store operators; drop the person check; drop `reasoning_in_cap`; drop the
  behind refusal at the door; accept a tombstoned account; skip the
  `ValidateAlias` call (an empty model commits and the forced publish
  fails); drop `gateNoHostClaim` from one door (the route census reports
  it as new).
- [ ] **Step 5: Commit** `console: operator doors for inference aliases, prices and credits`.

### Task 7: `authority recover` (Opus; per-task Astra review: security gate, money; Fable second review)

**Files:** Create `internal/console/inference_recover.go`,
`internal/console/inference_recover_test.go`. Modify `apiinference_ops.go`
(the door) and `routedecls.go` (`Gate: gateNoHostClaim`).

**Interfaces — Produces:**

```go
type inferenceRecoverPlan struct {
    BucketRevision, DatabaseRevision, PublishRevision uint64
    Retire    []inferenceRetiree          // {Account sqid, App, Incarnation, Enabled}: every row enabled or not done
    Import    []authority.Credit          // object credits whose id is not in the tables
    Accounts  map[string]string           // object accounts the tables lack -> currency
    Conflicts []inferenceCurrencyConflict // {Account, Tables, Object}
    Clashes   []string                    // credit ids on both sides with different content
    Aliases   []inference.Alias; Prices authority.Prices // as they stand in the tables
    ObjectFound bool
}
func (s *Server) inferenceRecoverPlan(ctx context.Context, hold policyHolding) (inferenceRecoverPlan, error)
func (s *Server) inferenceRecover(ctx context.Context, hold policyHolding, by string) (inferenceRecoverPlan, error)
var errInferenceRecoverConflict error
func (s *Server) handleAPIInferenceRecover(w, r) // POST {"confirm": bool}: false -> 200 plan; true -> 200 plan + published_revision
```

**`recover`** (§6.3, decision 11), an operator verb under the policy writer
holding:

1. **Read.** `policyAttempt`, `Get`, `authority.Open` on the bucket's object.
   An unverifiable object is reported and treated as none; an expired one
   is used, because its signature is what makes it authentic.
2. **Plan**, read-only, in one read transaction. `Retire` is every row
   enabled or not `done`. `Accounts`, `Conflicts`, `Import` and `Clashes`
   compare the object's `accounts` and `credits` with the tables by sqid
   and credit id. `PublishRevision = max(bucket, database) + 1`. With
   `confirm: false` the door returns the plan and writes nothing.
3. **Refuse up front.** Any `Conflicts` or `Clashes` is
   `errInferenceRecoverConflict`: a 409 with the plan, nothing written. A
   partial recover would sign a currency map that disagrees with the
   gateway's for that account.
4. **Recover, in one write transaction**, with the account locks taken in
   sqid order and each retiree's `inferenceAppLock` held: each `Retire` row
   gets `enabled = 0`, `credentials = []`, `op++`, `phase = config`,
   `disabled_at = now`, `issued_digest = ''`; insert the `Accounts` rows and
   the `Import` credits (`operator = "recover"`, `note = "imported from
   revision N"`, `imported_from = N`); set `inference_publish.revision =
   max(bucket, database)`, `behind_since = 0`, `recovered_at = now`, and
   `inferenceOweTx(tx, "recover")`; audit `inference-recover` with the
   counts.
5. `publishInference(hold, true)`. A failure is reported; step 4's
   obligation stands, so the next held tick Puts even when the recovered
   hash equals `published_hash` (R2 P1-1: empty `Retire`, unchanged hash).
6. `inferenceResume(ctx, hold, false)` unsets every retired app's var;
   each row moved to `publish` raises the obligation, and a second
   `publishInference(hold, false)` Puts and marks them `done`. Failures
   are the worker's: the obligation stands, rows retry alone (Task 5).

The answer lists every retired `(account, app)` (§6.3 step 1) and prints
aliases and prices as re-signed (§6.3 step 4).

- [ ] **Step 1: Failing tests** (`inference_recover_test.go`; a "restore"
  is a second `Server` on a `VACUUM INTO` copy of `console.db`, sharing the
  bucket):
  - `TestInferenceRecoverDryRunWritesNothing`: no `Put`; table bytes
    unchanged.
  - `TestInferenceRecoverRetiresEveryCredential` (signing test 2): enable A
    and B, snapshot, enable C, credit; the restored console is behind;
    recover; no later object holds A's, B's or C's pre-recover hashes; the
    answer lists A and B; every retired row ends `done` (R3 P1-1);
    re-enabling A mints a new incarnation.
  - `TestInferenceRecoverForcedPutFails` (R2 P1-1, the finding's case,
    through real worker ticks): publish an empty app set, snapshot, enable
    `shop` and publish; on the restored console, the clock within 15
    minutes of the snapshot's publish, recover with the `Put` hook
    failing. The answer reports the failure; `Retire` is empty; the
    recovered hash equals the snapshot's `published_hash`; `publish_due >
    0`. The next tick's events are exactly `lease, get, put`, and the
    object, at a revision above the post-snapshot one, lacks `shop`'s
    credential. The same again with the `Get` failing, so step 5 records
    nothing and only step 4's raise holds the obligation.
  - `TestInferencePublishObligationSim` gains the `recover` draw.
  - `TestInferenceRecoverImportsCreditsById`: post-snapshot credits are
    imported once with `imported_from`; a second recover imports nothing;
    new credits get fresh ids and the next object carries both sets.
  - `TestInferenceRecoverCurrencyFromObject`: an account first credited
    after the snapshot has the object's currency after recover.
  - `TestInferenceRecoverConflictRefuses`: tables `eur`, object `usd`:
    409, both in the plan, nothing written, still behind. The same for a
    credit id clash.
  - `TestInferenceRecoverExpiredObject`: an object signed 3 hours earlier
    is verified, imported from and stepped past.
  - `TestInferenceRecoverUnverifiable`: a wrong-key object gives
    `ObjectFound: false`, nothing imported, overwritten by the publish.
  - `TestInferenceCreditsFrozenUntilRecover`: behind refuses credits; after
    recover a credit lands.
  - `TestInferenceRecoverDoorGate`: in `closedDoors`; operator only; no
    `confirm` field is a dry run; the pattern joins
    `TestInferenceDoorsOffOnHostClaim`'s list.
- [ ] **Step 2: Run** `go test ./internal/console -run 'InferenceRecover|InferencePublishObligation|InferenceCreditsFrozen|InferenceDoorsOffOnHostClaim|TestClaimConsoleRouteCensus' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, `-race` once: PASS. Mutation checks (8):
  skip disabled-but-not-done rows; import by total, not by id; take the
  tables' currency on a conflict; set the revision to the database's only;
  write before the conflict check; leave `behind_since` set; drop the
  `inferenceOweTx` call in step 4 (the failed-`Get` case idles); accept an
  unverifiable object's credits.
- [ ] **Step 5: Commit** `console: carlos inference authority recover`.

### Task 8: Customer doors for enable, disable, status and models (Opus; per-task Astra review: security gate)

**Files:** Create `internal/console/apiinference.go`,
`internal/console/apiinference_test.go`. Modify `routedecls.go` (each door
`Gate: gateNoHostClaim`) and `svcroutes_test.go` (`closedDoors`;
`mintDoors` gains `"/inference/enable"` and `"/inference/disable"`).

**Interfaces — Consumes:** Tasks 4 to 6 (`inferenceHeartbeat`);
`s.relayAppRoutes`, `s.relayAckHosts` (`relayops.go:1784`),
`s.relayConfigAcks` (`relayops.go:1554`); `ConfigAck.InferenceIdentity`
(Task 3); `authority.Heartbeat`, `authority.HeartbeatPrefix` (plan 2).
**Produces:**

```go
type inferenceAppStatus struct {
    App string; Enabled bool; Incarnation, Generation, Identity, Phase string
    Adopted []inferenceRouteAdoption // {Host, State: adopted|hibernating|restart-failed|pending|agent-too-old|no-delivery}
    Drifted bool; DriftedAt string
    CleanupError, CleanupFailedAt string // resume_error, resume_failed_at (Task 5)
    Deployment inferenceDeploymentStatus
}
type inferenceDeploymentStatus struct {
    Gateway, Host string // "" when CONSOLE_INFERENCE_URL is unset; Host is inference.<domain>
    BoxExpected, BoxSeen string
    CutOff []inferenceCutOff // the three §5.3 tiers, Task 0 copy
    Behind bool; BehindSince, LastRecover, LastDetectedRestore string
    PublishedRevision uint64; PublishedAt string
    PublishOwed, TooLarge bool // publish_due > 0; projection hash == unsignable_hash (Task 0 B line)
}
type inferenceAccountStatus struct {
    Account, Currency, Balance string // FormatMicro; Balance "" without a heartbeat
    OpenGrants int; HeartbeatAge string
    Unapplied []string // console entry ids within 90 days absent from credits_applied[account]
    Unknown int        // console entries older than 90 days (§8.8)
    Apps []inferenceAppStatus; Deployment inferenceDeploymentStatus
}
type inferenceModel struct{ Alias, Input, CachedInput, Output string; MaxTokensDefault, MaxTokensCap int64; ReasoningEfforts []string }
```

**Enable and disable** call `apiPerson`, `apiAccountApp`, `allowWrite`,
then Task 5. They answer the row's public fields, never the key; disable
carries `CutOff`. **App status** (Allow Admin) reads the tables, drift on
demand (one bundle GET), and adoption: the app's routes and acks through
the relay's ack reader. A delivered config is not adoption: `finishHost`
sets the identity before it learns whether the restart woke anything
(`sync.go:813-842`). Each route takes the first match, as
`apirelay.go:415-429` orders its own: `no-delivery` (`relayNoDelivery`);
`agent-too-old` (schema below `inferenceIdentitySchema`); `pending` (no
ack, or not the current identity); `hibernating` (`Hibernating`);
`restart-failed` (`RestartError`); `adopted` (`Restarted`); else `pending`.
**Account status** (person)
adds one heartbeat read, filtered to the caller's account only (§7.2);
`at_hold_settlements_24h` is deployment-wide and not shown. `BoxSeen` is
the heartbeat's `box` for `CONSOLE_INFERENCE_BOX`; with the box unset or
its heartbeat absent, one bounded list of `authority.HeartbeatPrefix` (at
most 10 keys), on demand only, as §7's "Finding the box label" needs.
**Models** (person) lists aliases priced in the account's inference
currency, the billing currency standing in until one is fixed; with
neither, an empty list and the Task 0 "no balance yet" copy. Tables only.
With `CONSOLE_INFERENCE_URL` unset every customer door answers 503 with the
Task 0 "no gateway" sentence; the doors stay registered so the CLI can say
so (§5.2).

- [ ] **Step 1: Failing tests** (`apiinference_test.go`):
  - `TestInferenceEnableDoorPersonOnly`: every service role, Admin
    included, gets the closed-door 403 on enable and disable, and the
    handlers called directly with a service principal answer 404 (R3
    P1-2); both are in `closedDoors` and
    match `mintDoors`; `TestNoRoleReachesAMintFleetOrPolicyDoor` and
    `TestAdminIsRefusedAtAClosedDoor` pass.
  - `TestInferenceStatusAdminReaches`: an Admin credential for app A reads
    A; app B is a 404 byte-identical to an unknown app.
  - `TestInferenceStatusAdoption`: current-identity acks that restarted
    (`adopted`), hibernate (`hibernating`, P2-6), failed (`restart-failed`)
    or neither (`pending`); old-schema and previous-identity acks; a TCP
    route without file delivery. Each in its state.
  - `TestInferenceStatusDrift`: an overwritten bundle gives the D line.
  - `TestInferenceAccountStatusOwnAccountOnly`: a heartbeat for two
    accounts; only the caller's facts, and the other sqid nowhere in the
    body.
  - `TestInferenceAccountStatusUnapplied`: applied, not applied, and older
    than 90 days; `Unapplied` names the second, `Unknown` is 1.
  - `TestInferenceStatusBehind`: behind and last-recover set; the D line.
  - `TestInferenceStatusCleanupAndTooLarge`: a row with `resume_error`
    shows the cleanup line; an `unsignable_hash` equal to the projection's
    shows "authority object too large".
  - `TestInferenceStatusBoxSeen`: box set, one Get; unset, one list capped
    at 10 and one Get.
  - `TestInferenceModelsCurrency`: an alias priced in `eur` only is seen by
    an `eur` account, not a `usd` one, and by an account with no inference
    currency and billing `eur`.
  - `TestInferenceNoGatewayDoors`: URL unset gives 503 with the copy on all
    five doors.
  - `TestInferenceDoorsNeverReturnKey`: no `cik1.` in any enable, status or
    disable body.
  - `TestInferenceDoorsOffOnHostClaim` gains the five customer patterns.
- [ ] **Step 2: Run** `go test ./internal/console -run 'InferenceEnableDoor|InferenceStatus|InferenceAccountStatus|InferenceModels|InferenceNoGateway|InferenceDoorsNever|InferenceDoorsOffOnHostClaim|NoRoleReachesAMint|EveryClosedDoor|AdminIsRefused' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, `-race` once, then
  `go test ./internal/console -run 'Svc|Route|Parity|InstanceRole' -count=1`
  (with `TestClaimConsoleRouteCensus` passing on an unchanged
  `claim-routes.txt`): PASS. Mutation checks (6): `Allow(Admin)` on
  enable; drop the heartbeat's account filter; count an old-schema ack as
  adopted; answer `adopted` on a matching identity before the
  `Hibernating` check (the hibernating ack reads `adopted`); return the key
  in the enable body; drop the `apiPerson` wall.
- [ ] **Step 5: Commit** `console: inference doors for enable, disable, status and models`.

### Task 9: The CLI verbs, parity and docs (Sonnet)

**Files:** Create `inference_console_cmd.go`,
`inference_console_cmd_test.go`, `approved_inference_copy_test.go` (root
package). Modify plan 3's `inferenceCommand()` (its children),
`parity/parity.tsv`, `parity/packages.tsv`, `parity/cli.tsv` (regenerated),
`docs/parity.md` (regenerated), `docs/site/cli.md` (prose under plan 3's
`### carlos inference`, Task 0 F).

**Interfaces — Produces:**

```go
// children appended to plan 3's node; usage is plan 5's.
rawErr("enable", cust, runInferenceEnable)   // -app, --account, --account-id, --console, --json
rawErr("disable", cust, runInferenceDisable)
rawErr("status", cust, runInferenceStatus)   // [-app]
rawErr("models", cust, runInferenceModels)
rawErr("credit", op, runInferenceCredit)     // -account -amount [-currency] [-note] [-no-wait]
&clireg.Node{Name: "alias", Audience: op, Children: {rawErr("set", op, runInferenceAliasSet)}}
&clireg.Node{Name: "price", Audience: op, Children: {rawErr("set", op, runInferencePriceSet)}}
&clireg.Node{Name: "authority", Audience: op, Children: {rawErr("recover", op, runInferenceRecover)}} // [-confirm]
```

Flags follow §12, each verb on a `flag.ContinueOnError` FlagSet with the
error-returning session helpers of `release_pull.go`, as `usage_cmd.go`
does (`resolveMode`, `apiAccount`, `sess.defaultAccount`; not
`requireAPISession`, `resolvedAccount` or `resolvedApp`, which call
`log.Fatal`). `--json` prints the door's body unchanged; human output is
the Task 0 A layout. `credit` waits by default: it polls `GET
.../credits/{id}` every 5 seconds on a seamed ticker for up to 2 minutes,
then prints `applied` with the balance, `refused`, or the A `pending`
sentence (§8.8 "Waiting for the fold"). `authority recover` without
`-confirm` prints the plan and the A line saying to re-run with `-confirm`.

Parity rows go in a `# inference` block, CLI side only (API routes are
never members):

```
inference	inference	gap	inference enable ; inference disable ; inference status ; inference models		wp-inference		The gateway has no console page yet.
inference-operator	inference	operator	inference credit ; inference alias set ; inference price set ; inference authority recover				Operator only: a system operator (CARLOS_SYSTEM_OPERATORS) credits accounts, sets aliases and prices, and recovers after a console restore.
```

`packages.tsv` gains `wp-inference	Inference in the console	`, the
discussion empty until the controller files it. Plan 5 appends `inference
usage` to the first row.

- [ ] **Step 1: Failing tests** (`inference_console_cmd_test.go`, each
  against a fake console): `TestInferenceEnableOutput` (approved text;
  `--json` passes the body through); `TestInferenceDisableShowsCutOffs`;
  `TestInferenceStatusOutputs` (one fixture per Task 0 state);
  `TestInferenceModelsOutput`; `TestInferenceCreditWaits` (pending,
  pending, applied prints the balance; always pending prints the pending
  line after the seamed 2 minutes; `-no-wait` does not poll);
  `TestInferenceRecoverDryRunThenConfirm`; `TestInferenceVerbErrorsReturn`
  (a missing flag, an unknown flag, no session, a non-2xx answer: each a
  returned error, no exit); `TestInferenceAliasRefusesReasoningWithoutCap`
  (before any request); `approved_inference_copy_test.go` (every A string
  verbatim).
- [ ] **Step 2: Run** `go test . -run 'Inference|ApprovedInference' -count=1`: FAIL.
- [ ] **Step 3: Implement**, then `make parity-doc` and the cli.md prose.
- [ ] **Step 4: Run** `go test . ./internal/docsite ./internal/parity -run 'Inference|Parity|CLI|DocSite' -count=1`,
  then `GOOS=darwin go build . && GOOS=windows go build .`: PASS.
- [ ] **Step 5: Commit** `cli: carlos inference verbs for members and operators`.

### Task 10: The console half of the request budget (Sonnet)

**Files:** Create `internal/console/inference_budget_test.go`. This is the
console half of §10's table and §17's "Request budget"; plan 2 owns the
gateway half.

- [ ] **Step 1: Test** `TestInferenceConsoleRequestBudget`. Setup: a
  `release.RequestCounter` over a `DirStore`; `fakePolicyLeaser` with
  `cfg.Bucket` set; five enabled apps in two accounts; a stub change watch
  with no movement; the publisher driven through `s.inferenceTick` on a
  fake clock for 1,440 one-minute ticks. Assertions:
  - **A quiet day:** exactly 96 `Get` and 96 `Put` of `authority.Key`;
    zero `List`; zero bundle and heartbeat reads; no other key touched; one
    lease acquisition (renewals are the lease's own, outside
    `release.Store`).
  - **A credit**, then **an alias change:** each one more `Get` and `Put`
    of `authority.Key` at the next tick, and nothing else.
  - **An enable:** one more `Get` and `Put` of `authority.Key`; its bundle
    `Apply` and route reads are counted against the measured numbers,
    written as constants with a comment (on demand, not steady state).
  - **A bundle write to an enabled app** that moves its scope in the stub
    watch: exactly one bundle `Get` at the next tick, no `Put`; the same
    write to an app without inference: zero.
- [ ] **Step 2: Run** `go test ./internal/console -run 'InferenceConsoleRequestBudget' -count=1`: PASS (Tasks 4 to 6 built it; a failure is a defect to fix there).
- [ ] **Step 3: Commit** `console: pin the inference console's request budget`.

### Task 11: End to end (Opus)

**Files:** Create `internal/console/inference_e2e_test.go`.

**Interfaces — Consumes:** plan 1's `inference.NewServer`, `store.Open`,
`vendortest` (`Script.Gate`, `Release`); plan 2's `authority.NewReader`,
`(*Reader).ReadOnce` and `(*Reader).Run(ctx, cut Cutter)`, which ticks at
once on start (R3);
plan 3's `inferencebox.NewBucket` (R1); this plan's doors.

The gateway is assembled in-process from plan 1 and 2 packages as plan 3's
`serve` does (`serve` is root `main` and cannot be imported): the store at
`t.TempDir()/inference.db`; the reader on `inferencebox.NewBucket` over the console's `DirStore`, with
`Pub: s.cfg.Key.Public()` and `BoxLabel` equal to `CONSOLE_INFERENCE_BOX`;
`NewServer` with the reader as `Authority` and `vendortest` as vendor
`fake`; `httptest.NewServer(srv.Handler())`. No AWS is in reach (§11). It
drives the real loop as `internal/edge/tunnel_e2e_test.go` does.

- [ ] **Step 1: Test** `TestInferenceEndToEnd`:
  1. An operator sets alias `fast` (vendor `fake`) with a `vendor` and an
     `eur` price, and credits the account 10.00 `eur`; `ReadOnce`; the
     credit wait answers `applied` with 10.000000.
  2. A member enables `shop` through the door; the key comes from opening
     `CARLOS_INFERENCE` with the test's private key (§17 step 1).
  3. `ReadOnce`. With the app key, `POST /carlos/v1/grants` (cap 1.00)
     gives a task token; `POST /v1/chat/completions` with it returns the
     fake's answer (1,000 input and 200 output tokens); `GET
     /carlos/v1/grants/{id}` shows `spent` equal to the `eur` arithmetic in
     micro-units (§17 step 2).
  4. `DELETE` the grant: 200; the token is then 401 (§17 step 3).
  5. **The running reader** (R2 P2; §17 step 4). Open a streaming
     completion on a new grant whose `vendortest` script holds after its
     first chunk (`Gate: 1`); read that chunk. Disable `shop` through the
     door, then start `go reader.Run(rctx, srv)`, the production wiring
     with the gateway as `Cutter`; its immediate first tick reads the
     disabled object. The held stream ends without `Release` (the next
     read returns within a 10-second context, no sleep) and the app key is
     401 `invalid_api_key`. Cancel `rctx`, wait for `Run` to return; no
     `ReadOnce` before the cut is proven. Mutation: `ReadOnce` for `Run`
     fails it. Then (R3 P2-4) `Release` the fake (a `t.Cleanup` also
     releases it, so a failure leaves no upstream running); poll
     `store.Usage` by grant, within a 10-second context, until this grant
     shows its request settled; `ReadOnce` refreshes the heartbeat.
  6. **Decision 11.** Enable `shop` again; snapshot `console.db` (`VACUUM
     INTO`); enable `blog`; `ReadOnce`; `blog`'s key works. A second
     console on the snapshot, same bucket, is behind; `recover -confirm`;
     `ReadOnce`: `shop`'s and `blog`'s pre-recover keys are 401. Put the
     pre-recover object's bytes back and `ReadOnce`: both still 401, the
     lower revision refused. Re-enable `shop` on the recovered console; its
     new key works.
  7. The account status door shows 10.00 less both charges (steps 3 and
     5), from the gateway's heartbeat, and only this account's facts.
- [ ] **Step 2: Run** `go test ./internal/console -run 'InferenceEndToEnd' -count=1`, then once with `-race`: PASS.
- [ ] **Step 3: Commit** `inference: an end-to-end test from enable to recover`.

### Task 12: Census, code health and the gate (controller)

- [ ] **Step 1:** `make census-card`. This plan's in-scope changes are
  Task 3's `internal/appconfig` files and Task 9's root package files (plus
  plan 3's node file if Task 9 touched it); `internal/console` and
  `cmd/console` are out of scope. CLAIMS: for Task 3, the ack gains a field
  decoded from the app's own sealed var, and no root read is added; for
  Task 9, the new verbs call console doors only.
  `make census-propose NAME=inference-console CLAIMS=<file>`; commit the
  overlay, chain line and card.
- [ ] **Step 2:** Astra census review (brief from
  `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, the card, the branch
  diff); record the verdict on #280 with the tip.
- [ ] **Step 3:** `make code-health` (`make code-health-record` if counts
  fell); `make staticcheck`; `gofmt -l .`. A console file near 3,000 lines
  is split by concern before it lands.
- [ ] **Step 4:** Full gate once: `go build ./... && go vet ./... && make
  test`, `make race`, cross builds. Push and read `amadan ci status`.

### Task 13: Whole-branch review and hand-off (controller)

- [ ] **Step 1:** Whole-branch Astra review (template brief; round history
  carried; three rounds at most; stops at the first round with no P1). The
  brief names §6 and §6.3 as revision-8 text not reviewed on its own (§19),
  Review Focus 1 to 5, and Task 2's identity-operations table.
- [ ] **Step 2:** Apply P2s; P3s go to a follow-up list on the branch.
- [ ] **Step 3:** CI green on the tip; `amadan branch describe`; report to
  the coordinator. The merge waits for plans 1 to 3 on this branch and the
  dev end-to-end of §18.2. No merge here.

## Interfaces agreed (controller reconciliation, 2026-11-30)

Settled by R1 to R6 in `2026-11-30-inference-plans-interfaces.md`. The
console may import both `internal/release` and `authority` (R1).

**Consumes from plan 1:** `creds.NewAppKey`, `creds.ParseAppKey`;
`inference.ParseMicro` and `FormatMicro`, defined in `store` and
re-exported (R3); `inference.NewServer`, `store.Open`, `vendortest` and
`inference.Alias` for the recover plan and the end-to-end test.

**Consumes from plan 2:** `Sign`, `Open` in place of the requested
`VerifyAnyAge` (R3), `Object` and its shape types, `Key`, `Domain`,
`HeartbeatPrefix`; `Heartbeat` with `credits_refused`, `HeartbeatKey`,
`DecodeHeartbeat` (R3); `NewReader(cfg) (*Reader, error)`,
`ReaderConfig.Now` and `(*Reader).ReadOnce(ctx) error` as the
end-to-end seam, and `Run(ctx, cut Cutter)` for the running-reader step
(R3); `ErrInvalid` from `Sign`, which includes a wire over `MaxWireBytes`
(plan 2 round 2); `ValidateAlias(a inference.Alias) error` and
`ValidatePrices(p Prices, aliases map[string]inference.Alias) error`, both
also called by `Sign`, which refuses an alias whose map key is not its
`Name` (R15). `ValidAlias` and `ValidVendor` are no longer called here.

**Consumes from plan 3:** the `inference` clireg node,
`Audience: clireg.Customer`, under which Task 9 appends its verbs; the
`### carlos inference` heading; `inferencebox.NewBucket`; `ListenAddr`
(R4).

**Produces:** nothing a sibling imports. Enable and disable are
person-only (R5): `svcrole.Set{}`, in `closedDoors` and `mintDoors`.

**Own change:** `publishInference(ctx, hold policyHolding, force bool)`
(R17); decision 14 is R16.

## Spec ambiguities decided

1. **Enable and disable are person-only** (R5), where §12's relay doors
   are `Allow(Admin)`: they mint and retire a spending credential. App
   status keeps `Allow(Admin)`.
2. **"Live" for the projection** is an `apps` row with the same lifetime,
   account and name, `deleted_at = 0`, in a live account. A trashed app
   returns on restore with its key; a rename that slipped past Task 2
   drops the identity rather than signing the wrong name.
3. **Restore detection** is the bucket being ahead, so "has not recovered"
   (§6.3, §17) is `behind_since` set; `status` shows `behind_seen_at` and
   `recovered_at`. With no restore runbook, the mandatory step goes in
   `docs/site/cli.md` (Task 0 F).
4. **A currency conflict refuses the whole recover**, not "that account"
   (§6.3): a partial recover would sign an `accounts` map the gateway
   disagrees with. A credit id clash refuses the same way.
5. **"The newest verified object" is the bucket's**, verified ignoring
   expiry; the union by credit id covers the database's own.
6. **"Marks a publish pending" is one stored obligation**, `publish_due`
   (Task 4): the hash comparison raises it for every table change;
   recover, a row awaiting publication, the re-sign deadline and `force`
   raise it explicitly; only a fenced Put's success lowers it. A derived
   trigger alone lost a forced publication with an unchanged hash (R2).
7. **A placement or key change is not an identity change**: placement onto
   another sealing key is refused (Task 2); a fleet key change is drift.
8. **Refuse up front.** Enable refuses with no box or while behind;
   disable is allowed while behind (the old object expires within an hour).
9. **`CONSOLE_INFERENCE_URL` is an `https` origin**, delivered plus `/v1`;
   an invalid value is logged and treated as unset.
10. **The operator list is `CARLOS_SYSTEM_OPERATORS`**, not the store
    operators `apiSystemOperator` checks.
11. **Customer status omits `at_hold_settlements_24h`** (deployment-wide).
12. **A resumed enable mints a fresh generation** (§6.2).
13. **The credit wait is its own operator door**, since the operator need
    not be a member of the credited account.
14. **Off on a host-claim console** (the spec is silent): the boundary
    refuses the unclassified `authority.Key`
    (`hostops/mutation_classifier.go:101-181`), per-app authority like
    `control/relay.json`; media conversion set the precedent (R16).
15. **Enable on a drifted app refuses** with §6.2's "run disable then
    enable" and changes nothing; the incarnation moves only on disable
    then enable (§6.1).

## Review history

Three Astra rounds at most, stopping at the first with no P1 (AGENTS.md
"Stopping rules"); the history is carried in every brief.

**Round 1** (`CODEX-FINDINGS-INFERENCE-PLAN-4-R1.md`, NOT READY):

- P1-1: `dirty` compares with `published_hash`, set only by a good Put (row 4).
- P1-2: `startClaimWorker` line, `TestInferencePublisherStartsAndStops`.
- P1-3: one state machine; the holding before any write (rows 9 to 12).
- P1-4: SQL, worker and job inventories; doors `gateNoHostClaim` (decision 14).
- P1-5: `ValidateAlias`/`ValidatePrices` before commit (R15).
- P2-6: adoption checks `Hibernating`, `RestartError`, `Restarted`.
- P2-7: enable on drift refuses and changes nothing (decision 15).
- P2-8: tombstoned-account and renamed-app fixtures, one predicate each.

**Round 2** (`CODEX-FINDINGS-INFERENCE-PLAN-4-R2.md`, NOT READY):

- P1-1, stopping rule 2 (R1 P1-1's family), no new trigger. Invariant: a differing hash or an unmet force always gets a next-tick attempt, and no failure clears it. Held by one `publish_due`, lowered only by a fenced Put's success; `TestInferencePublishObligationSim`.
- P1-2: rows fail alone (`resume_error`, 5-minute retry); the tick and the disable door publish regardless; `TestInferenceResumeFailureIsolated`.
- P2: Task 11 step 5 cuts a held stream through `Reader.Run` with the gateway as cutter.
- Plan 2 sibling: `Sign`'s `ErrInvalid` (too large) keeps `publish_due` owed; Too large, no retry until the content changes (row 4c).

**Round 3** (`CODEX-FINDINGS-INFERENCE-PLAN-4-R3.md`, NOT READY; R2's three resolved). Fixes applied per Astra R3; no R4, coordinator ruling 2026-11-30. The per-task build reviews re-check these areas specifically.

- P1-1: the projection transaction captures pending `(lifetime, op, phase)` rows, disabled included; a successful Put completes those still matching; `TestInferenceDisableCompletes`, recover's retirees end `done`.
- P1-2: HTTP tests expect the closed-door 403, handlers keep and test their person checks directly; `walkClosedDoors` gains `{alias}` and its count rises per task.
- P1-3: the simulation's `owed` covers explicit obligations at their commits; ordinary changes and the re-sign deadline are asserted after the tick's detection transaction.
- P2-4: Task 11 step 5 releases the held stream, waits for its settlement, refreshes the heartbeat; step 7 counts both charges.

## Sibling requests

- **Plan 2:** keep `ValidateAlias` and `ValidatePrices` (signatures in
  "Interfaces agreed") applying exactly `Sign`'s rules (R15).
- **Plan 2:** keep `Run`'s first tick immediate ("tick now", R3); Task 11
  step 5 relies on it. Keep the wire-too-large refusal of `Sign`
  `errors.Is`-matchable as `ErrInvalid`.
