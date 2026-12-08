# #892: refuse fleet sizes whose copies can't overlap-deploy (Implementation Plan, rev 4, final)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task.

**Goal:** With copies above 1, refuse up front any fleet size, copies raise or placement whose two overlapping generations can't fit a destination box's fleet budget. The refusal names the largest size that fits. Instances already running are reported, not broken.

**Decision (Paul, 2026-12-08, #892):** S3 (drain swap) comes later. For now, with copies above 1, a fleet size above half the smallest eligible box's budget is refused up front, naming the largest size that fits. The rule is removed when S3 lands.

**Spec:** branch design-stateless-replicas-scale, `docs/superpowers/specs/2026-11-11-stateless-replicas-production-scale-design.md` §4 S2/S3, as amended by the decision above. S2 plan: `docs/superpowers/plans/2026-11-22-892-s2-fleet-sizes.md`.

**Architecture:** One predicate, `fleetSizeOverlapFits`, in a new console file `internal/console/fleetsizeoverlap.go`. It uses the same budget as `sizeFits` (`cgroup.FleetMemoryBudget`) and is applied in three places:
- the policy door, for each instance whose effective size the PUT raises;
- the copies door, for a raise above 1;
- the app placement door, for a new target.

These are doors only. Root, the activator, the replica placement worker, the relabel worker, the drain and the shared destination gate (`appDestinationRefusal`) are unchanged (ruling R2-W). The activator's overlap reservation (`internal/activator/fleetreserve.go`) stays for changing load.

**Review rounds 1 to 3 (Astra, NOT READY; round limit reached) dispositions:** see "Rulings" at the end.

## Global Constraints

- **Predicate (verbatim name):** `fleetSizeOverlapFits(totalMiB int64, size cgroup.Size) bool`.
  - True when `!cgroup.FleetSize(size.Name)`.
  - Otherwise true iff `totalMiB > 0 && 2*size.Limit.MemoryMax <= cgroup.FleetMemoryBudget(totalMiB<<20)`.
  - Doc comment: removable when S3 (the drain swap) lands; delete it and its callers then.
- **Largest that fits:** `largestOverlapSize(totalMiB int64) (cgroup.Size, bool)` is the largest row of `cgroup.Sizes` that passes both `sizeFits(totalMiB, s)` and `fleetSizeOverlapFits(totalMiB, s)`. It returns `ok=false` when no row passes. Refusal texts name that size. With none, the refusal is the existing PS-2-C01 (`fleetSizeRoomMsg`) for the box instead (R3-3).
- **Box totals are reported MiB** (Linux MemTotal, truncated). Worked values, with budget = total − max(1024, total/8) MiB:

  | Reported total (MiB) | Budget (MiB) | Largest that fits | Refused |
  |---|---|---|---|
  | 31,900 (a 32 GiB box) | 27,912.5 | 12g | 16g, 24g |
  | 64,000 | 56,000 | 24g | 32g |
  | 16,000 | 14,000 | 6g | |
  | 8,000 | 6,976 | `large` (no fleet size; xlarge fails the quarter rule, 2048 > 2000) | |

  Tests assert these.
- **Effective size:** an instance's size is `replicaSizeName(policy.SizeFor(rec.Host, rec.CreatedAt))` (`apppolicy.Policy.SizeFor`), and an app with no live record is judged at its default size. Stale overrides are not effective sizes. At the copies and placement doors, each record's (or the default's) size is the larger of its effective size under the recorded policy base and under the published policy, read as `appFleetSizeOf` reads them (one `readPolicyBase`). So a size recorded but not yet published is enforced at once (R2-1).
- **Copies:** the app's copies are `appconfig.CopiesOf` of its default-bundle manifest, read the way the copies door and `copiespublication.go` read it. A read that fails refuses 503 with the door's existing unread message. Copies 1 is never refused by this rule (ruling C1).
- **Eligible boxes** are the boxes the door already judges, before any overlap filtering:
  - for the copies door, the boxes `replicaCandidates` marks eligible under today's rules, unchanged by this plan, for each live record (or the default record for an app with none);
  - for the policy door and app placement, `sizeBoxes`' boxes, which are every active roster row, draining ones included. That is conservative, and a draining small box can refuse.
  The existing all-box release-floor checks stay as they are.
- **New only, never existing:**
  - Policy door: refuse only when some live record's effective size (or the default, for an app with none) goes up and the new size fails the predicate on an eligible box. That includes clearing an override, which exposes a larger default. Lowering a size, keeping it the same, egress-only edits and an unrelated smaller override on an app already over the limit all pass.
  - Copies door: judge only `n > 1 && n > current`.
  - Placement: skip the check when the target equals the current placement, or equals the target of a pending `OpPlacing` operation for the app (`hostops.ReadAdmission`), so a retry can finish.
- **Order:** where a door also runs the generic single-size room refusal (`fleetSizeRefusal` / PS-2-C01, `appTargetRefusal` / PS-2-C14), the overlap check runs first, over the same box read the generic check then uses (one `sizeBoxes` snapshot, passed to both). An incomplete read, or a box with no total, refuses (503 `sizeUnreadMsg`, or 409 `sizeNoTotalMsg`); it never passes through (R3-2). That way a 32g request on a 32 GiB box at copies 2 names 12g.
- **Locking:**
  - The policy door's fleet-size branch holds `replicaFloorMu` (`lockFleetSizes`), and the copies door above 1 holds it (`lockReplicaFloor`), through publication. So a size raise and a copies raise are serialized. The new checks run inside those critical sections.
  - App placement runs the new check where `appTargetFloorBarrier` runs, under the same locks. `claim_placement.go`'s `Start` runs no fleet-size barrier today. Add the overlap check there only if ordinary placement's locks are held at that point, in the same order. Otherwise the check at the placement door decides, and the ledger says so.
  - Do not add a new mutex.
- **Copy (Luna-reviewed 2026-12-08, verbatim; ids continue the S2 deck):**
  - PS-2-C16 (policy and placement refusal, 409): `with more than one copy, a deploy starts the new build beside the old one, so size %s needs room for two copies on %s. choose %s or smaller, or set --copies 1 first`. Args: size, box, largest fitting size.
  - PS-2-C17 (copies raise refusal, 409): `more than one copy means a deploy starts the new build beside the old one, so size %s needs room for two copies on %s. choose %s or smaller first`. Args: size, box, largest fitting size.
  - PS-2-C18 (report: a reply warning, never a refusal): `warning: %s runs %d copies at size %s, which is too big for %s to start a new build beside the old one, so deploys to it will fail. choose %s or smaller`. Args: instance host, copies, effective size, box, largest fitting size.
  - PS-2-C19 (docs, `docs/site/stateless-replicas.md`, a new paragraph after the PS-2-C12 paragraph): `With more than one copy, a deploy starts each copy's new build beside its old one, so each box needs room for two of them. Until the platform can take a box out of service to deploy it, a fleet size may use at most half of a box's room: 12g on a 32 GiB box. Larger sizes are refused while copies are above 1.`
  - PS-2-C20 (docs, `docs/site/cli.md`, appended to the paragraph ending "the old build keeps serving."): `With more than one copy, every box needs room for both builds at once, so a fleet size may use at most half of a box's room: 12g on a 32 GiB box.`
- **Code health:** `make code-health` must pass. New logic goes in the new file, and each existing function gains at most one call. If a large function's count grows, move the call into a small helper in the new file rather than raise the record.
- **Census:** if a root-read unit changes (e.g. the CLI's `apps_policy.go`), run `make census-card`. Report the units in the task report; the controller handles approval.
- **Tests:** run targeted `go test ./internal/console/ -run '<names>'` (and `go test . -run` for CLI changes) locally; no full suite. Table tests are deterministic. An invariant sweep covers every size × reported totals {8000, 12000, 16000, 24000, 31900, 33000, 48000, 64000, 96000, 128000, 256000, 384000 MiB} × copies {1, 2, 3}.
- **Subagent rules:** no `git worktree`, `git stash` or `git config` commands; no glob deletes; scratch via `mktemp -d` under `$TMPDIR`, removed by exact path; no tenant names in code, tests or docs; never dispatch subagents.

## Task 1: the predicate, the refusal and the invariant test

**Files:** create `internal/console/fleetsizeoverlap.go` and `internal/console/fleetsizeoverlap_test.go`.

- [ ] Write `fleetSizeOverlapFits` and `largestOverlapSize` as in Global Constraints.
- [ ] Write `fleetOverlapRefusal(boxes []sizeBox, size cgroup.Size, copies int, msg string) *doorRefusal`:
  - nil when `copies <= 1`, `!cgroup.FleetSize(size.Name)` or `len(boxes) == 0`;
  - a box with `TotalMiB <= 0` gets a 409 with `sizeNoTotalMsg` naming it;
  - otherwise take the smallest box by `TotalMiB` (ties by label). If it fails the predicate, return a 409 with `fmt.Sprintf(msg, size.Name, box, largest)`, where `largest` is `largestOverlapSize`'s name. When `largestOverlapSize` has none, return 409 `fmt.Sprintf(fleetSizeRoomMsg, size.Name, box)` instead.
- [ ] Write `(s *Server) appCopiesOf(ctx context.Context, acct *Account, app string) (int, error)`. Read the default-bundle manifest as `copiespublication.go` does; an absent manifest is 1.
- [ ] Tests (red first):
  - the worked values;
  - the invariant sweep: for every (total, size, copies), refused ⇔ copies > 1 ∧ fleet size ∧ 2·size > budget;
  - when refused, the named size passes `sizeFits` and the predicate on that box, and the next larger row fails one of them;
  - shared sizes are never refused by the predicate;
  - the smallest box is chosen across mixed totals;
  - `TotalMiB == 0` refuses.
- [ ] Run `go test ./internal/console/ -run 'FleetSizeOverlap|LargestOverlap|FleetOverlapRefusal'` and `make code-health`, then commit.

## Task 2: the policy and copies doors

**Files:** `internal/console/policysize.go` (`policySizeCheck`), `internal/console/appcopies.go` (the copies handler or `copiesSizeRefusal`), helpers in `fleetsizeoverlap.go`, tests in a new `internal/console/fleetsizeoverlap_doors_test.go`.

- [ ] **Policy door** (`apps set --size`, the default size, `instances set --size`). Write a helper `policyOverlapRefusal(ctx, acct, app, old, next, recs, boxes)`:
  - for each live record, and for the default when the app has no live record, compare the effective size under `old` and `next`;
  - for every raise to a fleet size, read copies once and apply `fleetOverlapRefusal(boxes, <that new effective size>, copies, PS-2-C16)`. Judge every raise, not the first fleet item only;
  - call it from `policySizeCheck` once per PUT, over the same records and box read the fleet-size branch uses, before that branch's generic room refusal;
  - make sure the fleet-size branch, and therefore `lockFleetSizes`, is entered whenever an effective raise to a fleet size exists, including a cleared override that exposes a fleet-size default. Extend `policyChecksFleetSize`/`policySizeChecks` if needed.
- [ ] **Copies door:** when `n > 1 && n > current`, and the app's live records have an effective fleet size:
  - for each live record (or the default record), apply `fleetOverlapRefusal(<that record's eligible boxes, per Eligible boxes>, <its effective size, per Effective size>, n, PS-2-C17)` before `copiesSizeRefusal`'s generic count;
  - lowering or keeping the count is never refused by it.
- [ ] Door tests, on a fleet of 31,900 MiB boxes unless stated:
  - policy refuses 16g and 24g at copies 2, naming 12g, and admits 12g;
  - one PUT that sets default 4g and override 16g together is refused;
  - an app at 24g, copies 2, can lower to 16g (no raise) and to 12g;
  - an app at default 16g with a 4g override, copies 2: clearing the override is refused;
  - an app at 16g, copies 2: an egress-only change and a new 4g override pass;
  - 16g is admitted at copies 1;
  - copies 1→2 at 16g is refused naming 12g; 2→1 and 2→2 are admitted;
  - a 64,000 MiB fleet admits 24g at copies 2 and refuses 32g naming 24g;
  - 32g at copies 2 on 31,900 MiB names 12g, not PS-2-C01;
  - a mixed fleet (31,900 + 64,000) judges the smaller box;
  - copies door: a draining 31,900 MiB box beside two 64,000 MiB boxes is not counted;
  - copies door: two 64,000 MiB members and a new 31,900 MiB spare refuse a 16g raise from 1 to 2 copies, naming the spare and 12g;
  - copies door: a 16g size recorded but not yet published (copies 1, bucket still 12g) refuses a raise to 2; the reverse (published 16g, recorded 12g) refuses too;
  - a racing size raise and copies raise: in either order, the second is refused.
- [ ] Run `go test` on the new and touched door tests and `make code-health`, then commit.

## Task 3: the placement door

**Files:** `internal/console/fleets.go` (the two `appTargetRefusal` call sites), `internal/console/claim_placement.go` (only per the locking constraint), helpers in `fleetsizeoverlap.go`, tests.

- [ ] **App placement door.** Write `appTargetOverlapRefusal(ctx, acct, app, region)`. It returns nil when:
  - the target equals the current placement;
  - the region is not a fleet;
  - copies ≤ 1;
  - there is no effective fleet size.

  Otherwise it reads `sizeBoxes(ctx, acct, nil, nil, fleet)` (an unread set gives the existing 503) and returns `fleetOverlapRefusal(boxes, <largest effective fleet size>, copies, PS-2-C16)`. Call it right before each `appTargetRefusal` in `fleets.go` (Order). Do NOT add a create gate: create above one copy is already refused by `copiesCreateAtCopies` (`copiespublication.go:189`).
- [ ] Tests:
  - placement of a 16g, copies-2 app to a 31,900 MiB fleet is refused; to a 64,000 MiB fleet it is admitted;
  - a same-target retry, and a retry matching a pending `OpPlacing` target, are admitted;
  - a recorded-but-unpublished 16g at copies 2 is judged at 16g;
  - a create into copies 2 still gets `copiesCreateAtCopies` at 12g and 16g, and no record is written.
- [ ] Run `go test` targeted and `make code-health`, then commit.

## Task 4: report existing instances, docs, copy deck

**Files:** `internal/console/fleetsizeoverlap.go`, `internal/console/apipolicy.go` (GET and PUT replies), the CLI printer (`apps_policy.go`) if GET warnings are not printed today, `docs/site/stateless-replicas.md`, `docs/site/cli.md`, `docs/superpowers/plans/2026-11-11-stateless-replicas-scale-copy.md`; tests.

- [ ] Write `fleetOverlapWarnings`:
  - for copies > 1, one PS-2-C18 line per live record whose effective fleet size fails the predicate on one of its serving boxes (`replicaServingBoxes` / `recordOnBox`), naming the smallest such box;
  - it is information only, never a gate, and a failed read gives no warning, not an error.
- [ ] Add the warnings to the policy GET reply (`warnings,omitempty`) and to the PUT reply (including egress-only PUTs). Compute the PUT warnings after publication succeeds, with their own short context, so they never use up the write's deadline. Print GET warnings in the CLI the way PUT warnings are printed, and print PUT warnings on every PUT, not only inside the `DefaultSize` branch (`apps_policy.go` ~294-301).
- [ ] Docs: add PS-2-C19 and PS-2-C20 verbatim.
- [ ] Copy deck: add rows PS-2-C16 to PS-2-C20 to the S2 section, with status `approved by delegation (Luna pass, gpt-5.6-luna, 2026-12-08, #892 overlap refusal); for Paul's copy review`.
- [ ] Tests: a warning for 16g at copies 2 on 31,900 MiB; none at copies 1, none at 12g, none for a stale override; GET and PUT both carry it; the CLI prints it.
- [ ] Run `go test` targeted, `make code-health`, and `make census-card` if a root-read unit changed, then commit.

## Rulings

- **C1 (copies 1 not refused):** a settled, unassigned single instance can deploy by hold (`rollout.PolicyFromManifest`, `swap: hold`). Only copies above 1 require an overlap-capable policy (`copiesOverlap`). Paul's decision says "with copies above 1". Qualification (Astra P3): just after lowering copies to 1, an outstanding assignment still forces overlap until retirement clears it. That window is transient. A copies-1 overlap deploy without room fails its reservation with PS-2-C05, as today. Cost if wrong: copies-1 apps sized above half a box keep today's behaviour.
- **R1-1 (create):** accepted. No create gate; test that the existing refusal holds.
- **R1-2 (policy PUT with several sizes, reductions):** accepted. Effective sizes per record, with every raise judged.
- **R1-3 (replica worker):** first accepted in rev 2, then withdrawn in rev 3 (R2-W).
- **R2-W (no worker change):** round 2's P1-3, P1-4 and P1-5 all came from teaching the worker overlap fit. Drain, relabel before the first assignment, and a stale placement cache each opened a new edge. Following the refuse-up-front rule, only doors refuse. A box that joins later and fits one generation but not two can still receive a copy from the worker. That copy runs. Its deploys fail safe at the box's overlap reservation (PS-2-C05, the old build keeps serving), and Task 4's warning names it. Cost if wrong: on a mixed fleet that grows a smaller box, an app at a size admitted on the larger boxes can land a copy whose deploys refuse. The operator sees PS-2-C05 and the warning and lowers the size, as today. This is a follow-up for S3, which removes the case.
- **R2-1 (unpublished size):** accepted. Larger of the recorded and published effective sizes at the copies and placement doors.
- **R2-2 (copies set before filtering):** accepted. The copies door judges today's eligible set; `replicaCandidates` is unchanged.
- **R3-1 (a reduced size not yet in force):** declined, a scope cut at the round limit. After a size is lowered (say 16g to 12g), a copy keeps running at 16g until a cold start, and the activator starts its successor at the larger of the two. A copies raise judged at 12g is admitted. That copy's next overlap deploy is refused at the box's reservation (PS-2-C05, the old build keeps serving), as for a grandfathered app. Judging it at the door would need each copy's in-force size from heartbeats, which is new state at the door. Cost if wrong: an operator who lowers the size and raises copies before a cold start sees PS-2-C05 until the copy restarts. This is a follow-up on #892.
- **R3-2 (placement on an incomplete read):** accepted. One box snapshot for the overlap check and `appTargetRefusal`, and an incomplete read refuses.
- **R3-3 (no size fits):** accepted. PS-2-C01 instead of naming a size.
- **Round limit:** round 3 still found P1s. R3-2 was a contradiction in the plan text and is fixed. R3-1 is cut. No fourth plan round; per-task reviews cover the build.
- **R1-4 (`carlos accounts migrate` copies a `copies: 2` bundle):** declined for this branch. Migration copies config bundles byte for byte and already bypasses every copies admission (the stateless floor, capacity, the overlap-policy check), so this is not a hole this rule opens. It is parked as a follow-up on #892. Cost if wrong: a migrated 16g, copies-2 app gets PS-2-C05 on deploy, as today.
- **P2s:**
  - locking and same-target retries: Global Constraints → Locking and New only (pending `OpPlacing` target included);
  - the fallback size and check order: `largestOverlapSize` uses `sizeFits`; Order;
  - eligibility: Eligible boxes. `sizeBoxes` keeps draining rows (conservative); the drain test applies to the copies door only;
  - warnings: built from live records on their serving boxes, computed after publication, shown on GET and on every PUT in the CLI.
