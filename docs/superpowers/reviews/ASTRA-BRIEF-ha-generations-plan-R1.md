# Review brief: region HA storage generations implementation plan, round 1 of 1

Repo carlos/platform, branch `ha-generations`, commit named in the prompt.
Under review: `docs/superpowers/plans/2026-11-17-region-ha-storage-generations.md`.
Authorities: `docs/superpowers/specs/2026-11-12-region-ha-storage-generations-design.md` (rev 4, MERGED on main 3edf8a4c, approved by Paul 2026-11-15, §10), and the code at this commit. The witness test is on commit 8e8a00a0 (`internal/lease/stale_holder_witness_test.go`; read it with `git show 8e8a00a0:internal/lease/stale_holder_witness_test.go`).

You are an independent reviewer. Read the plan, then the spec, then the code each task names, and check every claim the plan makes about existing code (signatures, line numbers, behaviour) against that code.

This plan gets **one** review round (Paul's ruling, spec §10 Q5: "review the slice-1 plan instead"). A P1 here goes to Paul with a cut, not to a second round, so mark P1 only for something that is unsafe, would not compile, or would not work.

## Fixed: do not re-argue

- Paul's rulings (spec §10): a server-side copy, not references to pinned versions; drop N-HA9's expiry wait once live and its drills pass; one copy per wake in v1; the up-front refusals and no moves of generations hosts in v1; no fourth spec round.
- The spec's design itself (rev 4). Report only where the plan fails to implement it, or where the code contradicts what the plan assumes.

## What to check

1. **Fidelity to the spec.** Every §4 step, §5.1, §6.1 reader, §6.2, §6.3, §7, §8, §9 and §12 test has a task that implements and tests it. Name any gap.
2. **The plan's two deviations**, each stated in Global Constraints: (a) the gate is the group `ha_floor` plus slice 0 plus a published capability, with no new placement filter; (b) a planned file over 5 GiB refuses the take (no multipart copy). Is either unsafe?
3. **Lock formats (Task 1).** Does a generations lock keep `carlos_generation` across every write path (take, renewal, any other PUT of lock.json)? Do pre-slice-0 binaries refuse a gen marker as the plan says (`HAOn`, `ReasonBadMarker`, legacy take), at the code's current lines?
4. **The take (Tasks 3-5).** The start rule at the newest L0 TXID using `litestream.CalcRestorePlan` over a pinned client; the keep rule; the switch's `If-Match`; `ErrHeadMoved` → settled release and one retry; the files fence and the publisher's baseline; the order relative to spawn (activator.go:3228). Can any path let a holder write outside its generation, or a successor read a generation a predecessor can still write?
5. **The switch-off-with-head case** (Review Focus 2) and **retirement** (Task 9): can retirement delete anything a current or recent reader needs, or a generation of a newer holder?
6. **Readers (Tasks 6, 8).** Does the G4 guard test actually catch a reader building a client at `<loc>`? Does the door's bound-read protocol keep one read on one generation, and is the old-CLI case (Review Focus 4) acceptable?
7. **Request budget**: does any task add a per-box periodic read?
8. **Task sizing and tests**: would any test pass for the wrong reason (a fake that does not implement what the test relies on: the leasetest fake ignores destination `If-Match` on CopyObject and has no multipart, no DeleteObjects)?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed, saying whether they share one cause and whether refusing the case up front or cutting would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
