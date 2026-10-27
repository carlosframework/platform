# Nearest-region never-reuse, merge B: approved copy

approved by delegated Luna pass on Paul's standing rule, 2026-10-26. Apply verbatim; placeholders are in angle brackets. S1-S8 are in nearest-region-never-reuse.md. Line breaks inside the README text are wrapping only.

S1-S8 are approved and used verbatim. Placeholders: <n>, <target>, <fleet>, <entry>, <version>, <commit>, <mode line>.

## A. `carlos system hosts-used status` lines (A1-A9 committed as drafts in merge A)
A1 mode: incomplete. new hostnames are recorded, and a hostname that held data is not refused yet
A2 mode: activating. new instances, moves and placement changes are paused
A3 mode: active. a hostname that has held data is never created again
A4 mode: invalidated. new instances are refused until a fresh inventory completes
A5 hostnames recorded: <n>
A6 create and placement requests in progress: <n>   (was "create requests in progress")
A7 instance creates still settling: <n>
A8 instance deletes still settling: <n>
A9 moves not finished: <n>
A10 listings imported: <n> of <n>          (only while the window is open)
A11 not imported yet: <target>, <target>   (only while the window is open)
A12 closed fleets: <fleet>, <fleet>
A13 floor: <version> (<commit>)

## B. Other command output
B1 begin: maintenance window open. new instances, moves and placement changes are paused until you complete or cancel it
B2 begin: run carlos system hosts-used status until every count is 0, then scan every target and import the listings
B3 cancel: maintenance window closed. nothing was recorded   (then the A1/A4 mode line)
B4 import, per target: <target>: <n> hostnames
B5 import, per target: <target>: the listing failed: <error>
B6 import, per target: <target>: <n> entries have no hostname, such as <entry>
B7 close-fleet: fleet <fleet> is closed. new instances can't be placed on it
B8 complete: the hostname history is complete. <n> hostnames recorded
B9 invalidate: the hostname history is invalidated. new instances are refused until a fresh inventory completes
B10 accounts migrate below the floor: this carlos is older than the hostname history's floor, <version>. update carlos, then run it again.

## C. Refusals from the console doors (shown by the CLI)
C1 The hostname history is already complete.
C2 A maintenance window is already open.
C3 No maintenance window is open. Start one with carlos system hosts-used begin.
C4 <target> was not on the list of targets when the window opened.
C5 <target> is not a fleet on the window's list. Regions and pools can't be closed.
C6 Work is still settling. Run carlos system hosts-used status until every count is 0.
C7 No listing has been imported for <target>, <target>.
C8 The listing of <target> failed. Scan it again and import it.
C9 The listing of <target> has entries with no hostname, such as <entry>.
C10 The regions, fleets or boxes changed since the window opened. Cancel it and begin again.
C11 This console runs host claims or live moves, so the hostname history can't be completed.
C12 The hostname history is not active, so there is nothing to invalidate.

## D. Operator log lines and the alert page
D1 log, once at start: app regions are off until the hostname history is complete
D2 page: the hostname history is invalidated: <key> is a record the history does not cover
D3 page: the hostname history is invalidated: a pending create for <host> would publish a record the history does not cover
D4 page: the hostname history is invalidated by an operator

## E. `carlos system` usage
E1  hosts-used status
E2            the hostname history: its mode, how many hostnames it has
E3            recorded, and how much work is still settling
E4  hosts-used begin | cancel
E5            open or close the maintenance window used to complete the history
E6  hosts-used import <file> | close-fleet <fleet> | complete
E7            inside the window: load the scan, close a fleet, finish
E8  hosts-used invalidate
E9            stop new instances until a fresh inventory completes

## F. README (Task 13): new section, after "Turning app regions on"

**The hostname history.** Once app regions are on, a hostname that has
held an app's data is never given to a new instance again, in any region.
Its old data may still sit in a bucket or on a box, and a new instance with
the same name would read it. The console keeps a history of every hostname
that may hold data, under `control/hosts-used/`, and refuses to create one
again. Static sites and services hold no data and are not recorded.

The history has four modes, which `carlos system hosts-used status` shows:

- incomplete, from the release until the history is completed. New
  hostnames are recorded and nothing is refused. App regions stay off.
- activating, while the maintenance window below is open. New instances,
  moves and placement changes are paused.
- active. A recorded hostname is refused everywhere, and app regions can
  be turned on.
- invalidated, when the console finds a record the history does not
  cover, or an operator invalidates it. New instances are refused until
  the window is run again.

**Completing the history.** Complete it once per deployment, starting in
dev. It needs a maintenance window. Announce it because new instances,
moves and placement changes are refused while it is open.

1. Run `carlos system hosts-used begin`. The console fixes its list of
   regions, pools, fleets and boxes from this moment.
2. Run `carlos system hosts-used status` until every count is 0. Work
   admitted before the window finishes on its own.
3. Scan every target on the list with `scripts/hosts-used-scan-aws.sh`
   (in infra) and run `carlos system hosts-used import <file>`. Every
   target needs a listing that imports successfully.
4. A fleet that cannot be scanned can be closed instead, with
   `carlos system hosts-used close-fleet <fleet>`. A closed fleet takes no
   new instances. Regions and pools cannot be closed.
5. Run `carlos system hosts-used complete`. It refuses while anything is
   unsettled, unscanned or unreadable, and reports the problem. On success
   the mode is active and the floor is written.
6. Or run `carlos system hosts-used cancel` at any point. Nothing is lost:
   the hostnames recorded so far stay recorded.

Two limits. A deployment runs one console process; a second console would
not see the first one's mode. And a region, pool or fleet added after
completion takes no new instances until its own listing is imported.

**The history's floor.** Completing writes the floor to
`control/hosts-used/@floor`. The floor is the release that completed the
history, and `status` shows it. From then on, never run a console or
`carlos accounts migrate` older than the floor: an older build creates
records without recording them. The roll script refuses a console below
the floor, and `carlos accounts migrate` refuses to run below it.

**Restores.** Restoring the console's database alone is safe. A restore of
the control bucket must keep every object under `control/hosts-used/`. If
any objects may have been dropped, run `carlos system hosts-used
invalidate` and complete the history again.

Changes to "Turning app regions on":
- new step 0: Complete the hostname history (above). Until it is active,
  turning the switch on has no effect.
- in step 5: Use new probe hostnames every run. A probe hostname is
  recorded once created, so it can never be created again.


## Rework (offline activation): approved copy

approved by delegated Luna pass on Paul's standing rule, 2026-10-26. Apply verbatim; placeholders are in angle brackets. These replace the window's strings (A2, A6-A11, B1-B7, C2-C6, C10, S7, S8, E4-E9 are removed from the product) and the README paragraphs named below.

Placeholders in angle brackets. Lines printed by the console binary's offline verbs follow the CLI voice (lower case after a full stop).

## N. Console binary (console hosts-used ...)
N1 refusal while the console runs: the console is running. stop it, then run this again
N2 roster written: roster written to <file>: <n> targets to scan
N3 pending lifetime rows: <n> instance creates or deletes are still settling. start the console until they finish, stop it, then run this again
N4 unfinished moves or seeds: <n> moves or seeded instances have not finished. start the console until they finish, stop it, then run this again
N5 roster changed since it was taken: the regions, fleets or boxes changed since the roster was taken. take the roster again and scan its targets again
N6 a listing for a target off the roster: <target> is not on the roster
N7 -close-fleet on something that is not a roster fleet: <name> is not a fleet on the roster. regions can't be closed
N8 console serve refusing to start under the lock: another console, or a hosts-used command, holds <path>. stop it, then start the console
N9 usage (appended to the console binary's usage line): hosts-used roster -o <file> | hosts-used activate -roster <file> -listings <file> [-close-fleet <fleet>]... | hosts-used invalidate
N10 flag help: -o "the roster file to write"; -roster "the roster file the scan covered"; -listings "the scan output"; -close-fleet "a fleet to close instead of scanning (repeatable)"

Reused unchanged (already approved): B8, B9 (printed by activate, invalidate), C1, C7, C8, C9, C11, C12 (activate/invalidate refusals), D4 (the offline invalidation's reason), S5 (also while the start-up check has not passed).

Removed from the product: A2, A6-A11, B1-B7, C2-C6, C10, S7, S8, E4-E9.

## README (replaces the approved F text in these paragraphs; everything else in F stays verbatim)

The history has three modes. `carlos system hosts-used status` shows the
current mode:

- incomplete, from when this release is installed until the history is
  completed. New hostnames are recorded and nothing is refused. App
  regions stay off.
- active. A recorded hostname is refused everywhere, and app regions can
  be turned on.
- invalidated, when the console finds a record the history does not
  cover, or an operator invalidates it. New instances are refused until
  the history is completed again.

**Completing the history.** Complete the history once per deployment,
starting in dev, on the console's box with the console stopped. Announce
the work: nothing can be created, changed or deleted through the console
while it is stopped.

1. Stop the console.
2. Run `console hosts-used roster -o roster.json`. It lists every box and
   bucket the regions and fleets use.
3. Scan every target on the roster with `scripts/hosts-used-scan-aws.sh`
   (in infra).
4. Run `console hosts-used activate -roster roster.json -listings
   scan.jsonl`. A fleet that cannot be scanned can be closed instead, with
   `-close-fleet <fleet>`. A closed fleet takes no new instances. Regions
   cannot be closed. It refuses while the console is running, while
   anything is still settling or any target is unscanned or unreadable, or
   when the roster has changed since it was taken, and reports the problem.
   On success the mode is active and the floor is written.
5. Start the console. Before it serves a new instance it checks that the
   history covers every record. Until that check passes, new instances
   are refused and app regions stay off.

There are two limits. A deployment runs one console process: `console
serve` holds a lock beside its database, and a second process refuses to
start. A region or fleet added after completion takes no new instances
until the history is completed again.

Restores, last sentence (was "run `carlos system hosts-used invalidate` and complete the history again"):
If any objects may have been dropped, stop the console, run `console
hosts-used invalidate`, and complete the history again.

(Pools no longer appear as roster targets, per the earlier copy question.)


## Whole-branch round 1 fixes: approved copy

approved by delegated Luna pass on Paul's standing rule, 2026-10-26. Apply verbatim; placeholders are in angle brackets.

S6 (replaces S6; `carlos accounts migrate`, printed before anything is copied, and by the copy step if a destination vanished meanwhile):
<host>: not migrated. carlos accounts migrate doesn't move an instance that holds data.

N9 (`carlos fleets add-box` on a fleet the hostname history recorded, once active):
Fleet <fleet> can't take another box yet. Ask the platform's operator to add the box.

E3 (replaces E3; `carlos system` help for `hosts-used status`):
the hostname history: its mode, how many hostnames it has
recorded, its closed fleets and its floor

README, "Bucket layout, and the migration", after "It copies the objects and re-stamps the app's routes.":
It moves static sites and services only. An app with an instance or
sidecar that holds data is refused before anything is copied.

README, "The hostname history" (replaces the "Two limits" paragraph):
There are three limits. A deployment runs one console process: `console
serve` holds a lock beside its database, and a second process refuses to
start. A region or fleet added after completion takes no new instances
until the history is completed again. The same is true for a region that
a new box joins. A fleet in the history takes no new box. To grow a fleet,
stop the console, run `console hosts-used invalidate`, start the console,
add the box, then complete the history again.

Reused existing strings: placement with the mode unreadable answers "could not update this app's instances — try again"; add-box with the mode unreadable answers "could not add the box — try again"; a create whose targets grew answers S4, and one whose targets cannot be read, or before the start-up check passes (now at seed and import too), answers S5. S4's <target> for an unnamed home region is "the home region".

## Follow-ups #441 and #442: approved copy

approved by delegated Luna pass on Paul's standing rule, 2026-10-27 (gpt-5.6-luna; C13 and README step 2 rewritten by Luna, MK1 and the floor paragraph approved as drafted). Apply verbatim. #441 adds no copy: the region allow-list refusals keep their bytes and name the home by its name.

C13 (`console hosts-used activate`, a build that does not name a full commit, before anything is written):
This console doesn't name a full commit, so the history's floor can't name one. Build it with make build-console, then run this again.

MK1 (`make build-console` when git can't give the commit):
build-console: git can't say which commit this is, so the console couldn't name it. Build from a git checkout.

README, "Releasing the platform" step 2, after "Zip each Windows binary as a lone `carlos.exe`.":
Build the console the same way, with `make build-console GOOS=linux GOARCH=arm64 SHA=vX.Y.Z`. Both targets stamp the tag's full commit into the binary. The console writes that commit into the hostname history's floor, and the console roll script refuses a floor with no commit. `console hosts-used activate` refuses a console without a full commit.

README, "The history's floor", replacing its second sentence:
The floor is the release that completed the
history and the commit it was built from, and `status` shows both.
Completing refuses a console that doesn't name its commit.
