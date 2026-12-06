# Review brief: s3-polling-5 whole branch, round 1 of 3

Repo carlos/platform, branch `s3-polling-5`, commit 52236aa975c34fee0fe4a7db4573263031a77f81.
Under review: the diff `afb3390c6..52236aa975c34fee0fe4a7db4573263031a77f81` (main was merged into the branch at afb3390c6; everything after it is this branch).
Authorities: spec `docs/superpowers/specs/2026-11-28-s3-polling-5-tier1-design.md` rev 4 and plan
`docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md` rev 3 on this branch (both Astra-reviewed, Paul approved).
Each task already passed its own Astra task review; this is the whole-branch review.

You are an independent reviewer. Read the spec, then the diff, and check the branch as a whole against it.

## Fixed: do not re-argue
- The spec's design and Paul's defaults (domains backstop 30 min; sweepDemoStrays unchanged).

## What to check
1. Spec A1 across the branch: can any cached listing (domains AppIndex, SyncExec OverlayIndex, the console view in the trash sweep) still authorise a registry write, bucket write, config write or restart without a live read? Trace the real call paths, including the agent wiring (internal/host) and configbeforewake.
2. A3: disarmed (`CARLOS_CHANGE_INDEX` unset), every changed reader reads exactly as main does.
3. A4: the empty-bucket tripwire, including only-marker and empty buckets and listing errors.
4. Cross-task interactions: shared state between tasks, concurrency (the domains loop, config passes and the index are used from more than one goroutine?), lock ordering, any goroutine leaks or unbounded growth (index maps never pruned?).
5. Request budgets in the spec §7 against what the code does (the meter classes, witnesses).
6. Anything that changes behaviour outside the spec's scope.

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1.

## Output
Findings ranked P1, P2, P3, each with the problem, evidence (file:line, verified), failure scenario, concrete fix and fault family. End with exactly one verdict: **READY**, **READY AFTER FIXES** (no P1), or **NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run full test suites.
