Reviewed `a66482c9..18e55618` at pinned tip `8ea0b282a8c046e1687f3f326f9b90f5052794b3`, round 1/3.

**P1:** None.

**P2 — The fallback misclassifies accepted clean exits as failures.**  
Evidence: [unitproc.go:547](internal/activator/unitproc.go:547) treats only exit `0` as success, then overwrites the record’s `"success"` result at [unitproc.go:565](internal/activator/unitproc.go:565). The templates explicitly accept `129`, `130`, `141`, and `143`; [the rootfs generation template:40](internal/host/units/carlos-instance-rootfs-gen@.service:40) explains why.

Failure scenario: a normal SIGTERM stop leaves an empty-code record and matching main status `1/143`. The fallback changes its result to `"exit-code"`, causing `exitLine`/`exitLevel` to report a warning. Systemd also treats certain signal deaths as clean. [Systemd’s classification](https://raw.githubusercontent.com/systemd/systemd/v257/src/shared/exit-status.c) confirms that nonzero status alone does not establish failure.

Fix: apply the relevant unit’s clean-exit policy when reconstructing the result. Preserve the `137` failure correction. Add regression cases for accepted nonzero exits and clean signals; the new test currently checks only `0` as clean at [rootfsworkers_backend_test.go:659](internal/activator/rootfsworkers_backend_test.go:659).

Invariant: reconstructing missing exit fields must preserve the unit’s successful-stop semantics. Termination proof, restart eligibility and lease handling are unaffected.

**P3:** None.

**Census verdicts — authority and read-boundary review**

| Unit or envelope | Verdict | Evidence and basis |
|---|---|---|
| `ExecBackend.observe` | APPROVE | [unitproc.go:451](internal/activator/unitproc.go:451): termination evidence remains required before consuming the advisory record. |
| `Service.noteWorkerExitLocked` | APPROVE | [rootfsworkers.go:622](internal/activator/rootfsworkers.go:622): changes event reporting only; failed starts remain excluded and C35 uses C09 pacing. |
| `systemctlUnitMainExit` | APPROVE | [control.go:127](internal/activator/control.go:127): unprivileged query of the handle’s generated unit name; no new root operation. |
| `ExecBackend.unitMainExitOf` | APPROVE | [unitproc.go:515](internal/activator/unitproc.go:515): bounded query, matching nonempty invocation required, advisory fields only. |
| `.` envelope | APPROVE | [instances_cli.go:596](instances_cli.go:596): REASON uses `rolloutwords.Reason`; empty reason retains the existing cell. |
| `internal/activator` envelope | APPROVE | New seam, mapping and event path introduce no additional root authority or weaker termination check. The P2 above concerns reporting. |
| `internal/rolloutwords` envelope | APPROVE | [words.go:109](internal/rolloutwords/words.go:109): approved format constants only. |

The invocation and main-exit fields come from one systemd property snapshot; a replacement invocation is rejected. Systemd resets main-exit status when starting a new invocation. [Query implementation](https://raw.githubusercontent.com/systemd/systemd/v257/src/shared/bus-map-properties.c), [service lifecycle](https://raw.githubusercontent.com/systemd/systemd/v257/src/core/service.c).

`git diff --check` passed. Targeted tests could not start: the read-only sandbox denied Go’s build directory under `$TMPDIR`. `GOCACHE` remained unset. No full suites ran, and mutation results were not verified. No files were edited.

READY AFTER FIXES