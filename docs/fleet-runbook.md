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

## Sign-in gates

A sign-in gate lets only people signed in to the app's account reach
it. These rules keep one working.

**Before gating an app**
- Set a gate when no console release is due. A console restart while a
  gate is switching restarts the wait.
- Update the `carlos` CLI to the release that carries sign-in gates
  (v0.63.0 or later) on every machine that runs `carlos deploy` or
  `carlos canary` for the app. An older CLI reads the console's 409 as
  "gate open", and its deploy watch times out.
- A sign-in app has exactly one instance at `<app>.<sqid>.<apps-domain>`.
  Do not add `carlos route` bindings, DNS overrides or `Backing` to it.

**While a gate is on**
- Do not trash a sign-in app with the headless `carlos apps` command.
  If a trash marker gets written anyway, `carlos apps restore` clears it.
  Turning the gate off also deletes any trash marker the app still has,
  before the app becomes public, so an old marker cannot delete it.
- After changing the apps domain, turn every sign-in gate off and on
  again. Until you do, those apps issue no passes and members are
  refused.

**Bucket and fleet changes**
- After recreating `control/changes.json`, restart the agents or wait
  one backstop rebuild (about 30 minutes). Until then a box may not see
  the app's later writes.
- When you retire a box, remove its edges file
  (`control/edges/<box>.json`). A stale one keeps the box in the floor
  check, and gates cannot be set.

**Downgrading**
- To roll the platform below v0.63.0, the sign-in gate floor, clear
  every sign-in gate first. Boxes below the floor do not enforce them.
