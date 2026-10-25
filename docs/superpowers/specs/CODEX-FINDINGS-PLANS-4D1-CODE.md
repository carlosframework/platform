**Verdict: changes required** at `889d9f98b4ed4e0265b44f929a77f71c5cdf571b`, compared with `c743efeafef23567c9e2c37d29d351043690e1e4`.

No Critical findings. Six Important and two Minor findings follow.

1. **Important — an older grace pass can turn things off after an upgrade or sponsorship.**  
   [planlapse.go:80](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse.go:80), [plangracepass.go:66](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/plangracepass.go:66), [planlapse.go:203](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse.go:203).  
   There is no shared serialization or revision check between plan changes, grace convergence and keep saves. An hourly pass can capture overdue free-plan state, pause on bucket reads, then resume after an upgrade has cleared and published `Disabled`. It writes the old shutdown selection with a **new** revision, so publication’s revision protection accepts it. Paid or sponsored routes can go off again until another grace pass. A stale pass can also restore grace rows deleted for a further fall. Make assignment/lapse/grace-reset changes atomic and reject or serialize stale convergence.

2. **Important — unreadable domain claims are treated as deleted domains.**  
   [planlapse_inventory.go:88](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_inventory.go:88).  
   `ClaimCache.List` discards its underlying list’s dropped-claim information and returns success when individual claim reads fail. Consequently, a failed GET for an already-disabled custom domain removes it from the inventory, deletes its lapse item and republishes it as enabled. If domains were the only excess, `ClearLapse` also runs; recovering the claim then does not restart enforcement. This violates Review Focus 2. Use a completeness-aware claims read and preserve state when a relevant claim is unreadable.

3. **Important — sponsorship preserves a dormant lapse that resumes when sponsorship ends.**  
   [planlapse.go:237](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse.go:237).  
   `clearLapseOff` clears disabled items and hosts but never clears `LapseSince`. Sequence: paid account lapses → operator sponsors it → operator later removes sponsorship. `lapseStarted` correctly rejects the sponsored-to-free transition, but `lapseEligible` accepts the retained marker. The account enters shutdown again, potentially using an already-expired running-things grace period. End the old lapse when sponsorship takes over, and test the complete transition.

4. **Important — crash-looping workers bypass the disabled check.**  
   [activator.go:4680](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/activator/activator.go:4680).  
   The new check is below the exited-worker branch at lines 4644–4646. That branch calls `restartWorkerLocked` and continues without checking whether the worker is disabled. A worker that exits between sweeps can keep restarting indefinitely after its lapse, retaining its lease and doing work on each restart. Apply the disabled refusal before supervised restart, while preserving command and probe protections.

5. **Important — completed move probes remain exempt from shutdown.**  
   [activator.go:4680](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/activator/activator.go:4680).  
   `e.probe == nil` exempts every entry that originated as a probe. `RetireExcept` deliberately retains that metadata after marking the entry managed at lines 5110–5115. Thus an ordinary serving instance after a completed move never enters this shutdown branch. Existing long-lived traffic can keep it running after disablement. Exempt only the active move-probe lifecycle, not retained probe metadata.

6. **Important — lapse rows belonging to a purged app can block account convergence permanently.**  
   [planlapse.go:196](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse.go:196), [planlapse_store.go:90](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_store.go:90).  
   Stale-item deletion requires admission through the app being deleted. After permanent purge removes its app row, `mutationAppID` cannot supply that admission. One surviving lapse item therefore makes convergence return before updating the account’s disabled hosts. For example, keep choices survive an upgrade; their app can subsequently be purged while the account is noneligible, leaving rows that block its next lapse. Remove this bookkeeping within the authorized purge transaction, before losing the app identity.

7. **Minor — stale keep forms can select a replacement incarnation.**  
   [planlapse_keep.go:174](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_keep.go:174).  
   Submitted values contain only kind and name. If an instance is deleted and recreated under the same hostname between GET and POST, the stale checkbox selects the replacement and may displace another running instance. Include and validate the displayed incarnation, consistent with the stored `ThingCreated` check.

8. **Minor — the keep page can label a disabled worker “on.”**  
   [planlapse_keep.go:99](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_keep.go:99).  
   Displayed state considers only each item’s own `DisabledAt`. A worker within its per-app cap has no disabled item when its parent app is turned off, although `lapseHosts` disables it through that parent. Derive displayed state from the effective shutdown set, including parent-app shutdown.

The remaining source checks found the intended no-catalog and box-switch behavior, never-paid exclusion, grace-and-notice predicate, single production `SetAccountPlan` caller, additive record format, owner/CSRF checks and cap validation. The edge refusal precedes metering, caching and activation; ordinary aliases remain independent, door scope remains enforced, and backhauled requests are checked at their serving edge. This branch adds no customer-data deletion or per-box polling.

**Census verdicts**

These verdicts concern root authority and the recorded dispositions; they do not override the functional findings above.

For `plans-4d-lapse`, approve each existing unit:

| Unit and source | Verdict and basis |
|---|---|
| `Service` — [activator.go:1134](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/activator/activator.go:1134) | **Approve:** adds an atomic hook; no new input read. |
| `NewServer` — [server.go:1361](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/server.go:1361) | **Approve:** registers owner-gated routes; no new worker or root operation. |
| `Store.migrate` — [store.go:138](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/store.go:138) | **Approve:** additive schema work on the existing console database. |
| Layout — [layout.html:594](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/templates/layout.html:594) | **Approve:** escaped view-model link only. |
| `runAgent` — [agent.go:503](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/host/agent.go:503) | **Approve:** wires hooks to the existing snapshot; preserves root authority boundaries. |
| `plansPass` — [plans_pass.go:70](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/host/plans_pass.go:70) | **Approve:** reads the same account records and preserves last-good state on read errors. |
| `Service.ServeScheduled` — [activator.go:5386](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/activator/activator.go:5386) | **Approve:** adds a refusal before serving. |
| `Service.sweepOnce` — [activator.go:4533](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/activator/activator.go:4533) | **Approve:** uses existing stop paths and skips wakes; no additional tenant-selected root target. Functional omissions are findings 4–5. |
| `Service.wake` — [activator.go:1760](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/activator/activator.go:1760) | **Approve:** cancels ordinary wakes without bypassing existing preparation or seed checks. |
| `Edge.ServeHTTP` — [edge.go:1706](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/edge/edge.go:1706) | **Approve:** adds a serving refusal after existing scope checks. |

For the hand-written `plans-4d-units` overlay, **escalate each proposed new disposition to Paul**, as required for new census units. I found no added root authority in these bodies, but independent review does not replace the owner’s decision to classify new units as accepted legacy.

| New unit and source | Verdict; technical assessment |
|---|---|
| `Service.disabled` — [activator.go:5549](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/activator/activator.go:5549) | **Escalate:** hook invocation only. |
| `Store.MarkLapse` — [accountplans.go:242](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/accountplans.go:242) | **Escalate:** parameterized account-row update. |
| `Store.ClearLapse` — [accountplans.go:249](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/accountplans.go:249) | **Escalate:** parameterized account-row update. |
| `Store.SetAccountDisabled` — [accountplans.go:258](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/accountplans.go:258) | **Escalate:** normalized host-list storage; no host execution. |
| `Store.migratePlanLapse` — [planlapse_store.go:12](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_store.go:12) | **Escalate:** fixed console-table DDL. |
| `Store.LapseItems` — [planlapse_store.go:40](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_store.go:40) | **Escalate:** account-scoped SQL read. |
| `Store.claimRawPutLapseItem` — [planlapse_store.go:62](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_store.go:62) | **Escalate:** parameterized upsert behind app admission. |
| `Store.claimRawDeleteLapseItem` — [planlapse_store.go:75](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_store.go:75) | **Escalate:** scoped bookkeeping deletion behind app admission. |
| `Store.LiveAppsCreated` — [planlapse_store.go:99](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/planlapse_store.go:99) | **Escalate:** account-scoped SQL read. |
| Keep template — [plan_keep.html:1](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/console/templates/plan_keep.html:1) | **Escalate:** escaped template rendering; standard CSRF field. |
| `Edge.planDisabledAdmit` — [plandisabled.go:75](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/edge/plandisabled.go:75) | **Escalate:** fixed 503 response; no request content echoed. |
| `planDisabledFor` — [plans_pass.go:245](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/host/plans_pass.go:245) | **Escalate:** in-memory lookup scoped to the route’s account. |
| `planDisabledRoute` — [plans_pass.go:272](/home/paulca/.cache/tmp/claude-1001/plans-4d-lapse/internal/host/plans_pass.go:272) | **Escalate:** delegates using the route’s own host. |

All six envelope re-pins receive **Approve** for preservation of existing root authority:

| Envelope | Basis |
|---|---|
| `internal/activator` | Existing lifecycle operations with additional refusal/stop decisions. |
| `internal/console` | Console SQL and existing bucket interfaces; app admission remains enforced. |
| `internal/console/templates` | Escaped presentation only. |
| `internal/edge` | Fixed refusal before downstream dispatch; existing routing boundaries retained. |
| `internal/host` | Existing record reads and immutable snapshot hooks; no new polling. |
| `internal/plans` | Additive wire field and pure limit comparison. |

The two record-write census entries also receive **Approve**: `NewServer` retains its existing route literal, and `plangrace.go`’s `sidecars` literal identifies a cap rather than a provisioning-record key.

Read-only checks matched all 23 unit digests, all six envelope fingerprints, the legacy fingerprints, and both chained seals: `a9653e57…` and `94018252…`. `git diff --check` passed. The targeted Go census test **could not start** because the sandbox refused creation of Go’s build work directory; this is not a test pass.

HEAD and the working tree remain unchanged. No ruling was posted to #280.