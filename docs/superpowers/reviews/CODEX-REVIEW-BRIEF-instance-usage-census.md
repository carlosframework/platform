# Review brief: instance usage census card, round 1 of 3

Repo carlos/platform, branch `instance-usage`, commit c5cdec97c5c405f03bc975d7c4367d53f3f8b62b.
Under review: the census card
`docs/superpowers/notes/census-proposal-instance-usage.md`, its overlay
`internal/provision/testdata/plan14-root-reads-instance-usage.tsv` and
chain line, the record-write inventory
`internal/provision/instance_usage_census_test.go`, and the branch's
diff against main on the amadan.net remote:
`git diff origin/main...HEAD`.
Authorities: AGENTS.md "The census: the reviewer decides" (the reject
rule is there, verbatim); `docs/superpowers/specs/2026-11-29-instance-usage-design.md`
§12 "Census (R2-7)" (merged on main as 96731431a).

You are the independent census reviewer (Paul, #280, 2026-10-26: the
reviewer decides every class; nothing escalates). Give a verdict,
APPROVE or REJECT, for every unit and every re-pinned envelope on the
card, citing the lines you read.

Reject, as a finding the author fixes, if the change lets root open, run,
query or follow anything it did not before from a path or input a
tenant, an app or a box agent can create, write or name; if it weakens a
check, refusal, validation, argument or environment root relies on; if a
new disposition is wrong for the unit's reads; if a removed unit moved
rather than went (the card says two were moved verbatim: confirm the
bodies are identical); or if the diff cannot settle any of these.
Otherwise approve.

Known: `usage_cmd.go` printUsage and type usageAnswer are flagged as new
readers because the scanner matched a struct field named ReadAt; say
whether you agree they read no file.

## Severity and output

For each unit and envelope: APPROVE or REJECT with the evidence. Then
findings ranked P1 (a REJECT), P2, P3, each with its fault family. End
with exactly one verdict: **READY** (every unit approved), **READY AFTER
FIXES** (no reject; listed P2s), or **NOT READY** (rejects listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
