# Census delta for round 3 (since the round-2 approved proposal 709ba857)

CI fixes (ad766ec9, 7766bfb2, 5f90012f) and the merge of origin/main (40f43c6b), re-proposed at f3611453:

- internal/host/agent.go haRecordFacts — CI fix: the HA wake's record read goes through the box's judge (judgedRecord); claims off, an ended lifetime reads as not found (fails closed).
- internal/host/claimcensus.go claimUnitCensus — NEW row, root-run: accepts the two retired join unit files and the one exact multi-user.target.wants/carlos-system-join.path link (from retiredUnitLinks in retiredunits.go); any other link target is still refused.
- internal/host/agent.go runAgent — passes boxJudge; merge carries main's edge-asset-cache-3 ruling.
- internal/host/edgesfile.go edgesFileWriteClaims — merge: our claim-free addrs AddressSource plus main's assets.active()/pub; no edgesClaims/hostclaim.
- internal/activator/activator.go Service.sweepOnce and type Service — merge only (main's remote-instance-metrics ruling); our approved change unchanged.
- Envelopes re-pinned: ., internal/activator, internal/host.
