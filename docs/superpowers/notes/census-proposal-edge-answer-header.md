# Census approval: edge-answer-header

Ruling `census-ruling-edge-answer-header`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/cookiescope.go` `Edge.boxResponseModifier` | body | unchanged (1) | keeps the name and box tag a fleet or link box gave its own 503, checked by boxRefusal against a fixed shape and never the turned-off page name; no read added |
| `internal/edge/cookiescope.go` `Edge.responseModifier` | body | unchanged (2) | calls stripPlatformAnswers in place of stripAppHolder: an app response also loses X-Carlos-Answer and X-Carlos-Box; no read added |

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/cookiescope.go` `Edge.boxResponseModifier`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-edge-image-resize-1;basis=new: hands the route to responseModifier, as the arms did before, and afterwards puts back the Carlos-Image a fleet's or a link's box set on an image path's response. Reads nothing of the route itself. Serving only.
- `internal/edge/cookiescope.go` `Edge.responseModifier`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-edge-asset-cache-3;basis=the ModifyResponse hook now also strips any asset cache header or trailer the app set (stripAssetResponseHeaders, stripAssetTrailers: X-Carlos-Asset-Fill, X-Carlos-Asset-Fill-Ack, X-Carlos-Asset-Expires, Carlos-Cache) between the purge channel and the cookie scoping; it deletes response headers only; read sites unchanged (2); no read added;rev3=census-ruling-region-ha-p1b2;basis=region HA P1b-2: strips an app-supplied X-Carlos-Holder (header, announced trailer name, trailer values at body close) so only the platform names a lease holder; same reads;rev3=census-ruling-edge-page-cache-1;basis=after the purge channel, records the app's Carlos-Page-Cache response header into the request's in-memory page mark holder (takePageMark, final responses only) and calls a nil-in-production test seam, before the existing scrub deletes the header; read sites unchanged (2); no read added

Seal: `1380b2b7bc944eff9d35902ca3fa8e01f135f89014091d6b69da766261af5b40` → `8d6f36f3d84306c01a408091eaae29c781b88bda05f6efde6f65ebb7f038f3d5`.

Overlay: `internal/provision/testdata/plan14-root-reads-edge-answer-header.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
