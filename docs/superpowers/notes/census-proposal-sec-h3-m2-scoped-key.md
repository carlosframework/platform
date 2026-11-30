# Census approval: sec-h3-m2-scoped-key

Ruling `census-ruling-sec-h3-m2-scoped-key`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `channels_digests.go` `runChannelsResign` | body | unchanged (1) | before asking, prints the plan's grant name and mint date when the head was signed under a key grant that names no account (fix round 2, Fable P2-a); same plan read and same Resign call, no new read; copy pass, literals only |

Envelopes re-pinned: `.`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `channels_digests.go` `runChannelsResign`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

Seal: `76f69ece310924c374511605d0f6c718464d6374292961ca6a53955ec36f6e21` → `4f307fb962a2aac71640ebc18058c02a29d6c7175b93ff1461317e37b94fca4b`.

Overlay: `internal/provision/testdata/plan14-root-reads-sec-h3-m2-scoped-key.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
