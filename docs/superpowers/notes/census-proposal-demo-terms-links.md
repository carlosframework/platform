# Census approval: demo-terms-links

Ruling `census-ruling-demo-terms-links`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/demo_assets/banner.css` `external` | body | unchanged (1) | Add spacing and wrapping for the optional terms anchor in the compiled-in banner stylesheet; no URL, import, script or runtime read added. |
| `internal/edge/demo_banner.go` `transformDemoHTMLResponse` | body | unchanged (1) | Pass the configured terms URL through the existing bounded-prefix banner injector; no new reads, response policy and streaming behavior unchanged. |
| `internal/edge/demo_traffic.go` `Edge.demoProxy` | body | unchanged (2) | Pass the edge's optional terms URL into the resident demo banner transport; no new registry fields or reads, serving and forwarding authority unchanged. |

Envelopes re-pinned: `internal/edge`, `internal/edge/demo_assets`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/demo_assets/banner.css` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-2;basis=demo_assets/banner.css:1-31 is the fixed embedded warning layout, referenced by demo_banner.go:22 and served only under the reserved asset path at :91. No external imports, URLs, runtime path or app-selected content; stylesheet bytes are compiled into the edge.;rev3=census-ruling-claim-ux-edge;basis=Restyled the fixed embedded banner layout for a one-line summary with a no-script details element; still compiled-in bytes under the reserved asset path, no imports or URLs.;rev3=census-ruling-claim-countdown;basis=Arrange the warning and remaining time on two rows below 640px, keeping the icon and chevron beside them; no URLs, script, inline style or root inputs added.
- `internal/edge/demo_banner.go` `transformDemoHTMLResponse`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-2;basis=demo_banner.go:212-282 transforms the app HTTP response stream. The new ReadAll at :228 is bounded to 512 bytes of response Body for sniffing, not a filesystem read. HTML is streamed through the bounded-prefix injector; unsupported active types/charsets/encodings refuse and stale representation metadata is removed.;rev3=census-ruling-claim-ux-edge;basis=Passes the route's known demo expiry into the injected banner markup for the hours-left text; same bounded sniff and streaming injector, no new reads.
- `internal/edge/demo_traffic.go` `Edge.demoProxy`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-2;basis=demo_traffic.go:537-558 reads the supplied Route.Host and IsForward to install resident banner or forwarding transports before reload wrappers. No new registry lookup; resident content is transformed once, forwarded representations remain unchanged.;rev3=census-ruling-claim-ux-edge;basis=Reads the existing registry field DemoExpiresAt (already used for serving admission) to give the banner its end time; display only, grants no serving authority.

Seal: `eea13e9a0b04164ea3fc7f8258bd1ab0a613d1e23ffe0cd028bc85058576c248` → `c8e2c7ed3850823a8e379d880738982772b870ad8549238cc02abce24c80eb93`.

Overlay: `internal/provision/testdata/plan14-root-reads-demo-terms-links.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
