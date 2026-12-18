# Census approval: deploy-redirect-watch

Ruling `census-ruling-deploy-redirect-watch`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `deploy.go` `checkTarget` | body | unchanged (1) | #2012: marks the watch poll with watchProbe so the watch client stops at a redirect in header mode (version read from the first answer, a 3xx stamped with the release counts as live) and follows a build probe redirect only on its own origin (scheme, case-insensitive host name and effective port), erroring at the 10-hop limit; a 3xx on the probe leg is never quoted: another site is named by host name, anything else, and a hop-limit loop, is the fixed "could not follow the redirect" (Astra R1 P1a); same one HTTP GET of the target origin, fewer hops followed, read site unchanged (1), none added |

Envelopes re-pinned: `.`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `deploy.go` `checkTarget`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-gated-deploy-watch-164;basis=builds the watch poll as a request so it can carry a gate pass cookie (#164), and names a 401 with no X-Carlos-Version as the password gate; same one HTTP GET of the target origin, read site unchanged (1), none added;rev3=census-ruling-signin-gate;basis=#852: a request error is rendered by watchRequestError, which names a redirect the watch would not follow in place of the raw error. Diagnosis text only; same request, no read added.

Seal: `9052f27762200dfe4825cf1cf0bca2724295629d08a3cb6aa745d97667e57c1e` → `aff250f99ea3a094d5faa9749a470ff49f049859b6a0db545156a49a573cc0c4`.

Overlay: `internal/provision/testdata/plan14-root-reads-deploy-redirect-watch.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
