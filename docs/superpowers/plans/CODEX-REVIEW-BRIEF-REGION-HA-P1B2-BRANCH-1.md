# Review brief: Region HA P1b-2 branch (forwarding between boxes), round 1 of 3

Repo carlos/platform, branch `region-ha-p1b2-forwarding`, commit 0e2cb7e5a7a172a7ebdce725aba2de479306aa48. Under review: the code diff
c01c4d4e..0e2cb7e5 (c01c4d4e is plan rev 4 on main 1fa2a99b), packaged in `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/.superpowers/sdd/2026-10-29-region-ha-p1b2-forwarding/review-c01c4d4e..0e2cb7e5.diff` (read it first).
Authorities: `docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md` (rev 4; its review closed at round 3 with Paul's rulings
N-HA8 and N-HA10), the spec `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (§6, §4.3), and P1a/P1b-1 on main.
The SDD ledger with every task review and the deferred minors: `.superpowers/sdd/2026-10-29-region-ha-p1b2-forwarding/progress.md`. Tasks 2 and 3 had their own Astra reviews; Tasks 1
and 4 had none (AGENTS.md rule 3): review them in full.

## Fixed: do not re-argue

- N-HA10: forward at the front door, before every per-request step. The plan's Scope table (§6.3 placement, §6.5 retry, roles and the latch
  are later slices; regional names refused). The census is a later step.

## What to check

1. Single writer and loops across the whole branch: can any path wake a host on a box that should not, forward a hop, or loop?
2. The front-door placement: nothing per-request runs on the forwarding box (gate, assets, guards, records, rate limits, usage, analytics).
3. Production wiring end to end: agent -> edge type assertion -> Service.ForwardTarget through SplitBackend -> holder cache -> lease read;
   and the holder's answers. A review already caught one production-only gap (SplitBackend); look for any other.
4. The holder cache: bounds, TTLs, single-flight, every set/drop rule; can a stale entry black-hole a host?
5. The deferred minor in the ledger (a dead holder with an unexpired lease costs one GET plus a 2 s dial per request): must it be fixed
   before merge?
6. Tests: do they prove the claims, and would they fail without the change?

## Severity, output

P1 (unsafe, does not work, a test fails), P2 (wrong or missing; fixed without another round), P3 (follow-up). Each with file:line, failure
scenario, fix and fault family. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY. Do not edit files, spawn subagents of
your own, or run full suites.
