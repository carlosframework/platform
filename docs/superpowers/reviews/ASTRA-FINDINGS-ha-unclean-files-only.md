**P1: none found.**

- **P2 — missing test for the files-error boundary.** [hadrainmove_linux_test.go:32](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-files/internal/activator/hadrainmove_linux_test.go:32) covers incomplete-tree success, but no activator test proves a failed final object/manifest PUT leaves `Finalized=false` and blocks acquisition. Removing `ferr == nil` at [harelease.go:229](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-files/internal/activator/harelease.go:229) would escape the added coverage. Add that negative case, including a timed-out publication.

- **P3 — “none is outstanding” overstates the guarantee.** [Design:199](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-files/docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md:199). After an uncertain earlier PUT, refresh can read the old manifest; `Final` can then succeed through `Commit`’s no-op at [publisher.go:327](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-files/internal/hostfiles/publisher.go:327). Earlier requests can remain outstanding. Clean releases share this exposure; describe equivalence rather than completion.

- **P3 — other APIs preserve caller-supplied `Finalized`.** [release.go:174](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-files/internal/lease/release.go:174) clears `Clean` but not `Finalized` on `Held.ReleaseMarker`; `uncleanMarker` also preserves it from `base`. A checkpointed handle supplied `Finalized:true` bypasses the wait. **No current production caller supplies it through these paths.** Clear it defensively and test that case.

**A:** The current production path has the same storage exposure as a clean release, under Paul’s accepted exception. Publisher shutdown joins both passes; files, wake state and sealed escrow use immutable objects plus conditional manifest publication. I found no additional outstanding-write hazard unique to finalized-but-unclean releases.

**B:** Successful local records still match remote markers: `Finalized` is set before recording, and replica finalization returns its cached result. Unclean or failed-record releases remain ineligible for pool withdrawal.

**C:** Positive acquisition and abandonment coverage is useful; the files-error boundary needs the P2 test.

Static review only; no edits or tests run.

**READY AFTER FIXES** — address P2 within this round; P3s are follow-ups.