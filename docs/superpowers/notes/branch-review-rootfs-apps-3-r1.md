Reviewed the requested diff through `78fd0d8a`, round 1. Found three P1s and one P2.

1. **P1 — Database recovery: a replacement box can boot a previously served instance empty.**

   [activator.go:2583](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/activator.go:2583) permits an empty placeholder when `GoodVersion` is empty. That value lives in the local registry; a newly reconciled row on another box has no good-build history. Meanwhile, [rootfs_service.go:329](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/activator/rootfs_service.go:329) only logs a failed first replica upload and allows the instance to serve.

   **Failure scenario:** box A serves before its first successful upload, then fails. Box B acquires the lease with a fresh registry and no replica. Its empty `GoodVersion` admits an empty database for the existing instance. The same hole applies when an established replica disappears before replacement.

   **Fix:** distinguish first initialization using durable evidence scoped to the instance’s lifetime, checked under the lease before placing a database. Refuse missing replicas for previously initialized instances. Add a two-box test with independent registries.

   **Fault family:** database continuity—“never boot empty after serving.” The new evidence is the cross-box boundary; the local good-build guard cannot establish this invariant.

2. **P1 — Mixed versions: older boxes materialize rootfs records as binary rows.**

   [rootfs.go:172](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/rootfs.go:172) accepts a placement when any fresh box reports readiness, without requiring lifecycle support from every reconciler. [apiinstances.go:1668](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/apiinstances.go:1668) then publishes an ordinary schema-1 instance record with the new runtime field.

   At base `bf55f29e`, `DecodeRecord` ignores that unknown field (`internal/provision/maintenance.go:73`), and `RouteFor` creates a binary row (`internal/provision/reconcile.go:510`). Older boxes already publish the rootfs readiness bit.

   **Failure scenario:** a new console creates a rootfs instance during a rolling upgrade. An older box in the placement mints a binary row. Upgrading it does not repair the row: [reconcile.go:1739](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/provision/reconcile.go:1739) preserves the immutable runtime mismatch. Conversely, an older console can discard runtime during a typed rewrite; a fresh new box then also mints a binary row.

   **Fix:** enforce a compatibility barrier covering all writers and reconcilers, including replacement/joining boxes, before publishing rootfs records; alternatively use a representation that old readers demonstrably refuse. Test both version directions. A schema-number bump alone is insufficient because the old record reader does not enforce it.

   **Fault family:** runtime identity across version boundaries.

3. **P1 — Promotion floor: the check and publication use different pointer snapshots.**

   [rootfsfloor.go:44](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/rootfsfloor.go:44) discards the checked pointer’s ETag. After that check, [hostactivation.go:205](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/hostactivation.go:205) prepares the promotion; [systempointer.go:281](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/release/systempointer.go:281) rereads the pointer and uses that newer ETag without repeating the floor check.

   **Failure scenario:** a below-floor promotion passes while the channel is on v0.28.x, then pauses. Another console advances the channel to v0.29.0. The delayed request resumes, reads the v0.29.0 pointer during preparation, and successfully replaces it with the older release without an override. Its CAS succeeds precisely because it uses the second read. Systemd applies that signed downgrade as intended by the ruling.

   **Fix:** bind the floor decision to the exact pointer snapshot used for preparation and publication. Enforce it before reservation, reject changed snapshots, and cover the unreserved fallback too. Add an interleaved-promotion test.

   **Fault family:** rollback authorization must cover the state actually replaced.

4. **P2 — Rollback audit: the unreserved path drops the explicit override.**

   [hostactivation.go:262](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/console/hostactivation.go:262) calls `RollbackSystem` without forwarding `allowBelowRootfsFloor`. [systempointer.go:325](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-3/internal/release/systempointer.go:325) consequently constructs options containing only the actor.

   **Failure scenario:** an explicitly authorized below-floor rollback proceeds without a reservation—for example, when no host floor exists—but its signed pointer records no override.

   **Fix:** pass the complete promotion options through the fallback, preserving its expected ETag, and test an unreserved rollback with the override enabled.

   **Fault family:** preservation of operator authorization in the signed record.

Targeted tests could not start because the read-only sandbox prevented Go from creating its work directory. No full suites were run and no files were changed.

NOT READY