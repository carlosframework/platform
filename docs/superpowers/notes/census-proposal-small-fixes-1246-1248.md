# Census approval: small-fixes-1246-1248

Ruling `census-ruling-small-fixes-1246-1248`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/replicaplacement.go` `replicaPlacementWorker.run` | body | unchanged (6) | Logs the retire, acquire, publish, registry-read and incarnation failures it used to drop, throttled per backoff step (incarnation: per assignment), outside the worker lock. The retry decision, the incarnation skip, backoff arithmetic, deadlines and read sites are unchanged; no read added. |

Envelopes re-pinned: `internal/edge`, `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/replicaplacement.go` `replicaPlacementWorker.run`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-stateless-replicas-2;basis=Final fix I3: retain completed lifetime/revision observations and skip their work; only confirmed current binding publication after coordinator acquisition, or existing successful/fenced retirement ACK, completes work. Existing local registry read, authority and retirement checks, and 30-second request deadline remain. No new reads or polling.;rev3=census-ruling-staticcheck-sa4006;basis=SA4006 dead store: publishCurrent's error is discarded explicitly (done, _ =) with a comment; it was assigned to err and never read, and publishCurrent returns false with every error, so done and the retry backoff are exactly as before. No read added, read sites unchanged (6).

Seal: `f9be26c06eb1c844b91a75f65faa51997048cb2900f3ed078be2ae28c65c0e98` → `c6d366dcf2211b714977b7a69180289555b362dfe5f36a5780af90b5ece82998`.

Overlay: `internal/provision/testdata/plan14-root-reads-small-fixes-1246-1248.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
