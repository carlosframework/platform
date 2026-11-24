# Whole-branch review (Fable), console-addr-from-install

Reviewer: Fable (subagent), base 79075f0..tip d477bee8 (non-docs). Verdict: **READY AFTER FIXES**, no P1.

- **P2** A failed record write left a stale `exclusive: true` in force; the change path cleared the reload marker before the new record was written. **Fixed:** `run` persists first and clears the marker only after; `persist` removes the old record on a failed write, and sets the marker if that fails too (`TestConsoleFleetFailedRecordWriteDoesNotLeaveTheOldOne`).
- **P3-1** The edge does not refuse uid 0 itself (root's step does). Follow-up: it needs the Linux edge tests to stop using the runner's uid as the console's; left on the follow-up list.
- **P3-2** `noteConsoleFleet` never reset. **Fixed:** cleared on a socket call.
- **P3-3** `RuntimeDirClaimant` matched the line exactly. **Fixed:** `strings.Fields`, with trailing-space, CR and list cases.
- **P3-4** No test joined root's store writer to the edge's reader. **Fixed:** `TestReplicaConsoleRecordFromRootsStore` (rootrunner).

Checked, no finding: token paths (env untouched; socket uid via request context; keep-alives off; 502 without fallback; route scan skips socket routes), concurrency, the console's `OPTIONS *` and `LocalAddrContextKey`, the additive wire shape, the Go rules. Cross-compiles for darwin, windows, linux arm64 and amd64.
