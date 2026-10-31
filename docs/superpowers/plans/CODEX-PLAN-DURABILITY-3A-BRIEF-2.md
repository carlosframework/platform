# Review brief: durability plan 3a (sealed instance secrets, publish classifier, escrow), round 2 of 3

Repo carlos/platform, branch `design-carloku-durability`, commit 5f4aa7a5cdebde101dd6fbb908aed632c7116e18 (plan rev 2).
Under review: `docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md` rev 2 (plan 3a in full; 3b is an outline only, check it only for ordering).
Round history: round 1 against cdeccd08, NOT READY, 8 P1 and 2 P2 (`docs/superpowers/plans/CODEX-PLAN-DURABILITY-3A-R1.md`). This is round 2 of 3; there is no round 4 (stopping rule 1).
Authorities: the spec `docs/superpowers/specs/2026-10-23-durability-design.md` rev 4.2 on this branch (reviewed by you in
three rounds; Paul's rulings R1-R8 in §11), plus on main the region HA spec and plans
(`docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`, `docs/superpowers/plans/2026-10-26-region-ha-p1a-first-slice.md`,
`2026-10-29-region-ha-p1b2-forwarding.md`) and `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md`; AGENTS.md.

You are an independent reviewer. Read the plan, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- The spec's rulings and refusals (§3.1, §11), and Paul's stopping-rule-2 choice "refuse, and check at restore".
- The 3a/3b split.
- The coordinator's rulings on round 1:
  - P1-1: fail closed. Eligibility is separate from readiness; an eligible host whose key or store is missing refuses restore, mint and first launch.
  - P1-2: unchanged sweeps stay ledger-only. Before restoring a missing file or deciding to mint, the bucket manifest is read, and the decision is made again after a supersession.
  - P1-3: the own env is captured once; exactly those bytes are published and acknowledged, and the launch map is parsed from that capture.
  - P1-4: the parked claim and moves paths refuse, before their first write, any path the classifier puts in a secret class (sealed, regenerated or never). They are not converted. Rollback is refused below the sealed-publisher release with the existing downgrade-guard pattern (isolated exec plan 5).
  - P1-5: automatic raw-object cleanup is cut from 3a. 3a stops new raw writes and nothing more. Historical raw objects are removed later by an operator-run, restartable migration outside 3a, after the retained restore window; #477 stays open; the step 7 copier stays not ready while raw secret objects can exist.
  - P1-6: nested platform-name checks come before the generic nested App fallback.
  - P1-7: one narrowly scoped allowlist row in `sealkey_guard_test.go` for the one escrow sealing funnel, and the guard runs in Task 2.
  - P1-8: a conservative refusal of fleet secrets-key replacement while the fleet has any placed instance; no escrow ownership tracking.
  - P2-9: each staging operation is tied to its classifier result, for both publisher types and both Stage and StagePlatform.
  - P2-10: a round-robin cursor with bounded throughput that meets the one-minute deadline at today's 252 hosts.

## Round 2

First, one line per round 1 finding (P1-1 to P1-8, P2-9, P2-10): closed, or still open with the reason and the file:line. Check each answer against the code, not against the dispositions table at the end of the plan. A ruling above is not re-argued; whether the plan implements it correctly is in scope.

Then check what rev 2 adds, which round 1 did not see:
- the root sealed latch and `sealedActivationRefusal` (Task 5): armed only after a healthy apply; covers install, restore and recovery; root reads only its own state;
- the console's `sealedDowngradeBlocked` beside `layoutDowngradeBlocked`;
- the four parked-path refusals: before the first write in each, under the switches that enable them;
- `fleetHasInstances` and its refusal (Task 6);
- `DropRawSecrets` (manifest only) and the restore rule that a dropped raw trio entry never comes back;
- the per-operation guard of Task 7, and whether its rules can be checked with `go/packages` as stated.

## What to check

1. **Secrets never leave unsealed.** After 3a, can any path still upload `<host>.env`, `instance.key`, `report.token`,
   `<host>.config.env` or a sidecar env in plaintext (publish, Final, moves, relocation, escrow)? Is the classifier the one
   place, and does the go/packages guard test actually catch a new staging call that skips it?
2. **Never lose the only copy.** Escrow restore only when the local file is missing; absence never deletes an escrow; a
   layout migration mid-rename; first-launch hold on a failed escrow write; no mint while an escrow holds the secret;
   scheduled ticks never mint. Can any ordering mint a second instance key or token while a valid escrow exists?
3. **Keys.** Sealing to the box's own `CARLOS_SECRETS_KEY`: correct for fleet-placed apps (fleet key) and platform apps? What
   happens on a box with no key? The keyed HMAC digest: does it leak anything, and is its key appropriate?
4. **Mixed versions and rollback.** Older boxes seeing `env.sealed` items; whether any older or parked publisher can still
   write a raw secret once a box has applied the sealed release; that 3a deletes no object.
5. **Cost and deadline.** "0 requests while unchanged" across restarts; the GETs the bucket-authority rule adds; the 30 s
   round-robin sweep, 8 in flight and the 256-host cap against the one-minute deadline; HA's ~1 s cadence with randomized
   sealing.
6. **Tests.** Production-wired witnesses (AGENTS.md), cross-compile, census steps, each task independently testable.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the task, problem, evidence (file:line, verified), failure scenario, fix and fault
family. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
