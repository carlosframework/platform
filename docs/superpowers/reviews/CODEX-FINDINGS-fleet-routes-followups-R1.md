Reviewed `d9c4666e361a2b1f0fe331ddfa738af085fe41b0`, branch `fleet-routes-followups`, round 1 of 3, against `65fd8060`.

**P1: None.**

**P2 findings**

1. **The remote refusal test never exercises sentinel transport.** [forward_test.go:307](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/registry/forward_test.go:307) calls `reg.PutForward` for both registries, but every invalid argument returns at [forward.go:332](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/registry/forward.go:332), before `r.remote.call`. Removing `ErrNotForward` from `remoteErrors` would leave these assertions passing while server-originated refusals lose their sentinel identity.

   **Fix:** Send malformed `PutForward` requests through `remote.remote.call`, bypassing client validation, and assert `errors.Is(err, ErrNotForward)` and no writes. Verify removing the sentinel registration fails the test. **Invariant:** sentinel identity survives the remote transport.

2. **The new rate-test ceiling can reject correct behavior.** [fleet_public_routes_e2e_test.go:620](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/fleet_public_routes_e2e_test.go:620) permits at most six successes, but the limiter uses `time.Now` and the request loop has no duration bound. Five immediate requests followed by a pause until 2.1 seconds legitimately allow two more successes before a 429. The new assertion fails that valid schedule.

   **Fix:** Account for elapsed refill time in the e2e ceiling; retain the exact burst assertion and mutation witness in the frozen-clock edge fixture. **Invariant:** test expectations remain valid under scheduling delays.

**P3: None.** The remaining skips are reasonable within this slice, including the WebSocket work under #471 and the separate TLS-retirement behavior change.

**Census verdicts**

| Unit / envelope | Verdict and evidence |
|---|---|
| `Edge.Reload` | **APPROVE.** [edge.go:781](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/edge/edge.go:781): same owner read and abort-on-error behavior; eligibility and publication remain unchanged. |
| `Registry.PutForward` | **APPROVE.** [forward.go:331](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/registry/forward.go:331): additional argument refusals only; transaction guards remain intact. Legitimate forward-phase inputs satisfy them. |
| `var putForwardSQL` | **APPROVE.** [forward.go:273](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/registry/forward.go:273): compiled metadata only. Independent comparison confirmed all 14 kept-column assignments and forbidden-column metadata are unchanged. |
| `Registry.FleetOwners` | **APPROVE**, new `legacy / accepted-legacy`. [fleets.go:285](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/registry/fleets.go:285): unchanged `ListFleets` query and transport; preserves raw accounts, missing-fleet semantics and errors. |
| `hubFleetOwners` | **APPROVE**, quiet retirement. [hub.go:52](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/host/hub.go:52): direct field reads moved into `FleetOwners`; error wrapping is unchanged. |
| Registry field-list re-pin | **APPROVE.** [overlay:17](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/provision/testdata/plan14-root-reads-fleet-routes-followups.tsv:17): only `OnConflict` added, matching `forwardKeptColumn`; no fields removed. |
| Envelope `internal/edge` | **APPROVE.** [edge.go:786](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/edge/edge.go:786), [ratelimit.go:117](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/edge/ratelimit.go:117): equivalent owner fold and comment changes; no authority expansion. |
| Envelope `internal/host` | **APPROVE.** [hub.go:38](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/host/hub.go:38): equivalent helper call and corrected convergence commentary; no new root inputs. |
| Envelope `internal/registry` | **APPROVE.** Changes above plus [remote.go:17](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/fleet-routes-followups/internal/registry/remote.go:17): validation tightens, SQL remains equivalent, sentinel registration is appended without renumbering existing entries. |

No files changed. `GOCACHE` remained unset. Targeted Go tests could not start because the read-only sandbox denied Go’s work-directory creation. Runtime, mutation and census-test results remain unverified. Formatting and `git diff --check` passed.

With no P1, apply the P2 fixes without reopening review, subject to the required census and newly changed security-behavior checks.

READY AFTER FIXES