# Console secrets (slice 2) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the app settings Environments section editable: one card per bundle (All environments first), ordinary settings and browser-sealed secrets, one Save per bundle with a CAS check, and an honest per-route "after you save" report from one shared classifier that the CLI notice also uses.

**Architecture:** A pure classifier `appconfig.ClassifyWrite` sorts every route a write reaches into the spec's five buckets plus exceptions; `AwaitingRestart` becomes its projection. The config PUT's validation moves into one shared console function that both the JSON door and a new cookie-session form door call. The browser seals secrets with WebCrypto in an inline script (no plaintext reaches the console); the form round-trips staged changes in form fields, with no server-side draft.

**Tech Stack:** Go (net/http, html/template), WebCrypto in an inline script, node (with the existing skip-if-absent pattern) for the JS tests.

**Spec:** `docs/superpowers/specs/2026-11-08-console-secrets-design.md` (rev 3.1, approved 2026-11-08). Mockup: `docs/superpowers/specs/2026-11-08-console-secrets-mockup-v3.html` (copied in Task 0).

## Global Constraints

- The console never handles a secret's plaintext: no Go code in `internal/console` seals (`TestOnlySealKeyForBuildsSealers` must stay green unchanged), and no form field carrying secret plaintext is ever submitted (secret inputs are `disabled` in the HTML and enabled by the script).
- Save requests no restart: the form door makes no `TouchRestartGen` / restart-scope write.
- API wire changes are additive only; every existing `handleAPIConfigPut` / `AwaitingRestart` test passes unchanged (their expected strings are the parity guard).
- Security gate order on the form door: session, CSRF, membership (byte-identical 404), rate limit (`allowWrite(Principal{Kind: PrincipalUser, Address: addr}, now)`).
- Body cap on the form door: `configPutMaxBytes` (256 KiB) via `http.MaxBytesReader`.
- Copy: no em or en dashes in new person-facing strings, brand written `{console}`, all new page strings in one copy struct (Task 9 runs the Luna pass over it).
- UI from existing components (`docs/console-styleguide.md`); the mockup's one new style block moves into the console stylesheet and is documented in the styleguide (`TestConsoleStyleguideClassesExist` passes). Check at 390 px.
- Go: default GOCACHE, sandbox disabled for go commands, only touched packages with `-run` locally; never `git stash`; scratch in `$TMPDIR`.

## Review Focus

1. **A secret typed with JavaScript off, or before the script loaded.** Expect: the field is disabled and says why; the server, if it ever receives `kind=secret` with a plaintext value, refuses, does not echo it, and says the value crossed unsealed (Task 7 test `TestEnvFormRefusesSecretPlaintext`).
2. **Two people save the same bundle.** Expect: the second gets "someone else saved first", ordinary staged values kept, staged secrets dropped, nothing written (Task 8 `TestEnvSaveConflictKeepsOrdinaryDropsSecrets`).
3. **A bundle that did not exist when the page was shown, created by someone else before Save.** Expect: conflict, not an overwrite (Task 2 `TestApplyAtVersionAbsentThenCreated`).
4. **A sidecar on an old box (no `managed` field in its report).** Expect: "Restart it yourself" with the check-Running sentence, never "Updates itself" (Task 3 `TestClassifySidecarByMode`).
5. **Staging edits in a second environment while one has staged changes.** Expect: refused with "save or discard the changes in X first", staged state intact (Task 7 `TestEnvFormOneBundleAtATime`).

---

### Task 0: Copy the mockup into the specs dir

- [ ] Copy `$(cat ~/.cache/console-secrets-mockup/screen_dir)/settings-secrets-v3.html` to `docs/superpowers/specs/2026-11-08-console-secrets-mockup-v3.html`, commit with the plan (`plan: console secrets slice 2`).

### Task 1: Box reports say which hosts the rollout manager manages

Box-side, census scope (`internal/rollout`, `internal/status`). Takes effect only after a box release; the console treats an absent field as unknown, so a console-only release stays correct.

**Files:**
- Modify: `internal/status/snapshot.go` (HostRollout), `internal/rollout/status.go` (Manager.Status), `internal/console/remoteinstances.go` (hostReport, foldFleetReports)
- Test: `internal/rollout/status_test.go`, `internal/console/remoteinstances_test.go`

**Interfaces:**
- Produces: `status.HostRollout.Managed bool \`json:"managed,omitempty"\`` (set true only by `rollout.Manager.Status`, never by `failureHolds.report` or `rootUpdateSource`); console `hostReport.managed bool`, copied from the rollout entry in `foldFleetReports`.

- [ ] **Test** `TestStatusMarksManagedHosts` (rollout): a manager with one scheduled host (reuse the fixture around `host/rollout_test.go` ~925 or `rollout` package's own status tests) reports `Hosts[h].Managed == true`; `TestDeclinedReportNotManaged` (host package, `failureHolds.report`) asserts `Managed == false` for every entry.
- [ ] **Test** `TestFoldFleetReportsCarriesManaged` (console): a box with `Rollout.Hosts[h] = {Account, App, Managed: true}` yields `hostReport.managed`; an old-shape JSON without the key yields false.
- [ ] Implement; run `go test ./internal/rollout ./internal/host ./internal/console -run 'Managed|FoldFleet' -count=1`; commit `status: box reports mark hosts the rollout manager manages`.

### Task 2: CAS on the displayed bundle version

**Files:**
- Modify: `internal/appconfig/store.go` (applyAt gains an expectation), `internal/appconfig/generation.go` (exported wrapper beside `Apply`)
- Test: `internal/appconfig/store_test.go`

**Interfaces:**
- Produces:
  - `type BundleVersion struct { Found bool; ETag string }` and `func (v BundleVersion) String() string` / `ParseBundleVersion(s string) (BundleVersion, bool)`: wire form `"absent"` or `"e:" + etag`.
  - `func GetBundle(ctx, s release.Store, acct, app, envName string) (*Manifest, BundleVersion, error)`: envName "" = default bundle; absent reads as an empty manifest with `Found: false`. Validates acct/app/env name like `GetEnvironment`.
  - `func ApplyAtVersion(ctx, s release.Store, acct, app, envName string, want BundleVersion, sets map[string]Var, unsets []string) (int, error)`: wrapped in `release.WithAppMutation(..., "appconfig.ApplyAtVersion", ...)` exactly like `Apply`; reads for write, returns `release.ErrCASConflict` without writing when the current `(found, etag)` differs from `want`; otherwise the same merge, unset-only refusal, `putManifestAt` at the read etag, and `touchLogged` as `apply`/`applyEnvironment`. Unsetting an absent key is a no-op (removed count 0).

- [ ] **Tests:** `TestApplyAtVersionWritesAtDisplayedVersion` (default and named), `TestApplyAtVersionStaleETag` (bundle rewritten after GetBundle: ErrCASConflict, object bytes unchanged), `TestApplyAtVersionAbsentThenCreated` (want `{Found:false}`, someone creates it first: ErrCASConflict), `TestApplyAtVersionUnsetGoneIsNoop` (removed 0, no error when the bundle exists).
- [ ] Implement; `go test ./internal/appconfig -run 'ApplyAtVersion|GetBundle' -count=1`; commit `appconfig: write a bundle at the version the page showed`.

### Task 3: The shared delivery classifier (own Astra review)

**Files:**
- Create: `internal/appconfig/reach.go`, `internal/appconfig/reach_test.go`
- Modify: `internal/appconfig/syncexec.go` (`AwaitingRestart` becomes a projection)

**Interfaces:**
- Consumes: `unitDelivered`, `stampedForDelivery`, `execSyncable`, `execSidecarCandidate`, `execAddrCandidate`, `BlockedStamps`, `resolveExecDelivery`, `allShadowed`, `instanceOverlayLoader`, `getIfExists`, `getIfExistsAt`, `standaloneDefault` (all existing; restate none).
- Produces:

```go
type ReachShape string // closed: "unit", "stamped", "socket", "sidecar", "addr"
type ReachBucket int   // ReachSelf=1, ReachCarloku=2, ReachYours=3, ReachStarting=4, ReachUnseen=5
type ReachHow string   // for ReachYours: "addr" (restart it the way you started it), "sidecar" (check Running)
type ReachWhy string   // for ReachStarting: "asleep", "not-running"

type ReachHost struct {
	Host  string
	Unit  string    // carried for the AwaitingRestart projection
	Shape ReachShape
	How   ReachHow
	Why   ReachWhy
}

type ReachRecord struct{ Host, Environment string }
type HostFact struct{ Managed, Asleep bool } // only facts a qualifying box report established
type ReachFacts struct {
	Records         []ReachRecord     // every provision record of the app
	RecordsComplete bool              // false: listing failed or truncated
	Hosts           map[string]HostFact
}

type WriteReach struct {
	Self, Carloku, Yours, Starting []ReachHost // Carloku is always empty in this slice
	Unseen      []string
	Blocked     []BlockedHost
	Unresolved  []ReachHost // Shape kept so the projection can filter
	Undelivered []string
	RecordsComplete bool
}

func ClassifyWrite(ctx context.Context, s release.Store, routes []registry.Route, facts ReachFacts, acct, app, envName string, keys []string) WriteReach
func (w WriteReach) Pending() RestartPending // the AwaitingRestart projection
```

Rules (from spec "The classifier"; one bucket or exception per reached route):
- Candidate routes: `unitDelivered || execSyncable || execSidecarCandidate || execAddrCandidate`, of (acct, app) by `release.RouteAccount`. Reach narrowing, owned-environment standalone rule, bundle-unreadable and missing-bound-bundle → Unresolved, and the shadowing test: exactly as `AwaitingRestart` does today, applied to every shape.
- Shape order: `stampedForDelivery` → "stamped" (Blocked if `BlockedStamps` names it, else instance-overlay/default read checks as today, else Self); `Backing == BackingUnit` → "unit" (Self); `execSyncable` → "socket" (Self); `execSidecarCandidate` → "sidecar" (Self iff `facts.Hosts[h].Managed`, else Yours/How "sidecar"); `execAddrCandidate` → "addr" (not opted in or Unknown → Undelivered; opted in → Yours/How "addr").
- Starting overrides Self and Yours-sidecar only (never addr, never stamped): `facts.Hosts[h].Asleep` → Why "asleep"; else registry `Status` not "" and not "ready" → Why "not-running".
- Unseen: every `facts.Records` host that is not a host in `routes`, with the same environment narrowing and owned-environment rule (read through the same `loadEnv`), and the shadowing test against the env bundle and instance overlay; an unreadable layer puts it in Unseen anyway (unknown, never dropped). `RecordsComplete` copied from facts.
- `Pending()`: `Hosts` = Yours with Shape "addr" (Host, Unit); `Blocked` as is; `Unresolved` = hosts whose Shape is "addr" or "stamped"; `Undelivered` as is. Every list sorted. `AwaitingRestart(ctx, s, routes, acct, app, env, keys)` returns `ClassifyWrite(ctx, s, routes, ReachFacts{}, ...).Pending()`.
- Source comments beside the function: registry is this box only; records fleet-wide, no shape; box reports possibly incomplete or stale, incomplete means unknown.

- [ ] **Existing guard:** `go test ./internal/appconfig -run 'AwaitingRestart|BlockedStamps' -count=1` passes unchanged after the projection (run before and after).
- [ ] **Test** `TestClassifyWriteTable`: one row per shape (table in the spec) × env bound/unbound × owned env × shadowed × ready/not ready × asleep/awake/unreported × local/record-only, asserting bucket (and How/Why). Includes: unit route → Self; socket asleep → Starting/asleep; socket unreported → Self; addr opted in + asleep fact → Yours/addr (not Starting); stamped blocked → Blocked; addr not opted in → Undelivered; shadowed → absent from every list; record-only → Unseen.
- [ ] **Test** `TestClassifyWriteProperty`: generate random route sets (seeded `math/rand/v2`, 2000 cases, shapes and facts drawn from the table's axes); assert each reached host appears in exactly one of Self/Yours/Starting/Unseen/Blocked/Unresolved/Undelivered, `Carloku` is empty, and no host outside (acct, app) appears.
- [ ] **Test** `TestClassifySelfMatchesDelivery`: for every generated local route, `inSelfOrStarting == (unitDelivered(rt) && !blocked) || execSyncable(rt) || (execSidecarCandidate(rt) && managed)` and for the unit/socket shapes run the existing `Sync`/`SyncExec` fakes (see `sync_test.go`, `syncexec_test.go` fixtures) recording bounces: a route in Self is bounced or restarted by the fake pass, a route in Yours is not.
- [ ] **Test** `TestClassifySidecarByMode`: managed → Self; unmanaged fact, no fact, and `Hosts` nil → Yours/How "sidecar".
- [ ] **Test** `TestClassifyNoAbsenceClaims`: empty routes + two records → both Unseen; empty routes + no records → every list empty and `RecordsComplete` as given.
- [ ] Implement; run the above plus `go test ./internal/appconfig -count=1` once; commit `appconfig: one classifier for where a config write lands`.
- [ ] **Astra review** of this task (brief from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, focus: bucket 1 iff delivery restarts; projection identical; no absence claims). Round budget per AGENTS.md.

### Task 4: Shared config write validation (own Astra review)

**Files:**
- Create: `internal/console/configwrite.go`, `internal/console/configwrite_test.go`
- Modify: `internal/console/apiconfig.go` (`handleAPIConfigPut` calls the shared function)

**Interfaces:**
- Produces:

```go
type configVarIn struct{ Kind, Value, Envelope, SealedTo string } // the PUT's wire shape, door-neutral

type configRefusalCode string // closed: "env-name", "env-default", "var-name", "var-value",
// "env-envelope", "secret-envelope", "secret-plaintext", "var-kind", "keyless-fleet",
// "sealed-wrong-key", "sealed-unchecked", "sealed-old", "not-found", "conflict",
// "nothing-to-remove", "store", "seal-key"
type configRefusal struct {
	Code   configRefusalCode
	Status int    // the JSON door's status
	Msg    string // the JSON door's exact current text
	Var    string // the offending name, "" if none
}

func checkConfigEnvironment(name string) *configRefusal          // validAPIEnvironment's rules
func checkConfigSets(in map[string]configVarIn) ([]string, map[string]appconfig.Var, *configRefusal) // sorted keys, built vars
func (s *Server) writeConfig(ctx context.Context, acct *Account, app, envName string, want *appconfig.BundleVersion, keys []string, sets map[string]appconfig.Var, unset []string) (removed int, ref *configRefusal)
```

`writeConfig` owns: account lock when a secret is set (same lock order and `configPutBeforeApply` hook), `configCheckSealedTo` logic (returning refusals instead of writing responses), the store write (`Apply`/`ApplyEnvironment` when `want == nil`, `ApplyAtVersion` otherwise), `configStoreError`'s mapping (conflict / nothing-to-remove / store, with the log line), unlock after write. Team paths (`teamApplyEnvironment`, platform-managed keys) stay in `handleAPIConfigPut` and are not reachable from the form door. Audit and `bumpSerial` stay with each door (the door names `(cli)` vs `(console)`).

- [ ] **Existing guard:** `go test ./internal/console -run 'APIConfig|ConfigPut|SealedTo|FleetSecrets' -count=1` passes unchanged (run before and after).
- [ ] **Test** `TestCheckConfigSetsCodes`: one case per code reachable from `checkConfigSets` and `checkConfigEnvironment`, asserting `Code`, `Status`, and that `Msg` equals what the JSON door returns for the same input (call the door with httptest and compare bodies).
- [ ] **Test** `TestWriteConfigNeverEchoesContent`: values and envelopes never appear in `Msg` or in captured log output for every refusal.
- [ ] Implement; commit `console: one config write check for every door`.
- [ ] **Astra review** (focus: no rule dropped or reordered; lock order; refusals before the first store call).

### Task 5: Config door and CLI carry the buckets

**Files:**
- Modify: `internal/console/apiconfig.go` (`apiConfigRestart`, `configRestartNotice`, `restartWire`), `apimode.go` (CLI wire type ~3050), `appconfig_cli.go` (`printRestartNotice`, copy consts)
- Create: `internal/console/configreach.go` (facts builder)
- Test: `internal/console/apiconfigrestart_test.go`, `appconfig_cli_test.go` (root package)

**Interfaces:**
- Consumes: `ClassifyWrite`, `WriteReach`, `ReachFacts` (Task 3); `hostReport.managed` (Task 1).
- Produces:
  - `func (s *Server) reachFacts(ctx context.Context, acct, app string) appconfig.ReachFacts`: records via `s.listRecords(ctx, acct, app, instanceListMax)` (error or truncated → `RecordsComplete: false`); host facts via `s.remoteFacts(ctx, acct, app).host(rec)` for each record (the one accessor; `TestRemoteFactsOneAccessor` stays green): `Managed = rep.managed`, `Asleep = rep.managed && !rep.awake && !rep.transient && !rep.down`.
  - `func (s *Server) classifyConfigWrite(ctx, acct, app, envName string, keys []string) (appconfig.WriteReach, bool)`: false when there is no registry or it will not open/list (today's Known=false cases).
  - `apiConfigRestart` gains `Self, Yours, Starting []apiConfigReachHost` (`{host, how?, why?}`) and `Unseen []string`, all `omitempty`; existing fields from `WriteReach.Pending()` via `restartWire`.
  - CLI: when `yours` or `self` or `starting` or `unseen` is present, print the new lines (one per host, in that bucket order) and skip the legacy `hosts` lines (Hosts ⊆ Yours); otherwise today's output byte for byte.

- [ ] **Test** `TestConfigPutRestartBuckets`: a registry with one socket route, one opted-in addr route, one sidecar, plus a record-only host; PUT answers `self`, `yours` (addr, sidecar), `unseen`, and legacy `hosts` = the addr route only.
- [ ] **Test** `TestRestartNoticeOldConsoleUnchanged` (root package): an answer with only legacy fields prints exactly today's text.
- [ ] **Test** `TestRestartNoticeNewBuckets` (root package): each new bucket's host appears once, legacy hosts not printed twice.
- [ ] Implement; commit `config door: report where a write lands, bucket by bucket`.

### Task 6: Browser sealing and the plaintext predicate (own Astra review)

**Files:**
- Create: `internal/console/configseal.js` (embedded), `internal/console/configseal.go` (`//go:embed configseal.js` → `var configSealJS template.JS`), `internal/console/testdata/configvalue_cases.json`, `internal/console/testdata/configseal_vectors.json`, `internal/console/testdata/configseal_run.mjs`, `internal/console/configseal_test.go`

**Interfaces:**
- Produces, in `configseal.js` (plain script, no modules; attaches `globalThis.carlosConfigSeal = {validValue, seal, looksSecret}`; wires the DOM only when `document` exists):
  - `validValue(s: string, secret: bool) -> string|null`: the refusal text or null; refuses any of `\n`, `\x00`, `\\`, `'`, `"` (`appconfig.ValidVarValue`); empty refused only when `secret` (an empty ordinary setting is allowed, spec codex 8).
  - `async seal(pubB64, version: "1"|"2", account, app, plaintext) -> string`: raw P-256 import of the 65-byte key, ephemeral ECDH, shared = X (deriveBits 256), HKDF-SHA256 with empty salt and info `carlos-secrets-v1` (v1) or `carlos-secrets-v2` (v2), AES-256-GCM, 12-byte random nonce, 16-byte tag, AAD for v2 = for each of `["CSB2", account, app]` a 4-byte big-endian length then the bytes; output `base64(prefix ‖ ephPub65 ‖ nonce ‖ ciphertext‖tag)` with prefix `"CSB2"` for v2 and none for v1, standard padded base64. Plaintext encoded with `TextEncoder`.
  - `looksSecret(name, value) -> bool`: name (uppercased) contains KEY, TOKEN, SECRET, PASSWORD, PASS, PRIVATE or DSN; or value starts with `sk_`, `pk_live_`, `ghp_`, `github_pat_`, `xox`, `AKIA`, `-----BEGIN`, or matches `/^[A-Za-z0-9+\/=_-]{32,}$/`.
  - DOM wiring (Task 7 renders the attributes): enable every `[data-secret-input]` and `[data-secret-toggle]`; tick the add form's Secret box on input when `looksSecret`; on form submit, for each non-empty enabled secret input: run `validValue` (on failure: block submit, show the text in the field's `[data-seal-error]`), seal with the form's `data-seal-pub`, `data-seal-version`, `data-account`, `data-app`, write the envelope into the paired hidden `[data-envelope-for=<id>]`, then clear the plaintext input and remove its `name`; an empty secret blocks submit with the empty-value text. The page-level hidden `sealed_to` is rendered by the server.
- Case table rows: `{"name", "value", "secret": bool, "go": "ok"|"refuse", "js": "ok"|"refuse"|"skip"}` (empty appears twice: ordinary ok, secret refuse); covers empty, plain, space, `'`, `"`, `\`, `\n`, `\r`, NUL, tab, emoji, 64 KiB, 200 KiB, and a non-UTF-8 row with `"js": "skip"` (a browser cannot produce it).

- [ ] **Test** `TestConfigValueCasesGo` (always runs): `appconfig.ValidVarValue` plus the empty-secret rule agree with every row's `go`.
- [ ] **Test** `TestConfigValueCasesJS` (node, skip if absent, the `demo_claim_countdown_test.go` pattern): runs `configseal_run.mjs predicate` over the table; every non-skip row's `js` matches and equals `go`.
- [ ] **Test** `TestBrowserSealOpensWithGo` (node, skip if absent): a fresh test key; the script seals 6 plaintexts (v1 and v2) under node's WebCrypto; Go `appconfig.Open` returns the plaintext for the right binding; v2 fails for another account and for another app; `appconfig.CheckEnvelope` accepts each; `EnvelopeBound` is true for v2 only.
- [ ] **Test** `TestBrowserSealFixturesOpen` (always runs): `configseal_vectors.json` (a committed test-only private key and envelopes produced by the script; regenerate with `go test -run TestBrowserSealOpensWithGo -update-seal-vectors`) opens with Go `Open`, wrong binding fails.
- [ ] Implement; run with node present locally; commit `console: seal secrets in the browser with the app's key`.
- [ ] **Astra review** (focus: encoding byte for byte against `crypto.go`; no plaintext path to the server; predicate parity).

### Task 7: Editable Environments section and staging round trip

**Files:**
- Modify: `internal/console/appsettings.go` (`EnvCard`, `envCards`, view fields), `internal/console/templates/app_settings.html` (environments section), `internal/console/templates/console_chrome.html` (the mockup's style block, minus the duplicate `.envvar-value` rule), `docs/console-styleguide.md` (a "Variable rows and the save bar" section with an html snippet using `envvars`, `envvar`, `envvar-row`, `envvar-name`, `envvar-value`, `envvar-edit`, `envvar-panel`, `envhead`, `addvar`, `savebar`, `outcomes`), `internal/console/server.go` (route)
- Create: `internal/console/envform.go` (form parse, draft, ops), `internal/console/envcopy.go` (copy struct), `internal/console/envform_test.go`

**Interfaces:**
- Consumes: `GetBundle`, `BundleVersion` (Task 2); `checkConfigSets`, `checkConfigEnvironment` (Task 4); `configSealJS` (Task 6); `sealKeyFor`.
- Produces:
  - `EnvCard` gains `Bundle string` ("default" or the env name, the form prefix), `Title string` ("All environments" or the name), `Version string` (`BundleVersion.String()`), `Vars []EnvVarRow` (`Name`, `Secret`, `Value` for env only, `Staged` one of "", "new", "changed", "removed"), `UsedBy []string`. The default bundle's card is first, always present (empty when absent); its `UsedBy` is routes with no environment; a named card's is routes bound to it.
  - `SettingsView` gains `EnvSeal *envSealView` (`Pub`, `Version` "1"/"2", `Account`, `App`, `SealedTo`; nil with `EnvSealOff` reason "keyless" / "no-key" when `sealKeyFor` gives `errFleetNoSecretsKey` / `errNoDeploymentKey` / `errDeploymentKeyUnreadable`), `EnvCanEdit bool` (any account member; false keeps today's read-only text), `EnvDraft *envDraft`, `EnvCopy envPageCopy`, `ConfigSealJS template.JS`. Version decided as the GET door decides: v2 when `sealer.Bound()`.
  - Read budget: one extra `GetBundle` for the default bundle per Environments view; named bundles read through `GetBundle` instead of `LoadEnvironment` (same one read each, now with the version).
  - Form protocol, one form, `POST /a/{sqid}/apps/{app}/settings/environments` (`handleEnvForm`):
    - `csrf`; `bundle` (the one bundle with staged changes, "" when none); `ver.<bundle>` for every card; `sealed_to`.
    - Existing ordinary value: `val.<bundle>.<NAME>` (prefilled). Existing secret replacement: `<input type=password data-secret-input disabled>` with no name, hidden `env.<bundle>.<NAME>` envelope (`data-envelope-for`).
    - Staged carry-over: `new.<bundle>.<NAME>` (ordinary value), `newenv.<bundle>.<NAME>` (envelope), `rm.<bundle>` (repeated names).
    - Add row: `add.<bundle>.name`, `add.<bundle>.value` (secret value goes in a disabled `data-secret-input` plus hidden `addenv.<bundle>`), `add.<bundle>.secret` (checkbox, `data-secret-toggle disabled`).
    - Buttons: `op` = `add:<bundle>`, `remove:<bundle>.<NAME>`, `undo:<bundle>.<NAME>`, `discard`, `save`, `check` (Task 8).
  - `func parseEnvForm(r *http.Request, cards []*EnvCard) (*envDraft, *envFormRefusal)`: a draft is one bundle's staged sets (ordinary values that differ from the card's, new vars, envelopes) and unsets; staging into a second bundle while `bundle` names another with changes is refused (`OneBundle` copy naming the other card's Title). Any `kind=secret` plaintext (a non-empty `add.<b>.value` with `add.<b>.secret` ticked and no envelope, or any field the protocol doesn't name) is refused with the `Unsealed` copy and its value dropped, never echoed.
  - Every op except `save`/`check` re-renders the section (200) with the draft applied, the save bar shown iff the draft is non-empty, the bar's summary line from the draft; nothing is written.
- No-JS: the secret inputs and Secret box are disabled with `EnvCopy.NeedsScript` beside them; ordinary settings work. `EnvSeal == nil`: secret controls disabled with `KeylessFleet` / `NoKey` copy; ordinary settings work.
- `envPageCopy`: every string the section and Task 8 render (intro, card subtitle `Used by {hosts}`, nothing-uses-it line, add placeholders, Secret label, sealing note, NeedsScript, KeylessFleet, NoKey, Edit, Close, Remove, Undo, New secret, New, Changed, Removed, Save, Discard, summary forms, OneBundle, Unsealed, one line per `configRefusalCode` worded for a person, and Task 8's outcome strings). Draft from the mockup's text; `{console}` filled with the same reflect loop as `gettingStartedCopyFor` (extract it to `fillConsoleName(ptr any, name string)` and use it from both).

- [ ] **Tests** (`envform_test.go`, httptest against a real `Server` fixture as `appsettings_env_test.go` does): `TestEnvSectionDefaultFirst` (All environments card first, present when the bundle is absent), `TestEnvSectionReadOnlyForNoBucket` (today's text kept when `Releases == nil`), `TestEnvFormCSRF` (403, nothing parsed), `TestEnvFormNonMember404` (byte-identical to an unknown app), `TestEnvFormStageAddRemoveUndoDiscard` (each op's re-render, save bar only while staged, nothing written: store fake fails on Put), `TestEnvFormOneBundleAtATime`, `TestEnvFormRefusesSecretPlaintext`, `TestEnvSecretControlsDisabledWithoutScript` (rendered HTML: every `data-secret-input` and `data-secret-toggle` has `disabled`; no secret value attribute anywhere), `TestEnvSealAttributes` (v1 platform app: no `data-account`; v2 bound or fleet app: `data-account`/`data-app`; `sealed_to` = `KeyFingerprint` of the served key; keyless fleet: controls disabled with the KeylessFleet copy), `TestEnvCopyNoDashes` (no U+2014/U+2013 in `envPageCopy` fields).
- [ ] `go test ./internal/console -run 'EnvSection|EnvForm|EnvSeal|EnvSecret|EnvCopy|Styleguide|AppSettings' -count=1`.
- [ ] Check the page at 390 px and desktop in chromium (headless screenshot of a fixture page, scratch under `$TMPDIR`); the add form is one line on desktop, two at 390 px with the Secret box beside the value.
- [ ] Commit `console: edit an app's settings and secrets on the settings page`.

### Task 8: Save (own Astra review)

**Files:**
- Modify: `internal/console/envform.go` (`op=save`, `op=check`), `internal/console/templates/app_settings.html` (After you save block)
- Test: `internal/console/envsave_test.go`

**Interfaces:**
- Consumes: `writeConfig` (Task 4) with `want = &version` from `ver.<bundle>`; `classifyConfigWrite` and `writtenKeys` (Task 5); `envDraft` (Task 7).
- Produces: `SettingsView.EnvOutcome *envOutcome` (`Bundle Title`, `Count`, `Self, Yours, Starting []envOutcomeRow` with the How/Why sentence, `Unseen []string`, `Blocked`, `Undelivered`, `Unresolved`, `Unknown bool` for no registry, `CheckKeys` and `CheckBundle` for the Retry form).

Save, in order: the draft for `bundle` → `checkConfigEnvironment` → `checkConfigSets` (secrets as `configVarIn{Kind:"secret", Envelope, SealedTo: form sealed_to}`) → `writeConfig(..., want, ...)` → on success: audit `Activity{Action:"config", TargetType:"environment", Target: bundle, Detail: "config: N set, M unset (bundle) (console)"}` and `bumpSerial`, then `classifyConfigWrite` over `writtenKeys`, render the section freshly read (new versions, draft cleared) with the outcome. On `conflict`: nothing written, re-render from fresh bundles with the staged ordinary values re-applied, staged envelopes dropped, `Conflict` copy. Any other refusal: re-render with the draft kept and the code's person copy. `op=check` (Retry): re-run `classifyConfigWrite` for `CheckBundle`/`CheckKeys` from hidden fields, no write, render the outcome. The outcome always carries the other-boxes line and the Running page link; Yours rows carry their How sentence and never a restart control; empty outcome says the nothing-on-this-box line plus the other-boxes line, never "unused".

- [ ] **Tests:** `TestEnvSaveWritesOnceNoRestart` (store fake records Puts: exactly one manifest Put plus the generation touch; fails the test on any `restart-gen.json` or `restart-scope.json` write), `TestEnvSaveConflictKeepsOrdinaryDropsSecrets`, `TestEnvSaveRefusalsPersonCopy` (each `configRefusalCode` reachable from the form renders its copy, no value or envelope in the HTML), `TestEnvSaveSealedToChecked` (fleet app, wrong `sealed_to` → sealed-wrong-key copy, nothing written), `TestEnvSaveOutcomeBuckets` (registry with socket, addr opted in, sidecar unmanaged, record-only host: rows under Updates itself / Restart it yourself (two How sentences) / Can't see; no `<button` inside the Yours rows), `TestEnvSaveNoRegistryUnknown` (the couldn't-check line and Retry form), `TestEnvSaveCheckRerunsWithoutWrite`, `TestEnvOutcomeMatchesCLIWire` (one `WriteReach` value through `restartWire` and through the page's outcome builder: same hosts per bucket), `TestEnvSaveRateLimited`.
- [ ] `go test ./internal/console -run 'EnvSave|EnvOutcome' -count=1`; commit `console: save settings and say where they land`.
- [ ] **Astra review** (focus: gate order, CSRF, membership, CAS, nothing restarted, no plaintext path).

### Task 9: Luna copy pass

- [ ] Write `docs/superpowers/notes/console-secrets-copy-brief.md`: opens "You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server."; house rules (no em/en dashes, plain words, brand `{console}`, no left-border accents, error fragments and JSON left alone); every `envPageCopy` field and the new CLI notice consts with where each renders; answer as a key/new/why table plus flags into a scratch file.
- [ ] Run `codex exec -m gpt-5.6-luna ... < /dev/null`; apply the table verbatim; serve Paul only flagged rows (via the coordinator). Re-run `TestEnvCopyNoDashes` and the CLI notice tests; commit `copy: console secrets, Luna pass under Paul's delegation`.

## Finish (controller)

1. Census: `make census-card`; CLAIMS for the `internal/appconfig`, `internal/status`, `internal/rollout` units changed; `make census-propose NAME=design-console-secrets CLAIMS=...`; cross-family Astra verdict recorded on #280 with the tip.
2. Whole-branch Astra review (max three rounds, stopping rule 2 escalates to the coordinator).
3. Full gate once: `go build ./... && go vet ./... && make test` and the cross builds, then push; `amadan ci status carlos/platform -branch design-console-secrets` green.
4. Squash-merge, subject under 80 chars, with `-expect <tip>`; read main's CI.
5. Release through the agent manager (`paseo send 8a3d302a-eac7-407c-b61c-f5ccc66b5544`): console-only. Task 1's `managed` field needs a box release to take effect; until then sidecars report "Restart it yourself" and asleep comes only from registry status. Say so and let 8a3d302 schedule the box side.
6. Report to the coordinator (`paseo send 55f1f6a`) with rulings and their cost if wrong.

## Rulings made in this plan (for the report)

- One Save writes one bundle (spec: "one config write"); staging in a second environment is refused until the first is saved or discarded. Cost if wrong: a person editing two environments saves twice.
- "Asleep" needs the new `managed` box field (a declined box's entries also report not-awake); until the box release, only registry status gives "Not running". Cost: fewer Asleep rows, never a wrong one.
- Record-only hosts always land in Can't see (no shape known), after the same reach and shadowing tests.
- "Used by" for All environments lists unbound routes (as the mockup shows); the intro says named environments inherit from it.
- Platform-managed keys (store, mail) are editable by members as with the CLI's person path, for parity.
- Retry for "couldn't check" is `op=check`, a no-write re-classification.
