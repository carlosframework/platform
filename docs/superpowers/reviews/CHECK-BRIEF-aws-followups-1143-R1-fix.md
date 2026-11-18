# Scoped check: aws-followups-1143, after round 1 (not a review round)

Repo carlos/platform, branch `aws-followups-1143` (tip in the prompt).
Round 1 (`docs/superpowers/reviews/FINDINGS-aws-followups-1143-R1.md`)
ended READY AFTER FIXES with three P2s. The fix is commit e140ec55, census
6ed4d208. AGENTS.md rule 1: no new round; production storage, root
behaviour and the census are checked. Scope: `git show e140ec55` and the
card `docs/superpowers/notes/census-proposal-aws-followups-1143.md`.

Check:
1. Each round-1 P2: resolved, partly, not.
2. Container credentials bounded through EndpointCredentialOptions (only
   when the client is rootaws's own; caller hooks still win). Login-session
   credentials refused at load with errLoginSession. Does refusing
   login-session break any real platform path (who uses it)?
3. **Root read change:** host-env without --group now always loads through
   rootaws.LoadDefaultConfig, so as root it gains rootaws's
   /etc/carlos/credentials fallback (as the --group path already had).
   As census reviewer: does root now read a file or credential it did
   not before, and can a tenant, app or box agent write or name it? The
   card lists internal/hostenv as envelope-only; judge whether that is
   right or a unit claim is owed.
4. hostfence OpenRootFenceStore: literal config carries the bounded
   client; credential selection, mode checks, receipt check unchanged?
5. Test isolation: loopback-only dialer, no proxy, ignore-endpoints off.
   Any remaining route to real AWS? The test-only withoutWriterTo
   middleware: does it hide a production problem a test should catch?
6. Census verdicts: OpenRootFenceStore and the three envelopes.

Answer each: OK, or a finding with file:line, failure scenario and fix,
marked P1 or P2. End with exactly one line: CHECK PASSED, or CHECK FAILED
with the P1s. Do not edit files, spawn reviewers or run full suites.
