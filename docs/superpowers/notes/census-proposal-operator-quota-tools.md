# Census approval: operator-quota-tools

Ruling `census-ruling-operator-quota-tools`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `accounts_plan.go` `runAccountsPlanWithSession` | body | unchanged (1) | adds --no-notify, passed to setAccountPlan as a query flag, and prints who was emailed; the one read (the --sponsored file) is unchanged |

Envelopes re-pinned: `.`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `accounts_plan.go` `runAccountsPlanWithSession`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=PROPOSED-design-plans-and-caps;basis=CLI reads the operator's own --sponsored limits file and sends it to the console; runs as the invoking user, no root decision.

Seal: `511dbd524c7b022ce8d1e7c45ceacc1a59ff155c8cb7cab0fee1fef283acebd0` → `60377fc1f786dc15a0d813888355c1ba6efdd2ff36fd8a9a9cb07b96f08951d7`.

Overlay: `internal/provision/testdata/plan14-root-reads-operator-quota-tools.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
