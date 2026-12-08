# Review brief: process sizes spec (rev 6, C'), the review cycle Paul allowed on rev 6

Repo carlos/platform, branch `process-formation-1743`, commit named in the
reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-06-process-formation-design.md`
(rev 6).
Authorities (merged on main): `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`,
`docs/superpowers/specs/2026-10-24-rootfs-apps-design.md`,
`docs/superpowers/specs/2026-11-01-stateless-replicas-design.md`, AGENTS.md.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in §5, above all ruling 5 (2026-12-06): C', each capped
  worker in its own sibling slice; a parity table and comparison test; the
  console's own table with re-assert and a drop report; no new `10g` row.
- The sizes spec's rulings 11 and 12.
- Revs 1-5 and their reviews are history (`*-FINDINGS-process-formation-R{1..4}.md`).
  Paul allowed one review cycle on rev 6; a P1 here goes to him.

## What to check

1. §6.3/§6.4: is the sibling slice really a sibling (naming, escaping), and
   does the parity table list every property root sets on or derives from
   the copy's slice? Anything that would leave the worker slice more open
   (egress above all) or more closed?
2. §6.5: does `HostSlices` reach every site that enumerates a copy's slices
   or asks whether a copy is empty (HA release, replica retirement, pool
   withdrawal, claim stop and move, egress sweep, metrics, placement)? Any
   site missed, especially one that grants release, retirement or a move?
3. §6.3: the worker start in root: properties and egress asserted before
   exec; a non-empty worker slice refused; the copy's slice never touched;
   the capability fallback.
4. §6.6: teardown of runtime drop-ins and due-files; any loop that would act
   on a leftover worker slice.
5. §6.2/§6.7/§6.8: the console table, re-assert on re-sign, the drop report,
   the floor; is a drop by an older console really visible and repaired?
6. §9: is the plain case byte-identical?
7. §7: census scope complete?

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
- **NOT READY**: one or more P1s, listed. Also say whether the P1s share
  one cause, and whether refusing the case up front or cutting the feature
  would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
