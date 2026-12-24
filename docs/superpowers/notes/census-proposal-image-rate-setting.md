# Census approval: image-rate-setting

Ruling `census-ruling-image-rate-setting`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/imagearm.go` `Edge.EnableImageResize` | body | unchanged (2) | hands the config's Rates to the one admission it makes; its comment says a changed rate takes a restart. no read added, read sites unchanged (2). |
| `internal/edge/imagearm.go` `type ImageResizeConfig` | body | unchanged (1) | one more field, Rates: four integers, zero meaning the defaults. no read added, read sites unchanged (1). |
| `internal/host/imagearm.go` `armEdgeImageResize` | body | unchanged (1) | takes the two rates through edge.ImageRatesFrom from the getenv it already uses for the slots, passes them on, logs a setting it could not read by name and never by value, and adds the rates to the arming line. A bad value never stops the arming. no file read added, read sites unchanged (1). |

Envelopes re-pinned: `internal/edge`, `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/imagearm.go` `Edge.EnableImageResize`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-edge-image-resize-1;basis=new: stores the armed state once (admission, key cache, helper socket path). The file:Open sites are the config's Open field, a function that opens a sealed key in memory; no file is opened.
- `internal/edge/imagearm.go` `type ImageResizeConfig`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-edge-image-resize-1;basis=new: the arming's settings. The file:Open site is the name of its Open field, a key-opening function; no file is opened.
- `internal/host/imagearm.go` `armEdgeImageResize`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-edge-image-resize-1;basis=new: in the agent as carlos, off the serving path, only with CARLOS_IMAGE_RESIZE=1 and the asset cache: loads the box's secrets keys through the constructor the agent already uses, asks the helper's fixed socket what it is (through unixdial.Checked, as the edge's jobs dial it), and arms the edge. The file:Open site is the config's Open field, not a file.;rev3=census-ruling-edge-image-resize-2;basis=in the agent as carlos: arms only on the engine this build pins (imagehelper.For), keeps asking the helper's fixed socket every 5 s four times and then every minute until it answers with that engine, with the waits behind a test seam; arms nothing when no helper is pinned for the platform. no read added, read sites unchanged (1).

Seal: `60377fc1f786dc15a0d813888355c1ba6efdd2ff36fd8a9a9cb07b96f08951d7` → `dd168eb9e1561c1a8b02e33940a493a80d2e53a97d3035d89e844a73c28e2756`.

Overlay: `internal/provision/testdata/plan14-root-reads-image-rate-setting.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
