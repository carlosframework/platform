# Census approval: group-verb-followups

Ruling `census-ruling-group-verb-followups`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/grouproll/plan.go` `Engine.Plan` | body | unchanged (1) | a missing or unreadable provider-observation.json is refused as observation instead of passing the read error through (same file, same read) |
| `internal/grouprollaws/group.go` `Adapter.TemplateRelease` | body | unchanged (1) | the DescribeLaunchTemplateVersions read goes through readCall, which retries the same request while AWS throttles it (no new read) |
| `system_group.go` `runSystemGroup` | body | unchanged (1) | an empty verb (the group fallback: bare, -h, unknown verb) prints the group help first, before the root and box refusals: it reads no file, flag, environment or provider and changes nothing (Astra r1 P1); every other verb is unchanged |

Envelopes re-pinned: `.`, `internal/grouproll`, `internal/grouprollaws`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/grouproll/plan.go` `Engine.Plan`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-group-roll-verb;basis=reads provider-observation.json from the operator's own 0700 state directory
- `internal/grouprollaws/group.go` `Adapter.TemplateRelease`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-group-roll-verb;basis=reads the launch template's user data from the EC2 answer (in memory, 4 MiB cap)
- `system_group.go` `runSystemGroup`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-group-roll-verb;basis=lstats /etc/carlos/host.env to refuse running on a carlos box (euid 0 is refused first); routes the roll, replace, remove, cancel-drain and probe verbs to the engine after refusing missing arguments

Seal: `0c649af234a7b89a75479e59e705307e3293a59439b7b251dd4558bd46ef2100` → `9c74b9876a13a3a3802860fe44406898c8bcbfd3bd22e8172a59a02674c3b4af`.

Overlay: `internal/provision/testdata/plan14-root-reads-group-verb-followups.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
