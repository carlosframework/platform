# Census approval: plain-backup-1663-t1

Ruling `census-ruling-plain-backup-1663-t1`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/dbverify`, `internal/ops`, `internal/plaincopy`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- reads `internal/ops/hibernate_verify.go:HibernatingHosts`: +registry:Hibernate; keeps legacy, task accepted-legacy

Seal: `649b7038cf3405ce7bc34d9717385aff30baaeb1fc13852677c0999c9ef80d34` → `bfbba65b718d3d83f78c90934b047fd1128575bb1d037a23b53904c36fc1791c`.

Overlay: `internal/provision/testdata/plan14-root-reads-plain-backup-1663-t1.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
