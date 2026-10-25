# Census approval: static-sweep

Ruling `census-ruling-static-sweep`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Seal: `5f9f8435788e8bdaa965e1dc68cfccd5264b2b2121366ec73004b9ca3cb48ecb` → `5f9f8435788e8bdaa965e1dc68cfccd5264b2b2121366ec73004b9ca3cb48ecb`.

Overlay: `internal/provision/testdata/plan14-root-reads-static-sweep.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.

## The decision: two new units, written by hand

`internal/edge/static_sweep_unix.go` adds two units that read the disk. Their rows are in `internal/provision/testdata/plan14-root-reads-static-sweep-new.tsv`, chained before the overlay above. They are `@legacy` rows, so the seal moves to `5f9f8435…8ecb`.

| unit | reads | proposed disposition |
|---|---|---|
| `sweepStaticCache` | `OpenFile` of `<cacheDir>/.edge.lock` (created if absent), then `flock` on it | `legacy`/`accepted-legacy`, J4 footing (`root-input`), as the edge's other static units are |
| `setAside` | `ReadDir` of the cache, each valid account and each valid app; `Readlink` of each app's `current`; `Lstat` of each entry | the same |

Both run in the agent (`carlos-edge.service`, user carlos), not root. They run once, at startup, from `EnableStatic`, before any static handler exists. A start sweeps only when it takes the cache's lock exclusively, and a start that creates the lock file sweeps nothing.

The sweep touches only release trees (`<version>@<64-hex digest>`) and the edge's own debris (`.extract-<n>`, `.sweep-<name>-<n>`), and only under valid account and app names. It never touches bare names, files, links, or anything it doesn't recognise. Each app keeps its `current` tree. Every other release tree is renamed before the sweep returns, then removed in the background. `ensureExtracted` verifies the signed release again before extracting a fresh copy.

Paul's rulings, 2026-10-25, on Astra's round 3 escalations:
- **The guarantee against an old edge:** systemd stops an edge before it starts the next. The edge only runs as `carlos-edge.service`.
- **A lock this edge cannot hold:** it serves anyway and raises an ALERT, so a lock-file fault doesn't take static sites down.
