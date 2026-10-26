# Review brief: nearest-region never-reuse, Task 7 (enforcement once active), round 2 of 3

Repo carlos/platform, branch `nearest-region-b`, at the commit named in your prompt (the brief's own commit; review the code there).
Under review: Task 7 in commit `b052cd8b` with the round 1 fixes in `9c56fdbd`: `recoveryMark`, `hostsTargetRefusal`,
`regionExamined`, `invalidateHosts` and `LoadHostsMode` in `internal/console/hostsused.go`; `allocRecordLocked`
and `allocationDataKind` in `lifetimes_create.go`; the recovery call sites in `lifetimes_recovery.go`;
`appRegionsOn` (`regionconfig.go`); `regionCands` (`regioncandidates.go`); the S4 call sites in
`apiinstances.go`, `apisidecars.go` and `apicli.go` (app create with a placement); their tests in
`hostsused_active_test.go`, and the test-fixture changes that hold the history active where app regions are
on. Later commits on the branch belong to Tasks 5 and 6; read them only as context.
Authorities, on main: the spec `docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md`
(rev 5, §2-§4), the plan `docs/superpowers/plans/2026-10-26-nearest-region-never-reuse.md` (Task 7 and Review
Focus 1-3), `docs/superpowers/notes/copy/nearest-region-never-reuse.md` (S4, S5); on this branch, the approved
`docs/superpowers/notes/copy/nearest-region-never-reuse-b.md` (D1, D3).

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in the spec: in `active` a mark conflict is S1 whoever wrote it; an absent mark at
  publication invalidates the history; the switch has no effect until active.
- Pools are no separate target: S4 checks region codes and fleets (pool boxes are on the roster through
  their edges files). The home region ("" in records) is always examined.
- An unexamined region drops out of the automatic choices by being marked ineligible in `regionCands`;
  an explicit create there reaches the door's S4. A stored app region there gets the existing
  app-region refusal (it fails eligibility), not S4.
- Census: approved once for the branch by the cross-model reviewer; do not report it.

## What to check

1. Recovery (spec §2 row 2): every replay branch that publishes a record goes through the mark step for a
   data kind; in `incomplete` and `activating` it marks create-only; in `active` and `invalidated` it
   publishes only with the mark present; an absent mark in `active` invalidates (store and process) and
   pages, and the allocation stays pending; a read or write error leaves it pending. The door's own
   allocation (marked before `BeginAllocation`) skips the step without a second PUT. Exempt kinds never
   mark. Is there any other path that publishes a data-kind record without a mark?
2. Two creates of one new hostname (Review Focus 1-3 and the plan's `TestConcurrentCreatesOneWins`):
   exactly one publishes, lifetimes off and on.
3. `appRegionsOn` is false unless the history is active, and nothing assigns a new non-home region while
   incomplete; an app's already stored non-home region still works as today (spec §4).
4. S4: a data-kind create (instance in every placement, seed, import, sidecar) on an unexamined region or
   fleet, or a closed fleet, is refused once active, after the caller gates; app creation with a placement
   on one is refused; nothing is refused before activation; exempt kinds pass.
5. `invalidateHosts` and the D1/D3 texts are verbatim; a failed invalidation write leaves no state where
   creates proceed unrefused.
6. The tests go through real doors or recovery passes, lifetimes off and on where the plan says, and would
   fail without the implementation.

## Round 2

Earlier rounds: round 1, `docs/superpowers/notes/reviews/ASTRA-FINDINGS-nearest-region-b-task7-r1.md` (one P1,
one P2). First give one line per P1 and P2 from round 1: resolved, partly, or not, then new findings with
their fault families. Round 1's: a detected breach must keep data-kind creates refused until re-inventory
(P1); enforcement witnessed at the publishing doors (P2). A second finding in round 1's P1 family stops the
review (stopping rule 2).

The fixes: `invalidateHosts` pages whether or not its write lands; a failed write latches invalidated in the
process (`hostsHistory.latched`; `loadHostsLocked` overrides a stale active read) and `persistInvalidation`
writes it again until it lands or the store leaves active; any landed mode write clears the latch.
Witnesses: `TestFailedInvalidationStillRefuses`, `TestUnexaminedTargetRefusedAtEveryDoor`,
`TestAutomaticRegionNeedsTheHistory`.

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

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
