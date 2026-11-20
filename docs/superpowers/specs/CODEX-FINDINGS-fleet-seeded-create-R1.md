1. **P1 — §3.5–3.6: unchanged placement and purge rules do not support flat fleets.**

   **Evidence:** `internal/provision/seedreconcile.go:151` refuses a ready seed’s mint unless nested; `internal/activator/seedplace.go:160` independently refuses flat placement. Beyond those gates, `internal/activator/paths.go:41` keeps flat instances in the shared data directory, while `internal/activator/seedplace.go:395` deletes **every** `.seed-sd_*.tmp*` entry in that directory.

   **Failure scenario:** With the proposed two seam changes alone, a flat fleet never places the seed. Merely relaxing the layout gates introduces another failure: concurrent first wakes of instances A and B let B’s purge unlink A’s in-progress snapshot, causing A’s placement to fail.

   **Concrete fix:** Explicitly adapt both layout gates for customer fleets while retaining claim/foreign-layout refusals. Scope temporary files and their cleanup to the destination instance, including leftovers from earlier seed IDs. Test overlapping placements on one flat box. Also adapt rollback’s hard-coded `NestedDBPath` (`internal/provision/seedreconcile.go:291`).

   **Fault family:** Instance-local placement and cleanup must remain isolated when instances share a directory.

2. **P1 — §3.2–3.5: abandoned fleet seeds have no permitted route to `rolled-back`.**

   **Evidence:** The new door exposes only `placed|refused` (design:126). Existing abandonment deletes from `cfg.Seeds.Data` and directly calls `SetRecordSeed(...SeedRolledBack...)` (`internal/provision/seedreconcile.go:246` and `:252`). Fleet record writes remain forbidden by `internal/edge/storedoor.go:807` and `:840`. Console finishing requires `rolled-back` (`internal/console/seedfinish.go:84`).

   **Failure scenario:** A client begins an upload and disappears. After an hour the sweep aborts its reservation, but the fleet box cannot record rollback through the store door. The record indefinitely holds the hostname, preventing a fresh create. Teaching the console finish the new snapshot key does not repair this missing transition.

   **Concrete fix:** Define an authenticated, owner-checked rollback-completion operation, with local cleanup completed before its CAS; let the console delete the snapshot and finish afterward. Cover abandoned reservations and interrupted placement. Include `file` in the existing replica-kind-specific retirement and purge checks (`internal/provision/reconcile.go:1963`, `internal/provision/seedreconcile.go:240`).

   **Fault family:** Abandonment must complete cleanup before releasing the hostname.

3. **P1 — §3.5 and §5: the proposed `refused` operation cannot apply the existing transition to a `file` seed.**

   **Evidence:** `provision.SeedRefuse` accepts only `KindImport` in `ready` (`internal/provision/seed.go:208`). Plain placement failures return errors without recording refusal (`internal/activator/seedplace.go:101`). Once a seed becomes `refused`, reconcile skips it (`internal/provision/seedreconcile.go:131`); the sweep only expires replica reservations and imports awaiting upload/stop (`internal/console/seedsweep.go:104`).

   **Failure scenario:** The promised failed-check test cannot pass using the existing transition: a `file` refusal conflicts. Simply widening that transition instead leaves the seed permanently skipped, with no specified retry or abandonment path.

   **Concrete fix:** Define file-placement failure semantics explicitly: which failures remain retryable in `ready`, which become terminal, and how terminal failures reach cleanup. Implement the corresponding typed transition and reporting hook without changing import semantics.

   **Fault family:** Every reachable seed state needs a defined recovery or terminal-cleanup path.

4. **P2 — §3.4, §6 and §7: resolve the readiness evidence and require the release implementing this feature.**

   **Evidence:** Fleet boxes skip edges-file publication (`internal/host/edgesfile.go:1263`). Their heartbeat exposes release/previous-release information but not the seeds-floor fields (`internal/status/snapshot.go:651`); those fields currently live in `edgesFile` (`internal/host/edgesfile.go:478`). The console already reads fleet heartbeats through a fleet-prefixed store (`internal/console/teamfloor.go:82`). Existing seeds protocols predate file seeds (`internal/seeds/floor.go:18`), and the old reader uses the regional snapshot key (`internal/host/seedwiring.go:35`).

   **Failure scenario:** The readiness check cannot obtain its promised evidence today. Moreover, publishing only where no floor exists leaves an existing floor capable of admitting a rollback binary that cannot read fleet snapshots.

   **Concrete fix:** Specify additive heartbeat fields and their producer, freshness/completeness checks against every active registered box, and rejection of missing evidence. Require a feature-specific protocol/release minimum for the running and recovery binaries; advance existing floors during rollout too.

   **Fault family:** Admission evidence must prove support for the exact persistent protocol being introduced.

5. **P2 — §3.2: enumerate the new kind’s lifecycle consumers.**

   **Evidence:** `SeedReady` is replica-kind-specific (`internal/provision/seed.go:166`), and `Unfinished` recognizes only placed replicas or committed imports/demo claims as finished (`internal/provision/seed.go:72`).

   **Failure scenario:** Reusing `SeedReady` rejects a file upload’s publication; leaving `Unfinished` unchanged makes even a successfully placed file seed permanently unfinished.

   **Concrete fix:** Specify the file-kind transition and terminal-state predicate changes, with table-driven coverage alongside existing kinds.

   **Fault family:** All consumers of a persistent seed kind must agree on its lifecycle.

6. **P2 — §5–6: include the required interface documentation and UX work.**

   **Evidence:** The design adds console routes and human-facing CLI behavior but omits parity/documentation and UX/copy steps. `AGENTS.md:554` requires parity rows for new console route declarations; `AGENTS.md:389` requires a UX pass for CLI output.

   **Failure scenario:** Implementation reaches review without required route coverage or reviewed user-facing behavior.

   **Concrete fix:** Add parity rows for the new doors, document `--seed-file` under the existing create command in `docs/site/cli.md`, regenerate parity documentation, and schedule UX/copy review before implementation.

   **Fault family:** Public interfaces must ship with their documentation and review requirements.

NOT READY