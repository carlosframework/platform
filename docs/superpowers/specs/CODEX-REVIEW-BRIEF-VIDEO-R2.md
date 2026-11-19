# Review brief: video conversion, revision 2 (round 2 of 3)

Review `docs/superpowers/specs/2026-11-16-video-conversion-design.md` at
commit 6751813a on branch `design-video-conversion`. Everything in
`CODEX-REVIEW-BRIEF-VIDEO.md` still applies: the same fixed points, the
same priorities, the same report format.

Round 1's findings are in `CODEX-FINDINGS-VIDEO.md`. Revision 2 marks
each change it made for them **(astra N)** and accepted all ten. First
check each round-1 finding is actually closed, and that no fix opened a
new hole (the commit/cancel compare-and-swap, the per-slot filesystem,
the conversion role's unconditional deny, the marker-first queue, the
failed-work budget, metering keyed by execution id). Then review
anything new in revision 2 (builder-check settlements B1 to B6, the
helper filesystem view). Do not re-raise a round-1 finding that is
closed. This is round 2 of 3; prefer cutting scope or refusing up front
over fixes that open new edges. End with a verdict: accept, or revise.
