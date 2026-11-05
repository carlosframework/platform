# Review findings: agent-start-demo-log-skip, round 1 (Opus)

Diff ddbc0297..3f542e3b. Verdict: **READY** (no P1, no P2).

Checked: demoUnrecorded keeps 7d0f26cb's analytics behaviour and guards
every request-record, trip and edge-error call site; the shipper drops key
on k.App and the tmp-demo- prefix is reserved for every account;
demoStrayPath at all three console sites; admission still refuses real
orphans; the first-label tombstone match is exact. Three console tests
that bind unix sockets could not run in the reviewer's sandbox (env, not
the diff); CI covers them.

P3s:
1. purgedDemoApp's substr() match cannot use the tombstone index and runs
   per stray key. Left: the table is small today; follow-up.
2. logship/errship KnownApps still listed demo apps for the hourly prune.
   FIXED in the follow-up commit (demo apps left off the worklist, tested).
3. demoUnrecorded lost its doc comment. FIXED.
