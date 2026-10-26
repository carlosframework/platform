NOT READY

1. **P1 — `accounts migrate` retains a recreation exception.**

   The spec allows an existing mark to count as success for migration ([spec:28](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md:28)). But migration performs a create-only copy whenever the destination key is absent ([accounts_record_sequence.go:17](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/accounts_record_sequence.go:17)), and deliberately retains the source objects ([accounts.go:69](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/accounts.go:69)). Rerunning it after deleting the destination can therefore republish saved record bytes. Neither the copy loop nor the proposed mark conflict establishes that this is a continuing live instance rather than a resurrection.

   **Fix:** after activation, refuse migration that would create a data-kind record at an absent destination. Permit an already-present, identical destination and migration of unrelated objects. This cuts the exception without adding a migration protocol. Task 5 must witness **migrate → delete destination → migrate again → refusal**, with lifetimes on and off.

2. **P1 — Inventory still cannot establish the global “ever used” claim.**

   Three gaps remain in [§3](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md:36):

   - **Closing an unreadable fleet is insufficient.** It prevents creates there, but leaves its historical hostnames unknown. Those names can still be accepted elsewhere. “Every target succeeded **or was closed**” is weaker than the chosen global rule. The same problem returns when a previously unexamined fleet joins after completion.
   - **Present objects are not complete historical evidence.** Records can be deleted outright ([provision.go:2860](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/provision/provision.go:2860)). Ordinary store listings use `ListObjectsV2`, not historical versions ([store.go:1055](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/release/store.go:1055)). Data-bucket noncurrent versions also expire, with a seven-day default ([bucket lifecycle:95](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/infra/modules/deployment-buckets/main.tf:95)). A fully removed pre-marking hostname cannot be reconstructed from the specified sources.
   - **The scan names default layouts, without defining their interpretation or a stable scan window.** Replica prefixes are configurable ([activator.go:147](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/activator/activator.go:147)); nested directory names can be hashes, with the full hostname inside ([provision.go:3140](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/provision/provision.go:3140)). Deletion/purge during the scan can remove unmarked evidence. Terminal allocation/retirement checks alone do not freeze those sources.

   **Fix:** remove the “closed target permits completion” alternative. An uninventoryable fleet means this deployment cannot complete this global inventory; nearest-region stays ineffective, as Paul specified. Define the authoritative target roster, configured paths/prefixes, historical evidence and a short operator-controlled inventory window. Refuse completion for missing, unmappable or irrecoverable history, and refuse admission of unexamined existing targets afterward. Tasks 6 and 10 need these refusal witnesses—not merely successful directory listings.

3. **P1 — The populated-app placement refusal is still vulnerable to concurrent creation.**

   The proposed check precedes writes, but the retained mechanism changes app placement, then registry routes, then instance records ([fleets.go:665](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/fleets.go:665), [:679](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/fleets.go:679), [:702](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/fleets.go:702)). Instance creation reads placement earlier and publishes later ([apiinstances.go:1217](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/apiinstances.go:1217), [:1702](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/apiinstances.go:1702)).

   An “empty” check can pass, a create can publish and begin serving at the old location, and placement can then repoint it without moving its data. Checking only bucket records also misses existing hand-added data routes that `SetPlacement` will mutate.

   **Fix:** for this round’s scope cut, disable placement changes under Option B rather than retaining the existing repointing loops behind a preflight check. If empty-app placement remains, specify exclusion against every create/recovery writer and cover existing registry routes. Task 8 needs a barrier-controlled create-versus-place witness through the API and both page entry points.

4. **P1 — A procedural rollback floor is acceptable, but its scope and breach cost are understated.**

   A trusted-operator floor is reasonable for this design; it does not require new box enforcement. However, it must cover **every record-writing binary**, including the standalone `carlos accounts migrate`, not just the console.

   The inspected external script at `carloku-infrastructure` commit `cb460ae5` currently checks cleanliness and builds the supplied checkout’s HEAD ([roll-console.sh:39](/home/paulca/github.com/carlosframework/carloku-infrastructure/scripts/roll-console.sh:39)). The proposed floor is therefore implementation work that must land before completion, with a refusal test—not only documentation reviewed under task 11.

   A breach costs more than another scan:

   - An old writer can admit reuse before the next startup tripwire.
   - A create-and-delete during the breach leaves no current record to detect.
   - Re-inventory cannot reconstruct evidence that has disappeared, as finding 2 explains.
   - Reverting to the spec’s ordinary incomplete mode permits used names again ([spec:47–52](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md:47)); that is not a safe recovery mode for a previously activated deployment.

   **Fix:** document and enforce the minimum release for console and migration CLI. Distinguish **initial incomplete**, where today’s behaviour remains, from **history invalidated after activation**, where data-kind creates are refused. Re-enable only when history can actually be recovered; otherwise keep that deployment outside the feature’s scope. A rescan cannot undo data exposure or overwriting that already happened.

5. **P2 — The exemptions are supported, but the plan’s witnesses and response promises need correction.**

   **Exemptions:** valid provisioned `static` and `service` records do not acquire platform database paths: `DerivesPaths` requires an addressless instance, and `RouteFor` derives paths only under that predicate ([provision.go:456](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/provision/provision.go:456), [reconcile.go:505](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/provision/reconcile.go:505)). Validation refuses static hibernation, requires service upstreams, and refuses upstream hibernation. It also rejects a replica role on either exempt kind ([provision.go:656](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/provision/provision.go:656)). Seed/import requests reject both kinds ([apiinstanceseed.go:90](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/apiinstanceseed.go:90)). Updates revalidate shape. Task 1’s explicit kind-immutability guard remains appropriate. Sidecars correctly remain data kinds.

   **Writer coverage:** the revised sites cover the live ordinary claims-off paths. Instance creates dispatch to lifetime creation or direct creation; seeds/imports dispatch independently through `createSeedRecord`. The lifetime mark belongs before `BeginAllocation`, not merely before record publication ([lifetimes_create.go:107](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/lifetimes_create.go:107)). Recovery publishes through `allocRecordLocked`, so its mark check must cover both replay branches ([lifetimes_recovery.go:202](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/lifetimes_recovery.go:202)). Sidecars use the direct writer with claims off even when lifetimes are on. Attach’s two arms and deploy’s automatic first record are static and exempt. The migration exception remains finding 1.

   **Keep the one plan, but amend its eleven tasks:**

   | Task | Required correction or witness |
   |---|---|
   | 1 | Keep; test shape restrictions and kind immutability through real updates. |
   | 2 | Separate data writers from exempt attach/deploy/temporary-static cases. Exempt cases must **not** mark. Explicitly cover sidecars with lifetimes on too. |
   | 3 | Assert one successful publication and one refusal. Do not require U2 specifically: existing ownership checks can refuse before the marker PUT. |
   | 4 | Cover missing/erroring marks during recovery, both replay branches, pre-upgrade pending work, and work spanning completion. |
   | 5 | Add the migration resurrection refusal from finding 1. |
   | 6 | Add unknown/closed targets, historical-only names, scan races and incomplete target rosters. |
   | 7 | Cover post-activation history invalidation and a downgrade create/delete invisible to the startup tripwire. |
   | 8 | Add the placement race and route-only case—or test the scope-cut refusal. |
   | 9 | Test an **already stored non-home app region** before completion. Creation currently reads it independently of `appRegionsOn` ([apiinstances.go:1232](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/apiinstances.go:1232)). |
   | 10 | Verify configured layouts, hashed directories, pagination and explicit failures against the full target roster. |
   | 11 | Implement and test the external floor before activation; document all writers and the actual breach cost. |

   Also simplify U1/U2 to one marker-conflict refusal: the conditional PUT returns the same conflict for an old mark and a concurrent winner ([store.go:34](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/release/store.go:34)). The promised duplicate-first read is currently skipped outside the home-bucket rail ([createleftovers.go:136](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-nearest-region-199/internal/console/createleftovers.go:136)). Finally, startup needs body reads to distinguish unmarked exempt records; two key listings alone cannot implement that tripwire. Correct the cost statement.

The round-1 disposition table should therefore read:

| Round-1 finding | Round-2 disposition |
|---|---|
| 1 — Home reuse | **Fixed at the policy root**, subject to establishing history. |
| 2 — Missing writers | **Coverage corrected; still open for migration’s recreation exception.** |
| 3 — Concurrent reuse | **Fixed for ordinary post-activation creates** by refusing marker conflicts. |
| 4 — Inventory | **Still open, P1.** Closing an unknown target does not establish global history. |
| 5 — Rollback/restore | **Still open, P1.** Floor scope and recovery after lost history remain incomplete. |
| 6 — Placement bypass | **Still open, P1.** Sequential refusal does not cover concurrent creates or route-only state. |
| 7 — Offline moves | **Scoped out for previously reused hosts; addressed for genuinely fresh post-activation hosts.** Version recovery is time-limited, not permanent preservation. |
| 8 — Move as remedy | **Fixed.** Choosing another hostname is the supported remedy. |
| 9 — Plan/witnesses | **Partially fixed, P2.** Completion observation is specified; witness corrections remain above. |
| 10 — Overclosed table | **Still open, P2.** Several “answered” entries remain conditional or incomplete. |

Reviewed against `fd47a8d6`. Read-only; no files changed, tests run, or live operations performed.