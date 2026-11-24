Reviewed commit `38f8af18aa9c82eff491522aaff1338f4959924b`. No files edited, subagents spawned, or test suites run.

1. **P1 — Task 1: the specified guard fails on existing code.**

   **Evidence:** The allowlist at [plan:56](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:56) excludes `internal/caps/converge.go`, which contains matching literals at lines 752 and 804, and `internal/instancectl/gvisorunit.go`, which contains them at line 54. Furthermore, the allowlisted `internal/demobuild/gvisor.go:146` has separate `"RuntimeDirectory"` and `"carlos-runsc"` literals: the matching literal does not itself name a reserved directory.

   **Failure scenario:** Implementing the stated file-set equality and per-literal assertion produces a failing guard before any new unsafe writer exists.

   **Fix:** Inventory readers and writers separately; include the existing instancectl site. Validate directive/value associations and rendered assignments, rather than requiring each matching literal to contain its value.

   **Fault family:** Runtime-directory writer inventory correctness.

2. **P1 — Task 1/3: `RuntimeDirClaimant` does not fail closed on an incomplete scan.**

   **Evidence:** [plan:51](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:51) handles an unreadable top-level directory but delegates to `scanClaims`. [converge.go:791](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/caps/converge.go:791) silently skips individual drop-in read errors. Its return type cannot distinguish “no claim” from “could not inspect a claim.”

   **Failure scenario:** Systemd has already loaded a legacy app’s `carlos-console` claim, but reading that drop-in now fails, for example with an I/O error. The new wrapper reports no claimant. With the console active and the other checks satisfied, root can publish `exclusive:true` without establishing exclusivity, enabling the socket destination despite an unresolved competing claim.

   **Fix:** Give the authority-facing scan an error result and refuse exclusivity on every non-absence read or traversal error. Preserve the existing caller’s behavior through a separate wrapper if necessary. Add a test where the parent directory is readable but a candidate drop-in read fails.

   **Fault family:** Unknown claim state must never become socket authority.

3. **P2 — Task 1: file-level literal scanning does not enforce the promised new-site guard.**

   **Evidence:** [plan:56–64](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:56) compares filenames. Another writer added inside an allowlisted file does not change that set. `"Runtime" + "Directory="` also spells the directive without either literal matching the search.

   **Failure scenario:** A new rendering path bypasses capability validation while the guard remains green.

   **Fix:** Track reviewed sites or enclosing units, evaluate constant string expressions, and add mutation fixtures proving that a split spelling and an additional writer in an already-allowlisted file fail. Keep reader exemptions distinct from writer approval.

   **Fault family:** Runtime-directory writer inventory completeness.

4. **P2 — Global constraints/Task 6: visibility loses required call outcomes.**

   **Evidence:** [plan:30](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:30) restricts results to `ok`, `502`, and `503`, whereas [spec:233](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md:233) requires the status actually answered. The reverse proxy passes upstream responses through; `ModifyResponse` only sets the version header (`internal/edge/replicaconsole.go:78`). Task 6 also supplies `socket unused (<reason>)` without specifying how the actual env/route-scan call remains visible.

   **Failure scenario:** A console authentication refusal or application error cannot be represented faithfully. A working env override can be obscured by a socket-exclusivity warning.

   **Fix:** Preserve every unsuccessful HTTP status and define which successful responses map to `ok`. Always retain actual source, result, and age; append socket eligibility separately. Test 401, 500, and `exclusive:false` with a successful env call.

   **Fault family:** Report observed delivery independently of socket eligibility.

5. **P2 — Task 4: the test list omits required authority-check coverage.**

   **Evidence:** [plan:128](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:128) tests decoded record failures but not a record rejected for ownership or permissions. [Spec:270](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md:270) requires every §7 case. The production reader’s ownership/mode check is `internal/rootstate/file_linux.go:137`.

   **Failure scenario:** Replacing the trusted production reader with an ordinary file read could leave the proposed selection tests green. Likewise, checking only a 502 does not prove that no fallback destination received the token.

   **Fix:** Exercise the production record reader with rejected ownership/mode fixtures. For the selected-socket dial failure, install a live competing route and assert zero requests there, alongside 502 and no version header.

   **Fault family:** Fleet-token destination authority regression coverage.

6. **P2 — Tasks 5/8: termination changes lack lifecycle tests and corresponding review scope.**

   **Evidence:** [plan:148](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:148) changes `consoleStop.serve`, but its tests cover only request handling and directory checks. Today [stop.go:133](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/cmd/console/stop.go:133) treats its sole Serve error as fatal. Task 8 classifies Task 5 as ordinary whole-branch coverage despite its termination behavior.

   **Failure scenario:** An implementation can pass every listed test while a fleet-listener failure stops TCP service, or shutdown mishandles one listener’s Serve completion.

   **Fix:** Add tests for nonfatal fleet-listener failure, continued TCP service, and shutdown closing and draining both listeners. Include Task 5’s termination changes explicitly in the appropriately scoped review.

   **Fault family:** Console service lifetime and shutdown.

7. **P2 — Task 6: the UX step records strings but omits the required layout pass.**

   **Evidence:** [plan:160](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:160) specifies a note and strings. `AGENTS.md:422–427` requires viewing the layout at 390 px and desktop, light and dark, before copy review.

   **Failure scenario:** Copy is approved without seeing how the suffix and potentially long refusal reason fit the existing box-status row.

   **Fix:** Add the prescribed rendered UX pass before the Luna copy review, including healthy, failed, no-call, and socket-unused examples.

   **Fault family:** Review copy in its actual presentation.

8. **P2 — Global constraints/Task 8: execution instructions contradict or omit repository requirements.**

   **Evidence:** [plan:35](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/docs/superpowers/plans/2026-11-24-hub-console-socket.md:35) sets `GOCACHE=/tmp/g3/gocache`; `AGENTS.md:343–347` explicitly prohibits that override. Task 8 ends at merge, omitting the required main-CI check and conditional GitHub mirror fast-forward (`AGENTS.md:274–282`).

   **Failure scenario:** Following the plan invokes a prohibited cache configuration and declares completion without checking the merged result.

   **Fix:** Retain the default cache and applicable Go environment settings. Add post-merge main-CI verification and mirror synchronization when needed.

   **Fault family:** Repository execution and completion contract.

The shared validation gate does cover ship, adopt, converge, and render at the cited call sites. The proposed adopt insertion point covers full and config-only passes. The shared-server approach and Unix `LocalAddrContextKey` discrimination are sound. Also, `systemctl -p` explicitly includes empty requested properties; no missing-`--all` finding applies. [systemd source](https://github.com/systemd/systemd/blob/main/src/systemctl/systemctl.c)

**NOT READY**