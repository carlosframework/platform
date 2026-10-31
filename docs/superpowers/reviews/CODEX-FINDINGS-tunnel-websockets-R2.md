- **R1-1 (P1): partly resolved.** Tenancy tracking covers ungoverned accounts, but concurrent Reloads can bypass invalidation.
- **R1-2 (P2): resolved.** Reservation ownership, exactly-once release and request-context backstop cover terminal paths.
- **R1-3 (P2): resolved.** The restart witness closes established connections and exercises real-loop re-registration.
- **R1-4 (P2): resolved.** The constants, production-cap witness and separate SETTINGS/WINDOW_UPDATE checks address the finding.
- **R1-5 (P2): resolved.** The TLS finding is correctly withdrawn against the pinned implementations.

1. **P1 — §4.6.1: concurrent Reloads can skip a tenancy-revoking map.**

   **Problem and evidence:** The proof at [spec:570](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md:570) synchronizes admission with the sweep, but leaves publication outside that lock. `Reload` has no serialization, and publishes at [edge.go:1234](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/internal/edge/edge.go:1234). The watcher and SIGHUP handler invoke it independently ([edge.go:2865](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/internal/edge/edge.go:2865), [edge.go:3912](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/internal/edge/edge.go:3912)).

   **Failure scenario:** SIGHUP Reload A builds an authorized map, then pauses. Ownership changes. Watch Reload B publishes a map refusing the host, then pauses before its sweep. A publishes its stale authorized map. Both sweeps now consult that map and retain the old socket. B then records the new fingerprint as handled ([edge.go:2873](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/internal/edge/edge.go:2873)); subsequent unchanged polls skip Reload. The socket survives the Reload that revoked its tenancy.

   **Fix:** Serialize Reload from snapshot acquisition through swap and sweep, or make publication and invalidation against that published snapshot atomic with admission. Add a deterministic witness for this two-Reload interleaving.

   **Fault family:** R1-1 — an open socket cannot outlive its admitting tenancy. This remains P1 for the second consecutive round.

2. **P2 — §§3.5 and 4.6.2: `ModifyResponse` failure is incorrectly classified as dropping the body.**

   **Problem and evidence:** [Spec:208](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md:208) says this path leaves the body unclosed; [spec:629](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md:629) assigns cleanup to the backstop. Go 1.26.10’s helper explicitly calls `res.Body.Close()` before invoking the error handler ([reverseproxy.go:395](/home/paulca/.local/go-dist/src/net/http/httputil/reverseproxy.go:395)).

   **Failure scenario:** A failing `ModifyResponse` releases through the wrapped body immediately. A witness using this path therefore does not establish backstop-only cleanup.

   **Fix:** Correct the evidence and table. Exercise the backstop using a genuine unclosed-body path, such as upgrade-type mismatch or unsupported hijacking.

   **Fault family:** Cleanup-witness accuracy. The reservation mechanism itself remains sound.

NOT READY