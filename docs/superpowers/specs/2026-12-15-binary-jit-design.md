# Binary-app JIT opt-in (GitHub #405, option A)

**Status:** approved by Paul 2026-12-15 (short design). Rev 2 the same day:
Paul ruled the boundary below ("The invariant") after Astra's plan round 1
(`docs/superpowers/plans/CODEX-FINDINGS-BINARY-JIT-PLAN-R1.md`). Rev 3 the
same day: Paul ruled rule 4, the owner stamp and its one gate, after plan
round 2 (`CODEX-FINDINGS-BINARY-JIT-PLAN-R2.md`).
**Branch:** `binary-jit-405`. **Base:** origin/main f8855891d.
**Builds on:** rootfs apps R11 (`docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` §5.11).

## Intent

Every nested instance runs with `MemoryDenyWriteExecute=yes`. That stops
any app whose process needs memory that is writable and executable: a
WebAssembly engine's compiler (wazero), V8, LuaJIT, PCRE JIT, .NET. A
tenant's Go app runs Tesseract compiled to WebAssembly through wazero;
under the setting it falls back to wazero's interpreter, about 40 times
slower (a receipt takes 1 to 5 minutes instead of seconds). Two of their
apps wait on it.

Rootfs apps already have the answer: `carlos ship --rootfs --jit` sets
`jit` in the release manifest, and root starts that release's units
without the setting (R11). Binary apps have no equivalent. This change
gives them the same per-release opt-in.

## Goals

- `carlos ship --jit` on a binary release sets `"jit": true` in its manifest.
- Every nested binary unit started for that release runs with
  `MemoryDenyWriteExecute=no`: run, generation, sidecar, seed, cmd, tty.
- Every other release keeps `MemoryDenyWriteExecute=yes`, and a later
  release without `jit` turns it back on at its next start.
- Root decides from what root itself staged, never from what the agent
  or the app says.
- It is never silent: root logs it at each start, and the release says
  `jit` wherever releases are listed.

## Non-goals

- Scoping the opt-out to one worker or role (#405 option B).
- The older non-nested `carlos-app@` units. (Its `doc-engine` grant
  already lifts the setting for operator-granted engines.)
- Any other hardening setting. Only `MemoryDenyWriteExecute` changes.
- A platform OCR service.

## Anti-goals

- **JIT crossing an app.** A unit runs with `MemoryDenyWriteExecute=no`
  only when a start of that same host resolved a release of that host's
  own app (account and app from root's registry row) whose root-staged
  manifest declares `jit`. Never another app's, another account's or
  another host's release, and never a host's leftover file after the host
  is reused (see "The invariant").
- **JIT on a demo box.** Anonymous demo code keeps the setting always;
  root refuses `jit` there, as it refuses rootfs starts.
- **Probes ever losing the setting.** The isolation probes keep proving
  the default.

## The invariant (Paul, rev 2, 2026-12-15)

The boundary is the app, not the release. Root guarantees:

1. `MemoryDenyWriteExecute=no` is only ever on a unit of host H when the
   latest start of that unit (through instance-control) resolved a
   release of H's own app whose root-staged manifest declares `jit`.
2. Every start re-decides: it writes the drop-in or removes it before
   `systemctl start`, and when it cannot remove one it refuses the start
   (fail closed). A stale file therefore never outlives a start.
3. Never on a demo box, never on a probe unit.
4. **The drop-in carries its owner, and one gate enforces it** (Paul,
   rev 3, 2026-12-15, after Astra plan round 2 P1-1). A binary unit's jit
   drop-in records, in its bytes, the account and app it was written for.
   One function makes the drop-in agree with the host's current registry
   owner before systemd may start or restart the unit: a drop-in stamped
   for anyone else, or not stamped at all, is removed strictly and systemd
   reloaded first, and an error refuses. It runs before every binary start
   (run, generation, sidecar, seed, cmd, tty) and before every egress
   `try-restart` of a binary unit. A start reads the owner once and uses
   that owner for its manifest, its stamp and its decision, so a host
   reassigned mid-start cannot pair two owners. A guard test fails any
   start, restart or try-restart of a binary unit that does not pass the
   gate.

   Why: a host's registry row can be retired and the name reused by
   another app while the old app's units still run (retirement deletes the
   row and does not stop them first). That pre-existing hazard is filed
   separately as an amadan discussion; rule 4 keeps jit from crossing it.
5. **One owner in flight per host** (Paul, rev 4, 2026-12-15, after
   Astra's Task 3 review P1-1, with a Fable 5.2 second opinion). Starts
   and egress restarts register their owner on the host as they read it,
   in one atomic step; a start or restart for a different owner while
   another owner's are in flight is refused (409 for a start; egress keeps
   the revoke due and retries). Egress holds its registration across the
   gate and the `try-restart`. Same-owner starts run concurrently as
   before. This stops two owners interleaving on one host between a
   start's gate and its `systemctl start`. The record is keyed by the
   instance ID, not the host name (Paul, 2026-12-16, after Astra's Task 3
   re-review): an egress restart of a slice whose host it cannot name
   registers as an unknown owner on that instance and conflicts with any
   named owner there.
6. **Jit only for a named staged build** (Paul, rev 5, 2026-12-16, after
   Astra's branch review round 3). A start grants jit only when it names
   a staged executable root has validated as the owner's own version path
   with the attempt's digest; no other app can write that path. A start
   on the live link never grants jit (its gate removes any drop-in), since
   an adoption can repoint the link between the decision and the bind.
   Cold wakes name their recorded build, so this costs little; a
   live-link start runs with the protection on.

Accepted, deliberately: within one app, a rare race (an adoption moving
the live link, a version name restaged with new bytes, a shared mount
changed between starts, an egress `try-restart`) can run a release that
did not declare `jit` with the protection off. That only weakens a
safeguard the same app's owner already turned off for a neighbouring
release, and gives nobody else a way in. Closing it would need snapshots
of the exact binary, locks shared with egress and proofs that the bind
completed; Paul chose not to build that.

## Approaches

1. **Per-release manifest flag, read by root from the staged manifest
   (chosen).** The same as R11: the console accepts `jit` on binary
   manifests, the box stages the manifest beside the binary
   (`release.StagedManifestPath`, written by root), and instance-control
   reads it at each start and writes the per-start `50-carlos-jit.conf`
   drop-in. Reuses the rootfs drop-in, reload-owed and post-start check
   code. The tenant decides, which is Paul's R11 ruling for rootfs.
2. **Operator grant in the registry `caps` column**, like `doc-engine`.
   Rejected: it needs an operator on every box per app, and R11 already
   ruled that JIT is the tenant's per-release choice.
3. **The agent passes `jit=1` on the start request.** Rejected: root
   would be trusting the agent for a loosening, which the rootfs design
   refused for the same reason.

## Design

### Ship and the console

- `release.Manifest.JIT` stops being rootfs-only: drop `jit` from
  `ErrRootfsFieldsOnly` (processes and hibernate stay rootfs-only).
- `carlos ship --jit` is accepted for binary ships. A re-ship of a
  version with a different `jit` is a version conflict, as for rootfs.
- The console's ship door accepts and records it for binary releases as
  it does for rootfs ones.

### Root (instance-control)

For every binary start that binds a build (run, generation, sidecar,
seed, cmd, tty), root resolves the release it is about to mount, reads
that release's staged manifest, and writes or removes the jit drop-in
for the unit before `systemctl start`:

- **A start naming a staged build** (`exe`, already checked by
  `validateStagedExe`): read `jit` from that version's staged manifest.
- **A start on the live link** (no `exe`): never jit (rev 5, rule 6). Earlier revisions: root reads the live link
  once, accepts its target only when it is exactly the host's own app's
  `VersionPath`, and reads `jit` from that version's staged manifest.
  The mount stays the link, as today (rev 2: no pinning).
- **No staged manifest** (a version staged before manifests were
  staged): no jit. The default holds.
- **Demo box:** `jit` is refused; the start runs with the setting (or is
  refused, the plan picks the one that matches how the demo box refuses
  rootfs).
- After the start, root reads `MemoryDenyWriteExecute` back from systemd
  and stops the unit when it differs from what the manifest asked for,
  as `rootfsPlaced` does.
- A stop leaves the drop-in in place (the next start re-decides), so a
  jit app's wake and hibernate cycle costs no `daemon-reload`. A start
  reloads when its drop-in changed or a reload is owed (`jitReloadOwed`).
  Removal at a start is strict: any error but absence refuses the start.
- Root logs `jit` on the start line.

### Visible

- The start log line names `jit`.
- Releases list `jit` where the rootfs ones already do (CLI and console).
- `docs/site`: the binary-app docs get the same paragraph as
  `docs/site/rootfs.md` on `--jit`; `docs/site/cli.md` covers the flag
  for binary ships.

## Constraints

- Wire shapes stay additive: `jit` is `omitempty`, and an old manifest
  with no `jit` means no.
- This changes root-binary source, so it needs a census card and an
  independent reviewer (AGENTS.md "The census").
- Security setting and root path: Astra reviews the plan and the branch
  (three-round cap, Stopping rules).
- Release and the flagship roll are separate, on Paul's go.

## Left to the builder

- The exact hook point in each start path and how the rootfs helpers are
  shared rather than copied.
- Live-link resolution mechanics (above).
- Which release listings show `jit`.
