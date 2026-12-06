# S3 polling part 4: who consumes Reconcile's record scan

Task 2, Step 1 (spec §3.1, last paragraph). Re-derived from the code at
9d944bd1f, before the filter was built; `file:line` is that commit. The
question for each consumer: which records' verdicts does it read, and which
selection rule (spec §3.1 rules 1-7; rules 8-10 force a full pass) makes the
filtered scan give it exactly the verdicts a full scan would.

Selection is decided from the listing (keys and decoded bodies) and local
state before any slot read. A key whose body did not read or decode is
always judged (Task 1, `selectJudged`). A skipped key touches none of the
scan's maps, as an out-of-scope record does after the scope test today.

## The scan's sets (`recordScan`, reconcile.go:1182)

| Set | Read at | What it decides | Rule |
|---|---|---|---|
| `ingress` | reconcile.go:1513 (`cfg.HAIngress`), haingress.go:74 (`ScanHAIngress`) | HA ingress routes from the scan | 8: `HAIngress != nil` makes the selector nil (full pass). `ScanHAIngress` sets `HAIngress` and passes no selector. |
| `departureRecords`, `departureInvalid` | reconcile.go:1516 | the departure inventory's instance family and its `complete` | whole-set: `complete` now goes through `sc.cov.Certifies`, so a filtered pass publishes `complete=false`. Rule 9 (Task 3) makes the pass full while a departure is in progress. |
| `recs` | reconcile.go:1520 onward: manifest/trash/policy prefetch (1562-1655), Lifetimes (1530-1535), collide (1829-1837), journalPass (1884), the mint loop (1888-2440), `retiredWhy` (2520), `retire` (2580), `pr.fill` (2784) | everything minted, converged, reported, indexed | 1: `recs` holds only records that pass `inScope` (and `ownsRecord`, a narrowing), and rule 1 selects every key whose body is in scope. |
| `observed` | reconcile.go:1522 (`ReplicaObserved`), 2536 (`retire`, replica / fleet-box rows) | replica observation; a replica or fleet-box row's lifetime guard | `retire`: local rows only, rule 2. `ReplicaObserved`: see "Replica observation" below (rules 1 and 5). |
| `protect` | 1516 (departures, whole-set), 1523 (`ReplicaObserved` filter), 1841 (`fwdView` disputed), 1884 -> seedreconcile.go:523 (`journalRecord`), 2642 (`retire`), haingress.go:78 (`ingressError`, whole-set) | a host whose record exists but cannot be used is never removed, forwarded, journal-resolved or observed | removal: rule 2 (every key at a local row's host). Forward dispute: rules 3 and 4 (a fleet record's host; any host two keys name). Journals: rule 6 (every key at a journaled host, route row or not; codex R2-1). `ReplicaObserved` filter: the observed record's own host, judged with it; any other key at that host by rule 3. Departures and ingress: whole-set, `Certifies` / rule 8. |
| `unread` | 1516 (departures), 1523 (`ReplicaObserved` filter, by app), 1540 (`passReport.apps`), 2760 (`lsc.unread` into the report), haingress.go:78 | an app that cannot be reported complete; replica observation of that app's records | report: `pr.fill` (2784-2808) iterates `recs` only, so only apps with an in-scope record are ever reported; rule 7 judges every key of such an app. `ReplicaObserved` filter: the observed record's app has a selected record, so rule 7 judges all its keys. Snapshot re-scan: see "The freshStore re-scan" below. |
| `stale` | 2631 (`retire`, the reason text) | the log reason of a removed row | rule 2 (local rows). |
| `hosts` (hub) | 1847 (`fwdView`: a host two usable records name is disputed) | forward dispute | rule 3: any host two listed keys name has every key judged, so the count is exact where it can exceed 1; elsewhere it is 0 or 1 and decides nothing. |
| `unreadHosts` (hub) | 1844 | forward dispute | a key whose GET failed has no body and is judged automatically. |
| `fleet` (hub) | 1607 (trash prefetch), 1831 (collide), 1852 (`forwardView.fleet`) | forward rows minted and retired | 4: on the hub every fleet-placed body is selected. |
| `readFailed`, `partial`, `failedAccts`, `known` | 1520-1540, 1854, 1859, 2737, 2755, 2588 | removal on/off for the whole pass; Merge vs Replace; account trust | account and listing failures do not depend on selection. `readFailed` from a record is set only on a body GET failure (judged automatically) or a body gone at the judge's re-read (a store change during the read: G2's race bound). |

`collide` (1829), `journalHandled`/`journaled` (1884, from the registry
journal) and `byHost` (1867, the registry) are derived from the above or
from local state.

## The removal phase (`retire`, reconcile.go:2528)

It iterates `routes`, the rows `reg.List()` returns at the mint stage
(1867), after the scan. Each row's verdict comes from `recs`, `observed`,
`protect`, `stale` and `known` at the row's host, or from a fresh
`Judge.Observe` of the row's own key (2599, a live read today as before).

- A row present when the selector read `scanLocal` is selected by rule 2.
- A row minted between the selection and the mint-stage listing (another
  writer, under or outside `reconcileMu`) whose host's listed keys were all
  skipped has no verdict this pass. New rule (Review Focus 2): `retire`
  keeps a row whose host is in `sc.cov.SkippedHosts`, logs it, and leaves
  its app out of the report. The next pass selects it by rule 2.
- A row whose host no listed key names is not in `SkippedHosts` and is
  decided exactly as today (record gone).

The hub's forward phase retires forward rows by host the same way
(`forwardView.retirements`, forward.go:158). Forward rows are local rows
(rule 2) and every fleet-placed body is selected on the hub (rule 4), so in
a static store nothing changes; a forward row minted after selection at a
skipped host is kept on the hub by the same new rule (`forwardView.skipped`).
Off the hub every forward row is retired whatever the records say, so
nothing there reads the scan.

## The freshStore re-scan (reconcile.go:1857, 2753)

Over a record view snapshot, a removal (or a forward retirement) is decided
again from the bucket's own walk, `scan(live)`. That walk re-reads
`scanLocal` (rows and journals now) and selects over its own listing. Its
consumers are `retire` (local rows: rule 2), `fwdView` (rules 3, 4) and
`lsc.unread`, which feeds the report for the FIRST scan's `recs`. The live
listing may differ from the snapshot (that is why it is re-read), so an app
reported from the snapshot's `recs` need not have an in-scope record in the
live listing. And the pass changes local state between the two scans (it
can retire a journal row, or remove a row), so rules 2 and 6 read again can
select less than they did. New rule 7' for the re-scan: every key the first
scan did not skip is selected (`scanLocal.rescan`, `scanLocal.skipped`),
plus everything rules 1-7 select now. That covers every key of an app the
first scan's `recs` hold, including keys the live listing has and the
snapshot did not, so `lsc.unread` is exact for every app the report can
name, and the re-scan's per-record diagnostics are a superset of the first
scan's. (Found by the 200-seed differential: a journal retired during the
pass left the re-scan logging less than the first scan.)

## Per-record hooks

| Hook | Called at | Sees | Rule |
|---|---|---|---|
| `RunSeen` (`withRunsHook`, host/runs.go:477) | reconcile.go:1901 | `recs` only (the mint loop) | 1 |
| `InteractiveSeen` (`withInteractiveHook`, host/interactive.go:1079) | 1904 | `recs` only | 1 |
| `Hold` (`withMovesHolds` host/moveshold.go:227, `withOfflineHolds` host/movesoffline.go:302) | 2045, 2984 | `recs` only | 1 |
| `KeepParticipant` | 2660, seedreconcile.go:216 | local rows | 2 |
| `HoldWritten`, `PairOf`, `DeleteIfHold` | mint loop / removal | `recs` / local rows | 1 / 2 |
| `ConfigGate` | 2126, 2849 | `recs` only | 1 |
| `Seeds` (seed dispatch, rollback, finish) | 1955-1990, seedreconcile.go | `recs` and journaled hosts | 1, 6 |
| `StatelessBinding` | 2359 | `recs` only | 1 |
| `PolicyChanged` | 2186, 2414 | `recs` only | 1 |
| `Lifetimes` (Replace / Merge) | 1530-1535 | `recs` only; Replace vs Merge by `readFailed`/`partial` | 1 (see `readFailed` above) |
| `Report` (`pr.fill`) | 2784 | apps of `recs` only (confirmed: the loop is `for _, rec := range recs`), so `assetAuthority` (host/agent.go:2375 `auth.recordsPass`) reads only those | 7 (and 7' for the snapshot re-scan) |
| `ReplicaObserved` | 1521-1528 | EVERY observed record with no `ReplicaAssignment`, in scope or not; a record with one only when in scope and `Region == cfg.Region` | see below |
| `HAIngress` | 1513 | every judged record | 8 (full pass) |
| `Departures` | 1516 | every judged, valid record | whole-set, `Certifies`; 9 (Task 3) |

## Replica observation (Review Focus 4)

`ReplicaObserved` fans out to three observers (host/replicadeploy.go:371,
`replicaObserved`). For a record with no `ReplicaAssignment`, or one that
does not name this box:

- `replicaPlacementWorker.observe` (host/replicaplacement.go:49):
  `delete(w.pending, rec.Host)` and return. Delete-if-present.
- `replicaDeployWorker.Note` (host/replicadeploy.go:98):
  `delete(w.pending, rec.Host)` and return. Delete-if-present.
- `rollout.Manager.NoteReplicaDeploy` (internal/rollout/replicas.go:76):
  deletes `replicaNotes[host]` and `replicaOutcomes[host]`, then calls the
  activator's `SetReplicaDeploy(host, Deploy{}, box)`
  (internal/activator/replicadeploy.go:79), which deletes
  `replicaPolicies[host]` and lifts a kept replica fence
  (`fenceOwners[host]` with `replicaKeptFencePrefix`), then pokes the
  host's scheduler if it has one (`schedulerOf`, internal/rollout/manager.go:369;
  `hostApp` is filled from local rows, rule 2).

So a skipped record's missing observation changes nothing exactly when none
of these holds per-host state for its host. A record that carries a
`ReplicaAssignment` and is observed today is in scope (rule 1). The rest
must come from rule 5: `ReplicaWatched(host)` must answer true for every
host in the placement worker's `pending`, the deploy worker's `pending`,
the rollout manager's `replicaNotes` and `replicaOutcomes`, and the
activator's `replicaPolicies` and kept replica fences. Task 3 wires it; in
production it stays unset in Task 2, and Task 2's tests set it.

## Hooks that are not per record

`WithdrawPool`/`PoolWithdrawn` (passStart, before the scan), `Layout`,
`ClaimInstall`/`ClaimRetire` (per minted or removed row), `Policies`,
`FleetOwners` (once per pass), `Joining` (before the scan) read no scan
verdict for a record they are not handed.

## Outcome

Every consumer is covered by rules 1-8 plus two additions that are decided
from local state alone and change nothing in a store that does not change
during the pass:

- removal (`retire`) and the hub's forward retirements keep a row at a host
  in `cov.SkippedHosts` (a row minted after selection);
- the snapshot pass's live re-scan also selects every key the pass's own
  scan did not skip (rule 7').

No consumer needs anything that cannot be decided from bodies, keys and
local state.
