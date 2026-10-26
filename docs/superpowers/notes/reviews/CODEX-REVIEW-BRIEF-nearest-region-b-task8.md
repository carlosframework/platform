# Review brief: nearest-region never-reuse, Task 8 (tripwire, invalidation and restore), round 1 of 3

Repo carlos/platform, branch `nearest-region-b`, at the commit named in your prompt (the brief's own commit; review the code there).
Authorities, on main: the spec `docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md`
(rev 5), the plan `docs/superpowers/plans/2026-10-26-nearest-region-never-reuse.md`, the approved copy
`docs/superpowers/notes/copy/nearest-region-never-reuse.md`; on this branch, the approved
`docs/superpowers/notes/copy/nearest-region-never-reuse-b.md`.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

Under review: Task 8 in commit `e457d865`: `internal/console/hostsused_tripwire.go` (the start-time tripwire,
`RunHostsTripwire`, the invalidate door), the call from `LoadHostsMode` (`hostsused.go`), the CLI verb
`invalidate` (`system_hostsused.go`), the route registration, and `hostsused_tripwire_test.go`. Spec §4
(Tripwire, Restores) and plan Task 8. `invalidateHosts` itself was changed for Task 7 in `9c56fdbd`
(latching a failed write); read it as context.

## Fixed: do not re-argue

- Paul's rulings in the spec (§4): the tripwire runs at each console start with the history active; its cost
  is two listings plus a GET per unmarked record; any restore that may have dropped marks enters invalidated;
  leaving invalidated needs a fresh inventory and `complete`.
- A store error during the start's tripwire is not a breach: it is retried in the background and never
  invalidates by itself.
- Census: approved once for the branch; do not report it.

## What to check

1. Every record a box could serve as a data kind and that no mark covers is found at start: instance keys
   (by the key's host), sidecar keys (by the body's host), undecodable bodies, any app or account; exempt
   bodies are skipped. Could a dropped mark for a data-kind record escape the check?
2. Invalidation from the tripwire, recovery or the operator door leaves data-kind creates refused (S5) and
   the nearest-region switch off, across a restart, until begin/complete; an operator can re-inventory from
   invalidated (`TestReinventoryLeavesInvalidated`).
3. The invalidate door: operators only, closed to service credentials, C11 under claims or Phase 1, C12 when
   not active, D4 as the reason; the CLI prints B9.
4. Start behaviour: the tripwire runs before the console serves where it can (`LoadHostsMode`), and when it
   cannot finish, the retry loop runs until it does. Is there a window in which an uncovered record lets a
   create through that the tripwire would have refused?
5. The tests go through real entry points and would fail without the implementation.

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
