Reviewed `origin/main...cfe075541fa5e6d3574af54ec6c1e1269e7e3892`, round 1. Both prerequisite changes are ancestors of `origin/main`.

Census verdicts for this commit:

| Unit or envelope | Verdict | Evidence |
|---|---|---|
| `app_overview.html:external` | **Approve** | [app_overview.html:32](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/templates/app_overview.html:32), line 38: presentation only; Resources retains the original nil-metrics condition. The recorded unknown-state guards remain. |
| `.` | **Approve** | [apimode.go:1052](/home/paulca/amadan.net/carlos/platform-label-case/apimode.go:1052), [region_labels.go:8](/home/paulca/amadan.net/carlos/platform-label-case/region_labels.go:8): production edits are comments; test changes update label expectations. |
| `internal/console` | **Approve** | [overview.go:122](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/overview.go:122), lines 149–200: account filtering precedes local-instance counting; no new reads or authority. [deployments.go:94](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/deployments.go:94) changes only a comment. |
| `internal/console/templates` | **Approve** | [app_overview.html:38](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/templates/app_overview.html:38): the sole template edit changes which boolean controls existing wording. |
| `internal/dbdoor` | **Approve** | [forward.go:14](/home/paulca/amadan.net/carlos/platform-label-case/internal/dbdoor/forward.go:14): comment and test expectations only; forwarding validation is unchanged. |
| `internal/regionlabel` | **Approve** | [regionlabel.go:119](/home/paulca/amadan.net/carlos/platform-label-case/internal/regionlabel/regionlabel.go:119): uppercase conversion applies only to `Text`; `Code`, lookup keys and bare-code fallback remain unchanged. No I/O added. |

No census escalation: these changes neither expand root access nor weaken an authority check. The presentation defect below does not change that assessment.

**P1:** None found.

**P2 — Running tile counts an unreported remote instance as asleep.**  
Evidence: [overview.go:200](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/overview.go:200), [overview.go:190](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/overview.go:190), and [remoteinstances.go:450](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/remoteinstances.go:450).

Create one hibernating remote instance before its box reports it. A complete report read with no host match produces `Status: "pending"`, `unknown: false`, and no accepted report. The overview nevertheless increments `InstanceAsleep`. With this change, nil metrics no longer suppress that count: the tile renders **“0 of 1” / “copies reporting · 1 asleep”**, while the Running row correctly says **“Setting up”**.

Fix the overview classification so pending remote rows cannot count as asleep; preserve an explicit unreported/setup state. Add a two-box regression that creates the record without reconciling or publishing its host report, then checks the tile. **Fault family:** remote process state must come from an accepted tenant-scoped report; hibernation configuration is not evidence of sleep.

**P3:** None.

Other checks: `appFacts.host` rejects mismatched tenants, unnamed tenants and reports predating the record ([remoteinstances.go:319](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/remoteinstances.go:319)). Remote metrics remain excluded ([server.go:3860](/home/paulca/amadan.net/carlos/platform-label-case/internal/console/server.go:3860)); Resources retains its prior behavior. I found no separate production formatter retaining lowercase bracketed labels. Account filtering also already occurs before `Assemble` groups routes, despite the brief’s description.

The positive regression tests use real create/reconcile/report/HTTP wiring and, by inspection, distinguish the old `?` behavior. Execution and mutation verification were unavailable: targeted `go test` failed before compilation because the sandbox denied creation of Go’s build directory. Changed-file formatting and `git diff --check` passed. No files were edited.

Apply the P2 fix without reopening the review, retaining the required census check.

READY AFTER FIXES