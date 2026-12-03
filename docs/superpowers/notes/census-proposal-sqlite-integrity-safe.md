# Census approval: sqlite-integrity-safe

Ruling `census-ruling-sqlite-integrity-safe`. The independent reviewer approves or rejects every change below, 3 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/ops/litestream.go` `RestoreVerify` | body | unchanged (1) | Output and counting only: prints restore result and freshness separately and counts current vs could-not-judge; exit status unchanged. No read added or changed; restore call and its one retry unchanged. |
| `third_party/ltx/decoder.go` `Decoder.Close` | body | unchanged (1) | Reads through inputReader; returns a held non-EOF read error before reading the raw tail; a tail shorter than 8 bytes returns io.ErrUnexpectedEOF instead of panicking on a negative slice bound; lz4 end-frame error keeps its cause. No read added; same LTX stream the restore already opened. |

Envelopes re-pinned: `.`, `internal/lease`, `internal/ops`, `third_party/ltx`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/ops/litestream.go` `RestoreVerify`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `third_party/ltx/decoder.go` `Decoder.Close`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream ltx v0.5.1 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443)

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/lease/check.go:ReadHeader`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/ltx/decoder.go:inputReader.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- quiet `internal/lease/check.go:ChangeCounter`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `dc00dc6bab094e8c81ab4e083a0b6a122ea886a70f8dca4885b5cf8a2bc3b177` → `754ae91e4f8c5ec32432ca0dc82218eeb248545aaeed4e5b6d26828f6070ddce`.

Overlay: `internal/provision/testdata/plan14-root-reads-sqlite-integrity-safe.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
