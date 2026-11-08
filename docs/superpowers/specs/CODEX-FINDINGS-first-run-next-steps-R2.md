1. R1 #1 — **Resolved:** manual domain completion removes the faulty detection.
2. R1 #2 — **Resolved:** no derived settings fact remains.
3. R1 #3 — **Resolved:** settings writers no longer need to maintain checklist state.
4. R1 #4 — **Partly resolved:** health claims are narrowed, but the deployment predicate still misclassifies two cases below.
5. R1 #5 — **Resolved:** completion persists; Show resets completion and manual step state.
6. R1 #6 — **Resolved:** preference handlers specify POST, session identity, membership, CSRF and allowed steps.
7. R1 #7 — **Resolved:** secrets instructions no longer promise an existing console editor.

Reviewed `80402dd66c1eee4b2e44e1ffea469a9e2dbcc3a3`, round 2 of 3. **No P1; two P2 cases remain under R1 #4.**

**P2 — A successfully deployed static site never completes step 2.**

The [specified predicate](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/docs/superpowers/specs/2026-11-08-first-run-next-steps-design.md:100) requires `UniformVersion` or `Mixed`. However, [observedDeployment](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/deploymentstatus.go:50) excludes static routes from version observations, even when their registry version is populated. An account containing only a working static site therefore remains incomplete.

Specify a static-route branch using the route’s own channel and its valid, nonempty pointer from the already-loaded `AppView.Channels`. An unrelated channel or environment must not satisfy it. These channel reads already occur in [loadAppFrame](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/appframe.go:107); no additional S3 reads are needed.

Fault family: deployment completion must accurately represent the serving kind.

**P2 — Excluding only “attention” allows an unknown deployment to tick “live.”**

A sole remote instance can report a version while starting or stopping. [remoteRoute](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/remoteinstances.go:444) retains that version and sets `unknown` for the transient state. [summarize](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/server.go:7003) consequently returns `"unknown"`, while `UniformVersion` remains populated. The proposed predicate accepts this, despite the apps list explicitly withholding its “Deployed” verdict.

Require affirmative deployment evidence. For the existing instance-row predicate, require `Verdict == "ok"` alongside the observed version. If evaluating individual routes instead, require at least one qualifying route with known state.

Fault family: deployment completion must not overstate observed state.

No additional S3 read is required by the remaining design: tokens and preferences use SQL, and deployment inputs are already loaded. The stated browser/CLI role distinctions match the handlers.

R1 #4’s fault family has now recurred across two rounds. Under stopping rule 2, the choices are to refuse unsupported states, cut automatic deployment detection, or enforce one deployment predicate with guard tests. I recommend the last, covering both cases above and channel isolation. With no P1, apply the P2 fixes without another review round.

No files changed. No tests or subagents run.

READY AFTER FIXES