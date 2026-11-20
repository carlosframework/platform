Round-1 dispositions:

- **R1-1, P1 — resolved:** Task 16 now requires fail-closed guards at every record-retirement and app-purge entrance.
- **R1-2, P1 — resolved:** Task 15 releases the record lock before `finishSeed`, with a lifetimes-enabled handler test.
- **R1-3, P1 — resolved:** Task 5 explicitly dispatches upload readiness by seed kind and tests a two-box region.
- **R1-4, P2 — resolved:** Task 16 includes trashed fleet apps in snapshot sweeping.
- **R1-5, P2 — resolved:** Task 16 refuses deletion of every aborted fleet file seed, regardless of reason.

Reviewed the requested plan revision. Checkout HEAD differs from the requested commit only by the round-2 brief. No files changed or tests run.

1. **P1 — Task 10 / D5 / G4: the current mint layout cannot prove cleanup of the retired row’s database.**

   **Evidence:** [Plan:396](/Users/paulcampbell/github.com/carlosframework/platform-fleet-seeded-create/docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:396) chooses exactly one purge path from the current layout reader, after retirement has discarded the row. That reader consults the latest layout intent, not the retired row’s location ([layoutleg.go:840](/Users/paulcampbell/github.com/carlosframework/platform-fleet-seeded-create/internal/host/layoutleg.go:840)). Layout migration enumerates existing registry rows ([pass.go:323](/Users/paulcampbell/github.com/carlosframework/platform-fleet-seeded-create/internal/layout/pass.go:323)); it cannot migrate a row already removed. Purging an absent directory succeeds ([seedplace.go:343](/Users/paulcampbell/github.com/carlosframework/platform-fleet-seeded-create/internal/activator/seedplace.go:343)).

   **Failure scenario:** A fleet seed leaves local data in the flat layout and is aborted before replication. Its row is retired. Before the next rollback pass, the layout intent changes to nested. Rollback successfully “purges” the absent nested directory, finds both remote prefixes empty, and reports `rolledback`. The hostname is released while the flat database remains. The reverse layout change has the same problem.

   **Concrete fix:** Keep the proof in `rollbackFleetFileSeed`, but make it cover both supported local locations under the fence, refusing completion on any unresolved data or cleanup error. Alternatively, durably preserve the actual cleanup location before retiring the row and account for layout migration. Add a deterministic test changing layout between retirement and rollback, asserting that no report occurs while either location retains seed data.

   **Fault family:** Abandonment — hostname release requires proof that no local or remotely restorable seed data remains.

2. **P1 — Task 16: fleet upload still encounters the region-data-bucket prerequisite.**

   **Evidence:** [Plan:608](/Users/paulcampbell/github.com/carlosframework/platform-fleet-seeded-create/docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:608) explicitly skips region/data-bucket checks at **begin**. Its upload instructions change readiness and the destination store, but do not change the unconditional prerequisite in [apiinstanceimport.go:410](/Users/paulcampbell/github.com/carlosframework/platform-fleet-seeded-create/internal/console/apiinstanceimport.go:410): PUT refuses when `SeedData == nil` **or** `HibernateBucket == ""`, before reaching readiness dispatch.

   **Failure scenario:** A console with deployment storage and a ready customer fleet, but no regional hibernation storage, accepts begin and reserves the hostname. Every upload then refuses despite the fleet snapshot belonging in the deployment bucket. Task 16 explicitly supports operation without `SeedData` for sweep and finish, but the create-through-upload flow remains broken.

   **Concrete fix:** Explicitly scope this prerequisite to imports and region file seeds. Fleet file uploads must validate their deployment-store requirements instead. Add begin-through-PUT coverage with `SeedData=nil` and `HibernateBucket=""`, alongside regression coverage preserving the existing region/import refusal.

   **Fault family:** Admission consistency — a placement accepted at begin must remain uploadable under the same storage prerequisites.

No additional P2 or P3 findings.

Both fault families also appeared in round 1. Under stopping rule 2, these should not enter another incremental fix cycle without the prescribed decision. I recommend enforcing each invariant in one place, with the deterministic guard tests above; this does not require reopening the closed design.

**NOT READY**