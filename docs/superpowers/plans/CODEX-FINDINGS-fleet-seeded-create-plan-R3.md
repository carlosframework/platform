- **R2-1, P1 — resolved:** Task 10 now requires fenced cleanup and verification of both local locations, with a layout-change guard test.
- **R2-2, P1 — resolved:** Task 16 replaces the unconditional upload prerequisite with `seedStorageRefusal`, shared with begin and tested without regional storage.

Reviewed the requested revision; HEAD adds only the round-3 brief. No files changed, subagents spawned, or tests run.

1. **P1 — Task 16: the fleet readiness path omits the console’s claim-control refusal.**

   **Evidence:** The planned [`seedFleetReady`](docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:595) checks the fleet boxes’ `HostClaimEnabled`, but not `s.cfg.HostClaim`. Begin and upload switch to that helper. The existing console refusal lives inside [`seedRegionReadyForEdges`](internal/console/seedfloor.go:43), which this fleet path bypasses. The earlier [`seedCommonRefusal`](internal/console/apiinstanceseed.go:94) checks request shape only. Meanwhile, [`finishSeed`](internal/console/seedfinish.go:61) explicitly refuses a claim-enabled console, and [`StartSeedsPass`](internal/console/seedsweep.go:67) disables sweeping there.

   **Failure scenario:** A claim-enabled console serves a one-box fleet whose box has claim control disabled and satisfies the new floor. The planned checks admit a fleet file seed. An abandoned upload receives no deadline cleanup; even a box’s successful `rolledback` report cannot finish the record. This contradicts the plan’s explicit exclusion of claim-enabled consoles.

   **Fix:** Make `seedFleetReady` return `seedClaimConsoleRefusal()` immediately when `s.cfg.HostClaim` is true, shared by begin and PUT. Add handler tests with a claim-enabled console and an otherwise-ready, claims-disabled fleet box, asserting refusal before record or snapshot writes.

   **Fault family:** Admission consistency — accepted seeds must have a supported completion and abandonment path.

2. **P2 — Task 11: the shared heartbeat helper omits inputs required by the existing floor checks.**

   **Evidence:** The proposed [`seedsFloorFields(dataDir, optDir)`](docs/superpowers/plans/2026-11-20-fleet-seeded-create.md:456) is described as extracting the existing writers’ logic. That logic also depends on the expected box identity: [`withRootSeedsFields`](internal/host/rootseedsfloor.go:151) compares the projection’s identity with `f.Box`. It depends on previously populated moves-floor state too: [`withSeedsFields`](internal/host/seedsfloor.go:58) uses that state to select the root path. Today [`edgesfile.go`](internal/host/edgesfile.go:1394) deliberately fills moves fields first.

   **Failure scenario:** A literal extraction using a fresh, empty `edgesFile` quarantines a valid root projection because its box identity differs from the empty name. Omitting the moves context can also select the legacy path when the existing writer would select the root path. Field equality between two newly refactored writers alone would not prove preservation of either check.

   **Fix:** Specify the expected box identity as an input and explicitly populate or supply the moves-floor context before deriving the seeds report. Extend the tests with matching and mismatched box identities, plus a root moves guard present while the seeds projection is absent.

   **Fault family:** Readiness evidence — heartbeat extraction must preserve identity binding and fail-closed root-floor selection.

No additional P3 findings. The planned two-prefix listings, staging prohibition, rollback dispatch, and two-protocol rollout otherwise cover the traced paths.

There is one P1 cause: the fleet readiness split drops a console-level admission gate. Refusing claim-enabled consoles up front removes it and matches the already-declared scope; cutting fleet file seeds is unnecessary. This is the third round, so another review round requires Paul’s go.

**NOT READY**