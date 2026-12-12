# Review brief: branch fleet-maintenance (fleet box maintenance, #1900), round 2 of 3

Repo carlos/platform, branch `fleet-maintenance`, commit c40ada61db4075d7f2bbfc104488d1d0383303fc.
Under review: the fixes `238315019..c40ada61db4075d7f2bbfc104488d1d0383303fc`, against the whole branch
`0cbdc9b88..c40ada61db4075d7f2bbfc104488d1d0383303fc` for context. The round 1 brief
(`CODEX-REVIEW-BRIEF-fleet-maintenance-1900.md`) still holds: its
authorities, its fixed rulings, its seven checks and its severity.

## Round 2

Earlier rounds: round 1, by two reviewers:
`REVIEW-fleet-maintenance-1900-R1-astra.md` (P1 x3, P2 x2) and
`REVIEW-fleet-maintenance-1900-R1-fable.md` (P1 x1, P2 x7). First give one
line per round 1 P1 and P2 from BOTH files: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings, against the fixes only. The verdict
covers everything outstanding.

What the fixes claim (check each against the code):
- Last copy (both P1-1): `maintenancePlacementFor` replaces
  `maintenanceCandidates`. An owed record is restricted to its current
  boxes only while n-1 of them are eligible; otherwise it is placed up to
  n-1 copies anywhere (`capDesired`, Desired restored). Restriction is an
  explicit flag, so an empty list no longer means "unrestricted" (Astra
  P2-4). `fleets drain` (`drainBox`) is refused while the fleet has a
  maintenance row. Test: `TestMaintenanceKeepsAnOwedRecordAtNMinusOne`.
- Hold (Fable P2-1/P2-2, Astra P2-5): a held copy pins the box eligible
  and ordinary Place runs, so lost boxes are replaced and count changes
  converge; no early return. Test: `TestMaintenanceHeldCopyStillRepairsAroundIt`.
- Drain ownership (Astra P1-3, Fable P2-3): the clear is conditional on
  the row's recorded start (or 0 when the start crashed before recording
  it), runs once, and records `maintenanceDrainCleared` (-1). A drain
  seen afterwards stops all put-backs. Test: `TestMaintenanceEndingOwnsOnlyItsDrain`.
- Start during ending (Fable P2-4): refused with the approved
  "is in maintenance ... end it ... first" sentence.
- Paused fleet (Fable P2-5): end refuses with the existing paused
  sentence; the pass skips the put-backs. Test: `TestMaintenanceEndRefusedOnAPausedFleet`.
- No terminal path (Fable P2-6): a move the app's destinations now refuse
  on the box is dropped. In ending, an owed record whose box is up and not
  draining but not eligible for it is released to ordinary placement
  (`MaintenanceReleased`, dropped from owed at the end of the pass).
- Empty (Astra P1-2, Fable P2-7): empty now also needs a heartbeat from
  the box generated after the start whose resident plus hibernating route
  count is 0 (`fleetBoxView.Hosting`). Check this claim: does a fleet box
  drop a relabelled single-copy route only after the instance stopped,
  final-synced and released its lease (`internal/host`)? Do these counts
  include anything that would never reach 0 on an emptied box?
- CI fixes: the table is classified in `claimSQLTables` (NonApp); the 9B8
  record-write census has `fleetMaintenance1900WriteCensusInventory`; the
  CLI golden was re-recorded; the C01 usage line is left as approved.

Census: the root envelope `.` was re-pinned at c40ada61db4075d7f2bbfc104488d1d0383303fc (the CLI changed
only by reverting its first usage line). Give the envelope verdict again.

Severity, output and verdict rules as in round 1. Do not edit files. Do
not spawn Anthropic-model reviewers or subagents of your own. Do not run
the full test suites.
