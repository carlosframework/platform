- **R1 P1-1 — Resolved:** serve creates the lock directory and refuses every lock error; Windows refuses too.
- **R1 P1-2 — Resolved:** migration never writes data-kind records, regardless of mode; identical destinations return without writing.
- **R1 P1-3 — Resolved:** recorded fleets refuse additions/reactivations, and create writers check current target coverage.
- **R1 P1-4 — Resolved:** placement refuses an unreadable history before registry access.
- **R1 P1-5 — Resolved:** suffix parsing retains the reported auxiliary file’s possible owners; an activation-to-create witness covers it.
- **R1 P2-6 — Resolved:** `roster` holds the serve lock.
- **R1 P2-7 — Resolved:** subprocess tests exercise all offline verbs; seed/import requests exercise admission with lifetimes off and on.
- **R1 P2-8 — Resolved:** status help describes the retained fields.

No P1 found. Two P2s remain:

1. **P2 — Coverage refusal exceeds the stated request budget.** Brief check 2.

   [hostsused.go:251](internal/console/hostsused.go:251) reads an edges snapshot. When it finds an unrecorded region target, [line 261](internal/console/hostsused.go:261) calls `candsOrHome` to format S4. That function reads another live snapshot at [regioncandidates.go:224](internal/console/regioncandidates.go:224).

   **Failure scenario:** a create in a region with a newly joined box performs two edges listings and two sets of edges GETs, plus liveness reads, before refusing. The promised one-snapshot budget therefore does not hold.

   **Fix:** derive the display name from the snapshot already read; add a counting-store witness for the refusal path.

   **Fault family:** history admission must stay within its declared request budget.

2. **P2 — Migration command integration remains unwitnessed.** Task 10 r1 finding 4, **partly resolved**.

   The tests now exercise the shared copy helper, but [TestMigratePlanWithDataRefusesBeforeWriting](accounts_record_sequence_test.go:212) invokes `refuseDataRecords` directly. The subprocess witness at [line 248](accounts_record_sequence_test.go:248) stops at the floor check, before reaching either migration enforcement call.

   **Failure scenario:** removing the preflight at [accounts.go:374](accounts.go:374) would let an earlier pointer or static object copy before the later data record refuses. These tests would still pass.

   **Fix:** run an isolated CLI migration with a valid destination account and a mixed plan; assert S6 and no destination copies. Include identical-destination behavior through that command.

   **Fault family:** regression witnesses must exercise the production enforcement path.

The coverage check uses activation’s same target-name helpers, including home region `""`, and refuses unreadable edges or fleet state. Fleet coverage performs `GetFleet` plus `ListFleetBoxes` through one registry handle. The merged born-HA path still reaches the history gate; I found no additional console path that activates a fleet box.

Targeted tests could not start because the read-only sandbox blocked Go’s work directory. Changed Go files passed formatting inspection. No files changed, no subagents ran, and `GOCACHE` remained unset. Apply the P2 fixes without reopening the branch review, subject to the brief’s census/security checks.

**READY AFTER FIXES**

Census verdicts for `c8ef8d9eedd79e1a20daa472eb1511e47832b9a4`:

- **APPROVE — `runAccountsMigrate`:** [accounts.go:341](accounts.go:341) adds a fixed-key floor read and restrictive migration checks. Existing registry authority remains unchanged; its recorded fingerprint matches.
- **APPROVE — `.` envelope:** migration changes above and [system_hostsused.go:38](system_hostsused.go:38) introduce no new tenant-selected root input.
- **APPROVE — `internal/layout` envelope:** [hostsused.go:33](internal/layout/hostsused.go:33) maps supplied names without filesystem access.
- **APPROVE — `internal/provision` envelope:** [hostsused.go:157](internal/provision/hostsused.go:157) retains fixed control-key access; [hostsused_map.go:25](internal/provision/hostsused_map.go:25) is pure mapping.
- **APPROVE — record-write overlay:** [nearest_region_b_census_test.go:35](internal/provision/nearest_region_b_census_test.go:35) layers on P1a. All 13 replacement fingerprints match, including the three create writers, placement, `beforeRecord`, and `refuseDataRecords`; their classifications remain appropriate.
- **APPROVE — console authority site:** [hostsused.go:127](cmd/console/hostsused.go:127) opens the operator-selected listings file after acquiring the serve lock. No tenant request selects it.

All three envelope hashes match the committed overlay.

**APPROVE (all)**