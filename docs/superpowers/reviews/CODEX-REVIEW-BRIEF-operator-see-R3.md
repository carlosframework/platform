# Review brief: branch operator-see (slice 1 of #2120/#2121), round 3 of 3

Repo carlos/platform, branch `operator-abuse-review-cli-2120-2121`, commit 90d11b943a4572a90ce80a6d4faef7f94fff4258.
Under review: the diff `650c050f9f62db87a4b7aad6dfe1e0702d4fbd69..90d11b943a4572a90ce80a6d4faef7f94fff4258`.
New since round 2: `d616723333cf89b2d5500184b49efadbdacbe795..90d11b943a4572a90ce80a6d4faef7f94fff4258`, less the
merge of main.
Authorities, as before: the design (sections 4 and 7) and AGENTS.md.

You are an independent reviewer of this change before it merges. The authors own
this code and ask for the review. It is source reading only: nothing needs to be
run against a live system, and no exploit is wanted.

## Fixed: do not re-argue

- Everything the round 1 and round 2 briefs list as fixed.
- User-facing words are Paul's, approved as they stand.
- Activity details are an allow-list (`operatorDetailActions`). An action that is
  not on it returns no detail, and the CLI prints the action name.
- P2.7's second half, a lower id bound inside each feed query, is declined:
  cancellation now ends the query, and the web Activity page walks the same rows
  for the same filter.

## What to check

1. Round 2's fixes: P1.3 (the allow-list: does any listed action's detail carry a
   setting value, address, token or log line?), P2.1, P2.6 (total and page from
   one read), P2.7 (cancellation).
2. A4 again, at this tip: no answer carries an IP address, token, setting or log
   line, and every customer-chosen value is under `untrusted`. HOLDS or DOES NOT
   HOLD, with the lines that settle it.
3. P2.3's fix: a moderator's reach and expiry in `services create`, `ls` and
   `rotate`, the services API, the settings page and the activity entry. A
   credential that never ends must not show an end, and an older console that
   sends no `expires` must not break the CLI.
4. The root-read census: APPROVE or REJECT for `.` and `internal/svcrole` at this
   tip. The root package changed since round 2 in `operator.go`, `services.go` and
   `apimode.go`.

5. The merge of main (the tip commit): main added its own operator lookup,
   `carlos accounts find` over `GET /api/cli/ops/people/{address}`, for a person
   only. Check that it and this branch's doors keep their own rules, and that the
   moderator credential does not reach it.

## Round 3

Earlier rounds: `CODEX-FINDINGS-operator-see-R1.md`,
`CODEX-FINDINGS-operator-see-R2.md`.

First give one line per P1 and P2 from round 2, and P2.3 from round 1: resolved,
partly, or not. Carry every unresolved or partly resolved finding forward at its
current severity, then add new findings. The verdict covers everything
outstanding.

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
