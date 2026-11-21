# Review brief: whole branch, path routes across boxes (#186), round 4 (authorised by Paul, 2026-11-21)

Repo carlos/platform, branch `path-routes-across-boxes`, commit fb946e10e0c0e936e8d2c03359721af5d69933ee.
Earlier rounds: `docs/superpowers/reviews/ASTRA-FINDINGS-path-routes-across-boxes-branch-R1.md`, `-R2.md`, `-R3.md`.
Census reviews: `...-census.md`, `-census-R2.md`, `-census-R3.md` (all READY).

After round 3 (4 P1s, all "front admission must survive path selection": the import refusal could
not be made reliable across boxes), Paul ruled (2026-11-21): a hub front's import gate covers its
own route and its same-box prefixes only, as on main; tenant prefixes on other boxes keep serving
during the front's import. The import-refusal work and the import-gated PathFront exclusion were
reverted. Spec §7.6 (rev 5.5) records it. That ruling is fixed: report a mechanism that fails to
implement it, not the ruling.

This round is short and scoped: the cut is 11e88490..fb946e10e0c0e936e8d2c03359721af5d69933ee; packaged diff:
/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/.superpowers/sdd/2026-11-19-path-routes-across-boxes/review-11e88490..fb946e10.diff; implementer report: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/.superpowers/sdd/2026-11-19-path-routes-across-boxes/import-cut-report.md.

Check:
1. Round 3's four P1s: each one is either removed by the ruling (it only existed because of the
   refusal design) or still applies; say which.
2. The revert is clean: console import and paths doors equal their pre-79ac6ab7 state; no orphaned
   code, tests or census layers; PathFront/PathTarget/PathEligibilityCases equal their pre-75d18c81
   state; the HA (6d692fef) and upgrade-trigger (ea5800d5) fixes intact.
3. The new tests assert the ruling on all three boxes and after commit.
4. Census: give a verdict for the three restored units in internal/registry/pathroute.go and any
   unit or envelope the cut changed (the overlay was refreshed).
5. The implementer's note: a request spelled `/x/../<prefix>/...` gets a 404 for a cross-box prefix
   on every box (also before the cut). Is that the 09-02 two-spelling rule working as designed (the
   cleaned spelling selects the target, the raw path is proxied unchanged), or a defect?

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish.

## Output
One line per round 3 P1; census verdicts per unit; findings ranked P1, P2, P3 (file:line, failure
scenario, fix, fault family). End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the full test suites. Leave
GOCACHE unset.
