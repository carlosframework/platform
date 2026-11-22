# Astra brief: review the #892 S2 plan (round 1 of at most 3)

You review an implementation plan before it is built. Read-only. Do not run go.

Read:
- The plan: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/2026-11-22-892-s2-fleet-sizes.md (its "Rulings made for this plan" are the controller's; challenge them only with evidence).
- The drift report the plan cites: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/s2-drift-report.md.
- The spec: `git show origin/design-stateless-replicas-scale:docs/superpowers/specs/2026-11-11-stateless-replicas-production-scale-design.md` §4 S2 and §6.
- The source plan text: docs/superpowers/plans/2026-11-01-stateless-replicas-4-deploy-and-drill.md lines 13-187 (D7, R6, R11, R12, R16, R17) and 270-290 (Task 4).
- The code in this worktree (= origin/main plus an unrelated rootfs env change), at the file:line anchors the plan names.

Answer:
1. Correctness gaps: any door, gate or reader of a size the plan misses, so a fleet size could reach a shared box, a below-floor box, or a box too small for it; or so an existing size's behaviour changes.
2. Is root's gate (P2: CARLOS_FLEET from host.env, MemTotal budget, gVisor refusal) sound and complete across every root path that accepts a limit? Is P4 (parent sums bounded by the budget) right?
3. Task 4's reservation: is reserving the successor's full MemoryMax against MemAvailable, under one lock, with release only after termination proof, implementable at swap.go's admission and raise points as described? Any exit path that leaks or double-releases?
4. Is each task's test list enough to catch a wrong implementation, and are the steps unambiguous for an implementer who sees only that task?
5. Scope: anything in the plan that S2 does not need (YAGNI), given the target user wants 4g to 8g on 32 GiB fleet boxes.

Report P1 (must fix before building), P2 (should fix), P3 (nit), each with file:line evidence, then READY or NOT READY.

## Round 3 (final)

Revised after your round 2 (/home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1/.superpowers/sdd/2026-11-22-892-s1-s2/astra-plan-r2.md): P7 is now one app-policy-aware destination gate, P8 makes the warning an upper bound, Task 4 keeps the token on spawn errors, the P3 command is fixed. The merged-authority point is answered by the plan's authority note: the handoff from the release manager names the design branch as the authority; it is not merged and will not be before this build. Give a disposition table for your round-2 findings, then only NEW P1s (anything else goes to the build's task reviews). This is the last round; READY or NOT READY.
