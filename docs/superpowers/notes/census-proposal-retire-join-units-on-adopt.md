# Census approval: retire-join-units-on-adopt

Ruling `census-ruling-retire-join-units-on-adopt`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/systemunits.go` `ensureSystemUnits` | body | unchanged (5) | root (the hourly carlos adopt pass, carlos-adopt.timer, and the -config-only/-stage-only passes; never -restart-only): after the apply lock is taken and systemctl has answered, and before the already-armed early return, calls retireUnitsIn(<etc>/systemd/system, retiredUnits, its own systemctl seam) to disable --now, then remove, the units an earlier build installed and this one no longer ships (the compiled-in exact names carlos-system-join.path and carlos-system-join.service); an error is logged and never stops the arming; under a running apply (lock held) or a silent systemctl nothing is retired; no read added in this body (the reads are in retireUnitsIn) (#454) |

Envelopes re-pinned: `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `internal/host/systemunits.go` `ensureSystemUnits`: authority, task F,J4. Basis: rev3=PROPOSED-activation-tools;run=27;basis=automated offline transaction removed; retains preceding integrated classification: root-input;kept=F;scope=protected-decision-only;rev3=census-ruling-db-region-forward-1;identity=root (the adopt pass);basis=installs carlos-dbread.socket and carlos-dbread@.service with the other system units, asks one more is-active and arms the socket, never the service template; read sites unchanged, offsets moved; main's F authority retained; round 1: arms carlos-dbread.socket only when the installed host.env arms db reads (dbReadsSocketWanted reads its six db-reads keys through readClaimUnitFile, which the scanner does not name), and stops and disables it elsewhere

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/host/retiredunits.go:retireUnitsIn`: reads +file:Glob ×2, +file:Lstat; written legacy, accepted-legacy, frozen
- quiet `internal/host/retiredunits.go:retireUnits`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `4337475617b84cadf26e62a31387b7de1b6e9174bf5e6fa4d191f2d2a024e930` → `9e0c4a0c3c5299f68a046e989f49f35cfd2af82dbc76f2e5f00d15512f101a9d`.

Overlay: `internal/provision/testdata/plan14-root-reads-retire-join-units-on-adopt.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
