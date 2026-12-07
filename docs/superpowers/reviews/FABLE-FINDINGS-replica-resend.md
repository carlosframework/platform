# Fable 5.2 findings: replica-resend round 1 (commit 50491b517)

Verdict: NOT READY.

- P1-1: branch 376 commits behind origin/main; conflicts in replicaproxy.go,
  tunnel.go and the census chain. Rebase or merge, re-run TestReplica,
  re-pin the census card, re-read the resolved diff. (review/merge integrity)
- P2-1: no test pins "headers arrive during the ping, then the ping fails";
  deleting the headersDone re-check passed every test. (a cancel after
  headers must never damage a response)
- P3-1: a failed ping does not eject the copy; until pingLoop reaps the
  tunnel (up to 10 s) each GET routed there waits ~5 s.
- P3-2: liveness is checked once per attempt; a hole that opens after the
  3 s check is left to pingLoop.
- P3-3: x/net leaves a timed-out ping's writer parked until the connection
  closes; bounded by pingLoop.
- P3-4: new tests add ~9.5 s of real waiting; overridable timeouts would
  cut time and flake risk.
- Noted, not a finding: a copy whose box answers pings while the app is
  hung now holds a GET until the client gives up.
