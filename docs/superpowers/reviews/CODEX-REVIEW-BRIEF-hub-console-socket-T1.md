# Review brief: Task 1: the reserved carlos- runtime-directory prefix (a security gate), round 1 of 3

Repo carlos/platform, branch `console-addr-from-install`, commit e043ac06d92ddd610cecc5fcccdb59ca4adc9a45.
Under review: the diff `79075f0cae57a0e8354b3404ce1f6c044c78066f..e043ac06d92ddd610cecc5fcccdb59ca4adc9a45` in `internal/caps/caps.go`, `internal/caps/converge.go`, `internal/caps/runtimedir_reserved_test.go`, `internal/caps/runtimedir_guard_test.go`.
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

1. Does `ReservedRuntimeDir` refuse every `carlos-` name on every path an app's `runtime_dir` reaches a unit: ship (`cli.go`), adopt (`internal/release/release.go`), converge (`internal/caps/converge.go`), render (`internal/caps/render.go`)? Any path that renders `RuntimeDirectory=` from app data without `ValidCapabilities`?
2. `RuntimeDirClaimant`: does it fail closed on every error that is not absence, and does it read exactly the drop-ins `scanClaims` and systemd would apply? Any claim location it misses (a socket drop-in, an operator's own drop-in name)?
3. The guard test: does it find what it says (site counts, split spellings, property maps), and are the allowlist's writers all under `carlos-`? Is its residual stated honestly?
4. Did the change alter any existing behaviour of `ValidCapabilities` or `scanClaims` for names that were valid before (other than `carlos-*`)?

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
