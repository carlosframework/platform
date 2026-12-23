# Grouping the unusable-backup pages (#2053)

Paul's condition for shipping #2053: when a box restarts, or a bucket or
region fault hits many instances at once, a person gets one page naming
every affected instance, not one page per instance, and never misses one.

## Today (before this change)

A wake whose restore is refused with `lease.ErrNoRestorableBackup` logs
the host and, inside the same wake, sends one page for that host
(`alarmUnrestorable`). A per-host hour, kept in memory and in a stamp
under `<DataDir>/.unrestorable-paged/`, stops the same host paging again
inside the hour. Twenty refused hosts make twenty pages.

## The shape

**A short window, not an agent pass.** These pages come from wakes, and
wakes are not a pass: they arrive when a visitor or a scheduled delivery
asks for an instance, and in a burst when the agent restarts. So the
first newly unusable host opens a one-minute window
(`unrestorablePageWindow`), and every host refused inside it joins. When
the window closes, one page goes out naming all of them, each with its
own copy and reason. A minute catches a restart's burst of wakes, which
arrive within seconds. It delays the first page by at most a minute, and
the instance stays stopped until a person repairs its copy anyway. A
fault that spreads more slowly than that, such as a bucket going bad
under visitors arriving over an hour, gives at most one page a minute
from a box, however many instances it holds.

**Owed and paged are two states (round 8).** A refused host that is not
already owed a page, and was not paged inside its hour, becomes owed one
(`owe`). It is written down twice: in memory, and as a small file in the
agent's own directory, `.unrestorable-paged/owed/<hash of the host>`. The
file holds the host, a reason code and whether the copy was a staged one;
the page's words and the copy's location are rebuilt from those, so a
forged file can say nothing the page could not. A host that is already owed
adds nothing when it is refused again, even while its page is in flight.
The hour starts when a sink accepts the page, from that moment, never from
the refusal: a page held up by a dead sink for 56 minutes does not leave a
host free to page again four minutes after it finally arrives. Each debt
has a random id, kept in its file, so a page settles only the debt it was
about, and a delivered page's stamp records the id it settled (round 11).

**Each host keeps its own stamp and hour.** A delivered page stamps every
host it named with the delivery time and removes their owed files. So a
host is not re-paged every wake, and a host that becomes unusable after a
page has gone out opens or joins the next window. That page names the new
hosts only. Hosts paged earlier, still stopped, are not repeated; they
re-page when their hour is over, grouped with whatever else is due in that
window.

**One instance reads as today.** A window holding one host sends the
approved single-host subject and body, word for word. A window with two or
more hosts uses the grouped words (approved by Paul, 2026-12-21). A window
with more than `unrestorablePageMaxHosts` (50) hosts sends several pages
of up to 50 each, so a page stays inside Slack's and SNS's message limits.
Every host is still named, and each page is checked against what is still
owed just before it is sent: a host repaired while an earlier page of the
same flush was going out is left out, and a page left empty is not sent.

**Never silent.**

- Every refused host is logged at the wake, as before, whether or not it
  pages.
- An owed host survives an agent restart. At start (`Service.Start`,
  which in production reaches the exec backend through `SplitBackend`;
  a compile-time check keeps both carrying it) the agent reads the owed
  files and pages them with no wake needed. Every host one reading owes
  is paged together (round 12), at the earliest of the times they were
  first owed plus a window, or at once if that has passed, and never
  later than a window from now (round 13). So
  a restart never makes a debt due later than its own first-owed time
  plus one window, and debts that arrive later cannot extend it: they go
  in the same page. Those times are on disk, so an agent that restarts
  more often than once a minute still pages. (Round 12 took the latest
  time instead, which let hosts that kept failing again hold an older
  debt back indefinitely.) A host whose first-owed time is more than five
  minutes ahead of the clock is owed from now and counts as due at once,
  so its page goes out even when its corrected record cannot be written;
  one ahead by less is held to the cap of a window from now.
  - A file it cannot read for an operational reason (an I/O error, a
    permission), or a directory it cannot list, is kept and read again
    every five minutes. It may be the only record of the debt. After
    three readings in a row fail, one page names the files that cannot
    be read, once in that agent's life (words approved by Paul,
    2026-12-22). A reading that cannot list the directory keeps what
    earlier readings learned of each file (round 12).
  - A file whose contents are not an owed page (it does not parse, is too
    large, names no host of its own, gives an unknown reason, or has no
    time it was owed since) is removed with a loud log line.
  - A time it was owed since that is more than five minutes in the
    future, or a missing id, never drops the debt: it is owed from now,
    or given an id, and written again (round 11).
  - The writer's own staging entries are left to the reaper, which the
    start runs for entries over an hour old.
  - A host whose stamp records this debt's id (a crash between stamping
    and removing the file) has its file removed, and the log says so. No
    clocks are compared for this, so a stamp from the future cannot end
    a debt once the clock catches up with it (round 11).
  - A host this agent paged inside its hour is not owed again by a
    reading, even if neither its stamp nor its file's removal could be
    written (round 12).
  - When a host is refused, a stamp counts toward its hour only if it is
    not more than five minutes in the future. So a stamp an instance
  writes for itself can hold back its page for an hour and five minutes.
- An owed file that could not be written (a full disk) is written again
  every five minutes until it is, with no wake needed.
- With no pager configured the agent arms nothing and leaves the owed
  files for an agent that has one.
- A page no sink accepted keeps its hosts owed and sends them again after
  `unrestorableRetryEvery` (five minutes), with no wake needed. That
  retry is the host's own: a window another host opens meanwhile does not
  bring it forward. Each failure is logged.
- With no sink configured (`ErrNoSink`) the hosts stay owed in the same
  way, with no stamp and no hour, and are tried again every five minutes,
  so a sink configured later delivers them. The alerting layer already
  logs the missing sink only once.
- A page at least one sink accepted (`ErrPartlyDelivered`) counts as
  delivered, as before.
- A host whose restore succeeds while it waits, or while its page is in
  flight, stops being owed and its files are removed (`clearUnrestorable`).
  A repaired instance is not paged about.

**The pages live as long as the Service.** One timer, set for the
earliest thing due, drives every send, and one flush sends at a time.
Each host's stamp and owed file are worked on under a lock striped by a
hash of the host. Settling a page and reading the owed files at start do
their disk work outside the pages' shared lock, so a slow write there
holds up no other host's wake (round 11). Owing a host, rewriting a debt
the disk refused and clearing a repaired host still write under the
shared lock, so a slow disk there can hold up other wakes.

`Service.Shutdown` sends nothing (round 12). It ends the pages' lifetime
first, without waiting, so no timer fires again and a send in flight is
ended. This page's webhook post ends with it (round 12: it used to run on
for its own five seconds, and could deliver a page already counted as
failed); only this page's post does, through
`alerting.PageDeliveredBounded`, and every other page's post is unchanged
(round 13). A worker then writes every debt the disk refused so far, and
once Shutdown's cancelled wakes have joined, or its time has run out,
writes again, for what they owed. It logs each owed host by name, once,
before Shutdown returns (round 13): that does not wait for a send in
flight. If the pages' state is held until Shutdown's time runs out,
Shutdown first logs one fallback ALERT line that names no host, saying it
could not name the owed hosts; the named lines follow if the process lives
on. So there is at most one fallback line, which named lines may follow,
and without it one line for each host. A debt a file records is paged at the next
start (Paul accepted that, 2026-12-21). A debt it still cannot write gets
an ALERT log line naming the host: its page may not be sent. Last the
worker joins a send or settlement already in flight, so a page a sink
accepted is normally stamped before the agent exits; Shutdown waits for
that only within its own context, and logs a line when its time runs out
first. A host refused after the stop is still written down as owed.

**Delivery is at least once.** A page may repeat after a restart: one a
sink accepted while the agent was stopping, whose stamp the exit cut
short, is sent again by the next start. A page is never silently dropped
while its owed file stands.

**Paging never changes the stop.** The refusal is returned to the wake
before anything is sent. The page goes out later on the timer, so a slow
or failing sink cannot hold a wake or turn a refusal into a start.

## Out of scope

- **Grouping across boxes.** Each box's agent groups its own hosts. A
  bucket fault that hits five boxes gives five pages, one from each box,
  not one per instance. Grouping across boxes would need shared state
  between agents, which nothing here has.
- **No new sink.** The pages use the existing sinks (`PageDelivered`:
  webhook and SNS side by side). There is no phone alert.
- **A host moved away while owed.** Nothing checks that an owed host
  still lives on this box. One whose instance moved elsewhere is still
  paged by this box, naming the copy as it was refused. The page may be
  stale, but it is never silent, and the debt ends when it is delivered.
