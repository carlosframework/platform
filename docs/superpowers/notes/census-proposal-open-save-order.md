# Census approval: open-save-order

Ruling `census-ruling-open-save-order`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/lease/checkpoint.go` `Held.Checkpoint` | body | unchanged (1) | the lease health read before the open save mark is removed now runs only where marks are kept (a managed box); its own reads are unchanged |

Envelopes re-pinned: `internal/lease`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/lease/checkpoint.go` `Held.Checkpoint`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-replica-wake-gap;basis=Replicate before start (#1290): decides continuity (beginContinuity) before the store opens, runs startProtected (bounded first sync; a full image when continuity is unproven) before its sync, and writes the clean record after a successful close. Same database path the caller passed; no new path, input or root decision; the agent runs it as carlos.;rev3=census-ruling-replica-gap-l1-1786;basis=#1786: when continuity is not proven, calls db.ForceFullSync() before store.Open, so the first sync is a full image; no read added;rev3=census-ruling-ha-first-upload;basis=Takes the newest local level 0 TXID (newestLocalL0) before store.Open and passes it to startProtected, with no wait for the first upload. No new read of a new path, no write.;rev3=census-ruling-mf-open-saves;basis=a proven checkpoint calls closedProven (the clean record as before, then the open save mark removed while the lease is held) in place of recordClean; its own reads are unchanged

Seal: `bbfbe65274e14ca4c4fde524f4dee83d6b5aab5478f0972f13e57b270f367379` → `9dd0a8009acd218da89c7567544b8e2fc75890f0c90558fb09381523de73e7c7`.

Overlay: `internal/provision/testdata/plan14-root-reads-open-save-order.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
