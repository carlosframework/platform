Round-1 P1 1: resolved by Paul's 2026-11-02 ruling; owner-named storage, later detach/recompletion of the first label, and pre-activation registry restores are accepted limits.
Round-1 P1 2: resolved; the mode is written first, ambiguous mode writes clear the cache without adding or detaching a box, and the recorded first label remains completable.
Round-2 P1 1: resolved; an old read cannot authorize adding another label, and a delayed winning write leaves its first label completable.

# fleet-examined-519 — review round 3 of 3

Reviewed `5394c7f958e4c10f93c94f923211c0814680ff4d..90ab5c387e14c870d2b0ebfe219d7e09a1f035ac`, including the rework from `bc8c1e27`. The amadan `origin/main` reference and a read-only remote lookup both identify the stated base. References below are to the reviewed tip. No repository files were changed.

## P1

None.

## P2

None.

## P3 follow-up

### 1. Qualify the comment's promise about failures

**Evidence:** `internal/console/hostsused.go:324–335` says “every failure answers 503 and leaves the registry as it was,” but explicitly recognizes a committed registry add with a lost reply immediately afterward. Registry errors are returned at lines 366 and 405 and become HTTP 500 at `internal/console/fleets.go:434–440`. The fault wrapper deliberately models an add that commits before returning an error (`hostsused_coverage_test.go:463–475`).

**Scenario:** The mode commits, the registry add commits, and its reply is lost. The operation reports an error with an active, recorded box present; another add receives N9, and token rotation supplies a usable credential. This is the accepted recovery path, not a production defect.

**Concrete fix:** Narrow the unchanged-registry/503 statement to mode-read, roster-read and mode-write failures. State separately that a registry failure can leave an active recorded box and require token rotation. Keep the implementation's existing error distinction.

**Fault family:** Documentation of enrollment recovery. Follow-up only; this does not reopen the review.

## Checks against the brief

- **Write ordering and recovery:** `hostsused.go:379–405` constructs the target and `FirstBox` together and writes them through the mode's existing ETag before calling `AddFleetBox`. An error clears the cached state and ETag without changing the registry. A late PUT and a retry using the same old ETag cannot commit different recordings: `WriteHostsState` forwards the precondition (`internal/provision/hostsused.go:174–184`), and the real S3 store sends `IfMatch` (`internal/release/store.go:980–1009`). If the late write wins after a GET captured the old state, the retry loses its conditional write, clears its cache, and reads the winner next time. It cannot return success for its own unrecorded label. If the earlier write never lands, the retry can record and add its box.
- **Registry failures:** Once a recording commits, a failed-before-commit add leaves the first label eligible at `hostsused.go:364–366`, including after restart. A committed add with a lost reply leaves an active recorded box. The registry's atomic conflict guard prevents an add from replacing an active box's token (`internal/registry/fleets.go:479–501`); `SetFleetBoxToken` supplies recovery without changing status (`fleets.go:504–535`). No enrollment path detaches a box. The literal “every failure leaves the registry unchanged” is therefore too broad, as noted above, but the recovery mechanism is sound under the stated fault model.
- **Concurrent calls:** The same history mutex covers loading, eligibility, recording and the registry add (`hostsused.go:347–405`). Concurrent add-box requests are serialized. A pending remote PUT can outlive that lock, but retains its original ETag and cannot overwrite a later successful recording. Invalidation uses the same lock and conditional writes (`hostsused.go:438–468`, `489–515`). This assessment uses the design's single-console model.
- **Exception boundaries:** A recorded fleet passes only for its non-active first label and only when it is not closed (`hostsused.go:363–368`). HTTP input rejects an empty label (`fleets.go:406–410`), so an absent map entry cannot match. Activation creates a fresh state without `FirstBox` (`hostsused_activate.go:447–462`); activation-roster fleets therefore gain no exception. Another label remains N9. The closed-bucket and missing-target cases retain the explicitly accepted unrecorded/offline path (`hostsused.go:370–374`).
- **Invalidation copy:** Comparing all fields of `HostsState` (`internal/provision/hostsused.go:130–151`), the new copy at `hostsused.go:454–455` preserves exactly the formerly copied fields plus `FirstBox`; mode, reason and time are still replaced. No slice or map is mutated there. It agrees with the existing retry and offline-invalidation copies (`hostsused.go:505–507`; `hostsused_activate.go:488–490`). A fresh activation drops the first-label exceptions. The latch, refusal and persistence behavior is unchanged.
- **Simulation:** The wrappers delegate to the real fixture store and registry. Held writes retain their original bytes and ETag, including when they land after a GET has captured the old value (`hostsused_coverage_test.go:397–475`); the directory store enforces that ETag under its mutex (`internal/release/store.go:496–532`). The simulation checks successful additions against persisted targets, checks every active box of a recorded fleet, and checks recovery and data admission after faults stop (`hostsused_coverage_test.go:517–591`). It is a useful bounded witness, not an exhaustive schedule proof: it holds at most one outstanding PUT, calls additions sequentially, and simulates a restart by resetting the mode cache with the tripwire already verified. Concurrency and the real tripwire were also inspected in source.

## Validation

All checks of the reviewed tip passed:

- `go test ./internal/console/ -run 'TestNewFleet|TestFleetGrowth' -count=1` (including the default 150 simulation seeds).
- `go test ./internal/console -run '^Test(FailedInvalidationStillRefuses|ReactivateFromInvalidated|InvalidateOffline|TripwireInvalidatesOnUnmarkedRecord)$' -count=1`.
- `go test ./internal/provision -run '^(TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary)$' -count=1`.
- `git diff --check 5394c7f9..90ab5c38`.

Two temporary Go-overlay checks tested whether the new tests reject the old behavior:

1. Substituting round two's `hostsused.go` made `TestNewFleetLateModeWrite` fail at line 626: adding `box-2` returned **200** while the delayed write recorded `box-1`, instead of the required 503. This is the exact prior false-success ordering.
2. The simulation initially rejected round two immediately because it has no `FirstBox`. To avoid treating that schema difference as evidence of fault coverage, a second overlay added only the new metadata to the old ordering. The simulation then failed its recovery assertion at seed 29: an active box remained on an unrecorded fleet after recovery. Thus its recovery assertion detects an actual enrollment failure beyond the missing-field mismatch.

These overlays did not change the checkout. Their sources and logs were removed after the results were recorded. No full suites, production operations or subagents were used.

## Census verdict

**APPROVE the `internal/provision` envelope** in `internal/provision/testdata/plan14-root-reads-fleet-examined-519.tsv:3`, fingerprint `e9a018eea2b8a748db347575b5d7e5d1ec4dfc34ff5745cb3433690c9eac4a4a`, at tip `90ab5c387e14c870d2b0ebfe219d7e09a1f035ac`.

The only production-source change in that package is the optional `HostsState.FirstBox` field and its comment (`internal/provision/hostsused.go:142–145`). No function body changes. I read the enclosing schema at lines 128–152 and its readers/writers at lines 154–195: the field adds JSON metadata to the existing fixed `@mode` read/write, retains old-body compatibility, and changes neither the key nor its conditional-write precondition. I also read its only behavioral consumer, `internal/console/hostsused.go:347–405`, and activation's fresh-state construction at `hostsused_activate.go:447–462`.

The field does not cause root to open, run, query or follow a new tenant-, app- or agent-named input, and no root validation or refusal is weakened. There are no changed units or dispositions requiring separate verdicts. The census and root-binary scope tests pass. This file records the reviewer's approval for the author to cite on #280; no discussion post was made.

The first round with no P1 ends review under stopping rule 1. The P3 goes on the branch's follow-up list; no fourth round is requested.

READY
