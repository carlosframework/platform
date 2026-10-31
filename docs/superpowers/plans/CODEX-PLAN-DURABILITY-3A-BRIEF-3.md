# Review brief: durability plan 3a (sealed instance secrets, publish classifier, escrow), round 3 of 3 (FINAL)

Repo carlos/platform, branch `design-carloku-durability`, commit 14cfdaeb78e24f4349889cffd96788d4daa113a8 (plan rev 3).
Under review: `docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md` rev 3 (plan 3a in full; 3b is an outline only, check it only for ordering).
Round history: round 1 against cdeccd08, NOT READY, 8 P1 and 2 P2 (`docs/superpowers/plans/CODEX-PLAN-DURABILITY-3A-R1.md`). Round 2 against 5f4aa7a5, NOT READY: R1's P1-4 and P1-8 recurred (stopping rule 2), one new P1, two P2 (`CODEX-PLAN-DURABILITY-3A-R2.md`). Paul ruled on both recurring families on 2026-10-31. This is round 3 of 3, the FINAL round; there is no round 4 (stopping rule 1).
Authorities: the spec `docs/superpowers/specs/2026-10-23-durability-design.md` rev 4.2 on this branch (reviewed by you in
three rounds; Paul's rulings R1-R8 in §11), plus on main the region HA spec and plans
(`docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`, `docs/superpowers/plans/2026-10-26-region-ha-p1a-first-slice.md`,
`2026-10-29-region-ha-p1b2-forwarding.md`) and `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md`; AGENTS.md.

You are an independent reviewer. Read the plan, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- The spec's rulings and refusals (§3.1, §11), and Paul's stopping-rule-2 choice "refuse, and check at restore".
- The 3a/3b split.
- Paul's rulings of 2026-10-31 (stopping rule 2), recorded at the top of the plan:
  - **Rollback.** No downgrade latch, no `release.SealedFloor`, no console downgrade check, no root-side change: rollback works as today. The invariant is enforced in one place, at the only new reader: the off-account copier (step 7) refuses to copy any raw secret item (`<host>.env`, `instance.key`, `report.token`, `<host>.config.env`, sidecar envs). 3a delivers the predicate, `pubclass.IsRawSecretItem`, with a table test, and a detector that alerts, with no new S3 request, when a manifest gains a raw secret item after sealing. The parked-path refusals stay. Do not ask for the latch back, and do not raise "a rolled-back box can write raw again" as a finding: the ruling accepts it and moves enforcement to the copier.
  - **Fleet key.** One lock: creating an instance takes the same account lock as fleet secrets-key replacement, whether `PlanCatalog` is set or nil. The conservative membership refusal stays; no escrow ownership tracking.
- The coordinator's rulings on round 1 (unchanged, except that P1-4's rollback half is replaced by Paul's ruling above):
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

## Round 3 (final)

First, one line per round 2 finding (1 to 5): closed, or still open with the reason and the file:line. Check each answer against the code, not against the dispositions tables at the end of the plan. Then one line for each round 1 finding round 2 left open (P1-4, P1-8, P2-9).

Then check what rev 3 adds, which round 2 did not see:
- `pubclass.IsRawSecretItem` and its table: does it name every raw secret item a files manifest can hold, by platform-item name and by entry path, and nothing an app legitimately keeps?
- `hostfiles.RawAfterSealed` and the `OnRawSecret` detector: does it fire on a raw item written after sealing, stay quiet on a manifest that was never sealed, and add no S3 request?
- `hostfiles.RefuseSecretsAt` over the caller's open descriptor, and each of the four parked callers' descriptor;
- the one account lock (Task 6): every door that writes an exec or rootfs instance record takes it, the lock order holds, and the two race witnesses are deterministic;
- Task 7's dominance, single-assignment and alias rules, and whether `go/packages` can check them as stated.

**If the verdict is NOT READY,** say whether the remaining P1s share one cause, and for each, whether refusing the case up front or cutting the feature that produces it would remove it. There is no fourth round; Paul decides from that.

## What to check

1. **Secrets never leave unsealed.** After 3a, can any path still upload `<host>.env`, `instance.key`, `report.token`,
   `<host>.config.env` or a sidecar env in plaintext (publish, Final, moves, relocation, escrow)? Is the classifier the one
   place, and does the go/packages guard test actually catch a new staging call that skips it?
2. **Never lose the only copy.** Escrow restore only when the local file is missing; absence never deletes an escrow; a
   layout migration mid-rename; first-launch hold on a failed escrow write; no mint while an escrow holds the secret;
   scheduled ticks never mint. Can any ordering mint a second instance key or token while a valid escrow exists?
3. **Keys.** Sealing to the box's own `CARLOS_SECRETS_KEY`: correct for fleet-placed apps (fleet key) and platform apps? What
   happens on a box with no key? The keyed HMAC digest: does it leak anything, and is its key appropriate?
4. **Mixed versions and rollback.** Older boxes seeing `env.sealed` items; that no release from 3a on, and no parked
   path, can write a raw secret; that the detector and the copier predicate cover what an older release may write; that
   3a deletes no object.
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
