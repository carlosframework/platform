# Census approval: build-states-parallel

Ruling `census-ruling-build-states-parallel`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/buildstate.go` `buildStates.refresh` | body | unchanged (3) | its wait for the host lock ends with the context, and a refresh that never got the lock writes nothing; the reads and the write are unchanged; no read added |
| `internal/host/buildstate.go` `buildStates.refreshKept` | body | unchanged (4) | reads several hosts at a time instead of one, under the same per-host lock and budget; the same rows, reads and writes; no read added |
| `internal/host/buildstate.go` `buildStates.wakeTarget` | body | unchanged (4) | comment only: which refresh failures the copy records; no read added |

Envelopes re-pinned: `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/buildstate.go` `buildStates.refresh`: authority, task E3,J1,J4. Basis: route-and-input
- `internal/host/buildstate.go` `buildStates.refreshKept`: authority, task E3,J1,J4. Basis: root-route;rev3=PROPOSED-s3-change-index;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=refreshAll's body, moved, with an optional route filter for the scoped pass; a filtered call reads only the hosts it keeps and never moves the rotation point; refreshAll's E3,J1,J4 authority carried over
- `internal/host/buildstate.go` `buildStates.wakeTarget`: authority, task E3,J1,J4. Basis: root-route

Seal: `4fbfa657d6d1b67369d8324a8834fd427f378e98c31e321adfe7d7c67e4687ac` → `4fbfa657d6d1b67369d8324a8834fd427f378e98c31e321adfe7d7c67e4687ac`.

Overlay: `internal/provision/testdata/plan14-root-reads-build-states-parallel.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
