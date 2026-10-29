| Finding | Disposition | Evidence |
|---|---|---|
| R2-1 | Resolves it | [§3.2 reaping](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:356) requires `Lstat` on every candidate directory and skips symlinks. |
| R2-2 | Resolves it partly | [Steps 1–4](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:315) distinguish failed preparation and gate restart correctly, but writing the marker afterward introduces R3-1. |
| R2-3 | Resolves it | [The whole-pass flock](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:301) prevents concurrent config transactions from erasing each other’s pending work. |
| R2-4 | Resolves it partly | [The reload-owed marker](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:322) survives reload failure once written, but deletion precedes its creation; see R3-2. |
| R2-5 | Resolves it | [The identity probe](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:257) refuses aliases before writing. |
| R2-6 | Resolves it | [The `Blocked` set](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:409) covers registry-known refusals, checks full-box uniqueness and limits disclosure to the caller’s hosts. |
| R2-7 | Resolves it | [The root shape rail](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:168) refuses socket and hibernating stamps visibly before mutation or restart. The new door enforcement has a separate defect below. |
| R2-8 | Resolves it | [The reset](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:219) removes the original legacy-file fallback. The decision remains awaiting the owner’s read; R3-3 concerns enforcement under that decision. |
| R2-9 | Resolves it | [§6](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:660) names `agent_test.go`; §1 now cites `execAddrCandidate` at its declaration. |

**R3-1 — P2 — §3.2: Writing the pending marker after preparation can permanently consume a change.**

An established unit has its drop-in and no pending marker. A pass writes a changed env file, then dies before creating the marker. The next pass finds both files unchanged, creates no marker and never restarts. Marker-write failure produces the same outcome. The flock does not recover interrupted work.

Evidence: [step 1’s ordering](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:315), [marker-dependent application](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:325), and the existing [equality short circuit](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/appconfig/sync.go:421).

**Correction:** Persist preparation intent before mutation, separately from authorization to restart. Retain the requirement that both files successfully converge in the current pass before application. Test interruption after each mutation and failure to write pending state.

**R3-2 — P2 — §3.2: Reaping still has a window that loses the owed reload.**

With no existing pending marker, the reaper removes the drop-in and then dies—or fails to write the marker. Neither file remains. Subsequent passes find nothing requiring reload, while systemd can retain the deleted setting.

Evidence: [step 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:322) and [the reaping algorithm](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:359) both specify removal before marker creation. Reload is what refreshes the manager’s loaded unit configuration. [Systemctl documentation](https://raw.githubusercontent.com/systemd/systemd/main/man/systemctl.xml)

**Correction:** Successfully persist reload-only intent before removing the owned drop-in. Clear it only after successful reload, preserving the prohibition on restarting the unowned unit. Test interruption between deletion and reload.

**R3-3 — P2 — §3.2: “Listed last” does not verify the reset contract.**

A later `zzz.conf` can reset the list, then add the frozen legacy file followed by Carlos’s rendered file. The specified verification passes. If the bundle unsets `TOKEN`, the legacy file’s `TOKEN=old` becomes effective again.

Evidence: [the contract requires only Carlos’s file](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:219), but [step 4 checks presence and last position](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:331). Later files override earlier assignments only for keys they contain. [Systemd environment semantics](https://raw.githubusercontent.com/systemd/systemd/main/man/systemd.exec.xml)

**Correction:** Under the specified reset decision, require the complete effective list to contain exactly the intended Carlos source. Test a legacy source followed by the expected source.

**R3-4 — P2 — §§3.2, 4: Successful delivery disables subsequent conflict detection.**

After successful delivery clears the marker, an operator adds a later drop-in replacing `EnvironmentFile=` and reloads systemd. Carlos’s own files remain unchanged. Every subsequent unchanged pass—including an explicit sync—skips verification because the unit is unmarked. The conflict is never reported.

Evidence: [step 4 visits marked units only](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:328), contradicting [§4’s promise to refuse the later-drop-in conflict every pass](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:536). Later drop-ins can replace earlier settings. [Systemd drop-in ordering](https://raw.githubusercontent.com/systemd/systemd/main/man/systemd.unit.xml)

**Correction:** Check effective configuration independently of pending restart work. Test external configuration drift after a successful pass has cleared its marker.

**R3-5 — P2 — §3.1: The door rail checks the existing state and misses the reverse mutation.**

Adding the supported-shape check to `unitRail(rt)` prevents clearing an existing socket stamp: `runRouteUnit` checks the old row before applying the requested empty unit. Conversely, `carlos route --hibernate` can turn a supported stamped addr route with a proven non-daemon release into an unsupported row without calling `unitRail`. Root refusal contains delivery, but the claimed door enforcement fails.

Evidence: [the specified door changes](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:172), [validation before the unit update](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:1486), [independent hibernation dispatch](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:725), and [its daemon check and update](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/cli.go:1326).

**Correction:** Validate the proposed resulting row at both mutation paths. Permit clearing a stamp regardless of the old stamped shape; refuse enabling hibernation while retaining a stamp.

**R3-6 — P3 — §3.2: The probe-cost comparison is incorrect.**

The spec says one `systemctl show` per stamped route costs what backing advice already pays. Backing advice uses one batched invocation for all candidates.

Evidence: [the claim](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md:264) and [the batched implementation](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/unit-route-config/internal/host/adopt_advice.go:46).

**Correction:** Remove the comparison or state the actual invocation-count difference. The remaining file-and-line citations support their attached claims.

**Verdict: request changes.**