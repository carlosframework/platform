# Review brief: census for branch `console-addr-from-install`, round 2 of 3 (the fix diff)

Repo carlos/platform, branch `console-addr-from-install`, commit e95d9a7d1ffabc521c8e8fa906e4aeade978b08b.
Under review: the diff `d477bee8492a40222553a6b22abd552db6ee1bed..e95d9a7d1ffabc521c8e8fa906e4aeade978b08b` (the
whole-branch review's fixes and a code-health refactor), against the
re-proposed card `docs/superpowers/notes/census-proposal-console-addr-from-install.md`
and overlay `internal/provision/testdata/plan14-root-reads-console-addr-from-install.tsv`.
Round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-hub-console-socket-census.md`)
approved every unit and envelope at d477bee8. AGENTS.md's stopping rules:
the census still checks the diff a review's fixes produce.

You are the census reviewer (other model family than the author). Read
the fix diff and say, for every unit and envelope it touches, approve or
reject, citing lines. Reject only for AGENTS.md's census reasons: root
opens, runs, queries or follows something new from a path or input a
tenant, app or box agent controls; a weakened check root relies on; a
wrong disposition; a moved unit; or a diff that cannot settle it.

What changed: `internal/host/consolefleet.go` (run persists before
clearing the reload marker; a failed record write removes the old record
or sets the marker; a `removeStatus` seam on the same fixed store; a
`publishReplicaSources` helper), `internal/host/agent.go` (`runAgent`
calls that helper instead of two lines), `internal/caps/converge.go`
(`RuntimeDirClaimant` matches each name in a list), `internal/edge/replicaconsole.go`
(log reason reset), `cmd/console` (out of census scope), tests.

Severity: P1 blocks merge; P2 fixed without another round; P3 follow-up.
End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.
Do not edit files, spawn reviewers, or run full suites.
