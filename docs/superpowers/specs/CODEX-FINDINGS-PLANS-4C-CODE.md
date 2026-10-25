Reviewed `13af0b2c459467404e79418be167c59661ca2649` against `7f8767715280765a9b47bd715a96203d3d36fda4`, which also matches local `origin/main`. No Critical findings.

1. **Important — Cached responses bypass the account throttle.**  
   [internal/edge/edge.go:1880](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/edge.go:1880): cache hits return at lines 1866–1868 before `planThrottleAdmit`. An account past twice its bandwidth allowance can keep serving a cached response at unrestricted request rates, continuing to incur metered egress. Move the plan admission check before cache replay while preserving #358’s existing cache exemption.

2. **Important — An upgrade can escape the throttle transition’s close operation.**  
   [internal/edge/edge.go:1796](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/edge.go:1796): admission and registration are separate. A request can pass `planUpgradeAdmit`, then the host publishes an awake throttle and calls `CloseAccountUpgrades`, then the request registers through `trackUpgrade` and completes its handshake. Registration never rechecks the throttle. Subsequent passes suppress the close callback because the account was already throttled. Make registration and the throttle recheck coordinate with closing, and add a deterministic test of this interleaving.

3. **Important — A plan upgrade republishes the old throttle.**  
   [internal/console/planlimits.go:95](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/console/planlimits.go:95): publication copies `row.Throttle` unchanged. `SetAccountPlan` preserves that column, and the plan-change handler immediately publishes without recalculating it. For example, upgrading a bandwidth-throttled Free account to Personal publishes the larger allowance while retaining the 5 req/s throttle. Relief waits for the hourly grace pass despite the new limits already reaching boxes. Reconcile the throttle against the changed allowance before publishing the plan change.

4. **Minor — Plans-off boxes still track upgrades.**  
   [internal/edge/planthrottle.go:76](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/planthrottle.go:76): tracking checks whether the hook exists, but `runAgent` installs it unconditionally at line 951. With no catalog, no limits record, or `CARLOS_PLAN_LIMITS=off`, every instance upgrade still allocates a cancellable context and retains an account-map entry until completion. This violates the explicit requirement for no upgrade-tracking side effects when plans are off. Gate tracking on actual plan enablement, including the production wiring in its test.

5. **Minor — Plan refusals omit the required rate-limit accounting.**  
   [internal/edge/planthrottle.go:55](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/planthrottle.go:55): both refusal paths log directly and write a 429; neither calls `noteRateLimited` or records an equivalent distinct counter. An account receiving plan-throttle 429s therefore contributes no corresponding rate-limit refusal counts. Add the specified `plan-throttle` accounting without misclassifying it as #358 backstop or fair-share shedding.

The five Review Focus checks were examined individually: expiry is enforced at lookup without another pass; buckets are account-scoped; upgrade closure fails the race described above; busy instances reach the ceiling and use the existing serialized stop/wake lifecycle; unmeasured caps preserve an active throttle. The command exemption matches the executor’s ruling. Worker ceilings, held probes and in-progress seeds retain their guards. Publication revisions, missing-plan-row deferral, last-good snapshots, 429 formatting, limiter slot release and reuse of existing polling paths have no additional findings from source inspection.

**Census verdicts**

These verdicts concern the recorded authority basis; they do not waive the functional findings above.

| Existing unit | Verdict and evidence |
|---|---|
| `activator.Service` | **Approve.** [activator.go:1146](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/activator/activator.go:1146) adds only the atomic hook field. |
| `console.Store.migrate` | **Approve.** [store.go:426](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/console/store.go:426) adds a column to the existing console database; no new database or path selection. |
| `edge.Edge.ServeHTTP` | **Approve.** [edge.go:1796](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/edge.go:1796) and line 1880 add serving restrictions after existing scope and import gates; no root authority is granted. |
| `host.runAgent` | **Approve.** [agent.go:503](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/host/agent.go:503) and lines 951–957 wire in-memory callbacks; existing root callbacks and input boundaries remain intact. |
| `host.plansPass` | **Approve.** [plans_pass.go:105](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/host/plans_pass.go:105) reads the same account limits objects; lines 114–129 retain throttle values and notify the edge. No additional root input is followed. |
| `activator.Service.sweepOnce` | **Escalate.** [activator.go:4734](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/activator/activator.go:4734) introduces a `StopIdle` path that bypasses `inflight == 0` and `heldForTick`, protections expressly named in the recorded basis. This is intentional ceiling behavior, but the owner must approve the changed basis rather than treating it as an unchanged-disposition approval. |

All seven hand-written `plans-4c-units` entries are **new-unit decisions requiring the census owner**, as the card itself records:

| New unit | Verdict and source assessment |
|---|---|
| `Store.SetAccountThrottle` | **Escalate — new disposition.** [accountplans.go:199](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/console/accountplans.go:199): parameterized update of the existing console table; no new root target. |
| `Edge.planThrottleOf` | **Escalate — new disposition.** [planthrottle.go:32](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/planthrottle.go:32): route classification and an in-memory hook; existing caller exemptions retained. |
| `Edge.planThrottleAdmit` | **Escalate — new disposition.** [planthrottle.go:46](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/planthrottle.go:46): in-memory bucket and HTTP refusal; no root operation. |
| `Edge.planUpgradeAdmit` | **Escalate — new disposition.** [planthrottle.go:62](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/planthrottle.go:62): restricts upgrade admission; no root operation. |
| `Edge.trackUpgrade` | **Escalate — new disposition.** [planthrottle.go:75](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/edge/planthrottle.go:75): tracks cancellation by account; no tenant-named path is opened or executed. |
| `planThrottleFor` | **Escalate — new disposition.** [plans_pass.go:194](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/host/plans_pass.go:194): reads the existing snapshot and checks expiry. |
| `planMaxRunFor` | **Escalate — new disposition.** [plans_pass.go:211](/home/paulca/.cache/tmp/claude-1001/plans-4c-box-throttle/internal/host/plans_pass.go:211): returns a fixed duration from that snapshot; introduces no additional input source. |

| Re-pinned envelope | Verdict |
|---|---|
| `internal/activator` | **Escalate**, for the `sweepOnce` basis change above. The field and setter add no separate authority concern. |
| `internal/console` | **Approve** existing authority boundaries; new-unit disposition remains owner-gated. Changed functions use existing SQL, measurement, audit and limits-publication paths. |
| `internal/edge` | **Approve** existing authority boundaries; four new-unit dispositions remain owner-gated. Changes reach in-memory limiting, cancellation and response writing. |
| `internal/host` | **Approve** existing authority boundaries; two new-unit dispositions remain owner-gated. No new polling, bucket keys or root targets. |
| `internal/plans` | **Approve.** Additive wire field, expiry predicate and fixed rate rule; no new I/O. |

Independent read-only checks verified both overlay seals (`35f31d04…` and `eb7ea215…`), legacy fingerprints, all 13 unit source digests and all five envelope hashes. The Go tests—including the typed census checks—could not start because creating Go’s build directory failed with `read-only file system`. Nothing was modified or posted to #280.

**Verdict: changes required.**