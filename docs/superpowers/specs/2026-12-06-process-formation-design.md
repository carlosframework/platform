# Process sizes: a capped worker in its own slice, inside each copy

Rev 10, 2026-12-07. Discussion: carlos/platform #1743.

Rev 10 corrects what plan review round 3 showed wrong
(`*-FINDINGS-process-sizes-plan-R3.md`): the first-use obligation (§6.8),
a total publication matrix with conditional writes and one meaning of
published (§6.2), the audit row inside the transaction (§6.2), sized
creates and the app lock (§6.1), and the guard's consumer list (§6.5).

Rev 9 applies Paul's ruling 7 (§5), made after plan review round 2
(`*-FINDINGS-process-sizes-plan-R2.md`) triggered stopping rule 2 in two
fault families: the console floor is permanent (§6.8), publication
evidence has one transition table (§6.2), and the enumeration guard has
one classification (§6.5). It also corrects the door's lock order and the
single-box create (§6.1).

Rev 8 corrects what plan review round 1 showed wrong here
(`*-FINDINGS-process-sizes-plan-R1.md`): unlabelled records and a joining
box (§6.1), one requirement predicate (§6.1), the write's transaction and
what a drop is compared against (§6.2), awake copies (§6.2), the strict
egress read-back and the canonical sibling name (§6.3, §6.5), teardown
(§6.6), the list and status surfaces (§6.7), the console floor (§6.8), and
the plain case's wording (§9). No ruling of §5 changes.

Rev 7 applies the rev 6 review cycle (`*-FINDINGS-process-formation-R5.md`:
Astra 2 P1, Fable READY AFTER FIXES) under Paul's ruling 6 (§5): fix the
P1s and P2s and go straight to the plan, whose review checks these fixes.

History: revs 1-4 (separate copies per type) took three review rounds and
were cut (§5). Rev 5 (one composite slice per copy) failed its review cycle
because an overlap at the first user's sizes needs 34 GiB in one slice
against a 28 GiB budget (`*-FINDINGS-process-formation-R4.md`). Rev 6 is
Paul's C' (§5 ruling 5): **each capped worker runs in its own sibling slice**,
the two-app cgroup shape inside one app.

Related: #1717 (fleet size lag, its own design), #1720, #1732. Builds on the
sizes spec (`2026-10-21-instance-sizes-and-egress-design.md`) and the rootfs
apps spec (`2026-10-24-rootfs-apps-design.md`).

## 1. Intent

Each copy of a rootfs app runs web and every worker in one slice whose
memory limit is the app's size. Workers have no limit of their own, so a
Sidekiq spike can take web's memory and get web OOM-killed. To size Sidekiq
separately a deployment runs a second app from the same image with a stub
web, and keeps two apps in step by hand.

This design gives a named worker type **its own slice in each copy, at its
own size**. Web's slice is exactly today's. A Sidekiq spike OOMs Sidekiq,
never web, and one app replaces two.

The first user: a Rails app on an owned fleet of 32 GiB boxes, three copies,
web at `12g`, Sidekiq at `8g` or `12g` (its choice; §6.1), today run as two
apps. Neutral names in everything this produces (`shop`).

## 2. Goals

1. `carlos apps set shop --process sidekiq --size 12g` (operator-only).
2. In every copy, that worker runs in its own slice at that size; web's
   slice, its size and its deploy overlap are unchanged.
3. The worker's slice carries every isolation property the copy's slice
   carries (§6.4), and every check that asks "is anything of this copy still
   running?" sees it (§6.5).
4. `apps show`, `status --layout`, `status --instances` and `instances list`
   show each capped worker's size and use.
5. With no process size set, everything is byte-identical to today.
6. A process size dropped by an older console is visible (§6.7).

## 3. Non-goals

- Separate copies or placement per type; every copy still runs web and every
  worker (stateless replicas §5.5 stands).
- Non-rootfs apps; shared regions and platform boxes (owned fleets only).
- Process sizes under host claims or gVisor: workers do not run there today
  (`ErrClaimIsolationUnavailable`, `activator/rolelaunch.go:15`; rootfs
  start refuses gVisor). The door refuses both.
- Live memory changes (the sizes spec's ruling 12). #1717, #1720, #1732.
- A new size row: process sizes use the existing fleet sizes (`4g` and up).

## 4. Anti-goals

- A worker slice more open than the copy's slice (egress, or any other
  property), or more closed than it (a worker that cannot reach the Redis
  its web can).
- A copy reported empty, retired, moved or released while a capped worker
  still runs.
- The egress sweep resetting a worker slice's allow or restarting its
  workers.
- A silent fall back to the shared shape.
- New per-box or per-copy bucket polling.

## 5. What Paul decided

1. A CLI and console setting only. 2. Owned fleets only.
3. 2026-12-06 "Go with R": #1717 split out; approach C; one review cycle.
4. Rev 5's composite slice did not survive that cycle.
5. 2026-12-06 "happy with both recommendations": **C'**: each capped worker in
   its own sibling slice, with an explicit slice-property parity table and a
   comparison test; the console keeps the wanted sizes in its own table,
   re-asserts them, and status flags a drop by an older console; no new
   `10g` row. Review cycle on rev 6.
6. 2026-12-06, after the rev 6 cycle: fix its 2 P1s and 7 P2s in rev 7 and go
   straight to the plan (the plan review checks the fixes); the door **warns**
   with the committed figure when a copy's caps exceed a box during a web
   overlap, it does not refuse.
7. 2026-12-07, after plan review round 2 (stopping rule 2):
   - **The console floor is a permanent first-use floor,** like the
     store-writers floor: create-only, never deleted, written only after a
     successful set. Once a deployment has set a process size it can never
     again run a console below `ProcessSizesFloor`; the door says so at
     first use and the docs say so.
   - **Publication evidence: one transition table, enforced in one place,**
     consumed by the door, the re-sign and the GET (§6.2).
   - **Enumeration guard: one classification, enforced in one place,**
     checked against the real production sites (§6.5).

## 6. How it works

### 6.1 The setting

`carlos apps set <app> --process <type> --size <size>`; `--size ""` clears.

- `<type>` must be a worker of the serving release (not `web`, `release`,
  `console`) **when setting**. Clearing works for any stored type, declared
  or not, so a removed worker's entry can always be cleared.
- `<size>` is a fleet size (`4g` and up); shared sizes are refused.
- Refusals (Luna copy review): not rootfs; not on an owned fleet; a box of
  the fleet under claims or gVisor; type not a declared worker; `web`; a
  shared size; a size that does not fit one box (`sizeFits`); the fleet or
  console below the floor (§6.8); **an instance record of the app that is
  neither labelled to a box nor assigned as copies**. Provisioning lets
  every box of a fleet, a newly joined one included, take an unlabelled,
  unassigned record (`internal/provision/reconcile.go:583`) with no console
  gate, so a process size requires that no such record exists, and a create
  for an app with a process size must be labelled or assigned. The rule
  covers process-capable records only (a `static` record has no processes
  and can never be labelled). Automatic labelling at create applies only to
  fleets with two or more active boxes (`internal/console/fleetcreate.go:65`),
  so on a fleet with fewer, a sized app's new record is labelled to the one
  box, after that box passes the destination gate, by the ordinary create
  labeller (so the box is marked, the label time stamped, and the movable,
  sidecar and label-floor checks run). The instance create and
  `lifetimes_create.go:91` do this. **Seed and import creates are refused
  for an app with a process size**: those doors leave their record
  unlabelled on purpose (`apiinstances.go:2540-2549`). The refusal for an
  unlabelled record names `carlos instances label`.
- **Lock order:** the door takes the app lock, then the app's policy lock,
  then the fleet lock (`fleets.go:1108`; `apipolicy.go:516`, `:550`), and
  holds them through its identity recheck and its publication. A create
  holds the app lock, so a create and the door never both decide on each
  other's old state.
- **The door never adopts a bucket record** (Paul, 2026-12-08, F3). It
  reads its base without committing. While the bucket holds a verified
  record the database has not adopted (a database restored from backup,
  or another console's publication seen by a new writer holding), it
  refuses with PZ-59 (409, "run the same command again") on every branch,
  the idempotent retry and the `owed` republish included, and records
  nothing durable. The next re-sign adopts the record, and the same
  command then succeeds: the refusal adds the app to the pass's in-memory
  candidates (`policyDiscovered`), so a record that appeared after the
  pass last listed the bucket is still adopted, without another listing
  (Paul, 2026-12-08, A; Review D R3 P1). **Once the door returns PZ-59, a
  later pass adopts the revision the bucket then holds without another
  request** (Paul, 2026-12-08, B; Review C/D R4): a pass already working
  on the app cannot take the refusal's entry away (§6.2, the pass's work
  list), and a console that restarts lists the bucket on its first pass.
- **Warning, not refusal** (§5 ruling 6): when a box's committed caps during
  one web overlap (2 × web + the capped workers' sizes, plus what else the
  box holds) exceed its memory budget, the door accepts and prints the
  committed figure, as `fleetSizeWarnings` does for sizes today
  (`internal/console/fleetsize.go:669-689`, which must count worker sizes
  too). "What else the box holds" is its whole reported committed figure,
  with nothing subtracted for this copy even when the box reports it awake
  (Paul, 2026-12-08, W1; Review C/D R3): the box samples its layout, its
  rollout and its committed memory at different moments, so no report
  says how much of the sum was this copy's, and subtracting any share can
  take away another workload's and lose a crossing. The figure is an
  upper bound, which may warn early but never misses one.
  The overlap gate on the box counts actual free memory
  (`fleetreserve.go`), as for today's two-app shape.
- **Every destination is checked too** (Astra R5 P1-1). A move, a replica
  placement or replacement, and a box joining the fleet use the same
  destination gate as sizes (`internal/console/fleetsize.go:447`, `:564`;
  `replicaplacement.go:183`), which counts each worker size (the largest of
  the wanted, published and recorded values) as its own requirement beside
  web's, and refuses a box below the floor or under claims or gVisor. A
  copy never lands on a box that can start web but not a capped worker. A
  joining box has no gate of its own: it can only receive a labelled or
  assigned record, and label and assignment changes pass this gate.
- **One requirement predicate.** "The app has a fleet-size requirement"
  means web's fleet size **or any process size**. Every early return, every
  `replicaFloorMu` acquisition (`fleets.go:1124`, `copiespublication.go:246`)
  and every publication barrier asks that one predicate, so a `standard`
  web with a `12g` worker is gated exactly as a `12g` web is.
- Takes effect at each worker's next start: a deploy, a restart, a config
  change or a crash restart. A worker swap is stop-then-start
  (`handOverRootfsWorkers`, `rootfsworkers.go:299`), so its slice is empty
  at every start and both growth and shrink apply then.

### 6.2 Where it lives

- **Wanted state, the console's:** a console table, `app_process_sizes`,
  keyed by the app's **lifetime** (the identity a purge ends and a rename
  keeps, `internal/console/store.go:595`, `:2412`, `:2903`) and type, written
  only by the process-size door, **in one SQL transaction with the recorded
  signed revision, the publication state and the audit row, after
  authorization**; the audit row records a committed change, so it is
  inserted in that transaction and a failed write leaves none. The bucket
  publication follows the commit, so a refused request leaves no wanted
  row for a later re-sign to publish. The re-sign resolves the lifetime under the
  policy writer's identity check (`apipolicy.go:383`), so a recreated app of
  the same name never inherits the old app's sizes, and a renamed app keeps
  its own (Astra R5 P1-2). Purging an app deletes its rows. No older console
  knows the table, so none can change it.
- **Tracked marker** (Paul, 2026-12-08, F2): a table
  `app_process_sizes_tracked`, one row per app lifetime that has ever had a
  process size set (the door) or adopted (a bucket record carrying one,
  including the restored-database case), written in the transaction that
  first writes the size and never cleared while the lifetime lives, so it
  survives every clear. It is read in the same statement as the ordinary
  policy row (`AppPolicyRecordContext`). An app is **tracked** when its
  marker is set or the policy it builds on carries a process size (which
  the table must then be the authority over; the recording that follows
  sets the marker). An untracked app's policy writes, re-signs, GETs,
  creates and instances lists read neither the wanted table nor the
  publication state (a list reads the marker alone; Review D R3 P2-3): they
  are what they were before #1743, so an outage of those tables cannot
  stop its renewal. A tracked app fails closed when either cannot be read,
  a PUT after an unpublished clear included, and so does its GET: it
  answers the policy-read 503 rather than leave the publication state out,
  which would read as confirmed (Review C R3 P2-2). Its instances list
  stays best effort: a failed read is logged and the size columns left
  out. No older console knows the table,
  so none can clear it; a purge forgets it with the lifetime, so a
  recreated app starts untracked. This replaces round 1's heuristic (the
  state read only for an app with no size in its table or base, a failed
  read treated as plain).
- **Published state, the boxes':** an additive field in the signed app
  policy, `"process_sizes": {"sidekiq": "12g"}`, written from the table on
  every policy write of a tracked app and **re-asserted on every re-sign**
  of one (`resignAppPolicyLocked`, `internal/console/apipolicy.go:961-1025`).
  The re-sign compares the table with both the recorded policy and the
  **verified bucket content** it has just read (`readPolicyBase`). When the
  recorded policy differs, it republishes the table's set at a new
  revision, with the same revision and audit discipline as a policy PUT
  (today's re-sign keeps the revision, `apipolicy.go:958-1005`). When only
  the bucket differs (an older console published without recording, or an
  earlier repair lost its compare-and-swap), it publishes the recorded
  revision again. A repair waits until a newer console holds the policy
  writer lease.
- **The pass's work list** (Paul, 2026-12-08, B; Review C/D R4). The
  apps with a bucket record and no row that the pass still owes a read
  (`policyDiscovered`) are kept in memory, each entry with a generation.
  Every enqueue, a listing's or a PZ-59 refusal's, takes a fresh
  generation, an app already queued included. The pass notes the
  generation it takes, and every removal (the app processed, whether
  adopted, absent or unverifiable; a row that now carries it; an account
  that is gone) removes the entry only while it is still that generation,
  under the lock every enqueue takes. A refusal that queues the app while
  a pass works on it is therefore left for the next pass. A lost writer
  holding or a failed read removes no entry the row-less path still
  needs; an entry whose app has a policy row is removed when candidates
  are collected, before the holding is checked, because the durable row
  itself makes every later pass re-sign the app and adopt the bucket's
  newer revision (`readPolicyBase`). **Once the door returns
  PZ-59, a later pass adopts the revision the bucket then holds without
  another request.** Nothing durable is written for this: a new console
  process has no holding, so its first pass lists the bucket
  (`policyResignCandidates`), as does the first pass of every holding,
  and a listing that fails is tried again on the next pass. A purge needs
  no entry removed: the pass finds the object absent, and nothing is owed.
- **Publication state** (ruling 7). The console keeps, per app lifetime,
  one state for the published process sizes, and one pure function decides
  every change of it from an event (a revision recorded, a publication
  confirmed or failed, an observation of the recorded and bucket policies).
  The door, the re-sign and the GET all go through that function; nothing
  else decides a state. The function is **total**: every state has a
  defined result for every event. "Published" has one meaning: the object
  was put **and** the console's row was marked synced. A state is written
  only by compare-and-set on the state and revision that were read, so a
  read that was overtaken by a writer changes nothing and reports the
  writer's state. An observation **by the re-sign pass**, under the policy
  lock, that finds everything matching and the bucket carrying the
  recorded revision's own payload settles a state left open by a write
  that failed after its publish landed (`owed` to `published`, `dropped`
  and `repair-pending` to `repaired`, an unconfirmed removal to
  confirmed); it marks the row synced first. **The GET only detects**
  (Paul, 2026-12-08, F1): by compare-and-set on the state it read, it may
  store a drop (`dropped`), an unconfirmed removal, or `owed` with no
  object, and it never settles a state and never marks a row synced. It
  holds no policy lock, so a re-sign of the same revision can overtake its
  evidence (Review C R2). Both kinds of repair, the same
  revision published again and a new revision, pass through
  `repair-pending`. The states:
  - `owed`: a revision this console recorded is not yet confirmed
    published. A bucket that differs is then an operator publication still
    owed, never a drop; the re-sign publishes it. With **no bucket object**
    (a first publication that failed) the state stays `owed`: the re-sign
    never creates an object (the purge rule stands), and the operator's
    next write publishes it.
  - `published`: confirmed.
  - `dropped`: after a confirmed publication, the bucket or the recorded
    policy lacks a wanted entry (an older console wrote). The detection
    time is kept from here on.
  - `repair-pending`: a repair is recorded and not confirmed. A lost
    compare-and-swap leaves it here. **Any later publication that carries
    the wanted set confirms it**, the repair's own revision or an ordinary
    write at a later one.
  - `repaired`: confirmed, with the original detection time.
  - `removed`: the recorded policy carried sizes the table lacks (a console
    database restored from before the set, or a record adopted from the
    bucket). The table stays the authority, so they are removed from the
    policy; they are recorded as removals, named in the audit and shown,
    not reported as drops.
- `apppolicy.Policy` gains the field; `Validate` checks each key is a valid
  worker name and each value a fleet size (`apppolicy` keeps its own name
  list, `apppolicy.go:31-36`, pinned to `cgroup` by test); a demo policy may
  not carry it. Decoding stays lenient, so an older box ignores it.
- The box converges it with the other policy columns (`policyColsFor`,
  `apppolicy_reconcile.go:114-139`) into an additive registry column,
  `process_sizes`, with the same failure classes (fail-closed clears it).
- **A copy that stays awake** gets a changed column the way it gets a
  changed size: the agent's size pass records the fresh row's value beside
  `pendingSize` (`internal/activator/size.go:150-158`, `:285`), and a worker
  start reads that, never the wake-time route. Without this a change would
  wait for the copy to sleep.

### 6.3 The worker's slice

Name: `carlos-instances-` + `Escape(iid + ":" + worker)` + `.slice`
(`instancectl.WorkerSliceName`), the same `iid:name` string the worker unit
uses (`names.go:319`). `Escape` (`names.go:71`) emits a raw `-` only for `/`, which no valid
instance ID or worker name contains (`names.go:325`); neither contains `:`
either. So the name is a child of
`carlos-instances.slice` and a **sibling** of the copy's slice
(`carlos-instances-<iid>.slice`): it inherits nothing from the copy's slice,
and the prefix `carlos-instances-<iid>:` names exactly one copy's worker
slices.

A worker whose route names it in `process_sizes` gets `Slice=` its worker
slice in its drop-in (`WorkerDropIn`, `rootfs.go:455-466`) instead of the
copy's. Every other worker, web, and every one-shot unit stay in the copy's
slice exactly as today. Web's slice, its size, its overlap raise, its
restore and its reservation are untouched (no sums anywhere).

**Worker start, in root** (`startRootfs` with `RoleWorker`): before exec,
root
0. takes the copy's slice's egress lock (§6.5), which serializes every
   operation on any slice of the copy;
1. sets the worker slice's properties per §6.4 (the slice is empty at every
   worker start, since the handover stops the old worker first; if it is
   not empty, the start is refused as a stray, as today's stray rule
   requires);
2. asserts the copy's egress allow on the worker slice (§6.4), and reads it
   back. **The read-back is mandatory**: a capped start is refused when the
   worker slice's allow cannot be read, even with nothing wanted and
   nothing owed (the exception a copy's start has at `egress.go:294` does
   not apply);
3. writes the drop-in with `Slice=` the worker slice, and verifies placement
   (`rootfsView`/`rootfsPlaced`, `rootfs.go:488`, `:873-878`, taught the
   worker slice).
A worker start never writes the copy's slice's tier: the cold-slice rule
(`slicePopulated`, `rootfs.go:769`) for the copy's slice no longer sees a
capped worker as its first unit.

The request carries the worker's size as an additive `worker_memory_max`;
root checks it is a fleet size row and passes the fleet gate
(`parseTierRequest`, `Fleet.GenAllowed`) exactly as a generation's size
does. Root advertises support through a capability the agent checks before
sending it; without it the agent starts the worker in the copy's slice, as
today, and status says so (§6.7).

### 6.4 Parity: what the worker slice carries

Every property root sets on or derives from the copy's slice, and its rule
for the worker slice. The plan turns this table into code in one function,
`applyWorkerSliceProperties`, and **a comparison test** that starts a web
and a capped worker for one copy on a real systemd (the existing
integration harness) and asserts, property by property, that the two slices
match except for the size-derived rows.

| Property | Copy's slice today | Worker slice |
|---|---|---|
| `MemoryMax`, `MemoryHigh` (`HighOf`), `MemorySwapMax` | `sliceTierFor`, `server.go:920` | the worker's size, same writer |
| `CPUWeight`, `CPUQuota`, `IOWeight` | `cgroup.SharesOf(tier)`, `server.go:920`; live via `/size`, `size.go:86` | the worker's size's shares, set at worker start; `/size` carries one size and stays web's, on the copy's slice only |
| `IPAddressAllow` (the copy's egress allow) | `egress.go:326`, `:1074`; per-unit nudge `:439` | **the copy's allow, identical**, asserted at worker start, re-asserted by the sweep, nudged or restarted on change by the same rules (`reach`, `egress.go:360`). Today a rootfs start asserts nothing (`rootfs.go:775` is a comment) and the copy's slice gets its allow from the sweep; the worker-start assert is new and stricter, and the comparison test compares after a sweep |
| `IPAddressAllow` (resolvers), `IPAddressDeny` (box addresses) | on `carlos-instances.slice`, `hardening.go:256`, `:370` | inherited (descendant of the same parent) |
| Edge-fence nft rules | `edgefence.go:45`, matches descendants of `carlos-instances.slice` | inherited |
| `TasksMax` | unit `TasksMax=256`; slice `320` under gVisor only | unit template carries it; gVisor refused (§3) |
| `OOMPolicy`, `OOMScoreAdjust`, unit `IPAddressDeny` | worker unit template | unchanged (same unit) |
| `Slice=` | `WorkerDropIn` | the worker slice |

Anything root adds to the copy's slice later must be added to this table;
the comparison test fails on a property present on one and not the other.

### 6.5 Everything that enumerates or identifies a copy's slices

A sibling's name is always built by `WorkerSliceNameOf(iid, worker)` from a
**decoded** instance ID. `ParseWorkerUnitName` returns an escaped ID and an
unescaped worker name; joining those gives the wrong path for a worker
such as `mail-jobs`.

One helper, `instancectl.HostSlices(cgroupRoot, host)`: the copy's slice plus every
`carlos-instances-<iid>:*.slice` **physically present**, found by listing
`carlos.slice/carlos-instances.slice`, whatever the current setting says. A
cleared setting does not stop a running worker until its next start, so the
proofs must see what exists, not what is configured (Astra R5 P2-3). An
absent parent directory means no slices (empty); any other listing error
means not empty (Fable R5 P2-7).

The guard test (Fable R5 P2-3; ruling 7) has **one classification**, in one
function, of every function that touches a slice name:
- *direct construction*: it builds a host slice name or path (`SliceName`,
  `SliceControlGroup`, `RunUnitControlGroup`, `ClaimUnitControlGroup`, the
  `carlos-instances-` literal). It must be marked copy-only with a reason,
  or also call a reviewed wrapper;
- *reviewed wrapper call*: it calls `HostSlices` or one of the helpers
  built on it;
- *parent-path containment*: it names `carlos-instances.slice` itself, in
  any expression. It must be a walk of every child, a path test that holds
  for siblings too, or a setting of the parent slice;
- *consumer of a validated slice parameter*: a **fixed list of four**
  functions that take a slice they did not build, each with its callers
  and the test that covers it: `rootfsView`, `rootfsPlaced` (callers
  `startRootfs`, `startRootfsCmd`), `rootfsUnitProven`, and the `unitProc`
  proof (constructors `newUnitProcFor`, `newRootfsWorkerProc`). It is a
  list, not a scan: many functions take a slice argument from the sweep.
A function that only calls a reviewed wrapper needs no entry.
The test fails on a function whose observed classes differ from its entry.
It is proven against real sites, not only fixtures:
`host/rootgeneration_retired_linux.go:232`,
`host/rootgeneration_services_linux.go:189`, `rootfsView`, the `unitProc`
proof and `ClaimUnits.Stop`, plus a fixture of a new copy-only proof that
must fail.

**Locks** (Astra R5 P2-2, Fable R5 P2-5): every egress operation on any slice
of a copy (assert, sweep, `dischargeIdle`, `closeUnnamed`, teardown) takes
the copy's slice's lock, one identity per copy. Due files stay per physical
slice.

| Site | Change |
|---|---|
| egress sweep `populatedHostSlices`, `hostOf`, `closeUnnamed` (`egress_cgroup_linux.go:20`, `egress.go:1019`, `:1048`) | `hostOf` maps a worker slice to its host, so the sweep asserts the host's allow on it and **never resets it or restarts its workers while its host is named** (anti-goal 3). A worker slice whose host cannot be named (a deleted app, a stray, a hashed ID after a restart) is closed exactly as an unnamed copy's slice is: fail closed (Fable R5 P2-2) |
| egress `assert` (`egress.go:215`) | asserts every slice of `HostSlices(host)` under the host's one lock, one report |
| host-empty proofs: HA release `hostSliceEmpty` (`activator/harelease.go:68`), replica retirement (`activator/replicaretirement.go:22`), pool withdrawal (`activator/poolwithdrawal.go:251`), claim stop and move (`host/claimstop_writers_linux.go:411`, `host/movesoffline.go:414`, `instancectl/claimunit.go:102` and its `Stop` at `:277`) | empty only when **every** slice of the host is empty (security-relevant: these grant release, retirement and moves) |
| `slicePopulated` (`gen.go:298`) | unchanged for the copy's slice; a separate check for a worker slice at worker start |
| placement checks `rootfsView`, `genView`, `rootfsPlaced` | accept a capped worker in its worker slice, refuse it anywhere else |
| `/size` and read-back (`size.go:86`, `:111`) | worker slices get their own size's shares |
| status `readSizeInForce` (`host/sizestatus.go:69`), committed figure | read each worker slice; count its size |
| metrics `nestedUnitReadings` (`host/metrics_nested.go:83`) | include worker slices in the host's readings |
| activator `unitProc` slice (`activator/unitproc.go:247`) | records the worker slice for a capped worker |
| leftover sweep (`server.go:1402`, `gen.go:753`) | derive the slice from the unit's drop-in, not the unit name |
| termination proofs `rootfsUnitProven`, `reportedGroupEmpty` (`rootfs.go:917`, `:930`, `:977`, `:1002`), `stopRootfs`, the agent's `unitEvents` (`activator/rootfs.go:507-523`) | every proof of a worker unit reads **both** the copy-slice path and the canonical worker-slice path, whatever the setting says, so the kernel half is never vacuous (Fable R5 P2-4) and never depends on configuration |

`rootgeneration_retired_linux.go:232` (walks all of `carlos-instances.slice`)
already sees it. The moves caller that matters is `host/movespass.go:397`. Demo and gVisor paths are unreachable (workers are refused there).

### 6.6 Teardown

`set-property --runtime` properties persist under
`/run/systemd/system.control/<slice>.d` until reboot
(`egress_dropin.go:25-28`). A worker slice's properties are rewritten at
every worker start (§6.3), so a stale cap or allow never governs a running
worker. Removal (Fable R5 P2-6):
- **Triggers:** a proven stop of a worker unit that has residue (root's
  stop verb and its two leftover sweeps; the copy's final stop stops every
  worker, so it is covered), and an uncapped start of a worker that finds
  residue (the setting was cleared). Residue is the slice's runtime drop-in
  directory or its cgroup. A worker that never had a slice causes no call.
  A start's own failure paths never revert: they hold the copy's lock, and
  the next start rewrites or reverts.
- **Means:** `systemctl revert <worker slice>` on a proven-empty worker
  slice, which drops its runtime drop-ins; then `systemctl stop` of the
  empty slice, so its cgroup goes and `HostSlices` stops listing it (a
  slice's cgroup otherwise outlives its units, and the sweep would write
  its allow back); and the removal of its egress due file. Nothing edits
  `/run/systemd/system.control` by hand.
- **Locks:** the worker's unit hold and the copy's egress lock, so a revert
  never races a worker start.

### 6.7 Seeing it

- `carlos apps show`: `process sizes: sidekiq 12g`; `not declared by the
  serving release` beside an unused entry.
- `carlos status --layout` `SIZE`: `12g` for web, and per capped worker
  `sidekiq:12g`, read back from its slice, with `in>want` when it differs
  and `shared` when the policy names a size but the worker runs in the
  copy's slice (an older root, a pending start).
- **A drop by an older console:** the console compares the published policy
  with `app_process_sizes` on every read and re-sign. A mismatch it did not
  write is **recorded against the app's lifetime** (detected at, then the
  repair's outcome), so a background repair does not erase the evidence
  (Astra R5 P2-1). `apps show` and `status` report it by state:
  detected, repair pending, and `republished at revision N` only once the
  bucket publication is confirmed, by the repair's revision or a later
  one that carries the wanted set (Luna copy review). `owed` and `removed`
  (§6.2) are reported on the same two surfaces; a removal names its
  entries. While an older console holds the writer lease, a drop is
  detected only by a read. A read compares the verified bucket content, so a drop that
  never reached the console's own record is still seen.
- `status --instances` and the per-host metrics include worker slices'
  CPU and memory.
- `carlos instances list` (goal 4; Astra R5 P2-4). The list has no `SIZE`
  column today (`instances_cli.go:755`), so it gains two trailing columns,
  shown only when a listed record has a process size: `PROCESS-SIZES`, the
  size asked for (`sidekiq:12g`), and `PROCESS-IN-FORCE`, what the box
  reports (`sidekiq:12g`, `sidekiq:8g>12g`, `sidekiq:shared`). `WORKERS` is
  unchanged; the plain case's output is byte-identical, checked by a
  command-output test.
- A box whose agent predates this sends no worker cell. The console adds
  `shared` for each wanted worker such a row lacks.

### 6.8 Mixed versions

- Floor `ProcessSizesFloor`: the first process size is refused until every
  box of the fleet and the console run it. From the first set on, every
  platform publication below it is refused, on every channel (the console
  host's included) and for good: the first-use obligation decides (below),
  confirmed or not, not the sizes in use, so clearing every process size
  does not lift it (ruling 7). When the console's database holds no
  obligation, a publication below the floor makes a one-key listing of the
  permanent floor key `control/console-floors/process-sizes.json`, and the
  key's existence refuses it too, so a database restored from before the
  first set does not lift the floor (branch review R1). A listing error
  refuses the publication, even on a deployment that never set a size:
  after a restore, local absence cannot tell the two apart. A target at or
  above `ProcessSizesFloor` makes no such read. Otherwise a deployment that
  has never set one is judged as before, with no fleet listing.
- **Console downgrade:** refused by the existing console-floor admission
  (`admitConsoleFloor`, `internal/release/consolefloor.go:161`), which every
  box asks before it points a console build live (promotion and
  activation). The floor is **permanent** (ruling 7): the console creates
  `control/console-floors/process-sizes.json` after the deployment's first
  successful set (after the committed write, never for a refused one), and
  nothing deletes it. The setting's transaction also records a
  **deployment-wide first-use obligation**, tied to no app and no current
  size, so a failed put is not forgotten when the size is cleared or the
  app purged: the set answers success only once the key is confirmed
  (until then it says the setting is saved and to run it again, which is
  idempotent), and every re-sign pass, before anything else, puts the key
  while the obligation is unconfirmed and makes no call once it is.
  Until the key exists a box cannot refuse an older console. The bucket
  policy already denies
  deletes under `control/console-floors/*`
  (`infra/modules/deployment-buckets/main.tf:259-264`). While the key
  exists, a staged console build without the process-sizes capability
  string is refused, and a pass that cannot list the key refuses. Clearing
  every process size does not lift it. The door prints this consequence at
  first use and the docs state it. This adds one one-key listing at a
  console repoint.
- An older box ignores the field: workers stay in the copy's slice (today's
  shape), and a newer console's status shows `shared`.
- A newer agent beside an older root (between adoption and restart) sends no
  `worker_memory_max` (capability, §6.3).
- An older console that is already serving can re-sign the policy without
  the field. The newer console's next read or re-sign republishes it and
  reports the drop (§6.7). Until then, at worst, workers start in the copy's
  slice: today's shape.

## 7. Census and review

In scope: `internal/instancectl` (worker slice, parity, `HostSlices`,
egress, placement, teardown), `internal/cgroup` (if shares move),
`internal/activator` (worker launch, host-empty proofs, `unitProc`),
`internal/apppolicy`, `internal/provision` (the column converge; retirement and
withdrawal proofs live in `internal/activator`),
`internal/registry` (column), `internal/host` (status, metrics, egress
source), `internal/release` (the floor), the root CLI files (`apps.go`,
`apps_policy.go`). `internal/console` is out of scope. `make census-card`, a
CLAIMS file, an Astra census verdict on #280. The egress and host-empty
changes are security and termination changes: their tasks get their own
review (stopping rule 3), with `HostSlices` itself. So do the signed policy
path (the field, the converge, the content-changing re-sign) and the
operator door with its audited repair writer, although the console package
is outside the census.

## 8. Plan shape

One branch:
1. `instancectl`: `WorkerSliceName`, `HostSlices`, the guard test.
2. `instancectl`: worker start into its slice with `applyWorkerSliceProperties`;
   the parity comparison test.
3. Egress: assert, sweep (`hostOf`, `closeUnnamed`), nudge, teardown.
4. Host-empty proofs, placement checks, `/size`, metrics, status.
5. `apppolicy` field, provision column, activator launch and capability.
6. Console: table, door, re-assert on re-sign, drop report, floor.
7. CLI, `apps show`, docs (`docs/site/cli.md`, rootfs and Rails pages), Luna.
8. Census card; whole-branch Fable + Astra review.
9. Dev-fleet drill: web `4g`, a worker at `4g` in its own slice; the worker
   allocates past 4 GiB and is OOM-killed while web serves; its egress
   reaches the allowed address and nothing else; a deploy keeps both;
   HA release and retirement wait for the worker slice; clearing returns the
   shared shape.

Switch-on: the first user sets `--process sidekiq --size` on staging,
deploys, checks `status --layout`, retires its second app; then production.

## 9. Constraints

- Plain case byte-identical. The plain case is a copy with **neither a
  configured process size nor a residual worker slice**: for it, no new
  parameter, drop-in line, slice, systemctl call or enumeration result.
  Enumeration follows what is physically present, never the setting.
- Provider-neutral. No new polling. The new bucket reads are one-key
  listings of the permanent floor key (§6.8): one at a console repoint,
  and one when a platform publication below `ProcessSizesFloor` finds no
  first-use obligation in the console's database. A listing error refuses
  either. A publication at or above the floor makes no such read.
- Tests: each refusal and the over-commit warning; the destination gate for
  a move, a replica replacement and a joining box; purge-and-recreate and
  rename through an older writer, then a newer re-sign; the parity
  comparison; the `HostSlices` guard; the egress sweep leaving a named worker
  slice's allow alone and closing an unnamed one; each host-empty proof with
  only a worker running, including after the setting was cleared; an absent
  parent slice; shrink and growth at a worker restart; teardown by revert
  under the locks; the capability fallback; every row of the publication transition table (§6.2), and its named
  sequences; the guard's five real sites; the door and the policy PUT
  interleaved; a single-box create through each create door;
  `instances list` output.

## 10. Calls I made (check these)

1. Clearing a process size works for any stored type.
2. The over-commit is a warning (Paul, ruling 6), not a refusal.
3. Process sizes are refused on boxes under claims or gVisor.
4. A worker slice's properties are rewritten at every worker start; stale
   runtime drop-ins are removed at teardown.
5. The re-sign republishes the console table's set when the policy lacks it.
6. `CARLOS_MEMORY_MIB` reports the worker's own size for a capped worker.
7. A process size needs every instance record labelled or assigned (rev 8).
8. Superseded by ruling 7: the console floor is permanent.
9. A failed first publication with no bucket object stays `owed` until the
   operator writes again (rev 9).
10. The first set is not acknowledged until the floor key is confirmed;
    seed and import creates are refused for a sized app (rev 10).

## 11. Left to the builder

- The capability's form; the parameter, column and table names.
- Whether `HostSlices` lists via systemd or cgroupfs (both are used today).
