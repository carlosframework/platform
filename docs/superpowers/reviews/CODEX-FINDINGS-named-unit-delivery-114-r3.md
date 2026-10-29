Reviewed `0db1966bfe019dc1482684bbb996e724237915b2` using `origin/main...0db1966`; merge base remains `9bcbab0f5646c11c7d05c9346dcfcea8c84f0751`. Round 3 of 3.

- **R2 P1-1 — Partly resolved:** direct account/app substitution is refused, but changing backing bypasses the declaration check.
- **R2 P1-2 — Partly resolved:** rejected re-stamps preserve the drop-in; registry deletion can still remove its env file.
- **R2 P1-3 — Partly resolved:** previous grammar counterexamples are refused; accepted Unicode noncharacters still make systemd reject the base file.
- **R2 P2-4 — Resolved:** declaration binding no longer invokes the deployment-wide bucket inventory.
- **R2 P2-5 — Resolved:** stamped notices explicitly check the required default bundle despite an explicit `exec_delivery`.
- **Census E1 — Partly resolved:** declaration identity checks exist, but another writer can replace the same env file without them.
- **Census E2 — Partly resolved:** drop-in retention follows declarations; env-file retention still follows registry rows.
- **Census E3 — Partly resolved:** the three delivery readers use `rootRead`, but directory provenance and race protection remain incomplete.

1. **P1 — Invariant A: changing backing bypasses authorization for an already-delivered env file.**

   [stamped.go:48](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/stamped.go:48) excludes `Backing=unit` from declaration-gated delivery. Such rows reach `syncHostClaimed` through [sync.go:346](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:346), which writes the same `<host>.env` without `DeclaredBinding` ([sync.go:576](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:576)).

   After legitimate delivery to `relay.service`, a box agent can change that host’s account/app and set `Backing=unit`. With host claims disabled, root replaces the env file with the substituted app’s config. The declaration retains the original unit’s drop-in, so that service consumes the substituted file on its next start. Refusal by the subsequent restart callback cannot undo the write.

   **Fix:** protect declared hosts’ env files before dispatching to either writer. A backing change or cleared stamp must not bypass the declaration’s identity check. Add a witness starting from successful stamped delivery, then changing backing and account/app.

   **Fault family:** registry-controlled classification bypasses root authorization over a named unit’s config.

2. **P1 — Invariant A: registry-only cleanup deletes a declared unit’s env file.**

   After declaration-based drop-in reaping, [sync.go:362](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:362) still invokes the ordinary env reaper. Its retention set contains only registry hosts ([sync.go:411](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:411)); absent hosts’ files are removed at [sync.go:436](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:436).

   Delete a delivered host’s registry row while leaving another row present. Its declaration and drop-in survive, but its env file disappears. The next service start loses its delivered configuration. The new deletion witness misses this because it empties the registry, triggering the early return, and checks only the drop-in.

   **Fix:** include declared hosts in env-file retention and refuse destructive cleanup when declaration authority is unknown. Test deletion with an unrelated row remaining, asserting both files survive.

   **Fault family:** registry absence independently authorizes removal of declared-unit configuration.

3. **P1 — Invariant A: checks before mutations reuse stale declarations.**

   [unitsync.go:95](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/unitsync.go:95) loads declarations once. Preparation, reaping and restart consult that same map at [unitsync.go:227](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/unitsync.go:227), [unitsync.go:329](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/unitsync.go:329) and [unitsync.go:419](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/unitsync.go:419).

   If an operator revokes or reassigns a declaration during the intervening bucket reads, root still writes and restarts using the former authorization. Conversely, a declaration added after planning does not protect an existing marked drop-in from reaping. Calling the decider again does not refresh its evidence.

   **Fix:** revalidate declaration contents through `rootRead` at mutation boundaries and abort on changes; serialize declaration replacement with the config transaction to close the remaining check/action race. Add witnesses changing declarations during the first probe and before restart.

   **Fault family:** authorization must remain valid through the effect it permits.

4. **P1 — Invariant B: accepted UTF-8 can cause systemd to discard the entire base file.**

   [baseenv.go:88](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/baseenv.go:88) uses Go’s `utf8.Valid`; subsequent checks permit Unicode noncharacters in values.

   A file containing `CONSOLE_DB=/data/base.db`, followed by `EXTRA=` and U+FDD0, passes this grammar. I verified the actual installed systemd 257 `load_env_file` function in memory: it returns `-EINVAL` with **no assignments**. The ordinary ASCII control succeeds. U+FFFF produces the same failure.

   Because [dropin.go:44](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/dropin.go:44) makes the base file optional, systemd skips the failed file and can start the service without its bootstrap configuration. This error handling is explicit in [https://github.com/systemd/systemd/blob/v257/src/core/execute.c#L808-L812](https://github.com/systemd/systemd/blob/v257/src/core/execute.c#L808-L812).

   **Fix:** reject systemd-invalid Unicode noncharacters before delivery, retaining the strict-subset approach. Add differential witnesses covering U+FDD0–U+FDEF and each plane’s U+FFFE/U+FFFF.

   **Fault family:** the guard and systemd must agree on assignments and file acceptance.

5. **P2 — Invariant C: directory provenance is not established by `rootRead`.**

   [rootread_unix.go:41](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/rootread_unix.go:41) begins at the configured directory, checks directory type but not ownership or writable modes, then opens the complete pathname at [rootread_unix.go:61](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/rootread_unix.go:61). Ancestors above the configured directory are unchecked; `O_NOFOLLOW` protects only the final component.

   On a layout with an agent-writable parent, a checked directory can be replaced between `Lstat` and `Open`. A root-owned final file still passes `Fstat`, despite being selected through the substituted path. An agent-owned base directory also permits removing or substituting root-owned file entries.

   Bootstrap normally creates `/etc/carlos` and the system unit directory with mode `0755`; the explicit agent ownership grants cover `/data` and `/run/carlos`. I found no evidence that the fleet’s current `/etc` ancestry is agent-writable. This remains an **unsettled provenance finding**, not a demonstrated fleet exploit.

   **Fix:** anchor traversal in directory descriptors, reject symlinks throughout resolution, and establish trusted ownership and permissions for the directory chain. Add writable-parent and directory-swap witnesses.

   **Fault family:** a trusted final inode does not establish trusted pathname resolution.

6. **P2 — Invariant A: malformed declaration-file suffixes are ignored.**

   [declarations.go:77](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/declarations.go:77) performs one JSON decode without requiring EOF.

   A file containing `{"schema":1,"units":[]}garbage` is accepted as declaring nothing. Reaping can then remove marked drop-ins, although the declaration file is invalid and should authorize no cleanup. The existing release reader explicitly rejects trailing input.

   **Fix:** require EOF after the first document, while continuing to accept the existing `addr` and `health` fields. Test malformed trailing bytes and a second JSON document, asserting no delivery or reaping.

   **Fault family:** invalid authority data must fail closed.

No files changed or subagents were used. Targeted Go tests could not start because the read-only sandbox refused Go’s temporary build directory. `GOCACHE` remained unset; no full suites ran.

The P1s have **two causes**: incomplete enforcement of declaration authority, and remaining parser-acceptance disagreement. Upfront refusal can close the affected cases; withholding named-unit delivery removes this branch’s new exposure. Round 3 is exhausted, and another review round requires Paul’s approval.

**NOT READY**