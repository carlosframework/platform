# Census approval: rootfs-default-home

Ruling `census-ruling-rootfs-default-home`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/instanceexec/exec_rootfs.go` `execRootfsLaunch` | body | unchanged (2) | rootfs HOME default: the merged environment passes through withDefaultHome, which appends HOME=/tmp (DefaultRootfsHome) only when no entry names HOME; a HOME the manifest or the tenant launch sets, even empty, is kept. Environment only: argv, argv0 resolution (still the manifest PATH, never the tenant PATH), working dir, both launch-file checks and every refusal are unchanged; reads nothing new, the same two sites |

Envelopes re-pinned: `internal/instanceexec`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/instanceexec/exec_rootfs.go` `execRootfsLaunch`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-rootfs-apps-2;identity=the trampoline (/opt/carlos/carlos instance-exec --rootfs <role> <iid>, the ExecStart= of a rootfs unit, run by PID 1 as user carlos inside the unit's namespace, whose root is the instance's own image mounted read-only, nosuid, nodev; no root process runs it);basis=root-input (J4, as execLaunch): new (rootfs Plan 2 Task 6): reads the tenant half (launch.<role>.json in the instance's own directory, instancefs.ReadBeneath, refusing a symlink or an escape) for the environment only, refusing a file that names a command, another host or a bad env entry; then root's half at /opt/carlos/launch.json, a read-only bind of root's file, after realRootLaunchOwned; the argv, working dir and PATH are root's alone; the Stat is ResolveRootfsCommand's os.Stat of a candidate inside the image; it execs as carlos and decides nothing for root

Seal: `03a92257beb9b8aac421559e247d191bd69f28a0b26243397a1344a90d59fc2a` → `7a0a3da3d6fe7e3c77abb22676db000af2a276c3d13ccae0f038190f51287ed5`.

Overlay: `internal/provision/testdata/plan14-root-reads-rootfs-default-home.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
