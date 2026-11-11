# Plan review brief: member backups slices 1 and 2a

Plans:
- `docs/superpowers/plans/2026-11-11-member-backups-slice1.md`
- `docs/superpowers/plans/2026-11-11-member-backups-slice2a.md`

Spec: `docs/superpowers/specs/2026-11-11-member-backups-design.md` rev 4.1,
approved by Paul. Do not re-review the spec; review whether the plans
implement it correctly and buildably against this repository.

Check, verifying every file:line and name you rely on:
1. Every spec requirement for slice 1 (§1, §2, §8, refusals 6-8, §12) and
   slice 2a (§3 except the console reader, copy_since and the test line)
   has a task, and nothing in the plans contradicts the spec.
2. Each named function, type, file, test helper and route table exists as
   the plan says, or the plan creates it. Flag wrong signatures.
3. Interfaces between tasks are consistent (names, types, order).
4. Missing tests for an invariant the spec states (identity bracket,
   no-contents door, other-region forwarding preserved, budget,
   per-box record isolation, freshness only on the lease holder).
5. Census and route-table obligations are complete.
6. Anything that would fail CI or a cross-compile (darwin, windows).

Output: numbered findings with severity (P1 blocks building, P2 must fix
before building, P3 worth fixing), plan and task, evidence, concrete fix.
End with one line per plan: READY, READY AFTER FIXES, or NOT READY. Round
1 of at most three. Do not spawn other models or reviewers.
