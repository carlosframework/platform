# Census approval: rootfs-fleet-followups

Ruling `census-ruling-rootfs-fleet-followups`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/activator/prepare.go` `ExecBackend.prepareKeyedAt` | body | unchanged (13) | names the process for the role log listener: release.ProcessWeb when rt.Rootfs() and the role is run, else none, passed to logEmitter; reads rt.Runtime through Rootfs(); no file, path or env read added or moved |
| `internal/activator/prepare.go` `ExecBackend.prepareWorker` | body | unchanged (6) | passes the worker name (already checked by release.ValidWorkerName at the top) to logEmitter as the process; no read added or moved |
| `internal/activator/prepare.go` `ExecBackend.logEmitter` | sites | -registry:App, -registry:Host | takes a process name and returns appLineEmitter(b.Logs, rt, process); the route account, app and host reads moved into appLineEmitter; no file read |
| `internal/activator/rootfsrelease.go` `Service.releaseAppLog` | sites | -registry:App, -registry:Host | returns lineEmitter(appLineEmitter(a.Logs, rt, release.ProcessRelease)); the route reads moved into appLineEmitter; no file read |

Envelopes re-pinned: `internal/activator`, `internal/applog`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/activator/prepare.go` `ExecBackend.prepareKeyedAt`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-carlos-run;basis=Re-digested at the pre-land merge: the body includes main's own change under census ruling zddr4, with no further change from this branch beyond carrying main's new early return into the six-value signature. the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): body of the frozen prepareAt, which is now its wrapper; it also returns the instance key's layer and reads no env for the cmd role; same reads, same nested launch paths;rev3=census-ruling-wake-latency-2;basis=takes an optional timer and marks its steps with time.Now() (dirs, admin token, instance key, env, control socket, key gate, logs); no read added or moved;rev3=census-ruling-region-ha-p1a;basis=the agent as carlos, run and seed roles only, under a 30 s context (haSecretsBudget): the token producer is ensureAdminTokenFor(hctx, rt, p) (on this nested path the same beneath producer, EnsureAdminTokenBeneath's, plus the HA mint decision inside it); ensureInstanceKeyFor now gets hctx instead of context.Background(), so the key's bucket read is bounded by 30 s as well as configReadTimeout; the env is launchEnvLayer(hctx, rt) (instanceEnvLayer for a non-HA host; for an HA host one capture, published and acknowledged); a test seam (haLaunchHooks.afterGate, nil in production) is called before the producers. The separate haMintGate and haSecretsReady calls are gone (final fix F2). Sites against main: -registry:Host (the rt.Host+".env" argument EnsureAdminTokenBeneath took) and +whole:Route (rt to launchEnvLayer); the cmd role and a non-HA host are unchanged
- `internal/activator/prepare.go` `ExecBackend.prepareWorker`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-rootfs-apps-3-workers;basis=rootfs Plan 3 Group W, W1: prepare for a worker: the instance's two directories and the worker log socket's, the worker's stale exit records cleared by its name prefix (another worker's and every generation's kept), its log listener bound where root's worker drop-in points StandardOutput=; reads no environment file; binds no control listener; asks no replica gate
- `internal/activator/prepare.go` `ExecBackend.logEmitter`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route
- `internal/activator/rootfsrelease.go` `Service.releaseAppLog`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-rootfs-apps-3-release;basis=rootfs Plan 3 Group R, R1 [pf R1.5]: new; the writer a release's output goes through: each line to the instance's own app log (a.Logs.App(account, app, host, line)); reads the route's account, app and host for the log's key; no file read

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/activator/logsink.go:appLineEmitter`: reads +registry:App, +registry:Host, +whole:Route; written legacy, accepted-legacy, frozen

Seal: `042684bf5af6f61ce8b87f10b68a42b08d131ba4cb5bcab16320c7b032a724e6` → `78b7e7e30ad3ada44388a4ee16f3950ef888ae03e552477dcbfbb07c51ffb83e`.

Overlay: `internal/provision/testdata/plan14-root-reads-rootfs-fleet-followups.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
