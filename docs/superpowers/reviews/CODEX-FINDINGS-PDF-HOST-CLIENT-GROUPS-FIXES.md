Reviewed `37fe57c1..8664539e` within R2’s existing budget.

All paths below are relative to `infra/modules/pdf-host/`.

| Census unit or envelope | Verdict | Evidence |
|---|---|---|
| `main.tf:external` | APPROVED | Source unchanged; revised claim preserves its basis. |
| `variables.tf:external` | APPROVED | Source unchanged; validation retained. |
| `tests/pdf_host.tftest.hcl:external` | APPROVED | Source unchanged; existing guards retained. |
| `tests/computed.tftest.hcl:external` | APPROVED | Lines 23–40 add mocked apply coverage and document the remaining gap. No new root runtime reads. |
| `tests/computed/main.tf:external` | APPROVED | Fixture unchanged; accepted-legacy disposition remains appropriate. |
| Module envelope | APPROVED | Production source unchanged; README lines 131–133 correct acceptance checks. |
| `tests` envelope | APPROVED | Only the reviewed computed-test additions changed. |
| `tests/computed` envelope | APPROVED | Fixture and envelope unchanged. |

P2-1: **Partly resolved** — positive computed-ID apply coverage added; negative apply coverage remains absent. I agree with accepting the documented fixture limitation for this bounded follow-up.

P2-2: **Resolved** — acceptance checks now require access from every admitted group and denial from a box in none.

All five unit digests, five legacy fingerprints, three envelope hashes and the chain seal match. Formatting passed. Tests could not execute: fixture module not installed. `git diff --check` flags only two Markdown hard-break lines in the saved R2 findings. No files changed or subagents used.

**READY**