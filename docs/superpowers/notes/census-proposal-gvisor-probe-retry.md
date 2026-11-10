# Census approval: gvisor-probe-retry

Ruling `census-ruling-gvisor-probe-retry`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/instancectl/sandboxstop.go` `Server.gvisorUnitNeverLoaded` | body | unchanged (1) | The drop-in check now looks for the drop-in file (<unit>.d/<gvisorDropInName>) rather than the .d directory, which removeGenFiles leaves behind; the cgroup check and the fixed family-glob list-units are unchanged and the listing moved into gvisorUnloaded. Absence of the file is what makes the template commandless; any error still keeps the full proof. No new path source: fixed DropInDir and validated unit names. |

Envelopes re-pinned: `internal/instancectl`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/instancectl/sandboxstop.go` `Server.gvisorUnitNeverLoaded`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-gvisor-update-dirs;basis=New: Lstat of the host-derived cgroup directory under the configured cgroup root and of <DropInDir>/<unit>.d (both must be absent), then `systemctl list-units --all --plain --no-legend --no-pager carlos-instance-gvisor@*.service` (fixed family glob) and an exact-name match in Go. Any error or presence returns false so the full proof runs.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/instancectl/sandboxstop.go:Server.gvisorProbeNeverLoaded`: reads +file:Lstat; written legacy, accepted-legacy, frozen

Seal: `ab10145ee873e26b87a653f728cd0c9737592fefe94b659ac5988201c195cb7a` → `499c08fd29787c5de2aa0197c05f82f6db0ab7760eb7d980bb24211e289e4c24`.

Overlay: `internal/provision/testdata/plan14-root-reads-gvisor-probe-retry.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
