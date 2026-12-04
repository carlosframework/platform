# H3-M6: binding a host's data to its owner on the box

Status: design note for a decision, not built. The console's shared
data-transfer rule (`internal/console/datatransfer.go`) checks only the
bucket replicas it can read. Local data on a box stays open even to members:
the pooled, no-bucket and same-region cases below. This note covers what the
console cannot close, and ends with the operator procedure for the seed
refusal that this branch adds.

## The gap

A box treats data as belonging to a host by its name alone. A replica at
`instances/<host>`, staging at `moves/<host>/`, and a local database at the
row's path all carry only the hostname. When a record is deleted, its data is
kept on purpose. When a new record later takes the same host, whatever app or
account it belongs to, it gets that data:

- `restorePlainStaging` returns any local database as a warm cache, then
  restores the host's prefix if there is no local database.
- A move of an instance that never woke stages nothing, so the target restores
  its own prefix (activator `TestH3M6MoveOfANeverWokenHostLandsOnTheTargetsLeftover`).
- Someone who can write to the record bucket can publish a record for any host
  without going through the console's refusals. The box then restores that
  host's data for them. Lease ownership names a box and process, not an
  account or app.

## What the stamp binds

Every data location gets one owner stamp, written once by the box that first
creates data there:

- `RecordKey(account, app, host)`, the record's identity.
- The lifetime: the record's incarnation (`hostclaim.Incarnation`, from
  account, app, host and created_at), so a deleted and re-created record with
  the same key is a different owner. A restore names the lifetime it brings
  back (`restoreProof`).
- Where it lives: `instances/<host>/owner.json` beside the replica (and inside
  each generation for HA), `moves/<host>/owner.json` copied with the staging,
  and `<db>.owner` beside a local database, next to the `.seed` and `.assigned`
  markers.

**Open: the signing authority.** A record-bucket writer must not be able to
forge a stamp, and boxes must verify stamps that other boxes wrote (a move's
target verifies the source's). `boxid` cannot sign: it only verifies an
AWS-signed identity document, and the box never holds AWS's key. Candidates:
- a console-held key that signs stamps on the box's request, verified with a
  public key published like the release key;
- a KMS key per deployment that boxes may sign with and anyone may verify,
  with grants scoped to the box role.

The choice, and how keys are distributed and rotated, needs a decision before
any build.

## Where the box checks it

Missing or mismatched means refuse, and nothing is ever deleted:

1. In `restorePlainStaging`, before a local database counts as a warm cache,
   and before restoring the prefix.
2. When a warm cache is returned on any path, the seed fallback's own-replica
   restore included.
3. In seed placement (`seededRestore`), in place of the refusal on unattributed
   files that this branch adds.
4. When a move lands (legacy promotion, offline and Phase 1 landings): the
   staged stamp and any target-prefix stamp must name the landing record.
5. On the first wake after `carlos apps place` re-homes a record, which is the
   same check as 1 at the new storage.

## Rollout order

1. Boxes write stamps for data their live records create from now on, and check
   nothing yet. Each box reports any location it holds with no stamp.
2. Data that existed before step 1 is NOT adopted by whichever record holds it
   now: that could certify the very misbinding this work found. A location is
   stamped only on independent provenance:
   - the record's own lifetime chain (`restoreProof`: owner, app lifetime,
     allocation lineage);
   - or an operator's ruling, recorded with its evidence.

   Anything ambiguous stays unstamped and unclaimable. During this inventory,
   data-kind creates, moves, places and restores are paused (S5, as in an
   invalidated history), and the record bucket's writers are limited to the
   console.
3. Boxes enforce the stamps, region by region. Dev goes first.
4. The console lifts its blanket refusals (below).

## What it closes, and what it lets us lift

It closes what the console cannot see: pooled records (the pool box's
database), consoles with no data bucket, and a same-region local database. A
pooled record on an app that is placed is re-homed unchecked too: the rule
keys on the record's pool.

It lets us lift:
- the out-of-sight 409 on creates, moves and places, on every console, claim
  and Phase 1 consoles included;
- the refusal of an app re-creating its own deleted host: the stamp's lifetime
  chain gives the provenance that a hostname mark cannot.

## Operator procedure: a seed refused over unattributed files

`carlos logs` shows the refused instance's wake reason: "could not start from
its seed: this box already has database files for it that nothing marks as this
seed's". The box keeps those files and retries on every wake.

**Leave it refused.** That is the safe state: the wake never writes or
purges the path. Recovery is blocked on a capability the platform does not
have yet.

1. **Verified quiescence comes first, and nothing provides it today.**
   Moving or clearing the files is safe only once wakes of the host and the
   reconcile and seed passes on its box are proved stopped. No supported
   command does that. "Leave it refused" is not a fence: once the last
   blocking file is gone, the next wake places the seed.
2. **Do not delete the instance to pause it.**
   - For a fleet file seed, `carlos instances delete` aborts the seed
     (SeedAbort). Reconcile then runs rollbackFleetFileSeed, which purges both
     local database locations without reading the marker: exactly the files
     the refusal kept.
   - On a console whose hostname history is active, delete also burns the
     hostname for good.
   - Deleting ends the seed's lifecycle, so there is no retry of this instance
     afterwards.
3. **What to gather meanwhile, read-only.**
   - The box: the instance's placement is on `carlos instances`.
   - The path: the box log line "holds data no marker attributes to this seed"
     names it. Gap: no CLI prints a row's path or the files beside it.
   - Earlier owners: the console's lifetime and retirement records, and any
     `.seed` marker naming another seed id.
   - `carlos system hosts-used status` gives only the mode, the mark count,
     closed fleets and the floor. Gap: no command shows whether a given host
     is marked.
4. **Once a quiescence capability exists:** set the files aside under
   `<DataDir>/.superseded/<host>/<unix nanos>/` (never delete what is not
   proved this record's own), then let the next wake place the seed, and
   confirm it in `carlos logs` and the box log ("placed seed <id>").
