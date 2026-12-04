# Instance senders, slice 1: an instance sends as its own address — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** In an app switched to submission and to per-instance mode, each instance sends only as the exact addresses granted to its own sender, with its own pause, cap, rate and counts, onboarded by an app backend holding a `mail` service credential.

**Architecture:** A sender record keyed by `provision.InstanceID(host)` (`Scope: instance`) is chosen by the mailer from the route it already stamps; the app sender carries the per-instance switch and a fail-closed pause so an old mailer refuses rather than sends. Address grants are canonical, single-app-domain, and reserved through one function that keeps every reservation key named on its record. Console doors behind a new `svcrole.Mail` and `carlos email instance|addresses|per-instance` verbs drive it.

**Tech Stack:** Go, the release store (bucket, CAS by etag), the mail claim gate, SES v2 via the box-local mailer, `clireg`, `parity/parity.tsv`, `docs/site/cli.md`.

**Spec:** `docs/superpowers/specs/2026-11-30-instance-senders-on-submission-design.md` (revision 5, approved by Paul 2026-11-30). This plan is spec §9 slice 1. Owned domains (slice 2) are out of scope.

**Review history.** Round 1 (Astra, `a3463409a`): NOT READY, 5 P1s and 4 P2s (`CODEX-FINDINGS-instance-senders-1-R1.md`), all answered in revision 2 (Appendix A). Round 2 (Astra, `f909e67e4`): NOT READY, 2 P1s and 3 P2s (`CODEX-FINDINGS-instance-senders-1-R2.md`). The census-completeness family had a finding in both rounds, so **stopping rule 2 applies**: revision 3 stops enumerating which tasks touch census scope and instead states the invariant and checks it at every task boundary (Global Constraints, "Census"). Revision 3 answers the rest (Appendix B). Round 3 (Astra, `d6d492631`): **READY**, no findings; every round-2 finding resolved (`CODEX-FINDINGS-instance-senders-1-R3.md`). The review stops here (stopping rule 1).

## Global Constraints

- AGENTS.md "Build & test" and "Writing Go here": `go build ./...`, `go vet ./...`, `make test`, `gofmt -l .` clean; `make staticcheck` and `make code-health` before push; new CLI commands return errors (no `log.Fatal`); tests wait on signals, never `time.Sleep`; `errors.Is`/`%w`; `apiinstances.go`, `walk.go`, `planmail.go` and `mail_cli.go` get call sites only, logic goes in new files (file/function ratchet).
- Wire shapes are additive: new JSON fields are `omitempty`; records written before this change parse and behave as today.
- Every new `carlos` command: a `docs/site/cli.md` heading and `parity/parity.tsv` row in the same branch; every new console route: a `routeDecls` entry and parity row; `make parity-doc` re-run.
- **Census (stopping rule 2: invariant, one check, every boundary).** *Invariant: every task's tip passes the census.* Which files are in scope is not this plan's to list (the root binary's dependency set decides it, AGENTS.md "What is in scope"; `internal/svcrole` and `services.go` are in it as well as the mail packages). So **every task's last step before its commit** is the same boundary check: run `make census-card`; if it prints any unit or envelope the current proposal does not cover, append one claim line per unit to `docs/superpowers/notes/census-claims-instance-senders-1.tsv` and run `make census-propose NAME=instance-senders-1 CLAIMS=docs/superpowers/notes/census-claims-instance-senders-1.tsv`; then `go test ./internal/provision/ -run 'Plan14|Census' -count=1` passes. Tasks below say "**Boundary check**" for this step. The whole-branch reviewer approves the final card (Task 9).
- **Claim gate.** Every exported mutation runs inside `WithClaimMailResource` + `claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, …)` with no `Refresh`. **An expected refusal is decided before the first write** (claim_gate.go:425–427 retains the gate when an admitted call errors after any mutation attempt). Recovery of pending state runs as its **own** admitted call that returns nil, before the call that may refuse.
- **UX and copy before build** (AGENTS.md "Every UI change gets a UX pass"): Task 6 settles every user-facing string and the CLI output layout before Tasks 7 and 8 write code.
- Delegation: each task names its implementer model; per-task Astra review only where marked (stopping rule 3).
- No AWS or production change in Tasks 1–8. Task 9's live verification needs Paul's scoped approval first.
- Exact values: tag `i-` + lowercase unpadded base32 (`a-z2-7`); address ≤ 254 bytes, ASCII, lowercased; ≤ 50 addresses per sender; refusal code `NO_SENDER` (HTTP 403); pause kind `per-instance`; address key `apps/<acct>/<app>/email/addresses/<canonical>.json`, body `{"sender":"<id>"}`.

## Review Focus

1. **A From with a display name and different case** (`"Paul" <PAUL@keymail.dev>` against a grant of `paul@keymail.dev`) sends. Tests: Task 1 `TestCheckInstanceFrom`, Task 5 `TestAdmitPerInstanceChoosesRouteSender`.
2. **An address given in a non-canonical form** (`Paul@KeyMail.dev`, spaces, display name, `+tag`, non-ASCII, single-label domain) is stored canonical or refused 400 naming the rule. Tests: Task 1 `TestCanonicalAddress`, Task 7 `TestInstanceSenderDoors`.
3. **Two backend calls creating one instance's sender at once** leave one record, both succeed. Test: Task 4 `TestCreateInstanceSenderIdempotentConcurrent`.
4. **The app's domain losing verification after a grant** refuses `403 FROM_NOT_ALLOWED`. Test: Task 5 `TestAdmitInstanceFromRules`.
5. **An instance deleted and recreated at the same host** while its old sender is `Removing`: create is refused until removal finishes, with copy that says so. Tests: Task 4 `TestCreateRefusals`, Task 7 `TestInstanceDeleteRefusedWithSender`.

---

### Task 1: Wire shapes and pure rules in `mailwire`

**Implementer:** Sonnet. **Per-task review:** no.

**Files:**
- Modify: `internal/mailwire/mailwire.go` (fields)
- Create: `internal/mailwire/instance.go`, `internal/mailwire/instance_test.go`

**Interfaces:**
- Produces:
  - `SenderView` gains `Scope string` (`scope,omitempty`), `Host string` (`host,omitempty`), `Removing *time.Time` (`removing,omitempty`), `InstancesPause *Pause` (`instances_pause,omitempty`); `GrantView` gains `Addresses []string` (`addresses,omitempty`).
  - `const ScopeInstance = "instance"`.
  - `func CanonicalAddress(s string) (string, error)`; errors `ErrAddressSyntax`, `ErrAddressNotASCII`, `ErrAddressTooLong`, `ErrAddressDomain`.
  - `func SenderTag(id string) string`; `func SenderFromTag(tag string) (string, bool)`.
  - `func CheckInstanceFrom(sn, appSender *SenderView, from, app, region string, dv *DomainView) FromVerdict` — address half; `dv` is the From domain's record.

- [ ] **Step 1: Failing tests** in `instance_test.go`:
  - `TestCanonicalAddress`: `"Paul@KeyMail.example"` → `"paul@keymail.example"`; `" paul@x.example "` → `"paul@x.example"`; `"paul+tag@x.example"` kept; `"\"P\" <paul@x.example>"`, `"a@b@c.example"`, `"paul@"`, `"a, b@c.example"` → `ErrAddressSyntax`; `"pål@x.example"` → `ErrAddressNotASCII`; 255 bytes → `ErrAddressTooLong`; `"paul@x"` (one label) and `"paul@-x.example"` → `ErrAddressDomain`.
  - `TestSenderTagRoundTrip`: `SenderTag("app") == "app"`; for `"alice.keymail.example"`, a 40-character host and InstanceID's long form (`"_" + 22 chars + "-" + 16 hex`): tag matches `^i-[a-z2-7]+$`, length ≤ 105, `SenderFromTag` returns `(id, true)`.
  - `TestSenderFromTagRejects`: `"i-"`, `"i-!!"`, `"i-"+b32("app")`, `"i-"+b32("a/b")`, `"x-abc"`, `""` → `false`.
  - `TestCheckInstanceFrom` (table): grant `["paul@x.example"]`, app sender granted `x.example`, record verified with config set and listing the app → `FromSendable` for `paul@x.example` and `PAUL@X.EXAMPLE`; `FromNotGranted` for `dana@x.example`, for an address present only in the Go test's `Reserving`/`Releasing` list (not in `Grant.Addresses`), and when the app sender lacks the domain; status `pending` → `FromNotVerified`; no config set → `FromNoConfigSet`.
  - `TestSenderViewDecodesLegacy`: today's app-sender JSON (a fixture copied from `internal/mail` tests) decodes with the new fields zero.
- [ ] **Step 2: Run** `go test ./internal/mailwire/ -count=1` — FAIL (undefined).
- [ ] **Step 3: Implement** `instance.go`. `CanonicalAddress` order: `TrimSpace`; ASCII check; `net/mail.ParseAddress`, refuse when `Name != ""` or the parsed address is not equal-fold to the trimmed input; length ≤ 254; **lowercase**; then the domain half must match `internal/mail`'s `domainRe` (copied; Task 2 pins them equal). `SenderTag`: `base32.StdEncoding.WithPadding(base32.NoPadding)`, lowercased. `CheckInstanceFrom`: lowercase `from`, require it in `sn.Grant.Addresses`, then `CheckFromDomain(appSender.Grant.Domains, domain, app, region, dv)`.
- [ ] **Step 4: Run** Step 2 — PASS.
- [ ] **Step 5: Boundary check** (Global Constraints, "Census").
- [ ] **Step 6: Commit** `mailwire: instance sender wire fields, canonical address, sender tag`.

---

### Task 2: The sender model in `internal/mail`

**Implementer:** Sonnet. **Per-task review:** no.

**Files:**
- Modify: `internal/mail/sender.go` (fields, `CanSend`, `SenderOfCaller` mailer branch)
- Create: `internal/mail/senders_strict.go`, `internal/mail/sender_instance_test.go`; extend the existing mail↔mailwire pinning test (`grep -rln 'SenderAppID' internal/mail/*_test.go`)
- Test also: `internal/console/sesevents_instance_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces:
  - `Sender` gains `Reserving`, `Releasing []string` (`reserving`/`releasing,omitempty`), `Removing *time.Time`, `InstancesPause *mailwire.Pause` (`instances_pause,omitempty`); `GrantBlock` gains `Addresses []string` (`addresses,omitempty`).
  - `func ListSendersStrict(ctx, s release.Store, acct, app string) ([]*Sender, error)`, `ErrSenderInventory`.
  - `func InstanceSenders(all []*Sender) []*Sender`.

- [ ] **Step 1: Failing tests:**
  - `TestCanSendInstanceSender`: instance sender → true; with `Removing` → false; today's app-sender cases unchanged.
  - `TestSenderOfCallerDecodesInstanceTag`: mailer caller, tags with `SenderTag("a.x.example")` → `(acct, app, "a.x.example", true)`; raw `"a.x.example"` tag → false; non-mailer caller with those tags → today's parse result.
  - `TestListSendersStrictFailsOnUnreadable`: one unreadable or malformed instance sender → `ErrSenderInventory`; all readable → all, app first.
  - Pinning: a `Sender` with every new field marshals and decodes into `mailwire.SenderView` with them intact; mailwire's domain regexp string equals `domainRe`'s.
  - `TestEventsChargeOnlyTheTaggedInstance` (console): two instance senders A and B in a switched app; feed `recordAndEnforceMail` Send events tagged `SenderTag(A)` from caller `carlos-mailer-eu-west-1` until A passes `MinSendsForRates`, then Bounce events over `BounceThreshold`: A's record is paused `rate`; B's is not; `mail_sender_counts` rows are keyed `A`. Same events from a non-mailer caller are not charged to A.
- [ ] **Step 2: Run** `go test ./internal/mail/ ./internal/console/ -run 'TestCanSendInstanceSender|TestSenderOfCallerDecodesInstanceTag|TestListSendersStrict|Pin|Parity|TestEventsChargeOnlyTheTaggedInstance' -count=1` — FAIL.
- [ ] **Step 3: Implement.** `CanSend`: add `|| (sn.Scope == ScopeInstance && sn.Removing == nil)`. Mailer branch of `SenderOfCaller`: decode `tags[TagSender]` with `SenderFromTag`. `ListSendersStrict` follows `ListSenders`' order and returns the error instead of skipping.
- [ ] **Step 4: Run** Step 2, then `go test ./internal/mail/ ./internal/console/ -count=1` — PASS.
- [ ] **Step 5: Boundary check.**
- [ ] **Step 6: Commit** `mail: instance sender fields, strict inventory, tag decode`.

---

### Task 3: Address reservations (decisions 6 and 15)

**Implementer:** Opus. **Per-task review:** Astra (uniqueness of sending authority).

**Files:**
- Create: `internal/mail/addresses.go`, `internal/mail/addresses_test.go`, `internal/mail/addresses_guard_test.go`
- Modify: `internal/mail/walk.go` — one refusal call each in `claimUnserializedEnsureDomain` (before the app joins `Apps`, before any write) and `claimUnserializedRemoveDomain` (before any write).

**Interfaces:**
- Consumes: Tasks 1–2.
- Produces:
  - `func AddressKey(acct, app, canonical string) string`; `const MaxSenderAddresses = 50`.
  - `func GrantAddress(ctx, s, acct, app, id, address string, now time.Time) (*Sender, error)`, `func RevokeAddress(ctx, s, acct, app, id, address string, now time.Time) (*Sender, error)`, `func RecoverAddresses(ctx, s, acct, app, id string) (*Sender, error)` — each exported wrapper is one admitted call. `GrantAddress` and `RevokeAddress` first call `RecoverAddresses` (its own admitted call), then make every refusal decision read-only, then write.
  - Errors: `ErrAddressTaken`, `ErrAddressDomainShared`, `ErrAddressDomainNotApp`, `ErrTooManyAddresses`, `ErrSenderRemoving` (grant only; revoke and recover are allowed while `Removing`), and `type AddressesInUseError struct{ Domain string; Count int }` with `Is(target error) bool` matching `ErrAddressesInUse`, so a door can name the count (spec decision 13).
  - `func preflightGrants(ctx, s, acct, app, id string, canonical []string) error` — every read-only refusal for a whole batch (each address's key, domain record, app sender grant, the limit counted over the batch plus existing grants); shared by `GrantAddress` and Task 4's create.
  - `func addressesUseDomain(ctx, s, acct, app, domain string) (int, error)` — grants, reservations and releases on `domain`, from `ListSendersStrict`.

- [ ] **Step 1: Failing tests** (`addresses_test.go`):
  - `TestGrantCanonical`: `"Paul@KeyMail.example"` → `Grant.Addresses == ["paul@keymail.example"]`, key body `{"sender":"<id>"}`, `Reserving` empty.
  - `TestGrantTakenRefusedBeforeWrite`: A holds it; B's grant (any case) → `ErrAddressTaken` with **zero** writes by B's call (count on the store fake).
  - `TestGrantRefusalsBeforeWrite`: shared domain (`Apps: ["a","b"]`) → `ErrAddressDomainShared`; app sender not granted the domain → `ErrAddressDomainNotApp`; 51st → `ErrTooManyAddresses`; `Removing` → `ErrSenderRemoving`; each with zero writes.
  - `TestGateReleasedAfterRefusal`: through the production `ClaimMailStore` wrapper (the gate fakes the console's claim-mail tests use; find them with `grep -rln NewClaimMailStore internal/console/*_test.go`): grant to A, refused grant to B, then another gated mutation (grant a different address to B) succeeds.
  - `TestRevokeDeletesOnlyOwnKey`: revoke removes grant and key; a key naming another sender is never deleted.
  - `TestDomainChangesRefusedWhileAddressesUse`: app B's `EnsureDomain` of A's address domain, with a grant, only a `Reserving`, or only a `Releasing` → `ErrAddressesInUse`; A's `RemoveDomain` of it → `ErrAddressesInUse`; both with zero writes.
- [ ] **Step 2: The guard** (`addresses_guard_test.go`), `TestAddressReservationInvariant`: seeded `math/rand` (seed printed on failure), two senders, three addresses, random sequences of grant, revoke and recover, with a store wrapper failing the Nth write for every N. After each run: every address key's body names a sender whose record lists the address in `Grant.Addresses`, `Reserving` or `Releasing`, or the key is absent; no address in two records' `Grant.Addresses`; after `RecoverAddresses` on both, `Reserving` and `Releasing` are empty. (Task 4 adds removal to this guard.)
- [ ] **Step 3: Run** `go test ./internal/mail/ -run 'TestGrant|TestGate|TestRevoke|TestDomainChanges|TestAddressReservationInvariant' -count=1` — FAIL.
- [ ] **Step 4: Implement** decision 15 in `addresses.go`. Grant: recover (own call) → read record, domain record, app sender and the address key (read-only) → refuse if any check fails → CAS append to `Reserving` → create-only `Put` of the key (a conflict here, after the read-only check under the gate, is an inconsistency: return it as an error, which correctly retains the gate) → CAS move to `Grant.Addresses`. Revoke: recover → CAS move to `Releasing` → `Get` the key, `DeleteIfMatch` its etag only if it names this sender → CAS remove from `Releasing`. Recover: for each `Reserving` address, finish the grant if the key names this sender, else drop it from `Reserving`; for each `Releasing`, finish the revoke.
- [ ] **Step 5: Run** Step 3, then `go test ./internal/mail/ -count=1` — PASS.
- [ ] **Step 6: Boundary check.**
- [ ] **Step 7: Commit** `mail: address reservations with a stated invariant and guard`.
- [ ] **Step 8: Astra review** of the task diff (brief from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`; stopping rules); findings file beside this plan.

---

### Task 4: Instance sender lifecycle, per-instance mode, plan pause

**Implementer:** Opus. **Per-task review:** Astra (production storage and the mode switch).

**Files:**
- Create: `internal/mail/instancesender.go`, `internal/mail/perinstance.go`, `internal/console/planmail_instance.go`, tests `internal/mail/instancesender_test.go`, `internal/mail/perinstance_test.go`, `internal/console/planmail_instance_test.go`
- Modify (call sites only): `internal/mail/submission.go` (`claimUnserializedSwitchOff`: strict-inventory refusal before any write), `internal/mail/walk.go` (`claimUnserializedTeardown`: instance senders first), `internal/console/planmail.go` (one call at the top of the per-app loop, before `free`), `internal/mail/addresses_guard_test.go` (removal joins the guard)

**Interfaces:**
- Consumes: Tasks 2–3.
- Produces:
  - `func CreateInstanceSender(ctx, s, acct, app, host string, addresses []string, actor string, now time.Time) (*Sender, error)` — idempotent; requires only `Switched` app sender (spec decision 1), **not** per-instance mode, so a backend creates every sender before turning the mode on. Errors `ErrSubmissionOff`, `ErrSenderRemoving`, and every `preflightGrants` refusal. **Admission contract:** recovery of an existing record (if any) is its own admitted call; then one admitted call canonicalises every address, runs `preflightGrants` over the **whole batch** and the `Removing`/submission checks, all read-only, and only then writes (the record create, then each grant's reserve → key → grant). A refusal is therefore never returned after a write in that call.
  - `func SetInstanceSenderCap(ctx, s, acct, app, host string, dailyCap int, actor string, now time.Time) (*Sender, error)` — CAS on the instance sender's `Grant.DailyCap` alone (addresses, pending lists and pause preserved); operator-only through the pause door.
  - `func RemoveInstanceSender(ctx, s, acct, app, host string, now time.Time) error` — CAS `Removing` (if not set) → `RecoverAddresses` → `RevokeAddress` for every grant → strict check that `Grant.Addresses`, `Reserving` and `Releasing` are empty → `DeleteIfMatch` the record. Idempotent; absent record is success.
  - `func SetPerInstance(ctx, s, acct, app string, on bool, actor string, now time.Time) (*Sender, error)` — on: requires `Switched` and `Submission.AppUserReapedAt != nil` (`ErrAppUserNotReaped`); one CAS sets `PerInstance` and `Pause{Kind: PauseKindPerInstance, At: now}`. Off: `ListSendersStrict` must succeed and hold no instance sender (`ErrInstanceSendersExist`); one CAS clears both. Refusals before any write.
  - `func SetInstancesPause(ctx, s, acct, app string, p *mailwire.Pause) error` (nil clears).
  - `func HasInstanceSender(ctx, s, acct, app, host string) (bool, error)`.
  - Console: `func (s *Server) planPausePerInstanceApp(ctx context.Context, acct *Account, app string, kind string, now time.Time) (handled bool, err error)` — reads the app sender **first**; when `PerInstance`, writes `InstancesPause` (or leaves it if already the day's), audits, and returns `handled = true` so the loop skips sender enumeration for that app. The resume path clears it under `planMailSpent`.

- [ ] **Step 1: Failing tests:**
  - `TestCreateInstanceSenderIdempotentConcurrent`: two goroutines released by one channel create one host → one record, both return it, `ID == provision.InstanceID(host)`, `Scope == ScopeInstance`, `Host == host`.
  - `TestCreateRefusals`: submission off → `ErrSubmissionOff`; `Removing` → `ErrSenderRemoving`; per-instance off → allowed.
  - `TestCreateWithTakenAddressesReleasesGate` (production `ClaimMailStore` wrapper): a new sender whose only address is taken, and a new sender whose **second** address is taken, are each refused with zero writes (no record, no key); afterwards another gated mutation succeeds.
  - `TestSetInstanceSenderCap`: changes only that sender's cap; its addresses, pending lists and pause, the app sender and a sibling are byte-identical.
  - `TestRemoveFromEveryInterruptedState`: start removal from a sender left with (a) an address only in `Reserving` with its key written, (b) only in `Reserving` without a key, (c) in `Releasing` with the key, (d) in `Releasing` without it, and (e) with a failure injected at each of removal's own writes then re-run: afterwards no record and no address key.
  - Guard extension: `TestAddressReservationInvariant` adds `RemoveInstanceSender` to its random operations; the invariant also requires no key whose sender record is absent.
  - `TestSetPerInstance`: on is one Put setting both fields; refused before `AppUserReapedAt`; off refused with an instance sender and with an unreadable one (`ErrSenderInventory`); off clears both.
  - `TestSwitchOffRefusedWithInstanceSenders`: `ErrInstanceSendersExist`, and `ErrSenderInventory` when one is unreadable; zero writes.
  - `TestTeardownRemovesInstanceSenders`: no instance sender or address key remains; an unreadable instance sender fails teardown.
  - `TestResumeAppSenderRefusedPerInstance`: `ErrPerInstance` (regression).
  - `TestPlanPausePerInstanceApp` (console): an app put in per-instance mode by a real `mail.SetPerInstance`, with one instance sender whose key the store fake fails to read; the account reaches its plan limit → the app sender's `InstancesPause.Kind == PauseKindPlan`; **no** write to any instance sender; `resumePlanMail` with the allowance free clears it.
- [ ] **Step 2: Run** `go test ./internal/mail/ ./internal/console/ -run 'TestCreateInstanceSender|TestCreateRefusals|TestRemoveFromEveryInterruptedState|TestAddressReservationInvariant|TestSetPerInstance|TestSwitchOffRefused|TestTeardownRemovesInstanceSenders|TestResumeAppSender|TestPlanPausePerInstanceApp' -count=1` — FAIL.
- [ ] **Step 3: Implement** as the Interfaces say.
- [ ] **Step 4: Run** Step 2, then `go test ./internal/mail/ ./internal/console/ -count=1` — PASS.
- [ ] **Step 5: Boundary check.**
- [ ] **Step 6: Commit** `mail: instance sender lifecycle and per-instance mode`.
- [ ] **Step 7: Astra review** as in Task 3.

---

### Task 5: The mailer chooses the instance's sender

**Implementer:** Opus. **Per-task review:** Astra (security gate), with the census card.

**Files:**
- Modify: `internal/mailer/policy.go` (`admit`, `decision`, sender cache by id), `internal/mailer/ses.go` (tenant and tag from `decision`), `internal/mailsubmit/proto.go` (`CodeNoSender = "NO_SENDER"`)
- Create: `internal/mailer/policy_instance_test.go`

**Interfaces:**
- Consumes: Task 1; Task 4's `mail.SetPerInstance` (test-only, to produce the app sender's JSON).
- Produces: `decision` gains `senderID string` and `tenant string` (from the **app** sender: `mailwire.TenantName(acct)` when the app sender's `TenantARN != ""`); `func (m *Mailer) senderByID(ctx, acct, app, id string, now time.Time) (*mailwire.SenderView, error)`; rate and counter key `acct + "/" + app + "/" + senderID`; tag `mailwire.SenderTag(senderID)`.

- [ ] **Step 1: Failing tests** (existing harness, fake SES):
  - `TestAdmitPerInstanceChoosesRouteSender`: app sender per-instance (written by `mail.SetPerInstance` on a mem store); A granted `paul@x.example`; message from A as `"Paul" <PAUL@x.example>` is sent with tag `SenderTag(A)`, `TenantName` = account tenant, counter key `acct/app/<A>`.
  - `TestAdmitPerInstanceNoFallback`: host with no record, record `Host` ≠ stamp, `Removing`, empty `Scope` → 403 `NO_SENDER`, zero SES calls.
  - `TestAdmitInstanceFromRules`: `dana@x.example` → 403 `FROM_NOT_ALLOWED`; A as B's address → 403; domain record flipped to `pending` → 403 `FROM_NOT_ALLOWED`.
  - `TestAdmitInstancePauses`: instance sender paused → 429 `PAUSED`; app sender `InstancesPause` → 429 `PAUSED`; the app sender's per-instance pause is not read for an instance.
  - `TestAdmitRateAndCapPerInstance`: A exhausts its rate burst (`Burst` = 20) → 429 `RATE` for A while B sends; A at its cap → 429 `CAP_REACHED` while B sends.
  - `TestPreInstanceAdmitFailsClosed`: a test-local `admitPreInstance` performing today's steps 2–3 (read app sender, `EffectivePause`) on the JSON `SetPerInstance` wrote → 429 `PAUSED`.
  - Every existing `internal/mailer` test passes unchanged (app-sender path byte-for-byte as today).
- [ ] **Step 2: Run** `go test ./internal/mailer/ ./internal/mailsubmit/ -count=1` — new tests FAIL.
- [ ] **Step 3: Implement** spec §6 steps 2, 3, 5, 6, 7.
- [ ] **Step 4: Run** Step 2 — PASS.
- [ ] **Step 5: Boundary check** (claims for the mailer: "admit reads one more sender record by key under the existing read grant; no new read class").
- [ ] **Step 6: Commit** `mailer: per-instance senders chosen by the stamped route`.
- [ ] **Step 7: Astra review** of the diff and card (AGENTS.md "Getting a change approved"); record the verdict on #280.

---

### Task 6: Copy and CLI output, before any door or verb is built

**Implementer:** Sonnet (drafting); the session runs the reviews. **Per-task review:** the copy review is the gate.

**Files:**
- Create: `internal/console/mailinstance_copy.go` (one struct, `mailInstanceCopy`, every door message), `docs/superpowers/notes/instance-senders-cli-output.md` (the output mock)

- [ ] **Step 1: Draft** every door message (each 409 listed in Task 7, the 400 per `CanonicalAddress` error, the instance-delete refusal "remove its email sender first: carlos email instance rm --app <a> --host <h>", and the `domains rm`/`domains add` refusal naming how many instance addresses use the domain), the `mail` role's line in `carlos services` help (the three role lists in `services.go:37,175–176`), into `mailInstanceCopy` and the notes file, and mock in the notes file: `carlos email instance status` and the per-instance lines of `carlos email status`, in each state (sending, paused with kind, held by the app's plan pause, removing, pending addresses).
- [ ] **Step 2: UX pass** on the mock: state first (`sending` / `paused (cap)` / `held (plan)` / `removing`), then addresses, then today's sent and bounced; readable in about a dozen words; fix and re-mock.
- [ ] **Step 3: Copy review** with the `copy-review` skill over the struct, the mock and the `cli.md` prose Task 8 will add (drafted here in the notes file); apply edits verbatim.
- [ ] **Step 4: Boundary check** (normally nothing: copy struct is console-only).
- [ ] **Step 5: Commit** `email: instance sender copy and CLI output, reviewed`.

---

### Task 7: The `mail` role and the console doors

**Implementer:** Opus. **Per-task review:** Astra (a new role and doors).

**Files:**
- Modify: `internal/svcrole/svcrole.go` (`Mail Role = "mail"` in the catalogue, inside Admin's union, doc comment), `services.go` (the three role lists at `:37` and `:175–176`, with Task 6's approved wording), `internal/console/routedecls.go`, `internal/console/svcroutes_test.go`, `internal/console/apiinstances.go` (one call in `handleAPIInstanceDelete` after the shape check), `internal/console/apimail.go` (`handleAPIEmailPause`: optional `host` routing both pause and `daily_cap` to the instance sender via `SetSenderPausedIf`/`SetInstanceSenderCap`; `handleAPIEmailDomainRemove` and `handleAPIEmailDomainEnsure`: map `AddressesInUseError` to 409 with the count; `emailReply` sender entries: additive fields), `parity/parity.tsv`
- Create: `internal/console/apiinstancesender.go`, `internal/console/apiinstancesender_test.go`

**Interfaces:**
- Consumes: Tasks 2–4, 6 (`mailInstanceCopy`).
- Produces routes (`Kind: kindCLI`, `Allow: svcrole.Allow(svcrole.Mail)` unless stated):
  - `POST /api/cli/apps/{account}/{app}/instances/{host}/email` → `handleAPIInstanceSenderCreate`, body `{"addresses":[...]}`.
  - `GET …/instances/{host}/email` → `handleAPIInstanceSenderStatus`.
  - `DELETE …/instances/{host}/email` → `handleAPIInstanceSenderRemove`.
  - `PUT …/instances/{host}/email/addresses/{address}` → `handleAPIInstanceAddressGrant`; `DELETE` same path → `handleAPIInstanceAddressRevoke`.
  - `POST /api/cli/apps/{account}/{app}/email/per-instance` `{"on": bool}` → `handleAPIEmailPerInstance`, `Allow: svcrole.Allow(svcrole.Admin)`.
  - Reply type (console): `type apiInstanceSenderReply struct { Host string \`json:"host"\`; ID string \`json:"id"\`; Addresses []string \`json:"addresses"\`; Pending []string \`json:"pending,omitempty"\`; Removing *time.Time \`json:"removing,omitempty"\`; State string \`json:"state"\`; Pause *mailwire.Pause \`json:"pause,omitempty"\`; DailyCap int \`json:"daily_cap"\`; Counts map[string]int \`json:"counts"\` }` — `Counts` keys exactly the existing sender entries' (`sends`, `bounces`, `complaints`, `rejects`, `deliveries`); `State` is one of `sending`, `paused`, `held`, `removing` (`held` = the app sender's `InstancesPause`).
  - `emailReply`'s existing `senders` entries gain, for instance senders only, `addresses`, `pending`, `removing`, `state`, and `active = state == "sending"` (instance senders hold no credential, so today's `Provisioned != nil` rule would read every one as paused; the app-sender entry keeps today's `active`).
  - Status codes: 404 unknown account/app/instance (today's bytes); 400 bad address (copy per error); 409 for `ErrAddressTaken` (neutral copy), `ErrAddressDomainShared`, `ErrAddressDomainNotApp`, `ErrTooManyAddresses`, `ErrSenderRemoving`, `ErrSubmissionOff`, `ErrInstanceSendersExist`, `ErrAppUserNotReaped`, `ErrSenderInventory` (502, "could not read every sender — try again"); 409 on instance delete with a sender.

- [ ] **Step 1: Failing tests:**
  - `svcroutes_test.go`: `mail` reaches exactly the five instance-sender doors; `instance`, `operate`, `publish`, `deploy`, `service`, `usage` refused on them; Admin reaches them; `mail` refused on `email/pause`, `email/per-instance`, `email/events`, `email/credentials`, `email/submission` and every non-email door.
  - `TestInstanceSenderDoors`: create with `["Paul@x.example"]` → 200, `addresses: ["paul@x.example"]`, `state: "sending"`; `"pål@x.example"` → 400 with the not-ASCII copy; taken address → 409 neutral copy; remove → 200, status → 404.
  - `TestInstanceDeleteRefusedWithSender`: 409 with the copy; recreate at the host while `Removing` → 409 `ErrSenderRemoving` copy; after removal finishes, instance delete proceeds.
  - `TestMailWriteBudgetServicePrincipal`: a `mail` service principal is metered by `allowWrite` (`svcprincipal.go:855`), not the person budget.
  - `TestEmailPauseHost`: with `host`, pause-only, cap-only, and pause plus cap each change only that instance sender; the app sender and a sibling are byte-identical.
  - `TestDomainRemoveRefusedForInstanceAddresses`: `domains rm` of a domain with an instance grant, with only a reservation, and with only a release → 409 whose body names the count; `domains add` of that domain by another app → 409 likewise.
  - `TestServicesHelpNamesEveryRole` (root package, existing) passes with `mail` in the catalogue.
  - `TestEmailStatusInstanceEntries`: `GET …/email` keeps every top-level field; an unpaused instance sender's entry has `active: true`, `state: "sending"`; one held by `InstancesPause` has `state: "held"`, `active: false`.
  - `TestInstanceSenderWritesClassifyToApp`: every bucket write by create, grant, revoke and remove, captured through the production `ClaimMailStore` wrapper, classifies (`hostops.ClassifyMutation`) to exactly `{(account, app)}`.
- [ ] **Step 2: Run** `go test ./internal/console/ ./internal/svcrole/ -run 'Svc|Role|TestInstanceSender|TestInstanceDelete|TestMailWriteBudget|TestEmailPauseHost|TestEmailStatusInstance|TestDomainRemoveRefused|Classify' -count=1 && go test . -run TestServicesHelpNamesEveryRole -count=1` — FAIL.
- [ ] **Step 3: Implement.** Handlers: `apiAccountApp`; `provision.ValidHostShape(host)`; instance record required at create only; path addresses through `mailwire.CanonicalAddress` first; calls through `s.claimMailStore()`; the write budget chooses `allowWrite` for a service principal (`principalFrom(ctx)`), the person budget otherwise.
- [ ] **Step 4: Parity rows** for the six routes; `make parity-doc`.
- [ ] **Step 5: Run** Step 2, then `go test ./internal/console/ ./internal/svcrole/ -count=1` — PASS.
- [ ] **Step 6: Boundary check** (`internal/svcrole` and `services.go` are in census scope).
- [ ] **Step 7: Commit** `console: mail role and instance sender doors`.
- [ ] **Step 8: Astra review** as in Task 3.

---

### Task 8: CLI verbs and docs

**Implementer:** Sonnet. **Per-task review:** no.

**Files:**
- Create: `mail_instance_cli.go`, `mail_instance_cli_test.go`
- Modify: `mail_cli.go` (clireg nodes only: `instance` → `create|status|rm`, `addresses` → `add|rm`, `per-instance` → `on|off`; `--host` on `pause`/`resume`; usage text), `docs/site/cli.md`, `parity/parity.tsv`

**Interfaces:**
- Consumes: Task 7 routes and JSON; Task 6's approved output and prose.
- Produces: CLI wire types in `mail_instance_cli.go` — `apiInstanceSender` (decoding `apiInstanceSenderReply`'s JSON names exactly) and additive fields on `mail_cli.go`'s `apiEmailSender` (`Addresses`, `Pending`, `Removing`, `State`); `runEmailInstance{Create,Status,Rm}`, `runEmailAddresses{Add,Rm}`, `runEmailPerInstance(args []string, on bool)`, all `func(args []string) error`; `printInstanceSender(w io.Writer, s apiInstanceSender)`. `carlos email status` renders an instance sender's line from `State` (falling back to today's `Active` rendering when `State` is empty, for an older console).

- [ ] **Step 1: Failing tests:** golden output of `printInstanceSender` and of `carlos email status` per state, exactly Task 6's approved mock; an end-to-end test from an `httptest` console reply through `runEmailStatus`'s printer (an unpaused instance sender prints `sending`, not paused); flag parsing (`--app`, `--host` required; address required for `addresses add|rm`); a 409 prints the door's message and returns an error; `internal/docsite` and parity tests fail before the headings exist.
- [ ] **Step 2: Run** `go test . ./internal/docsite/ -run 'Instance|Addresses|PerInstance|EmailStatus|Docsite|Parity' -count=1` — FAIL.
- [ ] **Step 3: Implement** the verbs; add `docs/site/cli.md` headings for `carlos email instance`, `carlos email addresses`, `carlos email per-instance`, and `--host` on `pause`/`resume`, with Task 6's approved prose and one fenced example each.
- [ ] **Step 4: Boundary check.**
- [ ] **Step 5: Run** Step 2 and `make parity-doc && git diff --exit-code parity/` — PASS.
- [ ] **Step 6: Commit** `carlos email: instance, addresses and per-instance verbs`.

---

### Task 9: Gate, whole-branch review, land, roll, verify

**Implementer:** the session (Opus). **Review:** Astra, whole branch.

- [ ] **Step 1: Full local gate** once: `go build ./... && go vet ./... && make test && gofmt -l . && make staticcheck && make code-health && make race` — clean.
- [ ] **Step 2: Final census card.** `make census-card` shows nothing beyond the proposal; if it does, re-run `make census-propose` with the claims file; commit.
- [ ] **Step 3: Push**; `amadan ci status carlos/platform -branch <branch>` exits 0.
- [ ] **Step 4: Whole-branch Astra review**, including the final census card (template; stopping rules); record the census verdict on #280.
- [ ] **Step 5: Land** with `amadan branch merge carlos/platform <branch> -squash -expect <tip> -message "…"`; read `main`'s CI.
- [ ] **Step 6: Roll** console and agents by the routine roll (AGENTS.md "Deploy reality"); confirm the boxes hosting the verification app run the new mailer.
- [ ] **Step 7: Ask Paul for scoped approval** of the live check, stating: deployment and account, region, the verified domain used, sends to the SES mailbox simulator only, the throwaway app's lifetime (from preparation to teardown, at least seven days because per-instance mode needs the app-level user reaped: `internal/mail/sweep.go:90–109`), and cleanup. Preparation once approved: create the app, `submission on`, run its daily sends through submission until the reap.
- [ ] **Step 8: Verify** after the reap: `per-instance on`; `instance create` for hosts A and B with one address each; from A as A's address (delivered to the simulator), as B's (`403 FROM_NOT_ALLOWED`), from a host with no sender (`403 NO_SENDER`); `carlos email status` shows one `sending` line per instance with its count. Tear the app down; record the transcript on the branch; reply on #148; update the spec's status line.

---

## Appendix A — plan review round 1 (Astra, `a3463409a`)

| Finding | Answer |
|---|---|
| P1-1 a refusal after a write retains the claim gate | Global Constraints "Claim gate"; Task 3: refusals read-only before any write, recovery its own admitted call; `TestGrantTakenRefusedBeforeWrite`, `TestGateReleasedAfterRefusal` |
| P1-2 plan-pause branch unreachable behind the pause predicate | Task 4 `planPausePerInstanceApp` runs first in the per-app loop; test uses a real `SetPerInstance` and an unreadable instance sender |
| P1-3 removal recovers after its release pass | Task 4 `RemoveInstanceSender`: recover → revoke all → strict empty check → delete; revoke and recover allowed while `Removing`; `TestRemoveFromEveryInterruptedState`; removal joins the guard |
| P1-4 canonicalisation order and invalid fixtures | Task 1: lowercase before the domain rule; fixtures use `x.example`; single-label is its own refusal (`ErrAddressDomain`) |
| P1-5 census card stale before the final gate | Global Constraints "Census": Tasks 1, 5, 8 each re-propose; Task 9 Step 2 final card, reviewed in Step 4 |
| P2-6 response and CLI types | Task 7 `apiInstanceSenderReply` and additive sender-entry fields with `state`/`active`; Task 8 CLI decoding types and the end-to-end status test |
| P2-7 isolation guards lacking cases | Task 2 `TestEventsChargeOnlyTheTaggedInstance`; Task 1 pending addresses not sendable; Task 4 submission-off strict inventory; Task 5 rate isolation; Task 4 guard includes removal |
| P2-8 UX and copy after build | New Task 6 before the doors and the CLI |
| P2-9 verification needs a reaped app and scoped approval | Task 9 Steps 7–8 |

## Appendix B — plan review round 2 (Astra, `f909e67e4`)

| Finding | Answer |
|---|---|
| P1-1 adding `mail` breaks `TestServicesHelpNamesEveryRole` | Task 6 drafts the `services.go` role-list wording; Task 7 changes `services.go` and runs the test |
| P1-2 census fails at Task 7's tip (census family, second round: **rule 2**) | No more per-task enumeration: Global Constraints "Census" states the invariant and puts one boundary check at the end of every task |
| P2-3 create-with-addresses admission contract | Task 3 `preflightGrants` over the whole batch; Task 4 create's admission contract; `TestCreateWithTakenAddressesReleasesGate` |
| P2-4 `domains rm` refusal never reaches its HTTP contract | `AddressesInUseError{Domain, Count}`; Task 6 copy; Task 7 maps it to 409 in `domains rm` and `domains add`; `TestDomainRemoveRefusedForInstanceAddresses` |
| P2-5 instance cap changes unspecified | Task 4 `SetInstanceSenderCap`; Task 7 routes `host` + `daily_cap`; `TestSetInstanceSenderCap`, `TestEmailPauseHost` |
