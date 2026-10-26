# Census approval: analytics-onramp

Ruling `census-ruling-analytics-onramp`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/telemetry/telemetry.go` `Resolve` | body | unchanged (2) | An empty app name now returns the account setting alone instead of reading apps/<sqid>//telemetry.json; same object family (the account telemetry object), no new root read. |

Envelopes re-pinned: `.`, `internal/telemetry`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `internal/telemetry/telemetry.go` `Resolve`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=PROPOSED-s3-change-index;identity=unchanged (the console and the agent);basis=the fold over the defaults moved into Fold, which the agent's switch pass calls over cached settings; the same two telemetry.Read calls, offsets moved

Seal: `deeddee1bf22a18562acda97cc34c6d73ee0dff1825100c73fa0be4c6a3f3e7b` → `f5afdacd495705841fcc8441eaefe0efb9db7056de281bb06d1714960a5575b7`.

Overlay: `internal/provision/testdata/plan14-root-reads-analytics-onramp.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
