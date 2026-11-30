# Fleet operator runbook

Notes for operators of managed fleets. Region HA has its own runbook
(`docs/region-ha-runbook.md`).

## Restarting an agent while the fleet's bucket is failing

When a fleet box stops an instance, it releases the instance's lease
only after its final checkpoint has reached the fleet's data bucket.
If the bucket is failing, the stop stays pending: the process is
already stopped, the box keeps the lease and retries the checkpoint,
and it logs `final checkpoint for <host> failed. keeping its lease
until the checkpoint succeeds`.

If the agent shuts down while any of these are pending, it does not
release those leases and does not wait for the bucket. For each one it
logs an ERROR naming the host, then exits. Each lease then runs out on
its own TTL.

**What this costs:** those hosts are unavailable until their lease TTL
passes. No other box can wake them before then, and that is the point:
a box that takes over must restore from a checkpoint that is known to
be complete.

**What to do:** fix the bucket first. Once the TTL has passed, the next
request wakes each host as usual. Restarting the agent again does not
make it faster.

## Rollback floor for fleet record labels

The release that turned off the relabel worker's automatic first
labelling (release A of fleet record labels, #1008) is the rollback
floor for consoles. Never roll a console back below it: an older
console labels records without their owner's say.

## Lowering a moves or seeds protocol floor on a box

Root keeps its own copy of each floor it armed at
`/opt/carlos/moves-floor.min-release` and
`/opt/carlos/seeds-floor.min-release`, and does not lower those copies when a lower floor is published.
Root refuses any release below its own copy of a floor, so lowering one
means removing root's copy as well as the files in `/data`. To
lower a floor on a box, publish the lower object, then as root delete
`/opt/carlos/moves-floor.min-release`,
`/opt/carlos/seeds-floor.min-release`,
`/data/.moves/floor.json`, `/data/.moves/floor.min-release`,
`/data/.moves/seeds-floor.json` and
`/data/.moves/seeds-floor.min-release`.
The next apply arms the published value.
