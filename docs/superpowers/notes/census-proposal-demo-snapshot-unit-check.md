# Census approval: demo-snapshot-unit-check

Ruling `census-ruling-demo-snapshot-unit-check`. The independent reviewer approves or rejects every change below, 3 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/democlaim/worker.go` `RunSnapshotWorkerIn` | body | unchanged (1) | Select OpenWorkerSource for fixed snapshot.db and optional snapshot.db-wal in private /work. Preserve root refusal, result-name reservation, timeout, VerifyUnchanged, checkpoint, integrity check, hashing and failed-result cleanup. No new path input or read is added here. |
| `internal/instancectl/demo_snapshot_disk.go` `demoSnapshotSupervisor.checkUnit` | body | unchanged (1) | Accept an omitted EnvironmentFiles property as empty, as emitted by systemd 257; continue requesting it and reject every non-empty value. All other property checks remain unchanged. No read added; the existing systemctl query requests the same properties. |
| `internal/democlaim/source_linux.go` `Source.open` | sites | -file:Openat2 | Route the file open through the constructor-selected opener; retain identical Fstat, regular-file, nlink==1 and nonnegative-size checks. Root and agent still select openat2; the private worker selects openat. VerifyUnchanged uses this same seam with its existing inode, timestamps, size and link checks. |

Envelopes re-pinned: `internal/democlaim`, `internal/instancectl`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/democlaim/worker.go` `RunSnapshotWorkerIn`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-3;basis=Open only fixed private helper files and write bounded snapshot metadata; caller-provided live source paths never reach SQLite as root. Census read-site delta: +file:OpenFile.
- `internal/instancectl/demo_snapshot_disk.go` `demoSnapshotSupervisor.checkUnit`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-3;basis=Inspect the effective fixed systemd snapshot unit and require its declared isolation, resource and execution settings. Census read-site delta: +data-literal.
- `internal/democlaim/source_linux.go` `Source.open`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-3;basis=Open DB and WAL beneath the retained source directory with openat2 no-follow/beneath constraints and enforce regular-file bounds. Census read-site delta: +file:Fstat, +file:Openat2.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/democlaim/source_linux.go:OpenSource`: reads +file:Openat2; written legacy, accepted-legacy, frozen
- new `internal/democlaim/source_linux.go:OpenWorkerSource`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `internal/democlaim/source_linux.go:openWorkerFile`: reads +file:Openat; written legacy, accepted-legacy, frozen

Seal: `ebeaa693941f5592cd7bc3458effc2a333a8d12ba4f192a93d0aa32589048939` → `1e83ce23d7d1306e3963f802fecf8c914a2624726255e3bc30382104e568adde`.

Overlay: `internal/provision/testdata/plan14-root-reads-demo-snapshot-unit-check.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
