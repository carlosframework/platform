# Astra round 1 brief: region HA 1b-next stage B plan (rev 1)

**Review:** `docs/superpowers/plans/2026-10-10-region-ha-1b-next-stage-b.md`, rev 1, on branch `region-ha-1b-next-build`. Every signature in it is cited file:line against this branch at b250a1fc. Main is merged in at dc333fb5, including claim Plans 5, 6b, 8/8b, 9 and 11 and moves Plans 1–5.

**Context:**
- Stage A is built: Tasks 1–7 and 9a of `2026-10-07-region-ha-1b-next-relocation.md`, plus R9 and J3.
- This plan rewrites the gated stage B (8a–c, 9, 10) against main's real claim assembly, and absorbs Task 11, the L18 merge gate.
- The contracts are on amadan carlos/platform #236 (R1–R10, C1–C5, M1–M3, J2, J3, M10) and in claim Plan 11 (`docs/superpowers/plans/2026-10-09-host-lifecycle-claim-11-region-ha-integration.md`).
- The spec is `docs/superpowers/specs/2026-10-04-region-ha-box-placement-design.md`.
- Rulings 1–27 are the 1b-next plan's; this plan continues at 28.

**Judge:**
1. **Code against the branch.** Does every task's code compile against the real code on this branch? Are the cited signatures right? Does anything duplicate a concept main already implements? The rule is one implementation per concept, and main's wins.
2. **Obligations.** Is every stage B obligation from the 1b-next plan's re-plan list, the ledger and the reviews met, re-homed or retired with a sound reason?
3. **Open dependencies.** Is each fallback safe while its ask is unanswered (C1, M1–M3, W1–W3)? Above all: ruling 33 (drains stay off until C1) and ruling 32 (one cold restart at the end).
4. **Authority.** Does any path let a box or a request supply authority that root or the region controller must own? Check:
   - the pinned release (ruling 30, the channel pointer);
   - `install_release`;
   - the held-stage relay;
   - the `WithRefusals` refusals;
   - the pass-through `hostwrite.Work` in ruling 34.
5. **Tests.** Are they real? Would each fail if its guard were removed?
6. **Task 10.** Does the activation checklist cover everything needed before `CARLOS_REGION_HA` is turned on?

Give findings P1/P2/P3 with file:line, then a verdict: ready to build, or not.
