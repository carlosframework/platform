- **R1-1 (P1): resolved.** Serializing registry reads, publication and sweep closes the stale-map race.
- **R1-2 (P2): resolved.** Exactly-once reservation cleanup remains sound.
- **R1-3 (P2): resolved.** The restart witness closes established connections and exercises re-registration.
- **R1-4 (P2): resolved.** Production-cap saturation and separate SETTINGS/WINDOW_UPDATE checks remain specified.
- **R1-5 (P2): resolved.** The unsupported TLS claim remains withdrawn.
- **R2-1 (P1): resolved.** The mutex inside every `Reload` fixes publication ordering; the regression witness needs the P2 correction below.
- **R2-2 (P2): partly resolved.** The `ModifyResponse` classification is correct; the replacement backstop witness still exercises body cleanup.

1. **P2 — §8.2 case 12: the non-hijacking wrapper does not isolate the backstop.**

   **Evidence:** [Spec:1070](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md:1070) expects the unsupported-hijacking return. But the edge unconditionally installs `countingWriter` at [edge.go:2009](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/internal/edge/edge.go:2009). Its `Hijack` returns a plain `fmt.Errorf` when the underlying writer lacks hijacking ([usagemeter.go:138](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/internal/edge/usagemeter.go:138)). That error does not match `http.ErrNotSupported`: the proxy installs its body closer before returning through the generic hijack-error branch ([reverseproxy.go:854](/home/paulca/.local/go-dist/src/net/http/httputil/reverseproxy.go:854), [reverseproxy.go:860](/home/paulca/.local/go-dist/src/net/http/httputil/reverseproxy.go:860)).

   **Failure scenario:** Body cleanup races the request-context backstop. The first-releaser assertion becomes nondeterministic, and cleanup still works with the backstop disabled.

   **Fix:** Use a test writer whose `Hijack` explicitly returns `http.ErrNotSupported`, which the edge wrappers propagate unchanged. Assert the body stays open until request cancellation, then assert `AfterFunc` releases it. Qualify §4.6.2’s table to distinguish unsupported hijacking from other hijack errors.

   **Fault family:** R2-2 — cleanup-witness accuracy.

2. **P2 — §8.2 case 18: the stated schedule does not deterministically reject rev 2.**

   **Evidence:** [Spec:1113](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md:1113) starts B, then resumes A. Both proposed hooks occur after registry reads. A hook “never firing” does not establish that B reached lock acquisition. The existing unsynchronized publication is at [edge.go:1234](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-tunnel-websockets-471/internal/edge/edge.go:1234).

   **Failure scenario:** Without the mutex, A can finish publication and sweep before B runs. B then publishes the revoking map and closes the socket. Every final assertion passes despite the missing serialization.

   **Fix:** Add a deterministic contention assertion while A is paused—for example, assert `reloadMu.TryLock` fails—and explicit barriers around publication, sweep and fingerprint recording. Verify that removing the lock fails the witness without depending on scheduling delays.

   **Fault family:** Regression coverage for the R1-1/R2-1 tenancy invariant. The serialization mechanism itself is sound.

READY AFTER FIXES