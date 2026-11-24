# Review brief: Task 3: root's console fleet step (root code), round 1 of 3

Repo carlos/platform, branch `console-addr-from-install`, commit e043ac06d92ddd610cecc5fcccdb59ca4adc9a45.
Under review: the diff `79075f0cae57a0e8354b3404ce1f6c044c78066f..e043ac06d92ddd610cecc5fcccdb59ca4adc9a45` in `internal/host/consolefleet.go`, `internal/host/consolefleet_test.go`, the call in `internal/host/agent.go` (`runAdoptUnderRootRelease`), `internal/consolefleet/consolefleet.go`.
Authorities: `docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md`
(rev 3; design review closed, Paul's decisions in §12, §14, §15) and
`docs/superpowers/plans/2026-11-24-hub-console-socket.md` (plan review
closed), both on this branch, and the code on `main`. Do not review
against other unmerged branches; if this work needs one, say so as a P1
and stop.

You are an independent reviewer. Read the spec section and the plan task,
then the diff, and check every claim against the code.

## Fixed: do not re-argue

- The design and Paul's decisions (spec §12, §14): the `carlos-` runtime
  directory prefix reserved in `internal/caps` with a guard test; a
  root-written drop-in plus a console-owned socket; env > socket > the
  route scan, the route scan deleted the release after. Report only code
  that fails to implement them, or that is unsafe or would not work.
- Design-review R1 P1-2 (version-path provenance) is declined (spec §11).

## What to check

1. Spec §4 steps 1-5: is each implemented exactly? The reload-pending marker ordering: can any failure (write, reload, crash between steps) leave a drop-in on disk that is not in effect while the record says `exclusive: true`?
2. The `systemctl show` parse: strict enough? Does `systemd.Command(...).Output(ctx)` behave as assumed (exit status for a unit that does not exist, property formats for `RuntimeDirectory`, `RuntimeDirectoryMode`, `RuntimeDirectoryPreserve`)?
3. Exclusivity: are the checks sufficient for the edge to trust the socket (spec §3, §4 step 5)? What could hold `/run/carlos-console` that the step would miss?
4. Root safety: every path root reads or writes is fixed; nothing a tenant, app, agent or record can create or name steers it. The rootstate store use (`rootstate.Open(dir, true, true)`), `hostfloor.Durable`, `os.Remove` + directory sync.
5. Placement in the pass: never fatal, full and config-only passes, not restart-only; the record write only on change.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
