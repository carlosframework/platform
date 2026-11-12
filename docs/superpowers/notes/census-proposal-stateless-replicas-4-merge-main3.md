# Census approval: stateless-replicas-4-merge-main3

Ruling `census-ruling-stateless-replicas-4-merge-main3`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`, `internal/edge`, `internal/host`, `internal/provision`.

Merge of main 3eff9a80 (b997d89b account subdomains, 3eff9a80 DBForward trace) into this branch. No census unit changed on both sides, so no unit is re-frozen; each envelope above holds files both sides changed and is re-pinned over the merged bytes. Main's own units are under its account-subdomains ruling; this branch's are under its earlier stateless-replicas-4 rulings.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Seal: `55d66980f8db645c762b56e20b5eabba09d8e1f2ab79de5e089ff087ad677bc3` → `55d66980f8db645c762b56e20b5eabba09d8e1f2ab79de5e089ff087ad677bc3`.

Overlay: `internal/provision/testdata/plan14-root-reads-stateless-replicas-4-merge-main3.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
