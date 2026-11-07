# Census approval: claim-ux-edge

Ruling `census-ruling-claim-ux-edge`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/demo_assets/banner.css` `external` | body | unchanged (1) | Restyled the fixed embedded banner layout for a one-line summary with a no-script details element; still compiled-in bytes under the reserved asset path, no imports or URLs. |
| `internal/edge/demo_banner.go` `transformDemoHTMLResponse` | body | unchanged (1) | Passes the route's known demo expiry into the injected banner markup for the hours-left text; same bounded sniff and streaming injector, no new reads. |

Envelopes re-pinned: `internal/edge`, `internal/edge/demo_assets`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/demo_assets/banner.css` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-2;basis=demo_assets/banner.css:1-31 is the fixed embedded warning layout, referenced by demo_banner.go:22 and served only under the reserved asset path at :91. No external imports, URLs, runtime path or app-selected content; stylesheet bytes are compiled into the edge.
- `internal/edge/demo_banner.go` `transformDemoHTMLResponse`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-2;basis=demo_banner.go:212-282 transforms the app HTTP response stream. The new ReadAll at :228 is bounded to 512 bytes of response Body for sniffing, not a filesystem read. HTML is streamed through the bounded-prefix injector; unsupported active types/charsets/encodings refuse and stale representation metadata is removed.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/edge/demo_assets/moved.css:external`: reads +file:external; written legacy, accepted-legacy, frozen
- reads `internal/edge/demo_traffic.go:Edge.demoProxy`: +registry:DemoExpiresAt; keeps legacy, task accepted-legacy

Seal: `61027a32e31cb7ce017304f526f668c26980999e2699a3013a82e2630164143e` → `889ce9f72f93b581b29527e5c5d4410b47732424ce8ce45c080904ebb6c52195`.

Overlay: `internal/provision/testdata/plan14-root-reads-claim-ux-edge.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
