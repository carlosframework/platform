# Review findings: instance senders slice 1 plan, round 3 (Astra, gpt-6-astra, on d6d492631)

- **R2 P1-1 — Resolved.** Tasks 6–7 include all three `services.go` role lists and run `TestServicesHelpNamesEveryRole`, which checks them against `svcrole.All()`.
- **R2 P1-2 — Resolved.** The global census boundary check now applies before every task commit, including Task 7. It discovers changes and requires the census tests to pass.
- **R2 P2-3 — Resolved.** Tasks 3–4 specify whole-batch preflight before any create/grant write, separate recovery admission, and production-wrapper tests covering both first-address and later-address conflicts.
- **R2 P2-4 — Resolved.** Tasks 3, 6 and 7 carry the dependent-address count, review its message, map the refusal to HTTP 409, and test grants, reservations and releases through the domain doors.
- **R2 P2-5 — Resolved.** Tasks 4 and 7 specify a host-scoped cap mutation and tests for pause-only, cap-only and combined requests, preserving the app and sibling senders.

No new P1, P2 or P3 findings in revision 3’s diff.

Reviewed `d6d492631a7d6327120cacb0c256ff4fcc10f75f` against revision 2 and the relevant code at `origin/main` `43dce353f`. No files changed, tests run or subagents spawned. This verdict covers the plan revision, not its future implementation.

**READY**