- **R2-1 (P1): partly resolved.** The launch-owned-name refusal addresses the reported examples, but the two delivery failures below remain in the same fault family.
- **R2-2 (P1): resolved.** Stores without atomic conditional writes must refuse `if_version`.
- **R2-3 (P1): resolved.** `draining` withholds delivery until older generations are proven stopped.
- **R2-4 (P2): resolved.** The test now interleaves after the guarded read and before `Put`.

Reviewed rev 5 at `3884d95b42cde892fe53a664b59bbbd9df3bac36` against the specified base and merged authorities.

1. **P1 — §5.5: a named unit can remove stored variables and still report `delivered`. Carries R2-1 forward.**

   The [spec’s unit rule](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:729) concludes that the managed EnvironmentFile wins. However, systemd applies `UnsetEnvironment=` after assembling the environment, including EnvironmentFile values. See [https://freedesktop.org/software/systemd/man/latest/systemd.exec.html#UnsetEnvironment=](https://freedesktop.org/software/systemd/man/latest/systemd.exec.html#UnsetEnvironment=).

   The existing [probe](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/host/unitops.go:139) reads only `Id`, `LoadState`, and `EnvironmentFiles`; the [post-reload check](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/appconfig/unitsync.go:445) therefore cannot detect this removal.

   **Failure:** a declared unit has `UnsetEnvironment=AGENT_TEAM`. The stored bundle contains `AGENT_TEAM=new`; the managed file is correct, restart succeeds, and the invocation starts after `written`. The specified verdict is `delivered`, although the process receives no `AGENT_TEAM`. This happens before the app or an ExecStart wrapper runs.

   **Fix:** retain Paul’s launch-owned-name refusal. Extend the named-unit proof gate to inspect `UnsetEnvironment` and withhold `delivered` where it can remove stored keys. Report affected names without values and cover this case with a guard test.

   **Fault family:** delivered-file evidence versus actual process configuration.

2. **P1 — §5.5: override evidence becomes invalid after a later launch. Also carries R2-1 forward.**

   The [spec explicitly forbids acknowledgement updates on later restarts](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:683). But exec launches compose their environment from mutable host-local files. [LaunchLayers reads those files anew](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/backend_exec.go:3076); it does not describe an earlier generation. The backend separately [retains a generation’s actual launch environment](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/backend_exec.go:2797).

   **Failure:** config delivery launches a process with `AGENT_TEAM=new`, no override, and a successful acknowledgement. Later `<host>.env` gains `AGENT_TEAM=old`, and a crash restart reads it. Stored versions and box heartbeat still match, while the unchanged acknowledgement reports `delivered`. Starting after `written` does not preserve the earlier override evidence.

   **Fix:** bind the reported override names to the actual launch composition and refresh or invalidate that evidence on subsequent launches. Unchanged launches can remain write-free; a changed override set must update the verdict. Test both adding and removing a host-local override across restart.

   **Fault family:** delivered-file evidence versus actual process configuration.

3. **P2 — §5.5: the enumerated launch-owned names omit `TERM`.**

   The [specified union](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:700) includes `CARLOS_SESSION_ID` but omits `TERM`. [ttyVars](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/cmdunit.go:233) overwrites both.

   **Failure:** implementing that enumeration accepts a stored `TERM` that the session composer replaces; the promised composer guard would detect the omission.

   **Fix:** include `TERM` and explicitly exercise `ttyVars` and `rootfsTTYVars` in the guard.

   **Fault family:** completeness of the launch-owned-name invariant.

The existing **Operate/Admin gate is acceptable**, with the specified team exclusion and account/app/host checks. The proposed census treatment is acceptable at design level: prior acknowledgements remain untrusted telemetry, and systemd properties are read only for already-authorized units. Implementation still requires its census review.

This is round 3. Both P1s share one cause: file versions and start times do not establish the environment handed to the process. Refusing an unqualified delivery verdict for cases without that evidence removes the false positives; cutting the current-process claim to file delivery would also remove them. A fourth review requires Paul’s authorization.

No files were changed or tests run. Sandbox restrictions prevented independent verification of discussions #522 and oficina/home #103.

**NOT READY**