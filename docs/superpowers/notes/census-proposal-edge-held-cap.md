# Census approval: edge-held-cap

Ruling `census-ruling-edge-held-cap`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/heldstream.go` `Edge.serveHeld` | body | unchanged (5) | register now takes whether a tunnel or link channel delivered the request (fromTunnel or linkedRequest on the request context, both set only by this process), so channel-delivered streams count against the new PerChannel cap. No read added; the caps themselves come from in-memory config (heldbudget.go reads Sysinfo and RLIMIT_NOFILE of its own process once at package start). |

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/heldstream.go` `Edge.serveHeld`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-edge-held-streams;basis=the edge in the agent (carlos-edge.service, user carlos): new; runs one held stream. Registers it in the in-memory held set, checks holdsHost against the published map, and runs the heldTask, which opens legs through the activator's AdmitHeldLeg and the route's own proxy. Reads only the request and in-memory state; no bucket, registry or file read of tenant-writable input. Whole-branch fix: calls a nil-in-production test seam (afterMapCheck) after the map check; a reload closing a stream with no response yet now writes the empty event stream; each leg request carries its own in-memory outcome. No read added.

Seal: `89f2b0e097f2de04bcef403f0b4aaa7a56a17dc7d0000a87993f033e268fc2fa` → `f06c832e5595b5a0c256639131d094a94da4505d0e64586813c357cb7eea8f33`.

Overlay: `internal/provision/testdata/plan14-root-reads-edge-held-cap.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
