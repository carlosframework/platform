# Review brief: census approval, branch remote-instance-metrics (after merging main's C2)

Repo carlos/platform, branch `remote-instance-metrics`, commit named in the
reviewer's prompt. This is the census check AGENTS.md ("The census: the
reviewer decides") requires, not another review round of the branch:
the branch review ended at round 2, READY
(`docs/superpowers/reviews/CODEX-FINDINGS-remote-instance-metrics-branch-r1.md`, `-r2.md`).

The branch merged origin/main's census re-base (C2) and re-ran
`make census-propose NAME=remote-instance-metrics`. The card is
`docs/superpowers/notes/census-proposal-remote-instance-metrics.md`.
Rounds 1 and 2 of the branch review already approved, under the old rules,
every changed unit and envelope that remains on the card; their code is
unchanged by the merge (check: `git diff 887822573655f294e0a5eccad8c94798cdb0ea5a <commit> -- internal/activator internal/cgroup internal/host internal/metrics`
should show only main's own changes, if any).

Give a verdict, approve or reject with a finding, for:

1. each of the four `new` units on the card (`Service.Tenancies`,
   `Service.putEntryLocked`, `metricsOwners`, `metrics.Vouched`). Under
   C2 the reviewer decides `new` units; nothing goes to Paul;
2. each changed unit and re-pinned envelope on the card, confirming it
   matches what rounds 1 and 2 approved, or reviewing it if it does not.

Reject only with a concrete finding: root opening, running, querying or
following something new from a path or input a tenant, an app or a box
agent can create, write or name; or a weakened check, refusal,
validation, argument or environment the basis relies on. Cite lines.
End with APPROVE (all) or REJECT (listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
