Reviewed rev 1 at `921963e44b3cfc212c055115421b880b3c26cb38`, round 1. Read-only; no files changed.

1. **P1 — Skipped slot failures change whole-reader decisions.**

   **Invariant: filtering preserves completeness and refusal gates.** The selection rules at [spec:63](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:63) preserve selected apps’ reports, but several consumers depend on failures outside those apps.

   For example, give Reconcile one usable local HA record and an unrelated remote, non-HA record whose slot GET fails. The remote record matches none of rules 1–8. Today its failure populates `unread` and `protect`, and [haingress.go:77](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/haingress.go:77) makes the entire ingress scan incomplete. Filtering permits publication instead.

   The same dependency exists in §3.2: an unrelated slot failure aborts seed sweeping at [seedsweep.go:213](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/seedsweep.go:213), prevents steering convergence at [steering_loop.go:135](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/host/steering_loop.go:135), and suppresses run housekeeping at [runsweep.go:146](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/runsweep.go:146). In fleet inventory, an off-placement record’s unreadable slot makes the inventory incomplete at [fleetbox.go:649](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/fleetbox.go:649), preventing relabelling at [fleetrelabel.go:223](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/fleetrelabel.go:223).

   **Required:** Preserve these gates or explicitly revise G2 for each changed decision. The moves-idle exception does not cover them.

2. **P1 — Run housekeeping depends on records without run or interactive markers.**

   **Invariant: orphan cleanup visits the same apps.** [Spec:104](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:104) selects only `ActiveRun` or `Interactive`, but today every valid record contributes to `apps` before either marker is checked at [runsweep.go:118](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/runsweep.go:118). That set drives orphan-run and orphan-grant cleanup at [runsweep.go:149](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/runsweep.go:149).

   An app with one ordinary live record and an old orphan grant is swept today. Dropping its unselected record prevents cleanup. Building `apps` from keys instead changes the opposite case: an app whose only record is stale becomes eligible despite being excluded today.

   The stated safeguard is also narrower than the spec says: `orphanConfirmed` runs only when `confirm` is true, and request-less strays take another path at [runsweep.go:364](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/runsweep.go:364).

   **Required:** Specify how judged app membership is preserved. Test marker-free apps with orphan runs and grants, both with live and stale lifetimes.

3. **P1 — Seed filtering loses duplicate-host protection without a listed snapshot.**

   **Invariant: an ambiguous host permits no seed abandonment or finish.** [Spec:105](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:105) includes companion records only when a snapshot names their host.

   Consider two legacy records naming the same host, with no incarnation slot: both judge valid. One has a stale seed, the other has no seed, and no snapshot is listed. Today `held(host)` detects both records at [seedsweep.go:231](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/seedsweep.go:231) and prevents abandonment at [seedsweep.go:287](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/seedsweep.go:287). The proposed filter drops the companion and permits abandonment. Rolled-back seed completion has the same dependency.

   **Required:** Select every key sharing a host with a selected seed record, including when no snapshot exists.

4. **P1 — `appNames` already depends on lifetime verdicts.**

   **Invariant: status rows retain today’s app attribution.** The claim at [spec:113](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:113) overlooks filtering performed by its loader. Today [usageattrib.go:253](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/usageattrib.go:253) excludes stale and unreadable lifetimes.

   A body with `Retired == false` can still be stale because its slot is retired, belongs to another owner, or names another incarnation; see [lifetime.go:121](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/lifetime.go:121). A body-only `Retired` check cannot reproduce this. For a metrics row with an account but no app and no local-route fallback, the change fills an app that is blank today at [apistatusinstances.go:161](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/apistatusinstances.go:161).

   **Required:** Retain judged attribution or declare this display change as another G2 exception.

5. **P1 — Selection examines an earlier body than today’s consumer may receive.**

   **Invariant: selection covers the judge’s final observation.** [Spec:59](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:59) selects using the initial body. However, `ObserveWith` replaces the entire observation on retry at [lifetime_judge.go:52](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/lifetime_judge.go:52).

   On a live-store scan, read incarnation 1 outside this box’s scope. Before the slot GET, recreate that same key as incarnation 2 inside this box’s scope. Today the judge sees the mismatch, rereads the record, accepts incarnation 2, and Reconcile can mint it. Under the filter, incarnation 1 matches none of rules 1–8, so neither the slot read nor retry happens and nothing is minted.

   **Required:** Address predicate changes during judge retries. Either preserve this behavior or explicitly narrow G2’s concurrency guarantee; keeping remaining slot reads live does not establish equivalence.

6. **P2 — The reader inventory still omits retained bulk walks.**

   **Invariant: the request budget names every bulk reader.** §§3.1–3.3 omit alias label counting, which judges shared-label hosts at [claims.go:438](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/domains/claims.go:438), called by recurring alias reconciliation at [aliases.go:711](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/domains/aliases.go:711). The per-app instances API also retains its per-host observations at [lifetimes_read.go:78](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/lifetimes_read.go:78).

   **Required:** Explicitly classify these as retained live bulk readers and carry their costs into the witnesses. Part 3 names them; part 4’s inventory should too.

7. **P2 — The differential oracle does not fully specify the required evidence.**

   **Invariant: acceptance detects every promised output difference.** [Spec:126](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:126) can catch the fixed-state findings above, provided it compares refusal/error outcomes and exercises the affected downstream work. Its static “same store state” comparison cannot catch finding 5.

   **Required:** Add deterministic witnesses for findings 1–5 alongside random generation. Compare steering calls, retention protections and deletions, and asset-authority confirmations explicitly. Include orphan objects, duplicate seed hosts without snapshots, app-attribution fallback rows, prune-eligible builds, and failures exclusively on skipped records. Use independently reset stores, registries, clocks and worker state for both runs, plus scripted record/slot interleavings for retries.

---

**FIRST PROMPT:**
“Follow docs/superpowers/specs/CODEX-REVIEW-BRIEF-S3-POLLING-4.md exactly. The spec is at commit 921963e4.”

**WHAT:**
Review part 4’s filtering against existing reader decisions.

**STATUS:**
Round 1: five P1 findings and two P2 findings.

**NEEDED:**
Nothing from you for this review.

**RECOMMENDED:**
Resolve the decision-equivalence failures before implementation; preserve this round history.

**SESSION:**
Safe to close. No files changed or processes started; the pre-existing untracked brief remains.

**NOT READY**