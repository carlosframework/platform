# Claim a demo by email Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a person keep an anonymous demo through email proof, receiving a permanent app with the same binary and SQLite data in an account they choose.

**Architecture:** The console owns a durable claim operation, separate from email proof and from the demo's existing expiry clock. An authenticated worker freezes the assigned demo, exports its local database, and sends it to the console; normal provisioning starts a fresh account app through a gated seed. A durable commit consumes the token, opens the destination, and drives Plan 1 retirement while an independent moved notice lasts until the original expiry.

**Tech Stack:** Go, console SQLite, existing email challenges and Keymail OAuth, Ed25519 work envelopes, the existing demo WebSocket, provider-neutral release stores, nested instances, SQLite seeds and the edge import gate.

**Spec:** `docs/superpowers/specs/2026-11-02-agent-start-demo-design.md`, especially §4.5 and §5; `docs/superpowers/specs/2026-10-21-console-email-signin-design.md`, including §15; `docs/superpowers/specs/2026-10-08-seeded-instances-design.md`. Read Plan 1 and `docs/superpowers/notes/agent-start-demo-1-rulings.md` as amended by the 2026-11-04 dev facts in the commissioning brief.

## Global Constraints

- “TTL: 24 hours, no extension without claiming.” Preserve the original `apps.expires_at`; proof, retries, copying and the moved page never extend it.
- “The claim token is single-use and dies with the claim.” A failed pre-commit claim leaves it usable until expiry; successful commitment destroys its hash.
- “The chosen account's plan limits apply, and the user must be allowed to create apps in it.” Reserve capacity before freezing the source; no plan upgrades, payment changes or extra free-account allowance.
- “Keymail addresses finish in the browser.” Use sign-in discovery and OAuth, including its public-lookup fallback behavior; do not email a code to an address discovered as Keymail.
- Provider-neutral core. Use `release.Store`, authenticated console HTTP and existing object layouts; no AWS SDK, presigned S3 upload or direct box administration in the claim flow.
- No new per-box polling. Extend the existing demo stream and shared change watch; idle claims cause zero additional object-store requests.
- Operator switch `CARLOS_DEMO_CLAIM=1`, unset by default. **Switch-on date: dev when this plan lands**, with capability checks and the acceptance witness complete. Console admission is configured in its drop-in. Production remains a separately scoped rollout.
- The binary receives `--socket` and `--db` flags. Demo boxes have 2 GB RAM; build test binaries elsewhere, never compile tests on them.
- The housekeeper issues certificates. Existing `*.trycarlos.com` covers all demo names; do not introduce `*.dev.trycarlos.com` or per-demo certificate issuance.
- R19b: demo hosts are never reused. Keep the permanent host tombstone even after the moved notice expires.
- Plan 1 SQLite is local-only on its assigned box. Never substitute an empty database, fetch a nonexistent replica, enable demo replication, or move the source to another box.
- No agent account/deploy credential is issued. The normal CLI login is the next workflow. Copy remains subject to the single table below; no em dashes or real tenant names in new examples.
- One implementation branch and one visible merge: successful email-to-permanent-app claim. All eight task commits land together; no separate scaffolding merge. This authoring session writes only this plan, with no commits, push, deployment, full suite or subagents.

## Review Focus

1. A code for another demo, another flow or an older email must grant nothing, including when two verifies race. Task 1: `TestDemoClaimProofBinding`.
2. Multiple memberships, a removed membership, and a concurrent ordinary create must not silently select an account or overbook its plan. Task 2: `TestDemoClaimAccountRace`.
3. A stopped process with committed data still in WAL, or an agent restart during export, must preserve the data and keep the source fenced. Task 3: `TestDemoClaimSnapshotWAL` and `TestDemoClaimFreezeRecovery`.
4. Console failure between opening the destination and retiring the source must never resume two independently writable apps. Task 5: `TestDemoClaimCommitRecovery`.
5. A cached old demo response, forged destination URL, or browser returning under a different Keymail identity must not disclose data or cause an unintended claim. Tasks 6 and 7: `TestDemoMovedPrecedesCache` and `TestDemoClaimBrowserIdentity`.

---

## Existing interfaces and boundaries

Refreshed against merged base `e129f535`, including Plan 2 (`f86e9792`) and the six Plan 1 follow-ups (`b40c2c1f`). These are current-tree anchors; interfaces introduced below remain proposals unless identified as merged. Plan 2 supplies the inert `demoMovedPage` hook; Task 6 still supplies authenticated notices and the route-independent entry needed after source purge. Read both `docs/superpowers/notes/agent-start-demo-1-rulings.md` and `docs/superpowers/notes/agent-start-demo-2-rulings.md` as settled dependencies.

| Existing mechanism | Evidence and consequence |
|---|---|
| Plan 1 extension points | `docs/superpowers/plans/2026-11-02-agent-start-demo-1-anonymous-apps.md:88`: token lookup, lifecycle lock, reserved fragment link and local-only SQLite. R13 and R19 replace the original plan's root-policy assumptions; R19b prohibits host reuse (`docs/superpowers/notes/agent-start-demo-1-rulings.md:37`, `:56`, `:27`). R15 (`:21`) permits a self-inflicted init-marker case; claim export never treats that marker as proof of a database. |
| Token and lifecycle | `internal/console/demo_store.go:311`, `:342`, `:386`: strict 32-byte token decode, constant-time comparison, live anonymous predicate and app mutex. `:63` has a SQL CHECK permitting only anonymous/retiring/retired. Keep those states; put transfer phases in a separate table. |
| Existing claim response | `internal/console/apidemo.go:260`, `:448`: `/demo/claim` is a 503 stub and create returns `claimAvailable:false`. Extend these without changing publish/status field names. |
| Email discovery | `internal/console/emailsignin.go:90`, `:104`, `:124`, `:132`; `internal/console/server.go:3792`, `:3857`: canonical address, public Keymail discovery, mail readiness, async send and flow serialization. Discovery is not a membership lookup. |
| Proof and limits | `internal/console/emailsignin_store.go:29`, `:101`, `:133`, `:156`, `:299`: purpose-bound challenges, held unsent challenge, destructive successful take, process-key code MAC. `internal/console/emailsignin_limits.go:18`, `:230`, `:313`: shared send/guess budgets. |
| Identity and browser login | `internal/console/emailsignin.go:258` resolves a sign-in method, opens a session and calls current-account landing; `internal/console/server.go:3090` uses MRU before minting. Agent proof must reuse identity resolution without calling this session/landing wrapper. Keymail OAuth starts at `internal/console/server.go:3892`; `safeNext` is `internal/console/emailsignin.go:240`. |
| Account authorization | `internal/console/store.go:1375` lists memberships. `internal/console/apicli.go:228`, `:381` admits a person through membership for ordinary create; ordinary members as well as owners can create. `internal/console/server.go:3148` mints an account; it does not itself enforce the free-account cap. |
| Plans and locks | `internal/console/plancaps.go:106`, `:171`, `:234`, `:281`, `:314`: running things count apps plus instance records, free-account check (including the merged `opsOwner` exemption), account/person locking. `internal/console/apicli.go:505` holds the account lock through count and create. A claim creates two counted things, not one. |
| Fresh permanent app | `internal/console/server.go:5420` `claimAppWith` refuses demo placement, adopts only when permitted, and uses zero expiry for permanent apps. Use `ownerClaim=false`. `internal/console/regionclaim.go:105` resolves normal region; `internal/console/apiinstances.go:1806` inherits it. `internal/console/apex.go:31` derives `<app>.<sqid>.<AppsDomain>`. |
| Artifact publication | `internal/console/demo_publish.go:38`, `:131`, `:140`: demo version, `release.ShipSpooled`, signed promotion. `:228` checks exact-host readiness. Copy and verify the selected artifact into the destination namespace; do not repoint the demo manifest or rebuild source. |
| Assigned source and transport | `internal/console/demo_publish.go:193` records FleetBox; `internal/console/apidemobox.go:97`, `:202` authenticate workers and replay work. `internal/demobuild/job.go:139`, `:162` define readiness and stream envelopes, now including `WorkerReady.ServingProbe`/`ServingAck` and `StreamMessage.Serving`. `internal/host/demo_jobs.go:344` reconnects; `internal/host/demo_serving.go:72` adds serving probes/acks to the existing heartbeat. Task 3 adds claim fields alongside these. |
| Local data and stop | `internal/activator/demo_durability.go:36`, `:110` retain the lease without replication and refuse lost established data. `internal/activator/maintenance.go:105` provides owner-bound `FenceAndStopAs`; `internal/activator/activator.go:6044` provides `Quiesced`; `internal/activator/maintenance.go:244` lifts only its own fence. In-memory fences alone do not survive restart. |
| Root start and retirement | `internal/instancectl/demo_policy.go:20` already refuses starts on held demo rows under `lockDemo`; `internal/instancectl/demo_cleanup.go:77` validates binding and proves stop before deletion. `internal/host/demo_cleanup.go:20` verifies a receipt and current object before acting. Reuse that trust split, not a new root reader of tenant SQLite. |
| Offline move does not fit | `internal/host/movesoffline.go:92`, `:387`, `:822` supply hold/fence precedents. `internal/host/movesoffline_seal.go:307` seals a replica-based move of the same instance. This claim changes account and host and has no replica; do not invoke the move state machine. |
| Seeds partly fit | `internal/console/apiinstanceseed.go:257` restores from a replica and `:563` refuses demo sources. `internal/provision/seedswap.go:74` requires an existing address route for import. Neither public door can perform this claim. Reuse snapshot keys (`internal/seeds/seeds.go:121`), bounded scratch (`internal/console/seedscratch.go:86`), create-only snapshot upload (`internal/console/apiinstanceimport.go:659`), first-wake restore (`internal/activator/seedplace.go:99`) and first replica confirmation (`:531`). |
| Seed restrictions and gate | `internal/console/seedfloor.go:35`, `internal/console/apiinstanceseed.go:114`, `internal/console/apiinstanceimport.go:131`: seed capability floor, normal hosted placement and data residency. `internal/edge/importgate.go:12`, `:34` gates before cache/wake and strips `Carlos-Import-Verify`. A fresh claim seed needs its own kind, not a fake legacy route or replica TXID. |
| Safe database primitives | `internal/instancefs/instancefs_linux.go:84`, `:138` open beneath a directory without following symlinks. `internal/lease/check.go:44`, `:202` integrity-check and checkpoint SQLite. Use these on a private copied DB/WAL, never run SQLite as root on source data. |
| Retirement already accepts operator takedown | `internal/console/demo_expiry.go:83` keeps the expiry-only wrapper; `:104` is `retireDemoLocked(..., reason string)` accepting `expired` and `operator`. `:167`, `:223`, `:290` fence jobs/token, trash, wait for cleanup acknowledgment, purge and preserve host tombstones. `internal/demobuild/retirement.go:13`, `:26` already sign/validate optional `Reason`; only `operator` currently permits early retirement. Task 5 adds committed-claim retirement to these existing functions without changing original expiry. |
| Box-local counters and serving | `internal/host/demo_traffic.go:25`, `:102`, `:207` provide `openDemoTraffic`, `Initialize` and `Purge`; counters are separate from app SQLite and survive updates/restarts. `internal/host/demo_serving.go:108` initializes only when `ServingDemo.Initialize` permits it, otherwise requires the existing assignment (`internal/demo/traffic.go:39`). `internal/host/demo_cleanup.go:68` already stops traffic, purges the app and counter, then acknowledges. Tasks 3/5 preserve totals through freeze/abort and reuse this retirement path; no counter transfer or reset. |
| Moved-page hook | `internal/edge/demo.go:207` defines inert `demoMovedPage`; `internal/edge/demo_traffic.go:142` calls it only for a resident route after serving permission, before later retirement/quota handling. `internal/edge/demo.go:104` currently refuses missing/expired routes before this hook can run. Task 6 must add signed notice storage/rendering and a route-independent lookup at the demo-domain entry. |
| Routing and cheap refresh | `internal/edge/demo.go:134`, `:143`, `:197` validate exact demo hosts independently of routes. `internal/edge/edge.go:1900` enters `handleDemoRequest` before ordinary routing; `internal/edge/demo_traffic.go:128` already bypasses shared cache, local-asset shortcuts and upgrades for live demo traffic. `internal/release/changeindex.go:50` enumerates indexed scopes; `internal/host/changeindex.go:55`, `:180` share a watch and distinguish control scopes. `internal/console/demo_jobs.go:376`, `:452` own recovery/backstop work. |
| Binary flags | `internal/activator/backend_exec.go:2530`, `:2733` pass `--socket` and `--db`. The merged starter at `internal/console/testdata/demo/main.go:16` now parses those flags; Task 8 reuses that contract. `internal/demobuild/testdata/starter/main.go:5` remains an empty validation fixture, not the runnable SQLite starter. |

## Decisions and protocol

Eight tasks, one branch. All additional choices in this section are **my call**.

### Authentication and account choice

`POST /api/demo/claims` accepts `{claimToken,email,flowToken?}`. It returns `202 {state:"email_required",flowToken,expiresAt}` for every valid email-bound send outcome, including throttled/unsent challenges. A Keymail discovery returns `200 {state:"browser_required",claimUrl}` with the original `/demo/claim#token` link, no flow credential or account list. No-mailer returns 503 before send-limit decisions. Invalid demo tokens use the existing uniform token refusal.

`POST /api/demo/claims/verify` accepts `{flowToken,code}`. `POST /api/demo/claims/select` accepts `{flowToken,accountId}`. A successful verify resolves the person through `ResolveSignIn(MethodEmail, provedAddress, now)` without issuing a console session or CLI token. Zero memberships: take the person lock, reread, check `checkNewFreeAccount`, and mint one personal account. One membership: choose it. Several: return `200 {state:"account_required",accounts:[{id,name,role}]}` and wait for an exact sqid. Never use MRU, silently filter to one permissible account, or accept an account name as identity. Recheck membership/role, account liveness and caps at reservation and commitment. Unknown/foreign account IDs have the same 404.

The response that creates a claim operation also includes `kept_url`, a one-time link to its browser progress and completion page; retries and status polls do not repeat it. Give this link to the person who kept the app.

`GET /api/demo/claims/status` uses `Authorization: Bearer <flowToken>`. After proof this capability authorizes only that demo's account selection, one claim attempt and its result. It grants no account enumeration beyond the verified person's membership choices, no deploy, no general API session and no database download. Return `202 {state:"claiming",phase,retryAfter:2}` while working and `200 {state:"claimed",accountId,app,url,next:"cli_login"}` only after public readiness and durable retirement initiation. All responses are `no-store`; secrets never enter URLs, logs or error payloads. This narrowly bounded continuation is not a post-claim account credential.

`flowToken` is 32 random bytes, base64url; only its SHA-256 is stored. Its proof/selection lifetime is `min(now+15 minutes, demo expiry)`, not extended on resend. Its post-reservation use is status-only; the result is readable until original demo expiry plus 24 hours, then erased. Losing it means repeat email proof while anonymous, or use normal account login after success. Starting a second email flow does not cancel an already reserved transfer. Code proof alone never freezes a demo with several memberships.

### Transfer and commit

Keep `demo_apps.state` unchanged. Add `demo_claim_flows` for proof binding and `demo_claim_ops` for durable work, with a unique active operation per demo. Operation IDs use `demobuild.NewJobID()` and its validation, independently of all bearer tokens. Bind every operation to demo ID, original lifetime/expiry, source generation, assigned box, selected binary digest/version, verified person, destination account/name/host/lifetime, seed ID, phase and deadline. Destination identity is immutable once reserved. Retain unfinished operations until resolved; prune terminal operation metadata seven days after source purge, with the flow capability erased on its shorter schedule.

| Phase | Durable effect and recovery rule |
|---|---|
| `reserved` | Fresh permanent app and reserved seed record count against normal caps. No public destination or source pause yet. Reject updates/new claims through a claim-operation guard shared with enqueue, publication and expiry. |
| `freezing` | Signed command requests a hold on the assigned source. A durable record hold plus local hold blocks every wake, adoption and generation restart; root proves all instance cgroups empty. |
| `copying` | Source remains held. Copy DB and WAL into private scratch, checkpoint that copy, integrity-check and stream one bounded snapshot to the console. No source file is altered or deleted. |
| `verifying` | The same artifact is shipped/promoted under the new app. A fresh `demo-claim` seed starts normally but its edge traffic gate admits only the console's verify GET. Wait for `placed` and the destination's own first replica. |
| `committed` | In one console transaction consume the demo token, record the irreversible decision and enqueue destination gate opening, moved publication and reasoned retirement. Never resume the source from this phase. Replay side effects on restart. |
| `done` | Destination gate is open, exact-host GET is 2xx with the pinned version, and Plan 1's retirement receipt is durable. Clear the destination's pending-operation marker so all normal account operations work. Source cleanup acknowledgment may still be pending. |
| `aborting` / `aborted` | Only before commitment. Close/abort destination seed, prove destination stopped and remove only operation-owned records/data; then release the source hold if unexpired and not independently retired. An ambiguous stop keeps the hold and reports recovery pending. |

Lock order: person lock for mint only; account locks in sorted sqid order; app locks in sorted `(sqid,app)` order; hostname locks last. Release locks during transfer/network waits. Reacquire and reread generation, life, membership, reservation and phase before each write. `withDemoLocked` remains the anonymous entry gate; recovery gets a separate operation-aware lock helper, since its existing live predicate is false after commit.

Normal destination name starts with `d.Name`, without `tmp-demo-`. If occupied, try `<d.Name>-<8 lowercase hex characters of SHA256(operationID || attempt)>`, attempts 1 through 16, checked by the normal fresh-name machinery. Never adopt an existing prefix, overwrite an app or accept a destination URL from the client. Use configured `AppsDomain` (`oncarlos.com` on the public deployment), normal region choice and normal size/egress/replication defaults; no Demo descriptor, fleet placement or source secrets are copied.

The initial implementation supports the existing seed-supported normal hosted placement: nested linux-arm64, claims mode off, non-HA, and the console's data region. Run normal placement first; an incompatible result is a clear refusal **before** source freeze, not a forced demo-fleet placement or an instruction to move data manually. The new fresh seed does not inherit legacy import's one-box restriction. Add a capability floor for its readers before emitting the new kind. Cross-region seed delivery and HA seed support remain outside this plan; do not silently change the account's normal placement to hide their absence.

Bound the operation to five minutes from reservation and no later than original demo expiry. Stop proof gets 30 seconds, snapshot/check/upload 120 seconds, destination readiness 60 seconds, all within that overall deadline. Source DB plus WAL and the final snapshot each cap at 268,435,456 bytes (256 MiB); reject oversized data with its reason. Reserve at most 768 MiB disk scratch per transfer and 256 MiB helper memory; one export per demo box, serialized with its build slot. No byte buffering proportional to the database. Small-app acceptance aims for under one minute; the five-minute bound is a failure bound, not a success claim.

Deadline expiry before commit initiates abort; source expiry still wins. Deadline expiry after commit never undoes ownership or resumes the source: finish opening/retiring through recovery. A disconnected worker cannot self-release a hold when its deadline passes. Transport retry never grants authority; the console's latest operation decision does.

## Task map

| Task | Responsibility | Main new files |
|---|---|---|
| 1 | Email proof and claim-only continuation | `internal/console/demo_claim_auth.go`, `demo_claim_store.go` |
| 2 | Account selection, caps and fresh destination reservation | `internal/console/demo_claim_target.go` |
| 3 | Signed work, durable freeze and local SQLite export | `internal/democlaim/work.go`, `internal/host/demo_claim.go`, `internal/instancectl/demo_claim.go`, `internal/democlaim/snapshot.go` |
| 4 | A gated fresh seed through normal provisioning | `internal/provision/demo_claim_seed.go` |
| 5 | Artifact copy, coordinator, commit, abort and retirement | `internal/console/demo_claim_transfer.go` |
| 6 | Moved notice independent of source app records | `internal/democlaim/moved.go`, `internal/host/demo_moved.go`, `internal/edge/demo_moved.go` |
| 7 | Browser fallback and Keymail return | `internal/console/demo_claim_page.go`, `internal/console/templates/demo_claim.html`, `internal/console/static/demo_claim.js` |
| 8 | Integration proof, copy and activation | `internal/console/demo_claim_e2e_test.go`, `internal/host/demo_claim_dev_linux_test.go` |

### Task 1: Bind email proof to one demo

**Risk/review:** security gate and storage. Independent task review required. Console-only files are outside root census scope.

**Files:**
- Create: `internal/console/demo_claim_auth.go`, `internal/console/demo_claim_store.go`.
- Modify: `internal/console/emailsignin_store.go:101`, `internal/console/emailsignin.go:317`, `internal/console/apidemo.go:260`, `internal/console/demo_store.go:51`, `internal/console/server.go:3857`.
- Test: `internal/console/demo_claim_auth_test.go`, `internal/console/demo_claim_store_test.go`.

**Interfaces:**
- Consumes: `LookupDemoToken`, `withDemoLocked`, `canonicalAddress`, `keymailAddress`, `mailReady`, `sendChallengeAsync`, `ResolveSignIn`, `LiveEmailChallenge`, `TakeEmailCode` and the shared `emailLimits` object.
- Produces: `const ChallengeDemoClaim = "demo-claim"`; bind this purpose by `flow_hash`, independently of signin/stepup.
- Produces: `claimFlow` with `Hash, DemoID, Lifetime, Address, Person, Method string; Generation int64; ExpiresAt time.Time`; `(*Store).demoClaimFlow(ctx context.Context, raw string, now time.Time) (claimFlow, error)`.
- Produces: `(*Server).handleDemoClaimStart`, `handleDemoClaimVerify`, `handleDemoClaimSelect`, `handleDemoClaimStatus`, each `(w http.ResponseWriter, r *http.Request)`; selection/reservation delegates to Task 2 and returns unavailable until wired.
- Produces: `(*Server).proveDemoClaim(ctx context.Context, flow claimFlow, method, address, ip string, now time.Time) (claimFlow, error)` for email and Task 7's authenticated browser path. It records only canonical resolved person/method, not a caller-supplied person ID.

- [ ] **Step 1: Write failing tests with these assertions.**

```text
TestDemoClaimProofBinding: otherDemo/otherFlow/signinCode/stepupCode/oldResend => noProof; concurrentVerify => oneProof; expiresAt <= min(start+15m,demoExpiry)
TestDemoClaimEmailPrivacy: sent/throttled/unknownEmail => sameStatusAndShape; noMailer => 503BeforeSendLimit; KeymailHost => zeroSMTP; publicLookupFailure => emailAsSignin
TestDemoClaimSharedLimits: submit=30/IP/hour; sends=5/address/hour,20/address/day,10/IP/hour,200/global/hour; gap=60s; badCodes=5/challenge,10/address/day,30/IP/hour
TestDemoClaimCodeRestart: oldCode => refused; freshResend => works; plaintextCode/token absentFromSQLAndLogs; noSessionOrCLICredentialIssued
```

- [ ] **Step 2: Run** `go test ./internal/console -run 'TestDemoClaim(Proof|Email|Shared|Code)' -count=1`; expect missing handlers or failed assertions.
- [ ] **Step 3: Implement the interfaces and protocol above.** Strict JSON, 4 KiB body, no duplicate/unknown fields, no cookies as authority on agent endpoints, same-origin rejection when browser headers are present, no permissive CORS. Additive migration only. Resend uses the supplied flow and cannot rebind it to another demo/email. Share send/guess limits with ordinary sign-in so changing doors buys no extra allowance. Preserve unsent-challenge behavior. Reuse the process-key MAC and atomic consume logic; a crash after consuming proof may require a new email, but cannot grant authority. Count new people through `PersonWouldBeNew` and `limits.newPerson`. Email link redemption gets a dedicated purpose dispatch: GET never spends; POST requires the existing nonce/origin protection and records claim proof without falling into `finishSignin`.
- [ ] **Step 4: Rerun Step 2**, plus `go test ./internal/console -run 'TestEmail' -count=1`; expect PASS and unchanged ordinary sign-in/step-up behavior.
- [ ] **Step 5: Commit** the task files with subject `feat: bind demo claims to email proof`.

### Task 2: Choose and reserve the permanent destination

**Risk/review:** security gate, billing and production storage. Independent task review required.

**Files:**
- Create: `internal/console/demo_claim_target.go`.
- Modify: `internal/console/demo_claim_store.go` (Task 1), `internal/console/store.go:1865`, `internal/console/plancaps.go:106`, `internal/console/server.go:5420`, `internal/console/apicli.go:228`, `internal/console/apiinstances.go:1806`.
- Test: `internal/console/demo_claim_target_test.go`, `internal/console/demo_claim_caps_test.go`.

**Interfaces:**
- Produces: `claimTarget` with `AccountID int64; Sqid, App, Host, Lifetime, Region, SeedID string`; `(*Server).chooseDemoClaimAccount(ctx context.Context, f claimFlow, selected string) (*Account, []Account, error)`.
- Produces: `(*Server).reserveDemoClaim(ctx context.Context, f claimFlow, acct *Account, rq regionReq) (claimOp, error)`; `claimOp` holds the durable fields in Transfer and commit, with `ID, FlowHash, DemoID, SourceLifetime, SourceBox, Person, Version, ArtifactSHA256, Phase string; Generation int64; Target claimTarget; Deadline time.Time`.
- Produces: `(*Server).demoClaimMutationRefusal(ctx context.Context, accountID int64, app string) *doorRefusal`; only the operation-owned internal context may mutate an unfinished destination. Reuse this check at person and service mutation gates, browser writes and internal lifecycle writers.

- [ ] **Step 1: Write failing tests.**

```text
TestDemoClaimAccounts: 0 => onePersonalAccount; 1 => thatAccount; 2 => listAndNoAppUntilExactChoice; MRU => ignored; owner/member => normalCreatePermission; foreign/deleted => identical404
TestDemoClaimAccountRace: memberRemovedAfterProof => refused; ordinaryCreateRacingClaim => totalWithinCap; duplicateClaimsSamePerson => oneNewPersonalAccount; sameDemoTwoPeople => oneReservation
TestDemoClaimReservation: appPlusInstance == 2RunningThings; cap/freeAccount/placementRefusal => sourceStillServingAndTokenUsable; takenName => freshSuffix; ownerAdoption == false
TestDemoClaimTargetIsolation: ordinaryShip/promote/delete/seed/run/serviceToken => cannotMutatePendingTarget; retryAfterPartialReservation => sameTargetAndNoDoubleCharge
```

- [ ] **Step 2: Run** `go test ./internal/console -run 'TestDemoClaim(Accounts|AccountRace|Reservation|TargetIsolation)' -count=1`; expect FAIL.
- [ ] **Step 3: Implement account choice and reservation.** Extract the normal fresh-create validation into callable helpers without weakening the ordinary doors. Check `checkRunningThings(ctx, acct, 2)` under the account lock. Record a reservation before external writes; count outstanding claim reservations in the same plan counting function used by normal creates, subtracting each app/instance only when its durable row/record is already counted. A partial failure retains its reservation until confirmed cleanup; do not decrement merely because a request failed. Use normal lifetime enrollment, apex protection, default pipeline and region selection. Persist a destination `demo_claim_op` marker in the same row insert, not afterward, and close every mutation door while pending. Require the new source/destination/edge capabilities before freezing. A refused plan or placement returns a safe reason and leaves the demo running.
- [ ] **Step 4: Rerun Step 2**, then targeted existing `TestPlan`/`TestAPICreateApp` tests in console; expect PASS with plans enabled and disabled.
- [ ] **Step 5: Commit** with subject `feat: reserve account capacity for demo claims`.

### Task 3: Freeze and export the assigned demo's local database

**Risk/review:** security gate, root, termination and storage. Independent task review and root census required.

**Files:**
- Create: `internal/democlaim/work.go`, `internal/democlaim/snapshot.go`, `internal/host/demo_claim.go`, `internal/instancectl/demo_claim.go`, `internal/host/units/carlos-demo-snapshot@.service`.
- Modify: `main.go:37` (private worker dispatch), `internal/host/bootstrap.go` (embedded unit installation), `internal/demobuild/job.go:139`, `:162`, `internal/console/apidemobox.go:202`, `internal/host/demo_jobs.go:344`, `internal/host/demo_serving.go:72`, `internal/host/agent.go:1010`, `internal/instancectl/demo_policy.go:20`, `internal/instancectl/server.go:474`, `internal/provision/provision.go:125`, `internal/provision/reconcile.go:118`.
- Test: `internal/democlaim/work_test.go`, `internal/democlaim/snapshot_test.go`, `internal/host/demo_claim_test.go`, `internal/instancectl/demo_claim_test.go`.

**Interfaces:**
- Produces: `democlaim.Work {ID string; Demo demo.Descriptor; Account, App, Fleet, Box string; Generation uint64; Action string; Deadline time.Time}`; Action is exactly `freeze`, `export` or `abort`. Sign/verify with Ed25519 and separator `carlos demo claim work v1\n`: `SignWork(priv ed25519.PrivateKey, w Work) ([]byte,error)` and `VerifyWork(pub ed25519.PublicKey, wire []byte, now time.Time) (Work,error)`. Freeze/export deadlines cannot exceed demo expiry; an abort gets a fresh 30-second delivery deadline even after expiry, but may never resume an expired demo.
- Produces: `(*demoWorker).claimDemo(ctx context.Context, wire []byte) error`; `(*instancectl.Client).FreezeDemo(ctx context.Context, d demo.Descriptor, operationID string) error` over `POST /demo-freeze` on the existing control socket.
- Produces: `democlaim.ExportSQLite(ctx context.Context, dbDir, dbBase, scratchDir string) (Snapshot,error)`; `Snapshot {Path, SHA256 string; Bytes int64}`. All paths are derived locally, never wire parameters; Path never leaves the box.
- Produces: `(*instancectl.Client).SnapshotDemo(ctx context.Context, d demo.Descriptor, operationID string, db io.Reader, dbBytes int64, wal io.Reader, walBytes int64) (io.ReadCloser,error)` on `POST /demo-snapshot`; fixed multipart fields carry bytes and lengths, never filenames. The response streams the checked snapshot. `democlaim.RunSnapshotWorker(ctx context.Context) error` handles private `__demo-snapshot` dispatch, like `__registry-child` at `main.go:37`, outside the public command switch.
- Adds optional `provision.Record.DemoClaim *democlaim.Hold`, with `ID string; Generation uint64`; this is a console-owned source hold, not ownership-transfer authority. Ordinary writers preserve it and cannot set or clear it. A hold carries no auto-resume time.
- Adds `StreamMessage.Claim []byte` and `WorkerReady.ClaimCapability string`, value `anonymous-demo-claim-v1`; old workers remain valid for builds but cannot receive claim work. Preserve the merged `StreamMessage.Serving`, `WorkerReady.ServingProbe`/`ServingAck`, and `ServingDemo.Initialize` fields. Extend `demoHeartbeat` and the `WorkerReady.Valid`/`EmptyBuild` handling without conflating claim capability with build readiness or serving acknowledgment.

- [ ] **Step 1: Write failing tests.**

```text
TestDemoClaimWorkBinding: wrongBox/fleet/lifetime/generation/signature/action => noEffect; replayCurrent => sameOperation; replayAborted => cannotFreezeAgain
TestDemoClaimSnapshotWAL: committedWALOnlyRow => inSnapshot; DBAndWALSourceHashes => unchanged; missingDBEvenWithPendingMarker/symlink/hardlink/nonregular/corrupt/over256MiB => refused; noEmptyFallback
TestDemoClaimFreezeRecovery: wake/update/adopt/generationStartDuringHold => refused; restartBeforeAck => heldAndStopReproved; otherHold => untouched; unprovenStop => zeroDataReads
TestDemoClaimExportBounded: oneExportPerBox; helperMemory<=256MiB; scratch<=768MiB; elapsed<=120s; credentialsAndSiblingData => inaccessible; cancel => noHelperOrScratch
```

- [ ] **Step 2: Run** `go test ./internal/democlaim ./internal/host ./internal/instancectl -run 'TestDemoClaim(Work|Snapshot|Freeze|Export)' -count=1`; expect FAIL.
- [ ] **Step 3: Implement the source protocol.** Verify signed work in the agent, then confirm its current operation through an authenticated console pickup before executing, so a signed stale abort/freeze cannot win after commit. Install the persistent source hold before fencing; restore holds before serving or reconciling on startup, including newly minted routes. Use `FenceAndStopAs` with owner `demo-claim/<operationID>` and matching generation; root's fixed freeze verb reuses the stop/cgroup proof from purge without deleting files. The freeze verb receives identity only; neither root door reads the source DB or accepts a path, argv or mount instruction. Root start gates must retain the hold for every covered binary generation. A false `Quiesced` or unknown cgroup state prevents export.

  The agent opens only the derived DB and optional WAL through no-follow descriptors after stop proof; reject multiple hardlinks and changing inode/size. Stream them into the fixed snapshot door. Root rechecks the exact held demo/operation, accepts only bounded bytes, and writes fixed names under root-created `/var/lib/carlos-demo-snapshots/<operationID>/`; it never opens an agent-supplied source path. SHM is transient and is recreated in this private scratch. The unit runs the shipped binary's private worker as a dynamic UID with only that scratch writable, no network/credentials/sibling data, `MemoryMax=268435456`, `MemorySwapMax=0`, `CPUQuota=50%`, `TasksMax=32`, `RuntimeMaxSec=120`, `TimeoutStopSec=5`, and `KillMode=control-group`. Reserve/enforce the 768 MiB disk budget before accepting input. The helper checkpoints the private copy with `lease.TruncateWAL`, runs `lease.CheckDBContext`, and hashes its completed DB. Serialize it with the builder slot; kill/reap before returning or cleaning scratch, including restart recovery. Upload its response by streaming to the console, never granting the demo box destination-account store permissions. An abort can lift only this operation's hold after the console proves destination rollback; retirement replaces the hold through the existing retirement path. Plan 2's `demoServingAllowed` already refuses held routes (`internal/host/demo_serving.go:221`). Preserve its shared dispatch/write gate and cancel active responses during freeze, retaining the box-local counters for abort/resume. `fenceDemoServing` (`:238`) and `demoTrafficStore.Fence` (`internal/host/demo_traffic.go:249`) permanently retire a lifetime, so they are not the reversible claim-freeze operation.
- [ ] **Step 4: Rerun Step 2**, plus existing demo durability/cleanup tests. Run the actual cgroup/no-follow witness only using prebuilt binaries in the explicitly approved dev scope; a skip is not proof.
- [ ] **Step 5: Commit** with subject `feat: freeze demo data for a bounded claim export`.

### Task 4: Start a fresh normal app from a gated claim seed

**Risk/review:** security gate, storage, root-linked provisioning and termination. Independent task review and census required.

**Files:**
- Create: `internal/provision/demo_claim_seed.go`.
- Modify: `internal/seeds/seeds.go:23`, `internal/seeds/row.go:11`, `internal/provision/seed.go:16`, `internal/provision/reconcile.go`, `internal/provision/forward.go`, `internal/activator/seedplace.go:84`, `:99`, `:531`, `internal/console/seedfinish.go:60`, `internal/console/seedsweep.go`, `internal/edge/importgate.go:34`, `internal/host/edgesfile.go`, `internal/status/snapshot.go` (capability publication).
- Test: `internal/provision/demo_claim_seed_test.go`, `internal/activator/demo_claim_seed_test.go`, `internal/edge/demo_claim_seed_test.go`, `internal/console/demo_claim_seed_test.go`.

**Interfaces:**
- Produces: `const seeds.KindDemoClaim = "demo-claim"`; optional `SeedSource.ClaimID string`. States: `reserving -> ready -> placed -> committed`; `aborted` allowed before committed. No `Replaces`, replica `From`, TXID or swap journal.
- Produces: `provision.SeedPublishDemoClaim(id, claimID, sha string, bytes int64, verifyHash string) func(*Record) error` and `provision.SeedCommitDemoClaim(id, claimID string) func(*Record) error`, both CAS transitions through `SetRecordSeed`.
- Consumes: existing seed snapshots, restore, leases, first replica confirmation, `ImportGate` and its verify header. New seed kind remains a permanent ordinary destination after commit.
- Produces: destination and ingress capability `demo-claim-seed-v1` through existing status/edges-file publication, checked alongside `seedRegionReady(ctx, region, false)`; include current and rollback binaries in activation readiness.

- [ ] **Step 1: Write failing tests.**

```text
TestDemoClaimFreshSeed: noExistingRoute => normalNestedInstance; demoDescriptor/fleet/replaces/fakeTXID => refused; concurrentWake => oneLease; missingSnapshot => neverEmpty
TestDemoClaimSeedGate: GETWithoutToken/POST/alias/pathRoute/run/schedule => blocked; verifyGET => snapshotThenApp; token => stripped; placedRequiresOwnReplica == true
TestDemoClaimSeedCommit: committed => ordinaryReplicationAndWake; oldReaders => admissionRefused; rollback/retry => deletesOnlyMatchingSeedAndLifetime; ordinaryReplicaAndImport => unchanged
```

- [ ] **Step 2: Run** `go test ./internal/provision ./internal/activator ./internal/edge ./internal/console -run 'TestDemoClaim(FreshSeed|SeedGate|SeedCommit)' -count=1`; expect FAIL.
- [ ] **Step 3: Implement the new kind as a fresh seed, not an import takeover.** Enumerate every parser/validator/serializer of `SeedSource` and `RowSeed`, including forwarding, run/schedule blockers, expiry, sweep, CLI rendering and fingerprints; update their closed switches and tests. Absent optional fields keep old wire bytes/fingerprints unchanged. Mint the route with its gate in the same registry transaction; no interval with an ungated empty destination. Use the replica seed's first-wake placement and lease path but require claim commitment before removing the gate. Aborting a fresh claim seed must fence/stop its destination, prove the cgroup empty, then remove only matching seed-marked data and the matching lifetime/record; no legacy row is restored. Retain the seed's own replica after commitment and delete the temporary snapshot through existing placement cleanup. The console alone keeps the verify token; derive it by HMAC-SHA256 of `carlos demo claim verify v1\n` plus operation ID under the configured console signing-key seed, and persist only the matching hash. A changed signing key before commit forces safe abort/reproof, never gate bypass. Preserve normal seeds' compatibility and all unsupported placement refusals; a claim kind must never enter legacy import swap/rollback code.
- [ ] **Step 4: Rerun Step 2** and targeted existing seed/import tests in those packages; expect PASS. Count unchanged watch ticks: zero new store calls.
- [ ] **Step 5: Commit** with subject `feat: seed claimed apps behind the existing traffic gate`.

### Task 5: Coordinate copy, permanent commit and source retirement

**Risk/review:** security gate, termination, billing and production storage. Independent task review; census for any root-linked changes.

**Files:**
- Create: `internal/console/demo_claim_transfer.go`.
- Modify: `internal/console/demo_claim_store.go`, `internal/console/demo_jobs.go:376`, `:452`, `internal/console/demo_expiry.go:104`, `internal/demobuild/retirement.go:26`, `internal/console/demo_publish.go:43`, `internal/console/demo_store.go:348`, `internal/console/apidemobox.go`, `cmd/console/main.go:710`.
- Test: `internal/console/demo_claim_transfer_test.go`, `internal/console/demo_claim_recovery_test.go`.

**Interfaces:**
- Produces: `(*Server).advanceDemoClaim(ctx context.Context, operationID string) error`, `(*Server).ReconcileDemoClaims(ctx context.Context, restart bool) error`, `(*Server).abortDemoClaim(ctx context.Context, operationID, reasonCode string) error`.
- Extends the merged `(*Server).retireDemoLocked(ctx context.Context, d DemoRow, now time.Time, reason string) error`; retain `expired` and `operator`, and add `claimed` only with the durable commit row. `expireDemoLocked` is already the expiry-checking wrapper. Extend the existing signed `demobuild.Retirement.Reason` validator for committed claims; retain omitted/`expired` wire compatibility and operator takedown. No new `demoRetireReason` type or second retirement implementation is needed.
- Produces: authenticated `POST /api/box/demo-claims/{operationID}/pickup`, `/snapshot`, `/ack`; use `demoBoxAuth` plus exact assigned box, claim phase, generation and lifetime. Snapshot metadata is digest and byte count; body is raw SQLite, not a path or archive. Duplicate identical snapshot is idempotent; changed bytes are refused.

- [ ] **Step 1: Write failing tests.**

```text
TestDemoClaimTransfer: frozenArtifactSHA == destinationArtifactSHA; destinationData == latestCommittedSourceData; destinationDemoFields == empty; permanentExpiry == 0; sourceNoReplicaReads == true
TestDemoClaimCommitRecovery: crashAtEverySQL/ObjectBoundary => oneDestination; beforeCommit => rollbackPossible; afterCommit => neverResumeSource; lostHTTPResponse => sameResultWithFlowToken
TestDemoClaimExpiryRace: beforeCommitAt24h => expiryWins; afterCommitAt24h => permanentSurvives; activeBuild/rollbackSettlement => refuseBeforeFreeze; oldResult => cannotPublish
TestDemoClaimRetirement: success => tokenHashNull,receiptDurable,sourceStopped; offlineCleanup => liveSlotHeld; originalExpiryUnchanged; permanentHostTombstone == retained
TestDemoClaimRequestCost: idle/repeatedStatus/unchangedTick => zeroAdditionalStoreRequests; snapshotPUTs == 1PerSuccessfulAttempt; sameWorkerReconnect => noDuplicateExport
```

- [ ] **Step 2: Run** `go test ./internal/console -run 'TestDemoClaim(Transfer|CommitRecovery|ExpiryRace|Retirement|RequestCost)' -count=1`; expect FAIL.
- [ ] **Step 3: Implement the phase table and bounded recovery.** Pin the last settled live generation and channel artifact under the source lock; refuse any queued/building/starting/settling update. Extend enqueue and every publication boundary with the operation guard, not just the HTTP handler. Copy the manifest with only account/app namespace changes and stream/hash-check the same linux-arm64 artifact through `ShipSpooled`; use normal default pipeline and signed promotion. Write the destination record before its seed object, upload create-only and compare matching duplicates after ambiguous writes. Reserve scratch before accepting bytes, check digest/size/integrity, then publish the seed and verify exact HTTPS host without following redirects. Require 2xx, the pinned `X-Carlos-Version`, and seed `placed` before commitment.

  Commitment rechecks identity, cap reservation, source hold acknowledgment, lifetime and deadline under the ordered locks. At this point use `checkRunningThings(ctx, acct, 0)` because the reservation already counts; do not count the app and instance twice. Atomically record the irreversible decision, clear the claim token hash, invalidate other flows and enqueue all completion work. Seed opening follows that decision. A durable outbox retries opening, moved publication and Plan 1 retirement; status stays `claiming` until these finish. Extend the existing job runner/startup/backstop to drain SQL work and react to stream acknowledgments; status reads SQL only. The source's original expiry remains intact; extend the merged `retireDemoLocked` and `Retirement.valid` to permit an early committed claim. Reuse the existing SQL serving-revision fence, signed receipt validation and `demoWorker.retireDemo` cleanup: stop traffic, stop-before-delete, purge local counters, acknowledge local purge, clear the data-initialization marker, acknowledge completion and release the ceiling. Preserve operator takedown and its retry behavior. Do not let the expiry loop purge an uncommitted source before aborting its destination; once expired, it can never be resumed.

  Before commitment, abort closes all destination traffic first, CASes only this seed to aborted, and waits for normal seed/instance cleanup proof before releasing source. Retain uncertain cleanup and report it through status; console unavailability is not permission for either box to reopen. After commitment, errors are recovery work, never rollback. Keep unfinished work running when admission is switched off.
- [ ] **Step 4: Rerun Step 2**, including existing demo publication/expiry/settlement regressions. Inject failures before and after every irreversible boundary; expect PASS without a second claim or data loss.
- [ ] **Step 5: Commit** with subject `feat: commit demo claims and retire their anonymous source`.

### Task 6: Serve the moved notice until the original expiry

**Risk/review:** security gate, redirect destination validation and cache. Independent task review and census required. The response is a page, not an HTTP redirect.

**Files:**
- Create: `internal/democlaim/moved.go`, `internal/console/demo_claim_moved.go`, `internal/host/demo_moved.go`, `internal/edge/demo_moved.go`.
- Modify: `internal/release/changeindex.go:50`, `internal/host/changeindex.go:180`, `internal/edge/demo.go:104`, `:207`, `internal/edge/demo_traffic.go:142`, `internal/edge/edge.go:1900`, `internal/registry/registry.go`.
- Test: `internal/democlaim/moved_test.go`, `internal/host/demo_moved_test.go`, `internal/edge/demo_moved_test.go`.

**Interfaces:**
- Produces: `democlaim.Moved {DemoID, Host, TargetHost string; ExpiresAt int64}` and `SignMoved(priv ed25519.PrivateKey, rows []Moved) ([]byte,error)`, `VerifyMoved(pub ed25519.PublicKey, wire []byte) ([]Moved,error)`; separator `carlos demo moved v1\n`.
- Produces: `(*Server).publishDemoMoved(ctx context.Context) error`, `(*Edge).serveDemoMoved(w http.ResponseWriter, r *http.Request, host string) bool`. The latter supplies the signed-notice lookup/rendering behind the already-merged `(*Edge).demoMovedPage(w http.ResponseWriter, r *http.Request, host string) bool`; replace its inert body rather than add a second lifecycle hook.
- Console publishes `control/demo-moved.json`, a complete signed snapshot capped at 1 MiB/10,000 entries, after a committed destination is open. SQL source is independent of `apps` and source purge. Registry stores the verified snapshot separately from live routes; Edge revalidates signed bytes on load.

- [ ] **Step 1: Write failing tests.**

```text
TestDemoMovedPrecedesCache: oldCached200/noLiveRoute/pendingRoute => movedPage; targetOnlyServerDerived; escapedLink; noToken/noCookie/noAppHTML/noWake; POST => noForward
TestDemoMovedExpiry: now<originalExpiry => page; now>=originalExpiry => noMovedLink; sourcePurged => stillPageUntilExpiry; hostNeverReused
TestDemoMovedDelivery: changedScope => oneSnapshotRead; unchangedTicks => zeroReads; invalidSignature => noNewMapping; restart => verifiedPersistedMapping; ordinaryHost => baseline
```

- [ ] **Step 2: Run** `go test ./internal/democlaim ./internal/host ./internal/edge -run 'TestDemoMoved' -count=1`; expect FAIL.
- [ ] **Step 3: Complete the merged Plan 2 hook and notice delivery.** Register one control scope on the existing watch. Load at startup and on its changed generation in the existing pass, not in a new ticker; require the shared watch for activation. Preserve a verified mapping across refresh failure only until its signed expiry. Extend the existing demo stream with the same signed snapshot if a serving demo-fleet edge needs it; it never polls the bucket. Require exact one-label demo hosts and derive TargetHost from the committed target account/app, under configured AppsDomain, with no scheme/path/port supplied by users. Reject overflow before claim commitment by reserving notice capacity. Keep notices monotonic for a never-reused host.

  Plan 2 already calls `demoMovedPage` from `serveDemoTraffic` after live-route and serving checks. That call cannot cover a purged source or a held route. Add the signed notice check to `handleDemoRequest` at the demo-domain entry before live-route lookup/refusal, cache, caps, upgrade or activation, and serve a small escaped HTML page for GET and headers-only HEAD; other methods receive 410 and no forwarding. Use 200 for the page, `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff`, and restrictive CSP with no scripts/forms/external resources. Link to `https://` plus TargetHost only; no automatic redirect, cookie or claim link. Use the existing `demoMovedPage` hook for this check and retain Plan 2's ordinary demo handling when it returns false. The moved notice must not depend on the retired source's serving-control membership or local counter row. Purging the source must never delete this independent notice or the permanent name tombstone.
- [ ] **Step 4: Rerun Step 2**, plus existing `TestDemo` edge tests and change-index request-count tests; expect PASS.
- [ ] **Step 5: Commit** with subject `feat: show moved notices for claimed demo hosts`.

### Task 7: Complete the browser fallback and Keymail path

**Risk/review:** security gate and redirect. Independent task review required.

**Files:**
- Create: `internal/console/demo_claim_page.go`, `internal/console/templates/demo_claim.html`, `internal/console/static/demo_claim.js`.
- Modify: `internal/console/apidemo.go:272`, `internal/console/emailsignin.go:258`, `internal/console/server.go:3892`, Task 1 purpose-link dispatch and flow storage.
- Test: `internal/console/demo_claim_page_test.go`, `internal/console/demo_claim_browser_test.go`.

**Interfaces:**
- Produces: `(*Server).handleDemoClaimPage(w http.ResponseWriter,r *http.Request)` and `handleDemoClaimBrowserProof` with the same signature; `POST /demo/claim/intent`, `/demo/claim/prove`, `/demo/claim/select` are same-origin CSRF-protected browser doors over Tasks 1/2.
- Produces: HttpOnly, Secure, SameSite=Lax `carlos_demo_claim_flow` cookie, path `/demo/claim`, maximum 15 minutes. Store its hash and purpose, never the raw demo token. Browser GET renders only; explicit POST is required to claim.
- Consumes: normal `/auth/continue`, Keymail state/PKCE and `next=/demo/claim`; browser proof calls `proveDemoClaim` with the authenticated session identity, never the address originally typed into discovery.

- [ ] **Step 1: Write failing tests.**

```text
TestDemoClaimFragment: token => POSTBodyOnly; historyFragmentCleared; logs/referrer/analytics/query => noToken; scannerGET => noProofOrClaim
TestDemoClaimBrowserIdentity: KeymailActualIdentity != typed => actualIdentityShownAndExplicitConfirmation; noSession => signin; multipleAccounts => mandatoryPicker; staleSession => freshAuthLast
TestDemoClaimBrowserCSRF: wrongOrigin/missingNonce/crossFlow => refused; membershipFailure => 404BeforeFreshAuth; externalNext => dropped; emailedLinkGET => noConsumption
TestDemoClaimBrowserRecovery: returnFromOAuth => sameIntent; pageReload => status; expiredIntent => normalRefusal; committedTokenReuse => cannotClaimAgain
```

- [ ] **Step 2: Run** `go test ./internal/console -run 'TestDemoClaim(Fragment|Browser)' -count=1`; expect FAIL.
- [ ] **Step 3: Implement the page and browser adapters.** First script copies the fragment to memory, clears it with `history.replaceState`, and exchanges it for the claim-only cookie via same-origin POST. No analytics, third-party assets or localStorage on this page. Use the email/code UI over the same proof mechanism; the claim email link can finish in another browser through the existing nonce-confirmed purpose handler. Keymail uses ordinary sign-in and returns to the intent. Do not auto-claim merely because OAuth finished or a session already exists: show the actual person, target account where unique, and require confirmation. For several accounts, selection is that confirmation.

  Avoid MRU landing side effects for this specific return: extract identity/session completion from account landing, leaving ordinary sign-in unchanged. Claim-side zero-account mint must pass Task 2's cap/person lock, including a new Keymail user. Apply browser session, CSRF and membership gates before `requireFreshAuth` where fresh proof is required; Keymail never downgrades to email step-up. Agent JSON endpoints issue no browser session and browser cookies cannot authorize them. List completed account/app/URL and the normal CLI next step; no deploy credential.
- [ ] **Step 4: Rerun Step 2** and sign-in callback/step-up regression tests; expect PASS. Verify browser fragment removal and keyboard operation using a local mock, bound to loopback.
- [ ] **Step 5: Commit** with subject `feat: finish demo claims in the console browser`.

### Task 8: Prove the complete claim and activate dev

**Risk/review:** whole-branch review covers test/doc wiring. Any new security/root/storage behavior found necessary belongs back in its owning task's review budget.

**Files:**
- Create: `internal/console/demo_claim_e2e_test.go`, `internal/host/demo_claim_dev_linux_test.go`.
- Modify: `internal/demo/config.go:22`, `cmd/console/main.go:478`, `internal/console/apidemo.go:448`, `README.md` anonymous-demo operator section; Task 7 page copy and claim API documentation alongside that section.
- Generate during implementation: `internal/provision/testdata/plan14-root-reads-agent-start-demo-3.tsv`, census chain entry and `docs/superpowers/notes/census-proposal-agent-start-demo-3.md` with proposal tooling and independent dispositions.

**Interfaces:**
- Produces: `demo.Config.ClaimEnabled bool`, parsed from `CARLOS_DEMO_CLAIM`, unset or `1` only; `(*Server).demoClaimReady(ctx context.Context) error`, cached for 45 seconds like existing admission checks with an independent 10-second context.
- Claim availability requires mail/Keymail path readiness, worker export capability, ordinary arm64 seed placement, seed floor, serving-edge moved/gate capability, policy writer and change delivery. `claimAvailable` reflects that readiness, not just the setting.
- Switching off prevents new proof/selection/reservation. It leaves status, committed-work recovery, abort, retirement and moved notices operational. Register their routes independently of create admission so a console restart with admission off cannot strand claims.

- [ ] **Step 1: Write failing end-to-end tests.**

```text
TestDemoClaimEmailToPermanent: sourceStartedWithSocketAndDBFlags; writeSQLiteThenUpdateThenClaim => exactLatestDataAndArtifact; newAccountOrSelectedExisting; targetOutsideDemoFleet; claimTokenDead; ordinaryCLIWorkflowPossible
TestDemoClaimFailureKeepsDemo: cap/wrongCode/unsupportedPlacement/copyFailure => noPermanentServingApp; demoStillWorksAfterConfirmedAbort; noTTLReset
TestDemoClaimDevAcceptance: actualWALDataCopied; sourceFrozenDuringCopy; destinationGatedUntilCommit; originalHostMovedThenExpires; rootPurgeAck; smallAppClaimElapsed<1m
TestDemoClaimOffCompatibility: switchUnset => noNewBehaviorOrStorePolls; switchedOffMidClaim => recoveryCompletes; ordinaryEmail/seed/import/apps => baseline
```

- [ ] **Step 2: Run** `go test ./internal/console ./internal/host -run 'TestDemoClaim(EmailToPermanent|FailureKeepsDemo|DevAcceptance|OffCompatibility)' -count=1`; demonstrate the integration witness fails with the coordinator disconnected. A gated dev skip is outstanding evidence.
- [ ] **Step 3: Finish activation wiring and approved copy.** Run the copy review table through the repository's copy workflow before putting strings in product files. Reuse the merged `--socket`/`--db` SQLite starter at `internal/console/testdata/demo/main.go:15` for the claim integration witness. Update operator/API documentation and `claimAvailable`; no CLI verb is added. Build test binaries on the workstation and exercise the real dev boxes through APIs with those binaries. Use the existing demo wildcard and housekeeper certificate path, console drop-in and normal destination placement. Record account selection, plan refusal, WAL contents, artifact digest, destination first replica, old URL notice, expiry and interrupted-copy recovery. Dev switches on when the implementation lands; provisioning/DNS/IAM changes, if discovered necessary, need a concrete scoped approval before execution. This plan does not grant it.
- [ ] **Step 4: Run the final implementation gate once.** Targeted tests first, then repository-required `go build ./...`, `go vet ./...`, `go test ./... -count=1`, whole-tree gofmt check and prescribed cross-build/CI gate. Use the default Go cache; no compilation on demo boxes. Run `make census-card`, write unit claims, then `make census-propose NAME=agent-start-demo-3 CLAIMS=<claims-file>`; independently review every unit/envelope against amadan main and record verdict on #280. Whole-branch review follows the budget below. These commands belong to the future implementation session; none is required for authoring this document.
- [ ] **Step 5: Commit** with subject `test: prove email claims preserve demo apps and data`. Describe, push and squash-land the implementation branch through amadan after tip CI is green; inspect main CI afterward. Stop at this one visible merge.

## Copy review required

This is a string inventory, not approved wording. All new human-facing strings belong here, including dynamic error templates and operator messages. Existing email sign-in text remains unchanged unless explicitly listed. No product copy is written in this document-only session.

| Copy ID / surface | Meaning to draft and review before implementation |
|---|---|
| CLAIM-EMAIL | Email label, placeholder, submit/resend controls, code entry and confirmation controls, help and accessible labels. |
| CLAIM-MAIL | Claim-specific email subject/body, code, expiry, demo identification, safe browser link and unsolicited-message explanation. No account authority or misleading ordinary-signin claim. |
| CLAIM-KEYMAIL | Browser-required response and link explanation; authenticated identity confirmation when the actual Keymail person differs from the typed address. |
| CLAIM-PROOF | Malformed email, invalid/expired/replaced code or flow, wrong nonce/origin, resend and mailbox-unavailable messages; preserve non-enumeration. |
| CLAIM-ACCOUNT | Account picker title, account/role labels, confirmation, new personal account explanation and inaccessible-account response. |
| CLAIM-CAP | App plus instance cap, free-account cap, create-rate limit and other normal plan refusals; demo continues to its original expiry. Review adapted existing cap text if it contains an em dash. |
| CLAIM-BUSY | Existing build/settlement/claim, source briefly paused, copy/verification progress, retry timing and recovery pending. |
| CLAIM-DATA | Assigned box unavailable, missing/corrupt SQLite, WAL failure, 256 MiB limit, scratch exhaustion, timeout and safe abort; no false recovery promise. |
| CLAIM-PLACEMENT | No eligible ordinary arm64 destination, unsupported region/HA/fleet, missing seed floor/capability and unavailable policy writer. |
| CLAIM-RESULT | Success, permanent URL, account/app identity, original host expiry, no account credential issued and normal CLI login/deploy next step. |
| CLAIM-MOVED | Page title/body/link and accessibility text, HEAD behavior and non-GET refusal. No automatic forwarding, claim token or app-supplied markup. |
| CLAIM-RETIRED | Invalid/spent token, expired demo, interrupted operation after expiry and unavailable status; no account detail before proof. |
| CLAIM-OPERATOR | Switch/readiness, pending cleanup, failure reason codes rendered for operators, audit messages, activation/rollback and API documentation. |
| DEMO-DATA amendment | Existing absolute “cannot be copied” refusal must distinguish unsupported generic move/import from this verified claim transfer, without promising a demo backup. |

## Review budget and self-review

Independent plan review rounds in this authoring session: **0**. No agents were spawned. Plan 1's controller rulings and review history remain settled dependencies; this is a new Plan 3 change, not a reopening of Plan 1. Use `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md` for implementation briefs, carrying the round history and each finding's invariant. Tasks 1 through 7 require independent review for their marked risks; Task 8 receives the whole-branch review. For a Codex author, use Opus or Fable for other-family census and authority review.

Stop at the first round with no P1. Apply that round's P2 fixes without a new general review, retaining census and checks of newly changed security/root/termination/production-storage behavior. Record P3s as follow-ups. Maximum three rounds; a fourth needs Paul's decision. Two consecutive rounds in one fault family trigger the stop-and-choose rule. Plan 2 is now a merged dependency at `f86e9792`; do not reopen its settled review or rulings. The implementation session owns this one plan and ends at its merge; carry the three-day/three-compaction and 24-hour reporting limits from AGENTS.md.

Self-review: design §4.5 maps to Tasks 1/7 (email and Keymail), 2 (account choice/authorization/caps), 3/4/5 (same artifact and quiesced local SQLite into a normal permanent app), 5 (single-use token and retirement), 6 (moved page), and 8 (visible dev activation). The no-credential decision avoids granting an agent service roles, account scope or credential recovery; Task 1's continuation dies as a mutation capability when the one operation is reserved. The five Review Focus cases have named owning tests. Shared operation/flow/seed identities and signatures match across tasks. No production function bodies or full test suite were run or written during planning. The supported-placement boundary is explicit: ordinary placement is checked first, existing seed restrictions are retained, and an unsupported result refuses before stopping the demo.

## Open questions

None for Paul. Builder choices above are marked “my call”; copy approval and any scoped infrastructure rollout approval are execution gates, not unresolved product decisions.

## Refresh against merged Plan 2 (2026-11-05)

- The baseline and review note said Plan 2 had not landed at `2914921c`. Base `e129f535` includes `f86e9792` and `b40c2c1f`, with the hook at `internal/edge/demo.go:207`; the plan now names those merged dependencies and both rulings files.
- The console table and Modify lists used old anchors. Current anchors are `internal/console/demo_store.go:311`, `:342`, `:348`, `:386` (formerly 292, 323, 329, 364), `internal/console/apidemo.go:260`, `:272`, `:448` (259, 269, 439), and `internal/console/demo_jobs.go:376`, `:452` (371, 447). The plan now uses those locations and points directly to the state CHECK at `internal/console/demo_store.go:63` instead of the table start at 58.
- The identity/account references used pre-merge line numbers. Current anchors are `internal/console/server.go:3090`, `:3148`, `:3792`, `:3857`, `:3892`, `:5420` (formerly 3087, 3145, 3789, 3854, 3889, 5417), and `internal/console/plancaps.go:171`, `:234`, `:281`, `:314` (167, 230, 277, 310). The table and affected Modify lists now point there; unchanged anchors were checked and retained.
- The transport/routing references used old anchors. Current anchors are `internal/console/apidemobox.go:97`, `:202` (formerly 93, 191), `internal/demobuild/job.go:162` (160), `internal/host/demo_jobs.go:344` (335), `internal/host/agent.go:1010` (988), `internal/edge/demo.go:134`, `:143`, `:197` (18, 27, 81), and `internal/edge/edge.go:1900` (1890). The plan now uses these locations and pins private dispatch to `main.go:37` instead of the blank line at 20 or command extraction at 36.
- Task 6 said it would supply a hook for a future Plan 2. `demoMovedPage` already exists at `internal/edge/demo.go:207`, called from `internal/edge/demo_traffic.go:142` after live-route/serving checks; `serveDemoTraffic` at `:128` already bypasses ordinary caches and shortcuts. Task 6 now completes that hook with signed notices and adds the route-independent check at `internal/edge/demo.go:104` needed after source purge, preserving the planned page protocol.
- Task 5 proposed extracting time-only retirement into a new typed-reason function. `internal/console/demo_expiry.go:83` already wraps `retireDemoLocked` at `:104`, accepting `expired`/`operator`; `internal/demobuild/retirement.go:13`, `:26` already carry and validate signed reasons. Task 5 now extends those functions for committed `claimed` retirement while retaining operator and legacy expiry behavior. Retirement anchors now use `internal/console/demo_expiry.go:167`, `:223`, `:290` instead of 125, 174, 241.
- The plan described source freeze and purge without Plan 2's local counters. `internal/host/demo_traffic.go:102`, `:207` initialize/purge them; `internal/host/demo_serving.go:108` applies `ServingDemo.Initialize`, and `internal/host/demo_cleanup.go:68` already stops traffic, purges counters and acknowledges. Tasks 3/5 now preserve counters through freeze/abort and reuse cleanup. Task 3 distinguishes reversible holds from the permanent fences at `internal/host/demo_serving.go:238` and `internal/host/demo_traffic.go:249`.
- Task 3 proposed claim fields against the older stream. `internal/demobuild/job.go:139`, `:162` now contain serving probes/acks and control messages, with `EmptyBuild` at `:183`; `internal/host/demo_serving.go:72` builds the heartbeat. Task 3 now adds claim fields alongside these, preserving serving initialization/acknowledgment and build-readiness behavior, and names the heartbeat file in its Modify list.
- The binary-flags row relied on commissioning facts overriding older fixtures. The merged SQLite starter parses `--socket`/`--db` at `internal/console/testdata/demo/main.go:16`, matching unchanged launcher arguments at `internal/activator/backend_exec.go:2530`, `:2733`. The row and Task 8 now name that reusable fixture and distinguish the empty validation fixture at `internal/demobuild/testdata/starter/main.go:5`.
- The plan named the normal free-account check without its newly merged exemption. `internal/console/plancaps.go:171` now exempts `opsOwner`; the existing-interface table records that behavior while Task 2 continues to use the normal helper without adding a claim-specific allowance.
