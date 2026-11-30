# Bytes served per instance: a read-only usage route

Status: revision 5, 2026-11-29. **Reviewed** (Astra rounds 1 to 3);
ready after round 3's three P2 fixes, which this revision applies
(**(R3-N)**, §16). Design only. Revision 4 applied Paul's ruling after
Astra round 2 (§2): completeness is cut, and the route returns what has
been counted so far as a lower bound. Branch
`design-instance-usage`, off `main` at `4799995f`. Discussion:
carlos/platform #1519. Consumer: patrix/patrix,
`docs/superpowers/specs/2026-11-29-plans-v1-design.md` §6.3 and §6.4
("plans v1" below). Review budget: three rounds (AGENTS.md stopping
rules); all three spent, review closed. Code references are to `4799995f` and are
starting points; re-check each.

## 0. The ask in one paragraph

A multi-tenant root on Carloku (Patrix's `patrix-home`, one `patrix-sites`
instance per customer site, all on the `patrix` account) has to hold each
site to a monthly bandwidth allowance. The platform counts edge bytes per
route host, dates a whole flush by the time it ran, relabels a host's row
when its owner changes, and has no credential that can read usage without
also being able to delete instances. This spec counts bytes and requests
per instance, places each exchange in the UTC date of the hour it
completed, keeps that through late and retried flushes, writes one object
per app per box and date in a new family apart from the existing one, and
serves one app's whole UTC month, counted so far, through a new read-only
route, a new `usage` service role and `carlos usage`. An instance is
named by its own hostname, which the platform's hostname history never
lets a second instance take.

## 1. What exists today

- **The meter.** `internal/edge/usagemeter.go` `Record(rt, requests,
  bytes, hopped)` adds one exchange to a map keyed by `rt.Host`, under one
  mutex, with no time attached. `SetOwner` relabels the row with the
  route's current account and app. Record is called from three places,
  each after the response is written: `ServeHTTP`'s observer defer
  (`internal/edge/edge.go` 2771), the far asset catch
  (`internal/edge/assetcatch.go` 1176) and the demo path
  (`internal/edge/demo_traffic.go` 217).
- **Aliases already resolve to the primary.** An attached hostname shares
  its primary route's entry (`edge.go` 1498-1528), so `rt` in Record is
  the instance's own route and `rt.Host` its own host, not the alias. The
  exception is the far asset catch, which builds a synthetic route from
  the request host (`assetcatch.go` 1170).
- **The flush.** `internal/host/usage_loop.go` drains the meter every five
  minutes and `usage.UpsertEdgeDay` (`internal/usage/edge.go` 231)
  CAS-merges the whole drain into `usage/edge/<box>/days/<date>.json` at
  the flush's own day and hour, skipping an empty flush. A failed write is
  logged and the window is lost (`usage_loop.go` 51-58).
- **The readers of that family** are the economics sweep
  (`internal/console/economicspass.go` `sweepUsage`, 388), which also
  treats every directory under `usage/edge/` as a box that meters egress
  (410-416); the console's edge-day reader (`internal/console/edgedays.go`);
  and the settled-day cache (`internal/console/usagedays.go`), which keeps
  a body of at most 1 MiB (`usageDayCacheMaxBody`) and refuses to read one
  over 8 MiB (`usageDayReadCap`).
- **The hostname history** (nearest-region never-reuse,
  `2026-10-26-nearest-region-without-claims-design.md`;
  `internal/provision/hostsused.go`, `internal/console/hostsused.go`).
  Every data-kind create writer puts a mark at
  `control/hosts-used/<host>.json`, create-only, before it persists the
  record, and "no code path ever deletes one". Once the history is active,
  a create whose hostname is already marked is refused (S1). Data kinds
  are every record kind but static and service (`Record.DataKind`), so
  every instance is marked, stateless and addr-backed ones included, and a
  record's kind cannot change in place (`ErrKindChange`). While the
  history is invalidated, or active but not yet verified by the console's
  start-up check, no data-kind create is admitted (S5, `hostsActive`,
  `hostsused.go` 178). Activation runs offline with the console stopped
  and writes the active state with its time, `HostsState.At`
  (`hostsused_activate.go` 467); an invalidation rewrites `At` with its
  own time (`hostsused.go` 485), so a later activation always writes a
  new `At` **(R2-6, correcting revision 3's "records no time")**.
  Flagship reports "mode: active. a hostname that has held data is never
  created again", 721 hostnames (`carlos system hosts-used status`,
  2026-11-29).
- **No role reads usage alone.** `carlos analytics` admits Instance and
  Operate (`routedecls.go` 733). Instance can delete sibling instances
  (#185); Operate can restart and reconfigure every instance.

## 2. Paul's ruling, and the requirements

**Paul's ruling (2026-11-29, posted on #1519), binding.** Astra round 2
found the completeness family for the second round running (stopping
rule 2). Paul chose to cut the feature that produces it:

> Cut completeness. The route returns the bytes counted so far as a lower
> bound, with no complete claim and no partial=1; counting is valid from
> the first whole UTC month after switch-on; one file per app. The
> consumer only restricts on bytes actually counted, so a missed count
> favours the customer.

So this spec has no `complete`, `complete_through`, seals, watermarks,
clean-exit record, candidate-box discovery or `partial=1`. A count that is
lost (a crash, a write that fails for 24 hours, a box that never flushes)
is simply not in the figure.

**Requirements** (from #1519 and plans v1 §6.3, as the ruling leaves them):

- **R1.** Every metered exchange is attributed, when it is counted, to the
  instance that served it, by an identity that is never reused. A host
  that moves to another instance starts a new row.
- **R2.** Every exchange is placed by the UTC hour it completed and keeps
  that through every delay. November traffic flushed in December is
  November's.
- **R3.** The route sums an instance's bytes across all its hosts and
  boxes for the requested month.
- **R4.** Bytes with no instance identity are reported apart and never
  charged to an instance.
- **R5.** One call returns the whole app, wakes nothing and reads no
  instance. Its figures are the bytes and requests counted so far: a lower
  bound, never more than was served.
- **R6.** A read-only role bound to one app that can do nothing else.
- **R7.** `carlos usage --app <a> [--month YYYY-MM]` for operators.

## 3. Decisions at a glance

| # | Question | Recommendation |
|---|---|---|
| D1 | Identity | The instance's own hostname, passed to the meter explicitly, at count time. Answers only for whole UTC months from `from`, the first month after the switch is on with the history verified active (§4) |
| D2 | Hour | The meter keys by the UTC hour the exchange completed; the flush adds it to that hour's date. A failed batch is retried whole, in order, at most once per object, for 24 hours, then dropped (§5) |
| D3 | File | A new family under its own prefix, one object per box, date and app: `usage/instances/<box>/<date>/<account>/<app>.json`. Nothing under `usage/edge/` changes (§6) |
| D4 | Meaning | Counted so far, a lower bound; no completeness claim (§7, Paul's ruling) |
| D5 | Route | `GET /api/cli/apps/{account}/{app}/usage?month=YYYY-MM`; whole UTC months at or after `from`, earlier ones refused; at most 10,000 instances; the memo keyed by account, app and month; `hostsActive()` on every call (§8) |
| D6 | Role | `usage`, outside Admin's union; the one door admits `Exactly(Usage, Instance, Operate, Admin)`; minted by an owner, bound to one app (§9) |
| D7 | CLI | `carlos usage --app <a> [--month YYYY-MM] [--account <a>] [--json]` (§10) |
| D8 | Rollout | Boxes count from the release; route, mint and `from` behind `CONSOLE_INSTANCE_USAGE`, switched on on flagship on 2026-12-14, so `from` is 2027-01-01 and the first look is early January 2027 (§12) |

## 4. The instance identity (D1, R1)

**The identity is the instance's own hostname.** My call, as the
simplest identity the platform supports, because the hostname history
(§1) makes a host never-reused once it is active:

- Every instance create marks its host before the record exists, the
  mark is never deleted, and once the history is active a marked host is
  refused to every later create, by any account or app.
- Instances that hold no data are covered: the history marks by record
  kind, and every instance kind is a data kind. Static and service
  records are exempt, and they are not counted here.
- Custom domains are not instance hostnames: an attached name resolves to
  its primary's route row, so the host recorded is the instance's own
  whichever domain the visitor used, and a domain that moves is counted
  to whichever instance served each request.
- The one way a marked host comes back is an instance restore (#658),
  which returns the same instance to its original owner on the proof its
  own create recorded. Its bytes before and after are one site's.

Revision 1 used the route row's `(host, incarnation)`; it needed the
lifetimes cutover, whose state on flagship cannot be read, and still had
to declare a window around a delete and recreate. A new identity column
was set aside for the same reasons and because it adds a registry column
every box migrates and the census pins.

**The attribution start, `from` (R1-2, R2-1, R2-6).** A host is never
reused only from the history's activation on, and boxes count from their
release, which may be before it. So the console persists where
attribution starts, on a whole month, and the route refuses anything
earlier:

- The first time a serving console of this build holds the history
  verified active (`hostsActive()`: mode active and the start-up check
  passed) with `CONSOLE_INSTANCE_USAGE` on, it writes
  `usage/instances/@from.json` create-only:
  `{"from": "<first day of the next UTC month>", "activation": "<HostsState.At>"}`.
  The history was active when it was written, before `from` began, so
  every hour from `from` on is after activation.
- **`from` is a month start, so it is a date boundary.** Objects are per
  date (§6), and the route reads only dates at or after `from`, so counts
  a box made before `from` are never read, exactly, whatever the boxes
  counted earlier **(R2-1)**.
- **Only a real break moves `from`, and only forward (R2-6).** A break is
  evidence the history stopped vouching: the serving console invalidates
  it itself, or reads it as incomplete or invalidated, or reads it active
  with an `At` other than the recorded `activation` (it was invalidated
  and activated again offline). On a break the route refuses (409), and
  the next time the console holds the history verified active it rewrites
  `@from` by CAS: `from` becomes the first day of the month after that,
  `activation` the new `At`. A start-up check that is merely pending, or
  that failed and is retrying, is not a break: the route answers 503
  meanwhile and `@from` is untouched, so a console restart never costs a
  month already being answered.
- The route answers whole months starting at or after `from` and refuses
  an earlier month with 409, naming the first month it can answer. There
  is no partial answer (Paul's ruling).

**What the meter is told (R1-7).** The two families need two different
hosts for a far-edge alias: the existing family keys it by the request
host, the new one must not attribute it. So `Record` gains one explicit
argument, the instance host: `Record(rt registry.Route, instance string,
requests, bytes int64, hopped bool)`. The existing family still keys by
`rt.Host` exactly as today; the new family counts the exchange only when
`rt.Kind == "instance"`, under `instance`, with `""` meaning "this app's,
not attributable". It stays one method for one exchange, as the meter's
comment requires. The three callers:

- `ServeHTTP` and the demo path pass `rt.Host`: the route row they served
  is the instance's own.
- The far asset catch passes `a.Primary` only when it equals the request
  host, else `""`. An alias it delivers, or a block from an older
  publisher with no `primary`, is unattributable: the block's primary is
  up to an hour old, and a domain moved within that hour must not be
  charged to its old instance (R4).

**Owners.** Each row of the new family is keyed by account, app and
instance host as they were on the route row when the exchange completed,
as `usage.GuardKey` keys protection counts. An instance that changes
hands keeps both owners' bytes apart, and each owner's route sees only
its own.

**Moves.** An instance moved to another box keeps its host; its bytes are
summed across the boxes' objects (R3). A backhauled exchange is counted
once, by the box holding the row, as today (`edge.go` 2734).

## 5. The hour, and how a late flush keeps it (D2, R2)

**Counting.** `UsageMeter` gains a clock (`now func() time.Time`, real by
default, injected in tests) and a second map keyed by
`{hour int64; account, app, instance string}`, `hour` being the Unix hour
of `now()` when Record runs. Record runs once per exchange, after the last
byte, so **an exchange counts whole in the hour it completes**: a
download spanning midnight is never split. Record stays one lock and two
map updates, with no allocation and no I/O. The existing per-host map and
`SetOwner` are untouched.

**Draining.** `Drain` swaps both maps under the lock and returns, in
`usage.EdgeFlush`, a new `Instances` field.

**Writing.** The flush groups a batch's buckets by UTC date and app and
CAS-merges each group into that box's object for the date and app (§6),
adding each instance's requests and bytes to the date's totals. A batch
drained at 00:03 on 1 December holding 23:58 November traffic adds it to
30 November's object.

**Exactly once per batch.** Each agent process draws a random writer id
at start; each batch gets a random id at drain. Each object records, per
writer id, the last batch merged into it (`applied`). **Every writer's
marker is kept for the object's whole life (R3-1):** nothing expires or
removes one, so a writer whose successful PUT lost its answer always
finds its own marker on the retry. The list stays small: an object is
written only within about 25 hours of its date, so it holds one marker
per agent process of that box in that window. The flush keeps a queue of batches not yet fully
written, in drain order:

1. Each tick works the queue oldest first, then the new batch. For each
   object a batch still owes, it reads the object; if `applied[writer]`
   is the batch's id, that part is already in (a write that landed but
   whose answer was lost); otherwise it merges and writes conditionally
   on the ETag it read. A conflict re-reads and checks again.
2. A batch is never merged with another, and a later batch is never
   written to an object while an earlier one still owes it, so
   `applied[writer]` always names the newest batch merged by that writer.
3. Every write is conditional on the ETag just read, so a delayed write
   from an earlier attempt and the retry cannot both land: each batch is
   merged into each object at most once, and while it is queued, at
   least once. The per-writer id keeps this true if two agent processes
   of one box ever overlap.
4. **The drop horizon, a limit on starting writes (R3-2).** No write or
   retry is started for a bucket whose hour began more than 24 hours
   before the tick; such a bucket is dropped, logged with its bytes, and
   counted on the box's status (`instance_usage_dropped_bytes`). This
   bounds the queue at 288 batches, and the last write started for date
   D begins by D+1 23:00, before D's settled time (D+2 00:00). It does not
   bound when a write lands: the store's conditional PUT checks an ETag,
   not a deadline, so a write started in time whose answer was lost may
   still land after D settles. The settled-day cache may then hold an
   earlier body, or an absence, until its six-hour trust runs out and it
   reads the object again. That is a temporary undercount, which the
   lower-bound contract allows (§7); it is never a double count.

Losses are undercounts only: no fault adds a byte twice. A crash or
restart loses the meter's last five minutes and the queue, as the
existing family does today; under Paul's ruling that is a count the
customer is not charged for.

**Clocks.** The hour is the box's clock, as for every box-written usage
object.

## 6. The file, and compatibility (D3)

**A new family under its own prefix (R1-9)**, outside `usage/edge/`, so
the economics sweep's box discovery (`ListDirs("usage/edge/")`) and its
"this box meters egress" rule see exactly what they see today. **One
object per box, date and app (R2-4, Paul's ruling)**:

```
usage/instances/@from.json                               the attribution start (§4)
usage/instances/<box>/<date>/<account>/<app>.json        one app's counts on one box and date
```

```
{
  "v": 1, "box": "<box>", "date": "2026-11-30",
  "account": "<sqid>", "app": "patrix-sites",
  "applied": {"<writer id>": "<batch id>"},
  "instances": {
    "alpha.patrix.site": {"requests": 678, "bytes_out": 123,
                          "hop_requests": 4, "hop_bytes_out": 45},
    "": {"requests": 2, "bytes_out": 900}
  }
}
```

The key `""` is the app's unattributable exchanges (§4). `hop_*` are the
existing subset annotation: inside the totals, never added. Counts are
per date, not per hour: a month is whole dates, so the route never needs
an hour's figure; the hour does its work in placing each exchange in its
date. The account and app path segments are the key-safe forms the
console already uses for app keys (`keySegment`); the body's `box`,
`date`, `account` and `app` must match the key, or the object is refused.
Only an app with traffic in a flush gets a write; an idle box writes
nothing.

**Why a separate family, not a field on the old day file.** That file
is rewritten whole by whichever binary runs on the box, so a rollback
would drop a new field from the day, and its prefix is the economics
sweep's discovery prefix. By "the consumer list is everything that parses
the shape", the new family has three consumers, all new: the route, the
settled-day cache and the flush itself (§12).

**Compatibility.**

- Everything under `usage/edge/` is unchanged in shape, meaning and set
  of objects: same keys, same dating by flush, still skipping empty
  flushes. Tests pin the old day file's bytes and the economics meters
  for a fixed traffic script, including a box that writes no old day at
  all (T10).
- `usageDayDate` gains the new family, so a settled object is kept like
  the others. The last write to date D is started by D+1 23:00, before
  D+2 00:00; one that lands later is picked up when the cache's copy
  expires, six hours at most (§5, R3-2).
- Boxes write the deployment bucket under any key today (region-host's
  `deployment_bucket_arn/*` grant), so no IAM changes. Fleet boxes would
  write under `fleets/<fleet>/usage/instances/`, which the route never
  reads.

**Sizes and the readers' bounds (R1-8, R2-4, R3-3).** An object holds
one app's rows only, so no other app can grow it. A row's size depends
on its hostname and the width of its counters; measured by serialising
the shape above compactly (`encoding/json`):

| Fixture | Bytes a row | Rows under 1 MiB (kept in cache) | Rows under 8 MiB (read cap) | 10,000 rows |
|---|---|---|---|---|
| 25-character host, 10-digit counters (a `patrix-sites` instance) | about 128 | about 8,100 | about 65,000 | 1.3 MB |
| 32-character host, 12-digit counters | about 143 | about 7,300 | about 58,000 | 1.4 MB |
| 144-character host, 19-digit counters | about 283 | about 3,700 | about 29,000 | 2.8 MB |
| 253-character host (the longest valid), 19-digit counters | about 392 | about 2,600 | about 21,000 | 3.9 MB |

So within the route's cap (10,000 instances, §8) an object is always
under the 8 MiB read cap, even at the longest hostnames and widest
counters: no app within the cap can be refused for its size. Whether an
object is kept in the cache depends on its hosts: a `patrix-sites`-shaped
app is kept up to about 8,000 instances on one box and date, an app of
long hostnames up to about 2,600. Past that its settled objects are
re-read on each uncached call (§13). The builder pins the table with a
fixture test (T9), not with an estimate.

## 7. What the figures mean (D4)

The route's figures are **the bytes and requests counted so far** for
the month: a lower bound on what the instances served, never more
(Paul's ruling). A count is missing when a box crashed before a flush,
could not write for 24 hours, or ran an older release; it is never
counted twice (§5). The answer makes no claim of completeness and has no
freshness field of its own beyond `read_at`, the time the console read
the objects. Counts reach the objects within a flush (five minutes) and
the route within its memo (60 seconds).

plans v1 already reads it this way: a stored figure only rises, and the
site is restricted only on bytes actually counted, so a missed count
favours the customer.

## 8. The route (D5, R3, R4, R5)

```
GET /api/cli/apps/{account}/{app}/usage?month=2027-01
200
{
  "app": "patrix-sites",
  "month": "2027-01",
  "from": "2027-01-01T00:00:00Z",
  "to": "2027-02-01T00:00:00Z",
  "instances": [
    {"host": "alpha.patrix.site", "bytes_out": 123, "requests": 678,
     "hop_bytes_out": 45, "hop_requests": 4}
  ],
  "unattributed": {"bytes_out": 900, "requests": 2},
  "total": {"bytes_out": 1023, "requests": 680},
  "read_at": "2027-01-14T13:05:41Z"
}
```

- **The gate, on every call (R1-6).** `instanceGate` (persons who are
  members, or a role the door admits, with its per-credential limiter),
  then the hostname history: the route answers only while `hostsActive()`
  holds and the active state's `At` is `@from`'s `activation`. While the
  start-up check is pending it answers 503 with `Retry-After: 60` ("the
  hostname history is still being checked; try again in a minute"). A
  break (§4), or a console with host claims, which never activates the
  history, is 409 ("this console's hostname history is not active, so
  bytes cannot be tied to one instance"). Both checks run before the memo
  is consulted. Before `@from` exists the route answers 409 ("counting by
  instance has not started").
- **One app, whole UTC months at or after `from`.** `month` defaults to
  the current UTC month. A malformed or future month is 400; a month
  starting before `from` is 409, naming the first month it can answer.
  The answer sums whole dates of the month up to today.
- **What it reads.** One LIST of `usage/instances/` for the boxes, then,
  per box and date of the month up to today, the app's object, from the
  console's own store (the root boxes the economics sweep reads). No
  record, registry row or instance, and it wakes nothing. A missing object
  is a box that served none of the app's traffic that day.
- **Instances** are listed by host, summed over boxes and dates, sorted by
  host. Only instances with traffic in the month appear; a deleted
  instance still appears, since its host is never reused. The `""` row is
  `unattributed`; `total` is both together.
- **A cap, no paging.** At most 10,000 instances (about 1.1 MB of JSON);
  past that, 409 "this app has more than 10,000 instances with traffic
  this month; ask for paging".
- **An unreadable object is an error, not a smaller figure.** An object
  that exists but cannot be read or parsed, fails its key check, or is
  over the 8 MiB read cap makes the answer a 503 with `Retry-After: 60`,
  logged and filed as a failed job, so a figure never drops because of a
  read fault.
- **The memo (R1-1).** The answer is memoised for 60 seconds under the
  key `(account sqid, app, month)`, the account sqid being the one the
  gate resolved, as the analytics memo keys (`analyticsview.go` 477). The
  gate and the history check run before every memo hit.
- **Registered** only while `CONSOLE_INSTANCE_USAGE` is true (a
  `routeGate`), so it 404s until then.

## 9. The role (D6, R6)

`svcrole.Usage Role = "usage"`, following the `domains` role's shape
(`2026-11-28-domain-resale-design.md` §4.1, not built yet; nothing here
depends on it):

- **Outside Admin's union.** `Allow` panics on Usage, as on Run and
  Platform. Its one door is registered with `Exactly(Usage, Instance,
  Operate, Admin)`: the analytics read's holders plus Usage. Those three
  can already read an app's analytics, logs and errors, so admitting them
  adds nothing; keeping Usage out of the union means no later `Allow(...)`
  registration can give a usage credential a second door.
- **Bound to one app.** The mint requires `--app`, as Deploy and Run do,
  and the gate refuses another app with the neutral 404.
- **Minted by an owner**, through the existing services doors
  (`POST /api/cli/services/{account}`, owner-gated, which no credential
  reaches), and refused while `CONSOLE_INSTANCE_USAGE` is off.
- **Persons** are not role-gated: any member of the account reads it.
- **Pinned.** `svcroutes_test.go`'s intent list gives Usage exactly this
  door; a test asserts no `Allow` set carries Usage; `closedDoors` and
  `mintDoors` stay closed to it; `TestInstanceRoleMatchesTodaysAppTokenReach`
  gains this door for Instance; `carlos services create --role` and
  `roleNames()` list it.

For Patrix: `carlos services create --role usage --app patrix-sites
--account patrix patrix-home-usage`, kept in the root's secrets as
`PLAZA_USAGE_TOKEN`, apart from the provisioning credential (plans v1
§6.3 item 6).

## 10. The CLI (D7, R7)

```
carlos usage --app <app> [--month YYYY-MM] [--account <sqid|name>] [--json]
```

A new `clireg` node (`usage`, customer audience) beside `analytics`, with
its `parity/parity.tsv` row (`gap`: a console view is later) and a
heading in `docs/site/cli.md`, in the same branch. It returns errors, not
`log.Fatal`. `--json` prints the route's answer as is. The human output
leads with the state:

```
patrix-sites, January 2027, counted so far (14 Jan 13:05 UTC)

  Instance               Sent      Requests
  alpha.patrix.site      14.2 GB   1,204,331
  beta.patrix.site       312 MB       40,112
  Not tied to a site     1.1 MB           88

  2 instances, 14.5 GB sent, 1,244,531 requests
```

A month before `from` says when counting by instance starts ("Counting
by instance starts on 1 January 2027"). The wording is a sketch: the
output gets the UX pass and Luna's copy review before it is built, and
its strings land with an `approved_*_copy_test.go`.

## 11. Tests

Unit (fake clock, `release.DirStore` or a fault-injecting store):

- **T1, November flushed in December** (the consumer's test). Exchanges
  complete at 23:58:30 on 30 November; the drain runs at 00:03 on 1
  December. They are in 30 November's object, in `month=2026-11`'s answer
  and not in `month=2026-12`'s.
- **T2, late and retried.** The 00:03 write fails twice; the 00:13 tick
  writes it. Still November's, counted once.
- **T3, lost answer and overlap.** The store applies a PUT and returns an
  error; the retry sees `applied[writer]` and writes nothing. A delayed
  first attempt racing the retry: exactly one lands. Two writer ids on one
  box: neither's check is fooled by the other's batch.
- **T4, ordering.** Batches X and Y pending for one object are applied X
  then Y, never Y while X is pending.
- **T5, never twice.** A randomized simulation over failures, lost
  answers, delayed landings, overlapping writers, restarts and the drop
  horizon checks after every step that each object's totals never exceed
  what its batches counted, and equal it once nothing is queued, nothing
  was dropped and no write is outstanding. It also checks that every
  writer marker ever written to an object is still in it (R3-1), and that
  no write or retry is started for a bucket past the drop horizon
  (R3-2); a delayed landing after the horizon is allowed and must not
  break the first check.
- **T6, a spanning response** completes after midnight and is counted
  whole in the new day.
- **T7, `from` (R2-1, R2-6).** `@from` is written only with the history
  verified active and the switch on, as the next month's first day; a
  month before it is 409; counts written before `from` on its own boxes
  never reach an answer. A start-up check that fails and then passes
  leaves `@from` and its answers unchanged (503 meanwhile). A
  self-invalidation, a read of incomplete or invalidated, and an active
  state with a new `At` each move `from` to the month after the next
  verified-active hold, never back.
- **T8, the route.** Identical app names in two accounts never share a
  memo entry (R1-1); a pending start-up check is 503 and a break 409, on a
  memo hit too (R1-6); read failure, parse failure, a key mismatch and an
  object over the read cap are 503; the cap answers 409; another app's
  bound credential is 404; the switch off is 404.
- **T9, object bounds (R2-4, R3-3).** Another app's traffic never
  enlarges an app's object. A fixture test serialises the §6 table's four
  shapes and pins their bytes a row; at 10,000 rows of 253-character
  hosts and 19-digit counters the object is under the 8 MiB read cap.
- **T10, compatibility (R1-9).** For a fixed traffic script the old day
  file's bytes, the set of `usage/edge/` directories and the economics
  sweep's meters (`EgressMetered` included) are identical before and
  after, including a box that served nothing.
- **T11, identity and attribution (R1-7).** An instance that changes
  owner keeps two rows; a static route is not in the new family; a far
  alias delivery is under the request host in the old family and `""` in
  the new; a far delivery of the primary is attributed; a domain moved
  mid-hour splits at count time.
- **T12, the role.** As §9, plus the parity and docsite tests for the
  CLI.
- **T13, the meter under `-race`** (`internal/edge` is in `make race`).

End to end: one edge with a real meter serving an instance and an alias,
a flush across a midnight the test's clock crosses, and the console route
reading the result.

## 12. Rollout, the switch and review (stopping rules 5 and 6)

**One slice, one merge**: box counting, the family, the route, the role
and the CLI land together (rule 6).

**The switch.** Boxes count from the release that carries this.
`CARLOS_INSTANCE_USAGE=off` in a box's `host.env` stops its writes (an
emergency stop; its traffic then goes uncounted, which favours the
customer). The route, the role's mint and the writing of `@from` are
behind the console setting `CONSOLE_INSTANCE_USAGE=true`; switched off,
the route 404s and the mint refuses `--role usage`, and the boxes keep
counting.

**Prerequisite.** The console's hostname history is verified active.
Flagship's is active. Dev's is not known; dev is switched on only if
`carlos system hosts-used status` there says active.

**Dates** (rule 5):

| When | What |
|---|---|
| 2026-11-29 | design reviewed: Astra rounds 1 to 3, ready after round 3's fixes (applied) |
| by 2026-12-08 | built, reviewed (per-task Astra on the meter, the flush and the role, since they touch billing and root, rule 3; one whole-branch review), merged |
| 2026-12-09 | dev, only if its history is active: boxes rolled, switch on |
| 2026-12-14 (Mon) | flagship: release rolled to every box, the console switched on (writing `@from` = 2027-01-01), `patrix-home`'s usage credential minted on the `patrix` account; each step on Paul's go (production approval rule) |
| 2027-01-01 | the first month counted; Patrix enforces from here |

**What Paul sees first:** early in January 2027, `carlos usage --app
patrix-sites` on flagship listing each site's bytes and requests for
January so far. From 2026-12-14 until then, the same command says
counting by instance starts on 1 January 2027.

**Census (R2-7).** `internal/edge`, `internal/host` and `internal/usage`
are in the root binary, so the branch carries a census card and an
independent reviewer from the other family (Astra) gives the verdict on
#280. The change adds writes and one new read in the root binary, which
the card claims:

- **What is read:** the box's own count objects,
  `usage/instances/<box>/<date>/<account>/<app>.json`, in the deployment
  bucket (or a fleet's rebased prefix), by the agent's usage flush, before
  each conditional write.
- **Who writes them:** the agent processes of the same box label, through
  this flush. The deployment bucket's `*` grant lets any platform box
  write any key, the same exposure the old `usage/edge/` family has;
  tenants, apps and their credentials cannot write there, and a fleet
  box's store door confines it to its fleet's prefix.
- **What is checked:** the body parses as v1 and its `box`, `date`,
  `account` and `app` match the key; anything else stops that object's
  write, is logged, and leaves the batch queued until the drop horizon.
- **What it decides:** only whether a batch is already merged
  (`applied[writer]`) and the totals the merge adds to. A forged object
  could make the box skip a batch (an undercount) or carry false totals;
  it can open, run or follow nothing, and decides nothing outside these
  objects. The console reads `@from.json`, which only the console writes;
  the console is outside the census scope.

Revision 3's seal objects and clean-exit record, and the reads they
needed at start-up, are gone with the cut.

**Code health.** `Record` gains one argument at its three call sites;
the far catch decides its instance host in one place. The family goes in
a new `internal/usage/instances.go`, the queue in
`internal/host/usage_loop.go`, the route in a new
`internal/console/apiusage.go`.

## 13. Cost

Counted against the settled-day cache's real policy (1 MiB bodies, six
hours' trust, 64 MiB in all):

- **Boxes.** Per five-minute tick, one GET and one PUT for each app that
  had traffic on that box in the tick. A box serving mostly `patrix-sites`
  writes a few objects a tick; an idle box writes nothing. The cost grows
  with apps served per box, as the analytics flush's one write per app
  already does.
- **The route, current month (R3-3).** One LIST a call, and per box and
  date one GET, whether or not the object exists. The cache trusts a
  settled entry (an absence included) for six hours, then reads it again,
  and the unchanged economics pass does not refill this family. So
  `patrix-home` reading hourly with six boxes near the end of a 31-day
  month costs about 288 GETs a day for the unsettled dates (6 boxes x 2
  dates x 24 calls) and about 696 for the settled ones (6 x 29 dates x 4
  reads a day): about 1,000 GETs and 24 LISTs a day, growing with boxes
  and with the day of the month.
- **Objects the cache does not keep.** A settled object over 1 MiB
  (§6), or any object when the cache's 64 MiB is under pressure, is read
  on every uncached call: up to 24 a day per such object.
- **Older months.** Dates before the first of last month are never kept
  (`usageDayFirstKept`), so each uncached call for such a month reads
  every box and date: about 190 GETs for six boxes and a whole month. The
  consumer reads the current month only (plans v1 §6.4); an operator's
  `--month` for an old month pays this once a minute at most (the memo).
- **Memory.** The pending queue holds at most 24 hours of buckets.

## 14. Non-goals

- Any claim of completeness or freshness beyond `read_at` (Paul's
  ruling).
- Re-dating or de-duplicating the old day files, or changing the
  economics sweep or `planmeasure.go`'s account bandwidth. Moving account
  bandwidth onto the new family is a possible follow-up.
- Fleet boxes, and consoles whose history is not active.
- Any month before `from`, and any partial month.
- A platform-side cap or enforcement. The consumer enforces.
- Inbound bytes (uploads), an instance's own egress, mail.
- A breakdown by path, kind or cache hit.
- Per-hour answers or arbitrary ranges.
- Paging past 10,000 instances.
- Persisting the meter or the queue across a restart, or a final flush
  at shutdown (a lost count is the customer's gain).
- A console page; the parity row is a gap until one is asked for.

## 15. Open questions for Paul

None. Paul's ruling (§2) settles the round-2 family; the dates stand
(coordinator, 2026-11-29), and each production step needs Paul's go.

## 16. Review history

**Revision 2** (2026-11-29, before review): identity changed from
`(host, incarnation)` to the host, on the finding that flagship's
hostname history is active. Not a round.

**Round 1** (Astra, on `e06a5d3ed`,
`CODEX-FINDINGS-instance-usage-spec-R1.md`): NOT READY, five P1 and four
P2. Resolved in revision 3 (`61916be97`):

| Finding | Fault family | Resolution in revision 3 |
|---|---|---|
| R1-1 P1, memo key across accounts | Tenant isolation across cached responses | Memo keyed by account sqid, app and month; gate and history checked before every hit |
| R1-2 P1, identities reused before activation | Identity validity at count time | A persisted attribution start, `@from`; months before it refused |
| R1-3 P1, watermark over an unwritten batch | The answer's completeness claim | Seals following the committed prefix |
| R1-4 P1, totals and watermark from different snapshots | The answer's completeness claim | Seals written after counts, read before them |
| R1-5 P1, present health for past completeness | The answer's completeness claim | Per-hour seals and candidate boxes |
| R1-6 P2, mode without verification | Identity prerequisite enforcement | `hostsActive()` on every call and memo hit |
| R1-7 P2, meter cannot carry two hosts | Attribution metadata at the meter boundary | `Record` takes the instance host explicitly |
| R1-8 P2, sizes over the cache limits | Storage size and reader bounds | Per-date totals in 16 shards |
| R1-9 P2, idle objects change economics discovery | Shared-prefix compatibility | New family under `usage/instances/` |

**Round 2** (Astra, on `6af091c2b`,
`CODEX-FINDINGS-instance-usage-spec-R2.md`): NOT READY, three P1 and four
P2, and stopping rule 2 on the completeness family (R1-3 to R1-5, then
R2-2, R2-3, R2-5). Paul ruled the same day to cut completeness (§2).
Revision 4:

| Finding | Fault family | In revision 4 |
|---|---|---|
| R2-1 P1, a partial answer cannot exclude counts before `from` | Identity validity at count time | Removed by the cut (no `partial=1`); what remains is resolved: `from` is a month start, so a date boundary, and pre-`from` objects are never read (§4, T7) |
| R2-2 P1, absent usage does not prove a box served nothing | The answer's completeness claim | Removed by the cut: no completeness claim, no candidate boxes; a box that never wrote is an undercount |
| R2-3 P1, one writer seals while another owes counts | The answer's completeness claim | Removed by the cut: no seals. Per-writer exactly-once is kept (§5, T3, T5) |
| R2-4 P2, hash shards share apps | Storage size and reader bounds | Resolved by Paul's ruling: one object per box, date and app (§6, T9) |
| R2-5 P2, a clean restart loses its hour's seal | The answer's completeness claim | Removed by the cut: no seals, no clean-exit record |
| R2-6 P2, a pending start-up check advances `from` | Identity validity at count time | Resolved: only a real break moves `from`, judged by the mode and by `HostsState.At` against `@from`'s recorded activation; a pending or retried check answers 503 and touches nothing; the "records no time" claim is corrected (§1, §4, T7) |
| R2-7 P2, the census statement omits new reads | Census accuracy and root-input review | Resolved: the flush's read of its own objects is inventoried with its writers, checks and effects for the card (§12) |

Identity validity recurred in rounds 1 and 2 (R1-2, then R2-1 and R2-6).
Under the cut it rests on one rule in one place, `@from` at a month
start moved only by a real break, held by T7.

**Round 3** (Astra, on `a7d04abc1`,
`CODEX-FINDINGS-instance-usage-spec-R3.md`): READY AFTER FIXES, no P1,
three P2. Round 2's findings: R2-1, R2-6 and R2-7 resolved; R2-2, R2-3
and R2-5 removed by the cut; R2-4 partly, its sizing finished as R3-3.
Revision 5 applies the three fixes without another round, as Astra
directs:

| Finding | Fault family | In revision 5 |
|---|---|---|
| R3-1 P2, writer expiry lacks its metadata | Batch deduplication and retry-state retention | Every writer marker is kept for the object's life; no expiry (§5, T5) |
| R3-2 P2, the horizon cannot bound when a PUT lands | Write timing and settled-cache assumptions | The horizon limits starting writes; a late landing is a temporary undercount the cache picks up within six hours; T5's landing-time assertion removed (§5, §6, T5) |
| R3-3 P2, size threshold and daily reads overstated | Storage size and reader bounds | Sizes from a serialised fixture over hostname length and counter width, pinned by T9; reads budgeted for the cache's six-hour trust, oversized objects and older months (§6, §13, T9) |

**Reviewed: rounds 1 to 3; ready after these fixes.** The build still
needs its census card and the independent census review (§12), and the
per-task reviews rule 3 asks for.
