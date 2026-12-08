# Census verdict brief: branch process-formation-1743 (#1743), at 0393bd7e5

Repo carlos/platform, branch `process-formation-1743`, tip 0393bd7e5f64fe2eafd6d3d74dabf3d2d4c58ca0, in the clean worktree /home/paulca/.cache/platform-1743-rr. Main is merged in at 4b5be69ef; the diff under review is `4b5be69ef..0393bd7e5f64fe2eafd6d3d74dabf3d2d4c58ca0`.

This is the census verdict AGENTS.md "The census" requires, from the other model family (the author is Claude). Read the card `docs/superpowers/notes/census-proposal-process-formation-1743.md`, the claims `docs/superpowers/notes/census-claims-process-formation-1743.tsv` (its header states the new root reads and the registry schema change), and the branch's diff, citing the lines you read. Spec for context: `docs/superpowers/specs/2026-12-06-process-formation-design.md` (§6.3 to §6.7 are the root side).

Give a verdict, approve or reject, for every unit and every envelope on the card. Reject, as a finding the author fixes, if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a new disposition is wrong for the unit's reads; if a removed unit moved rather than went; or if the diff cannot settle any of these. Look in particular at:
- the HostSlices listing of `carlos.slice/carlos-instances.slice` (names accepted only through ParseWorkerSliceName) and the reads of `cgroup.events` and `memory.max` under a worker slice;
- `workerSliceResidue`'s two stat calls;
- the `worker_memory_max` query value root receives from the agent (judged against the size table and the fleet gate before any write);
- the registry's `process_sizes` column (`@fields`);
- the startup sweep's start tracking (`startsInFlight`) and the claim-stop receipt changes in internal/host;
- the agent's expiry check (`policyInForce`) and the claim-host `UnitInputs` clearing ProcessSizes;
- `internal/release`: `ConsoleProcessSizesFloorKey` (one-key listing, existence only) and the create-only `PutConsoleProcessSizesFloor` write (and its record-write census entry in `internal/provision/process_formation_1743_census_test.go`);
- the widened source inventories in 0393bd7e5 (including `apppolicy.Sign` callers): confirm none widens root's authority.

End with exactly one line: `CENSUS VERDICT: APPROVE ALL` or `CENSUS VERDICT: REJECT` followed by the rejected units.

Do not edit files, post anywhere, or spawn Anthropic-model reviewers or subagents. Targeted `go test -run` on one package is fine (leave GOCACHE unset); do not run full suites.

## Round 2

Tip is now the head of the branch after the fixes (the commit named in your prompt). Round 1 verdict: CODEX-CENSUS-FINDINGS-process-formation-1743-R1.md (REJECT `Server.trackStart` and the `internal/instancectl` envelope; all else approved). Fixes since 0393bd7e5: 1517d34ba (floor re-pinned to v0.56.0 with a tag guard), ade401c68 (egress: a running worker slice whose read fails is still written its share of web's allow, recorded as a revoke), 03a66cf1c (a new one-key `release.ConsoleProcessSizesFloorExists` checked by the console's publication judge), d1eb11b12 (the sweep compares the tracker's `next` counter across its run), bbc3df08e, 55c94c16b (console only), and 38e1a0233 (census re-proposed; instancectl and release envelopes re-pinned, claims updated). First say whether the round 1 rejection is resolved. Then give a verdict for every unit and envelope on the card that changed since round 1, citing lines, and end with the same one-line verdict.

## Round 3 (the round 2 P2 fixes)

Round 2 verdict: CODEX-CENSUS-FINDINGS-process-formation-1743-R2.md (APPROVE ALL at eac042c2e). After it, the whole-branch review's P2s were fixed: f73591131 (internal/instancectl/startsinflight.go: ended-start labels kept only while a sweep that began before them runs, at most 64, pruned as sweeps exit; a sweep still fails from the `next` counter), f33920524 (spec and console comments, an internal error text), c097378b3 (a release test), 361c2a51d (census re-proposed: only the internal/instancectl envelope re-pinned). Give a verdict for the `internal/instancectl` envelope and any unit the card shows as changed since round 2, citing lines, and end with the one-line verdict.
