# Review findings: mail submission follow-ups

Branch `feat/mail-submission-followups`. The findings are as the coordinator relayed them.

## Census (root-read), Astra (codex/gpt-6-astra, high)

- **Round 1, at 99c49f86a** (diff c855db56d..99c49f86a): READY.
  - `deploy.go` `runDeploy`: APPROVE. It keeps legacy/accepted-legacy.
  - Envelope `.`: APPROVE.
  - No P1 or P2.
  - P3: the comments in ship_mail.go:24 and canary.go:521, and the claim, overstated the ordering ("before the first read"), because git reads run earlier. Fixed in 2a591b348: they now say "before the console is asked anything".
- **Scoped check of the fix diff, at df0785194**: CHECK PASSED.
  - `runDeploy`: APPROVE.
  - Envelope `.`: APPROVE.
  - No P1 or P2.
  - P3: the claim credited the branch-name git read to runDeploy, but that read is canary's. Fixed: the claim now says "the git reads for the version and the dirty-tree check run earlier". The fix changes only the claim text and the card; no code changed.

## Branch review, Opus (round 1, at 99c49f86a): READY

No P1 or P2. Three P3s:

1. Commit the comment rewording. Done.
2. canary's usage text, the docs and the promote comment said "promotion into a canary is never refused". That contradicts judgeServing once email submission is on. Fixed in 2a591b348 with copy MSF-C6 and MSF-C7, applied verbatim from Luna round 2.
3. Optional: a zero-arg `--mail` case in deploy_mail_test.go. Not added. `sess.shipMail` is set before the zero-arg branch, so the path does not depend on how the artifact is chosen. This stays on the follow-up list.
