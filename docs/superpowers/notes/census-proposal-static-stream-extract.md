# Census approval: static-stream-extract

Ruling `census-ruling-static-stream-extract`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/static.go` `extractSiteTar` | body | unchanged (1) | Accepts io.Reader instead of []byte; gzip reads the verified temporary file supplied by ensureExtracted or the bytes.NewReader adapter in ExtractSite. The extraction paths, file opens, path validation and entry-type refusals are unchanged. No new read site or authority. |

Envelopes re-pinned: `internal/edge`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/static.go` `extractSiteTar`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- reads `internal/edge/static.go:staticSite.ensureExtracted`: +file:CreateTemp; keeps legacy, task accepted-legacy

Seal: `b0fc198c53bb0dacba33a54c3d8bf8fe5ac07d94b76a31b8a69e9411115ecd85` → `7fb932b118e67e23b33a374c6a4020b38976667c7ec4cfb855c0f8b598b1756b`.

Overlay: `internal/provision/testdata/plan14-root-reads-static-stream-extract.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
