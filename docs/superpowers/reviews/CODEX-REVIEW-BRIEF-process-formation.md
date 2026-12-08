# Review brief: process formation spec, round 1 of 3

Repo carlos/platform, branch `process-formation-1743`, commit named in the
reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-06-process-formation-design.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-11-01-stateless-replicas-design.md`,
`docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`,
`docs/superpowers/specs/2026-10-28-managed-fleets-design.md`, AGENTS.md.
Do not review against unmerged branches; if this work needs one, say so as
a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in the spec's §5 (2026-12-06, relayed on #1743): stateless
  apps only; stateless replicas §5.4/§5.5 revised (one copy of each type per
  box; a type with an entry leaves web copies; placement is a count only);
  deploy order release → workers box by box → web box by box, a failed
  worker switch stops the deploy before web; a CLI/console setting only;
  owned fleets only; approach A with a new row kind and one deploy state per
  instance; slice 0 (#1717) first. Report only mechanisms that fail to
  honour them.
- Instance sizes ruling 11 (no new per-box polling) and ruling 12 (no live
  memory change) stand.

## What to check

1. §6.6: can the existing deploy state machine (`internal/replicas/deploy.go`
   `NextDeploy`, `Swap`, `Deploy.Allows`/`Want`/`Baseline`,
   `CarryBaselines`) take (type, box) steps without breaking release-once,
   halts, retries (`Retryable`, `RetryRequested`), baselines per box, and
   the launch rule for copies that never switched? Is a worker copy reading
   the web record's deploy sound when the coordinator, the web copy and
   the worker copy are on different boxes?
2. §6.6 "applying a formation change": the window where a type runs on both
   its own copies and unswitched web copies. Does it break the worker stray
   rule (`internal/activator/rootfsworkers.go` W1.14, `workerStrayRuleLocked`)
   or any proof the swap relies on (`replicaSwitchProof`)?
3. §6.3/§6.4: the new `process` kind and `TakesTraffic()`. Find every site
   that today decides dialability, alias/catch-all derivation, fleet
   bindings or removal authority by kind, and any the spec misses.
4. §6.4: a worker-first slice in root (`internal/instancectl`,
   `slicePopulated`, `sliceTierFor`). Does a worker-only start work without
   a web generation (lease, generation pins, `persistGenerations`, startup
   sweep, stray proofs)?
5. §6.2/§6.8: the two stores (config bundle, signed app policy). Would an
   older console's read-modify-write or an older box's strict decode drop or
   reject the additive fields? Does the floor close every mixed-version
   path?
6. §6.5: memory-aware placement against `cgroup.FleetMemoryBudget`, and
   §6.6 step 4's claim that the overlap reservation
   (`internal/activator/fleetreserve.go`) already counts a co-located worker
   copy's real use.
7. §7 (#1717): is the cause stated correctly
   (`internal/provision/apppolicy_cache.go`, `internal/host/changeindex.go`),
   and does either fix keep ruling 11?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
