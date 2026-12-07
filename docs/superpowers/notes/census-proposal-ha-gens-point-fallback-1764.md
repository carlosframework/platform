# Census approval: ha-gens-point-fallback-1764

Ruling `census-ruling-ha-gens-point-fallback-1764`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `third_party/litestream/replica.go` `Replica.Restore` | body | unchanged (3) | #1764 round 3: the existing size check on a listed LTX file (smaller than an LTX header) now wraps ltx.ErrInvalidFile so callers can classify the refusal as damage. Same check, same refusal, same point in the restore; no read, path or client added or moved. |

Envelopes re-pinned: `internal/lease`, `internal/ops`, `third_party/litestream`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `third_party/litestream/replica.go` `Replica.Restore`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443)

Seal: `9cf026d4d7209c9ee4f395fbdcfb93bdf10b7ae60ec1d2fddecf342ac83b7efd` → `6edbd82cc535d938bcedce798ac77d2b992b7d30f295a7c7a001d7d718e1beb0`.

Overlay: `internal/provision/testdata/plan14-root-reads-ha-gens-point-fallback-1764.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
