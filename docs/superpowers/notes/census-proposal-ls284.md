# Census approval: ls284

Ruling `census-ruling-ls284`. The independent reviewer approves or rejects every change below, 5 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/units/carlos-litestream.service` `external` | body | unchanged (1) | MemoryMax 256M -> 512M, adds Environment=GOMEMLIMIT=384MiB and RestartSteps=5/RestartMaxDelaySec=60 backoff; ExecStart, user, sandboxing and the config path it reads are unchanged; no new read |
| `internal/ops/ops.go` `runLitestream` | body | unchanged (3) | after writing the config, writes the memory drop-in (default /etc/systemd/system/carlos-litestream.service.d/50-memory.conf only when --out is the default config path; --memory-dropin overrides, "none" skips) and calls systemctl daemon-reload; reads only the config it just wrote, via configDBCount; no tenant input reaches the path |

Envelopes re-pinned: `internal/alerting`, `internal/host`, `internal/host/units`, `internal/metrics`, `internal/ops`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/units/carlos-litestream.service` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/ops/ops.go` `runLitestream`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/host/restartwatch.go:loadRestartWatch`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- new `internal/host/restartwatch.go:platformUnitRestarts`: reads +file:CommandContext; written legacy, accepted-legacy, frozen
- new `internal/ops/litestream_memory.go:configDBCount`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- new `internal/ops/litestream_memory.go:writeMemoryDropIn`: reads +file:Lstat, +file:Open, +file:ReadFile; written legacy, accepted-legacy, frozen
- new `internal/ops/ops.go:systemdDaemonReload`: reads +file:CommandContext; written legacy, accepted-legacy, frozen

Seal: `7fb932b118e67e23b33a374c6a4020b38976667c7ec4cfb855c0f8b598b1756b` → `744b16d970f22476b79982e57c326157ca5137fa96ccaee4a7ae10c25248d124`.

Overlay: `internal/provision/testdata/plan14-root-reads-ls284.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
