# Census approval: offline-move-trim-t1

Ruling `census-ruling-offline-move-trim-t1`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

Envelopes re-pinned: `internal/activator`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Seal: `a864cf31b6bf2c30b5aa8c2647835efdc456f34f4945eea12751daab2457728e` → `a864cf31b6bf2c30b5aa8c2647835efdc456f34f4945eea12751daab2457728e`.

Overlay: `internal/provision/testdata/plan14-root-reads-offline-move-trim-t1.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
