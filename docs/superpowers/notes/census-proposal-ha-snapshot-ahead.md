# Census approval: ha-snapshot-ahead

Ruling `census-ruling-ha-snapshot-ahead`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/activator/hawake.go` `ExecBackend.restoreHAGenerations` | body | unchanged (7) | after the restored files are staged, logs and pages when the start left stored data out; no new read or write (#2176) |

Envelopes re-pinned: `internal/activator`, `internal/dbreads`, `internal/lease`, `internal/ops`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/activator/hawake.go` `ExecBackend.restoreHAGenerations`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-ha-generations;basis=new (Task 5): the generations take on the wake: StartGeneration over the data bucket (head.json, the predecessor generation's listing and server-side copies into g-<N>), the keep rule (only when head names the marker holder's generation), RestoreTake from g-<N>, files restore and fence, Switch, all before spawn; data-bucket objects written only by holders of this host's lease;rev3=census-ruling-ha-small-fixes;basis=keptBaseline now says whether the marker's own files manifest could be had; when it could not, the kept copy is set aside and the wake restores from the store as an unkept one does (#2179); no read added;rev3=census-ruling-ha-point-copy;basis=a comment only: why nothing is kept after an operator's point, which now leaves the marker unclean; no statement and no read changed (#2192);rev3=census-ruling-ha-crash-incident;basis=keeps a crash's copy before the set-aside and notes the run before the switch, both in the agent's own files; the same store reads in the same order (#2176)

Seal: `bc696cc2a4be87447079f2b33dee01a65b9f256f93b8647829f2045191befeaf` → `a27a38582097ee8d88cec73ef613a4514d47e91d05091374171bcdcec1e2f5e1`.

Overlay: `internal/provision/testdata/plan14-root-reads-ha-snapshot-ahead.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
