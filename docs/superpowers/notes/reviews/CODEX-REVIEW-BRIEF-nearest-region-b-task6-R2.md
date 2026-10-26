# Review brief: nearest-region never-reuse, Task 6 (inventory, import and complete), round 2 of 3

Repo carlos/platform, branch `nearest-region-b`, at the commit named in your prompt (the brief's own commit; review the code there).
Under review: Task 6 in commit `416e0a89` with the round 1 fixes in `eb54407b`: `internal/provision/hostsused_map.go` (bucket listings to hostnames, `TargetListing`), `internal/layout/hostsused.go` (box listings, moved there in round 1), `internal/console/hostsused_inventory.go` (roster, import, close-fleet, complete),
`internal/console/hostsused_listings.go` (listings in the control bucket), `internal/console/hostsused_store.go`
(`LifetimeHosts`), the window's roster and status additions in `hostsused_window.go`, the CLI verbs in
`system_hostsused.go`, and their tests. The same commit also carries Task 5's round 1 fixes, which have
their own review; treat Task 5 as given.
Authorities, on main: the spec `docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md`
(rev 5, §3 and §3a), the plan `docs/superpowers/plans/2026-10-26-nearest-region-never-reuse.md` (Task 6, and
Review Focus items 2, 4 and 5), the approved copy `docs/superpowers/notes/copy/nearest-region-never-reuse.md`;
on this branch, the approved `docs/superpowers/notes/copy/nearest-region-never-reuse-b.md`.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in the spec: deleted history and noncurrent versions are not sources (§1); regions and
  pools cannot be closed, fleets can (§3); marks are never deleted and over-marking is the accepted cost.
- The adapter (scan script, Task 11) and the roll-script floor (Task 12) are outside this repo's branch.
- Out of scope, later tasks: enforcement of the examined set and closed fleets at create, and recovery
  marking (Task 7); the tripwire (Task 8); `apps place` and `accounts migrate` (Tasks 9, 10).
- Design choices made here, with reasons: listings live in the control bucket beside the history
  (`control/hosts-used-window/`), not in console SQLite, so a database restore cannot drop them and no new
  table is needed. Each fleet's listing targets are fixed in the state at `begin`. A flat box entry marks
  every host-like prefix ending at "." or "-" (an app may name its files from its database path); a name
  carrying one of the platform's own suffixes is read exactly, so the box's own files are nobody's.
- The root-read census has three new units awaiting the census owner's decision on #280; do not report
  the census as failing. Paul has ruled that the cross-model reviewer approves or rejects every census
  class; that is done once for the branch, not here.
- Pools are not a separate target (round 1 P2's fix): their boxes are on the roster through their edges
  files, and S4 checks region codes and fleets.

## What to check

1. Hazard-completeness of the sources (spec §3): every place a box could read an earlier record's data
   for a hostname maps to that hostname, or is reported unmapped so `complete` refuses. Check the bucket
   roots (`<replicaPrefix>/`, `moves/`, `moves/@offline/`, `seeds/`; `moves/@lanes/` skipped) against the
   code that writes them (`activator.HibernatePrefix`, `activator.MovesPrefix`, `moves.StagingPrefix`,
   `moves` offline keys, `seeds`), and the box shapes (flat, nested `instances/<InstanceID>`,
   `.instances/`, hashed ids, `.offline-moves/`) against `provision.InstanceID`, `internal/layout` and the
   offline move code. Review Focus 2 (suffix hosts stay distinct) and 5 (no normalisation; invalid shapes
   unmapped).
2. Source 1 reads raw keys under `apps/` whatever their app or account; only a body decoding to static or
   service is skipped; an undecodable instance body is marked by its key; an undecodable sidecar body
   refuses. Source 4 includes every row of the three lifetime tables, any state, any writer version.
3. `complete` refuses exactly as the plan lists: not activating, any drain count non-zero (in-flight,
   pending allocations and retirements, unfinished moves and seeds), a roster target with no listing and
   not excused by a closed fleet, a failed listing, any unmapped entry, a roster change since `begin`,
   host claims or Phase 1 on. On success it writes every mark, then the floor, then `active` with the
   examined set; check the ordering leaves no state where `active` holds with marks missing, and that a
   failure part-way can be retried.
4. The roster: edges files read completely or refused; fleets and their boxes from the registry;
   `region:<placement code>` is the vocabulary a record's Region uses; detached fleet boxes are left out.
   Check whether any box or bucket that can hold data is missing from the roster.
5. `import` refuses a target off the roster before storing anything; a re-import replaces; `close-fleet`
   refuses anything but a roster fleet (C5). Operators only; closed to service credentials.
6. Approved strings are used verbatim (C4-C11, B4-B8, A10-A13).
7. The witnesses go through the real doors and would fail without the implementation.

## Round 2

Earlier rounds: round 1, `docs/superpowers/notes/reviews/ASTRA-FINDINGS-nearest-region-b-task6-r1.md`
(three P1s, two P2s). First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry
every unresolved or partly resolved finding forward, then add new findings, each with its fault family.
Round 1's families: fleet closure waiving an open target's inventory (P1 1); activation using one
uninterrupted window (P1 2); raw instance-directory ownership (P1 3); invalid names failing closed (P2 4);
examined targets from the frozen roster (P2 5). A second finding in the same family as a round 1 P1 stops
the review (stopping rule 2).

The fixes: `closedTargets` excuses a target only when no region (`RegionTargets`, fixed at begin) and no
open fleet uses it; `begin` gives the window an id (`HostsState.Window`), listings carry it, and
`complete`'s transition requires the same window; `HostsFromBoxListing` moved to `internal/layout`;
malformed dotted flat names are unmapped and hidden entries mark host-like segments; pools left the
examined set. Witnesses: `TestClosingAFleetKeepsASharedBucket`, `TestStaleCompleteCannotActivateANewWindow`,
`TestBoxListingNormalisation`, `TestBoxListingHiddenEntries`, `TestCompleteRefusesUnmappable`.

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
