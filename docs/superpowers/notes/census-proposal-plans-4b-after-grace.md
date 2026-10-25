# Census approval: plans-4b-after-grace

Ruling `census-ruling-plans-4b-after-grace`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

Envelopes re-pinned: `internal/console`, `internal/mail`, `internal/objstore`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Seal: `0c4eabfe38e12b098285bdeb5ceb0b16e5333928f5b02e160a6b16b5fd9ce1e0` → `0c4eabfe38e12b098285bdeb5ceb0b16e5333928f5b02e160a6b16b5fd9ce1e0`.

Overlay: `internal/provision/testdata/plan14-root-reads-plans-4b-after-grace.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
