**R1-1 — P1 — §3.2: A valid stamp can install config for unstamped units.**  
`ValidUnitName` accepts both `carlos-app@.service` and `carlos-.service`. Their proposed drop-in directories are respectively a template directory and a shared prefix directory. Systemd loads those drop-ins for other units, so one route’s bundle can enter unrelated processes, including through future starts. This exceeds consent to configure the named process. Evidence: [registry.go:301](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/registry/registry.go:301), [systemd’s template and prefix lookup rules](https://raw.githubusercontent.com/systemd/systemd/main/man/systemd.unit.xml).

**Correction:** Require a concrete service name at the root-write boundary. Reject bare templates and names whose drop-in directories have prefix-wide scope. Test that other units cannot inherit the generated file.

**R1-2 — P1 — §§2, 3.2: The root-write inputs are not sufficiently validated.**  
The claim that a stamp cannot contain a separator assumes every registry writer validates it. `Upsert` explicitly does not. Separately, `syncHost` checks that `Host` is a basename, but permits newlines. A host containing `relay\nUser=root\n#` passes that check and, interpolated into the proposed drop-in, injects a `User=root` directive. The new use turns a filename into executable service configuration. Evidence: [registry.go:160](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/registry/registry.go:160), [sync.go:335](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:335).

**Correction:** Validate both fields again before any root mutation. Require a safe hostname or correctly encode the systemd argument, including newline, wildcard and specifier handling. Require contained, non-symlink destination directories; lexical validation alone does not establish filesystem containment.

**R1-3 — P1 — §3.2, §4: Reaping grants authority over files Carlos never created.**  
The proposed scan removes every matching `*.service.d/carlos-env.conf` whose unit lacks a route. An unrelated operator-created file is therefore deleted on the next tenant config write, even if its unit has never been stamped. The marker is decorative: neither deletion nor replacement checks ownership. §4 acknowledges overwriting a collision but does not justify deletion outside stamped units.

**Correction:** Record ownership when creating a drop-in and require that evidence before replacement or deletion. Refuse unmanaged collisions. Test an unrelated same-name file, an edited managed file and a symlinked directory.

**R1-4 — P2 — §3.2, §6: A failed reload or restart permanently consumes the change.**  
The pass writes both files before reloading and restarting. If reload fails, the next pass sees matching bytes and requests neither reload nor restart. A restart failure has the same problem. Even `carlos env sync` cannot repair it when the bytes remain unchanged. Existing `syncHost` already returns early on equality and only logs restart failure. Evidence: [sync.go:421](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:421), [sync.go:436](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:436).

**Correction:** Persist pending application work separately from file contents, clearing it only after successful application. Define recovery when a failed restart leaves the service down: another `try-restart` does nothing to an inactive service. Add failure-then-recovery and interrupted-pass tests. This is internal convergence state, independent of deferred delivered-generation readback. See [systemctl’s restart semantics](https://raw.githubusercontent.com/systemd/systemd/main/man/systemctl.xml).

**R1-5 — P2 — §3.2: Installing `carlos-env.conf` does not establish effective delivery.**  
A later `override.conf` can reset `EnvironmentFile=` or append another file whose values override Carlos’s. Reload and restart can both succeed while the intended values remain absent. The spec correctly describes precedence over `Environment=`, but extends that into an unsupported delivery guarantee. Drop-ins are ordered by filename across search directories; later environment files override earlier ones. Evidence: [systemd.unit](https://raw.githubusercontent.com/systemd/systemd/main/man/systemd.unit.xml), [systemd.exec](https://raw.githubusercontent.com/systemd/systemd/main/man/systemd.exec.xml).

**Correction:** Define and verify the effective environment-file ordering before reporting success. Specify how conflicting existing configuration is handled automatically, or expose a delivery failure. Also replace “beside the unit” with the fixed `/etc/systemd/system/<unit>.d/` location; that location works for vendor-installed units too.

**R1-6 — P2 — §§3.1, 3.4–3.6, §4: A supported stamped route belongs to neither delivery half.**  
`carlos route --unit` deliberately permits `Kind="service"` because that shape represents a separately supervised process. Both proposed predicates exclude it: `unitDelivered` inherits `Adoptable`’s instance-only restriction, and `execRouteBase` also requires an instance. Such a stamped, configured route receives no file, no generation watch and no notice, despite the stated ownership rule and documentation promise. Evidence: [cli.go:1520](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:1520), [adopt.go:816](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/release/adopt.go:816).

**Correction:** Define named-unit config eligibility independently of release adoption where necessary. Cover supported stamped service routes in delivery, fingerprints, polling and notices. Preserve explicit exclusions for aliases and unsafe lifecycle states.

**R1-7 — P2 — §3.2, §4: Sorting routes does not resolve shared-unit config conflicts.**  
Two routes naming one unit can resolve different values for the same key. Systemd produces one process environment, with the later file winning; it cannot deliver both route-specific values. A write to the earlier route can therefore restart the unit while changing nothing effective. A configured route sharing a unit with an unconfigured route also restarts that unconfigured route’s process, contradicting §4. Evidence: the proposed per-host lines and restart callback, plus [environment-file precedence](https://raw.githubusercontent.com/systemd/systemd/main/man/systemd.exec.xml).

**Correction:** Define a shared-unit ownership and conflict policy. Reject incompatible configurations with a visible error, or require one shared configuration source. Restart once per concrete unit and describe first-pass effects per unit, including routes without config that share its process.

**R1-8 — P2 — §3.4, §6: Stamped routes lose known unresolved-bundle warnings.**  
The instruction that `AwaitingRestart` must never list a stamped route anywhere removes it before bundle validation. For example, a default-bundle write to an app whose stamped route references a missing named bundle produces no notice, although `Sync` refuses delivery. This contradicts the promise that unreadable bundles stay in `Unresolved`. Evidence: [syncexec.go:722](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/syncexec.go:722), [sync.go:125](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:125).

**Correction:** Separate delivery-owner classification from configuration-resolution reporting. Exclude healthy stamped routes from manual-restart remedies, but retain them in `Unresolved` when a failure is already knowable. This does not require delivered-generation readback.

**R1-9 — P2 — §3.4: “No file to read” is not the verdict the predicate establishes.**  
An opted-out addr route can retain a previously delivered file indefinitely. `SyncExec` deliberately preserves it because its supervisor may still read it. Therefore `!v.On` proves that this write will not refresh the file, not that no file exists or is read. Evidence: [syncexec.go:428](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/syncexec.go:428).

The suggested opt-in remedy also only enables writing; it does not configure an arbitrary process to read the result.

**Correction:** Define `Undelivered` in terms of the current write and describe possible stale delivery accurately. State the reader prerequisite for file opt-in. Do not present either a box-only stamping command or a flag that merely writes a file as a complete member-facing remedy.

**R1-10 — P2 — §3.4, §6: The wire change omits a consumer and regresses old-console responses.**  
The CLI has its own `apiConfigRestart` in `apimode.go`. Adding `undelivered` only to the console type silently discards it during client decoding; `restartFromAPI` also needs to copy it. Separately, an older console can still return `hosts[].unit`. Removing the client’s unit remedy makes that response say Carlos does not own the process, although `carlos restart` can cycle it. Evidence: [apimode.go:2196](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/apimode.go:2196), [appconfig_cli.go:43](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/appconfig_cli.go:43), [appconfig_cli.go:152](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/appconfig_cli.go:152).

**Correction:** Name and update both wire types and both conversion paths. Retain legacy unit decoding and rendering for old-console responses. Test actual JSON decoding across both version directions.

**R1-11 — P2 — §3.3: Cleanup needs a separate eligibility path with its existing ownership guards.**  
After §3.1, stamped routes fail `SyncExec`’s `inScope` before reaching the “never configured” removal path. Merely reusing that path cannot remove them. Gating cleanup on the current opt-in also misses files retained after an earlier opt-out. Moving removal before `inScope` risks bypassing the namespace-collision guard: `<host>.config.env` can be another live route’s hand-staged instance file. Evidence: [syncexec.go:238](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/syncexec.go:238), [syncexec.go:374](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/syncexec.go:374), [syncexec.go:934](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/syncexec.go:934).

**Correction:** Specify a separate ownership-transfer cleanup branch, independent of current bundle resolution and opt-in, preserving hostname and collision checks and passing no bounce callback. Test previously opted-out routes and colliding filenames.

**R1-12 — P2 — §3.2: The restart callback can target a different unit from the one prepared.**  
`Sync` prepares files from its initial route list, but `rootRestartRoute` re-reads the row when restarting. A concurrent re-stamp from unit A to B can therefore write and reload A’s drop-in, then restart B without preparing its config. Evidence: [sync.go:43](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:43), [agent.go:2543](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/host/agent.go:2543).

Independent adopt and config-sync services can also overlap; batching within one pass does not serialize their writes.

**Correction:** Bind application to the concrete unit prepared by the pass, detect intervening ownership changes, and retry safely. Serialize root config passes across processes. Test re-stamping between preparation and restart and overlapping passes.

**R1-13 — P2 — §7: The rollout reverses the required mirror operation.**  
Step 1 calls GitHub the mirror and directs a push there. The repository’s Build & test instructions place PRs and authoritative `main` on `origin`, require branch CI on `amadan`, and require pushing merged `origin/main` to `amadan` and reading that run. Evidence: [AGENTS.md:140](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/AGENTS.md:140).

**Correction:** Specify the PR, branch gate, merge, `git fetch origin && git push amadan origin/main:refs/heads/main`, and merged-main gate explicitly.

**R1-14 — P3 — §§2, 3.2, 3.6: Several citations do not support their attached claims.**  
`cli.go:483` declares the flag, and `cli.go:612–630` validates its value; the row-exclusivity checks are [backingRail:1442](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:1442) and [unitRail:1524](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:1524). `agent.go:2588–2590` comments on the addr/hibernate refusal; the enforcement is [provision.go:438](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/provision/provision.go:438). `docs/site/cli.md:910` is the hibernation text, not a route `--unit` paragraph.

**Correction:** Point implementation references at the enforcing code and identify the route documentation addition accurately.

**Verdict: request changes.**