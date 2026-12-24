# Review brief: branch operator-see (slice 1 of #2120/#2121), round 1 of 3

Repo carlos/platform, branch `operator-abuse-review-cli-2120-2121`, commit a67e2e940bb3c6b5343dbbb4060b32c827e01b94.
Under review: the diff `ff157bb61fb1f983cca00fedac39b6d1933fc08a..a67e2e940bb3c6b5343dbbb4060b32c827e01b94`.
Authorities: `docs/superpowers/specs/2026-12-23-operator-review-and-suspension-design.md`
(sections 4 and 7; approved by Paul 2026-12-23, on this branch) and AGENTS.md on
main. The plan is `docs/superpowers/plans/2026-12-23-operator-see.md`. Slices 2
and 3 of the spec (suspend, flags) are not in this branch.

You are an independent reviewer. Read the documents, then the code they
name, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings (spec section 10): a `moderator` credential that reads
  deployment-wide operator data exists, and no other role reaches its doors.
- All text people read was approved by Paul word for word (copy review,
  2026-12-23). Report only text that is factually wrong about the code.
- The author's rulings: IP literals in activity details are masked as whole
  words; an unknown `who` or `account` filter is refused, unlike the operator
  page; an app's address is left out before its first deploy; custom domains
  aren't shown, because the doors read only the database.

## What to check

1. The gate. Can anyone but a fleet operator, or a live `moderator` credential
   whose minter still owns the ops account, reach the four doors or tell them
   from an unknown door? Try the browser session, other roles, `admin`,
   app-bound and expired rows, a rotated or renamed credential, a minter demoted
   from owner, HEAD and other methods, encoded and trailing-slash paths.
2. The reverse. Can a `moderator` credential reach any other door, page, push,
   forward or proxy path in the console, including places that check a role or
   account without the route table?
3. The mint: only in the ops account, by an owner, bound to no app, 90 days.
   Check the API, the browser form, rotate, and rows altered or restored from an
   older database. Does the change to `CLIPrincipalContext` or rotate alter any
   other role's expiry?
4. Data. Does any answer carry an IP address, token, setting or log? Is every
   customer-chosen string under `untrusted`, and is any field outside it
   customer-chosen? Can `maskIPs` be slipped past?
5. The queries in `opstore.go`: correct on deleted, renamed and re-created apps
   and accounts; bounded; paging never skips a row; LIKE escaping.
6. The CLI: no customer text reaches the terminal unescaped, including errors
   and the next-page command, which must be safe to paste. `parseSince` bounds.
   An older console, a direct-mode CLI, an oversized answer.
7. Tests that would pass with the behaviour broken.
8. The root-read census: read
   `docs/superpowers/notes/census-proposal-operator-see.md` and AGENTS.md, "The
   census". Give a verdict, APPROVE or REJECT, for each re-pinned envelope (`.`
   and `internal/svcrole`), citing the lines you read.
9. The record-write census overlay, `internal/provision/operator_see_census_test.go`:
   is its claim that no record write is added true?

This repository is public. Report any real customer address, account, detection
rule or threshold in the diff as a P1.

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
