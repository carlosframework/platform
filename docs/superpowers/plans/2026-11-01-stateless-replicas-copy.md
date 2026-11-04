# Stateless replicas: copy deck (pending)

Drafts for plans 1-4. Every row is pending Paul's copy review. This planning
commit does not approve these words or authorize building them into software.
Use the rootfs copy deck's id/file/text/status format. Placeholders name runtime
values, not approved literal tenant names. No em dashes. Examples use shop and
example.com. Reuse existing approved strings where behavior is unchanged.

Before implementing a task, review its rows with copy-review, apply Paul's
edits verbatim here and in the implementation, and mark only those rows approved.
Add any newly discovered string to this deck before implementing it. The copy
gate inventories built ids separately, so later pending rows do not block an
earlier plan whose own built rows are approved. Status and column labels are
copy too. Internal wire enums are not an excuse to expose unreviewed text.

## Plan 1: storage mode and coordination

| id | file | text | status |
|---|---|---|---|
| SR-1-C01 | ship_stateless.go | this release keeps no local database. CARLOS_DB, SQLite, restore and Litestream are off | approved by delegation (Luna pass, 2026-11-01); was: this release keeps no local database. CARLOS_DB, SQLite restore and Litestream are off |
| SR-1-C02 | internal/release/stateless.go | --stateless is available for binary and rootfs releases only | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C03 | internal/release/stateless.go | this version was already shipped with a different storage declaration. ship a new version | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C04 | internal/console/replicacoordinator.go | this instance changed before the operation finished. the app keeps serving | approved by delegation (Luna pass, 2026-11-01); was: the instance's coordinator changed before this operation finished. the app keeps serving |
| SR-1-C05 | internal/activator/coordinator.go | the release command's result is unknown, so the deploy stopped and the previous build keeps serving. deploy again to retry the command | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C06 | internal/activator/stateless.go | the new copy is waiting for the instance's shared secrets. existing copies keep serving | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C07 | internal/activator/stateless.go | could not verify this build's storage declaration, so it was not started | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C08 | internal/console/rootfs.go | this box needs platform <floor> or later to run a stateless release. update the box and try again | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C09 | ship_stateless.go | the console did not confirm the stateless declaration, so the ship could not be verified | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C10 | docs/site/cli.md | Ship with --stateless when your app keeps its data outside its box. The release gets no local database, CARLOS_DB or Litestream. You provide and operate its database and other data services. | approved by delegation (Luna pass, 2026-11-01); was: Add --stateless when your app keeps its data outside its box. The release gets no local database, CARLOS_DB or Litestream. You provide and operate its database and other data services. |
| SR-1-C11 | docs/site/cli.md | A stateless release can run more than one copy on a fleet after every fleet box and the console support replicas. Apps keep one copy until you set --copies. | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C12 | internal/console/replicacoordinator.go | this instance changed before the coordination update finished. try again | approved by delegation (Luna pass, 2026-11-01); was: this instance changed while coordination was being updated. try again |
| SR-1-C13 | docs/site/cli.md | If the box running the release command disappears, its result may be unknown. The deploy stops and the previous build keeps serving. Deploying again runs the command again, so release commands must be safe to repeat. Rails migrations record completed migrations in schema_migrations. | approved by delegation (Luna pass, 2026-11-01); Luna's text for SR-4-C26, reused here because Plan 1 documents repeat-safe release commands |
| SR-1-C14 | internal/replicas/types.go | console unreachable | approved provisionally (controller ruling P25; for Paul's copy review) |

## Plan 2: count and placement

| id | file | text | status |
|---|---|---|---|
| SR-2-C01 | apps_copies.go | number of copies for each instance on different boxes in the app's fleet (default 1) | approved by delegation (Luna pass, 2026-11-01); was: number of copies of each instance, on distinct boxes of the app's fleet (default 1) |
| SR-2-C02 | internal/console/appcopies.go | copies must be a whole number of at least 1 | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C03 | internal/console/appcopies.go | <n> copies need <n> eligible boxes. this fleet has <available> | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C04 | internal/console/appcopies.go | more than one copy requires a stateless, always-on release. set --copies 1 before selecting this release | approved by delegation (Luna pass, 2026-11-01); was: more than one copy requires a stateless, always-on release on every instance. set --copies 1 before selecting this release |
| SR-2-C05 | internal/console/appcopies.go | copies above 1 need every fleet box and the console on <floor> or later. update them and try again | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C06 | internal/console/appcopies.go | could not check every instance, release and fleet box, so the copy count was left unchanged. try again | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C07 | internal/console/appcopies.go | more than one copy is available for platform-managed instances on an owned fleet only | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C08 | apps_copies.go | <app>: <n> copies requested for each instance | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C09 | apps_copies.go | the console did not confirm <n> copies, so the change could not be verified | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C10 | internal/console/replicaplacement.go | detaching <box> leaves <running> of <desired> copies available. the requested count stays <desired> | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C11 | internal/console/appcopies.go | copies are still stopping on other boxes. wait for that to finish before selecting a release with a local database | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C12 | internal/console/appcopies.go | this instance has an import or move in progress. finish it before changing the copy count | approved provisionally (Plan 2 controller ruling P3; Luna flag open for Paul) |
| SR-2-C13 | apps_swap.go (a fragment: the first line of appsSetUsage) | usage: carlos apps set <app> [--copies <n>] [--swap overlap\|hold] [--swap-concurrency <n>] [--interactive on\|off] [--account <sqid\|name>] [--account-id <sqid>] [--console <origin>] [--egress-allow <ip,...>] [--size <size>] | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C14 | docs/site/cli.md | Set the count with carlos apps set shop --copies 2. Each instance of shop gets two copies on different eligible fleet boxes. The command refuses a count larger than the eligible fleet. | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C15 | docs/site/cli.md | If a box is lost or detached, the requested count stays the same. The platform uses a distinct spare when one is available, otherwise the app runs short until a suitable box returns. | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C16 | internal/console/appcopies.go | more than one copy requires overlap deploys. select an overlap-compatible release and app policy first | approved provisionally (Plan 2 controller ruling P3; Luna flag open for Paul) |

| SR-2-C17 | apps_swap.go | apps set: nothing to set. pass --copies, --swap, --swap-concurrency, --egress-allow, --size or --interactive | approved by delegation (Luna pass, 2026-11-01); was: apps set: nothing to set. Pass --copies, --swap, --swap-concurrency, --egress-allow, --size or --interactive |

## Plan 3: routing and health

| id | file | text | status |
|---|---|---|---|
| SR-3-C01 | internal/edge/replicaproxy.go | no healthy copy is available. try again shortly | pending |
| SR-3-C02 | internal/edge/replicaproxy.go | the connection to this copy ended before it answered. this request was not repeated | pending |
| SR-3-C03 | internal/edge/replicaprober.go | this copy did not pass its health check | pending |
| SR-3-C04 | internal/edge/replicaprober.go | this box's tunnel is disconnected | pending |
| SR-3-C05 | internal/edge/replicaprober.go | waiting for this copy to pass its health check | pending |
| SR-3-C06 | internal/edge/replicaprober.go | this health answer belongs to an earlier instance or assignment | pending |
| SR-3-C07 | internal/host/replicahealth_other.go | live replica health is unavailable on this system | pending |
| SR-3-C08 | internal/console/replicaview.go | live copy health is unavailable | pending |

## Plan 4: deployment and copy views

| id | file | text | status |
|---|---|---|---|
| SR-4-C01 | internal/console/templates/app_overview.html | <running> of <desired> copies running | pending |
| SR-4-C02 | instances_copies.go | BOX | pending |
| SR-4-C03 | instances_copies.go | BUILD | pending |
| SR-4-C04 | instances_copies.go | STATE | pending |
| SR-4-C05 | instances_copies.go | HEALTH | pending |
| SR-4-C06 | instances_copies.go | starting | pending |
| SR-4-C07 | instances_copies.go | running | pending |
| SR-4-C08 | instances_copies.go | down | pending |
| SR-4-C09 | instances_copies.go | failed | pending |
| SR-4-C10 | instances_copies.go | unknown | pending |
| SR-4-C11 | instances_copies.go | missing | pending |
| SR-4-C12 | run.go | run on this healthy assigned copy's box; otherwise choose a healthy copy | pending |
| SR-4-C13 | internal/console/replicaview.go | <box> is not a healthy assigned copy of this instance | pending |
| SR-4-C14 | internal/console/replicaview.go | no healthy copy is available for this command. try again after a copy is running | pending |
| SR-4-C15 | internal/console/replicadeploy.go | the release command failed, so no copy switched to the new build | pending |
| SR-4-C16 | internal/console/replicadeploy.go | this copy's switch has not been confirmed. other copies keep serving and the deploy is stopped | pending |
| SR-4-C17 | internal/console/replicadeploy.go | switching <box> to <build> | pending |
| SR-4-C18 | internal/console/replicadeploy.go | release complete; copies are switching one box at a time | pending |
| SR-4-C19 | internal/console/replicasize.go | <size> leaves too little memory for the box on <box>. choose a smaller size | pending |
| SR-4-C20 | internal/console/replicasize.go | this fleet size needs a complete memory report and a supported platform release on every possible destination. update the boxes and try again | pending |
| SR-4-C21 | internal/console/replicasize.go | <size> is available on owned fleet boxes only | pending |
| SR-4-C22 | internal/activator/replicadeploy.go | this box has too little free memory for an overlap swap. the current copy keeps serving | pending |
| SR-4-C23 | internal/console/rootfsfloor.go | copies above 1 are in use, so the platform cannot move below <floor>. reduce the copy count and wait for other copies to stop first | pending |
| SR-4-C24 | docs/site/stateless-replicas.md | Copies survive the loss of a fleet box. Traffic still enters through one hub, so this version does not survive losing that hub. | pending |
| SR-4-C25 | docs/site/stateless-replicas.md | A deploy runs the release command once per instance, then switches its copies one box at a time. Your migrations must allow old and new code to serve together. Each copy runs every declared worker. | pending |
| SR-4-C26 | docs/site/stateless-replicas.md | If the coordinator disappears during the release command, its result may be unknown. The deploy stops and the previous build keeps serving. Deploying again runs the command again, so release commands must be safe to repeat. Rails migrations record completed migrations in schema_migrations. | pending (built first as SR-1-C13 in docs/site/cli.md; Plan 4 reuses that text if it needs the sentence elsewhere) |
| SR-4-C27 | docs/site/stateless-replicas.md | Reads can retry on another copy before a response starts. A response already streaming when its box dies is cut. Websockets disconnect and their clients reconnect to a healthy copy. | pending |
| SR-4-C28 | docs/site/stateless-replicas.md | carlos instances list prints one row per copy with its box, build, state, health and workers. carlos run and carlos console choose a healthy copy; add --box <label> to choose one. An accepted command is not repeated on another box after a lost connection. | pending |
| SR-4-C29 | docs/site/stateless-replicas.md | Fleet sizes add 6g, 12g, 24g, 48g, 96g and 192g, measured in GiB. Each copy leaves at least 1 GiB or one eighth of its box's memory for the box, whichever is larger. An overlap also needs room for the new generation. | pending |
| SR-4-C30 | docs/site/stateless-replicas.md | More than one copy needs an always-on release. Set --copies 1 and wait for removed copies to stop before selecting a hibernating release or one with a local database. Switching to stateless leaves the old database and replica untouched. | pending |
| SR-4-C31 | internal/console/replicadeploy.go | another deploy is still finishing a copy's switch. wait for it to finish before deploying again | pending |
| SR-4-C32 | scripts/stateless-replicas-drill/main.go | spread: <a_percent>% on <box_a>, <b_percent>% on <box_b>; failed reads before headers: <failures>; cut streams: <cuts>; websocket reconnect: <seconds>s | pending |
| SR-4-C33 | scripts/stateless-replicas-drill/main.go | the dev drill did not pass: <reason>. restore the stopped box and complete cleanup before closing this session | pending |
| SR-4-C34 | docs/site/stateless-replicas.md | Stateless replicas | pending |
| SR-4-C35 | internal/console/replicadeploy.go | release pending | pending |
| SR-4-C36 | internal/console/replicadeploy.go | release running | pending |
| SR-4-C37 | internal/console/replicadeploy.go | deploy complete | pending |
| SR-4-C38 | internal/console/replicadeploy.go | release result unknown | pending |
