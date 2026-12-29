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
| SR-1-C01 | ship_stateless.go | this release gets no local database or CARLOS_DB. an HA instance's database is still kept and replicated, but this release can't open it | approved (Paul, 2026-12-29, #2202); replaces the Luna pass text of 2026-11-01 |
| SR-1-C02 | internal/release/stateless.go | --stateless is available for binary and rootfs releases only | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C03 | internal/release/stateless.go | this version was already shipped with a different storage declaration. ship a new version | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C04 | internal/console/replicacoordinator.go | this instance changed before the operation finished. the app keeps serving | approved by delegation (Luna pass, 2026-11-01); was: the instance's coordinator changed before this operation finished. the app keeps serving |
| SR-1-C05 | internal/activator/coordinator.go | the release command's result is unknown, so the deploy stopped and the previous build keeps serving. deploy again to retry the command | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C06 | internal/activator/stateless.go | the new copy is waiting for the instance's shared secrets. existing copies keep serving | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C07 | internal/activator/stateless.go | could not verify this build's storage declaration, so it was not started | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C08 | internal/console/rootfs.go | this box needs platform <floor> or later to run a stateless release. update the box and try again | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C09 | ship_stateless.go | the console did not confirm the stateless declaration, so the ship could not be verified | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C10 | docs/site/cli.md | Ship with --stateless when your app keeps its data outside its box. The release gets no local database, CARLOS_DB or Litestream. You provide and operate its database and other data services. If an HA instance already has a database, the platform keeps it replicated while the stateless release runs. The release can't open it, but the next release that uses a database can. | approved (Paul, 2026-12-29, #2202); replaces the Luna pass text of 2026-11-01 |
| SR-1-C11 | docs/site/cli.md | A stateless release can run more than one copy on a fleet after every fleet box and the console support replicas. Apps keep one copy until you set --copies. | approved by delegation (Luna pass, 2026-11-01) |
| SR-1-C12 | internal/console/replicacoordinator.go | this instance changed before the coordination update finished. try again | approved by delegation (Luna pass, 2026-11-01); was: this instance changed while coordination was being updated. try again |
| SR-1-C13 | docs/site/cli.md | If the box running the release command disappears, its result may be unknown. The deploy stops and the previous build keeps serving. Deploying again runs the command again, so release commands must be safe to repeat. Rails migrations record completed migrations in schema_migrations. | approved by delegation (Luna pass, 2026-11-01); Luna's text for SR-4-C26, reused here because Plan 1 documents repeat-safe release commands |
| SR-1-C14 | internal/replicas/types.go | console unreachable | approved provisionally (controller ruling P25; for Paul's copy review) (wire value, not reworded) |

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
| SR-2-C12 | internal/console/appcopies.go | this instance has an import or move in progress. finish it before changing the copy count | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-2-C13 | apps_swap.go (a fragment: the first line of appsSetUsage) | usage: carlos apps set <app> [--copies <n>] [--swap overlap\|hold] [--swap-concurrency <n>] [--interactive on\|off] [--account <sqid\|name>] [--account-id <sqid>] [--console <origin>] [--egress-allow <ip|range|name,...>] [--size <size>] | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C14 | docs/site/cli.md | Set the count with carlos apps set shop --copies 2. Each instance of shop gets two copies on different eligible fleet boxes. The command refuses a count larger than the eligible fleet. | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C15 | docs/site/cli.md | If a box is lost or detached, the requested count stays the same. The platform uses a distinct spare when one is available, otherwise the app runs short until a suitable box returns. | approved by delegation (Luna pass, 2026-11-01) |
| SR-2-C16 | internal/console/appcopies.go | more than one copy needs a release and app policy that let each copy switch builds while its old build keeps serving. change them first | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |

| SR-2-C17 | apps_swap.go | apps set: nothing to set. pass --copies, --swap, --swap-concurrency, --egress-allow, --size or --interactive | approved by delegation (Luna pass, 2026-11-01); was: apps set: nothing to set. Pass --copies, --swap, --swap-concurrency, --egress-allow, --size or --interactive |

## Plan 3: routing and health

| id | file | text | status |
|---|---|---|---|
| SR-3-C01 | internal/edge/replicaproxy.go | no healthy copy is available. try again shortly | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-3-C02 | internal/edge/replicaproxy.go | the connection to this copy ended before it answered. this request was not repeated | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-3-C03 | internal/edge/replicaprober.go | this copy did not pass its health check | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-3-C04 | internal/edge/replicaprober.go | this box's tunnel is disconnected | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-3-C05 | internal/edge/replicaprober.go | waiting for this copy to pass its health check | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-3-C06 | internal/edge/replicaprober.go | this health answer belongs to an earlier instance or assignment | diagnostic, not user copy (controller ruling) |
| SR-3-C07 | internal/host/replicahealth_other.go | live replica health is unavailable on this system | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-3-C08 | internal/console/replicaview.go | live copy health is unavailable | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |

## Plan 4: deployment and copy views

| id | file | text | status |
|---|---|---|---|
| SR-4-C01 | internal/console/templates/app_overview.html | <running> of <desired> copies running | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C02 | instances_copies.go | BOX | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C03 | instances_copies.go | BUILD | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C04 | instances_copies.go | STATE | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C05 | instances_copies.go | HEALTH | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C06 | instances_copies.go | Starting | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C07 | instances_copies.go | Running | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C08 | instances_copies.go | Down | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C09 | instances_copies.go | Failed | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C10 | instances_copies.go | Unknown | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C11 | instances_copies.go | Missing | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C12 | run.go | run on this healthy assigned copy's box; otherwise choose a healthy copy | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C13 | internal/console/replicaview.go | <box> is not a healthy assigned copy of this instance | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C14 | internal/console/replicaview.go | no healthy copy is available for this command. try again after a copy is running | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C15 | internal/console/replicadeploy.go | the release command failed, so no copy switched to the new build | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C16 | internal/console/replicadeploy.go | this copy's switch has not been confirmed. other copies keep serving and the deploy is stopped | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C17 | internal/console/replicadeploy.go | switching <box> to <build> | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C18 | internal/console/replicadeploy.go | release complete. copies are switching one box at a time | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C19 | internal/console/replicasize.go | <size> leaves too little memory for the box on <box>. choose a smaller size | deferred (Task 4, #892), not shipped |
| SR-4-C20 | internal/console/replicasize.go | this fleet size needs a complete memory report and a supported platform release on every possible destination. update the boxes and try again | deferred (Task 4, #892), not shipped |
| SR-4-C21 | internal/console/replicasize.go | <size> is available on owned fleet boxes only | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C22 | internal/activator/replicadeploy.go | this box has too little free memory for an overlap swap. the current copy keeps serving | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C23 | internal/console/replicafloor.go | copies above 1 are in use, so the platform cannot move below <floor>. reduce the copy count and wait for other copies to stop first | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C24 | docs/site/stateless-replicas.md | Copies survive the loss of a fleet box. Traffic still enters through one hub, so this version does not survive losing that hub. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C25 | docs/site/stateless-replicas.md | A deploy runs the release command once per instance, then switches its copies one box at a time. Your migrations must allow old and new code to serve together. Each copy runs every declared worker. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C26 | docs/site/stateless-replicas.md | If the coordinator disappears during the release command, its result may be unknown. The deploy stops and the previous build keeps serving. Deploying again runs the command again, so release commands must be safe to repeat. Rails migrations record completed migrations in schema_migrations. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C27 | docs/site/stateless-replicas.md | Reads can retry on another copy before a response starts. A response already streaming when its box dies is cut. Websockets disconnect and their clients reconnect to a healthy copy. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C28 | docs/site/stateless-replicas.md | carlos instances list prints one row per copy with its box, build, state, health and workers. carlos run and carlos console choose a healthy copy; add --box <label> to choose one. An accepted command is not repeated on another box after a lost connection. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C29 | docs/site/stateless-replicas.md | Fleet sizes add 6g, 12g, 24g, 48g, 96g and 192g, measured in GiB. Each copy leaves at least 1 GiB or one eighth of its box's memory for the box, whichever is larger. An overlap also needs room for the new generation. | deferred (Task 4, #892), not shipped |
| SR-4-C30 | docs/site/stateless-replicas.md | More than one copy needs an always-on release. Set --copies 1 and wait for removed copies to stop before selecting a hibernating release or one with a local database. Switching to stateless leaves the old database and replica untouched. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C31 | internal/provision/replicadeploy.go | another deploy is still finishing a copy's switch. wait for it to finish before deploying again | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C32 | scripts/stateless-replicas-drill/main.go | spread: <a_percent>% on <box_a>, <b_percent>% on <box_b>; failed reads before headers: <failures>; cut streams: <cuts>; websocket reconnect: <seconds>s | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C33 | scripts/stateless-replicas-drill/main.go | the dev drill failed: <reason>. restore the stopped box and finish cleanup before closing this session | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C34 | docs/site/stateless-replicas.md | Stateless replicas | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C35 | internal/console/replicadeploy.go | release pending | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C36 | internal/console/replicadeploy.go | release running | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C37 | internal/console/replicadeploy.go | deploy complete | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C38 | internal/console/replicadeploy.go | release result unknown | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C39 | internal/console/replicadeploy.go | release complete. no copy was running, so the first copy is starting on its own | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C40 | cli.go | this app runs stateless replicas, so retry it through the console: carlos instances retry <host>, or carlos promote --retry while logged in to the console | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C41 | internal/provision/replicadeploy.go | an instance record could not be read, so nothing was retried. try again | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C42 | internal/provision/replicadeploy.go | the instances changed since this retry was requested, so nothing was retried. run the retry again | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C43 | internal/activator/replicadeploy.go | this copy keeps its current build until its turn to switch | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C44 | internal/activator/replicadeploy.go | copies above 1 switch builds one box at a time while the old build keeps serving, so this release's hold was refused. the current build keeps serving | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C45 | internal/rollout/replicas.go | this copy waits for a release to pass before it starts | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C46 | internal/console/replicadeploy.go | the new build's workers failed on <box>, so the deploy stopped. other copies keep serving | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C47 | internal/console/replicaview.go | this app runs more than one copy of an instance, so a restart would stop every copy at the same time. deploy a new build instead: its copies switch one box at a time | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C48 | internal/console/replicaview.go | This app runs more than one copy of an instance, so a restart would stop every copy at the same time. Deploy a new build instead: its copies switch one box at a time. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C49 | instances_copies.go | Healthy | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C50 | instances_copies.go | Unhealthy | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) (controller: CLI header case) |
| SR-4-C51 | docs/site/cli.md | For an instance with more than one copy, `carlos instances list` prints a second table with one row per copy: its box, build, state, health and workers. These come from the router's live check of each copy, not from the boxes' five-minute reports. A copy with no live reading shows as unknown, and a copy that no box holds yet shows as missing. The app's overview page counts the copies running out of the copies wanted. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C52 | docs/site/cli.md | An instance with more than one copy keeps a separate page cache on each copy's box. A purge clears only the cache of the copy that sent it, so another copy can serve its own saved page until it expires or that copy purges it too. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C53 | docs/site/cli.md | An app that runs more than one copy of an instance refuses `carlos restart --app` and `--environment`, because every copy would restart at the same time. Deploy a new build instead: its copies switch one box at a time. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C54 | internal/console/templates/app_overview.html | <unknown> of <desired> copies have unknown status; <running> are known to be running | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C55 | internal/activator/statelessrelease.go | the deploy record did not accept this release step, so nothing started | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C56 | internal/activator/statelessrelease.go | this box is no longer coordinating this deploy, so nothing started | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C57 | internal/activator/statelessrelease.go | the deploy record did not confirm this release step, so nothing started. the next start tries again | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C58 | internal/activator/stateless.go | the instance changed after this start was prepared, so nothing started | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C59 | internal/activator/statelessrelease.go | the release command did not start, and the release attempt is closed. deploy again to retry it | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C60 | internal/activator/statelessrelease.go | this box could not record its release step, so nothing started | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C61 | internal/console/replicafloor.go | every instance needs one successful deploy of a stateless release before it can run more than one copy. deploy once, then set copies | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C62 | internal/console/replicafloor.go | this deployment is on <release> in its <channel> channel, below <floor>. copies above 1 wait until every channel is on <floor> or later. try again after the next deployment update | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C63 | docs/site/stateless-replicas.md | A stateless app can run more than one copy of each instance on different boxes in your fleet. If one box stops, the other copies keep serving. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C64 | docs/site/stateless-replicas.md | More than one copy needs every box of the fleet and the console on platform v0.35.0 or later. While a box's platform update is still finishing, its previous platform build must be v0.35.0 or later too, because a failed update puts that build back. Every platform release channel must also be on v0.35.0 or later. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C65 | docs/site/stateless-replicas.md | An app needs at least one instance. Each instance needs one successful deploy of its stateless release before the app can have more than one copy. Deploy once, then set copies. An app with more than one copy cannot add an instance: set copies to 1, create the instance and deploy it once, then raise copies again. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C66 | docs/site/stateless-replicas.md | Deploy your apps one at a time. While a copy switches, its box runs the old and the new build side by side, and the platform does not yet check that a box has room for several apps switching at once. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C67 | docs/site/stateless-replicas.md | For an instance with more than one copy, `carlos instances list` prints a second table with one row per copy: its box, build, state, health and workers. The app's overview page counts running copies against the requested total. The [CLI reference](/docs/cli#carlos-instances) has the details. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C68 | docs/site/stateless-replicas.md | The console will not move the platform below v0.35.0 while any app has more than one copy. It cannot stop an operator from putting an older platform build on a box by hand. It also cannot stop a rollback to the previous build after an update finishes. A downgraded box keeps serving, but its copies may switch builds out of order or start again on an older build until the box is updated. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C69 | docs/site/cli.md | [Stateless replicas](/docs/stateless-replicas) covers what an app needs before it runs more than one copy, how deploys switch copies, and what happens when a box stops. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C70 | docs/site/nav.json | Run more than one copy of each instance across your fleet. Learn what happens when a box stops. | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C71 | docs/site/stateless-replicas.md | Before you set copies | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C72 | docs/site/stateless-replicas.md | Setting the count | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C73 | docs/site/stateless-replicas.md | Deploys | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C74 | docs/site/stateless-replicas.md | When a box stops | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C75 | docs/site/stateless-replicas.md | Seeing your copies | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C76 | docs/site/stateless-replicas.md | What the platform does not prevent | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C77 | internal/console/replicafloor.go | this app has no instances yet. create one and deploy it once, then set copies | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C78 | internal/console/replicafloor.go | this app runs more than one copy of each instance, so a new instance cannot be added now. set copies to 1, create the instance and deploy it once, then raise copies again | approved (Luna pass 2026-11-11, delegated by Paul 2026-10-25) |
| SR-4-C79 | internal/console/replicadeploy.go | the new build stopped working on <box> after its switch, so the deploy stopped. other copies keep serving | approved (controller, final wave; Luna-style house rules) |
| SR-4-C80 | docs/site/stateless-replicas.md | A deploy can stop partway. If a copy's switch is not confirmed, or the new build's workers or web process fail on a box after it switched, the deploy stops there. Copies that switched run the new build and the others keep the old one, and the instance's deploy status says where it stopped. Copies stay on different builds until you retry the deploy, deploy a fixed build or roll back. | approved (controller, final wave; Luna-style house rules) |
| SR-4-C81 | docs/site/stateless-replicas.md | `carlos restart --host` restarts a route on the console's own box. Copies never run there, so it refuses an instance with more than one copy. Deploy a new build instead. | approved (controller, final wave; Luna-style house rules) |
| SR-4-C82 | docs/site/stateless-replicas.md | Release note for v0.35.0: once the console is on v0.35.0, a box still on v0.34.x cannot retry a stateless release whose release command failed or whose result is unknown, even with one copy. Ship a new build, or retry after the box is on v0.35.0. | approved (controller, final wave; Luna-style house rules) |
| SR-4-C83 | internal/activator/replicadeploy.go | the new copy could not get the instance's shared secrets, so it did not start. existing copies keep serving | approved (controller; Luna house rules) (drill 1, R21; R21b: also a wake's refusal past its bound) |
| SR-4-C84 | internal/activator/backend_rootfs.go | this copy waits until the instance's configuration is written on this box. nothing ran yet | approved (controller; Luna house rules) (drill 1, R20; round 1: a launch waits too) |
| SR-4-C85 | internal/console/appcopies.go | <n> copies need <n> boxes with room for size <size>. this fleet has <fit>. choose a smaller size | approved (controller; Luna house rules) (drill 1, R19) |
| SR-4-C86 | internal/console/replicaplacement.go | placement blocked: <box> has no room left for this instance's copies (<n> asked), so its copy there keeps running where it is | approved (controller; Luna house rules) (drill 1, R19; round 1 reworded) |
| SR-4-C87 | docs/site/stateless-replicas.md | A box is eligible only if it has room for the instance's size: a size may use at most a quarter of a box's memory, and an app with no size set uses standard. If too few boxes have room, or the box already serving an instance has none, the command says so and changes nothing. | approved (controller; Luna house rules) (drill 1, R19; round 1: the serving box) |
| SR-4-C88 | docs/site/stateless-replicas.md | Raising the count adds the new copies one box at a time, on the build the instance already runs. The copy that is already running keeps serving, and the release command does not run again. Once a deploy has finished on all of an instance's copies, copies added later start on that build straight away, without waiting for each other. | approved (controller; Luna house rules) (drill 1, R18; round 1: additions after a finished deploy) |
| SR-4-C89 | docs/site/stateless-replicas.md | The release command runs only once the instance's configuration is on its box. If you set env or secrets before the instance existed, its first release waits a few seconds for them rather than running without them. If they have not arrived after about three minutes, the release is held as failed without running, and a retry runs it. | approved (controller; Luna house rules) (drill 1, R20; bound added) |
| SR-4-C90 | internal/activator/statelessrelease.go | the release did not run: this instance's configuration was not written on this box in time, so the release is held as failed. retry it once the configuration is there | approved (controller; Luna house rules) (drill 1, R20 bound) |
| SR-4-C91 | internal/console/appcopies.go | <box> serves a copy of <host> and has no room for size <size>. choose a smaller size or move the instance first | approved (controller; Luna house rules) (drill 1 round 1, Astra A2) |
| SR-4-C92 | internal/activator/replicadeploy.go | the new copy's configuration was not written on its box in time, so it did not start. existing copies keep serving | approved (controller; Luna house rules) (drill 1 round 2) |
| SR-4-C93 | docs/site/stateless-replicas.md | An app that creates its own instance.key or report.token file must take those values from a shared source, its configuration or its environment, or run one copy. The platform gives every copy the same CARLOS_INSTANCE_KEY, but it cannot stop each copy of an app from writing a different file of its own. | approved (controller; Luna house rules) (drill 1 round 2, A3 restriction) |
| SR-4-C94 | docs/site/stateless-replicas.md | When a copy switches, its old build stops once the new one serves. A response still streaming from the old build when it stops is cut, as when a box stops. Websockets on the old build disconnect and their clients reconnect to a healthy copy. | approved (controller; Luna house rules) (drill 3, H4) |
| SR-4-C95 | internal/console/appcopies.go | <host> is not tied to one box of fleet <fleet>, and that fleet has more than one box. a release without a local database needs that first, so keep this app on a release with a local database for now | pending (superseded 2026-11-14 by fleet record labels C41, which points at carlos instances label; this text was approved by Paul as SR-5-C01 in copy review u4k4cyxedlsfh72a7vpq3sn2uu; the new text goes to Paul's copy review in docs/drafts/fleet-record-labels/copy-review) |
| SR-4-C96 | internal/console/appcopies.go | <host> runs a release without a local database and is not tied to a box of fleet <fleet>, so a second active box would stop it. move it to a release with a local database before adding a box | pending (superseded 2026-11-14 by fleet record labels C40, which points at carlos instances label; this text was approved by Paul as SR-5-C02 in copy review u4k4cyxedlsfh72a7vpq3sn2uu; the new text goes to Paul's copy review in docs/drafts/fleet-record-labels/copy-review) |
| SR-6-C01 | internal/activator/replicadeploy.go | the new copy's build was not installed on its box within 10 minutes, so it did not start. existing copies keep serving | approved (Luna pass 2026-11-14, delegated by Paul 2026-10-25) |
| SR-6-C02 | instances_copies.go | Starting | approved (Luna pass 2026-11-14, delegated by Paul 2026-10-25) |
| SR-6-C03 | internal/console/appcopies.go | copies above 1 need the console on release <floor> or later. this console runs <build>, which is not a release version | approved (Luna pass 2026-11-14, delegated by Paul 2026-10-25) |
| SR-6-C04 | instances_cli.go | <who> runs <build>, which is not a release version. tying instances to boxes needs release <floor> or later on the console and every active box of fleet <fleet> | approved (Luna pass 2026-11-14, delegated by Paul 2026-10-25) |
| SR-6-C05 | internal/console/notreleasebuild.go | console: build <build> is not a release version. features that need a minimum release stay off. run a release build | approved (Luna pass 2026-11-14, delegated by Paul 2026-10-25) |
| SR-6-C06 | internal/console/fleetcreate.go | this console runs <build>, which is not a release build. it cannot tie new instances to a box of fleet <fleet>. run a release build | approved (Luna pass 2026-11-14, delegated by Paul 2026-10-25) |
