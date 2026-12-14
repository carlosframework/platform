# Census approval: managed-boot-door-wait

Ruling `census-ruling-managed-boot-door-wait`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/managedboot.go` `const#1` | body | unchanged (1) | three new durations only: mbDoorPauseMax and mbArtifactPause space out the retries of store-door reads, and mbReadyMargin caps them inside the console readiness limit |

Envelopes re-pinned: `internal/host`, `internal/managedboot`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/managedboot.go` `const#1`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-managed-fleets-2b2;basis=managed-boot path and limit constants; data only (fix round 1: the 16 MiB scan limit replaced by a 1 MiB scan chunk)

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/host/managedstable.go:mbStoreBody.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- new `internal/host/managedstable.go:mbStoreReads.Open`: reads +file:Open; written legacy, accepted-legacy, frozen

Seal: `0fcb019a0eb99ddde2a7aa51f51327d1117ba5e628fcfd4cc6d20816107b5fa0` → `a9604d438b28d78314477ff78abff8c88f37a8244305ecb70bb23521ed58b0ef`.

Overlay: `internal/provision/testdata/plan14-root-reads-managed-boot-door-wait.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
