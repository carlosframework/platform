# Census approval: audit-gate-vet-staticcheck

Ruling `census-ruling-audit-gate-vet-staticcheck`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/hostbox/regionalworker.go` `RegionalWorker.runHost` | body | unchanged (5) | removed an empty if whose body was only a comment (staticcheck SA9003/SA4017: strings.HasPrefix result ignored); the comment stays. No behaviour change, no read added. |

Envelopes re-pinned: `.`, `internal/edge`, `internal/hostbox`, `internal/schedule`, `internal/tunnelclient`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/hostbox/regionalworker.go` `RegionalWorker.runHost`: authority, task C,J2,J4. Basis: root-input

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `staticcheck.conf:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `3f7dc37d114377b168c6bc1ae48e7bf815dbc1f5a569274af642e00e7d08ca2a` → `d4d3f367ca135da40d2c392d22b51669281d2d8268c0a5aa22ebf738cbe65080`.

Overlay: `internal/provision/testdata/plan14-root-reads-audit-gate-vet-staticcheck.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
