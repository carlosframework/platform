Reviewed the requested spec at `abdb2d98f` against the implementation. The checkout’s subsequent commit adds only the review brief. No files changed; no test suites run.

1. **P1 — §§2–4: root-owned environment files can carry bucket-controlled addresses.**

   **Evidence:** `internal/appconfig/store.go:1–5` explicitly says config manifests are unsigned. `internal/appconfig/materialize.go:37–65` renders their values. `internal/appconfig/unitsync.go:430–433` delivers that rendering through `internal/appconfig/sync.go:793–800`, creating a root-owned 0600 file. `internal/appconfig/agentvars.go:20–21` does not reserve `CONSOLE_ADDR`. The named-unit declaration binds account/app/host/unit, not individual config values (`internal/appconfig/declarations.go:179–188`).

   **Failure scenario:** A console with named-unit config delivery enabled, and no base-file assignment protecting `CONSOLE_ADDR`, receives that variable from its unsigned config bundle. A bucket writer can change it; legacy fixed-box credentials have deployment-bucket write access (`infra/modules/region-host/main.tf:184–191`). Root renders the value, and §4 accepts the resulting file as authoritative. The new endpoint therefore follows bucket data despite unchanged console release and unit identity.

   **Fix:** Distinguish operator-authored configuration from root-rendered app configuration. Refuse address derivation from app-controlled layers; explicitly protect the console’s address from those layers, including instance/environment overlays. Test this through actual config rendering.

   **Fault family:** Untrusted data becomes endpoint authority merely because root materialized it.

2. **P1 — §§2 and 4: the version-store pathname does not prove authenticated console bytes.**

   **Evidence:** `VersionPath` includes both empty-account and ops-account builds in the flat layout (`internal/release/versions.go:57–62`). `verifyPointer` still accepts historical pointers without account binding (`internal/release/release.go:572–583`, `659–663`). More decisively, `ensureStagedDigest` explicitly permits the no-digest staging path (`internal/release/adopt.go:2580–2597`); that path reads the bucket manifest and stages against its artifact hash, without a signed manifest digest (`2378–2410`, `2421–2432`). §4 checks only pathname, version syntax and regular-file status.

   **Failure scenario:** On an unguarded box whose channel has not required pointer digests, a bucket writer replaces the manifest and artifact for an otherwise valid, signed, not-yet-staged console version. Adoption can stage those bytes at the exact pathname §4 accepts. The writer reports `ok` without proving that the operator promoted those bytes. Checking the guard marker on guarded boxes does not close the explicitly accepted unguarded case.

   **Fix:** Require root-held evidence tying the installed executable’s bytes to an authenticated ops-console release. Produce that evidence during verified installation, including account and artifact binding; refuse legacy installations lacking it until verified. A directory shape alone cannot supply this proof.

   **Fault family:** Release naming is substituted for authenticated artifact provenance.

3. **P1 — §4: the proposed environment derivation can return `ok` for the wrong port.**

   **Evidence:** The queried properties omit manager-global environment and `PAMName`. Systemd documents global environment inputs and PAM assignments, with PAM applied after environment files. Its environment-file grammar also permits multiline quoted values. [systemd.exec](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html#Environment%20Variables%20in%20Spawned%20Processes)

   The console uses the resulting process environment directly at `cmd/console/main.go:957–958`; empty values use the default through `envOr` (`1972–1976`). Conversely, the proposed validator accepts an empty string successfully (`internal/edge/replicaconsole.go:39–43`).

   **Failure scenarios:**
   - A global `CONSOLE_ADDR` supplies another port while the unit’s queried assignments are empty; the writer publishes the default.
   - PAM overrides a value the writer accepted.
   - A line resembling `CONSOLE_ADDR=…` inside another variable’s multiline value is mistaken for an assignment by a line-oriented parser.
   - An explicit empty assignment produces `ok` with an empty address instead of the console’s default.

   These are derivation errors, separate from the accepted stop/rebind residual.

   **Fix:** Define a supported configuration subset and refuse everything outside it. Account for global inputs, refuse unsupported PAM configuration, validate whole environment files rather than isolated matching lines, and apply the console’s empty-value semantics before requiring a nonempty endpoint. Include these cases in §10.

   **Fault family:** The published endpoint differs from the console’s effective configuration.

4. **P2 — §4: argv alone is not an executable-identity check.**

   **Evidence:** Systemd supports overriding `argv[0]` with the `@` executable prefix. [systemd.service](https://www.freedesktop.org/software/systemd/man/latest/systemd.service.html#ExecStart=) The repository already distinguishes the executable’s `path=` field in `systemctl show` output (`internal/host/claimunit_effective.go:158`). §4 specifies only argv shapes.

   **Failure scenario:** A unit executes a different program while presenting the accepted live-link pathname as `argv[0]`; the proposed check examines the wrong executable. Additionally, optional environment files appear in show output as `ignore_errors=yes`, not a leading `-` (`internal/host/unitops.go:316–318`).

   **Fix:** Specify checks for both executable path and argv, with strict parsing of actual show output, command count and optional-file metadata. Add fixtures covering overridden argv, escaping and unsupported syntax.

   **Fault family:** Effective systemd configuration is misidentified.

5. **P2 — §§3 and 7: the placement observes configuration before this pass changes it, and “at most an hour” is not guaranteed.**

   **Evidence:** The named-units step is at `internal/host/agent.go:6181`; config delivery follows at `6202–6204`. Earlier registry/store failures can terminate the pass (`6080`, `6130–6133`).

   **Failure scenario:** A config-only pass records the old address, then updates the environment and restarts the console. No subsequent refresh is specified. Repeated failures before the step can leave the record stale indefinitely.

   **Fix:** Refresh after relevant configuration/install changes, and define behavior when refresh cannot complete. Describe hourly execution as a retry schedule, not a freshness guarantee; expose unsuccessful or stale observations.

   **Fault family:** Published state does not track completed configuration changes.

6. **P2 — §§8–10: the remote verification contract is incomplete.**

   **Evidence:** §8 promises CLI output only for refusal or disagreement, while §9 requires positive confirmation of `ok`, address and effective source. The system-status API constructs its response fields explicitly (`internal/console/apisystemupdate.go:1090–1100`); heartbeat additions do not automatically reach it. The CLI likewise decodes and renders its own response (`system.go:618–622`).

   **Failure scenario:** After removing the interim override, a healthy box prints neither specified diagnostic. The operator cannot establish that `source: record` is active using the promised CLI output.

   **Fix:** Specify the heartbeat-to-API-to-CLI projection and a positive status display containing address, record state, effective source and observation age. Derive effective source from the edge’s actual selection logic. Include remote success verification and the required CLI UX pass in the tests/tasks.

   **Fault family:** Rollout success cannot be verified through the supported operator interface.

No separate finding on the trusted-file reader: its ancestor and file checks fit the edge’s readable, protected filesystem. The cited instance loopback fences and gVisor isolation support the stated listener residual. Retaining the existing route scan is not itself a new selection behavior, although it remains the explicitly acknowledged record-dependent fallback. The stated census package scope is correct.

NOT READY