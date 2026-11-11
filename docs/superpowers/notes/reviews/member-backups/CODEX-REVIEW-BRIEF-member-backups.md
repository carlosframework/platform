# Review brief: backups owners can see and check (rev 1)

You are reviewing a design spec cold. Spec:
`docs/superpowers/specs/2026-11-11-member-backups-design.md` on branch
`design-member-backups`. It builds on
`docs/superpowers/specs/2026-10-23-durability-design.md` (rev 4.2).

Read the spec, then check it against the code it cites in this repository.
Verify every file:line citation you rely on.

Look hardest for:

1. **Overclaiming.** Any line the panel, CLI or export would show that a
   record does not prove: "current", coverage that isn't there, an
   off-account copy with no record, a restore test that didn't happen.
2. **Security.** The owner's credential path (CLI seals to the deployment
   key, boxes open it); whether a box, the console, a member, a service
   credential or another account could read, redirect or misuse an
   export or its credential; cross-account or cross-app confusion; the
   put-only claim; the door leaking contents or another account's data.
3. **Correctness of reuse.** Does `PlanRestore` really give what §1 says?
   Is `history_from` from listing upload time conservative? Is the
   per-box verdict scheme sound across fixed boxes, group boxes (HRW),
   moves and host deletion? Does one restore really serve both drill and
   export?
4. **Request and resource cost.** New polling, unbounded loops, disk or
   memory on boxes, the time budget versus export priority starving drills.
5. **Provider neutrality** (no AWS dependency in core).
6. Anything that should be refused up front rather than handled.

Output: a numbered list of findings, each with severity P1 (blocks the
design), P2 (must fix before build) or P3 (worth fixing), the spec
section, the code evidence with file:line, and a concrete fix. Then a
one-line verdict: READY, READY AFTER FIXES, or NOT READY. Do not rewrite
the spec. This is round 1 of at most three.
