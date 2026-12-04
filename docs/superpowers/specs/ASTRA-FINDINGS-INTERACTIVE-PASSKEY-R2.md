# Astra findings, interactive passkey gate spec, round 2

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-R2.md, spec commit 5916a7f56. Final answer verbatim below.

Reviewed `5916a7f566119360f7ad43d1001b040e14ef81a4`, round 2 of 3. No files changed, subagents spawned, or tests run.

| Round-one finding | Disposition |
|---|---|
| Astra P1-1 — owner credential disables protection | **Resolved:** loosening now requires an owner’s approval; the shared gesture-binding defect is below. |
| Astra P1-2 — concurrent gesture spending | **Resolved:** single-use parked-action redemption replaces the shared timestamp check. |
| Astra P1-3 — gesture predates request | **Partly:** clock comparison is removed, but a callback can be rebound to a later request. Carried as P1-1 below. |
| Astra P1-4 — authority expires during wait | **Resolved:** §7.2 requires current credential, membership, policy and instance checks. |
| Astra P1-5 — old manifest writers remove restrictions | **Resolved:** policy moves to the console database. |
| Astra P1-6 — incorrect consume state | **Resolved:** the gated flow consistently consumes `ready`. |
| Astra P2-7 — incompatible settings | **Resolved:** §6.2 defines combinations and independent limit enforcement. |
| Astra P2-8 — limit message and accounting | **Partly:** wording and normal termination improve; fallback timestamps remain inaccurate. Carried as P2-2. |
| Fable P1-1 — gesture not bound to approval | **Partly:** replay is single-use, but its selected action remains substitutable. Carried as P1-1. |
| Fable P1-2 — owner credential disables gate | **Resolved:** loosening requires approval, subject to P1-1. |
| Fable P2-1 — stale door state | **Partly:** authority is rechecked, but the approved console command remains unbound to execution. Carried as P2-1. |
| Fable P2-2 — no waiting read deadline | **Resolved:** §7.2 specifies refreshed `KeepaliveLost` deadlines. |
| Fable P2-3 — old writers lose policy | **Resolved:** legacy manifest writes cannot overwrite the new table. |
| Fable P2-4 — limit audit and message | **Partly:** fallback accounting remains wrong. Carried as P2-2. |
| Fable P2-5 — unbounded pending approvals | **Resolved:** §7.2 specifies per-requester caps. |
| Fable P2-6 — non-interactive run remains open | **Resolved:** the limitation is explicit in the threat model and release notes. |

1. **P1-1 — §7.4: replay does not bind the gesture to the parked approval.**

   The spec relies on the existing stash-and-redirect mechanism to establish causality ([spec:386](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:386)). That mechanism puts `state.verifier.pendingToken` in a cookie ([stepup.go:348](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:348)), without signing it ([server.go:3018](/home/paulca/.cache/platform-passkey-gate/internal/console/server.go:3018)). The callback takes the verifier and pending token independently from that cookie ([stepup.go:439](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:439)), exchanges the code, then redeems whichever pending token was supplied ([stepup.go:503](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:503)).

   **Failure scenario:** a client controlling its cookie jar completes a gesture for action A but holds its callback. It then creates session approval B and parks B’s POST. It submits A’s callback with `stateA.verifierA.pendingB`. The code exchange succeeds for A; B’s stash passes the same-session check; `resume` sets the replay flag. B is approved despite having been requested after the gesture. Neither single-use redemption nor the Keymail-method check prevents this.

   **Fix:** bind the OAuth state, PKCE verifier, browser session, pending action and approval stage in an immutable server-side attempt. Redeem that attempt once and derive the replay target from it. Test swapped pending tokens, callbacks from unrelated actions, and two tabs.

   **Fault family:** presence must be bound to the exact action and occur after its request. **Repeated from Astra P1-3 and Fable P1-1.**

2. **P2-1 — §§7.2, 9.3: the approved command is not the command enforced at launch.**

   Resolution happens before the wait; the later checks do not compare the resolved command or release ([spec:258](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:258), [spec:283](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:283)). Existing code explicitly uses the resolved command only for checking and audit ([apiinteractive.go:382](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractive.go:382)). The box receives `Process: "console"` ([interactivehub.go:648](/home/paulca/.cache/platform-passkey-gate/internal/console/interactivehub.go:648)) and launches against its serving generation ([cmd.go:912](/home/paulca/.cache/platform-passkey-gate/internal/activator/cmd.go:912)).

   **Failure scenario:** the page describes command X. A deployment changes the serving console process to Y during approval. Incarnation remains unchanged, so the specified rechecks pass and Y runs. Re-reading the channel alone would still leave a launch-time race.

   **Fix:** decide whether approval authorizes an exact command/release or the dynamic `console` selector. Exact binding needs launch-side validation while preserving declared-process environment semantics; selector approval needs matching page wording and narrower security claims. The current exact-command claim and “no box change” cannot both stand.

   **Fault family:** execution must match the approved request. **Carried at P2 from Fable P2-1; the stale-resolution family has repeated.**

3. **P2-2 — §7.6: the fallback invents a process start time.**

   The spec sets fallback `Started` to attach time ([spec:424](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:424)). Actual startup happens later: the box checks eligibility and calls `RunCmd`, then records `Started` only after successful launch ([host/interactive.go:640](/home/paulca/.cache/platform-passkey-gate/internal/host/interactive.go:640), [host/interactive.go:708](/home/paulca/.cache/platform-passkey-gate/internal/host/interactive.go:708)).

   **Failure scenario:** startup is delayed or fails, and the box’s End is unavailable. The fallback reports execution since attach, potentially reporting a duration for a process that never started.

   **Fix:** record attachment separately. Preserve the box’s actual start timestamp when available; otherwise report start and execution duration as unknown. Do not substitute attachment into `Started`.

   **Fault family:** audit timestamps must describe observed execution. **Repeated from Astra P2-8 and Fable P2-4.**

4. **P2-3 — §§6.1, 7.3: app lifecycle handling covers policy deletion but not pending authority.**

   The spec deletes the policy on purge, but approvals identify the app only by account and name ([spec:155](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:155), [spec:319](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:319)). Purge frees that name for reuse ([store.go:2299](/home/paulca/.cache/platform-passkey-gate/internal/console/store.go:2299)). Existing rename and account-move operations also explicitly move selected database records; new tables do not follow automatically ([store.go:2681](/home/paulca/.cache/platform-passkey-gate/internal/console/store.go:2681), [store.go:2808](/home/paulca/.cache/platform-passkey-gate/internal/console/store.go:2808)).

   **Failure scenario:** a setting approval survives purge, the name is recreated, and the old approval writes a policy onto the new app. Separately, moving an app leaves its new policy table behind unless implementation adds handling, losing owner approval and limits at the destination.

   **Fix:** bind approvals to the existing app lifetime and cancel them transactionally on purge. Specify policy preservation—or an explicit refusal—for rename and account move, including rollback paths.

   **Fault family:** policy and pending authority belong to an app lifetime, not a reusable name. **New finding.**

5. **P2-4 — §6.3: mixed settings span two stores, so the promised transaction is undefined.**

   The body allows `interactive` alongside the new policy fields, while promising application with the approval transition in one transaction ([spec:188](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:188)). But `interactive` stays in bucket configuration ([spec:159](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:159)); its handler calls the external configuration writer ([apiinteractivesetting.go:59](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractivesetting.go:59)).

   **Failure scenario:** approving `{interactive: true, passkey: false}` commits one store and fails on the other. The approval is consumed with only part of its exact change applied, or an external change survives a rolled-back approval transaction.

   **Fix:** for this slice, reject requests combining `interactive` with new policy fields and have the CLI perform explicitly ordered operations. Alternatively, specify durable recovery and truthful partial-result semantics.

   **Fault family:** consuming approval must correspond to applying its authorized change. **New finding.**

The repeated gesture-binding family triggers stopping rule 2. Before another fix, choose between refusing the affected flow, cutting it from this slice, or enforcing the binding in one place with adversarial tests. I recommend the third: a server-side, single-use step-up attempt bound to one approval stage.

**NOT READY**