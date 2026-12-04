# Interactive passkey gate implementation plan (#1678 part 1)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every `carlos console` / `carlos run -it` session on an app with interactive sessions on needs a per-session passkey approval by default, with owner opt-out (itself passkey-approved), optional second-owner approval, a per-app session limit, and a full audit trail.

**Architecture:** Console-only and CLI-only; no box change. Step-up attempts move server-side (shared path). Two new console DB tables hold the per-app policy and the approvals; the WebSocket door waits on an approval before the existing admission; a new approve page completes approvals through a bound step-up attempt.

**Tech Stack:** Go, SQLite (console store), `golang.org/x/net/websocket`, html/template, Keymail step-up (OAuth + PKCE, `prompt=login`).

**Spec:** `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md` (rev 5; section numbers below are the spec's).

## Global Constraints

- Default with no policy row: passkey approval **on**, owner approval off, no app limit (spec §6.1).
- Approval TTL 10 minutes; step-up attempt TTL `stepUpFlowTTL` (10 minutes); limit range 5 min to 6 h in whole minutes; pending cap 1 per requester per instance, 3 per requester in all, 1 live settings approval per app (§6.2, §6.3, §7.2).
- Wait read deadline `interactive.KeepaliveLost` (45 s), refreshed on every frame, to the end of the session (§7.2 step 6).
- No app limit means the splice limit stays exactly `interactive.MaxDuration + time.Minute` (§7.6).
- Service credentials stay refused: the routes keep `Allow: svcrole.Set{}` (G8).
- Console security gate order: session → CSRF → owner/membership (byte-identical 404) → step-up LAST (AGENTS.md).
- Errors compared with `errors.Is/As`; new CLI code returns errors, never `log.Fatal`; network calls carry a deadline; tests wait on signals, not `time.Sleep` (AGENTS.md "Writing Go here").
- Wire changes additive: `Open.Approve`, new `Status` fields and End refusal codes are optional JSON fields; nothing in `internal/host` changes.
- Every user-facing string comes from the Luna copy result (Task 2), applied verbatim.
- Commit subjects under 80 characters; end with the `Co-Authored-By` trailer.

## Review Focus

- **A person approves from a different browser than the one they started in** (phone vs laptop). Expect it to work: the bound attempt is per browser session, created on that browser's own approve POST. Test in Task 6: requester signs in on a second browser and approves.
- **The approve link is opened twice / refreshed after approving.** Expect a plain "already approved" page, no error, no second approval. Test in Task 6.
- **The CLI's terminal is closed while the page is open.** Expect the page, on submit, to say the terminal has gone; nothing approved. Test in Task 7 (CLI close cancels; approve POST after that renders the gone page).
- **Keymail returns an error or the person cancels at Keymail.** Expect "Not confirmed", the approval still pending and approvable by a fresh try. Test in Task 1 (callback `error=` leaves the attempt used and the action unreplayed; a new POST starts a new attempt).
- **An owner runs `--interactive-passkey off` twice before approving.** Expect the second refused with who asked and when it expires (one live settings approval per app). Test in Task 5.

---

### Task 1: Step-up attempts (shared step-up path) — security gate, Astra per-task review

**Files:**
- Modify: `internal/console/stepup.go` (migration, `stepUpGate`, `handleStepUpCallback`, `resume`)
- Create: `internal/console/stepup_attempts.go` (store methods)
- Test: `internal/console/stepup_attempts_test.go`; existing `stepup_test.go` must stay green

**Interfaces:**
- Produces:
  - table `step_up_attempts(state_hash TEXT PRIMARY KEY, session_hash TEXT NOT NULL, address TEXT NOT NULL, verifier TEXT NOT NULL, pending_hash TEXT NOT NULL, binding TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, used_at INTEGER, auth_time INTEGER, gesture_first INTEGER NOT NULL DEFAULT 0)` and `spent_gestures(address TEXT NOT NULL, auth_time INTEGER NOT NULL, state_hash TEXT NOT NULL, PRIMARY KEY(address, auth_time))`, created in `migrateStepUp`.
  - per-attempt cookie `__Host-carlos_stepup_<first 12 hex of hashToken(state)>` (Secure, HttpOnly, SameSite=Lax, path `/`, max age `stepUpFlowTTL`); at most 3 unexpired unused attempts per browser session, a fourth retiring the oldest; the `__Host-` prefix only when `s.secure`; old `carlos_console_stepup` cookie cleared and refused.
  - `func (s *Store) RecordGesture(ctx context.Context, state string, address string, authTime time.Time, strict bool) (first bool, err error)` — strict for bound attempts (stores `gesture_first`, `auth_time` on the attempt), insert-or-ignore otherwise.
  - `func (s *Store) AttemptGesture(ctx context.Context, stateHash string) (authTime time.Time, first bool, b stepUpBinding, err error)` for the approve handler.
  - `type stepUpBinding struct{ ApprovalHash, Stage string }` with `func (b stepUpBinding) String() string` (`""` for zero, else `ApprovalHash+":"+Stage`).
  - `func (s *Store) StartStepUpAttempt(ctx context.Context, rawSession, address, verifier, pendingToken string, b stepUpBinding, now time.Time) (state string, retired []string, err error)` (as built in 941db89fd; also `stepUpAttemptHash(r)` for Task 6) ``
  - `func (s *Store) RedeemStepUpAttempt(state, rawSession string, now time.Time) (*stepUpAttempt, error)` — one conditional UPDATE setting `used_at` where unused, unexpired and `session_hash` matches; returns `errStepUpAttemptGone` otherwise. `type stepUpAttempt struct{ Address, Verifier, PendingHash string; Binding stepUpBinding }`.
  - `func (s *Store) takePendingActionByHash(hash, rawSession string, now time.Time)` (exists) is what the callback uses with `PendingHash`.
  - `func stepUpAttemptFrom(r *http.Request) (stepUpBinding, bool)` — the binding of the attempt whose replay this request is (context key set only by `resume`).
  - `func (s *Server) startStepUp(w http.ResponseWriter, r *http.Request, addr, raw string, b stepUpBinding, now time.Time) bool` — stash, mint state+verifier, `StartStepUpAttempt`, cookie = state only, redirect to `s.km.StepUpURL`. `stepUpGate` calls it with a zero binding after its fresh-shortcut.

- [ ] **Step 1: Write the failing guard tests** in `stepup_attempts_test.go`, using `memberFixture`, `postGated`, `completeStepUp`, `fx.fk`:
  - `TestStepUpCookieCarriesStateOnly`: after `postGated`, the per-attempt step-up cookie holds the state only (no `.`).
  - `TestStepUpOldThreePartCookieRefused`: a callback with a cookie `state.verifier.pending` renders "Confirmation expired" (status 400) and replays nothing.
  - `TestStepUpSwappedPendingRefused`: park action A and action B in one session; complete A's Keymail round trip while the cookie is rewritten to B's state with A's query state → refused (state mismatch), B's action not run, A's not run.
  - `TestStepUpCallbackReplaysOwnActionOnly`: two tabs (two attempts), complete the second tab's callback → only the second action runs; complete the first → only the first runs.
  - `TestStepUpCallbackRedeemedOnce`: replay the same callback URL twice → second renders the expired message, action ran once.
  - `TestStepUpAttemptOtherSessionRefused`: callback presented with a different browser session's cookie jar → refused.
  - `TestStepUpCancelAtKeymailBurnsAttempt`: callback with `error=access_denied` → "Not confirmed", attempt used, action not run; a new POST starts a new attempt that succeeds.
  - `TestStepUpTwoTabsBothOrders` (one cookie jar, two attempts, complete 2 then 1 and 1 then 2: each runs only its own action).
  - `TestStepUpFourthAttemptRetiresOldest` (the oldest's callback is refused, its action never runs).
  - `TestStepUpCookieNameHTTPOrigin` (no `__Host-` prefix when the console is not on https).
  - `TestSignInRecordsGesture` (an `auth_time` first seen at sign-in gives `first=false` to a later bound attempt).
  - `TestStepUpGestureRecordedForOrdinary` (an ordinary callback inserts into `spent_gestures`; a bound attempt then presented the same auth_time has `first=false`).
  - `TestStepUpBoundAttemptWritesNoStepUps`.
  - The fake Keymail (`keymail_test.go`) is extended to reject an exchange whose verifier does not match the challenge; `TestFakeKeymailEnforcesPKCE` pins it.
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestStepUp' -count=1` — the new tests fail.
- [ ] **Step 3: Implement** the table, store methods, `startStepUp`, callback changes (redeem before `ExchangeGrant`, use the attempt's verifier and `PendingHash`, put the attempt binding in the replay context beside `stepUpReplayKey`), and prune expired attempts in the existing step-up sweep. `resume`'s demo-claim branch is unchanged.
- [ ] **Step 4: Run** `go test ./internal/console -run 'TestStepUp|TestConfirm|TestControlPlane|TestSvcPage|TestPipelinePage|TestDemoClaimResume|TestHunt' -count=1` — all pass.
- [ ] **Step 5: Commit** `stepup: server-side single-use attempts bind callback to action`.
- [ ] **Step 6: Astra per-task review** (brief from the template, round 1 of 3 for the task; census not affected: console package).

### Task 2: UX pass and copy review (before any UI or CLI string lands)

**Files:**
- Create: `docs/superpowers/mockups/2026-12-03-session-approve.html` (from `docs/console-mockup-kit/shell.html`)
- Create: `docs/superpowers/specs/LUNA-COPY-BRIEF-INTERACTIVE-PASSKEY.md`, `LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md`

- [ ] **Step 1:** Mock the approve page in the kit with styleguide components: states requester-pending, owner-pending (owner view), requester waiting-for-owner (deny only), settings change, approved, denied, expired, terminal-gone, email-session refusal. Lead with a state chip and the code; label/value pairs for app, instance, command, requested by, when, from IP, credential label.
- [ ] **Step 2:** Check at 390 px and desktop, light and dark (impeccable critique + distill); fix.
- [ ] **Step 3:** Extract every new string (CLI: approval prompt, owner-wait line, refusals `approval-needed|denied|expired|unavailable|limit|revoked`, limit sentence, `apps set` result lines incl. "reset to approvals on", mixed-flags refusal, combination refusals, one-owner refusal, settings-approval prompt/poll results; console: page strings; audit sentences) into the Luna brief with keys; run Luna; commit the result verbatim.
- [ ] **Step 4: Commit** `docs: session approve mockup and Luna copy for passkey gate`.

### Task 3: Interactive policy store and app lifetime

**Files:**
- Create: `internal/console/interactivepolicy.go`
- Modify: `internal/console/store.go` (`migrateFeatures` list ~727; `forgetAppTx` 2347; `renameAppIn` 2762; `moveApp` 2593; trash paths), the run sweep (dead-lifetime prune)
- Test: `internal/console/interactivepolicy_test.go`

**Interfaces:**
- Produces:
  - `type InteractivePolicy struct{ PasskeyOff, OwnerApproval bool; LimitSeconds int }` with `func (p InteractivePolicy) Valid(owners int) error` returning `errPolicyOwnerNeedsPasskey`, `errPolicyOwnerNeedsTwoOwners`, `errPolicyLimitRange` (5 min..6 h, whole minutes, 0 = none).
  - `func (p InteractivePolicy) Loosens(next InteractivePolicy) bool` (passkey on→off, owner on→off, limit raised or removed).
  - table `interactive_policies(lifetime TEXT PRIMARY KEY, passkey_off INTEGER NOT NULL DEFAULT 0, owner_approval INTEGER NOT NULL DEFAULT 0, limit_seconds INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL, updated_by TEXT NOT NULL)` keyed by `apps.lifetime`.
  - `func (s *Store) AppLifetimeTx(ctx context.Context, tx *sql.Tx, accountID int64, app string) (lifetime string, trashed bool, err error)` (reads `apps.lifetime`, `deleted_at`).
  - `func (s *Store) InteractivePolicyOf(ctx context.Context, lifetime string) (InteractivePolicy, error)` (no row = zero value = defaults).
  - `func putInteractivePolicyTx(ctx context.Context, tx *sql.Tx, lifetime string, p InteractivePolicy, by string, now time.Time) error` (zero value deletes the row).
  - `func (s *Store) PutInteractivePolicy(ctx context.Context, lifetime string, p InteractivePolicy, by string, now time.Time) error`.
- [ ] **Step 1: Failing tests**: `TestInteractivePolicyDefaultsGated` (no row → `PasskeyOff==false`); `TestInteractivePolicyValid` (table: owner+passkeyOff → `errPolicyOwnerNeedsPasskey`; owner with 1 owner → `errPolicyOwnerNeedsTwoOwners`; 4m, 6h1m, 90s → `errPolicyLimitRange`; 5m, 6h, 0 ok); `TestInteractivePolicyLoosens`; `TestInteractivePolicySurvivesTrashRestore` (owner approval + limit kept; live approvals cancelled by `TrashAppRow` and `MarkClaimAppRetired`); `TestInteractivePolicyFollowsRename` (row under new name, old name defaults; undo path restores); `TestInteractivePolicyFollowsMove`.
- Additional tests: `TestInteractivePolicyRenameMoveKeepLifetime` (pins that rename and move keep `apps.lifetime`); `TestInteractivePolicyEveryRemovalPath` (table: `PurgeAppRow`, linked delete, `PurgeClaimAppRow`, demo expiry, demo claim transfer, account reap → next app of that name starts at the defaults); `TestInteractivePolicySweepPrunesDeadLifetime`.
- [ ] **Step 2: Run** `go test ./internal/console -run TestInteractivePolicy -count=1` — fail.
- [ ] **Step 3: Implement**; the lifecycle hooks run on the existing `tx` in each function, and also cancel live approvals (Task 4's `cancelAppApprovalsTx`; add it here as a stub that Task 4 fills, or order Task 4's table first — implementer's choice, both in this branch).
- [ ] **Step 4: Run** the same — pass.
- [ ] **Step 5: Commit** `console: interactive session policy table, bound to the app's life`.

### Task 4: Session approvals store — security gate, Astra per-task review

**Files:**
- Create: `internal/console/sessionapprovals.go`
- Test: `internal/console/sessionapprovals_test.go`

**Interfaces:**
- Produces:
  - table `session_approvals` with the spec §7.3 columns. `spent_gestures` already exists (Task 1, keyed by `state_hash`); do not recreate it.
  - States as constants: `approvalPending, approvalOwnerPending, approvalReady, approvalUsed, approvalDenied, approvalExpired, approvalCancelled` (`"pending"`, `"owner-pending"`, `"ready"`, `"used"`, `"denied"`, `"expired"`, `"cancelled"`); kinds `approvalKindSession`, `approvalKindSetting`.
  - `type SessionApproval struct{ IDHash, Kind, UserCode string; AccountID int64; App, Lifetime, Host, Process string; Argv []string; Version string; Change *InteractivePolicy; Requester, CLITokenHash, ClientIP, ConsoleBoot string; CreatedAt, ExpiresAt time.Time; State, ApprovedBy, OwnerBy string; ApprovedAt, OwnerAt, ApprovedAuthTime, OwnerAuthTime time.Time; SessionID string }`.
  - `func (s *Store) NewSessionApproval(ctx context.Context, a SessionApproval, now time.Time) (id, userCode string, err error)` — enforces the caps (`errApprovalCap`) and, for settings, one live per app (`errSettingApprovalLive` carrying requester and expiry).
  - `func (s *Store) ApprovalByID(ctx context.Context, id string) (*SessionApproval, error)`; `func (s *Store) ApprovalByCode(ctx context.Context, code string, now time.Time) (*SessionApproval, error)`; `func (s *Store) ApprovalByHash(ctx context.Context, hash string) (*SessionApproval, error)`.
  - `func approveTx(ctx context.Context, tx *sql.Tx, hash, from, to, by string, authTime, now time.Time) error` — moves state with `expires_at > now`; else `errApprovalNotPending`. The gesture check is NOT here: the approve handler (Task 6) refuses unless `AttemptGesture(ctx, stepUpAttemptHash(r))` reports `first == true` for the attempt bound to this row and stage (`errGestureSpent`).
  - `func (s *Store) MoveApproval(ctx context.Context, hash string, from []string, to string, now time.Time) error` (door transitions: owner-pending↔ready, cancelled, expired, denied).
  - `func (s *Store) ConsumeApproval(ctx context.Context, tx *sql.Tx, hash, sessionID string, now time.Time) error` (`ready → used`).
  - `func cancelAppApprovalsTx(ctx context.Context, tx *sql.Tx, lifetime string, now time.Time) error`; creation re-checks `AppLifetimeTx` (same lifetime, not trashed) in its transaction (`errApprovalAppGone`); `func (s *Store) CancelOtherBootApprovals(ctx context.Context, boot string, now time.Time) error` (session kind only).
- [ ] **Step 1: Failing tests**: `TestApprovalTransitions` (table over §7.3.1: every allowed edge succeeds, every other edge `errApprovalNotPending`, expired rows refuse all but `expired/cancelled`); `TestApprovalConcurrentApprove` (two goroutines moving the same row → exactly one wins); `TestApprovalCaps` (2nd live on same instance and 4th overall → `errApprovalCap`; other boot's rows not counted); `TestSettingApprovalOneLive`; `TestApprovalCancelOtherBoot` (session rows only); `TestApprovalCodeLookupLiveOnly`.
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestApproval|TestSettingApproval' -count=1` — fail.
- [ ] **Step 3: Implement**; the id is 32 random bytes hex, stored as `hashToken(id)`; codes via `newUserCode`, retried on a unique-constraint collision among live rows; 90-day prune in the existing sweep.
- [ ] **Step 4: Run** — pass.
- [ ] **Step 5: Commit** `console: session approvals store, transitions and spent gestures`.
- [ ] **Step 6: Astra per-task review.**

### Task 5: Settings door (PUT, poll, DELETE)

**Files:**
- Modify: `internal/console/apiinteractivesetting.go`, `internal/console/routedecls.go` (near line 1111), `parity/parity.tsv`
- Test: `internal/console/apiinteractivesetting_test.go` (extend, `newInteractiveFx`)

**Interfaces:**
- Consumes: Tasks 3, 4.
- Produces:
  - PUT body `{interactive *bool, passkey *bool, owner_approval *bool, limit_seconds *int}` (strict; ≥1 field; `interactive` with any other → 400 with the copy string).
  - PUT answers `200 {interactive?, passkey, owner_approval, limit_seconds}` for tightening; `202 {id, url, code, expires}` for a loosening (owner only; member → 403 as today's wording family).
  - Every PUT carrying `interactive` (true or false) first clears `PasskeyOff` in the console DB, then writes `config.json` (`setInteractiveWithPolicy`, under `lockAppNames`); reports `"passkey_reset": true` when it changed; a failed bucket write leaves the reset in place and says what landed. `interactive: false` also cancels the app's live settings approvals. A passkey-off loosening while `interactive` is off → 409 with the copy string.
  - `GET /api/cli/apps/{account}/{app}/interactive/approvals/{id}` → `{state, expires, policy?}`; `DELETE` same path → cancels; both answer only the credential whose hash is on the row, else byte-identical 404. Route `Kind: kindCLI, Allow: svcrole.Set{}`.
- [ ] **Step 1: Failing tests**: `TestInteractivePutTightenByMember`; `TestInteractivePutLoosenReturns202`; `TestInteractivePutLoosenByMemberRefused`; `TestInteractivePutMixedRefused`; `TestInteractivePutCombinationRefused` (owner_approval with passkey off; one-owner account); `TestInteractiveOffResetsPasskey` (row with PasskeyOff, PUT interactive false → PasskeyOff false, response `passkey_reset`); `TestInteractiveOnResetsPasskey` (PasskeyOff row with interactive already off by a bundle rewrite, PUT interactive true → gated); `TestInteractiveResetSurvivesBucketFailure` (store fake fails the Put after the DB reset → reset stays, response says interactive unchanged); `TestInteractivePasskeyOffRefusedWhileOff`; `TestInteractiveOffCancelsSettingApproval`; `TestInteractiveApprovalLifetimeRace` (approval created against app A after A is purged and recreated → refused); `TestInteractiveApprovalPollOwnerOnly` (other credential, other person → 404 identical bytes); `TestInteractiveApprovalDelete`; `TestInteractiveSecondLoosenRefused` (Review Focus); `TestInteractivePutServiceCredential404`.
- [ ] **Step 2: Run** `go test ./internal/console -run TestInteractive -count=1` — fail.
- [ ] **Step 3: Implement**; audit with the existing `interactive` action plus `interactive-policy-requested`.
- [ ] **Step 4: Run** — pass; `make parity-doc` after adding rows (`interactive-approval-poll`, update `apps-interactive` to name the new flags).
- [ ] **Step 5: Commit** `console: interactive policy door, passkey-approved loosening`.

### Task 6: Approve page — security gate, Astra per-task review

**Files:**
- Create: `internal/console/sessionapprove.go`, `internal/console/templates/session_approve.html`, `internal/console/templates/session_decided.html`
- Modify: `internal/console/routedecls.go` (beside `GET /auth/cli`, ~503), `parity/parity.tsv`
- Test: `internal/console/sessionapprove_test.go`

**Interfaces:**
- Consumes: Task 1 (`startStepUp`, `stepUpAttemptFrom`), Task 4 (`ApprovalByCode/ByHash`, `approveTx`, `MoveApproval`), Task 3 (`putInteractivePolicyTx`, `Valid`).
- Produces: routes `GET /sessions/approve`, `POST /sessions/approve` (form: `csrf`, `approval` (id hash), `action` = `approve|deny`); `func (s *Server) requireBoundGesture(w http.ResponseWriter, r *http.Request, addr, raw string, b stepUpBinding) bool` (true only on a replay whose attempt binding equals `b`; otherwise starts an attempt unless the session method is email → renders the email refusal and returns false).
- [ ] **Step 1: Failing tests** (fake Keymail via `fx.fk`, browsers via `newBrowser`/`signUp`):
  - `TestSessionApproveRequesterHappyPath` (pending → ready; approve POST with an existing fresh step-up still redirects to Keymail);
  - `TestSessionApproveOtherBrowserSamePerson` (Review Focus);
  - `TestSessionApproveNonRequesterSeesWrongCode` (body and status byte-identical to a random code; budget spent);
  - `TestSessionApproveOwnerStage` (owner-pending visible to another owner, invisible to non-owner member, requester sees deny only; owner approve → ready);
  - `TestSessionApproveOwnerCannotApproveOwn`;
  - `TestSessionApproveOwnerRoleRereadAtReplay` (owner demoted between GET and replay → refused);
  - `TestSessionApproveEmailSessionRefused` (no step-up started, no email sent);
  - `TestSessionApproveNotReplayNeverApproves` (direct POST with `stepUpReplayKey`-less request, even with fresh `step_ups`);
  - `TestSessionApproveAttemptBoundToRow` (attempt for row A cannot approve row B; attempt for requester stage cannot approve owner stage);
  - `TestSessionApproveSameAuthTimeTwice` (fake Keymail returns one auth_time for two approvals → second refused, row pending);
  - `TestSessionApproveRefreshAfterApprove` (Review Focus: shows approved, no second transition);
  - `TestSessionApproveDenyUngated`; `TestSessionApproveExpired`; `TestSessionApproveDeadBoot` (terminal-gone page);
  - `TestSessionApproveSettingApplies` (writes policy in the same transaction; a tightening landed first makes it refuse and cancel);
  - `TestSessionApproveKeymailUnavailable` (row stays pending);
  - `TestSessionApproveReplaySkipsGuessBudget`.
- [ ] **Step 2: Run** `go test ./internal/console -run TestSessionApprove -count=1` — fail.
- [ ] **Step 3: Implement** handlers with the Luna strings and the Task 2 layout; who-sees-what and the method check run before `requireBoundGesture`; the replay path runs one transaction: re-read row, who-sees-what (owner role and requester membership read now), binding check, `approveTx`, settings `Valid` + `putInteractivePolicyTx`; then wake the door (Task 7's `approvalWake.notify(hash)`).
- [ ] **Step 4: Run** — pass; `make parity-doc`.
- [ ] **Step 5: Commit** `console: session approve page bound to step-up attempts`.
- [ ] **Step 6: Astra per-task review.**

### Task 7: The door waits for approval — security gate, Astra per-task review

**Files:**
- Modify: `internal/interactive/interactive.go` (additive: `Open.Approve int \`json:"approve,omitempty"\``; `Status.URL, Code string`, `Status.Expires time.Time` omitempty; `StateApproval = "approval"`, `StateOwnerApproval = "owner-approval"`; refusal codes `RefusedApprovalNeeded = "approval-needed"`, `RefusedApprovalDenied`, `RefusedApprovalExpired`, `RefusedApprovalUnavailable`, `RefusedApprovalLimit`, `RefusedApprovalRevoked`)
- Modify: `internal/console/apiinteractive.go` (`serveInteractive`, `awaitBox`), `internal/console/interactivehub.go` (reader handover, `approvalWake`)
- Create: `internal/console/apiinteractiveapproval.go`
- Test: `internal/console/apiinteractiveapproval_test.go` (helpers `newIxFx`, `ixDial`, `ixSendOpen`, `ixNext`, `boxAttach`)

**Interfaces:**
- Consumes: Tasks 3, 4, 6.
- Produces: `type approvalWake struct` with `register(hash string) <-chan struct{}`, `notify(hash string)`, `drop(hash string)` on `interactiveHub`; `func (s *Server) awaitApproval(ws *websocket.Conn, leg *cliLeg, d interactiveDoor, sess *hubSession, pol InteractivePolicy) (*SessionApproval, *interactive.End)`; `func (s *Server) recheckApproval(ctx context.Context, d interactiveDoor, a *SessionApproval) (*provision.Record, []string, string, *interactive.End)` (record, resolved argv, version); `interactiveDoor` gains `bearer string` (the raw token, in memory only, for the re-check through `CLIPrincipalContext`; its `hashToken` is the row's `cli_token_hash`) and `policy InteractivePolicy`.
- [ ] **Step 1: Failing tests**:
  - `TestIxPasskeyOffUnchanged` (row with PasskeyOff: frame sequence identical to today's tests);
  - `TestIxOldCLIRefusedApprovalNeeded` (no `approve` → End refused `approval-needed`, Detail = copy string, one `interactive-refused` row);
  - `TestIxApprovalEndToEnd` (Status approval with url/code/expires → approve via page → waiting → box attach → started; start row carries approval id and approver);
  - `TestIxApprovalOwnerStage` (owner-approval status between);
  - `TestIxApprovalDeniedExpired`;
  - `TestIxApprovalCancelOnClose`; `TestIxApprovalCancelOnSilentCLI` (no keepalives → cancelled after `KeepaliveLost`, using the hub's openWait-style seam, no sleep);
  - `TestIxSlowPickupWithKeepalives` (box attaches after > `KeepaliveLost`, CLI sending keepalives → started);
  - `TestIxRecheckMembershipRemoved`, `TestIxRecheckTokenRevoked`, `TestIxRecheckInstanceRecreated`, `TestIxRecheckConsoleProcessChanged` → `approval-revoked`;
  - `TestIxOwnerApprovalTurnedOnMidWait` (ready → owner-pending, status sent); `TestIxOwnerApprovalTurnedOffMidWait` (owner-pending → ready);
  - `TestIxApprovalCap`; `TestIxRestartThenRedial` (other boot's row cancelled at start, not counted);
  - `TestIxApprovedThenBusySpendsApproval`;
  - `TestIxOpenApproveStrippedForBox` (box's Open has no `approve`).
- [ ] **Step 2: Run** `go test ./internal/console -run TestIx -count=1` and `go test ./internal/interactive -count=1` — new tests fail.
- [ ] **Step 3: Implement** per spec §7.2 order: `resolveConsole` → policy → old-CLI refusal → owner count → caps → create row + status + requested row → one reader (moved from `awaitBox`, handed on as `cliLeg`) with the 45 s refreshed deadline → wait (wake channel + 2 s re-read incl. policy) → re-check (credential via `CLIPrincipalContext`, membership, policy, record + incarnation, `resolveConsole` equality) and `ConsumeApproval` in one transaction → existing `admitSession`. `CancelOtherBootApprovals` runs at console start.
- [ ] **Step 4: Run** `go test ./internal/console -run 'TestIx|TestAPIInteractive' -count=1` and `make race` scope if `internal/console` is in it (it is not; run `go test -race ./internal/console -run TestIx` once locally).
- [ ] **Step 5: Commit** `console: interactive door waits for a passkey approval`.
- [ ] **Step 6: Astra per-task review** (also census: `internal/interactive` is in root scope — Task 10).

### Task 8: Per-app session limit

**Files:**
- Modify: `internal/console/interactivehub.go` (`splice` 623, `limit()` 586, `hangUp` 707), `internal/console/apiinteractive.go` (carry `LimitSeconds` on `hubSession`)
- Test: `internal/console/apiinteractive_limit_test.go`

**Interfaces:**
- Produces: `hubSession.limit time.Duration` (0 = hub default); splice uses `sess.limit` when > 0 else `h.limit()`; limit End sent to the CLI has `Detail` = the app-limit copy string; fallback End has zero `Started` and the end row detail gains `"attached"`.
- [ ] **Step 1: Failing tests**: `TestIxAppLimitEndsSession` (limit via the hub's `maxDuration`-style seam; box's End with `Started` echoed → end row has box `Started`, reason `limit`, Detail set); `TestIxAppLimitBoxSilent` (no box End → `Started` empty, `attached` present); `TestIxNoAppLimitUnchanged` (splice limit = `MaxDuration+1m`); `TestIxLimitChangeMidSessionIgnored`.
- [ ] **Step 2–4:** run, implement, run — `go test ./internal/console -run 'TestIxAppLimit|TestIxNoAppLimit|TestIxLimit' -count=1`.
- [ ] **Step 5: Commit** `console: per-app interactive session limit`.

### Task 9: CLI

**Files:**
- Modify: `apps_swap.go` (flags ~165-207, `setInteractive` ~260), `apps_updates.go` (`appsSetRun` 93-158), `interactive_cli.go` (Status 296-317, `sessionExit` 507, `sessionRefusal` 545, `consoleOpen`/`sessionOpen` 142-160), where `apps show` prints `interactive` (implementer finds it)
- Test: `apps_swap_test.go`/`apps_updates_test.go`, `interactive_cli_test.go` (all via `carlosTestEnv`, scratch `cmd.Dir`)

**Interfaces:**
- Consumes: Task 5 wire shapes, Task 7 frames.
- Produces: flags `--interactive-passkey on|off`, `--interactive-owner-approval on|off`, `--interactive-limit <duration>|none`; `func (s *apiSession) setInteractivePolicy(ctx context.Context, a apiAcct, app string, req apiInteractivePolicyReq) (apiInteractivePolicyResp, *apiInteractiveApproval, error)`; `func (s *apiSession) pollInteractiveApproval(ctx context.Context, a apiAcct, app, id string) (apiInteractiveApprovalState, error)`; `func (s *apiSession) cancelInteractiveApproval(ctx context.Context, a apiAcct, app, id string) error`.
- [ ] **Step 1: Failing tests**: `TestAppsSetPasskeyOffPrintsLinkAndPolls` (fake console answers 202 then approved; output has link, code, final state line); `TestAppsSetPasskeyOffCtrlCCancels`; `TestAppsSetMixedFlagsTwoCalls` (`--interactive on` first, then the policy call; `--interactive off` with a policy flag: policy first, then off; `--interactive off --interactive-passkey off` refused before any request; final policy checked for each combination on an app initially on and initially off); `TestAppsSetInteractiveOffSaysReset`; `TestAppsSetLimitParse` (`30m`, `none`, `90s` refused locally); `TestSessionPrintsApprovalPrompt` (Status approval → stderr lines with url and code); `TestSessionOwnerApprovalLine`; `TestSessionLimitSentenceUsesDetail`; `TestSessionOpenSendsApprove`; `TestAppsShowPolicy`.
- [ ] **Step 2–4:** run, implement with Luna strings, run `go test . -run 'TestAppsSet|TestSession|TestAppsShow' -count=1`.
- [ ] **Step 5: Commit** `cli: passkey approval prompts and interactive policy flags`.

### Task 10: Audit sentences, docs, parity, census

**Files:**
- Modify: `internal/console/auditdetail.go` (constants ~269, `auditSessionSentence` 278), `docs/site/cli.md`, `parity/parity.tsv`, `docs/parity.md` (generated)
- Create: census claims file and `docs/superpowers/notes/census-proposal-interactive-passkey.md` via `make census-propose NAME=interactive-passkey CLAIMS=<file>`
- Test: `internal/console/auditdetail_test.go`

- [ ] **Step 1: Failing test** `TestAuditSessionApprovalSentences` (each new action renders its Luna sentence; start row with approval names the approver).
- [ ] **Step 2–4:** run, implement, run `go test ./internal/console -run TestAuditSession -count=1`.
- [ ] **Step 5:** `docs/site/cli.md`: document the three flags, the approval prompt, the defaults and the upgrade note; `make parity-doc`; `go test ./internal/docsite ./internal/parity -count=1`.
- [ ] **Step 6:** `make census-card`; write CLAIMS for changed root-scope units (`interactive_cli.go`, `apps_swap.go`, `apps_updates.go`, `internal/interactive/interactive.go`); `make census-propose NAME=interactive-passkey CLAIMS=...`; Astra census verdict recorded on #280.
- [ ] **Step 7: Commit** `docs: passkey gate CLI docs, parity, census card`.

### Task 11: Whole-branch gate and merge

- [ ] **Step 1:** `go build ./... && go vet ./... && gofmt -l . && make test && make code-health && make staticcheck` — all clean (sandbox off for the Go cache if needed).
- [ ] **Step 2:** Push; `amadan ci status carlos/platform -branch feat/interactive-approve` until 0.
- [ ] **Step 3:** Whole-branch review: Fable 5.2 and Astra, brief from the template (round 1 of 3 for the branch), focus on Tasks 1, 4, 6, 7.
- [ ] **Step 4:** Fix per the stopping rules; `amadan branch describe` (what, why, tests, reviews, release-note lines from spec §10); `amadan branch merge carlos/platform feat/interactive-approve -squash -expect <sha> -message "..."`; read `main`'s CI.
