# Review brief: public shares slice 1, whole branch, round 3 of 3

Repo carlos/platform, branch `public-share`, commit 0ac8c92750426a971170b154c3a0c3062010f2f9.
Under review: the diff `e210550b1..0ac8c92750426a971170b154c3a0c3062010f2f9` (code; the docs/superpowers files are
the spec, plan, copy and review records).
Authorities on this branch, reviewed and closed: the spec
`docs/superpowers/specs/2026-11-28-public-share-design.md` rev 3.1 (Codex R3
READY AFTER FIXES), the plan `docs/superpowers/plans/2026-11-28-public-share-slice1.md`
rev 2.1 (Codex R2 READY AFTER FIXES), the copy record
`docs/superpowers/plans/2026-11-28-public-share-copy.md` (approved). On main:
the linked deployments design and AGENTS.md. Do not review against other
unmerged branches.

You are an independent reviewer. Read the diff, then the code around it,
and check every claim against that code.

## Fixed: do not re-argue

- The spec's design and Paul's rulings in its §10 (2026-11-28, #1464): no
  liveness-based ending, an 8-hour lifetime, the weaker stop guarantee
  (spec §6.5), no numeric request budget, default on, 3 live shares per
  account, free accounts included, the person's create budget, `share-<6>`.
- The approved copy, verbatim.

## What to check

1. The trust boundary. A share credential (a link credential) reaches only
   `GET`/`DELETE /api/link` and a publish of its own `share_name`: never
   rotate, another name, a person or service door, the store door or a
   fleet channel. The mint door is person-only and in `mintDoors`. Public
   traffic reaches only the named loopback address or socket, and only with
   the hub's publication header naming the share (`internal/share`).
2. Limits under concurrency with no plan catalog: the conditional links
   insert (`MintShareLink`), the name binding in `handleLinkPublish`.
3. Endings: the sweep (`shareSweep`), `endShare`, the operator door, the
   owner's Unlink and the share's self-unlink with its skipped pre-sync in
   `linkRoute`. Each revokes on the console first and runs `unlink`. Does
   any change alter a home link's behaviour (it must not)?
4. `share.Run`: the dial window, publish after connect, status checks at
   most one a minute however often the loop redials, cancellation of the
   loop before the stop, no token in any output.
5. The CLI: errors returned (no exits), the link alone on stdout's first
   line including when the account is resolved by default, the copy.
6. Repo gates: closedDoors/mintDoors and the walker count, parity rows,
   docs, the clireg golden, the copy gate, code-health (server.go's one
   Config field), the census scope (root package files and `internal/share`).
7. Tests: do they exercise the failures above, against the real code
   (`internal/console/shares_e2e_test.go` drives a real hub)?

## Round 3 (the last)

Earlier rounds: `docs/superpowers/reviews/CODEX-FINDINGS-public-share-branch-R1.md`
and `-R2.md`. First give one line per P1 and P2 from round 2: resolved,
partly, or not; carry forward anything not resolved; then add new findings
with the fault family beside each. Round 2's fixes: the operator-stop test
publishes its grants; a new two-trigger rate test
(`TestRunNoSecondCheckRightAfterOne`); the E2E helper accepts a Run that a
redial's check already ended; the Console interface's methods were renamed
(MintShare, PublishShare, ShareLive, StopShare) so the root package's
name-based console-free guard (`TestCLIGroupNeverOpensAConsole`) cannot
route through them.

**Census re-check (inside this round).** Those fixes changed the root
package and `internal/share`, so their envelopes were re-pinned
(`internal/provision/testdata/plan14-root-reads-public-share.tsv`; card
`docs/superpowers/notes/census-proposal-public-share.md`). The first census
review approved both envelopes (`CODEX-CENSUS-RESULT-public-share.md`).
Give a fresh APPROVE or REJECT for `.` and for `internal/share` at this
tip, by the census rule in AGENTS.md, citing the changed lines.

A NOT READY also says whether the P1s share one cause, and whether
refusing the case up front or cutting the feature would remove them.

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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
