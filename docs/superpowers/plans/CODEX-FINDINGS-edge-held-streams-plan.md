# Implementation plan review — round 1 of 3

Commit: `cd61c9d941cb5c367f0001b1e41d94494038d315` (verified HEAD).

Reviewed against approved spec rev 3. Its rulings and completed design reviews are unchanged. No files changed, subagents spawned, or tests run. Compilation and test-command findings below come from source inspection.

## P1 findings

### P1-1 — Task 6 strips the marker before tunnel forwarding and before checking cache eligibility

**Section:** Task 6, placement steps 1 and 3, plan lines 210–212.

**Problem and evidence:** Step 1 strips the marker on every route outside the local holding condition. Tunnel and fleet-forwarding routes take that branch: they set `viaTunnel=true` at [edge.go:789](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:789), which makes `hibernating=false` at `edge.go:949`. Step 3 then checks the already-modified query with `hasHoldMarker(r)`.

**Failure scenario:** A tunnel hub removes `carlos_hold=1`, so the receiving edge treats the stream as ordinary traffic and can wake the instance or keep it active. On an always-on route, stripping also makes the proposed cache exemption false; Task 6’s cacheable-response test can receive a cached second response.

**Fix:** Preserve the marker on `viaTunnel` forwarding routes. Record the original marked state before stripping, and use that state for subsequent cache and asset exclusions. Require a tunnel witness that verifies both marker delivery and zero activity admission at the receiving edge.

**Fault family:** Forwarding must preserve the non-waking classification; marker removal must not erase cache exclusion.

### P1-2 — Task 6 holds rate-limit slots for the stream’s entire lifetime

**Section:** Task 6, placement step 2, plan line 211.

**Problem and evidence:** The proposed branch calls `rateAdmit` and defers `release`, but never installs `slotWriter`. Existing dispatch explicitly installs it at [edge.go:2056](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/edge.go:2056). `slotWriter.WriteHeader` releases the slot when final headers are written at [ratelimit.go:210](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/edge/ratelimit.go:210).

**Failure scenario:** An already-answered held stream consumes an instance’s busy slot for up to an hour. Enough streams cause ordinary requests to be shed despite the instance doing no work for them. This contradicts spec §3.6’s explicit header-time release.

**Fix:** Wrap the observing writer in `slotWriter` when `release != nil`, retaining the deferred release as a fallback. Test that headers release the slot while the stream remains open.

**Fault family:** Rate-limit occupancy ends at response commitment.

### P1-3 — Task 5 leaves write deadlines armed while waiting for the next heartbeat

**Section:** Task 5, plan lines 173–176.

**Problem and evidence:** The plan sets a deadline before each write but never clears it afterward. The default write deadline is 10 seconds; the heartbeat interval is 25 seconds. In the installed Go 1.26.10 toolchain, HTTP/2’s [SetWriteDeadline implementation](/home/paulca/.local/go-dist/src/net/http/h2_bundle.go:6924) schedules a timer whose [expiry resets the stream](/home/paulca/.local/go-dist/src/net/http/h2_bundle.go:6071), even without a pending write. Extending an already-expired deadline does not recover it.

**Failure scenario:** An asleep host’s HTTP/2 stream commits its response, then gets reset after ten seconds—before its first heartbeat. The proposed plain `httptest.NewServer` tests and short heartbeat intervals do not exercise this.

**Fix:** Bound each write-and-flush operation, then clear its deadline with `SetWriteDeadline(time.Time{})` before waiting. Add an HTTP/2 witness with `Tick > WriteDeadline` that survives multiple idle intervals, plus a blocked-write witness.

**Fault family:** A write-operation timeout must not become an idle-stream timeout.

### P1-4 — Task 2’s stop-site allowlist is incomplete and contains a false reason

**Section:** Task 2, step 1, plan line 78.

**Problem and evidence:** The promised package-wide scan encounters existing calls absent from the seed list, including:

- `stopMember`, `genChildProof`, `reapMembersLocked`, and `reapUnprovenWake`: [opset.go:216](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/opset.go:216), lines 331, 644 and 886.
- `respawnWorkerLocked`: `activator.go:3909` and `4056`.
- `killFailed`: `wakeplan.go:329`, `338` and `341`.
- `startChildAt`, `killGenAfterFailedStart`, and `startUnitAt`: `backend_exec.go:2142`, `2176` and `2716`.
- `startRootfs`, `killResidentGens`, and the `SplitBackend.KillGen` delegation: `rootfs.go:302`, `rootfs_service.go:952`, and `backend_unit.go:469`.
- `startAdmitted` and `claimProcess` stop paths: `claimwake.go:585`, `664`, `823`, `831` and `860`.

Moreover, `reapShedLocked` reaps a **worker respawn child**, not “shed swap members”: [activator.go:4658](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:4658). Actual swap-member reaping is in `opset.go`.

**Failure scenario:** The proposed guard fails immediately against existing code. Broadening it mechanically would conceal whether serving generations were cancelled before termination. A `file:function` whitelist also permits a new stop call inside an already-listed function, contrary to the promised “new site fails” property.

**Fix:** Supply the complete, receiver-aware call-site inventory and a verified cancellation or non-admission reason for each site. Distinguish candidates from previously serving retiring generations. Track individual sites, and mutation-test an added stop inside an existing allowlisted function.

**Fault family:** Every process-termination site must have an established held-leg cancellation precondition.

### P1-5 — Task 8 cannot access the proposed private edge configuration

**Section:** Tasks 5 and 8, plan lines 165 and 265.

**Problem and evidence:** Task 5 declares `Edge.held`, `heldSet`, and `heldConfig` as unexported. Task 8 puts its tests in `internal/host` and instructs them to override `e.held`. The referenced harness is in package `host`: [schedule_wake_test.go:1](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/host/schedule_wake_test.go:1).

**Failure scenario:** The witnesses fail compilation because package `host` cannot access `edge.Edge.held` or construct its private configuration.

**Fix:** Specify a legal configuration seam or relocate the witnesses to a test arrangement that can access the configuration without introducing the existing `activator → edge` import cycle. Include that seam in the earlier task’s interface contract.

**Fault family:** Cross-task interfaces must obey Go package visibility.

### P1-6 — Task 8’s fixture cannot prove the claimed graceful-drain behavior

**Section:** Task 8, plan lines 259 and 268.

**Problem and evidence:** The plan says `fakeInstance.stop` performs graceful `http.Server.Shutdown`. It actually calls `srv.Close()` at [schedule_wake_test.go:100](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/host/schedule_wake_test.go:100). The fixture explicitly uses no child processes (`schedule_wake_test.go:121`) and disclaims SIGTERM-drain coverage at line 211.

**Failure scenario:** Removing cancellation from `beginStopLocked` still lets the fixture close active connections immediately. The proposed under-two-second assertion can pass with the defect present, so the required mutation check does not work. The fixture also fails the approved real-child requirement.

**Fix:** Specify a real child app whose SIGTERM handler performs graceful shutdown and whose SSE handler exits on request cancellation. Demonstrate that the uncancelled stream delays termination, then that cancellation fixes it. Supply an equivalent real-generation harness for overlap retirement.

**Fault family:** Termination witnesses must exercise graceful process drain and fail when cancellation is removed.

### P1-7 — Task 1’s admissibility test uses a context that admission must reject

**Section:** Task 1, step 1, plan line 62.

**Problem and evidence:** The test equates host admissibility with successful admission using an **already-cancelled** context. Task 1 also requires retaining `BeginSidecarRequest`’s startup admission. That method calls `awaitStartup` at [activator.go:1812](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator.go:1812). With a completed, non-nil startup channel, `awaitStartup` returns `ctx.Err()` at `activator.go:1581`.

**Failure scenario:** A healthy awake host after completed startup correctly reports admissible, but admission returns `context.Canceled`. The proposed equivalence assertion fails against correct behavior.

**Fix:** Check immediate admission with a live bounded context and controlled host state. Test cancelled-context behavior separately. Cover both nil startup channels and closed startup channels; nil means no startup wait in existing code.

**Fault family:** Host availability and caller cancellation are separate admission conditions.

## P2 findings

### P2-1 — The required lifecycle simulation is only partially planned

**Section:** Task 2, step 2; self-review coverage claim.

**Problem and evidence:** Spec §7 requires dropped/delayed wake signals, probe hold/release, activity invisibility including `lastActive` and wake initiation, and the one-tick resume bound. Task 2 adds only leg admission/completion, cancellation checks, and `inflight` comparisons. The existing simulator drives activator operations, not held-stream tasks or their timers: [swap_sim_test.go:817](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/swap_sim_test.go:817).

**Failure scenario:** A broken tick fallback or probe-release resume can pass every proposed simulation check. Concurrent ordinary requests also make separate before/after `inflight` samples insufficient to attribute a change to held admission.

**Fix:** Add an explicit stream-lifecycle simulation covering all three approved invariants and signal loss. Define how admission’s accounting effects are observed without interference from concurrent ordinary requests.

**Fault family:** Resume liveness and activity invisibility require lifecycle-level verification.

### P2-2 — Several required production witnesses have no task

**Section:** Task 8 and self-review notes.

**Problem and evidence:** The approved [spec:484](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/docs/superpowers/specs/2026-10-28-edge-held-streams-design.md:484) requires production witnesses for cases 1–7, 10 and 13, plus signing and first-leg cookie scoping. Task 8 lacks explicit edge-restart/reconnect and concurrent stop/admit witnesses. Its header test checks forwarded headers and sidecar stripping, but not signing or cookie scoping. Unit tests are substituted for cases 6 and 10 in plan line 293.

**Failure scenario:** The plan can finish without verifying the production lifecycle races or response transformations the spec expressly requires.

**Fix:** Add named witnesses for those cases and assertions for the signing proof and scoped first-leg `Set-Cookie`. Keep the tunnel witness mandatory rather than allowing “any non-hibernating route” as its substitute.

**Fault family:** Required production behavior must be tested through its actual dispatch and proxy paths.

### P2-3 — Task 7 drops the approved per-host status counts

**Section:** Task 7, plan lines 239–248.

**Problem and evidence:** The plan deliberately publishes box totals only and leaves per-host counts for logs. Approved [spec §3.9](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/docs/superpowers/specs/2026-10-28-edge-held-streams-design.md:409) requires current held counts “per host and total” in the box snapshot.

**Failure scenario:** Operators receive the total but cannot identify the host occupying held-stream capacity from the promised status data.

**Fix:** Add an additive per-host count field and snapshot tests, including removal of hosts with no remaining held streams.

**Fault family:** Published observability must include the approved dimensions.

### P2-4 — Two test selectors do not verify what the plan claims

**Sections:** Task 1, step 4; Task 9, step 2.

**Problem and evidence:**

- `-run TestDocsite` matches no test in `internal/docsite`. The relevant tests are [TestNavAndFilesAgreeBothWays](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/docsite/nav_test.go:14) and [TestInternalLinksResolve](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/docsite/links_test.go:16).
- `-run 'TestSidecar|TestServe'` excludes the directly relevant [TestActivatorSidecarRequestsInvisibleToActivity](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-held-streams-432/internal/activator/activator_test.go:3052).

**Failure scenario:** A successful command is mistaken for validation of navigation, links, or the existing sidecar invisibility contract.

**Fix:** Name the actual tests in the commands. Include the sidecar invisibility witness explicitly and select the documentation corpus checks by their existing names.

**Fault family:** Verification commands must execute the claimed assertions.

### P2-5 — The shared scratch-directory instruction violates this checkout’s machine rules

**Section:** Global constraints, plan line 23 and repeated test commands.

**Problem and evidence:** The plan requires `TMPDIR=/tmp/k`, creates that fixed directory, and instructs the builder to empty it. The supplied AGENTS instructions prohibit scratch under the shared RAM-backed `/tmp` and deleting files the session did not create.

**Failure scenario:** Independent sessions share the same directory; cleanup can remove another session’s files, and test scratch consumes the prohibited shared RAM disk.

**Fix:** Use a unique directory under the configured disk-backed `$TMPDIR` or the task’s cache directory. Remove only that directory, and retain the default Go build cache.

**Fault family:** Scratch ownership and shared-machine resource isolation.

## P3 findings

None.

## Builder questions

None requiring a change to the approved spec. The real-child harness and test-configuration seam are implementation choices the revised plan should settle.

**NOT READY**