# Census approval: gvisor-slice1-control-purge

Ruling `census-ruling-gvisor-slice1-control-purge`. The independent reviewer approves or rejects every change below, 5 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/demobuild/runner.go` `Run` | body | unchanged (1) | F3: after the stop proof and before opening out/app, waits (within the build ctx) for the process-wide one-at-a-time output turn; every failure releases it, success hands it to the caller in BuildOutput. Same no-follow OpenBeneath of out/app; validation moves to readOutput. No new read path or input. F3 fix round 1: the output turn's release is deferred right after it is taken and disarmed only when a validated output hands it to the caller, so a panic in validation (debug/elf over the build's bytes) gives it back too. Same no-follow OpenBeneath of out/app and the same bounded read; no new read path or input. |
| `internal/demobuild/runner.go` `ValidateOutput` | body | unchanged (1) | F3: body split; ELF/segment/digest checks moved verbatim into validateBinary, which ValidateOutput (client side) and readOutput (root) both call. Same bounded ReadAll; checks unchanged. F3 fix round 2: validateBinary recovers a debug/elf panic on the bytes it parses and answers ErrBuild; same bounded read and checks. |
| `internal/demobuild/worker.go` `Worker.Build` | body | unchanged (1) | F3: when scratch cleanup fails and the output is discarded, releases its output turn first. No read change. F3 fix round 1: the scratch-cleanup defer releases the output turn and poisons the worker if cleanup panics, as it already did when cleanup failed. No read change. |

Envelopes re-pinned: `internal/activator`, `internal/demobuild`, `internal/instancectl`, `internal/instancefs`.

Removed units: the scan finds neither the declaration nor any of its sites.

| unit | recorded disposition | basis | what changed |
|---|---|---|---|
| `internal/instancefs/dirs_linux.go` `removeAt` | legacy, task accepted-legacy | accepted-legacy;rev3=census-ruling-carlos-run;basis=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): reached only through RemoveAllBeneath from internal/runs (staging cleanup, RemoveRunDir, SweepRunDirs), all in the agent's runs worker; removes a run's own directory without following a link | F6: deleted, replaced by treeRemover (same no-follow guarantees, no depth-64 refusal, bounded descriptors and memory). |

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

A removed unit's recorded disposition and basis are in its table above. For a removed unit or a retired envelope, confirm from the diff that the code is deleted and not moved: a read that moved shows on this card as a change to the unit that took it, and a unit moved whole shows as a new unit, a decision. Reject if a check, refusal or validation that root relies on goes with the deleted code and its callers' changes on this card do not account for that.

Recorded dispositions, which each change must still satisfy:

- `internal/demobuild/runner.go` `Run`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-1;basis=Consumes only its private root-prepared invocation, proves stop, then no-follow reads bounded diagnostics/output beneath that job.;rev3=census-ruling-gvisor-demos;basis=Task 7: retain bounded no-follow diagnostics/output reads after termination proof; filter gVisor runtime timestamp lines before returning compiler diagnostics. No new read. Task 9: Log failing steps through root logger before returning exactly ErrBuild. Existing bounded no-follow reads and termination-before-output retained.
- `internal/demobuild/runner.go` `ValidateOutput`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-1;basis=Reads bounded bytes, ELF header/program headers and computes their SHA-256; never executes output.
- `internal/demobuild/worker.go` `Worker.Build`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-agent-start-demo-1;basis=Holds the build/purge read lock through cleanup; existing bounded source read remains.;rev3=census-ruling-demo-slice-adopt;basis=Before admission, call the admit hook (nil = reconcileBudget); a pending budget change (errBudgetPending) is retried every 2 s until the job deadline, any other error fails at once. reconcileBudget reads the fixed build slice's systemctl show budget, its cgroup limit files and cgroup.events under the fixed root cgroup path, and list-jobs (a listing at the capture limit defers); only with buildPurge held exclusively, the slice empty and no build or slice job queued does it run systemctl stop on the fixed slice name. No tenant, app or agent input names a path or unit.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/demobuild/runner.go:readOutput`: reads +file:Read, +file:Stat; written legacy, accepted-legacy, frozen
- new `internal/instancefs/dirs_linux.go:treeRemover.clear`: reads +file:Fstatat; written legacy, accepted-legacy, frozen
- new `internal/instancefs/dirs_linux.go:treeRemover.open`: reads +file:Openat2; written legacy, accepted-legacy, frozen
- new `internal/instancefs/dirs_linux.go:treeRemover.remove`: reads +file:Fstatat; written legacy, accepted-legacy, frozen
- new `internal/instancefs/dirs_linux.go:treeRemover.sameTop`: reads +file:Fstat; written legacy, accepted-legacy, frozen

Seal: `dbdeb2e3a1a89cb8f33584fdb80a3bf1c5adef14ce222fef9d442ed8e059699c` → `a3f8ba38714f1cdeea10b3e5ed4402d290e88cc1cc1f3f3875f446aa46346e82`.

Overlay: `internal/provision/testdata/plan14-root-reads-gvisor-slice1-control-purge.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
