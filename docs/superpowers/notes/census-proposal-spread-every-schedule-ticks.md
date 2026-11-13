# Census approval: spread-every-schedule-ticks

Ruling `census-ruling-spread-every-schedule-ticks`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/schedule/converge.go` `Converger.convergeHost` | sites | +registry:Host | Calls sc.SpecFor(rt.Host) where it called sc.Spec(): the route host name is hashed (sha256, modulo the period) into a per-host offset carried in the timers.spec text. Added read site registry:Host, used only as hash input; no new file, path, query or RPC, and the row written is the same columns through the same writers. |

Envelopes re-pinned: `.`, `internal/schedule`, `internal/timerspec`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/schedule/converge.go` `Converger.convergeHost`: hint, task E2. Basis: accepted-legacy;rev3=J1;basis=root-route PROPOSED E46: captured claim selection and root journal mutation; root RPC outside service host exclusion; SQL/route data never grants root authority. Executing identity: service controller; root for inventory/retirement callbacks.

Seal: `07b748a749084fdaf61c5087a6edfca8a79273962822ce551dd4d42b0d20c063` → `07b748a749084fdaf61c5087a6edfca8a79273962822ce551dd4d42b0d20c063`.

Overlay: `internal/provision/testdata/plan14-root-reads-spread-every-schedule-ticks.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
