Reviewed `cdf98181..53c039755834feaf21bbd4934ec1f37e9555b17c`, round 1. No P1 found. Two P2 findings:

1. **P2 — Brief §4: the forwarding limitation also affects same-region HA.**  
   The [follow-up note, line 14](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-cap/docs/superpowers/notes/edge-held-streams-followups.md:14) describes the 64-slot restriction as cross-region only. However, HA forwarding calls `hopTo` at [forwardha.go:485](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-cap/internal/edge/forwardha.go:485), which acquires the same backhaul slot and retains it for the response’s lifetime at [edge.go:4847](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-cap/internal/edge/edge.go:4847).

   **Failure scenario:** 64 held streams forwarded to a same-region holder exhaust the sending edge’s allowance toward that box. Subsequent streams and ordinary requests receive 503 despite capacity remaining under the holder’s new caps. This is pre-existing behavior, not a new merge blocker.

   **Fix:** extend the follow-up to cover same-region HA forwarding; remove the implication that this matters only after cross-region latency routing. Include the shared path’s busy-client restriction at `edge.go:4717–4729`.

   **Fault family:** end-to-end capacity claims must account for intermediate admission limits.

2. **P2 — Brief §5: idle expiry races the 200-stream witness.**  
   The test sets a three-second idle period at [heldstream_e2e_test.go:603](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-cap/internal/activator/heldstream_e2e_test.go:603), then wakes once and allows thirty seconds for event delivery at [line 627](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-cap/internal/activator/heldstream_e2e_test.go:627). Meanwhile, its harness sweeps every 50 ms, and idle expiry stops the instance at `activator.go:6069–6083`.

   **Failure scenario:** on a loaded shard, some admissions or child handlers take longer than three seconds. The instance correctly sleeps before those browsers receive the event. Held streams cannot wake it, so the thirty-second wait cannot recover. This is a source-established flake risk; I could not execute the test here.

   **Fix:** control idle expiry in the witness. First observe all 200 events, then trigger expiry through a test-controlled sweep or clock and verify that sleep preserves every stream.

   **Fault family:** test success must depend on observed lifecycle transitions rather than scheduler speed.

**P3 — Brief §§1/3: minor sizing inaccuracies.**  
[heldbudget.go:49](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-cap/internal/edge/heldbudget.go:49) says 2 GiB gives the 1,000 floor; an exact 2 GiB input gives 1,024, as the new test correctly expects. Also, [heldbudget_linux.go:6](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-cap/internal/edge/heldbudget_linux.go:6) says Go raises the soft limit to the hard limit; this toolchain normally raises it to `Max−1` ([syscall/rlimit.go:30](/home/paulca/.local/go-dist/src/syscall/rlimit.go:30)). Readers predicting exact values get different results. Clarify nominal box RAM versus reported RAM and say “near the hard limit.” **Fault family:** sizing descriptions match the implementation. Follow-up only.

The remaining checks found no additional blocker:

- Budget division, guarded subtraction and integer clamp are sound. Linux initialization follows `syscall` initialization; the non-Linux implementation avoids Linux-only symbols.
- Channel registration and release balance, including the unmanaged return. Tunnel, fleet, replica and link delivery retain the tunnel mark; direct requests do not acquire it. The implemented cap conservatively aggregates all channel-delivered streams on one edge.
- The 250-stream limit, 128-upgrade cap and full-channel waiting behavior match the code. Memory measurements were not independently reproduced.
- Wake, close and leg cancellation scan streams during lifecycle transitions. Event delivery has no shared-set scan; idle checks are constant-time per stream. Rate slots return at response headers.
- The tunnel witness exercises actual delivery and retry refusal. The unit witnesses cover arithmetic, host/box boundaries and channel-slot reuse.

Targeted tests could not start because the read-only sandbox denied Go’s work-directory creation. `GOCACHE` was unset. No full suites, cross-builds or census tests ran. `git diff --check` passed; no files changed.

**Census verdicts**

- **APPROVE — `Edge.serveHeld`.** Reviewed [heldstream.go:334](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-cap/internal/edge/heldstream.go:334) through line 370 and the context-marker producers. The change adds in-memory accounting; route ownership checks, activator admission and proxy selection remain intact. No new tenant-controlled root input is followed.
- **APPROVE — `internal/edge` envelope.** Reviewed the changed configuration, registration, release and budget functions, including `heldbudget_linux.go:9–18` and `heldbudget_other.go:1–7`. New reads obtain kernel memory information and this process’s resource limit. No new file, executable or tenant-selected input is opened, and no authority check is weakened.

**READY AFTER FIXES**