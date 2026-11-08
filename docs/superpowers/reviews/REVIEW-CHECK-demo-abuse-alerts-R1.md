# Demo abuse alerts: round 1 fix check

Review history: Opus round 1 reviewed `9622c65a..5c9fb44b` and found no P1,
two P2, verdict READY AFTER FIXES. See REVIEW-FINDINGS-demo-abuse-alerts-R1.md.
The full review is closed under AGENTS.md. This is the required check of the
new storage/mail behaviour in its fixes, within round 1, not a new full review.

Repo carlos/platform, branch demo-abuse-alerts. The launch prompt supplies the
exact tip. Check only `5c9fb44b..tip` in these files:

- internal/console/demo_alerts.go and demo_alerts_test.go
- internal/console/consolemail.go
- internal/console/alertengine_pass.go
- internal/console/store_gate.go

The fixed task and authorities are in REVIEW-BRIEF-demo-abuse-alerts-R1.md.
No previous P1; no findings declined. P3 suggestions remain follow-ups in the
findings file. Do not reopen those or review the whole branch again.

## Fixes to check

1. P2.1, fleet liveness: the existing loop finishes its fleet pass and heartbeat
   before demo delivery. A demo pass has a 60s deadline and stops on the first
   transport timeout. Demo errors are logged separately; they no longer mark
   the fleet job failed. The isolated signals still require no S3 reads.
2. P2.2, report completeness: b9f4b53a replaces timestamp-only delivery progress
   with a per-recipient JSON snapshot of observed report IDs. Check the schema,
   bound (existing report queue max 2,000), exact snapshot committed only after
   successful delivery, late commits, empty-day pruning and first-digest window.
   The new table does not exist on main; this branch has never been deployed.
3. Mail cache correction from b9f4b53a: a later readiness check returning a
   non-verified status clears the startup cached config set. Existing Send
   semantics remain intact and SendReady still makes no control-store reads.
4. The only SQL gate change is the NonApp description of the digest receipt;
   report IDs confer no app mutation authority.

Read code only. Do not run tests: the author has run the focused tests, and the
longer demo/alert selection is already running. The prior review's broad SQL
probe command hit the default timeout; do not repeat it. No edits, commits,
subagents, AWS, other checkouts or HANDOFF. Scratch only under the task scratch
path if needed; report any file you create so the parent can remove it.

Use the original severity definitions. State resolved/partial/not resolved for
P2.1 and P2.2, then any concrete regression introduced by these fixes, with
file:line evidence and its fault family. End with READY, READY AFTER FIXES or
NOT READY. A missing P1 closes review; P2 fixes do not reopen it. The total
budget remains at most three rounds and two rounds per fault family.
