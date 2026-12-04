# Astra findings, interactive passkey gate spec, round 3

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-R3.md, spec commit c6632b6ed. Final answer verbatim below.

| Round-2 finding | Disposition |
|---|---|
| Astra P1-1 — callback rebound to another approval | **Resolved:** the server-side attempt binds the verifier, session, action and approval stage. |
| Astra P2-1 — approved command differs from execution | **Partly:** re-resolution detects channel changes, but does not establish the serving command. Carried as P2-1. |
| Astra P2-2 — invented fallback start time | **Resolved:** fallback leaves `Started` unknown and records attachment separately. |
| Astra P2-3 — app lifetime handling | **Partly:** existing approvals are cancelled, but creation racing lifecycle changes remains unspecified. Carried as P2-2. |
| Astra P2-4 — mixed changes across two stores | **Resolved:** mixed requests are refused and CLI operations are ordered. |
| Fable P2-1 — re-enabling restores passkey-off | **Partly:** the reset is required, but its failure-safe ordering is missing. Carried as P2-3. |
| Fable P2-2 — duplicate Keymail gesture | **Resolved:** the unique spent-gesture insertion prevents reuse across approval stages. |
| Fable P2-3 — stale console command | **Partly:** same remaining issue as Astra P2-1; carried as P2-1. |
| Fable P2-4 — rename and move lose policy | **Resolved:** both transactions must carry policy, including rollback. |
| Fable P2-5 — invalid settings at approval time | **Resolved:** combinations are revalidated transactionally; settings approvals are capped. |
| Fable P2-6 — reader/deadline handover | **Resolved:** one reader survives through approval, pickup and splice, refreshing its deadline. |
| Fable P2-7 — dead-boot approvals consume the cap | **Resolved:** session rows from other boots are cancelled and excluded. |

Reviewed commit `c6632b6ed47e47dae3cbcea94f958adeca95c237`, round 3 of 3.

1. **P1-1 — §6.1: trash and restore remove restrictions without approving a loosening.**

   **Problem and evidence:** [spec:159](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:159) requires deleting the policy on **trash**, although trash preserves the app for restoration. `TrashAppRow` marks the existing row deleted; restore clears that marker ([store.go:2280](/home/paulca/.cache/platform-passkey-gate/internal/console/store.go:2280), [tempstore.go:182](/home/paulca/.cache/platform-passkey-gate/internal/console/tempstore.go:182)). The CLI trash door explicitly requires ownership without a passkey ([apicli.go:1730](/home/paulca/.cache/platform-passkey-gate/internal/console/apicli.go:1730)); restore also requires no gesture ([apicli.go:1885](/home/paulca/.cache/platform-passkey-gate/internal/console/apicli.go:1885)).

   **Failure scenario:** an app not marked production has second-owner approval and a 30-minute limit. An owner CLI credential trashes and restores it. Its missing policy now means owner approval off and no app limit. Neither loosening received the approval required by §6.3. The requester’s passkey remains required, but the second-owner requirement has disappeared.

   **Fix:** retain policy through trash and restore; cancel pending approvals on trash. Delete policy only when the app lifetime actually ends. Add a CLI trash/restore test preserving both restrictions.

   **Fault family:** CLI possession must not loosen policy without presence. This is a newly identified bypass, separate from the previously reported rename/move omission.

2. **P2-1 — §§7.2, 9.15: the command discrepancy is broader than the disclosed deployment window.**

   **Problem and evidence:** the spec limits the residual to deployment between admission and attachment ([spec:363](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:363)). But `resolveConsole` reads the **channel pointer’s manifest** ([apiinteractive.go:393](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractive.go:393)); the box executes against its **serving generation**, explicitly including held updates and fallback situations ([cmd.go:912](/home/paulca/.cache/platform-passkey-gate/internal/activator/cmd.go:912)).

   **Failure scenario:** before the request begins, the channel names release X while the instance still serves Y. Both console resolutions return X, so comparison succeeds. The approver sees X’s command, but the box runs Y’s console process. No deployment during approval or attachment is necessary.

   **Fix:** for the no-box-change design, explicitly authorize the dynamic console-process selector and label any displayed channel command as informational. Remove the exact-command implication and describe pre-existing serving/channel divergence. Exact binding requires launch-side validation.

   **Fault family:** execution must match the approved request. **Carried at P2 from Astra P2-1 and Fable P2-3.**

3. **P2-2 — §6.1: cancellation does not cover approval creation racing app removal.**

   **Problem and evidence:** lifecycle transactions cancel approvals already present ([spec:159](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:159)), but the approval schema identifies the app only by account and name ([spec:386](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:386)). The existing API existence check happens before the handler’s writes ([apicli.go:95](/home/paulca/.cache/platform-passkey-gate/internal/console/apicli.go:95)). The repository already has an explicit mechanism for detecting a name changing apps between those steps ([apppolicy_names.go:13](/home/paulca/.cache/platform-passkey-gate/internal/console/apppolicy_names.go:13)).

   **Failure scenario:** a settings PUT resolves app A, then pauses. A is purged and its name reused; cancellation finds no approval yet. The PUT resumes and inserts its name-bound approval. The later approval can change the replacement app’s policy.

   **Fix:** capture the app lifetime when resolving the request, persist it on settings approvals, and validate it transactionally at creation and application. Serialize policy creation with lifecycle changes using the existing name-lock convention. Test a delayed insertion across purge/recreate.

   **Fault family:** pending authority belongs to an app lifetime, not a reusable name. **Carried at P2 from Astra P2-3.**

4. **P2-3 — §6.2: the reset needs an explicit failure-safe write order.**

   **Problem and evidence:** [spec:185](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:185) says the same request clears `passkey_off`, but does not order that database write against the bucket mutation. Today the handler calls `SetInteractive` and returns immediately on error ([apiinteractivesetting.go:59](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractivesetting.go:59)); the bucket write is independent ([interactive.go:61](/home/paulca/.cache/platform-passkey-gate/internal/appconfig/interactive.go:61)).

   **Failure scenario:** implementation follows the existing handler and resets policy after `SetInteractive(false)`. The bucket write lands but its response is lost, or the console stops before the reset. Interactive is off while `passkey_off` remains true. A later owner-credential-only enable restores ungated access.

   **Fix:** durably clear `passkey_off` before attempting the bucket write, under per-app serialization shared with policy changes. A failed bucket write must leave the stricter policy in place and report the partial result. Test lost responses and interruption between writes.

   **Fault family:** CLI possession must not bypass presence through an off/on cycle. **Carried at P2 from Fable P2-1; this completes ruling B’s implementation contract.**

5. **P2-4 — §7.4.1: one shared cookie cannot support the stated two-tab behavior.**

   **Problem and evidence:** starting each attempt overwrites the cookie with its state, and callbacks must match that cookie ([spec:500](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:500)). The existing cookie has one name and path `/`, shared across tabs ([stepup.go:87](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:87), [server.go:3018](/home/paulca/.cache/platform-passkey-gate/internal/console/server.go:3018)).

   **Failure scenario:** tab A starts attempt A; tab B starts B and overwrites the cookie. A’s valid callback fails the state comparison. Preserving today’s unconditional cookie clearing also removes B’s cookie ([stepup.go:431](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:431)). Both confirmations can fail despite the required two-tab guard test.

   **Fix:** specify bounded per-attempt cookie correlation, or explicitly refuse a second outstanding attempt before redirecting it. Test with one shared browser cookie jar and both callback orders. Keep the server-side action binding unchanged.

   **Fault family:** independent confirmation attempts must not invalidate each other accidentally.

The sole P1 is policy deletion during a reversible lifecycle operation. Refusing trash for apps with these restrictions would remove that bypass; cutting owner approval and app limits would also remove it, at substantial feature cost. Preserving policy through trash is the recommended correction. This is round 3; no fourth review is implied.

No files changed, subagents spawned, or tests run. The checkout advanced during review, but its only additional change was a draft implementation-plan file; the reviewed sources remained identical to the requested commit.

**NOT READY**