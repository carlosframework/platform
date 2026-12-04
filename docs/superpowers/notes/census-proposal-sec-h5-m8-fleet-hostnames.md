# Census approval: sec-h5-m8-fleet-hostnames

Ruling `census-ruling-sec-h5-m8-fleet-hostnames`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/storedoor.go` `storeDoor.serveListing` | body | unchanged (1) | passes the caller sqid to serveClaimListing (H5-M8: the claim listing names only the fleet account own claims, pending included; admitted per account before any work, one shared claim refresh); no read added, no store or file reach changed |

Envelopes re-pinned: `internal/domains`, `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/storedoor.go` `storeDoor.serveListing`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

Seal: `e3c8bc6a560e863ed44c7ab2f9367a4347ec767d8da2c3b1f1eafc90e45c89e8` → `a6a19c800d55f99ed1c70068e38ffa66aef7af8f55199e97e986d9bbb0e0d80d`.

Overlay: `internal/provision/testdata/plan14-root-reads-sec-h5-m8-fleet-hostnames.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
