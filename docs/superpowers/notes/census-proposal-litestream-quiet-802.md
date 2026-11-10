# Census approval: litestream-quiet-802

Ruling `census-ruling-litestream-quiet-802`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/units/carlos-litestream.service` `external` | body | unchanged (1) | adds Environment=LOG_LEVEL=warn (litestream logs warnings and errors only, #802); ExecStart, user, sandboxing, EnvironmentFile and the config path it reads are unchanged; no new read |

Envelopes re-pinned: `internal/host/units`, `internal/lease`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/units/carlos-litestream.service` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-ls284;basis=MemoryMax 256M -> 512M, adds Environment=GOMEMLIMIT=384MiB and RestartSteps=5/RestartMaxDelaySec=60 backoff; ExecStart, user, sandboxing and the config path it reads are unchanged; no new read

Seal: `837f27a6b7b6ed272f8c68aca07650fa32cf3ec92ce28bf9d812a4282eeb0b58` → `6d3ea7fccce1a7f4bc507b6eb8d368ed0b62f83022504aa04c7684c72c93aa9a`.

Overlay: `internal/provision/testdata/plan14-root-reads-litestream-quiet-802.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
