# Review brief: `carlos system group` roll tool port, spec + plan, round 3 of 3

Repo carlos/platform, branch `design-group-roll-verb`, commit named in the reviewer's prompt.
Under review: `docs/superpowers/specs/2026-11-09-group-roll-verb-design.md` (spec) and
`docs/superpowers/plans/2026-11-09-group-roll-verb.md` (plan). Give separate verdicts for each;
they have separate round budgets.
Authorities: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (§7.5, §9.9,
§12, §25 incl. §25.15) and the code on main: `scripts/region-group-roll.py`,
`scripts/region-group-probe.py`, their tests, `internal/host/group_maintenance*.go`,
`internal/host/hadrain.go`, `infra/modules/region-host/group_operator.tf`,
`infra/modules/region-group-operator-document/`, `internal/release/systempointer.go`,
`internal/rootaws/`, `region_ha_boundary_test.go`, `system_roles.go`, `system.go`.

You are an independent reviewer. Read the documents, then the code they name, and check every
claim against that code.

## Fixed: do not re-argue

- Paul (2026-11-09, via agent manager 8a3d302): port the script into the carlos binary;
  provider-neutral core with an AWS adapter; exact behaviour parity; no root unless proven
  necessary; no extra packages; parity proven by fixtures, the simulation and the fault tests;
  rollout ends with the script retired; the census covers the port.
- §25 rulings are binding (§25.15 r4; the r2 uncertain-drain cut: after a failed drain, exit
  Standby only on proof no move runs). Report only mechanisms that fail to honour them.
- The unmerged branch `held-floor-sha-map` (SHA-pinned floor) is a declared dependency: the spec
  §9 says the floor task waits for its merge and follows it (stopping rule 4). Do not raise
  "depends on unmerged work" as a P1; do check that §9 as written is safe on its own.

## What to check

1. Parity: does anything in spec §6 misstate what the script does? Is any script behaviour
   missing from §6 that is not a declared deviation in §7? Pay attention to H4, H5, the
   failed-drain return, divergence/hold, terminate recovery, abandon/close-lost conditions.
2. The deviations V1-V7: is each one safe? In particular V1 (no root, per-user state), V3/V4
   (journal format 2 and the overlap rule with the script), V6.
3. The claim (§8): can two machines both run a transaction on one group? Can a claim be lost
   or forced while a transaction is in flight? Is the at-rest force check sufficient?
4. The provider boundary (§5): is the Phase mapping lossless for every distinction
   classify()/terminate_decision() make? Does anything in the "core" column actually need AWS?
5. The Session Manager transport (§5.3): is calling StartSession via the SDK and then running
   session-manager-plugin equivalent to the CLI path the cards verified (interruption, session
   id capture, TerminateSession permissions under the OwnSessions statement)?
6. Credentials (§4): does the described loading actually ignore ambient keys and endpoints with
   aws-sdk-go-v2, and is the "never as root / never on a box" refusal sound?
7. The floor (§9): any way to guess a version, or fall back to DR-4 on an unreadable floor?
8. Parity proof (§10): are the golden fixtures, simulation port, byte-identical commands and the
   ledger enough to catch a divergent port? What would slip through?
9. The plan: do tasks cover the spec? Wrong file paths, signatures that do not fit the code,
   tests that cannot be written as described, ordering problems (stopping rules 4 and 6).

## Round 3 (final)

Earlier rounds: round 1 `docs/superpowers/reviews/ASTRA-R1-group-roll-verb.md`, round 2
`docs/superpowers/reviews/ASTRA-R2-group-roll-verb.md`. Under stopping rule 2 the author did
not fix repeated families a third time: the cross-machine claim is CUT (spec §8, rev 3 note),
and unstable session identity is REFUSED up front (spec §4, V9). Treat the cut as fixed scope:
report only if the cut itself leaves the port less safe than the script it replaces.

First give one line per P1 and P2 from round 2: resolved, partly, or not. Then new findings with
their fault family. This is the last round: a NOT READY also says whether the P1s share one
cause, and whether refusing the case up front or cutting the feature would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the
review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its
fault family). End with exactly one verdict for the spec and one for the plan:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the
full test suites.
