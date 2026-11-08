# Task 4 review — round 2 of 3 (scoped)

Reviewed fix diff `5e78782e..6fdc6b1991a22019c4918a9dc017aecd2a712446` and the current source of all three replaced census units. Round 1 found one P1: the record-write census rejected changed retirement functions; Task 3's create function also failed the same gate. This review covers that finding, the three replacement classifications, and new breakage in the fix diff only.

## Round 1 P1 — RESOLVED

The new inventory replaces all three stale fingerprints (`internal/provision/instance_restore_658_census_test.go:25–27`), and the required test now uses it (`internal/provision/plan9_b8_census_test.go:369`). Independently executed at the fix head, with the default GOCACHE:

```text
$ nice go test ./internal/provision -run 'TestPlan9B8RecordWriteCensus' -count=1
ok  github.com/carlosframework/platform/internal/provision  0.710s
```

This verifies the current source digests and exact site-kind lists against the effective inventory, including the previously failing Task 3 unit.

**Fault family / invariant:** Every record-write census unit must match independently reviewed source; the required test gate must pass. The fix satisfies that invariant.

## Independent census verdicts

- **Server.createRecordWithLifetimeLocked — APPROVED:** `key-site`, `key:RecordKey`. Its record-key constructor remains the previous-owner key at `internal/console/lifetimes_create.go:132`. Task 3 captures the existing mark step's observation at lines 138–146 and assigns `a.RestoreOrigin` at lines 153–154 before `BeginAllocation` at line 155. It adds no bucket write or key. The existing `MarkHostUsed` call remains in `internal/console/hostsused.go:625`; `markForCreate` returns that observation at lines 642–650. `BeginAllocation` persists the flag through SQL (`internal/console/lifetimes_store.go:119–122`). The record body is marshalled before the observation (`lifetimes_create.go:124–130`), and the existing allocation steps remain at lines 160–166. Compared Task 3's actual diff (`39266bed..25eab939`) to confirm this distinction.
- **Server.retireRecordWithLifetimeLocked — APPROVED:** `key-site`, `key:RecordKey`. It constructs the same key at `internal/console/lifetimes_retire.go:108`. The new evidence is the observed body at line 146, cleared on same-call migration at line 162, then passed to `BeginRetirement` at lines 176–178. That helper inserts SQL state (`internal/console/lifetimes_store.go:239–240`). The function still delegates retirement to `retirementStepsLocked` at line 182; it adds no bucket write or key.
- **Server.retirementStepsLocked — APPROVED:** `record-writer`, `key:RecordKey,key:WriteRecord`. It constructs the key at `internal/console/lifetimes_retire.go:247` and writes the N1 tombstone through `WriteRecord` at line 356, using the observed bytes and ETag after the captured-ETag check at line 350. The new mark calls at lines 292, 332 and 362 use the closure at lines 266–275, which calls the SQL-only `MarkRetirementRestorable` (`internal/console/lifetimes_store.go:296–298`). They add no bucket write or key and preserve the existing write classification.

## Fix integrity and new findings

No new P1, P2 or P3 findings.

The overlay copies the complete prior effective inventory, replaces exactly the three named units, and panics if a replacement is absent (`internal/provision/instance_restore_658_census_test.go:22–40`). It neither drops entries nor appends unreviewed units. Duplicate entries still fail `censusDiff` (`internal/provision/plan9_b8_census_test.go:255–259`). The source walk, kind and digest comparisons, stale-entry checks, and classification policy are unchanged. The test still runs both `censusDiff` and `censusPolicy` and fails on any problem (lines 360–373). No check is weakened or bypassed.

`git diff --check 5e78782e 6fdc6b19` passed. No full suites were run.

## Out of scope

None raised. This is not a fresh review of the whole instance-restore branch. Round 2 has no P1; the review stops under the stated round budget.

READY
