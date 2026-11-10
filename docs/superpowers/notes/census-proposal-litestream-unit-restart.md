# Census approval: litestream-unit-restart

Ruling `census-ruling-litestream-unit-restart`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/systemapply.go` `systemApplier.installUnits` | sites | +file:ReadFile | reads the installed carlos-litestream.service before and after the copy and try-restarts the replicator when it changed (#802 follow-up); root-owned unit dir only |

Envelopes re-pinned: `internal/host`, `internal/ops`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/systemapply.go` `systemApplier.installUnits`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-agent-start-demo-1;basis=Renders the staged build slice against live root host configuration; preserves it when settings cannot be parsed.;rev3=census-ruling-region-ha-p3b;basis=Require group apply/rollback permit, preserve root Restart=no/nftables drop-in and masks, and skip automatic update/recovery units. Existing staged unit and host.env reads remain; new indirect marker/permit reads are protected and agent receipts are excluded.;rev3=census-ruling-gvisor-demos;basis=Create rootfs/runtime parent directories before controller restart. Existing staged unit and root-owned host.env reads unchanged.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/host/systemapply.go:systemApplier.restartChangedLitestream`: reads +file:ReadFile; written legacy, accepted-legacy, frozen

Seal: `b60c83f8ba4311222174284420b5327e92002882b4a1c6f291e74e69234c6f59` → `e650a3ceb286df4457850d74ded9229d94ed9932057ae5b45b1d6c3d0d843ce2`.

Overlay: `internal/provision/testdata/plan14-root-reads-litestream-unit-restart.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
