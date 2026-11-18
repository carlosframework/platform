# Census approval: aws-followups-1143

Ruling `census-ruling-aws-followups-1143`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/hostfence/writer.go` `OpenRootFenceStore` | body | unchanged (1) | the literal config now carries rootaws.BoundedHTTPClient(), so the STS AssumeRole exchange (which the credentials cache runs with the deadline removed) and the S3 client have header and body stall bounds; credentials file reads, mode checks, receipt check and credential selection unchanged; no read added |

Envelopes re-pinned: `internal/hostenv`, `internal/hostfence`, `internal/rootaws`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/hostfence/writer.go` `OpenRootFenceStore`: authority, task F,J4. Basis: rev3=PROPOSED-activation-tools;identity=root fence service and explicit installer uid 0;basis=dedicated root fence credentials retain 0400 compatibility; 0600 needs a matching protected installation receipt; absent explicit installation keeps prior refusal

Seal: `33e5eaaa9b2d80f6f8f5de8d04e908e39ecfc820c5fe7b44c870e671565e1063` → `33e5eaaa9b2d80f6f8f5de8d04e908e39ecfc820c5fe7b44c870e671565e1063`.

Overlay: `internal/provision/testdata/plan14-root-reads-aws-followups-1143.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
