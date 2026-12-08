# Process sizes: copy record

Every user-facing string process sizes add (#1743, spec
`docs/superpowers/specs/2026-12-06-process-formation-design.md` rev 10,
§6.1, §6.7, §6.8): the `carlos apps set --process` lines, the console's
refusals the CLI relays, the publication states `apps show` and `status`
report, the audit rows, the docs paragraphs, and the root and agent
refusals and log lines Tasks 2 to 8 already put in code. Task 16's gate
(`approved_process_sizes_copy_test.go`) reads this record with the moves
gate's parser, so the format is the moves record's: tables with columns
id, file, text and status.

Every row is approved by Luna's copy review on 2026-12-07, model
`gpt-5.6-luna (codex)`, through the copy-review skill's `reroll.sh`, each
call from a new empty directory, her edits applied verbatim:

- run 1, 19:57Z: the console, CLI and docs table and the layouts. She
  copied two style references over PZ-12 and PZ-18, which dropped
  `{floor}` and stated another feature's facts, so those two rows went
  back to her alone.
- run 2, 19:59Z: PZ-12 and PZ-18, with their facts stated.
- run 3, 19:59Z: the root and agent table. Every verb and placeholder kept
  its place (checked by script).

The second round (Task 16) is PZ-49 to PZ-62 and a new text for PZ-26, the
strings Tasks 12 to 15 left without approved copy. Luna reviewed them on
2026-12-08, same model and method:

- run 4, 05:46Z: PZ-49 to PZ-62 and PZ-26, each with its facts stated. Her
  text is applied verbatim. PZ-52 (`none`), PZ-53, PZ-55, PZ-60 and PZ-61
  (`console`) came back as drafted.
- run 5, 06:12Z: PZ-R46, the agent's line for a worker whose size the
  signed policy no longer grants (a fix branch from Review C, cherry-picked
  later), with its facts and its verbs stated. She changed "starting it
  shared" to "starting it uncapped"; the row holds her text.

The third round (a polish pass before the branch review) rewrote PZ-46,
PZ-47, PZ-48 and PZ-56 on 2026-12-08, same model and method:

- run 6, 07:12Z: PZ-46 and PZ-47, whose `shared` said the worker still
  runs in the copy's slice, now carry PZ-26's meaning (a size set but no
  slice of its own at that size: running in the copy's slice, not running,
  or on a box that does not know the size); PZ-46 also names the `?` cell
  the box sends. PZ-48 gains the account (`{account}`, the sqid the status
  table's ACCOUNT column shows), since the operator-wide view lists every
  account's apps. Applied verbatim. Her PZ-56 said "the console has no
  option to choose a box", which is wrong (the console chooses the box; the
  command has no option for it), so PZ-56 went back to her alone.
- run 7, 07:13Z: PZ-56, with its facts stated: on a fleet of two or more
  boxes the console's ordinary labeller places a create, so the line
  appears only when the fleet changed or could not all be read during the
  check, when a host-claim console found no box, or for an `--addr`
  instance, which is never placed (trying again never works there).
  Clearing the size always lets the create through. Applied verbatim.

The floor in the examples and the docs rows is v0.56.0, the release that
first carries process sizes (the first round wrote v0.53.0, and v0.55.0
after it, tags that were then cut without them). That is a change of fact,
not of wording.

The PZ-R rows were already in code (Tasks 2 to 8, pre-flight ruling C7 and
the controller's ruling of 2026-12-07); the commit that approves this
record patches each to its approved text, with no change of behaviour.

The rules:

- The file cell names the file that speaks the text, then the row's id in
  brackets. That file carries the id as a comment on the string
  (`// PZ-03`).
- A PZ row's text is one Go string literal, byte for byte, with its
  `{name}` words filled in at run time by a filler function. A PZ-R row's
  text is one Go format string literal as it stands in the file, its verbs
  filled by `fmt`; the line it builds is unchanged by this record.
- A table cell holds one line, so a row writes a line break as `\n` and a
  leading space as `\x20`.
- No em dashes. One-line CLI output is lower case; usage paragraphs and
  docs prose are sentence case, as their neighbours are.
- Ids match `^PZ-R?[0-9]+$`. PZ-11 is not used: a size that does not fit
  one box reuses PS-2-C01 (`fleetSizeRoomMsg`) unchanged. PZ-42 to PZ-48
  are new since the plan: PZ-42 and PZ-43 per pre-flight ruling C8, PZ-44
  the door's own audit row, PZ-45 to PZ-47 the docs paragraphs PZ-31 could
  not hold in one place, PZ-48 the status line's prefix.
- PZ-49 to PZ-62 are the second round. PZ-49 is the floor refusal once the
  first-use obligation exists (PZ-18 stays for sizes in a table with no
  obligation). PZ-50 is the door on a host-claim console. PZ-51 is PZ-08
  when the serving release declares no worker, and PZ-52 the word PZ-44
  writes for no size. PZ-53 is a size for one worker too many. PZ-54 and
  PZ-55 are the door's unread and no-box answers. PZ-56 to PZ-58 are the
  create doors' own lines, where PZ-32 and C42 told the operator to label
  an instance that does not exist yet. PZ-59 is a publication state that
  moved under the door. PZ-60 is the repair's audit row when it both
  removes and restores, and PZ-61 the name that row is written under.
  PZ-62 is the docs line on a leftover worker slice under host claims.
- Some PZ strings are filled by `fmt` (PZ-12, PZ-17, PZ-18, PZ-19, PZ-33):
  the file holds a verb where the row holds a `{name}` word, and the gate
  reads them as the same text.

## Layouts (UX pass, 80 columns)

The state leads each line. Real values: app `shop` on a fleet of 32 GiB
boxes, web at `12g`, workers `sidekiq` and `mail-jobs`, floor `v0.56.0`.

The door, first use (PZ-03, a PS-2-C03-shaped PZ-17 line, then PZ-37):

```
$ carlos apps set shop --process sidekiq --size 12g
process size of sidekiq for shop set to 12g. it applies at the worker's next
start
warning: during a deploy, web twice and the process sizes on box-a may add up
to 36864 MiB, more than the 28672 MiB it can give. a process there may run out
of memory
first process size on this deployment: from now on it cannot run a console
older than v0.56.0, even after every process size is cleared
```

The door when the floor key is not confirmed (503, exit 1):

```
$ carlos apps set shop --process sidekiq --size 12g
the process size is saved, but the console floor is not confirmed yet. run the
same command again
```

`carlos apps show shop` (PZ-20 after the size lines; PZ-21 on an entry the
serving release does not declare; one state line, indented under the value,
only when the publication state is not `published`):

```
egress allow   10.0.5.20
default size   12g
process sizes  sidekiq 12g, mail-jobs 8g (not declared by the serving release)
               dropped at 2026-12-07 14:02 UTC: an older console wrote the
               policy without sidekiq 12g. this console puts them back when
               it next signs the policy
```

`carlos status --layout`, a row and its publication line (PZ-48 with the
state text; the PZ-26 note once, when any cell says `shared`):

```
BOX  REGION  HOST  LAYOUT  INSTANCE-SANDBOX  SIZE  EGRESS  REASON
box-a  ie  shop-a.example.com  nested  systemd  12g sidekiq:12g  10.0.5.20  -
box-b  ie  shop-b.example.com  nested  systemd  12g sidekiq:shared  10.0.5.20  -

process sizes of app shop in account bab: dropped at 2026-12-07 14:02 UTC.
republished at revision 42, not confirmed yet

a worker shown as shared has a process size set but no slice of its own at
that size. it may be running in its copy's slice, not running, or on a box
that does not know the size. it takes the size at its next start on a box that
knows it
```

(The rows are printed as today, cells two spaces apart; the SIZE cell
gains one ` <worker>:<cell>` per sized worker. The publication line comes
after the table and the box notes, one per app whose state is not
`published`; the `shared` note comes last, once.)

`carlos instances list --app shop`, the two trailing columns (shown only when
a listed record has a process size; `-` for a record without):

```
HOST                ... WORKERS  PROCESS-SIZES  PROCESS-IN-FORCE
shop-a.example.com  ... 2/2      sidekiq:12g    sidekiq:12g
shop-b.example.com  ... 2/2      sidekiq:12g    sidekiq:8g>12g
shop-c.example.com  ... 2/2      sidekiq:12g    sidekiq:shared
```

## The console, the CLI and the docs

| id | file | text | status |
|----|------|------|--------|
| PZ-01 | apps_policy.go (PZ-01) | the worker to give a memory limit of its own, set with --size. system operators only | approved |
| PZ-02 | apps_policy.go (PZ-02) | --process <worker> --size <size> gives one worker of a rootfs app on your own fleet a memory limit of its own, in its own slice in every copy: 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g. --size "" clears it. A change applies at the worker's next start. The first process size is permanent for the deployment: no console older than {floor} can run on it again. | approved |
| PZ-03 | apps_policy.go (PZ-03) | process size of {worker} for {app} set to {size}. it applies at the worker's next start | approved |
| PZ-04 | apps_policy.go (PZ-04) | process size of {worker} for {app} cleared. from its next start the worker runs in the copy's slice without a size of its own | approved |
| PZ-40 | internal/console/apiprocesssize.go (PZ-40) | the process size is saved, but the console floor is not confirmed yet. run the same command again | approved |
| PZ-41 | internal/console/apiprocesssize.go (PZ-41) | {app} has a process size, so its instances cannot be created from a seed or an import, which leave them on no box. create the instance without one, or clear the process size first | approved |
| PZ-37 | apps_policy.go (PZ-37) | first process size on this deployment: from now on it cannot run a console older than {floor}, even after every process size is cleared | approved |
| PZ-05 | internal/console/apiprocesssize.go (PZ-05) | {host} is not a rootfs instance. process sizes work only for rootfs apps | approved |
| PZ-06 | internal/console/apiprocesssize.go (PZ-06) | {host} runs on a platform box. process sizes work only for apps on your own fleet | approved |
| PZ-07 | internal/console/apiprocesssize.go (PZ-07) | {box} runs with host claims or gVisor, where workers do not run. process sizes need every box of the fleet to run without them | approved |
| PZ-08 | internal/console/apiprocesssize.go (PZ-08) | {worker} is not a worker of {app}'s serving release. its workers: {workers} | approved |
| PZ-42 | internal/console/apiprocesssize.go (PZ-42) | {worker} is not a worker name: lower-case letters, digits and -, up to 16 characters, starting with a letter | approved |
| PZ-09 | internal/console/apiprocesssize.go (PZ-09) | {process} cannot have a process size. web takes the app's size, and release and console run in the copy's slice. name a worker | approved |
| PZ-10 | internal/console/apiprocesssize.go (PZ-10) | {size} is a size for a whole instance. a process size is one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g | approved |
| PZ-43 | internal/console/apiprocesssize.go (PZ-43) | {size} is not a size. a process size is one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g | approved |
| PZ-12 | internal/console/fleetsize.go (PZ-12) | process sizes need {floor} or later in the console, on every box the app can run on, and on the channels those boxes follow. update them and try again | approved |
| PZ-32 | internal/console/apiprocesssize.go (PZ-32) | {host} is not labelled to a box or assigned as copies, so any box of the fleet could take it, with no room checked for its process sizes. label it first with carlos instances label | approved |
| PZ-13 | apps_policy.go (PZ-13) | apps set: --process needs --size: a process size such as 12g, or "" to clear it | approved |
| PZ-14 | apps_policy.go (PZ-14) | apps set: --process and --size change one worker's size and nothing else. change other settings in a separate carlos apps set | approved |
| PZ-15 | apps_policy.go (PZ-15) | apps set: with --process, --size is one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or "" to clear it, not "{size}" | approved |
| PZ-16 | apps_policy.go (PZ-16) | not found: either {app} is not an app in this account, you are not a system operator, or this console predates process sizes (it needs {floor} or later) | approved |
| PZ-17 | internal/console/fleetsize.go (PZ-17) | warning: during a deploy, web twice and the process sizes on {box} may add up to {committed} MiB, more than the {budget} MiB it can give. a process there may run out of memory | approved |
| PZ-18 | internal/console/replicafloor.go (PZ-18) | process sizes are in use, so the platform cannot move below {floor}. clear every process size first. making apps smaller does not help | approved |
| PZ-33 | internal/release/consolefloor.go (PZ-33) | this console build predates process sizes, and this deployment has set one ({key}), so it cannot run here. promote a console build of {floor} or later | approved |
| PZ-19 | internal/console/fleetsize.go (PZ-19) | {worker} of {app} has process size {size}, which needs a box of your own fleet with room for it and without host claims or gVisor. choose a fleet whose every box has that, or clear the process size first | approved |
| PZ-20 | apps_policy.go (PZ-20) | process sizes  {sizes} | approved |
| PZ-21 | apps_policy.go (PZ-21) | \x20(not declared by the serving release) | approved |
| PZ-36 | apps_policy.go (PZ-36) | not published yet. if this stays, run the same carlos apps set again | approved |
| PZ-22 | apps_policy.go (PZ-22) | dropped at {detected}: an older console wrote the policy without {missing}. this console puts them back when it next signs the policy | approved |
| PZ-23 | apps_policy.go (PZ-23) | dropped at {detected}. republished at revision {revision}, not confirmed yet | approved |
| PZ-24 | apps_policy.go (PZ-24) | dropped at {detected}. republished at revision {revision} | approved |
| PZ-35 | apps_policy.go (PZ-35) | removed at revision {revision}: {removed}. the published policy had them, and this console's settings did not | approved |
| PZ-48 | status_instances.go (PZ-48) | process sizes of app {app} in account {account}: {state} | approved |
| PZ-25 | internal/host/sizestatus.go (PZ-25) | shared | approved |
| PZ-26 | status_instances.go (PZ-26) | a worker shown as shared has a process size set but no slice of its own at that size. it may be running in its copy's slice, not running, or on a box that does not know the size. it takes the size at its next start on a box that knows it | approved |
| PZ-27 | instances_cli.go (PZ-27) | PROCESS-SIZES | approved |
| PZ-34 | instances_cli.go (PZ-34) | PROCESS-IN-FORCE | approved |
| PZ-44 | internal/console/apiprocesssize.go (PZ-44) | process size of {worker}: {from} -> {to} (cli) | approved |
| PZ-28 | internal/console/apipolicy.go (PZ-28) | republished process sizes {sizes} at revision {revision}: an older console had written the policy without them | approved |
| PZ-38 | internal/console/apipolicy.go (PZ-38) | removed process sizes {removed} at revision {revision}: the published policy had them, and this console's settings did not | approved |
| PZ-29 | docs/site/rootfs.md (PZ-29) | On your own fleet, a system operator can give a worker its own memory limit with `carlos apps set --process`. In every copy, that worker then runs in its own cgroup slice at that size. If it runs out of memory, it is killed and restarted while web keeps serving. Web keeps the app's size. The first process size a deployment sets is permanent: from then on the deployment cannot run a console older than v0.56.0, even after every process size is cleared. | approved |
| PZ-30 | docs/site/rails.md (PZ-30) | A busy job worker can use memory web needs. On your own fleet, give it a limit of its own with `carlos apps set shop --process worker --size 8g`, so a spike kills and restarts the worker, not web. It applies at the worker's next start, such as the next deploy. [carlos apps](/docs/cli#carlos-apps) has the details. | approved |
| PZ-31 | docs/site/cli.md (PZ-31) | On your own fleet, a system operator can also give one worker of a rootfs app a memory limit of its own. In every copy, that worker then runs in its own cgroup slice at that size, so it cannot take memory from web. Web keeps the app's size.\n\n```sh\ncarlos apps set shop --process sidekiq --size 12g\ncarlos apps set shop --process sidekiq --size ""\n```\n\nThe size is one of `4g`, `6g`, `8g`, `12g`, `16g`, `24g`, `32g`, `48g`, `96g` or `192g`. `--size ""` clears it, for any worker, declared or not. A change applies at the worker's next start: a deploy, a restart or a crash. The console warns when web twice, as during a deploy, and the process sizes on one box add up to more than the box can give.\n\nThe console refuses a process size for a worker the serving release does not declare, for web, release or console, and for an app that is not rootfs, runs on a platform box, or has a box under host claims or gVisor. Every instance of the app must first be labelled to a box (`carlos instances label`), and a sized app's instances cannot be created from a seed or an import. The console and every box must run v0.56.0 or later.\n\nSetting the first process size is permanent for the deployment: no console older than v0.56.0 can run on it again, even after every process size is cleared. If the command says the console floor is not confirmed, run it again. | approved |
| PZ-45 | docs/site/cli.md (PZ-45) | `carlos apps show` prints the process sizes and marks one the serving release does not declare. When the published policy and the console's settings differ, it says how: not published yet, dropped by an older console, republished at a revision, or removed. While an older console holds the policy writer lease, a drop is found only when someone reads the policy, and it is put back once a newer console holds the lease. | approved |
| PZ-39 | docs/site/cli.md (PZ-39) | If you restore the console's database from before a process size was set, the console removes the sizes the published policies still carry, and `carlos apps show` lists them as removed. Set them again to put them back. | approved |
| PZ-46 | docs/site/cli.md (PZ-46) | For an app with process sizes, `carlos instances list` adds PROCESS-SIZES, the size given to each worker (`sidekiq:12g`), and PROCESS-IN-FORCE, what the box reports: `sidekiq:12g`, `sidekiq:8g>12g` while a new size waits for the worker's next start, `sidekiq:?` when its slice cannot be read, or `sidekiq:shared` when the worker has a size but no slice of its own at that size. | approved |
| PZ-47 | docs/site/cli.md (PZ-47) | With process sizes, SIZE under `--layout` shows the web size and then each sized worker's, such as `12g sidekiq:12g`. `shared` means the worker has a size set but no slice of its own at that size; it may be running in its copy's slice, not running, or on a box that does not know process sizes. It takes the size at its next start on a box that knows it. | approved |
| PZ-49 | internal/console/replicafloor.go (PZ-49) | this console refuses to publish a platform release older than {floor}: the deployment once set a process size, and clearing every process size does not lift this permanent floor | approved |
| PZ-50 | internal/console/apiprocesssize.go (PZ-50) | this console runs with host claims, so it refuses to set or clear process sizes: no worker runs under host claims | approved |
| PZ-51 | internal/console/apiprocesssize.go (PZ-51) | {worker} is not a worker of {app}'s serving release, which declares no workers. set its process size only after the serving release declares it | approved |
| PZ-52 | internal/console/apiprocesssize.go (PZ-52) | none | approved |
| PZ-53 | internal/console/apiprocesssize.go (PZ-53) | {app} already has process sizes for {max} workers, the most an app can have. clear one before setting another | approved |
| PZ-54 | internal/console/apiprocesssize.go (PZ-54) | could not read every instance and box of {app}, so the process size was not set. try again later | approved |
| PZ-55 | internal/console/apiprocesssize.go (PZ-55) | {app}'s fleet has no active box, so there is no box to check the process size against. add a box to the fleet, then set it again | approved |
| PZ-56 | internal/console/apiprocesssize.go (PZ-56) | {app} has a process size, so {host} must be placed on one box or assigned as copies when created; the console normally chooses the box, but `carlos instances create` has no option to choose one. nothing was created. the boxes changed or could not all be read, or the console found no box to place it on; try again in those cases. with `--addr`, the console never places the instance on a box, so trying again will never work. clear the size with `carlos apps set {app} --process <worker> --size ""`. | approved |
| PZ-57 | internal/console/apiprocesssize.go (PZ-57) | {app} has a process size, and its fleet has no active box to place {host} on. the instance was not created. add a box to the fleet, or clear the process size first | approved |
| PZ-58 | internal/console/apiprocesssize.go (PZ-58) | {app} has a process size, so {host} must be placed on a box when it is created, and it cannot be: {reason}. the instance was not created | approved |
| PZ-59 | internal/console/apiprocesssize.go (PZ-59) | {app}'s policy changed twice while this ran, during a check or republish, so the process size was not set. run the same command again | approved |
| PZ-60 | internal/console/apipolicy.go (PZ-60) | removed process sizes {removed} and republished {sizes} at revision {revision}: the published policy differed from this console's settings | approved |
| PZ-61 | internal/console/processsizeresign.go (PZ-61) | console | approved |
| PZ-62 | docs/site/cli.md (PZ-62) | Under host claims, no worker runs. If a worker slice still holds a process on such a box, the box refuses to start the instance and cannot finish stopping it. Both errors name the slice. The platform does not remove it. As root on that box, run `systemctl stop <slice name>`, then start the instance again. | approved |

## Root and agent: refusals, errors and log lines already in code

These reach an operator through the agent's log, `carlos status` egress
details, a sweep's failure map, or a refused start. The prefixes
`instance-control: %s: ` and `activator: %s: ` and every verb stay as they
are, in order.

| id | file | text | status |
|----|------|------|--------|
| PZ-R1 | internal/instancectl/workerslice.go (PZ-R1) | its worker slice %s is not empty: starting requires an empty slice of its own | approved |
| PZ-R2 | internal/instancectl/workerslice.go (PZ-R2) | is not proven empty | approved |
| PZ-R3 | internal/instancectl/workerslice.go (PZ-R3) | instance-control: %s: reverted and stopped the empty worker slice %s | approved |
| PZ-R4 | internal/instancectl/workerslice.go (PZ-R4) | instance-control: %s: its worker slice was left in place: %v | approved |
| PZ-R5 | internal/instancectl/rootfs.go (PZ-R5) | its previous slice: %v | approved |
| PZ-R6 | internal/instancectl/rootfs.go (PZ-R6) | instance-control: %s: started %s from %s in its own slice %s memory.max=%d (prepared in %s, reload %s, start %s) | approved |
| PZ-R7 | internal/instancectl/server.go (PZ-R7) | worker_memory_max is only valid for a rootfs worker start | approved |
| PZ-R8 | internal/instancectl/server.go (PZ-R8) | worker_memory_max %q is not a number | approved |
| PZ-R9 | internal/instancectl/server.go (PZ-R9) | worker_memory_max %d is not a fleet size this box knows | approved |
| PZ-R10 | internal/instancectl/egress.go (PZ-R10) | this control service has no egress asserter, so the worker slice's egress allow cannot be read back | approved |
| PZ-R11 | internal/instancectl/egress.go (PZ-R11) | %s: could not list the copy's slices: %w | approved |
| PZ-R12 | internal/instancectl/egress.go (PZ-R12) | egress: %s: could not list the copy's slices: %v | approved |
| PZ-R13 | internal/instancectl/egress.go (PZ-R13) | could not list the copy's slices: %v; its worker slices, if any, were not asserted | approved |
| PZ-R14 | internal/instancectl/egress.go (PZ-R14) | egress: %s: %s; its worker slices are held to %s | approved |
| PZ-R15 | internal/instancectl/egress.go (PZ-R15) | the copy's own slice could not be read back | approved |
| PZ-R16 | internal/instancectl/egress.go (PZ-R16) | the copy's own slice has running units that need a change | approved |
| PZ-R17 | internal/instancectl/egress.go (PZ-R17) | the copy's own slice holds %s, not %s | approved |
| PZ-R18 | internal/instancectl/egress.go (PZ-R18) | %s: %s | approved |
| PZ-R19 | internal/instancectl/egress.go (PZ-R19) | read back: %v; wrote nothing; a capped worker starts only after its slice's allow is read back | approved |
| PZ-R20 | internal/instancectl/hostslices.go (PZ-R20) | %s holds a process: %w | approved |
| PZ-R21 | internal/instancectl/claimunit.go (PZ-R21) | %s: could not list its slices: %w | approved |
| PZ-R22 | internal/host/movesoffline.go (PZ-R22) | %s: could not list its slices: %w | approved |
| PZ-R23 | internal/activator/hostslices.go (PZ-R23) | %s: could not list its slices: %w | approved |
| PZ-R24 | internal/instancectl/startsinflight.go (PZ-R24) | start in flight: %s | approved |
| PZ-R25 | internal/instancectl/startsinflight.go (PZ-R25) | \x20(ended during the sweep) | approved |
| PZ-R26 | internal/instancectl/startsinflight.go (PZ-R26) | a start root was serving when the sweep ran; it is not proven to have stopped what it started | approved |
| PZ-R27 | internal/host/claimstop_writers_linux.go (PZ-R27) | %w: %s is populated and no launch journal identifies it | approved |
| PZ-R28 | internal/host/claimstop_writers_linux.go (PZ-R28) | %w: %s is populated and is not a journaled successor's unit | approved |
| PZ-R29 | internal/activator/backend_rootfs.go (PZ-R29) | activator: %s: start of %s (worker %s of build %s) was refused: %v; stopping the worker before it starts again: %v | approved |
| PZ-R30 | internal/activator/backend_rootfs.go (PZ-R30) | activator: %s: started %s (worker %s of build %s) in its own slice at %s, memory.max=%d | approved |
| PZ-R31 | internal/activator/hostslices.go (PZ-R31) | %s: worker %s was started in %q, not the copy's slice or its own | approved |
| PZ-R32 | internal/activator/rootfs.go (PZ-R32) | worker unit %s: its instance id cannot be decoded | approved |
| PZ-R33 | internal/activator/size.go (PZ-R33) | activator: %s: process sizes %q: each worker takes its size at its next start | approved |
| PZ-R34 | internal/activator/workersize.go (PZ-R34) | activator: %s: worker %s: process sizes %q do not parse; starting it shared in the copy's slice | approved |
| PZ-R35 | internal/activator/workersize.go (PZ-R35) | activator: %s: worker %s: process size %q is not a fleet size known to this box; starting it shared in the copy's slice | approved |
| PZ-R36 | internal/activator/workersize.go (PZ-R36) | %s: worker %s: whether instance control starts a worker in its own slice: %w | approved |
| PZ-R37 | internal/activator/workersize.go (PZ-R37) | activator: %s: worker %s: instance control does not yet start a worker in its own slice; starting it shared in the copy's slice, not at %s | approved |
| PZ-R38 | internal/activator/workersize.go (PZ-R38) | %s: worker %s was requested in its own slice and root started it in %q | approved |
| PZ-R39 | internal/activator/workersize.go (PZ-R39) | %s: worker %s was requested in the copy's slice and root started it in %q | approved |
| PZ-R40 | internal/activator/workersize.go (PZ-R40) | could not list the copy's slices: %w | approved |
| PZ-R41 | internal/activator/workersize.go (PZ-R41) | its own slice %s is not empty | approved |
| PZ-R42 | internal/apppolicy/apppolicy.go (PZ-R42) | %w: %d process sizes, at most %d | approved |
| PZ-R43 | internal/apppolicy/apppolicy.go (PZ-R43) | %w: process size for %q | approved |
| PZ-R44 | internal/apppolicy/apppolicy.go (PZ-R44) | %w: process size %q for %s | approved |
| PZ-R45 | internal/provision/apppolicy_reconcile.go (PZ-R45) | , process sizes %q -> %q | approved |
| PZ-R46 | internal/activator/workersize.go (PZ-R46) | activator: %s: worker %s: process size %s is not in force: %s; starting it uncapped in the copy's slice | approved |

Not copy, and so not in a table: wrappers that only name a systemctl verb
or a package before a wrapped error (`set-property: `, `egress: `,
`revert %s: %s: %w`, `stop %s: %s: %w`, `slice %s %w`, `%s: start %s: %w;
%v`, `%s in %s: %w`); argument guards that a validated request cannot reach
(`%q is not a worker name` in `AssertWorkerStart`); the cgroup package's
`cgroup: the slice cgroup %q is not an absolute path`, a programming error
worded as its neighbour; and the claim-stop identity formats
(`unlaunched-absent=…`, `successor:%s:%d:%d`), which are evidence keys, not
sentences.
