- R1 P1-1 — **Resolved:** existing readers and property-map values are accommodated. A remaining plan/code inventory mismatch is P2 below.
- R1 P1-2 — **Resolved:** the plan requires a separate claimant scan that refuses every non-absence read error.
- R1 P2-3 — **Resolved:** site counts, literal concatenation and scanner fixtures are specified; the remaining limitation is documented.
- R1 P2-4 — **Partly resolved:** call outcomes are preserved, but the proposed heartbeat cannot represent all socket-readiness reasons.
- R1 P2-5 — **Resolved:** production ownership/mode tests and zero-delivery assertions on dial failure are included.
- R1 P2-6 — **Partly resolved:** lifecycle tests and the review classification are added; Task 8’s review instructions still omit Task 5.
- R1 P2-7 — **Partly resolved:** rendered output precedes copy review, but the required narrow/light/dark presentation checks remain absent.
- R1 P2-8 — **Partly resolved:** post-merge checks are added; the cache exception still contradicts AGENTS.md.

Reviewed the plan at `db6dee85c028c0138dffa513cff94b911688331a`. The checkout’s later commit changes only the review brief. Uncommitted edge changes appeared during review and are excluded. No files edited, subagents spawned or tests run.

No P1 findings.

1. **P2 — Task 4: two incompatible production-reader contracts.**

   **Evidence:** [plan:145](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:145) specifies `OpenTrustedFile` plus `CheckPublicConfig`; line 147 instead specifies `Store.Read`. These are not equivalent: `internal/rootstate/file_linux.go:142` requires root uid **and gid**, exact mode `0644` and one link. `internal/rootstate/state_linux.go:41` and `:139` check ownership, type, writable bits and link count, without the exact group/mode requirement. Spec §6, line 190, explicitly chooses the former.

   **Failure scenario:** A readable root-owned record with a non-root group or mode `0444` passes the second implementation but fails the specified one. Implementers can follow the plan and produce different acceptance rules.

   **Fix:** Retain one production-reader instruction matching §6, and test its exact permission contract.

   **Fault family:** Root-record acceptance must match the approved authority contract.

2. **P2 — Task 6: socket eligibility has no complete reporting path.** *Carries R1 P2-4.*

   **Evidence:** [plan:195](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:195) promises socket eligibility and its reason independently of the observed call. Lines 208–212 carry only root’s record and the last call’s source/result/time. Task 4’s live directory/socket checks, lines 136–141, only expose their reasons through logging.

   **Failure scenario:** Root records `exclusive:true`, but the directory or socket is absent. An env call succeeds. The heartbeat contains neither the live readiness failure nor its reason, so the CLI cannot produce the promised independent status. Conversely, choosing env does not establish that the socket is unready.

   **Fix:** Specify a readiness probe and an explicit readiness/reason field carried through heartbeat, API and CLI. Test a successful env call with both a ready socket and an absent socket while root’s record remains exclusive.

   **Fault family:** Report observed delivery independently of socket eligibility.

3. **P2 — Task 8: the executable review list still excludes termination work.** *Carries R1 P2-6.*

   **Evidence:** [plan:229](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:229) schedules per-task reviews only for Tasks 1, 3 and 4. Lines 245–247 correctly classify Task 5 as requiring its own termination review. `cmd/console/stop.go:133–147` is the existing service-exit path that Task 5 changes.

   **Failure scenario:** Following Task 8 completes every enumerated review without the required review of listener failure and shutdown behavior.

   **Fix:** Include Task 5 explicitly in Task 8’s review list.

   **Fault family:** Console service lifetime and shutdown review coverage.

4. **P2 — Task 6: the UX pass still omits required presentation conditions.** *Carries R1 P2-7.*

   **Evidence:** [plan:201](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:201) specifies 80/160 columns and colour/no-colour. `AGENTS.md:422–427` requires the kit pass at 390 px and desktop width, light and dark, before copy review.

   **Failure scenario:** Long status suffixes and indented reasons receive copy approval without checking the required narrow presentation or colour contrast on both backgrounds.

   **Fix:** Add those presentation checks before copy review, using the actual CLI output in the prescribed presentation.

   **Fault family:** Review copy in its actual presentation.

5. **P2 — Global constraints: the cache prohibition still has an unauthorized exception.** *Carries R1 P2-8.*

   **Evidence:** [plan:36](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:36) says to retain default `GOCACHE`, then allows a session environment to point it elsewhere. `AGENTS.md:343–347` prohibits pointing it anywhere else.

   **Failure scenario:** An inherited override remains permitted by the plan despite violating machine policy.

   **Fix:** Remove the exception and retain the repository’s applicable Go environment instructions.

   **Fault family:** Repository execution and completion contract.

6. **P2 — Task 1: the plan’s reader inventory omits its own root step.**

   **Evidence:** [plan:71](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:71) lists only `caps/converge.go` and `instancectl/gvisorunit.go` as readers. At the reviewed commit, `internal/host/consolefleet.go:44`, `:181` and `:184` contain matching literals; `internal/caps/runtimedir_guard_test.go:47` already correctly includes that file.

   **Failure scenario:** Reconstructing the allowlist from the plan removes a necessary reader entry and fails the guard.

   **Fix:** Synchronize the plan with the existing root-step reader entry and its scanner count. This is a documentation discrepancy, not a currently failing implementation.

   **Fault family:** Runtime-directory writer inventory correctness.

The shared validation gate covers ship, adopt, converge and render. The adopt insertion point covers full and config-only passes. The planned shared-server shutdown and Unix `LocalAddrContextKey` discrimination are supported by the existing lifecycle and Go HTTP implementation. No missing-`--all` finding applies: systemctl explicitly prints empty properties requested through `-p`. [systemd source](https://github.com/systemd/systemd/blob/v257/src/systemctl/systemctl.c#L590-L610)

This round has no P1. Apply the P2 fixes without reopening the plan review; retain the required census and changed-security/termination checks.

**READY AFTER FIXES**