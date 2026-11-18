# Census approval: staticcheck-sa1019

Ruling `census-ruling-staticcheck-sa1019`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `staticcheck.conf` `external` | body | unchanged (1) | Turns SA1019 on (drops -SA1019 from checks) and rewrites its comment. Read only by staticcheck; nothing in the root binary reads it. No read added. |

Envelopes re-pinned: `.`, `internal/demobuild`, `internal/edge`, `internal/tunnelclient`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `staticcheck.conf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-audit-gate-vet-staticcheck;basis=new: staticcheck configuration at the module root (which SA checks run). Read only by the staticcheck tool in CI and make staticcheck; nothing in the root binary reads it. No read added.;rev3=census-ruling-staticcheck-sa4006;basis=Turns SA4006 on (drops -SA4006 from checks) and rewrites its comment. Read only by staticcheck; nothing in the root binary reads it. No read added.;rev3=census-ruling-staticcheck-sa1012;basis=SA1012 removed from the excluded checks and the comment updated; a lint setting, no code path changes

Seal: `5fcd060180e923773dad3faee7cc60ee250779a242b1dc14f4576f413dc8a774` → `f9be26c06eb1c844b91a75f65faa51997048cb2900f3ed078be2ae28c65c0e98`.

Overlay: `internal/provision/testdata/plan14-root-reads-staticcheck-sa1019.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
