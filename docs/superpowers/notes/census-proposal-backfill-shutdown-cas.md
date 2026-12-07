# Census approval: backfill-shutdown-cas

Ruling `census-ruling-backfill-shutdown-cas`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/certsync.go` `certMirror.backfill` | body | unchanged (2) | comment only in this unit; its writes now also stop inside putCAS (Astra r3 on #1734): backfill runs under a context carrying the edge's shutdown channel (untilStop); edgeStopping reads that channel itself (true once it is closed, whatever the context's deadline or cause) and is checked before each entry's putCert as on main, and putCAS checks it again after its ETag Get and immediately before every Put, retries included, so an ETag read that returns after the shutdown began cannot start a Put; a Put already under way, or one that starts in the instant between the check and the call, can still land (full coordination of write admission with the shutdown is out of scope); callers with no signal on their context are unaffected; the directory walk, entry reads, ownership checks and publication rules are unchanged; no read added |

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/certsync.go` `certMirror.backfill`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-cert-import-1429;basis=#1429: skips cache entries whose name ends in +import (an imported certificate is the console's to write and the issuer reconcile's to delete, never republished from a box's disk). Publishes less, never more; no read added, same 2 sites.;rev3=census-ruling-prebind-from-disk;basis=one added check (#1734 R16): before each bucket write it stops when the edge's shutdown has begun (edgeStopping reads the shutdown channel its context carries); the directory walk, entry reads, ownership checks and publication rules are unchanged; no read added

Seal: `6edbd82cc535d938bcedce798ac77d2b992b7d30f295a7c7a001d7d718e1beb0` → `ac27b6eb282e4deadd484a687464eca1657c4ef2084ed9ccd72b792b0c538e12`.

Overlay: `internal/provision/testdata/plan14-root-reads-backfill-shutdown-cas.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
