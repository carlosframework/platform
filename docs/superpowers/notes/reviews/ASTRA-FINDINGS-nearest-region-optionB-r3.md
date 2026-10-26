NOT READY

1. **P1 — A marked, pre-activation allocation can publish over old data after `complete`.**

   Rev 4 blocks completion only for pending rows **from a pre-marking console** ([spec:43](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md:43)). But the marking console still admits today’s creates during initial incomplete mode, including non-home creates without a leftover-data check ([createleftovers.go:43](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/createleftovers.go:43)).

   Concrete sequence: a deleted hostname H retains its former owner’s replica in a non-home region. Before inventory, a new create for H successfully writes its previously absent mark and begins a lifetime allocation. The slot write succeeds; record publication fails, leaving the allocation pending ([lifetimes_create.go:107](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/lifetimes_create.go:107), [:370](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/lifetimes_create.go:370)). Inventory finds H’s data and retains its mark. `complete` nevertheless passes because this allocation came from the marking console.

   After activation, recovery’s “our slot, absent record” branch publishes it ([lifetimes_recovery.go:204](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/lifetimes_recovery.go:204)). Rev 4’s proposed mark-exists check passes. The new instance can restore the predecessor’s replica ([backend_exec.go:853](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/activator/backend_exec.go:853)). This is an actual post-activation data-exposure path; “never an unmarked publication” does not prevent it.

   **Concrete cut to discuss with Paul:** require a maintenance boundary for activation: stop admitting data creates, drain in-flight writers, and refuse completion while **any** allocation or retirement remains pending, regardless of writer version. Resume only after every console observes active mode. Add a witness for the sequence above. Per the round limit, stop here for that scope decision.

2. **P2 — The inventory-window freeze needs an executable boundary.**

   Refusing move API requests does not pause moves already running on unchanged boxes. The worker independently dispatches offline moves ([movespass.go:1149](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/host/movespass.go:1149)); staging, sealing and landing continue from record state ([movesoffline.go:416](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/host/movesoffline.go:416)). Likewise, a placement request already past the proposed top-of-function refusal can still reach its writes.

   **Fix:** make `begin` exclude new move/placement admissions and wait for admitted operations to finish; refuse to open the scan window with an unfinished move. Specify how consoles observe `begin`, `complete` and invalidation. This can accompany finding 1’s maintenance cut without changing boxes. The current “move attempted during the window” witness does not cover work already admitted.

3. **P2 — The reader premise is substantially correct for ordinary Option B operation, but its version-read explanation is inaccurate.**

   The inspected paths support current-data inventory:

   | Reader | Evidence |
   |---|---|
   | Litestream restore | [lease.go:533](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/lease/lease.go:533); its client uses [ListObjectsV2](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/s3/replica_client.go:1405) and [GET without VersionId](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/s3/replica_client.go:657). |
   | Promotion/mirror | [mirror.go:616](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/lease/mirror.go:616) lists current objects; [:683](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/lease/mirror.go:683) copies without a version ID. |
   | `db pull/query`, forwarding and dbreads | The console uses [ReadReplicaClient](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/apidb.go:492); the forwarding box wires [the same client](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/host/dbreads.go:154). |
   | Seeds | [seeddoer.go:28](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/seeddoer.go:28) reads replica coordinates; snapshot placement uses [storeSeedObjects.Open](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/host/seedwiring.go:27), ultimately [an unversioned GET](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/release/store.go:924). |
   | Offline stage/seal/land | [Stage](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/host/movesoffline_stage.go:174) mirrors current objects; [seal](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/host/movesoffline_seal.go:473) records the current listing; [landing](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/host/movesoffline_land.go:700) checks and restores that listing. |
   | Warm cache | [backend_exec.go:819](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/activator/backend_exec.go:819) requires a present database; absent-database metadata is purged before restoration. |

   However, **some readers can read noncurrent versions**: `SealedClient.OpenLTXFile` explicitly opens a pinned version ([sealedclient.go:147](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/moves/sealedclient.go:147)). That belongs to the generation/Phase 1 machinery, not the offline path described above. Claims and Phase 1 also have separate switches.

   **Fix:** explicitly bound Option B to the supported claims/Phase 1 configuration and correct §1’s attribution. Do not present current-only reads as a repository-wide property. I found no noncurrent-version fallback in the ordinary paths listed above.

4. **P2 — The current-object inventory omits seed snapshots.**

   Source 2 names configured replica prefixes and `moves/`, but boxes also read `seeds/<host>/<id>/snapshot.db` ([seedwiring.go:25](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/host/seedwiring.go:25)). Current seed records normally mark their hosts, so this omission alone is **not a demonstrated cross-owner leak**.

   **Fix:** include `seeds/` in the conservative inventory and test orphan snapshots. Otherwise document and prove why every surviving seed reference is necessarily covered by another inventoried source.

The round-2 migration exception is **cut correctly**. The placement cut fixes its steady-state bypass, subject to the transition boundary above. The broader inventory and rollback policy address their earlier root problems, but completion is not yet safe because of finding 1. Closing fleets is defensible for isolation: reconciliation separates placements, and both [database access](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/apidb.go:64) and [moves](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/apiinstancemove.go:83) refuse fleet routes.

**The plan is not buildable safely as written.** The remaining P1 calls for the activation scope cut with Paul, not another design-review round.

Reviewed at `62f019680df5abb5c143e7f36e3382311745499a`. Read-only; no files changed, tests run or live operations performed.