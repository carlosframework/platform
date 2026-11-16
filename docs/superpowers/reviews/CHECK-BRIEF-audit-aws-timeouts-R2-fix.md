# Scoped check: audit-aws-timeouts, after round 2 (not a review round)

Repo carlos/platform, branch `audit-aws-timeouts`, commit 0f6a4993ef058677b4cedf9ba0d332f94b500cb0.

Round 2 (`docs/superpowers/reviews/FINDINGS-audit-aws-timeouts-R2.md`)
ended READY AFTER FIXES with three P2s in one fault family (root-worker
liveness). Stopping rule 2 applied; Paul chose central enforcement. The
fix is commit b409dee1 (then 55fdf6a2 merges main, 0f6a4993 re-proposes
the census). AGENTS.md "Stopping rules" rule 1: the review does not
reopen, but two checks apply to the fix's diff: the census, and review of
the newly changed production-storage behaviour. This is that check.

Scope: `git show b409dee1` and the census card
`docs/superpowers/notes/census-proposal-audit-aws-timeouts.md`. Nothing
else.

Check:
1. Do the three round-2 P2s close? (a) a non-legacy AWS_DEFAULTS_MODE
   keeps the body bound; (b) the bounded transport never speaks HTTP/2,
   including ALPN; (c) a 307/308 redirect body drain is bounded.
2. Does the fix break anything the bound clients did before: AWS_CA_BUNDLE,
   s3compat endpoints, IMDS/STS/SSO credential loading, caller-supplied
   WithHTTPClient (the implementer restored "a caller's own client wins";
   the guard test keeps such overrides out of root-binary production
   code), the SDK's redirect policy, connection reuse?
3. The guard test `TestAWSClientsAreBounded` and its allowlist: does it
   actually catch an unbounded client in the root binary's graph, and is
   each allowlist entry justified?
4. Census: a verdict for every unit and envelope on the card at this tip.

Answer each item: OK, or a finding with file:line, failure scenario and
fix, marked P1 (unsafe or broken) or P2. End with exactly one line:
CHECK PASSED, or CHECK FAILED with the P1s. Do not edit files, do not
spawn reviewers or agents, do not run full test suites.
