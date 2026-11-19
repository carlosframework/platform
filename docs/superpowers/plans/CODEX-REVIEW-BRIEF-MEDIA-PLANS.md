# Review brief: media conversion plans 1 to 3, round 1 of 3

Review the three plans at commit 99398b7d on branch `design-video-conversion`:
`docs/superpowers/plans/2026-11-16-media-conversion-plan-1-spike.md`,
`-plan-2-console.md` and `-plan-3-engine.md`, against the approved
spec `docs/superpowers/specs/2026-11-16-video-conversion-design.md`
(rev 8) and the code on this commit. Do not re-review the spec: its
rulings and decisions are fixed (§4, §12, §13, amadan discussion 1120).
A plan contradicting the spec is a finding; the spec itself is not.

Look for, in priority order:
1. A spec requirement, invariant or security mechanism with no task, or
   a task whose tests would pass while the mechanism is broken (a test
   that passes either way; a guard never neutralised to prove it bites).
2. Inconsistency across the three plans: names, signatures, the shared
   payload, result schema and exit codes, adapters not matching the
   interfaces they implement.
3. Wrong citations: file paths, line ranges, existing functions that do
   not exist or do not do what the plan says.
4. Steps an implementer could not do without guessing, or steps that
   decide nothing.
5. Task ordering that leaves main broken or a dormant feature with no
   switch-on (AGENTS.md stopping rule 5), and review sizing against
   stopping rule 3.
6. Plan 1: anything the spike must prove but does not, or a step that
   creates or touches something outside Paul's scoped approval.

The author reported these interpretations; judge them: done-job charges
come from the result object a compromised codec could forge (§6); a
crash between dispatch and RunTask charges the full bound; capacity
classes count across presets; the door's 402 counts settled charges
only; media is refused on host-claim consoles.

Report each finding as P1/P2/P3 with plan, task, evidence (file:line)
and the smallest fix. Stop at what matters. At most three rounds per
plan; name the invariant beside each finding. End with a verdict per
plan: accept, or revise.
