# Census approval: stateless-failed-release-held

Ruling `census-ruling-stateless-failed-release-held`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/activator/statelessrelease.go` `Service.PrepareStatelessRelease` | body | unchanged (17) | Distinguish an observed failed or unknown coordinator deploy from a transient release admission refusal using wrapped existing errors; preserve the existing unknown-result reason; no new read or coordinator write. |
| `internal/activator/swap.go` `Service.Swap` | body | unchanged (13) | Classify a proven stateless release failure, or the same deploy's durable failed or unknown phase, through the existing SwapFailed hold mechanism. Preparation precedes stopping the incumbent, so report overlap semantics even if the requested swap is hold. Stateful path unchanged; no new root input. |

Envelopes re-pinned: `internal/activator`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/activator/statelessrelease.go` `Service.PrepareStatelessRelease`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-stateless-replicas-1;basis=Read durable deploy evidence and canonical target via existing-record observation seam; use coordinator authority only for this path, persist releasing before exec and require proof plus SafeUntil before success; commandless binary verifies staged artifact separately; R11 lets the current term retake pending via the typed begin gate; R12 follows renewed SafeUntil through the existing command supervisor instead of a fixed initial context deadline; no new store polling or direct typed record writer callsite. Fix round 1 replaces the frozen-carrier re-observation with an identical released writer replay; command execution, proof and authority gates remain. Fix 3b round 1 I2 / R20: only the matching released branch calls the backend escrow initializer. Held authority is reused; absent trio can acquire through the existing coordinator adapter. No release rerun, deploy mutation, new record read or loop; existing final-exec checks from 3a remain unchanged. Final review I2: keep pre-releasing refusals pending; only a command ReleaseError or an actual artifact digest mismatch becomes failed. Releasing uncertainty still fences automatic reruns; begin, authority, execution and proof gates remain.
- `internal/activator/swap.go` `Service.Swap`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-stateless-replicas-1;basis=Task 3a: Verify the target canonical mode and prepare its durable stateless release before stopping the incumbent. A mode change forces the existing proven hold path; same-mode stateless overlap uses local lifecycle gates and the final current-record check, without a serving lease. CI fix 1: defer a missing registry row to the existing release checks only for stateful rootfs overlap, preserving disabled/newest checks and committedGood refusal. Stateless modes, transitions, binary/foreign/hold paths still fence before preparation. No new reads. Final review C1/R26: include incumbent Gen.Stateless as declaration evidence, so only matching good stateful recovery/config attempts can skip canonical lookup. Fresh route, release, ownership and stop gates unchanged.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- reads `internal/activator/stateless.go:Service.prepareStateless`: +registry:Digest, +registry:Version ×2, +whole:Route ×3; keeps legacy, task accepted-legacy
- reads `internal/activator/stateless.go:Service.statelessFinalRecord`: +registry:Digest, +registry:Version, +whole:Route; keeps legacy, task accepted-legacy

Seal: `86aa1e39a21072d17678411a4047983a756494b84a25f7719c0cdf4a61cd1b85` → `657f81eeea52785b75f92a42064f63f218787f712ef313e2acf44f7e664e16b9`.

Overlay: `internal/provision/testdata/plan14-root-reads-stateless-failed-release-held.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
