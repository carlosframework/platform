# Review brief: DPA follow-ups branch, round 1 of 3

Repo carlos/platform, branch `dpa-followups`, commit 35d50b5f3aad81cd627480f1405e09003675d93a.
Under review: the diff `95539056..35d50b5f3aad81cd627480f1405e09003675d93a` (six commits). The implementer's report:
`.superpowers/followups-report.md` in the worktree.
Authorities: spec `docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md` §3 and
the DPA acceptance plan, both on main; AGENTS.md.

The six follow-ups from the slice 1 reviews:
1. fetch errors: context.Canceled gets "cancelled"; the unreachable "invalid url" branch removed (the request is now built from the parsed URL).
2. letterhead logo can be removed (checkbox, deck row DPA-C99, pending Paul's copy approval); upload plus tick refused; replay keeps the tick.
3. a 1 MiB cap on the step-up stash (shared security code in stepup.go).
4. svgFuncsOK drops at most one opening quote before requiring '#'.
5. U+2028/U+2029 dropped in single-line fields.
6. a test for dpaShortDigest's short-input guard.

Check especially: (3) every existing caller of the stash still fits under the cap, and an
oversize form is refused with nothing applied and nothing half-written; (1) building the
request by hand keeps every guarantee the guarded client gave (https only, dial-time refusal,
no redirects, limits, no URL in errors); (2) the remove path through step-up replay, and that
earlier acceptances keep their letterhead; (4) no previously refused bypass is reopened.

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

Findings ranked, each with file:line, failure scenario, fix and fault family. End with
READY, READY AFTER FIXES or NOT READY. Do not edit files, spawn reviewers or run full
suites (targeted `go test ./internal/console -run '<name>' -count=1` is fine).
