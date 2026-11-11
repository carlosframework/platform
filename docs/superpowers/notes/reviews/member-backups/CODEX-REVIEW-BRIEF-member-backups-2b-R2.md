# Review brief, round 2: §2b, Download a copy (spec rev 6)

Spec: `docs/superpowers/specs/2026-11-11-member-backups-design.md` rev 6,
section §2b only (and the §2 layout bullet it relies on). The rest of the
spec passed three rounds; don't re-review it.

Check §2b against the code, verifying every citation you rely on:
1. Security: who can start a job and fetch the zip; presigned URL scope,
   lifetime and leakage (logs, referrers, email); cross-account or
   cross-app access; the zip's place in the region bucket and its IAM;
   CSRF; the console never holding a restored database.
2. Correctness of reuse: can the `dbreads` restore path (identity
   bracket, sandboxed worker, caps) produce a file into the bucket
   instead of streaming to a CLI? What has to change? Cross-region jobs.
3. Lifecycle: job state storage, one job per instance, failures,
   expiry, the 24-hour delete (lifecycle on a prefix: is it there or
   must it be added, on AWS and on MinIO?).
4. Provider neutrality and request cost.
5. Anything to refuse up front instead of handling.

Output: numbered findings (P1 blocks, P2 must fix before plan, P3 worth
fixing) with section, code evidence file:line, concrete fix; then one
line: READY, READY AFTER FIXES, or NOT READY. One round only. Prefer
cuts and refusals. Do not spawn other models or reviewers.

Round 2: first a disposition table for round 1's findings 1-7
(`CODEX-FINDINGS-member-backups-2b.md`): FIXED, PARTLY (what's missing)
or NOT FIXED. Then only new findings in rev 6's §2b. Round 2 of at most
three.
