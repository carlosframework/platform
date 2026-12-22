# Census approval: app-door-pages

Ruling `census-ruling-app-door-pages`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/gate/login.html` `external` | body | unchanged (1) | the inline stylesheet is replaced by the shared one ({{cardCSS}}) and a constant padlock ({{mark}}) is added; form, fields and text unchanged; no read added |
| `internal/gate/signin.html` `external` | body | unchanged (1) | the inline stylesheet is replaced by the shared one ({{cardCSS}}) and a constant padlock ({{mark}}) is added; links, conditions and text unchanged; no read added |

Envelopes re-pinned: `internal/edge`, `internal/gate`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/gate/login.html` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/gate/signin.html` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-signin-gate;basis=#852 new: the Sign-in page template, embedded in the binary. Static text and fields; no read at runtime beyond the embed.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/gate/card.css:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `440e19f33bb2a01bfe5512ea535ee47c19a38d8460a531c5c15d9f7d8d5beea2` → `66f752d9797b70070a56a73de0343f6e0ee70650271e2dd0f2ee5be8cfe402d4`.

Overlay: `internal/provision/testdata/plan14-root-reads-app-door-pages.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
