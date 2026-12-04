# Census approval: h3m2-bulk-bind

Ruling `census-ruling-h3m2-bulk-bind`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `releases_authorize.go` `runReleasesAuthorize` | body | unchanged (1) | Returns an error instead of exiting (registered rawErr) and dispatches --all to runAuthorizeAll, which only talks to a console over the CLI API (GET/POST /releases/unbound) and refuses direct-store mode. The single-version path and its reads are unchanged; no new read. |

Envelopes re-pinned: `.`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `releases_authorize.go` `runReleasesAuthorize`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input

Seal: `c44d75e0ac841af1e26b56a31875c176681750c5713b559258105cb4b62e70cf` → `c00d2475790769a2f0078cdade2cc456f7954777f806043fb1c9cbb2350a3459`.

Overlay: `internal/provision/testdata/plan14-root-reads-h3m2-bulk-bind.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
