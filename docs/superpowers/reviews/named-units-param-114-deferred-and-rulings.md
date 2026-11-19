| T4 -> T5 | status.NamedUnitsStatus.Units; writeNamedUnitsStatus | T4 says "keeps the result for Task 5 to complete and write" — T4 alone never writes the record. Ruling below. |
| T5 self | "exactly once per declared host per pass that reaches planning" — declared host with no registry row? | Ruling below |
Rulings:
- Ruling: T4 wires the single writeNamedUnitsStatus(st) call in runAdoptUnderRootRelease right after the SyncUnits block (before the configOnly return), Units empty; T5 only fills st.Units via the Outcome hook and owns TestAdoptWritesNamedUnitsStatusOnce. run() itself never writes. — keeps "one write per pass" from the plan and makes T4 deliver a visible record on its own — if wrong, a moved line.
- Ruling: T5 Outcome covers declared hosts that have a stamped registry row reaching planning; a declared host with no row gets no Outcome (the record's declaration list is the file itself). — matches "reaches planning" — if wrong, show lacks a line for undeployed hosts; cheap to add later.
- Ruling: start Task 1 while R2 runs — Task 1 is untouched by R1 and R2 is scoped to the R1 fixes — if R2 changes Task 1, one fix round.
- Astra plan R2: all R1 closed; 1 new P1 (guard helper) fixed as proposed in the plan. Ruling: no R3 — the fix is Astra's own smallest fix, mechanical; Task 2 review + final branch review verify it — if wrong, caught at branch review (round-limit memory: max three).
- Ruling: Task 4 refactors consoleGuardHost to derive the host from the marker itself (marker bytes == <opt>/live/<host>, release.LiveLink; Dir must equal the live dir, base must be ValidHostShape, guardNames must hold) and drops the candidates param and InstallNamedUnits' unlocked current-file read; adds an oversized-marker test. — the hold (Astra R1 #2) needs the guarded host even when no file names it; candidate matching cannot find it — if wrong, one helper revert.
- Ruling: Task 4's fetch path runs validateForInstall + checkGuardRule under the lock (reviewer note) since it calls installNamedUnitsLocked directly.
- Ruling: accept 8th outcome "failed" (lock/write failure after all checks) — none of the seven fit; Tasks 6/7 must render it — cost if wrong: one string.
- Ruling: unreadable current file → held (fail-safe); marker naming no valid live host refuses installs (fail-closed, ruling 1) — both prefer refusal over acting on untrusted state — cost: such a box needs a local fix before remote declarations work.
- Ruling: accept implementer's reading of "history pending" from recovery code (failed/recovering-unverified and independent settled attempts not in use) — the code is the authority over the plan's paraphrase — branch review (Astra) to re-check.
- Ruling (Task 4 Imp 1): follow the plan — skip only when resolveFleetIdentity returns nil error; an invalid CARLOS_FLEET proceeds and its AccessDenied/unreadable shows in the record — the spec prefers visible failure over a misleading skip — cost if wrong: a few denied SSM reads on a misconfigured box.
- Task 4: minor (deferred): no test of production namedUnitsSkipReason
- Task 4: minor (deferred): no test for unreadable-current-file → held, nor for `failed` outcomes
- Task 4: minor (deferred): nothing pins guardHost read under the lock (fetch + InstallNamedUnits)
- Task 4: minor (deferred): productionDeclarationBindingInUse wiring untested
- Task 4: minor (deferred): legacy (non-census) boxes could hold forever on history-linked journals
- Task 4: minor (deferred): installed log line prints DefaultNamedUnitsPath not f.dst
- Task 4: minor (deferred): IMDS probe up to 2s per pass off EC2
- Task 4: minor (deferred): local `named-units install` verb has no rollback hold (pre-existing behaviour)
- Ruling (T5 concerns 1,2,4): non-success failures → refused; uncleared pending marker after a good restart → delivered; early stop → rows not yet refused get refused with the stop text, rowless stay no-route — all consistent with "final state" semantics — cost if wrong: a label.
- Ruling (T5 concern 3): new reason "no config is set for <acct>/<app>…" goes to Task 8 copy review.
- Ruling (T5 concern 5): source-order proof for restart-only accepted (precedent registryowner_test) — cost: a refactor could slip; final review watches.
- Ruling (T5 ⚠️): never-configured app → refused with new reason (copy review in T8); declared host whose only row is unstamped → refused with the printed declared-host refusal, not no-route — the pass prints a refusal for it, so the record should match — cost: a label.
- Task 5: minor (deferred): host-write error exit (sync.go:391) untested; apply-phase failure outcomes untested; no stdout-equality test with/without hook; commitHost test-only; second record can't say why Units is empty; source-order test end-of-func search brittle
- Task 6: minor (deferred): rootstate-backed probe test skips as non-root; JSON null decodes to empty non-nil record (treat Outcome=="" as nil?); absent-store assertion in decode-named test
- Ruling (T7 builder's calls 1-4): accepted — placement avoids an import cycle; heartbeat_at serves the spec's "heartbeat age" line.
- Task 7: minor (deferred): unknown subverb message doesn't name the word; install -h exits 1 vs put/show 0; version reset (ahead) not detected; first row match only; route section of cli.md lacks pointer to parameter
- Task 8 copy: Luna pass (delegated per Paul's standing rule), 8 of 61 changed, no flags. Ruling: NU-D02 Luna text "…on that path; root does not." reverses meaning (it says root lacks the permission); applied as "…on that path. You do not need root." — fact correction, not a style choice — told Paul.
