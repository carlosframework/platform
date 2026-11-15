1. **P1 — Forced scanning: approval provenance bypasses the requirement.**  
   [storeselfserve.go:67](/home/paulca/github.com/carlosframework/platform/.worktrees/free-storage-250/internal/console/storeselfserve.go:67) returns approved accounts without `scanRequired`, so a Free account can successfully provision an unscanned store. The attestation guard also excludes every grant whose source is not `plan` ([storeselfserve.go:210](/home/paulca/github.com/carlosframework/platform/.worktrees/free-storage-250/internal/console/storeselfserve.go:210)).

   This also breaks after approval is revoked: re-running provision enables mandatory scanning under the Free plan, but the original grant source remains `account-approval`. A subsequent client-encrypted attestation succeeds and makes the sweep skip the store.

   **Fix:** derive the scanning requirement from the effective plan independently of provisioning authority and historical grant source. Apply that requirement consistently to provisioning and attestation. Add coverage for approved Free accounts and approval-to-plan transitions.  
   **Fault family:** provisioning authority must not waive mandatory scanning.

2. **P1 — Hourly email: an existing hourly pause prevents the daily pause from taking effect.**  
   [planmail.go:85](/home/paulca/github.com/carlosframework/platform/.worktrees/free-storage-250/internal/console/planmail.go:85) and line 95 exclude already-paused senders, even when the selected pause is now daily.

   **Failure scenario:** an hourly pause lands while the daily count is below its threshold; delayed Send events then cross the daily threshold. The sender retains `plan-hour`. After the hour rolls, `carlos email status` invokes the unconditional stale-pause resume ([apimail.go:752](/home/paulca/github.com/carlosframework/platform/.worktrees/free-storage-250/internal/console/apimail.go:752)), reactivating credentials without checking the exhausted daily allowance. The added enforcement in `resumePlanMail` does not cover this status path.

   **Fix:** promote hourly pauses to daily pauses when necessary, and check account limits before reactivating credentials through every resume path. Preserve manual, rate and per-instance pauses. Test delayed events followed by a status request.  
   **Fault family:** a shorter pause must not release a longer account-wide restriction.

3. **P2 — Grandfathering: settlement failure still publishes reduced limits.**  
   [plankept.go:40](/home/paulca/github.com/carlosframework/platform/.worktrees/free-storage-250/internal/console/plankept.go:40) logs a settlement failure and returns without reporting it to the caller. [planlimits.go:53](/home/paulca/github.com/carlosframework/platform/.worktrees/free-storage-250/internal/console/planlimits.go:53) then continues publishing.

   **Failure scenario:** an entitlement read fails part-way through settlement. Eligible accounts not yet processed receive the new 50 MB limit instead of their retained 1 GB until a successful retry. `EffectiveLimits` likewise exposes the reduced value while `Kept` is unset.

   **Fix:** track unresolved settlement and preserve the previous allowance for affected accounts until eligibility is established; prevent both publication and enforcement of a premature reduction. Test a partial failure and retry.  
   **Fault family:** grandfathered allowances must survive incomplete migration.

Census verdicts for `d97a24d5a061113b1d7cac13a5b843d99182bd9b`:

| Envelope | Verdict | Basis |
|---|---|---|
| `.` | Approve | CLI reply, display and provisioning-selection changes introduce no new root reads or paths; see `store.go:234`, `apimode.go:2157`, `accounts_plan.go:225`, `mail_cli.go:1580`. |
| `internal/mailwire` | Approve | Additive pause constant and predicate; existing pauses remain intact (`mailwire.go:32`, `:63`). |
| `internal/objstore` | Approve | Additive provenance constant and comment change; grant authority and root-read behavior are unchanged (`objstore.go:57`, `walk.go:203`). |
| `internal/plans` | Approve | Additive fields, validated cutoff and monotonic limit merging introduce no new root input paths (`catalog.go:292`, `:469`, `:503`). |

No files changed. Diff whitespace checks passed. Targeted catalog tests could not start because the read-only sandbox refused Go’s build directory; no full suites ran.

**NOT READY**