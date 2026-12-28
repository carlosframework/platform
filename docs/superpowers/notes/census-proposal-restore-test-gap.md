# Census approval: restore-test-gap

Ruling `census-ruling-restore-test-gap`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/alerting`, `internal/dbdoor`, `internal/dbreads`, `internal/ops`, `internal/provision`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- reads `internal/ops/hibernate_verify.go:HibernatingHosts`: +registry:ImportGate; keeps legacy, task accepted-legacy

Seal: `ea03cad1fcc65171668ab6a84084425649f026850a64b40854d4217af601f68e` → `eb98361b27043508edc4b6ffbb8cd182a93a21b55025a689d2858c0fe86afff9`.

Overlay: `internal/provision/testdata/plan14-root-reads-restore-test-gap.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
