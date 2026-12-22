# Census approval: deterministic-media-reaper-mode

Ruling `census-ruling-deterministic-media-reaper-mode`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/media-engine/reaper.tf` `external` | body | unchanged (1) | Pin the reaper.py ZIP entry mode to 0664 across checkout umasks. No new read or change to Lambda code or permissions. |

Envelopes re-pinned: `infra/modules/media-engine`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `infra/modules/media-engine/reaper.tf` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-media-conversion;basis=new: a Python 3.13 Lambda on a 1-minute EventBridge rule that stops this cluster's tasks older than reaper_max_age_minutes; its role can only list, describe and stop tasks in this cluster and log to its own group.

Seal: `178c04ce4e197d316011666cb28b3e4b477c9738bbba8f661ed59d5a96833dc6` → `440e19f33bb2a01bfe5512ea535ee47c19a38d8460a531c5c15d9f7d8d5beea2`.

Overlay: `internal/provision/testdata/plan14-root-reads-deterministic-media-reaper-mode.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
