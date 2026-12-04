Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-BRANCH.md, tip 90d980878. Round 1. Final answer verbatim below.

No new P1 findings within the brief’s scope.

1. **P2 — Ctrl-C can report cancellation after the policy was loosened.** [apps_swap.go:550](/home/paulca/.cache/platform-passkey-gate/apps_swap.go:550) discards the DELETE response body, and [line 670](/home/paulca/.cache/platform-passkey-gate/apps_swap.go:670) unconditionally prints “cancelled. nothing changed.”

   **Failure:** Approve `--interactive-passkey off` on a phone, then press Ctrl-C before the next CLI poll. The server returns `approved` with the applied policy ([apiinteractivesetting.go:563](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractivesetting.go:563)), but the CLI claims nothing changed. A failed cancellation also produces that claim.

   **Fix:** Decode the cancellation response and report its actual state. Show the resulting policy when already approved; report uncertainty when cancellation cannot be confirmed. Test approval before cancellation and a failed DELETE.

   **Invariant / fault family:** Cancellation output must distinguish cancelled, already applied, and unknown outcomes.

2. **P2 — Background expiry omits the approval’s activity event.** [sessionapprovals.go:604](/home/paulca/.cache/platform-passkey-gate/internal/console/sessionapprovals.go:604) expires rows without recording an event or marking them for audit. The deferred audit handles only cancellations. The door records expiry only when it performs the transition itself ([apiinteractiveapproval.go:342](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractiveapproval.go:342)).

   **Failure:** The sweep—or creation of another approval—expires a waiting session’s row first. Its door then returns `approval-expired`, but no `interactive-approval-expired` activity exists. Settings approvals likewise expire without that event.

   **Fix:** Record expiry durably through a shared transition/audit mechanism. Test sweep-first and creation-first expiry, requiring exactly one event even after the door observes the result.

   **Invariant / fault family:** Every approval expiry has the activity trail required by §8.

Reviewed commit `90d980878ee6eea4350721d642e169784b9a9493`. Targeted Go tests could not start because the read-only sandbox blocked build-directory creation. No files changed. The known Task 7 blocker remains excluded as instructed.

READY AFTER FIXES