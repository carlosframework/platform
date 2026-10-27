# Review brief: Region HA P1b-1 plan (takeover of a terminated box's hosts), round 3 of 3 (final)

Repo carlos/platform, branch `region-ha-p1b1-takeover`, the commit that adds this brief (rev 3).
Under review: `docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md`.
Authorities: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (rev 6.1, MERGED) and
`docs/superpowers/plans/2026-10-26-region-ha-p1a-first-slice.md` (P1a, MERGED as fd93024, #433 fix 80343a5),
plus the code on this branch (main at 81db4870). Do not review against unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the plan, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings N-HA8 and N-HA9 (in the plan): this slice is only takeover on EC2-confirmed termination of an
  expired lock, request-driven. Forwarding, duties, scan, the SQS
  consumer, edges-file deletion, the serving latch, hairpin and roles are deferred. Report only mechanisms in this
  slice that fail to honour the spec's safety rules, not the absence of deferred pieces.
- The spec's rulings §2 (N-HA1..N-HA7) and "expiry alone never lets another box acquire".
- The drill uses a throwaway third dev box (Paul).

## What to check

1. **Single writer.** Can the one new table row (an expired lock of a terminated owner) let two processes write
   one host's database, replica or files at once, beyond what P1a's expired-lock paths already accept? In
   particular: a hung box that is not terminated; a box stopped and started; the activator's other callers (`internal/activator/hasamebox.go`, `hawake.go:270-330`, `internal/lease/ha.go`).
2. **Termination evidence.** Is `SameAccountTerminated` plus the cache as strict as §9.2 and
   `internal/termfence/fence.go`'s `Verify`? Is caching an error or a negative for 10 s, and a positive for 24 h,
   safe? Can a positive be wrong (instance id reuse is impossible on EC2; check for anything else)?
3. **Identity.** Task 3 makes `AcquireHA` refuse without iid/account/region. Does anything on main construct
   `hafresh.Self` or call `lease.SetSelf` in a way this breaks (console, CLI, tests, `haSelfRetry` timing)? Does
   refusing at early boot strand a host?
4. **The restore after takeover.** Does P1a's no-marker restore path actually run for a taken-over lock (the view
   has a held, non-marker owner of another box), including files and the H6 trio? Cite the code.
5. **Tests and the simulation.** Do the named tests exercise what the plan claims? Are Task 5's rules catchable by
   the model as it is (`internal/sim/regionha`), and is the I5 extension well-defined?
6. **The drill.** Is Task 6 runnable as written on dev (`platform-infrastructure/dev/region-ie-b.tf` uses
   `infra/modules/region-host` from the GitHub mirror's main), and do its pass bounds follow §9.8?

## Round 3 (final)

Earlier rounds: `CODEX-PLAN-REGION-HA-P1B1-R1.md` (NOT READY: 3 P1, 2 P2) and `CODEX-PLAN-REGION-HA-P1B1-R2.md`
(NOT READY: 1 P1, 2 P2). After round 2, stopping rule 2 applied to the storage-generation fault family and Paul
ruled N-HA9 (in the plan): takeover only once the terminated owner's lock has also expired; same-box re-take stays
at expiry as in P1a; the settle rule is gone; storage fencing is a follow-up design. N-HA9 is fixed: do not ask for
storage fencing in this slice. Report it only if this slice relies on a margin shorter than the one P1a and the
legacy path already rely on (the 15-minute lease), or breaks that margin.

First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every unresolved or partly resolved
finding forward at its current severity, then add new findings. The verdict covers everything outstanding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed
  security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the
failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

This is round 3: a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or
cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
