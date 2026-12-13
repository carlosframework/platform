# Review brief: branch fleet-maintenance (fleet box maintenance, #1900), round 1 of 3

Repo carlos/platform, branch `fleet-maintenance`, commit 238315019bc6f4d7ffc1496194c46bef100eff88.
Under review: the diff `0cbdc9b88..238315019bc6f4d7ffc1496194c46bef100eff88` (main at 0cbdc9b88). It covers
both the design (discussion #1900 on amadan, and the package comment at
the top of `internal/console/fleetmaintenance.go`) and the code.
Authorities on main: managed fleets 1b's drain (`internal/console/fleetrelabel.go`
header), replica placement (`internal/console/replicaplacement.go`,
`internal/replicas/placement.go`), the hostname history's fleet rules
(`internal/console/hostsused.go`, `addFleetBoxRecorded`), and AGENTS.md.

You are an independent reviewer. Read the design, then the code it
names, and check every claim against that code.

## The change in one paragraph

`carlos fleets maintenance start <fleet> <label>` (bring-your-own fleets
only) runs the existing drain with a hook (`drainBoxHeldWith`). Before
anything is written, the hook records a console-store row
(`fleet_box_maintenance`, primary key fleet, so one box per fleet) listing
the single-copy record keys the drain moves. The box stays registry-active
and draining, so no add-box is ever needed to bring it back, and the
hosts-used N9 rule never applies. `reconcileReplicaFleet` reads the row
under the fleet lock. `replicaNext` then uses `maintenanceCandidates`:
a record with a copy on the box may have that copy retired only when
`maintenanceMayTake` holds (n>=2, assignment at count, nothing retiring,
every other copy on a fresh non-draining box and Healthy per the hub's
`replicaViews`). It is retired with candidates restricted to the
record's current boxes, so no replacement is placed elsewhere, and the
record key is added to Owed before `SetRecordReplicaAssignment`. While
the phase is started, an owed record gets no new box. `end` checks that
the box is fresh, at the label floor, and rootfs-ready if needed, then sets
the phase to ending, clears the drain, relabels the Moves back, and lets
placement refill each owed record on that box only. It drops owed and
moved keys as they land, and deletes the row when both are empty. The
relabel pass (`continueFleetMaintenance`) finishes crashed starts and
endings and drops the row of a detached box.

## Fixed: do not re-argue

- Tito's fleet cannot hold a replacement copy on the other boxes
  (capacity), so maintenance runs records one copy short rather than
  placing a replacement. This was decided with the coordinator on #1900.
- Managed fleets are refused in this slice, and the drain is unchanged.
- The copy text was approved by Paul with no edits. Report only wrong
  behaviour, not wording.

## What to check

1. **One copy at a time, never the last.** Can any path (start's own
   reconcile inside the drain, a relabel pass, a copies-door kick, `end`,
   a count change during maintenance, a concurrent `fleets drain` of
   another box) leave a record with fewer than n-1 serving copies
   because of maintenance, or with no copy? Check `maintenanceMayTake`,
   `maintenanceCandidates`, the `hold` early return in `replicaNext`
   (it returns `current` with Desired possibly changed), and the
   "placement blocked" check that follows Place.
2. **No replacement leaks.** While the phase is started, can an owed
   record, or a record whose copy was just taken, get a copy on a box
   other than its current ones? Consider `replicaMayChange`'s spare test,
   the cache, and records whose key is owed but whose assignment changed
   (count raised by the owner).
3. **Owed and moves bookkeeping under crashes.** The owed key is written
   before the assignment. The row's columns are written one at a time
   (`setFleetMaintenance*`, `editFleetMaintenanceOwed` in a transaction).
   Find any lost update, any stale in-memory row written back, or any
   order where a crash leaves a record short with no debt recorded, or
   leaves a row that never completes (`settleMaintenanceOwed`).
4. **End and rejoin.** Clearing the drain uses the registry's own
   `draining_since`. Can end clear a drain it does not own? Can the
   refill pick a box other than the maintenance box? Can it run while the
   box is still in Retiring for that record (no stop proof yet)? Can moves
   back land on a box that cannot run them? Is the pass's ending path
   gated the same way as the door's?
5. **Interaction with existing invariants.** The drain's stranding
   refusal; the relabel worker moving records off draining or lost boxes;
   the hostname-history rules (no add-box, nothing detached); host-claim
   consoles; holds (`carlos system hold`) on a box in maintenance; and
   #1788's sweep semantics (box side, unchanged here). Does anything
   assume a draining box is on its way out (`FleetChannelsHeld` is
   managed-only; `labelsPausedBy`; `replicaDetachWarnings`)?
6. **Census (#280).** `make census-card` re-pins only the root package
   envelope `.`; the overlay is
   `internal/provision/testdata/plan14-root-reads-fleet-maintenance-1900.tsv`
   and the card `docs/superpowers/notes/census-proposal-fleet-maintenance-1900.md`.
   The root package diff is the CLI only (`fleets.go`, `fleets_managed.go`,
   `fleets_maintenance.go`, `apimode.go`, `apimode_managedfleets.go`): two
   new console calls and output. Give a verdict on the envelope per the
   card's rule: does the change let root open, run, query or follow
   anything new from a tenant-, app- or agent-controlled path or input,
   or weaken any check root relies on?
7. Tests: do `internal/console/fleetmaintenance_test.go` and
   `fleets_maintenance_test.go` prove the rules above, or only the happy
   path? Name the missing test for any rule they do not fail on.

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
family). Then the census verdict for envelope `.` (approve or reject,
citing the lines read). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
