# Review brief: instance policy plans 1-3

Review the three implementation plans in `docs/superpowers/plans/`:
`2026-10-21-instance-policy-1-foundation.md`, `-2-egress.md`, `-3-sizes.md`,
with their brief `2026-10-21-instance-policy-PLAN-BRIEF.md`, against the
approved spec `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`
(rev 8) and the code in this repository, at the commit you are run on.

The spec is approved: its §0 rulings, §8 calls and §9 dispositions are
fixed. Do not argue the design. Report only where a plan:
- fails to implement a spec requirement, or implements it differently;
- names a file, function, line range, type or test helper that does not
  exist or does not do what the plan says (cite file:line);
- would, if built as written, break an anti-goal in spec §2 (a forgeable
  or misdirected allow, an allow reaching another app or the probe, an OOM
  from a size change, a no-policy host that is not byte-identical, a
  revoke left open);
- disagrees with another plan on a shared name, signature or start-path
  order;
- has a test that would pass while the behaviour is wrong (a fixture or a
  sleep standing in for real wiring on a root or claim path).

Output: a numbered list, each with severity (P1 would ship a defect or
cannot be built as written; P2 must fix in the plan; P3 worth fixing), the
plan and task, the evidence with file:line, and the smallest fix. Then one
line: ACCEPT or REJECT (reject if any P1). No preamble.

## Round 2 and later

First one line per previous finding (RESOLVED, PARTLY, NOT RESOLVED) from
`CODEX-FINDINGS-instance-policy-plans-R<n>.md`, then only new findings.
