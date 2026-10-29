# Review brief: named-unit config delivery (#114) on current main, plus #453 §4.1, round 3 of 3

Repo carlos/platform, branch `named-unit-delivery-114`, commit 0db1966bfe019dc1482684bbb996e724237915b2.
Under review: the diff `origin/main...0db1966bfe019dc1482684bbb996e724237915b2` (main at 9bcbab0f).
Authorities, fixed rulings and deferrals: as in round 1's brief, `docs/superpowers/reviews/CODEX-REVIEW-BRIEF-named-unit-delivery-114.md`, plus Paul's ruling of 2026-10-28 below. It all still binds.

## Fixed: do not re-argue (new this round)

Stopping rule 2 triggered after round 2 (two fault families, each found twice). Paul ruled (amadan discussion #114, last reply; spec §12 on this branch): **a root-owned declaration decides.** Three invariants, each with one decider:
- A: root writes, replaces or removes a carlos drop-in or env file for unit U only when the root-owned `/etc/carlos/named-units.json` names U, host, account and app exactly and the registry row matches; the registry selects, never authorizes; reaping keys on declarations. Decider `declarations.DeclaredBinding` (`internal/appconfig/declarations.go`).
- B: the base file must be a strict subset (empty lines, `#` comments without backslash, `NAME=value` with no backslash or quote in the value; UTF-8, LF only, no CR/NUL, size caps) or delivery is blocked. Decider `baseFileNames` (`baseenv.go`).
- C: one reader for every root read of the base file, the declaration file and the drop-in: no symlink components, O_NOFOLLOW, fstat, regular, owned by root, not group/other writable. Decider `rootRead` (`rootread_unix.go`).
Report only mechanisms that fail these invariants or bypass their deciders. Do not propose a different authority model. Each stamped unit needing a declaration line before delivery starts is intended.

You are an independent reviewer. Read the code and check every claim against it.

## Round 3

Earlier rounds: round 1 `docs/superpowers/reviews/CODEX-FINDINGS-named-unit-delivery-114-r1.md` (NOT READY), round 2 `docs/superpowers/reviews/CODEX-FINDINGS-named-unit-delivery-114-r2.md` (NOT READY), and the census review `docs/superpowers/reviews/CODEX-FINDINGS-census-named-unit-delivery-114.md` (ESCALATED 10; its E1-E3 count as findings here).

First give one line per P1 and P2 from round 2 and per census escalation E1-E3: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding.

What to check:
1. Is every root write, replace, remove, reload and restart on the stamped path gated by `DeclaredBinding` (or `declares` for reaping), with no path where registry data alone moves a byte? Include re-stamps, a declaration naming a unit no route stamps, two routes stamping one unit, a declaration changing between plan and apply in one pass.
2. Is every root read of the three files through `rootRead`, with no TOCTOU between the Lstat walk and the open that an agent-writable directory could exploit? Which directories on the path can the box agent (user carlos) write?
3. Can a base file accepted by `baseFileNames` be read by systemd as assigning a name the guard did not report, or vice versa?
4. Defects the restructure introduced: anything main's release path or the delivery rails relied on that changed; the idle-declared-unit reporting; the store-call witness.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

This is round 3: a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites; targeted `go test ./internal/appconfig/ -run <X>` is fine. Leave GOCACHE unset.
