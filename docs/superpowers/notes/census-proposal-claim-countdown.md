# Census approval: claim-countdown

Ruling `census-ruling-claim-countdown`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/demo_assets/banner.css` `external` | body | unchanged (1) | Arrange the warning and remaining time on two rows below 640px, keeping the icon and chevron beside them; no URLs, script, inline style or root inputs added. |

Envelopes re-pinned: `internal/edge`, `internal/edge/demo_assets`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/demo_assets/banner.css` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-2;basis=demo_assets/banner.css:1-31 is the fixed embedded warning layout, referenced by demo_banner.go:22 and served only under the reserved asset path at :91. No external imports, URLs, runtime path or app-selected content; stylesheet bytes are compiled into the edge.;rev3=census-ruling-claim-ux-edge;basis=Restyled the fixed embedded banner layout for a one-line summary with a no-script details element; still compiled-in bytes under the reserved asset path, no imports or URLs.

Seal: `cd001bf3a9a8871f12d1ca9cfa0a925760c1fc345dc911246ffaabc235dfabf6` → `5b31785441c6a48ddae93e9f3c0f8962f7983b55d89b3acb90d9a6b505647b36`.

Overlay: `internal/provision/testdata/plan14-root-reads-claim-countdown.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
