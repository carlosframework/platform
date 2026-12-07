# Review brief: fleet policy admission spec (#1717), round 1 of 3

Repo carlos/platform, branch `fleet-policy-admission-1717`, commit named in
the reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-06-fleet-policy-admission-design.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`,
AGENTS.md. Background (unmerged, for context only, do not review it): branch
`process-formation-1743`, `docs/superpowers/reviews/*-process-formation-R3.md`
(where earlier versions of this fix were found wanting).

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling (§5): an admission gate before tier selection and the
  overlap reservation for every fleet swap; policy publication bound to
  deploy admission.
- The sizes spec's rulings 11 (no new polling) and 12 (no live memory
  change).

## What to check

1. §6.3: is `Swap` after the fresh route read really the one point every
   fleet swap passes before tier selection, reservation, parent raise and a
   hold's stop? Any swap path that bypasses it?
2. §6.3/§6.4: does the tier selection actually see the size the gate
   confirmed (`sizedRouteLocked`, `pendingSize`), with no window where a
   size pass or a reconcile reverts it?
3. §6.1: the pointer stamp. Signature compatibility for older boxes; the
   lock order; stamping only a Synced revision; all three pointer doors and
   the restart doors covered?
4. §6.2: `policy_rev` per failure class. Can a fail-closed or transient
   outcome hold a swap forever or let one through at a stale size?
5. §6.4: does `RefreshApp` keep the cache's backstop accounting and rule 4
   correct, and does the remembered `want` keep ruling 11 for every failure
   class?
6. Anything the non-goals (config cause, wakes, direct-bucket promotes)
   leave that breaks goal 1.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
