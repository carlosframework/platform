Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-TASK56.md, commits dc6722e42 9be761ccb. Round 1. Final answer verbatim below.

1. **P1 — Outcome-page fallback bypasses who-sees-what.** At `9be761ccb`, [sessionapprove.go:145](/home/paulca/.cache/platform-passkey-gate/internal/console/sessionapprove.go:145) accepts the requester without checking membership. GET invokes this after `approvalStage` refuses access, and `decidedApprovalByCode` also accepts live rows. POST uses the same fallback at line 388.

   **Failure:** Remove a requester’s membership while their request is pending. GET and POST still return its app, instance and state instead of the wrong-code response, without spending the miss budget. Separately, any current owner can see a `ready` session after requester approval—even when no owner stage occurred and that owner never participated.

   **Fix:** Keep live-row authorization separate from historical outcome access. Never fall through to historical access for a live row rejected by who-sees-what; restrict decided-row access to the permitted parties. Add byte-equality and budget tests for removed requesters, demoted settings requesters and uninvolved owners.

   **Invariant:** Unauthorized viewers receive the wrong-code answer and spend the same budget.

2. **P2 — Bucket errors are reported as proof that interactive stayed unchanged.** At `dc6722e42`, [apiinteractivesetting.go:164](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractivesetting.go:164) selects [interactivecopy.go:34](/home/paulca/.cache/platform-passkey-gate/internal/console/interactivecopy.go:34), which states “interactive sessions were not changed.”

   **Failure:** The bucket accepts the write, but its response is lost or times out. The database reset is durable, yet the response falsely claims the interactive write did not happen. The reset audit also describes interactive as having turned on/off before its write succeeds.

   **Fix:** Report the confirmed database reset separately from an unconfirmed bucket outcome. Only report the interactive state as known after verifying it. Test a store that commits the write and then returns an error.

   **Invariant:** Responses and audit events distinguish confirmed changes from uncertain outcomes.

3. **P2 — Turning interactive off cancels approvals without cancellation audit events.** At `dc6722e42`, [apiinteractivesetting.go:429](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractivesetting.go:429) updates pending settings approvals to `cancelled`, but the caller records only the interactive setting/reset events.

   **Failure:** Request a loosening, then turn interactive off. The approval is cancelled with `interactive-off`, but no `interactive-approval-cancelled` activity records that transition. The existing test checks only the approval row.

   **Fix:** Record each cancellation with its approval identity, actor and reason; extend the test to require exactly one cancellation event.

   **Invariant:** Every approval transition has the audit trail required by §8.

Reviewed the named commits through `git show`. No files changed or tests run; execution was limited to read-only inspection.

NOT READY