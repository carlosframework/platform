# Review brief: branch hosts-floor-release (the floor names a release), round 3 of 3

Repo carlos/platform, branch `hosts-floor-release`, commit 923067dc89df26dd42b05429d86dc578ce61b652.
Under review: the diff `origin/main..923067dc89df26dd42b05429d86dc578ce61b652` (main f86e9792), with the design note
`docs/superpowers/specs/2026-11-05-hosts-floor-names-a-release-design.md` and the census card
`docs/superpowers/notes/census-proposal-hosts-floor-release.md`.
Authorities: `docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md` §4 (the
floor), README "The history's floor", AGENTS.md "The census" and "Stopping rules".

You are an independent reviewer. Read the design note, then the code it names, and check every
claim against that code. You are also the census reviewer for this branch (other model family
than the Claude author).

## Fixed: do not re-argue

- Paul approved fixing the floor check on 2026-11-05 (the design note's status line). The choice
  of changing the floor's data (a release floor) over teaching the CLI ancestry is the design;
  report only mechanisms that fail its stated invariant.
- Copy is approved by a delegated Luna pass (`docs/superpowers/notes/copy/hosts-floor-names-a-release.md`);
  report a copy problem only if a sentence is false.
- `ship-app.sh` (carloku-infrastructure) is out of scope (design §6).

## What to check

1. **Safety of raise-floor** (`internal/console/hostsused_floor.go`, `RaiseHostsFloor`,
   `GitCheckout`). Invariant: after a raise, every build the release comparison accepts contains
   the old floor commit, and a build genuinely older than the floor is still refused by every
   floor check (`checkMigrationFloor`, roll-console.sh's commit ancestry). Can a raise write a
   floor whose release does not contain the old floor commit? Can a ref, a moved/lightweight
   tag, an abbreviated or ambiguous object name, a SHA-256 repo, or git's exit codes make it
   accept wrongly? Is the check order such that every refusal writes nothing?
2. **Conditional update.** The write is If-Match on the etag read; is there any path that writes
   blind (empty etag on an existing floor; ErrCASConflict mapping; a floor deleted meanwhile)?
3. **No serve lock.** The verb takes neither the console's serve lock nor its database. Is it
   true that only `Activate` (under the lock) and this verb write `@floor`?
4. **Activate.** The new release check (`hostsused_activate.go`) comes before any write; tests
   (`TestActivateRefusesABuildThatIsNotARelease`) prove nothing is written. Does any existing
   caller or test (cmd/console builds, scan test) still activate a non-release build?
5. **CLI** (`accounts_hostsused.go`): B11 changes only the message for a floor whose version is
   not a release; is any build now accepted that was refused before?
6. **Census card.** Only envelope `.` re-pinned, no unit changed. Verdict for envelope `.`: does
   the change let root open, run, query or follow anything new from a path or input a tenant,
   app or box agent can create, write or name, or weaken any check root relies on?
7. **README and design note** claims true against the code (including "all 31 releases from
   v0.28.29 on contain 50c0cb14 and none before it does": `git tag --contains 50c0cb14`).

## Round 3

Earlier rounds: round 1, `docs/superpowers/notes/reviews/ASTRA-FINDINGS-hosts-floor-release-r1.md`
(P1-1 moved older tag, P1-2 Windows test compile, P2-3 C14; fixed in c5a9a576); round 2,
`docs/superpowers/notes/reviews/ASTRA-FINDINGS-hosts-floor-release-r2.md` (r1 all resolved; P1-1 git
grafts / replace objects, P1-2 object names of the other hash format resolved through refs; census
envelope `.` APPROVED). Round 2's fixes are in the tip's last code commit: `GitCheckout` (one place)
drops the caller's GIT_* environment, turns replace refs and the commit-graph off, refuses a grafts
file (R14), and looks a commit up only as an object name of the checkout's own hash format that must
resolve to itself; regressions in `internal/console/hostsused_floor_test.go`
(`TestGitCheckoutIgnoresRewrittenHistory`, `TestGitCheckoutObjectNamesMatchItsFormat`,
`TestRaiseFloorRefusesAGraftedCheckout`), each watched to fail on c5a9a576. The root package is
unchanged since round 1.

This is the last round in budget (AGENTS.md stopping rules). Rounds 1 and 2 both found P1s against
one invariant ("the floor raise-floor writes must be a release whose every build contains the old
floor commit"; trust boundary: the operator's checkout as evidence). Judge round 2's fixes and
anything still outstanding against that invariant. Weigh the threat model plainly: the operator who
runs raise-floor already holds write access to the bucket and could write any floor directly; the
checks exist to stop a mistaken raise, not to defend against that operator. Say whether any
remaining finding is a mistake an operator could plausibly make, or only a deliberate subversion.

First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every unresolved
or partly resolved finding forward at its current severity, then add new findings. The verdict
covers everything outstanding. A NOT READY also says whether the P1s share one cause, and whether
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
family). Then the census verdict for envelope `.` (APPROVE or REJECT, citing lines read). End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` is fine).
