Reviewed the [plan](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/docs/superpowers/plans/2026-11-17-region-ha-storage-generations.md), rev-4 spec, referenced code and witness at `224a0133c215ca617f0161d91af2818bd24d5ea1`. No files changed, subagents spawned or tests run. References below were verified against the requested sources.

1. **P1 — Task 4: the writer’s health check stops working after `Replicate`.**

   Plan:143 requires every generation-client request to check `h.Err()`. But `Replicate` transfers ownership and spends `Held` before returning (`internal/lease/lease.go:423`, `:450`); `Held.Err()` then returns `ErrSpent` (`:261`).

   **Failure:** subsequent uploads, compaction, retention and final synchronization fail despite a healthy lease.

   **Fix:** give the writer a health check tied to the transferred lease/renewer, preserving the public spent-handle restriction. Test a write and final synchronization **after** `Replicate` returns, followed by refusal after lease loss.

   **Invariant:** §5.1’s confined writer remains usable throughout its ownership.

2. **P1 — Tasks 2 and 4: the prescribed client path introduces a double slash.**

   `Prefix` returns `<loc>/<generation>/` (plan:92), and Task 4 requires the inner client’s `Path` to equal that prefix (plan:143). `newReplicaClientForUID` assigns the supplied path unchanged (`internal/lease/endpoint.go:145`). Litestream appends `/` when opening and writing files (`litestream@v0.5.14/s3/replica_client.go:655`, `:703`).

   **Failure:** copies reside at `g-N/0000/...`, while the client accesses `g-N//0000/...`. The copied start becomes invisible to that client, defeating restore/continuation.

   **Fix:** distinguish the slash-terminated object prefix from the slashless replica-client path. Check the normalized path and test exact S3 keys through the real client.

   **Invariant:** G3, the restored and replicated positions start from the copied history.

3. **P1 — Global Constraints / Task 12: `ha_floor` is not the claimed hard rollout gate.**

   Plan:20 assumes raising `ha_floor` prevents a group roll below it. In fact, `grouproll.Floor` records a below-floor release as a reason (`internal/grouproll/floor.go:164`) and returns `dr4`, without an error (`:186`). The roll proceeds on a nil error (`internal/grouproll/roll.go:780`); DR-4 permits a lock-free member to proceed (`internal/grouproll/dr4.go:76`).

   **Failure:** a lock-free member can roll below slice 0, return to service, and later take an expired generations lock using the old HA table. That binary ignores `carlos_generation` and restores root history.

   **Fix:** add an enforced generations floor that refuses such rolls/replacements and covers every serving member. Test a lock-free below-floor candidate. Publishing a capability alone does not enforce admission.

   **Boundary:** §9’s old-binary fence. Deviation (a) is unsafe as currently justified.

4. **P1 — Task 1: the marker-consumer migration misses operational readers.**

   Plan:78 limits the `Lock.Release` replacement to `hafresh` and `lease`. Other consumers remain dependent on that field:

   - `internal/activator/haduties.go:66`: a released host’s scheduled duty becomes `Defer`.
   - `internal/activator/handover.go:460`: a generations release is refused.
   - `internal/activator/haadopt.go:66` and `internal/host/hadepartures_scan.go:46`: release identity is unrecognized.
   - `internal/activator/poolwithdrawal.go:190`: release confirmation fails.

   Several also compare the owner with `MarkerOwner(m)` exactly, so replacing the field access alone still rejects `;gen=1`.

   **Failure:** normal generations releases strand duties, adoption or withdrawal.

   **Fix:** inventory marker consumers repository-wide; centralize format-aware marker/owner validation; test duties, departure adoption, handover and withdrawal with both formats.

   **Invariant:** additive lock formats preserve existing HA lifecycle behavior.

5. **P1 — Tasks 1 and 5: generations format is not made sticky across every acquire.**

   Plan:69 makes `GenName` an optional acquire argument; plan:171 allows acquiring without it and stamping later. The unchanged adoption caller acquires and releases without going through `restoreHA` (`internal/activator/haadopt.go:322`, `:368`).

   **Failure:** an ordinary take can temporarily—or an adoption permanently—replace a generations lock with a plain HA lock/marker. A crash before `StampGenerations` leaves that downgrade visible. A slice-0 binary can then acquire it and restore root data.

   **Fix:** derive generations mode from the classified lock inside **each CAS round**, independently of the switch and optional caller arguments. Derive the new name from that round’s next lock generation. Preserve the mode through renewal, transfer, release and late-acquire cleanup. Test adoption and a crash immediately after acquire, before any head read.

   **Boundary:** §9’s old-binary fence must survive every lock write.

6. **P1 — Task 8 / Review Focus 4: old CLI reads can mix generations.**

   Plan:33 explicitly permits an unbound GET to resolve the current head per request; plan:236 implements that fallback. Existing clients send coordinate-only list and GET requests (`internal/dbdoor/client.go:101`, `:143`) and ignore an added JSON field.

   **Failure:** an old client lists one generation, head switches, and a later listing or download reads another. The protocol provides neither binding nor a generation-change refusal. The stale-`gen` test exercises only upgraded clients.

   **Fix:** refuse unbound downloads of generations hosts and require a binding-capable protocol. Preserve legacy behavior for root-layout hosts. Test the actual old request sequence across a switch.

   **Invariant:** G4, one reader uses one generation. The old-CLI case is not acceptable as written.

7. **P1 — Tasks 2, 3, 5 and 8: several prescribed tests conflict with the prescribed behavior.**

   These are test-contract failures, not additional production-safety findings:

   - **Task 2, plan:92/96:** `Valid` accepts claim-generation names accepted by the existing helpers, but must reject `g-42`. Claim generation `"42"` passes today’s component checks (`internal/hostbox/writer.go:82`, `internal/genselect/select.go:109`). **Fix:** separate strict HA-name validation from claim compatibility. **Invariant:** unchanged claim-prefix behavior.
   - **Task 3, plan:119:** L9 `[1..12]` plus L0 `[10..10]` cannot restore to 10 after excluding L9. `CalcRestorePlan` requires a contiguous start and returns `ErrTxNotAvailable` (`litestream@v0.5.14/replica.go:1549`, `:1589`). **Fix:** add a base such as L9 `[1..9]`, then verify replication continues at `T+1`. **Invariant:** G3.
   - **Task 5, plan:171/176:** the switch-off path explicitly GETs head, while its test requires zero added requests. **Fix:** account for that GET, and reuse its result instead of reading head again in `StartGeneration`. **Invariant:** accurate request accounting.
   - **Task 8, plan:236/241:** later listings send the bound generation, and `dbReplica` then calls `BindReplica` without reading head. A head switch therefore cannot make that listing return g-2 as the test requires. **Fix:** test that bound listings stay on g-1; separately define and test any explicit restart condition. **Invariant:** G4.

8. **P2 — Task 9: deleting the current version does not retire the key.**

   Plan:260 deletes each current version by version ID. `DeleteVersion` performs an exact-version deletion (`internal/lease/versioned.go:269`); the fake likewise removes that version and exposes the remaining version stack (`internal/lease/leasetest/bucket.go:325`).

   **Failure:** an overwritten key’s older version becomes current again. It remains visible and no longer qualifies as noncurrent data for lifecycle expiry. Retirement can leave old data behind, particularly after a partial attempt.

   **Fix:** specify retirement that leaves keys logically deleted without exposing older versions, while retaining the generation eligibility checks. Test multiple versions, partial failure and a later take retrying retirement. Make the pre-trim history an explicit input.

   **Invariant:** §8’s retired generations cease to contain current objects.

9. **P2 — Task 6: the G4 guard misses other construction routes.**

   Plan:201 checks named constructor references and `newReplicaClient` calls. It does not cover `newReplicaClientForUID` (`internal/lease/endpoint.go:131`) or direct `ReplicaClient` construction.

   **Failure:** a new root-prefix reader can pass the guard without using the resolver.

   **Fix:** resolve imports by package identity, cover constructor aliases and composite literals, restrict the lower-level helper too, and add negative fixtures demonstrating each prohibited construction.

   **Invariant:** G4’s guard detects direct reader construction.

10. **P2 — Tasks 3, 4 and 11: the tests leave important guarantees unproved.**

    The overwrite test changes the source **after** copying (plan:123), which also passes for an unpinned copy. The fake accepts a copy without a version ID by selecting the current source (`internal/lease/leasetest/s3server.go:435`). Its handler also lacks `DeleteObjects`, which Litestream retention calls (`litestream@v0.5.14/s3/replica_client.go:1083`).

    **Failure:** tests can miss loss of version pinning or fail to exercise real retention.

    **Fix:** overwrite between listing and copying; assert the selected version’s bytes. Test retention through a capable fake or MinIO and verify deletion occurred. Add explicit cases for the >5-GiB refusal, failed pagination, oldest-live-binary refusal and continuation at `T+1`.

    **Invariants:** G3, confined retention, and §12’s compatibility witnesses.

11. **P2 — Task 6: `HasReplica` needs an explicit head-present rule.**

    Plan:196 only says to resolve first. Existing `HasReplica` returns false when no LTX files are listed (`internal/lease/check.go:414`, `:441`). Spec:127 requires “no replica” only when head is absent and root is empty.

    **Failure:** an empty generations head can still be reported as no existing lineage.

    **Fix:** specify and test that `HeadFound` prevents a false answer, including an empty first generation and an unexpectedly empty non-first generation.

    **Invariant:** §6.1’s seed-placement existence check.

No P3 findings. The >5-GiB refusal is a safe scope cut if enforced before copying. I found no newly introduced per-box polling loop.

The P1s have several causes. Refusing unbound old-client reads and below-floor rollout removes those compatibility cases; refusing generations adoption until format preservation is implemented removes that adoption case. The writer lifecycle, path construction and marker-consumer failures affect ordinary operation and require correction. Keep switch-on blocked and take these findings and cuts to Paul; this plan’s single review round is spent.

**NOT READY**