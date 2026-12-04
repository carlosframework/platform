# Census approval: 1682-marker-legs

Ruling `census-ruling-1682-marker-legs`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/runs.go` `runsWorker.pickupOwned` | body | unchanged (6) | The request.json read (runs.ReadRequest) now runs under context.WithTimeout(ctx, runReadBound) and cancels right after; same key, same store, same handling of its result. No read added (#1682 M2: it runs under the runs worker passMu). |

Envelopes re-pinned: `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/runs.go` `runsWorker.pickupOwned`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-p1b3b-t;basis=Gate pickup and detached exec. When the detached gate refuses before exec, finish with the existing RefusedIncarnation result, close the picked sink and forget the active handle. Existing guarded sink Finish and cleanup paths are reused; no new input or path read.;rev3=census-ruling-stateless-replicas-2;basis=merge of origin/main 9b8b2c50: main moved pickup into its HA duty wrapper. Retain the replica membership recheck before main's final dutyStillOwned check and the queued-to-picked CAS; close sink and forget on either refusal. Adds only a whole:Route argument to the existing replica check, no new path source. Detached execution remains under main's WithDuty gate.

Seal: `c00d2475790769a2f0078cdade2cc456f7954777f806043fb1c9cbb2350a3459` → `ffca4fe35ee5cac46dd45e18b1e9726eaebd619964d246bf3d715c0525ed169c`.

Overlay: `internal/provision/testdata/plan14-root-reads-1682-marker-legs.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
