# Census approval: static-error-page-headers

Ruling `census-ruling-static-error-page-headers`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/static.go` `staticSite.serveFile` | body | unchanged (2) | the non-200 branch (a _redirects 404 page) now copies the four pagePolicyHeaders values from the in-memory _headers lookup result (extra) onto the response before WriteHeader; the same Open and open-file Stat of the same resolved file; no read added, no root decision |

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/static.go` `staticSite.serveFile`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=PROPOSED-static-redirects;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=root-input; serveTree's former Open and open-file Stat of the file serveTree resolved inside the extracted, digest-verified tree, unchanged, plus a non-200 branch that copies the same open file under a _redirects 404 status; no root decision;rev3=census-ruling-static-headers;basis=takes the in-memory _headers lookup result (extra) and, on the 200 branch only, wraps the writer in headerWriter, which sets those header values on 200/206/304 at status time; the same Open and open-file Stat of the same resolved file; no read added, no root decision;rev3=census-ruling-static-markdown-twins;basis=Accepts a forced representation content type for ordinary and non-200 responses, including tag fallback; existing os.Open and open-file Stat now operate on the selected HTML or Markdown file inside the extracted digest-verified tree; no additional read site and no root decision.

Seal: `ce6e123ac6a66f77f39ca4047576789f31868b5422c6a9a67231e82c71a14764` → `4d4fdb77961d811bcfeae751b17089f0104d2333923a15b4c1ab5cc05d58d89f`.

Overlay: `internal/provision/testdata/plan14-root-reads-static-error-page-headers.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
