- Round 1 P1 1 — **Partly resolved:** shared consumers at `begin` are protected; consumer changes can still exempt an open region’s bucket.
- Round 1 P1 2 — **Resolved:** completion checks the window identity, and listings carry that identity.
- Round 1 P1 3 — **Resolved:** the mapper is layout-owned; read-only reproduction of the guard found no violations.
- Round 1 P2 4 — **Resolved:** the reported malformed flat filenames now become unmapped, with mapper and completion witnesses.
- Round 1 P2 5 — **Resolved:** pools are excluded under the brief’s accepted ruling; examined regions and fleets come from the frozen roster.

**P1 — Consumer changes can preserve the roster while invalidating a fleet’s inventory exemption.** Spec §3; Task 6. Carries forward round 1 P1 1.

At [hostsused_inventory.go:428](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:428), `complete` discards the current `FleetTargets` and `RegionTargets`, comparing only the combined target names. It then computes exemptions using the old mappings at line 437. Those exemptions skip both required listings and their hostnames at lines 445 and 487.

**Failure scenario:**

1. At `begin`, boxes `b1` and `b2` serve regions `ie` and `uk`, both using bucket A. Fleet `fx` uses bucket B.
2. Close `fx`; inventory both boxes and bucket A.
3. Change `b2` to use bucket B before completion. Its edges file publishes the actual configured bucket ([snapshot.go:34](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/edgesfile/snapshot.go:34)).
4. Every combined roster name remains unchanged: bucket A remains through `b1`, and bucket B was already present through `fx`.
5. `complete` accepts the roster, excuses bucket B using the frozen consumers, and activates region `uk`. A hostname whose only old data is in B remains unmarked and reusable there.

**Concrete fix:** Compare the consumer mappings as well as target names, refusing changed ownership with C10 before applying exemptions. Add an HTTP-door witness for this unchanged-target-set scenario.

**Fault family:** Fleet closure must not waive inventory for an open placement target—the same invariant as round 1 P1 1.

This recurrence triggers stopping rule 2, so the review stops here. Paul’s choices are to refuse consumer changes, cut fleet inventory exemptions, or centralize the consumer invariant with a guard test. I recommend refusing consumer changes with C10.

Reviewed commit `7e50272ab99abf09588ae82eb1a85e590dbe21a1`. No files changed; `GOCACHE` remained unset. Targeted Go tests could not start because the read-only sandbox blocked work-directory creation. No full suites ran.

**NOT READY**