# Census approval: interactive-passkey

Ruling `census-ruling-interactive-passkey`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `interactive_cli.go` `sessionOpen` | body | unchanged (3) | sets open.Approve = 1 (the CLI can show a passkey approval prompt, passkey gate spec 7.1) beside Schema, Term and the size it already fills; a constant int in the Open frame the CLI sends the console. No read added: still $TERM and the terminal size only, and the CLI runs as the person, not root. The box never sees Approve (the console strips it) and decodes the Open non-strictly anyway |
| `internal/interactive/interactive.go` `type Open` | body | unchanged (1) | gains the field Approve int `json:"approve,omitempty"`, the CLI-to-console flag above; a declaration with no code. Absent from every Open the console forwards to the box, and an omitempty zero leaves the box-side wire bytes as they were. No read added |

Envelopes re-pinned: `.`, `internal/interactive`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `interactive_cli.go` `sessionOpen`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-rootfs-apps-6;basis=rootfs Plan 6 Task 13: new, fills the Open's terminal type from $TERM and its size from the terminal; +file:Open is the interactive.Open type name, not os.Open; reads nothing from disk
- `internal/interactive/interactive.go` `type Open`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-rootfs-apps-6;basis=rootfs Plan 6 Task 12: enters scope unchanged with package interactive (Task 2); the Open frame's declaration; file:Open is the type's name; reads nothing

Seal: `754ae91e4f8c5ec32432ca0dc82218eeb248545aaeed4e5b6d26828f6070ddce` → `c44d75e0ac841af1e26b56a31875c176681750c5713b559258105cb4b62e70cf`.

Overlay: `internal/provision/testdata/plan14-root-reads-interactive-passkey.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
