# Census approval: storedoor-stream-get

Ruling `census-ruling-storedoor-stream-get`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/storedoor.go` `storeDoor.serveObject` | body | unchanged (1) | GET opens before sizing; known bodies <= 1 MiB bypass caps. Unknown/large bodies acquire per-box 2, per-account 4, edge-wide 8 before writing, release by defer, and stream through a writer that refreshes a 60-second deadline for each bounded chunk. Auth/ACL, claims, missing-key handling and bounded PUT ReadAll/store.Put remain unchanged; no read added. |
| `internal/release/store.go` `S3Store.Open` | body | unchanged (1) | Wraps the existing GetObject response body in sizedObjectBody, exposing ContentLength through Size() or -1 when absent; preserves ETag, close/read behavior and missing-key mapping. No additional request or read added. |

Envelopes re-pinned: `internal/edge`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/storedoor.go` `storeDoor.serveObject`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-instance-egress-sizes-328-329;basis=#328 plan 1 Task 5: a GET that passed aclRead and whose store answer is os.ErrNotExist sets Carlos-Store-Absent: 1 on the same 404 when appPolicyRead grants the key (exactly control/app-policy/<the box's own sqid>/<app>.json); every other 404 is unchanged. The same one ReadAll site (a PUT body under maxStoreBodyBytes), offset moved; no read added.
- `internal/release/store.go` `S3Store.Open`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/edge/storedoor.go:storeDoor.openGET`: reads +file:Stat; written legacy, accepted-legacy, frozen

Seal: `b0304f75d2c5f1b9818d0f282b89c00c00b33e3f9bf974031687527c191fb161` → `7e30dee4fb52370555ad173512d7f03782f0fbed725a8a6bf4f7e31f52c23668`.

Overlay: `internal/provision/testdata/plan14-root-reads-storedoor-stream-get.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
