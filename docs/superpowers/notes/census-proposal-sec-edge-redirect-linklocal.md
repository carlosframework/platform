# Census approval: sec-edge-redirect-linklocal

Ruling `census-ruling-sec-edge-redirect-linklocal`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/unitsettle.go` `routeReady` | body | unchanged (5) | same reads (Socket, Addr, Health, Host); the connect and the HTTP probe move into readyConnect/readyProbe, which dial through upstreamguard and so refuse a link-local or IMDS upstream after resolution, before connect; unix sockets, timeout and probe unchanged; no read added |

Envelopes re-pinned: `internal/activator`, `internal/edge`, `internal/host`, `internal/upstreamguard`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/unitsettle.go` `routeReady`: authority, task B3,J1,J4. Basis: root-route

Seal: `4eda67fee53800e2cfa4177b954c7f0fce6bdfcfbfe1aa2547ddcec3027b668b` → `4eda67fee53800e2cfa4177b954c7f0fce6bdfcfbfe1aa2547ddcec3027b668b`.

Overlay: `internal/provision/testdata/plan14-root-reads-sec-edge-redirect-linklocal.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
