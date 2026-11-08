# Task 4 review — round 1 of 3

Reviewed `25eab939..5e78782ec897a6f7a834882f21698d4f5545d9ca` against the task brief, spec rev 5, plan rev 4 (including the admission table), Task 1 inventory and controller rulings. This is Task 4's first review round; the approved design and plan rulings are unchanged.

## P1 — The changed retirement functions fail the record-write census

**Problem and evidence:** Task 4 changes `Server.retireRecordWithLifetimeLocked` (`internal/console/lifetimes_retire.go:144`, `:175`) and `Server.retirementStepsLocked` (`internal/console/lifetimes_retire.go:266`, `:291`, `:331`, `:360`) without updating their reviewed record-write fingerprints. The existing entries are in `internal/provision/operator_pages_census_test.go:51` and `internal/provision/retire_window_415_census_test.go:31`. This census hashes complete function source (`internal/provision/plan9_b8_census_test.go:189`) and rejects changed digests (`:269`). Console code being outside the root-read census does not exempt it from this separate gate.

**Verified failure scenario:** The focused test invocation below failed at `internal/provision/plan9_b8_census_test.go:372`, reporting both retirement functions as “source differs from the reviewed digest”. CI therefore cannot pass with this task as submitted. It also reported `Server.createRecordWithLifetimeLocked`; that function was changed by Task 3, outside this review's diff, and is not counted as another Task 4 finding.

**Concrete fix:** Add reviewed replacement entries for the two retirement functions to the effective record-write census inventory and wire that inventory into `TestPlan9B8RecordWriteCensus`. Retain their existing classifications: `key-site` / `key:RecordKey` for `retireRecordWithLifetimeLocked`, and `record-writer` / `key:RecordKey,key:WriteRecord` for `retirementStepsLocked`. I approve those classifications for the reviewed tip: the former still constructs the same record key; the latter still writes the same tombstone through `WriteRecord`, with the same captured-ETag condition. The new SQL evidence updates add no bucket write authority. Coordinate the separate Task 3 fingerprint update so the complete census passes. Do not weaken or bypass the census.

**Fault family / invariant:** Every record-write census unit must match independently reviewed source; the required test gate must pass.

## P2

None.

## P3

None.

## Checks and verification

- **Evidence provenance and ordering:** The candidate is `obs.Raw`; same-call migration clears it (`lifetimes_retire.go:144`, `:162`). The mark requires a normal row and non-nil body (`:267`). N1 success is checked against the captured ETag and equal bytes (`:350`, `:360`). Recovery proof requires the row's incarnation, a tombstone and an exact sequence increment, refusing parse errors and overflow (`:390`). All three mark sites precede N2/N3 and return pending on a failed update. Conversion clears both columns in one conditional SQL update (`lifetimes_store.go:287`) and clears the in-memory body (`lifetimes_retire.go:329`).
- **Risks checked outside the diff:** `WriteRecord` and `TombstoneBody` preserve then advance the counter exactly once (`internal/provision/record_sequence.go:125`, `internal/provision/lifetime.go:151`). `classifyLocked` propagates unreadable observations (`lifetimes.go:238`); `deleteUnderRetiredSlot` rereads and checks slot ownership before deletion (`lifetimes_create.go:609`). Pending-row loading carries the body and propagates scan errors (`lifetimes_store.go:331`). Recovery holds app then hostname locks (`lifetimes_recovery.go:63`, `lifetimes.go:206`); the added SQL calls acquire neither lock. The diff changes no ordinary-create gate or lock order and adds no retirement timer. Existing delete outcomes remain, with the explicitly required pending outcome when evidence persistence fails.
- **Fixed rulings respected:** A void/refused row may retain its flag; eligibility must also require normal and committed. N1's successful response remains proof if a delayed delete removes its tombstone. The added byte-equality guard is consistent with the captured-ETag contract.
- **Tests inspected:** `TestDeleteLeavesRestorableEvidence` uses the real delete door and checks both the durable mark before N2 and exact captured bytes (`restore_retire_test.go:109`). Its assertions fail without this change because the base never captures or marks that evidence. Recovery tests reopen SQLite through `recoveredTo` / `restart` (`lifetimes_retire_test.go:743`, `lifetimes_create_test.go:237`). The named failure, conversion, foreign-tombstone, migration, old-row and extra retirement-outcome cases are covered.
- **Executed:** One focused `nice go test ./internal/console ./internal/provision -run '<anchored names of all 19 tests in restore_retire_test.go, plus TestPlan9B8RecordWriteCensus>' -count=1`. All selected console tests passed (7.698s); the census failed (0.721s) as described above. Default GOCACHE retained; no full suites run. `git diff --check 25eab939 5e78782e` passed.

**NOT READY**
