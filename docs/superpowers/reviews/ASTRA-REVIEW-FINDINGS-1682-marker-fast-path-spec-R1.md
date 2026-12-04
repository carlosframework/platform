Reviewed round 1 at `6632d2a8bf265b493915cc5f65f33865da9c4e31`. References below are verified against that commit. Concurrent working-tree edits are excluded. I edited no files.

1. **P1 — Cached eligibility bypasses validation of the fresh record.**

   **Evidence:** The [spec:32](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:32) requires a judged read plus journal/trash checks. Reconcile additionally checks shape, replica admission, channel, scope and ownership before noting markers ([reconcile.go:1380](/home/paulca/.cache/p1682-m2/internal/provision/reconcile.go:1380), [reconcile.go:1423](/home/paulca/.cache/p1682-m2/internal/provision/reconcile.go:1423)). The lifetime judge checks incarnation authority, not those predicates ([lifetime.go:121](/home/paulca/.cache/p1682-m2/internal/provision/lifetime.go:121)); worker ownership checks only the existing route’s provisioning, account/app and activator management ([runs.go:162](/home/paulca/.cache/p1682-m2/internal/host/runs.go:162)).

   **Failure scenario:** An eligible record changes pool, placement or shape while retaining its lifetime and an existing route. The fast path reads its new marker and can pick it even though a fresh reconcile would exclude that record. An empty channel alone demonstrates the missing validation.

   **Fix:** Apply reconcile’s shared record-validation and current box-scope predicates to every fresh candidate before dispatch. Test mutations of already-eligible records while reconcile is blocked.

   **Fault family:** Fresh-record admission must preserve reconcile’s validation and tenancy boundaries.

2. **P1 — A host-only set can authorize a different record from the one reconcile selected.**

   **Evidence:** Eligibility stores only `Has(host)` ([spec:25](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:25)). Reconcile keeps the first in-scope record for a duplicate host and skips the other ([reconcile.go:1451](/home/paulca/.cache/p1682-m2/internal/provision/reconcile.go:1451)). Legacy records without incarnation slots can both pass the lifetime judge ([lifetime.go:127](/home/paulca/.cache/p1682-m2/internal/provision/lifetime.go:127)).

   **Failure scenario:** Records A and B name the same host; reconcile selects A, while the existing registry route belongs to B. The set admits the host because of A. The fast path reads B through the registry’s account/app and acts on B’s marker, which reconcile skipped. The worker’s account/app check passes because both its record and route belong to B.

   **Fix:** Cache the selected record identity, including account/app and applicable lifetime identity, rather than a hostname boolean. Require the candidate to match. Add a duplicate-host test with the registry belonging to the skipped record.

   **Fault family:** Cached authorization must remain bound to the record that earned it.

3. **P1 — `Merge` preserves eligibility after a positively observed collision.**

   **Evidence:** The [spec:24](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:24) retains previous entries on partial scans and claims collisions change only on complete passes. Actual collision detection has no completeness condition ([reconcile.go:1830](/home/paulca/.cache/p1682-m2/internal/provision/reconcile.go:1830)); the instance loop skips a detected collision regardless ([reconcile.go:1895](/home/paulca/.cache/p1682-m2/internal/provision/reconcile.go:1895)).

   **Failure scenario:** Host H was eligible. A later pass reads both colliding records for H but encounters an unrelated read failure. Reconcile skips H, yet `Merge` retains H’s old eligibility. Its existing instance route remains, and neither a journal nor a tombstone need exist. The fast path continues acting on H.

   **Fix:** Distinguish unseen hosts from explicitly excluded hosts. Revoke observed exclusions even during partial passes; retain entries only where the pass supplied no contrary evidence. Test an observed collision alongside an unrelated read failure.

   **Fault family:** Positive exclusion evidence must revoke cached permission.

4. **P1 — An older session note can terminate a newer fast-path session.**

   **Evidence:** The [spec:42](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:42) preserves pending notes and relies on ID deduplication. Interactive deduplication checks only that ID ([interactive.go:277](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:277)). A different ID replaces the active host session ([interactive.go:327](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:327)), cancelling it **before** dialing the console ([interactive.go:402](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:402)). Console cleanup clears the marker before deleting its grant, and deletion can fail ([apiinteractive.go:606](/home/paulca/.cache/p1682-m2/internal/console/apiinteractive.go:606)).

   **Failure scenario:** Reconcile notes session A but has not dispatched it. A ends before pickup; its still-valid grant remains during delayed cleanup. Session B is admitted and picked by the fast path. The delayed pass then considers unseen A, accepts its grant and cancels B. The console’s subsequent refusal of A comes too late. `passMu` serializes this harmful order rather than preventing it.

   **Fix:** Before calling unchanged `consider`, ensure both dispatch paths cannot apply an older marker after a newer observation—for example, refresh pending notes through a shared judged-dispatch wrapper under serialization. Add the explicit `note(A) → considerNow(B) → pass(A)` test and assert B survives.

   **Fault family:** Stale observations must not replace newer session state.

5. **P2 — Network work under the shared worker lock lacks a complete deadline contract.**

   **Evidence:** Only candidate record reads receive an explicit bound in [spec:32](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:32). `pickupOwned` passes its caller’s context directly to `ReadRequest` ([runs.go:252](/home/paulca/.cache/p1682-m2/internal/host/runs.go:252)). Serial and tombstone reads likewise rely on caller contexts. AWS transport limits are inactivity limits, explicitly not whole-call deadlines ([stall.go:51](/home/paulca/.cache/p1682-m2/internal/rootaws/stall.go:51)).

   **Failure scenario:** A slow request read holds `passMu`, blocking the fast path and the ordinary worker backstop. Serial or tombstone reads can separately stall the sole polling goroutine. Bounding the preceding record GET does not bound these operations.

   **Fix:** Specify whole-call deadlines for serial, tombstone and worker dispatch operations, including ordinary-pass dispatch while holding the new lock. Define fail-closed registry-error handling. Test stalled reads and verify subsequent ticks and backstop dispatch recover.

   **Fault family:** Bounded progress while sharing worker locks.

6. **P2 — The cost model omits slot reads, and the one-tick latency claim is unproven at scale.**

   **Evidence:** The [spec:55](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:55) budgets one GET per host. With a non-nil judge, every successful observation reads the record and then its incarnation slot ([lifetime_judge.go:47](/home/paulca/.cache/p1682-m2/internal/provision/lifetime_judge.go:47), [lifetime_judge.go:77](/home/paulca/.cache/p1682-m2/internal/provision/lifetime_judge.go:77)); unstable observations can repeat both.

   **Failure scenario:** At 800 eligible hosts and an illustrative 100 ms per GET, eight concurrent observations need roughly 20 seconds for a normal scan, before additional marker work. The proposed single-host test does not establish the promised 2–3-second pickup on a large box.

   **Fix:** Correct the request budget and define a measured capacity/latency acceptance test with many hosts, concurrent markers and slow unrelated reads. Bound the candidate workload sufficiently to meet the stated target, or explicitly narrow that target.

   **Fault family:** Pickup latency and request cost must account for total scan work.

No P3 findings.

**NOT READY**
