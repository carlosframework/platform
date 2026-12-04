# Census approval: sec-h4-m11-stepup-fold

Ruling `census-ruling-sec-h4-m11-stepup-fold`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `accounts.go` `createAccountInBucket` | body | unchanged (1) | The --owner input goes through identity.Canonical (internal/identity) instead of domains.NormalizeAddress: same trim and ASCII lower-casing, but a non-ASCII, control-character or malformed owner is refused before the mint, so the Unicode lower-casing that turned a Kelvin-sign K into "k" is gone. The refusal is returned to the command boundary (rawErr; accountsCommand OnError prints and exits 1) instead of a new log.Fatalf. No read added; the bucket read/write sites are unchanged. |

Envelopes re-pinned: `.`, `internal/domains`, `internal/identity`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `accounts.go` `createAccountInBucket`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

Seal: `4f307fb962a2aac71640ebc18058c02a29d6c7175b93ff1461317e37b94fca4b` → `13d05e2a4038ca4978d27a38be07e96025ee6f00f39519c41a3000e2dda3b387`.

Overlay: `internal/provision/testdata/plan14-root-reads-sec-h4-m11-stepup-fold.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
