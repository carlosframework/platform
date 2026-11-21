One P2; no P1 findings.

**P2 — The fallback test does not prove suspect-box avoidance.** [internal/edge/pathhop_test.go:310](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathhop_test.go:310)

- **Failure scenario:** If `backhaulTarget` incorrectly receives `wireHost`, the second request can dial the closed Betty listener again, then reach Carol through the correctly route-keyed connect fallback. Both response assertions and Carol’s request count still pass.
- **Fix:** Count Betty’s `DialContext` invocations. Assert one after the first request and no increase after the second. Keep the existing response assertions.
- **Invariant:** The initial suspect-box alternative must use the selected route’s identity, and the test must distinguish avoidance from another failed dial.

The remaining checks pass by inspection:

- Signing, SNI, certificate verification and connection pooling use `wireHost`; the outgoing Host remains `r.Host`. Holder cache operations, owner checks, alternatives, handover and drops use `routeHost`.
- The verified-hop refusal is the first decision in `backhaulRouteTo`, following only the existing atomic home-map load. The `backhaulTo` wrapper reaches it directly; no new path bypasses it.
- With `wireHost == routeHost`, existing callers retain their previous behavior, including log text and retry limits.
- The per-destination harness independently routes Betty and Carol. The backend echo observes Host and the verified client chain; holder tests inspect both cache keys and subsequent destination counts.

The targeted `TestBackhaulRouteTo` run could not start: the read-only sandbox prevented Go from creating its work directory. `GOCACHE` was left unset. No files were edited or full suites run.

READY AFTER FIXES