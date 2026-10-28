# Census brief: cert-warm-propagation-443, envelope re-pin after merging main

Repo carlos/platform, branch `cert-warm-propagation-443`, commit named in the
reviewer's prompt. This is a CENSUS verdict only, not a code review round:
the code review is closed (rounds 1-3, `CODEX-REVIEW-cert-warm-443-R{1,2,3}.md`),
and Paul ruled on #443 to merge as it stands, with the round-3 P1 filed as #456.
Do not report code findings.

Why: Astra approved the `internal/edge` envelope at 212be158 (pin
`f89991c6…`). Merging main 9665606d (#434, edge roll blip, which changed
`internal/edge/edge.go` and carries its own approved overlay
`plan14-root-reads-edge-roll-blip.tsv`) moved the package's combined digest,
so `census-propose` re-pinned it to `68445819…` in
`internal/provision/testdata/plan14-root-reads-cert-warm-propagation-443.tsv`,
chained last after `plan14-root-reads-edge-roll-blip.tsv`. This branch's own
`internal/edge` diff against main is unchanged since 212be158:
`git diff origin/main...HEAD -- internal/edge` (certsettle.go, certsettle_test.go,
certsync.go, certwarm.go).

Check, per AGENTS.md "Getting a change approved": read every changed function
in this branch's `internal/edge` diff against current main and what it
reaches. Does it let root open, run, query or follow anything it did not
before from a path or input a tenant, an app or a box agent can create, write
or name, or weaken a check root relies on? Confirm the overlay is chained last
and that `card docs/superpowers/notes/census-proposal-cert-warm-propagation-443.md`
matches. Answer APPROVE or REJECT for the `internal/edge` envelope, citing the
lines you read. Do not edit files.
