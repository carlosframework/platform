# Census approval: managed-fleets-1c-451

Ruling `census-ruling-managed-fleets-1c-451`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/activator/control.go` `systemctlControlGroup` | body | unchanged (1) | error path only: a failed systemctl show now returns unitStateError(err), appending systemctl's own stderr (<=200 bytes) to the error text for the log; the command, its arguments, the unit name and the parsing of a successful answer are unchanged |
| `internal/activator/control.go` `systemctlUnitMainExit` | body | unchanged (1) | error path only: as systemctlControlGroup, unitStateError(err) on a failed systemctl show; command, arguments, unit name and parsing unchanged |
| `internal/activator/control.go` `systemctlUnitState` | body | unchanged (1) | error path only: as systemctlControlGroup, unitStateError(err) on a failed systemctl show; command, arguments, unit name and parsing unchanged (#451 diagnosis: tells a lost D-Bus at shutdown from other failures) |

Envelopes re-pinned: `internal/activator`, `internal/hafresh`, `internal/host`, `internal/lease`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/activator/control.go` `systemctlControlGroup`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-rootfs-apps-2;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=root-input (J4, as systemctlUnitState): new (rootfs Plan 2 Task 9): runs systemctl show -p ControlGroup --value <unit> as carlos, an unprivileged query of PID 1, for a unit name built by unitNameFor from the row's host; the answer is systemd's own; it starts and stops nothing; no root decision
- `internal/activator/control.go` `systemctlUnitMainExit`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-rootfs-worker-exit;basis=new: runs `systemctl show -p InvocationID,ExecMainCode,ExecMainStatus,SuccessExitStatus <unit>` as the agent (no privilege), the same shape as systemctlUnitState and systemctlControlGroup; the unit name is the handle's own (unitNameFor/rootfsUnitFor), not tenant input; output parsed as four key=value strings into MainExit (Astra R1 P2: SuccessExitStatus is the unit's clean-exit policy as systemd loaded it from the shipped template)
- `internal/activator/control.go` `systemctlUnitState`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/host/haself.go:readBootID`: reads +file:ReadFile; written legacy, accepted-legacy, frozen

Seal: `8f6a1865b0abcea9d4fb68232cc2a25263a106ec87f73bd4b3f2fb388971ebe5` → `af326671321edda76c7e6217a47892605a9e3b886fa880ad6d049c2f28f63873`.

Overlay: `internal/provision/testdata/plan14-root-reads-managed-fleets-1c-451.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
