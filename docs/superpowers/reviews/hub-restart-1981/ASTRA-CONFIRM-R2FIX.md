Reviewed only `c22ac0ea9..a2fa35963`. **All three previous findings are resolved. No new P1, P2 or P3 findings.**

### Previous findings

**P1 — Resolved.** Independently recounted against `.amadan/code-health.tsv`.

| Metric | Previous | Current | Allowed |
|---|---:|---:|---:|
| `runAdd` Fatalf | 17 | 16 | 16 |
| `runRoute` Fatalf | 19 | 18 | 18 |
| `runRoute` code lines | 522 | 519 | 519 |
| `registry_test.go` code lines | 3,275 | 3,261 | 3,261 |

**P2 — Resolved.** `unitNameReason` refuses reserved names during planning (`stamped.go:98–111`, `unitsync.go:253–256`). `systemctlRestartUnit` independently refuses them before execution (`unitops.go:375–380`). Both use the existing reserved-prefix predicate.

**P3 — Resolved.** The claims at `census-proposal-hub-restart-1981.md:7–8` correctly describe the existing reads, forward-target precedence and refusal before the unit write.

### Census verdicts

| Unit or envelope | Evidence | Verdict |
|---|---|---|
| `cli.go:runAdd` | 311–319, 348–350 | APPROVE |
| `cli.go:runRoute` | 875–896, 975–982 | APPROVE |
| `internal/host/unitops.go:systemctlRestartUnit` | 375–386 | APPROVE |
| `.` | `cli_routeunit.go:8–16`, CLI changes above | APPROVE |
| `internal/appconfig` | `stamped.go:98–111` | APPROVE |
| `internal/host` | `agent.go:5250–5262`, `unitops.go:375–386` | APPROVE |
| Record-write `runRoute` | `hub_restart_1981_census_test.go:13–30` | APPROVE |

All three declaration digests, legacy fingerprints, three changed envelope fingerprints, the updated chain seal and the record-write digest independently match. The existing dispositions remain appropriate. No new root read or record write.

### Verification limits

`git diff --check` and formatting checks passed. The read-only sandbox blocked targeted Go tests, and the escalation request failed. No files were edited or subagents spawned.

**Census APPROVE**

**Root READY**