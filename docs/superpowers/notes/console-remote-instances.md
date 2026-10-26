# Console app pages: instances on other boxes

Branch `console-remote-instances`, 2026-10-25. Console only: no wire
change, no box release.

## The problem

Every app page and the account app list built their instance rows from one
place: `Assemble`, which opened the console box's own `/data/registry.db`.
An instance whose route lives on another box was invisible. Moving an
account's instances to another region (or creating one there) left its app
pages saying "No instances yet", with no metrics and a 404 on each
instance page. A comment in `apistatusinstances.go` already described the
trap and called it inert because production was single-box. It stopped
being inert when the AU and UK boxes started hosting instances.

## The fix

`Assemble` takes an optional remote source. Page views build one with
`Server.remoteSource` (`internal/console/remoteinstances.go`):

1. **Rows.** For each of the viewed account's apps, the app's instance
   records are read, and each record whose host has no row in the console
   box's registry becomes a `RouteView` (plus its parallel `DomainView`).
   A host the registry has, under any account, keeps its local row: the
   local row is authoritative for Status, Unit, Backing, Caps and the
   mismatch review. Rows stay in host order.
2. **Live state.** Version, database size, the host's own DNS and
   certificate reading, the custom domains routed to it, and whether it is
   awake come from the box reports (`status/boxes/*.json`). A remote row's
   Status is `ready` when a fresh box reports the host, and `pending`
   ("Setting up") when every box was read and none does. Its process state
   is known only from a report whose rollout names this account and app.
   Without one (an incomplete read, a record on a customer fleet, or an
   older box's report that names no tenant) the row's health is "Can't tell
   right now", the console's existing wording, and the Overview verdict
   says the same. It is never guessed as Asleep, Not responding or Serving,
   and a static-only app is not "Served" or "All good" on no evidence. A
   host the box reports held down after a failed hold-mode build
   (`AttemptDown`) is "Failed", the local rows' word, and makes the
   Overview "Needs attention"; a host mid-start or mid-stop (`Transient`)
   is "Can't tell right now", never healthy sleep.
3. **Metrics.** A remote row joins readings only from the one box whose
   report was accepted for it and names this account and app
   (`RouteView.metricsBox`, enforced in `ownerAppMetricsFrom`). A row with
   no such report joins none. The host name alone is not this tenant's:
   another box may serve the same name for someone else, and its samples
   must not land here. A remote row carries no `Unit`, so the allowlist
   gains the host and nothing a record can name. `carlos instances list`
   applies the same rule.

   Readings are also bounded in time by the record's `created_at`. A unit
   name derives from the hostname, and a hostname can have had another
   tenant earlier in the 48-hour window, on the same box. Graphs are redrawn
   from the owner's samples only (the memory graph scaled to the owner's own
   peak), a current sample older than `created_at` is not shown, and a
   remote row with no `created_at` shows nothing. The same leak existed for
   local rows (a reused hostname on the console's box), so local rows with
   an instance record are bounded by that record too, and a provisioned
   local row whose record cannot be read (a failed listing, an unreadable
   record) has an unknown start and shows nothing. Only a hand route with
   no record keeps its whole window, as before: no record says when its
   tenancy began. The bound reads only the record, never the registry's
   `created_at` column. The metrics box label and the status box label
   are the same (`status.Label(machineID)` on platform boxes); if they ever
   differed, remote rows would lose their readings, not gain someone
   else's.

### The tenant boundary

- A remote row exists only for a record under `apps/<viewed account>/<app>/`
  whose body names that account and app (`provision.GetRecord` checks the
  path; `addRemoteRows` checks again).
- The box maps are keyed by host and carry no tenant. They are joined only
  for hosts this account's records name, and a box whose rollout report
  names another account or app for the host is not joined at all (the R18
  rule `boxJoin.rollout` already applies). When two fresh boxes report one
  host (a move in flight), a report naming this tenant beats one naming
  none, then the freshest wins. The page shows one row.
- `assembleOverview`'s cross-account guard is unchanged: every count still
  skips rows whose `Account` is not the viewed account, and remote rows are
  stamped with it only after the checks above.

## Page by page

| Page | Change |
|---|---|
| Account app list | Remote rows count: URL, "Deployed", version. |
| Overview | All tiles, the verdict and the flow diagram see remote rows. The Database tile reads the shared box-report read; a remote row's size comes from the one report it joined. |
| Running | Remote rows with health from the sweep, or from the box's "awake" when the sweep has no sample yet. No restart button on remote rows. |
| Instance page | Finds remote hosts (no 404). Aliases come from the box report. |
| Deployments, Releases | Counts and canary followers include remote rows. |
| Settings, Domains | Remote hosts are listed with the box's DNS status and certificate date. |
| Fleet tab | "Apps on the shared fleet" also counts apps with a record not placed on a customer fleet. |
| `channelHosts` | The canary-retire guard also counts instance and sidecar records whose channel matches, and refuses while the app has not settled (Round 3, below). They are read strictly and live from the bucket, never through the record view, because this is the reader whose "nobody" deletes a pointer. A failed listing, a listed record that will not read (even one deleted between the listing and the read), or more records than the cap refuses the retire. |
| `carlos instances list` | A record with no local row takes its health from its box report and the sweep, instead of always "Setting up". Same cause, same fix. |

## What stays local, on purpose

- **Route status** (`issuing`, `failed`, `last_error`) for remote rows. The
  box report does not carry it, so a remote row is `ready` or "Setting up"
  as above. An additive `route_status` map in `BoxMetrics` would close this
  but needs a box release.
- **The account-mismatch banner.** `appAccountReview` is about local rows
  stamped with another account, which only the console box's registry can
  show. Its two whole-app claims now count remote rows: "No instances yet"
  is not shown while the app has remote instances, and "this app is not
  deploying" (`AllMismatched`) needs no remote instances either.
- **The restart button.** `handleBrowserRestart` acts on the console box's
  registry. Remote rows are not restartable from the page until the button
  goes through the bucket `restart-scope` door. `carlos restart --host`
  already works for any box.
- Customer fleets, `appPlacementSection`, `carlos routes` and the plan-cap
  checks (`onOwnBoxes`) are unchanged.
- **Remote sidecars** do not get rows (sidecar records are not read for the
  pages). `channelHosts` does count them.
- **Hand routes on other boxes with no record** are still not shown. The
  edges files' per-host `account` and `app` could cover them later.

## `carlos status --instances` and economics

Not the same fix, so not in this branch. `status --instances`,
`censusPass`, `fleetMeters` and `statementsPass` attribute usage by joining
fleet-wide readings to the console box's registry, so a remote tenant's
usage reads as platform overhead. That is a billing question and wants its
own design (the edges files already carry `account` and `app` per host). It
is filed as an amadan discussion.

## Request budget

- **Steady state, nothing changing:** 0 new requests per box per day and 0
  new console requests. No loop, no poll, no box change.
- **Per page view (people browsing only):**
  - Records: 0 when the change-index record view is armed and its latest
    snapshot is Complete (the flagship console). The page reads the
    snapshot without refreshing it; the run and seed sweeps keep it within a
    pass. Unarmed: 1 LIST plus 1 GET per record of the app (local rows read
    their record too, for the metrics bound), the read the Logs tab always
    made. There is no cap: every record is read, so no instance is ever
    dropped from the pages.
  - Box reports and edges files: 1 LIST plus 1 GET per box each, held console-wide for 60 seconds
    (10 seconds after a failed or incomplete read), timed from when the load
    finished. One load at a time; a view waiting behind a slow load stops
    waiting when its own request ends. Boxes rewrite their reports every five
    minutes, so nothing is lost. That caps it at one read a minute however
    many people browse: at 4 boxes, at most 5 requests a minute and 7,200 a
    day under continuous browsing, 0 when idle. The Overview's Database tile
    used to make this read on every view; it now shares the cached one, so
    the Overview costs less than before.
  - Metrics: unchanged (shared in-process cache).
  - `channelHosts`: 1 LIST plus 1 GET per instance record, plus the same for
    sidecar records, per canary create or retire; when no record names the
    channel, 2 modification-time LISTs, one console audit query and the
    shared box-report read. Write doors only.
- **Pinned by `TestRemoteInstanceRequestBudget`:** an armed Overview view
  makes 1 LIST and 2 GETs of box reports (two boxes) and no record reads; a
  second Overview, Deployments and the account app list within the minute
  make none; after the minute the Overview reads once more; unarmed, the
  Overview makes 1 record LIST and 1 GET. The Running tab's region note
  (`appDefault` through `liveEdges`), the instance page's rollout join and
  Settings' domain readings make box-report reads of their own that predate
  this change and are unchanged.

## Tests

`internal/console/remoteinstances_test.go`. Two boxes and one bucket:
instances are created through the console's create door, minted by each
box's `provision.Reconcile`, reported by `status.CollectBox` over each box's
own registry and written with `status.WriteBox`, with a metrics chunk in the
sweep's shape. Pages are driven through the HTTP server with a real
session. Covered: account home, Overview tiles, Running, the instance page,
Deployments, Settings domains, the Fleet count and `instances list`; a
same-named app in another account on the same box, report and metrics chunk
(nothing leaks, either way round); the local row winning during a move; a
report naming another tenant; stale and incomplete reads; canary retire
refused for a remote follower and fail-closed on an unreadable record;
`channelHosts` over instance and sidecar records and failing listings; and
the request budget.

The rollout report in the test is built from each box's own registry rows,
because the real one comes from the agent's scheduler, which the console
package cannot run.

Mutations run against the account filter, the R18 check, the local-row
rule, the records' account scope, every branch of `channelHosts` and the
cache were all caught. One survivor is equivalent: `awake` is only ever set
from a rollout entry, which always sets `tenantKnown`.

## Round 1 review (Astra, f2b993c3)

Four findings, all fixed, each with a test that failed on f2b993c3
(`internal/console/remoteinstances_round1_test.go`):

1. A rejected report's readings still joined, because the metrics
   allowlist took the host name alone. Readings are now pinned to the
   accepted, tenant-named report's box (Metrics, above).
2. Unknown remote state rendered as Asleep, Not responding or Serving. It
   now renders "Can't tell right now" (Running row, instance page, `carlos
   instances list`), counts as neither up nor asleep, and the Overview
   verdict and tile say they can't tell.
3. A load that timed out was published already expired. Reads are now
   timed from completion, incomplete reads get the failure TTL, and waiting
   is cancellable.
4. The 500-record cap silently dropped instances. The page reader now
   reads every record, and only the records it shows.

## Round 2 review (Astra, 02edd585)

Three findings, all fixed, each with a test that failed on 02edd585
(`internal/console/remoteinstances_round2_test.go`):

1. A previous tenant's metrics history under the same hostname reached the
   new owner's graphs. Readings are bounded by the record's `created_at`
   (Metrics, above), local rows included.
2. A remote instance held down after a failed hold-mode build read as
   healthy "Asleep". It now reads "Failed" and counts as needing attention;
   a transient one reads "Can't tell right now". Astra's note that a
   static-only app with unknown remote state still read "All good" and
   "Served" is fixed with it.
3. (Superseded by the simpler rule in Round 3, below.) Canary retire
   missed a remote follower whose record had moved to
   another channel but whose box had not converged. Box reports do not
   carry a host's channel, so the guard uses builds and time. A record on
   another box is a possible follower of the retiring channel when a fresh
   report of its box, naming this account and app, still shows the host on
   the retiring channel's build (and its new channel points elsewhere),
   whatever the record's age; or when the record changed within
   `channelSettle` (15 minutes), or has no modification time, unless such a
   report shows the host on its new channel's own build. When both channels
   point at one build no report can tell them apart, and only the window
   decides. An unreadable retiring pointer, a store without modification
   times or a failed listing refuses. Fifteen
   minutes is three status snapshot periods, the fleet's own staleness
   rule (`status.BoxStale`): boxes converge record changes within seconds
   of the serial bump, and one that has not done so in that time is one the
   fleet already treats as dark. The guard is deliberately conservative: a
   remote record created or edited in the last 15 minutes, with no fresh
   report yet, also holds a retire back, and the refusal names it with the
   existing "still has a host following it" wording. Local hosts are read
   off their registry row and are never held by the window. A store that
   cannot list modification times (both real stores can) refuses.

The Codex census review of the round 2 tip (d09ea830) escalated four
gaps in these fixes, all closed before CI: an unknown local start fell
back to the whole window; a record missing from the modification-time
listing counted as settled; an unreadable retiring pointer read as "no
build"; and record age alone was taken as convergence even while the box
reported the retiring build.

## Round 3 review (Astra, 18b5884b)

Paul ruled to keep the 15-minute window for the same-build case. Astra's
remaining findings were fixed, and the retire guard was simplified to one
conservative rule.

1. A box report with no tenant identity for a host (no rollout entry) now
   contributes nothing: no version, size, domains, certificate date or
   readings. The host's state is "Can't tell right now", and it is never
   "Setting up" while some box serves it. The Web addresses tile no longer
   calls a domain with no reading "DNS & certs OK"; it says the existing
   "no data right now". A held-down instance with a sample from before its
   failure is no longer counted as reporting.
2. The retire guard no longer tries to prove convergence from builds.
   Retiring channel C of an app is allowed only when no route on the
   console's box and no instance or sidecar record names C, and the app has
   settled:
   - no record was created or changed in the last `channelSettle` (15
     minutes), and none is missing from the modification-time listing or
     listed with no modification time;
   - no record was deleted in that time. The change index carries no
     times, so deletions are dated by the console itself: every record
     deletion the console makes (`retireHostRecord`, `retireClaimHostRecord`
     including claim recovery, the ordinary delete's `deleteRead`, seed
     cleanup's `finishSeedOnce`, the owner's purge, the claim purge and
     the temporary-app expiry purge) notes the app in memory before deleting
     anything (a note that cannot fail to be
     written, unlike the best-effort audit row). Memory does not survive a
     restart, so a console refuses every retire for `channelSettle` after
     it starts. The audit log is read as well, and an unreadable one, or
     one too busy to look back that far, counts as a recent deletion;
   - every box report was read; and
   - no fresh box report names this account and app for a host that no
     record names. That covers a deletion made behind the console's back,
     and a route a box has not yet dropped after its record went. It also
     holds a retire for an app with a hand route on another box, which
     could be following the channel and whose channel nobody can see.

   Records of hosts on the console's own box count like any other, so a
   local route never stands in for a remote copy. The refusal is the
   existing "Could not verify no hosts follow this channel — try again."
   sentence, shown as a flash. A clearer sentence that names the wait would
   be new copy, for Luna. The cost: a retire right after any record change,
   or in the first 15 minutes after a console restart, waits up to 15
   minutes. A record deleted directly from the bucket, behind every
   console door, is caught only while a box still reports its host.

## Round 4 review (Astra, d8f11e4f)

1. **Successor samples.** A remote row's readings are now bounded on both
   sides: from the record's `created_at` up to when the box report it joined
   observed the host as this account's: the generation of the box report
   whose rollout entry names this account and app. An identity from the
   edges file alone joins no readings at all: the box rewrites that file
   only when something changes and publishes it independently of its
   report, so nothing dates when its owner last held. A
   hostname can change hands on the same box while the console still holds
   the old ownership, and a newer sample may then be the successor's. The
   current reading is the newest sample inside the window, and nothing at
   all if that sample is older than the metrics fresh window (8 minutes). A
   remote row's reading therefore lags by up to one status snapshot period
   (5 minutes). A report generated before the record existed
   joins nothing. Every console deletion also invalidates the held box
   reports (a load already in flight cannot put its older result back) and makes the pages read that app's records from the bucket, not
   the record view's snapshot, for `channelSettle`.
2. **Records created between the retire listings.** The modification-time
   listing refuses any record key the follower read did not see. There is
   no lock that record writes take (the app-mutation runner is a claim-mode
   admission, not a lock), so the retire door takes the app's record keys
   and modification times before its check and again just before deleting
   the pointer, and refuses on any difference. The delete is conditional on
   the pointer the check read, re-read just before, so a promotion or a
   removal meanwhile refuses. A record written in the instant between that
   last comparison and the delete reaches its box only after the serial
   bump, by which time the pointer is gone: no different from creating an
   instance on a channel nobody promoted, which the create door allows. No
   restore is attempted after the delete: the store cannot tell "deleted the
   revision read" from "already gone", so putting bytes back could
   resurrect a pointer someone else removed.
3. **Identity for every route kind.** The rollout report covers only the
   routes the rollout manages (never statics, non-hibernating instances or
   unit-backed routes). Each box's edges file publishes the account and app
   that own every host it serves. It is read with the box reports, in the
   same cached load, and identifies the hosts the rollout does not cover:
   their rows show the box's version, size, domains and status, but only
   once that one record has been read live from the bucket with the same
   `created_at` (a record that exists now means no successor can hold the
   hostname, whichever console deleted anything). A rollout entry that
   names no tenant lends such a host no process state. Their
   readings do not join (above), so an instance identified this way reads
   "Can't tell right now" for health; a static site, served with no
   process, reads "Serving".
   Where both sources speak and disagree, the host has no identity to join,
   but the retire guard still counts either source naming the app as a
   possible follower.
   Reports with no identity still contribute nothing. The test helper now
   writes rollout entries by production's `rollout.Managed` rule, and
   writes an edges file in the producer's shape.

Request budget change: the cached load also lists and reads
`control/edges/` (1 LIST plus 1 GET per box), at most once a minute
console-wide.

## Round 5 review (Astra, 59c2cd61): shrink, by ruling

Each round's P1 had come from the previous round's new path, so the
coordinator ruled to remove paths rather than patch them.

1. **One accessor.** Every page, API answer and check learns remote facts
   through `remoteFacts(acct, app)` (`appFacts`): `host(record)` is the one
   report that may be joined to a record, and `complete`, `seen` and
   `unrecorded` answer the rest. Nothing else folds or reads box reports
   for a remote host. `TestRemoteFactsOneAccessor` parses the package and
   fails on any other caller. The instance page of a remote host runs none
   of the hostname-keyed box joins (layout, rollout, updates), whose tenant
   rules are weaker; it shows what the row brought.
2. **The edges-file identity path from round 4 is gone.** Identity is the
   record plus a box report entry (rollout) naming the same account and
   app, generated after the record's creation. Anything else is unknown.
   Static sites and instances that never sleep, which the rollout report
   does not cover, show the record's facts and "Can't tell right now" for
   live state. Their metadata (version, size, domains) does not join.
3. **Retire inventory.** The records, the console box's routes, and the
   box reports' hosts of the app (by their rollout entries). Any unreadable
   or incomplete source refuses, and a box report naming a host of the app
   that no record names refuses.

The round 4 notes above about the edges file, edges-only identities,
`fromEdges` and live record confirmation describe code that no longer
exists. The budget line for `control/edges/` is void: the cached load
reads `status/boxes/` only, as before round 4.


## Round 6 review (Astra, 9788f4d1): no remote metrics, held slot reads

1. **Remote rows take no metrics.** Astra found that a predecessor's
   samples could still join a remote row when they were taken after the
   record's creation. The coordinator ruled to cut remote metrics rather
   than bound them again. A row for an instance on another box shows no
   CPU, memory or graphs, and uses the existing no-data wording. Its
   health comes from the rollout entry alone: awake is Running, held down
   is Failed, and transient or unidentified is "Can't tell right now".
   The box pin (`metricsBox`), the upper bound (`until`) and
   `windowReading` are deleted. `appResourceMetrics` skips remote rows,
   and `instanceHealth` gives remote records no readings. Local rows keep
   their readings and their record-bounded history (`since`).
   `TestRemoteRowsNeverCarrySamples` puts a fresh sample of the remote
   unit on every box and fails if any remote row carries one. The
   Metrics item at the top of this note and the round 1 to 4 metrics
   fixes describe code that no longer exists.
2. **Held record reads.** With lifetimes on, each judged record read also
   reads the host's incarnation slot, live, on every page view. Now
   `pageRecords` holds each app's judged read in the box-report cache for
   `boxReportTTL`, so a page view within the minute makes no request for
   records, slots or the listing, armed or not. `invalidate`, which every
   deleting path reaches through `noteRecordDeletion`, drops the held
   reads. `TestRemoteInstanceRequestBudget` now runs with lifetimes on and
   counts slot GETs: one per remote record on the first view, none within
   the minute, and one again after it. Unarmed, the LIST and record GETs
   come once a minute too. `TestHeldRecordReadExpiresAfterTheMinute` pins
   the expiry. Main's whole-session perf count (`TestPerfSessionS3Requests`)
   is 994 on this branch, against main's 1000.
   Residual: a record created, or a lifetime that ends without a deletion
   by this console, shows on the pages up to a minute late. That is the
   same lag the box reports already have, and only the page rows read this
   way. The retire guard and the deleting paths read live.
3. **Detach and recovery bypass the deletion evidence (P2).** Filed as
   discussion #415.
