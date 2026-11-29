- **R2-1 — resolved:** heartbeat-based termination is cut; no liveness observation authorizes revocation.
- **R2-2 — resolved:** every publication must match the durable mint-time `share_name`, including after unpublish.
- **R2-3 — partly resolved, remains P2:** §6.5 accepts the partition case, but other timing claims still contradict it.
- **R2-4 — partly resolved, remains P2:** numeric accounting is dropped and status checks are rate-bounded, but delivery still requires the removed budget witness.
- **R2-5 — resolved:** successful self-unlink is correctly specified as 204.

Reviewed revision `32c4547183f595c5567322e030bd2d5ae71b4cea` against `e210550b1`. The checkout’s later commit leaves the reviewed spec and implementation unchanged. No files edited, subagents spawned, or tests run.

The central serving approach holds. Hub admission checks link ownership and channel authentication, without requiring a CARLOS home box (`internal/edge/fleetforward.go:130`, `internal/edge/tunnel.go:497`). `linkProxy` supplies the publication header (`internal/edge/linkforward.go:34`); `Loop` applies `Mark`, including the upgrade shim (`internal/tunnelclient/tunnelclient.go:137,364`). A plain `ReverseProxy` therefore supports WebSockets through **`Loop`**; direct **`Serve`** needs an explicit `Mark` wrapper.

The person-only mint matches the existing gates and mint inventories. Conditional SQL inserts cover unpublished links and concurrent mints without relying on `planLock`; the existing person limiter serializes consumption under its mutex (`internal/console/authcli.go:228`). The name binding closes the sequential-publication escape. TLS fallback is now correctly acknowledged. No dependency on unmerged work was identified.

**P1 findings: none.**

1. **P2 — §3 goal 3, §6.5, §7: termination promises remain inconsistent.**

   **Fault family:** R1-3/R2-3 — durable revocation and truthful termination guarantees.

   **Evidence:** [Design:113](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/specs/2026-11-28-public-share-design.md:113) still promises termination within ten seconds plus one reload. [Design:450](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/specs/2026-11-28-public-share-design.md:450) says Ctrl-C revokes on the console “at once”; [design:494](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/specs/2026-11-28-public-share-design.md:494) promises “It stops by itself in 8 hours.”

   Synchronization is serial, not a ten-second completion deadline (`internal/console/links_sync.go:140–175`). Registry failure leaves revocation pending (`internal/console/apilinks.go:543–548`), and channel closure requires the hub’s auth update (`internal/edge/tunnel.go:558–613`). The proposed CLI expressly retries non-401 failures without stopping.

   **Failure scenario:** The console becomes unreachable while the CLI’s tunnel remains healthy. Eight hours pass and the ordinary CLI continues serving. Alternatively, Ctrl-C stops the local process but cannot record revocation on an unreachable console. Both are accepted by the revised mechanism but contradicted by these promises.

   **Concrete fix:** Apply Paul’s weaker guarantee throughout: remove the unconditional deadline from §3; qualify console revocation on successful receipt/commit; describe the lifetime as scheduled expiry rather than an unconditional serving cutoff. Keep local Ctrl-C shutdown distinct.

   Also correct §6.5’s “no console door accepts it”: the revoked link’s last credential intentionally remains accepted at **DELETE `/api/link`** to retry delivery (`internal/console/apilinks.go:58–65`). That narrow exception should remain.

2. **P2 — §11 and §12: delivery still requires the cut request budget.**

   **Fault family:** R1-5/R2-4 — lifecycle storage-request accounting.

   **Evidence:** [Design:552](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/specs/2026-11-28-public-share-design.md:552) requires testing “the store-call budget of §6.7,” while §6.7 explicitly says there is no numeric budget or call-count witness. [Design:565](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/specs/2026-11-28-public-share-design.md:565) likewise says the budget is written down and tested.

   Existing requests vary with account contents: `internal/console/plancaps.go:85`, `internal/console/server.go:5369`, and `internal/console/apex.go:166` perform the relevant listings and reads.

   **Failure scenario:** A builder following the delivery checklist must implement a witness whose required budget no longer exists, potentially restoring the requirement Paul explicitly cut.

   **Concrete fix:** Remove the budget witness from §11 and update R1-5’s disposition to record the final ruling. Retain the qualitative accounting and once-per-minute status-check requirement.

3. **P3 — §4.6: obsolete “disconnected” ending reason.**

   **Fault family:** Consistency with the removal of liveness-based termination.

   **Evidence:** [Design:350](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/specs/2026-11-28-public-share-design.md:350) lists `disconnected`, but §4.4’s complete ending conditions exclude disconnection.

   **Failure scenario:** Activity implementation or copy suggests a disconnect-triggered revocation that the design deliberately removed.

   **Concrete fix:** Remove that reason. A disconnected share later ended by the lifetime sweep is `expired`.

Apply the P2 text corrections without reopening review; keep the P3 on the branch’s follow-up list. No new termination mechanism is requested.

**READY AFTER FIXES**