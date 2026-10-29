# Review brief: named-unit config delivery (#114) on current main, plus #453 §4.1, round 2 of 3

Repo carlos/platform, branch `named-unit-delivery-114`, commit 6748f4b816d890504de98697665c62602fedeac8.
Under review: the diff `origin/main...6748f4b8` (main at 9bcbab0f).
Authorities, fixed rulings and deferrals: exactly as in round 1's brief, `docs/superpowers/reviews/CODEX-REVIEW-BRIEF-named-unit-delivery-114.md`. Read its "Fixed: do not re-argue" section; it still binds.

You are an independent reviewer. Read the code and check every claim against it.

## Round 2

Earlier rounds: round 1, `docs/superpowers/reviews/CODEX-FINDINGS-named-unit-delivery-114-r1.md` (NOT READY: three P1, four P2).

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding, earlier rounds included.

The fixes, by commit: f3118c6a (P1-1 unit binding via `UnitOps.Bind` = the release pass's `proofBindingSource.resolve`; P1-2 carriage returns refused at render for stamped routes, systemd-grammar name parser `envFileNamesFrom`), 6e69c2fe (P2-4 to P2-7), 96956417 and 6748f4b8 (census overlay; the census verdict is a separate review and NOT yours here).

Hunt specifically for defects these fixes INTRODUCED, since a fix round reliably adds some:
1. `Bind`: can the evidence `resolve` accepts (instance record, guard marker, `/etc/carlos/named-units.json`) be written or influenced by the box agent, an app credential or a tenant? Does a nil or erroring `Bind` refuse everywhere it should, including the reap path and re-stamps? Does sharing `resolve` change anything for the release pass itself?
2. `envFileNamesFrom` against systemd's real grammar (`src/basic/env-file.c`): any input where the guard and systemd disagree about which names a file assigns, in either direction (a missed name is a bypass; an invented name is a false block). Include `export` prefixes, whitespace around `=`, a trailing backslash at EOF, NUL, invalid UTF-8, and very long lines.
3. Is the `\r` refusal applied on every path that writes a stamped unit's env file, including instance overlays and owned environments?
4. The notice reclassification (P2-4/5/6): does any eligibility set still disagree with delivery?
5. Request budget: the builder reports the hourly floor sweep now lists one prefix per app with a stamped route plus a Get per present overlay, the same cost unit-backed apps already pay, and that the triggered pass still rides the change index. Verify; P2 if a pass with nothing changed reads more than main's equivalent for the same routes.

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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites; targeted `go test ./internal/appconfig/ -run <X>` is fine. Leave GOCACHE unset.
