| Round-3 finding | Round-4 status |
|---|---|
| Astra P1-1: `PickupBy` ordering rejects current sessions | **Resolved:** timestamp filtering removed; `passMu` covers taking notes through `consider`. See the pre-existing snapshot caveat below. |
| Astra P1-2: pickup precedes disabled-host plans refresh | **Resolved:** plans precede both workers in [the pass set](/home/paulca/.cache/p1682-m2/internal/host/changeindex.go:508) and [the floor](/home/paulca/.cache/p1682-m2/internal/host/instancesfloor.go:73). |
| Astra P1-3: pickup timeout expires recovery | **Resolved:** [read-back uses the caller’s context](/home/paulca/.cache/p1682-m2/internal/host/runrelay.go:84). |
| Astra P2-4: move/session exclusion overstated | **Partly resolved:** spec corrected; admission change remains the explicitly accepted follow-up. |
| Astra P2-5: unbounded wake-path reads under `passMu` | **Partly resolved:** limitation documented; deadlines remain the explicitly accepted follow-up. No additional unbounded call introduced by the round-3 fix diff found. |
| Fable P2-1: read-back shares the CAS deadline | **Resolved:** same fix as Astra P1-3. |

**P1: none introduced by this change found.**

**P2 — The spec still contradicts the corrected ordering and overstates its guarantee.**

Evidence: [line 9](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:9) says plans produces nothing pickup reads; [line 31](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:31) still requires plans after interactive. Both contradict the implemented order and the corrected explanation at line 13. [Line 15](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:15) also makes an unconditional session-age guarantee that the existing snapshot fallback does not establish.

Failure scenario: someone implementing or maintaining the stated tests restores the rejected ordering, or relies on authoritative session ordering where only note-processing order is guaranteed.

Fix: reconcile these passages with rev 4: plans before pickup; the worker lock prevents processing-order inversion, subject to the record source’s freshness. Qualify the corresponding [worker comment](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:125), re-pinning the envelope if changed.

Fault family: specification and enforced invariant disagree.

**P3 — Existing live-store fallback can make later reconcile notes older. Follow-up only.**

Evidence: [`viewStore`](/home/paulca/.cache/p1682-m2/internal/host/changeindex.go:133) falls back to the live store when the snapshot is incomplete. [`RecordView.Refresh`](/home/paulca/.cache/p1682-m2/internal/provision/recordview.go:145) refreshes changed or pending scopes while retaining others. [Index-bump failures are swallowed](/home/paulca/.cache/p1682-m2/internal/release/changeindex.go:185).

Failure scenario: the view retains session A, which has not been marked seen. Session B replaces it, but B’s index bump fails. An unrelated scope failure forces a live reconcile that observes and starts B. Once that scope recovers, the view can again supply A. With A’s grant still valid, `consider` replaces B; [cancellation happens before dialing A](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:414).

The lock correctly preserves **note order**; it cannot establish record freshness. This fallback behavior also exists on the base commit, so this is not a new blocker. Follow up with a deterministic fallback/recovery test and a freshness rule preventing snapshot rollback.

Fault family: session ordering must preserve current authoritative admission.

The pickup recovery test faithfully models the round-3 failure: [the write lands, waits for cancellation, and subsequent reads reject expired contexts](/home/paulca/.cache/p1682-m2/internal/host/markerfast_workers_test.go:138). Its synchronous launcher asserts one launch. Recovery retains bounded reads, and execution remains detached from the pickup deadline.

I found one production caller of interactive `consider`, under the lock, and one production note source through reconciles serialized by `reconcileMu`. There is no separate interactive boot caller. Beyond the accepted move/session issue, I found no additional freshness regression from the leg reorder: [held wakes refresh their own build state](/home/paulca/.cache/p1682-m2/internal/host/buildstate.go:828).

Census verdicts:

- **`runsWorker.pickupOwned`: APPROVE.** Same request key, validation, replica and duty checks, and detached execution. Existing `legacy` / `accepted-legacy` disposition retained; digest verified.
- **`internal/host` envelope: APPROVE.** No new input authority or weakened admission gate found. Recomputed the Linux amd64/arm64 envelope: **matches**.
- **`bucketRunSink.Pickup`: APPROVE.** Same `RunPick` transition; class `record-writer`, kind `key:SetRecordRun` unchanged. Digest matches.
- **`runsWorker.closeInterrupted`: APPROVE.** Same result write and `RunFinish` transition; class and kind unchanged. Digest matches.

Reviewed commit `7901ddc128f78633b6b00bc4bdc6cf6180f6bd7f`. Whitespace and changed-file formatting checks pass. Targeted tests could not start because the read-only sandbox prevented Go from creating its work directory; no test-pass claim is made. No files edited or subagents spawned.

**READY AFTER FIXES**
