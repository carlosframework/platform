# Census approval: nearest-region-b

Ruling `census-ruling-nearest-region-b`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `accounts.go` `runAccountsMigrate` | body | unchanged (9) | reads the hostname history's floor before it opens the registry (checkMigrationFloorNow: GETs control/hosts-used/@floor from the deployment store, the one store the verb uses) and refuses below it; before any write it reads each planned record's source and destination keys and refuses a plan that would create a data-kind record (refuseDataRecords), and each record copy checks the same again (copyMigrationRecord) and never writes a data-kind record; no marks, no new kind of read, no path or input a tenant, app or box agent can name |

Envelopes re-pinned: `.`, `internal/layout`, `internal/provision`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `accounts.go` `runAccountsMigrate`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input

Seal: `125c5c411cd0a04000d9652800b51bc7c066081c00753fb1c7b6ee0b6e717dbd` → `f4e36134015ec6d09bada7be500c8faad22450afda12d033a8e3e24b1e8bb361`.

Overlay: `internal/provision/testdata/plan14-root-reads-nearest-region-b.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
