All three round 3 findings are resolved as specified.

| Finding | Verdict | Evidence |
|---|---|---|
| P1 — Rate protection | Resolved | `mailcounts.go:443–446` and `sesevents.go` are byte-identical to `origin/main`. |
| P2 — Claim-mode deadline | Resolved | `apiinstancesender.go:251–253` skips inline settlement. |
| P2 — Reply after failed verification | Resolved | `planmailcap.go:40–49` preserves the successful write. `planmailcap_test.go:348–364` covers the failure. |

**P1 — None.**

**P2 — A concurrent cap write can leave the create reply stale.** `internal/console/apiinstancesender.go:266–272`, `internal/mail/plancap.go:51–53`.

If hourly convergence sets 2,000 between creation and settlement, `SetPlanCap` correctly performs no write. The new code returns the original sender reporting 50. The previous successful-settlement refresh handled this case.

**Invariant** — A successful create reply reflects the effective cap observed during settlement.

Restore the bounded refresh on successful settlement, retaining the new last-written fallback if reading fails. This needs no further review round.

**P3 — None.**

Formatting and `git diff --check` passed. The sandbox blocked focused Go tests, and escalation failed. No files were edited.

**NOT READY**
