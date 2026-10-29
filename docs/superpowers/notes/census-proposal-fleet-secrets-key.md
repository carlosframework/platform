# Census approval: fleet-secrets-key

Ruling `census-ruling-fleet-secrets-key`. The independent reviewer approves or rejects every change below, 7 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/registry/fleets.go` `Registry.migrateFleets` | sites | +file:Exec ×4, +registry:sql ×4 | fleet secrets key (#366): four more idempotent migration statements: ALTER TABLE fleets ADD COLUMN for secrets_pubkey, secrets_key_fp, secrets_key_set_at, secrets_key_set_by (duplicate column ignored) and CREATE UNIQUE INDEX IF NOT EXISTS fleets_secrets_key_fp ON fleets (secrets_key_fp) WHERE secrets_key_fp != ''; CREATE TABLE IF NOT EXISTS fleet_secrets_key_fps (fp primary key, fleet, account, at), the permanent reservation of every registered fingerprint to its fleet, and an idempotent backfill INSERT ... SELECT of the fleets rows' current non-empty fingerprints ON CONFLICT(fp) DO NOTHING; fixed SQL, no new read of any input |

Envelopes re-pinned: `.`, `internal/appconfig`, `internal/hostops`, `internal/moves`, `internal/objstore`, `internal/registry`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/registry/fleets.go` `Registry.migrateFleets`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `appconfig_cli.go:secretsKeyFingerprint`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- new `fleets.go:readFleetPubKeyFile`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- new `internal/registry/fleets.go:Registry.SetFleetSecretsKey`: reads +file:Exec ×2, +file:QueryRow, +registry:remote ×2, +registry:sql, +whole:remoteClient ×2; written legacy, accepted-legacy, frozen
- other `changed registry schema`: closed only if it is the registry schema (re-pinned)
- reads `internal/registry/fleets.go:Registry.GetFleet`: +registry:SecretsKeyFP, +registry:SecretsKeySetAt, +registry:SecretsKeySetBy, +registry:SecretsPub; keeps legacy, task accepted-legacy
- reads `internal/registry/fleets.go:Registry.ListFleets`: +registry:SecretsKeyFP, +registry:SecretsKeySetAt, +registry:SecretsKeySetBy, +registry:SecretsPub; keeps legacy, task accepted-legacy
- reads `internal/registry/remote_dispatch.go:Registry.dispatchRemote`: +registry:At, +registry:By, +registry:KeyFP, +registry:Name, +registry:Pub; keeps hint, task E2

Seal: `d92c9d40eb2a9e66c859e2fe6df3af10a1b9d3a83b1d717ec928cb432eebb1aa` → `9df7f5aca9a502966c9643b7062829c1c25bfbd86fa20e92d764d66f676d2cd6`.

Overlay: `internal/provision/testdata/plan14-root-reads-fleet-secrets-key.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
