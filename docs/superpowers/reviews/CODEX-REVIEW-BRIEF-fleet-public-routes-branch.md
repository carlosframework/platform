# Review brief: fleet public routes (#457 Phase 1a) whole branch and census, round 1 of 3

Repo carlos/platform, branch `design-fleet-public-routes`, diff `4029ac561cc03327d6de078568b33800c4d30c6c..<this brief's parent>` (tip 8301716d before this brief).
Authorities: the approved spec docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md (rev 4, Paul's approval 2026-10-30; amended during the build where the ledger records a ruling: §4.3, §4.4, §4.7, §6, §7, §9), the plan docs/superpowers/plans/2026-10-30-fleet-public-routes.md, main's code, AGENTS.md (census, request budget, stopping rules, production-wired witnesses).

You are an independent reviewer. Read the spec, then the branch diff, and check every claim against the code (file:line).

## Fixed: do not re-argue
- Paul's approval of spec rev 4 and the copy deck FPR-C01..C08 (approved unchanged).
- Controller rulings recorded per task (each task had a review: Tasks 1, 3, 4, 6, 7, 8, 9, 10 by Astra; 2, 5, 11, 12, 13 by Claude reviewers). Among them: one refusal decision edge.FleetArmVerdict used by Reload, the edges-file writer and the alias pass; WebSockets do not cross the fleet tunnel (pre-existing, amadan #471, a stated non-goal); the barrier judges published pointers; a channel deliberately named releases/<tag> is out of reach of the doors; collision "given neither" when armed; unplace option A; non-inert forward rows left out of root adoption with a log line.
- The deferred-minor list for your triage: docs/superpowers/reviews/fleet-public-routes-deferred-minors.md. For each, say "must fix before merge" or "follow-up". Two the controller flagged for you: Task 11's C08 clause is a partial copy of edge.FleetServeEligible (same fault family as Task 6); Task 12's Edge.Reload builds its owner map inline from ListFleets rather than through hubFleetOwners.

## What to check
1. Tenancy end to end: can any account cause a forward row, a served name, a published name, a certificate (exact or wildcard, local issuer or file) or a tunnel dispatch for a host it does not own, or steer another account's host to its fleet (bindings, aliases, catch-alls, platform aliases, regional, custom domains)?
2. The writer guard: can any route writer in any package create, modify, convert or delete a forward row except the five allowed ones; is every refusal before side effects?
3. The predicate: is FleetArmVerdict the only refusal decision (search for any other eligibility logic, including Task 11's C08 clause); do the forward phase and the edge agree, and does every disagreement fail closed?
4. Root: boxWhollyNested and root adoption: can a forward row widen egress, hide a resident, or block residents?
5. The release floor and fleet-create barrier: any publish path below the floor while a fleet exists without the signed override; lock order (fleetFloorMu before regionalMu) and deadlocks.
6. Lifecycle: create, place, unplace, move fleet->fleet, detach box, trash (production and not), delete, collision, hub change, rollback; any window where two rows serve one host, a stale row serves after ownership changes, or uncertainty deletes.
7. Request budget §6: any new per-box polling or timer; the comparative test's coverage.
8. Census: a verdict for every unit and envelope on the card docs/superpowers/notes/census-proposal-fleet-public-routes.md, per AGENTS.md "Getting a change approved" (root units include boxWhollyNested, RootUpdateInputs.routes, ReconcileFleetBindings, the new FleetArmVerdict callers in host).
9. Tests: production-wired where claimed (fleet_public_routes_e2e_test.go); anything that passes vacuously.

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review (the census and newly changed security/root behaviour still get checked).
- **P3**: polish. Follow-up list only.
A P1 states its failure scenario and evidence (file:line).

## Output
Findings ranked P1, P2, P3, each with the problem, evidence (file:line, verified), failure scenario, concrete fix and the invariant it breaks. Then the deferred-minor triage. Then census verdicts per unit/envelope (APPROVE or REJECT with lines read). End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
