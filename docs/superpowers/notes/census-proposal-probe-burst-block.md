# Census approval: probe-burst-block

Ruling `census-ruling-probe-burst-block`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/guard.go` `Edge.noteBurst` | body | unchanged (3) | after the not-found check, returns early (counts nothing) when the request matched no rule and its path names a site icon (burstIconPath: favicon.ico/.png/.svg, favicon-*.png, apple-touch-icon*.png, a pure string test on r.URL.Path); no new read, no file or store access, only fewer counts |

Envelopes re-pinned: `internal/edge`, `internal/edgeguard`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/guard.go` `Edge.noteBurst`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-probe-burst-limit;basis=new: in the observer defer, counts a not-found (a 404, or a hard or probe match) from a non-browser client (no Sec-Fetch-Mode) toward the in-memory probe-burst limiter, keyed by the route's account/app; on a trip mints a reference code, files a Trip record into the in-memory recorder and queues notices to peer edges; the sites are the route value passed in; reads no file, store or registry; no new root read or write kind;rev3=census-ruling-agent-start-demo-log-skip;basis=skips only the in-memory Trip record when demoUnrecorded(rt, r); cooling, the limiter and peer notices are unchanged; no new read

Seal: `f79b455e32eb0f63e19ba8b5c67129e1af9315b8650c9e0807e83ec630a82182` → `94ccbabaf19c3a449cec248a0c32fcc8593c82d3f7f433c6a48b6e0fdf068167`.

Overlay: `internal/provision/testdata/plan14-root-reads-probe-burst-block.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
