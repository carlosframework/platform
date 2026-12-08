**Verdict: READY AFTER FIXES.** No P1; seven P2s for the plan to absorb, one of which (P2-1) needs a decision from Paul. I ran no tests (spec review), and I could not run git in this sandbox, so I did not confirm the worktree is at 7e2e94d8c beyond the session's starting status.

## P2

**P2-1. §6.1/§6.3 "no sums anywhere": the first user's own sizes exceed the box during every deploy (Paul's call).**
- Problem: the door checks the worker's size alone with `sizeFits`, and root checks the web parent and the worker slice separately.
- Evidence: `console/fleetsize.go:351-359`, `cgroup/fleetgate.go:17-26`, `:52-60`, `instancectl/gen.go:803`.
- Failure: web `12g` + Sidekiq `12g` on a 32 GiB box gives 24 + 12 = 36 GiB of caps during an overlap (32 GiB with `8g`), against a 28 GiB budget. A box-wide OOM can then pick web, which is the outcome goal 2 exists to prevent. R4 found the same demand inside one slice; rev 6 stops checking it.
- Mitigation: this matches today's two-app shape, so it is not a regression.
- Fix: either the door refuses, or it warns PS-2-C03-style, when 2×web + Σ workers exceeds the budget. `fleetSizeWarnings` (`fleetsize.go:669-689`) counts only `SizeFor`, so it must add worker sizes either way.
- Family: root's budget invariant against the design's own sizing.

**P2-2. §6.5 anti-goal 3: "never resets it" conflicts with the unnamed-slice rule.**
- Problem: a slice the sweep cannot name is closed and its units restarted (`egress.go:969-973`, `:1048-1090`). A hashed instance ID is named only through `e.names` (`:1031-1036`).
- Failure: a literal "never" leaves a worker slice whose host is unknown (deleted app, stray worker, hashed ID after a control restart) holding an open allow that the copy's slice would have lost. That is more open than the copy's slice.
- Fix: say "never reset while its host is named; unnamed, closed exactly as the copy's slice is", and test both.
- Family: egress fail-closed.

**P2-3. §6.5 guard test would miss most of the sites it is meant to catch.**
- Problem: a guard on `SliceName(host)` does not see paths built other ways.
- Evidence: `RunUnitControlGroup`/`ClaimUnitControlGroup` (`names.go:181`, `host/movesoffline.go:414`, `host/claimstop_writers_linux.go:411`), string-built names (`server.go:1402`, `gen.go:753`, `gvisordrain.go:141`), and direct listings (`host/metrics_nested.go:83`).
- Fix: guard on the `carlos-instances-` literal and those helpers as well, with an explicit allow-list.
- Family: enumeration completeness.

**P2-4. §6.5 "already see it" is only half true for termination proofs.**
- Problem: for a capped worker the copy-slice path never exists, so the kernel half of the proof is vacuous and termination rests on systemd's `ControlGroup` answer alone.
- Evidence: `rootfsUnitProven` reads `<copy slice>/<unit>/cgroup.events` first (`rootfs.go:977`), via `rootfs.go:917`, `:930`. The agent's `unitEvents` does the same (`activator/rootfs.go:507-523`): an empty `ControlGroup` plus an absent path reads as gone.
- Fix: add `rootfs.go:917`, `:930`, `stopRootfs` and `activator/rootfs.go:507` to the table, and pass them the worker slice.
- Family: termination proof.

**P2-5. §6.5 locking: "the host's one lock" does not exist today.**
- Problem: egress locks are per slice (`egress.go:816-829`), and `dischargeIdle` and `closeUnnamed` lock the slice they are handed (`:1001`, `:1049`). Due files are also per slice and gated by `isHostSliceName` (`egress_due.go:44-66`).
- Failure: a sweep's discharge or close of a worker slice races the worker start's assert under a different lock.
- Fix: state that every worker-slice operation takes the copy slice's lock, and that due-files stay per slice.
- Family: egress write ordering.

**P2-6. §6.6 teardown has no mechanism, trigger or lock.**
- Problem: root is never told a size was cleared (the agent just stops sending `worker_memory_max`). Removing files under `/run/systemd/system.control` by hand is not how anything is removed today.
- Failure: an unlocked removal racing a worker start leaves the worker uncapped.
- Fix: name the trigger (an uncapped start of that worker, and the copy's final stop), the means (`systemctl revert`, or re-set to defaults), and hold the worker's unit hold plus the egress lock.
- Family: root teardown.

**P2-7. §9 plain case: `HostSlices` adds a directory listing to every host-empty proof.**
- Problem: today an absent slice is empty (`harelease.go:68-72`, `poolwithdrawal.go:251`).
- Failure: if an absent `carlos-instances.slice` directory is treated as an error, release and withdrawal block on boxes that never ran a nested unit.
- Fix: absent parent means no slices; any other error means not empty. Test it.
- Family: byte-identical plain case.

## P3

- §6.4 parity row: `startRootfs` asserts no egress today (`rootfs.go:775` is a comment), so the copy's slice gets its allow from the sweep. The worker-start assert is new and stricter than web; say so, and make the comparison test compare after a sweep.
- §6.3 says a worker start never touches the copy's slice, while §6.5 says `assert` covers every slice of the host. Scope the first to tier writes.
- §6.4 `/size` row: `/size` carries one size (`size.go:61-94`). State that it writes the web size's shares to the copy's slice only.
- §6.2/§6.7: the re-sign today keeps the recorded revision (`apipolicy.go:958-1005`). A content-changing re-sign at a new revision needs the PUT's revision and audit discipline. Repair also waits until a newer console holds the writer lease; say that in §6.8.
- Citations: `hostOf` is `egress.go:1019` and `closeUnnamed` is `:1048`, not `:1015`/`:1070`. `claimunit.go:102` is `internal/instancectl`, not `host`. The other three claim files are under `internal/host`. `host/movespass.go:397` is the caller that matters for moves.

## Checked and holds

- **Sibling naming:** `Escape` never emits a raw `-`, `:` passes through, and `Unescape` round-trips it (`names.go:71-87`, `:418-439`).
- **Worker template:** `Restart=no`, `TasksMax=256`, `OOMPolicy=kill`, `OOMScoreAdjust=500`, unit `IPAddressDeny`, so every restart goes through root.
- **Older root:** its sweep closes a worker slice it cannot name, which fails closed.
- **Policy decode:** lenient (`signed.go:121-126`), so an older box ignores the field.
- **Re-sign:** runs over every live row each pass (`apipolicy.go:790-826`), so a drop is re-asserted.
- **Census scope (§7):** I found no package missing from it.
