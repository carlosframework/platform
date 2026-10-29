R1-1 (P1): **Resolved.** Applying overrides at status time excludes 412 and 416 while preserving their existing headers.
R1-2 (P2): **Partly resolved.** The proxied-route exception and tests are added, but §4.4 still opens with the incorrect blanket claim.

1. **P2 — §4.3: the proposed writer violates the required header-map ownership rule.**

   The [design:199](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/specs/2026-10-29-static-headers-design.md:199) explicitly modifies the shared header map. [AGENTS.md:443](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/AGENTS.md:443) requires a header-editing wrapper to own its map; [compress.go:169](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/compress.go:169) explains the separation.

   **Failure scenario:** a builder follows §4.3 literally and implements a wrapper that fails this repository requirement. The status restriction itself fixes the original leak; I found no new wire-level corruption from these five overrides.

   **Fix:** specify a private map initialized from the underlying headers. Let `ServeContent` edit it, apply overrides only for 200/206/304, then synchronize it downward—including deletions—before forwarding the status. Preserve the existing compressor and meter order.

   **Fault family:** response-writer header ownership.

2. **P2 — §4.3: `ResponseController` unwrapping does not preserve `io.ReaderFrom`.**

   The [design:201](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/specs/2026-10-29-static-headers-design.md:201) says unwrapping is sufficient for both optional interfaces. Go’s [responsecontroller.go:26](/home/paulca/.local/go-dist/src/net/http/responsecontroller.go:26) provides no `ReaderFrom` operation; [io.go:414](/home/paulca/.local/go-dist/src/io/io.go:414) checks that interface directly.

   **Failure scenario:** wrapping a writer that implements `ReaderFrom` with an `Unwrap`-only wrapper hides that interface from `io.Copy`. Unwrapping also does not make a direct `http.Flusher` assertion succeed.

   **Fix:** explicitly omit `ReaderFrom` and let copying pass through `Write`, matching [gzipWriter](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/compress.go:178) and [countingWriter](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/usagemeter.go:98). Specify flush forwarding separately, ensuring an implicit 200 passes through the status hook before flushing.

   **Fault family:** response-writer interface preservation.

3. **P2 — §4.4: finish the R1-2 qualification.**

   The [opening paragraph:217](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/specs/2026-10-29-static-headers-design.md:217) still says no static response is stored today. Tunnel selection precedes the static handler at [edge.go:805](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:805), and current [cache eligibility:2072](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:2072) admits static-kind routes.

   **Failure scenario:** a static-kind tunnel backend returns `max-age=300`; its response can currently be stored, contradicting that paragraph despite the correction below it.

   **Fix:** limit the opening claim to responses produced by the local static-tree handler. Retain the documented proxy behavior change and bypass tests.

   **Fault family:** compatibility accounting—route kind does not identify the producing handler.

No P1 remains. Fix these P2s without reopening review. Reviewed commit `45a7e0533446cf9b94111b09ce2dedada1908fd1` against the specified base and Go 1.26.10 source. No files changed; no test suites run.

**READY AFTER FIXES**