Reviewed `03ff5d17..d3eb89cc99cbb2845a9f96868566856f9f8c7319`, round 1. No P1 findings.

- **P2 — Task 2 / witnesses: the restore test does not exercise the finalization gate.** At [hadepartures_trash_test.go:140](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_trash_test.go:140), restoration happens on the first `ha_departure_trashed` log. The subsequent rescan encounters the restored app and blocks before finalization. This test would therefore still pass if the new `departureTrashed` recheck at [hadepartures_scan.go:488](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_scan.go:488) were removed.
  
  **Failure scenario:** restoration after the rescan, during finalization, has no regression witness. **Fix:** restore through the existing `dr5HookedStore` on the final edges GET, following [hadepartures_dr5_test.go:685](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_dr5_test.go:685). Assert that the hook fires, the gate logs revocation, and the edges record remains. **Fault family:** discharge evidence must remain valid immediately before edges deletion.

- **P3 — Task 2: the “normal departures read nothing” comment is too broad.** [hadepartures_scan.go:410](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_scan.go:410) assumes every live app has a local route. Live hosts outside this box’s pool do not. `ScanPass` calls `trashed` before checking adoption eligibility, so these hosts now incur a marker GET, memoized per app per pass.
  
  **Scenario:** the existing DR-5 named-pool hosts on a shared-pool-only box take this path without being trashed. **Fix:** narrow the comment to hosts with a matching local route and document the additional reads for other hosts. **Fault family:** request-cost documentation must match the executed path. Keep this on the follow-up list.

Task assessments:

| Task | Assessment |
|---|---|
| 1 — Shared rule | Approve. Matches reconcile’s marker-present/production-clear decision, including nil keys. Fleet drain retains its capable-survivor and movability gates. |
| 2 — Departure scan | Implementation approved; witness correction above required. Lock identity and expiry checks remain. Matching local routes retain the adoption path. The finalization gate rereads trash state and revokes restored discharges. |
| 3 — Drain acknowledgement | Approve. A verified deterministic group reference and enrolled departure are required. Enrollment requires termination proof. Fixed, unknown and self references fail closed; atomic lookup handles late controller arming. |
| 4 — Close-lost | Approve. Listing is journaled before closure; failure leaves the transaction open. Missing validated references retain the previous closure path. No edges deletion is introduced. |

The incident witness uses production departure wiring and preserves the pre-fix stall case. Drain witnesses combine that controller with simulated peer acknowledgements. The restore witness needs the correction above.

Census decisions for the specified tip:

| Unit or envelope | Verdict and evidence |
|---|---|
| `Engine.closeLost` | **Approve** — [roll.go:1557](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/grouproll/roll.go:1557), through line 1642: operator-side listing and journal reads; no bucket write. |
| `runAgent` | **Approve** — [agent.go:1329](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/agent.go:1329): callback wiring only; existing authority disposition retained. |
| `Controller.unservedRevoked` | **Approve** — [hadepartures_scan.go:479](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_scan.go:479): restores revoke discharge; failures retain work. |
| `armHADepartures` | **Approve** — [hadepartures_wiring.go:113](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_wiring.go:113): existing deployment store and reconcile release key. |
| `Controller.ScanPass` | **Approve** — [hadepartures_scan.go:235](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_scan.go:235), through line 395: identity, expiry and independent rescan preserved; no lock mutation for trashed hosts. |
| `Controller.complete` | **Approve** — [hadepartures_scan.go:732](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_scan.go:732), through line 869: conditional deletion remains behind revalidation; changed count excludes discharged hosts. |
| New `Controller.trashed` | **Approve**, accepted-legacy — [hadepartures_scan.go:415](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_scan.go:415): local route lookup and bounded existing app-state reads; errors return false. |
| `internal/grouproll` envelope | **Approve** — [roll.go:1592](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/grouproll/roll.go:1592), helper through 1642; [text.go:29](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/grouproll/text.go:29). No new root authority. |
| `internal/host` envelope | **Approve** — units above plus [PeerDeparted:528](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_scan.go:528), [armedPeerDeparted:77](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadepartures_metrics.go:77), and [publishAndAck:582](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/host/hadrain.go:582). Termination proof remains required. |
| `internal/provision` envelope | **Approve** — [reconcile.go:327](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/provision/reconcile.go:327): equivalent shared-helper substitution. |
| `internal/release` envelope | **Approve** — [trash.go:102](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-1192/internal/release/trash.go:102), through line 127: existing marker and signed-flag readers; no new filesystem or executable input. |

`git diff --check` passed. Targeted Go tests could not start: the read-only sandbox refused creation of Go’s build directory. Runtime and census-test results remain unverified. No files were changed.

Apply the P2 correction without reopening review, under the brief’s stopping rule.

**READY AFTER FIXES**