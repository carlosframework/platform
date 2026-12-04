# Astra findings, interactive passkey gate spec, round 4 (rev-4 diff)

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-R4.md, commit a16be8f89. Final answer verbatim below.

| Round-3 finding | Disposition |
|---|---|
| Astra P1-1 — trash/restore removes restrictions | **Resolved:** trash preserves policy and cancels approvals. |
| Astra P2-1 — command claim exceeds what executes | **Resolved:** approval authorizes the console selector; channel command is informational. |
| Astra P2-2 — approval creation races app removal | **Partly:** locking and revalidation address the race, but the referenced identity is not durable; P2-1 below. |
| Astra P2-3 — reset write ordering | **Resolved:** the reset commits before the bucket write. |
| Astra P2-4 — one cookie breaks two tabs | **Resolved:** separate attempt cookies retain browser correlation. |
| Fable P2-1 — reset misses other off/on routes | **Resolved:** both PUT values reset policy; applying passkey-off requires interactive on. |
| Fable P2-2 — ordinary gestures absent from spent index | **Resolved:** every verified Keymail callback records its gesture; bound approvals require first insertion. |
| Fable P2-3 — two-tab guard cannot pass | **Resolved:** independent cookies and tests in both callback orders. |
| Fable P2-4 — trash treated as purge | **Resolved:** trash retains policy; purge and linked deletion remove it. |

Reviewed only the rev-4 diff at `a16be8f89a1d`. Every reference below was verified through `git show` at that commit. “Spec” means `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`.

No P1 findings.

1. **P2-1 — §6.1: distinguish the durable app lifetime from the name-lock incarnation.**

   **Problem and evidence:** Spec:171–177 directs approvals to store the identity used by `apppolicy_names.go`. That identity is `AppIncarnation{createdAt, freed}` (`internal/console/apppolicy_names.go:109–124`); its `freed` counter lives in memory explicitly because existing requests end on restart (`:26–28`). Settings approvals, however, survive console restarts (Spec:439–443).

   **Failure scenario:** purge and recreate a name, leaving its counter at 1. Create a settings approval for the replacement app, then restart the console before approval. Persisting the referenced incarnation makes the unchanged app compare unequal because its counter is now 0. The otherwise valid settings approval is refused.

   **Fix:** explicitly persist and transactionally compare `apps.lifetime`. Keep the name lock for serialization. The durable identifier already exists and is minted on every insertion (`internal/console/lifetimes_store.go:476–494`) and retained when reopening the store (`:502–504`). Add a restart test with a pending settings approval after name reuse, alongside the purge/recreate race test.

   **Fault family:** pending authority belongs to a durable app lifetime, not a process-local name counter.

2. **P2-2 — §§6.2–6.3: resetting every interactive PUT contradicts the CLI’s policy-first ordering.**

   **Problem and evidence:** the new rule resets `passkey_off` on every `interactive` PUT, including `true` when already enabled (Spec:207–213). The unchanged combined-flags contract sends policy first, then interactive (Spec:246–250). The current CLI likewise performs its interactive request last (`apps_updates.go:136–147`).

   **Failure scenario:** on an already-enabled app, an owner runs `--interactive on --interactive-passkey off`. The policy request receives the required passkey approval and disables the gate. The subsequent `interactive: true` request immediately enables the gate again. Both calls succeed, but the requested final policy is undone.

   **Fix:** specify interactive-on first, followed by the policy request and any required approval, consistent with Spec:220–221. Explicitly refuse incompatible combined flags before making requests. Test the final policy for combined enable/opt-out on both initially enabled and disabled apps.

   **Fault family:** a combined settings command must leave the requested, approved effective policy.

No P3 findings. No files changed, subagents spawned, or tests run. Apply these P2 corrections without reopening the review, subject to the brief’s required checks on resulting security changes.

**READY AFTER FIXES**