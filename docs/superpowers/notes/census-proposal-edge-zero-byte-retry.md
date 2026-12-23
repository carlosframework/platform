# Census approval: edge-zero-byte-retry

Ruling `census-ruling-edge-zero-byte-retry`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/genproxy.go` `heldBody.Read` | body | unchanged (2) | The read of an incoming HTTP request body now returns an error, without touching the body, once its attempt at the request is over, and notes whether the body itself broke off. The same io.ReadCloser as before (the request body), no file, path or new read source. |

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/genproxy.go` `heldBody.Read`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

Seal: `0d429d97346ecff451222867815572945013e485005ebe3a215aef47a9357363` → `bac4fcbba595fa82b74b891d35421a237e9721a01481136ea3d7b439217aa4a6`.

Overlay: `internal/provision/testdata/plan14-root-reads-edge-zero-byte-retry.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
