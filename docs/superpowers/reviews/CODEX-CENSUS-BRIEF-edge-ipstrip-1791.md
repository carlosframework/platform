# Census verdict brief: branch edge-ipstrip-1791 (#1791), at 17e3d77

Repo carlos/platform, branch `edge-ipstrip-1791`, tip
17e3d77f1665f9006101e6ccb1317b272e3c45a4. This is not a review round:
the coordinator ruled no fourth round (same basis as #1765). It is the
census verdict AGENTS.md "The census" requires, from the other model
family, scoped to the diff `ed1a807..17e3d77` (the fixes after your
round 3 findings, `docs/superpowers/reviews/CODEX-FINDINGS-edge-ipstrip-1791-R3.md`),
with the rest of the branch as context.

Answer exactly these, citing the lines you read:

1. **R3 P1-1 closed? yes or no.** A request another box delivered (a
   verified hop, a tunnel, a link) must never have CF-Connecting-IP or
   True-Client-IP released to an app, and no leg to another box may carry
   them. See `releaseCDN` in `internal/edge/clientip.go` and
   `tunnelRewrite` in `internal/edge/edge.go`, and the tests in
   `internal/edge/clientip_paths_test.go`.
2. **R3 P1-2 closed? yes or no.** An early refusal of an
   `Expect: 100-continue` upload must reach the client without waiting on
   the body: arrival must not replace the body of net/http's own request.
   See `stripArrivingClaims` and
   `TestClientIPEarlyRefusalOfAnExpectContinueUpload`.
3. **Census verdict, approve or reject, for every unit and envelope** on
   the card `docs/superpowers/notes/census-proposal-edge-ipstrip-1791.md`,
   explicitly including `internal/edge` and `Edge.ServeHTTP`, following
   the card's review paragraph.
4. **Anything new?** Name any new P1 or P2 you find in `ed1a807..17e3d77`,
   or say "none".

The copy gate (`TestEdgeRulesCopyIsApplied`) waits on Paul's copy review
and is out of scope.

Do not edit files, post anywhere, or spawn Anthropic-model reviewers or
subagents. Targeted `go test -run` on one package is fine (leave GOCACHE
unset); do not run full suites.
