# Census approval: sec-h3-m3-envelope

Ruling `census-ruling-sec-h3-m3-envelope`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `accounts.go` `runAccountsMigrate` | body | unchanged (9) | H3-M3 r3: before any write or route stamp, after refuseDataRecords, snapshotConfig (accounts_sealed.go) GETs each planned config bundle (config.json, environments/*.json, instances-config/*.json under the plan's own source prefix, the same deployment store) ONCE into an in-memory snapshot and refuses the plan if any secret is a v2 envelope (appconfig.EnvelopeBound, a prefix check, no key). The copy loop moved verbatim into copyMigrationPlan, which returns errors instead of exiting and takes config bundle bytes from the snapshot (never re-reading the source config), other objects from store.Get as before; after the copy reportConfigChanged GETs each snapshotted key once more and only prints the keys whose bytes changed. Parsed config only decides a refusal or a printed key; nothing is opened, run or followed from it; adds a refusal, removes none |

Envelopes re-pinned: `.`, `internal/appconfig`, `internal/moves/archive`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `accounts.go` `runAccountsMigrate`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input;rev3=census-ruling-nearest-region-b;basis=reads the hostname history's floor before it opens the registry (checkMigrationFloorNow: GETs control/hosts-used/@floor from the deployment store, the one store the verb uses) and refuses below it; before any write it reads each planned record's source and destination keys and refuses a plan that would create a data-kind record (refuseDataRecords), and each record copy checks the same again (copyMigrationRecord) and never writes a data-kind record; no marks, no new kind of read, no path or input a tenant, app or box agent can name

Seal: `3d13ade9d1fce3bc1a7d7250d75f2cc5ea3563ca6426401f428ca3a86af19619` → `76f69ece310924c374511605d0f6c718464d6374292961ca6a53955ec36f6e21`.

Overlay: `internal/provision/testdata/plan14-root-reads-sec-h3-m3-envelope.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
