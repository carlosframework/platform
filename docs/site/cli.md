# The CLI

`carlos` is one binary that plays three roles, picked by the first word you
type. Most days you are in the first role: you have an app, and you want it
running somewhere. The second is for people who stand a deployment up and
administer it. The third is what systemd starts on a box.

Run `carlos help` for the same grouping at the terminal, and
`carlos <command> -h` for a command's own flags. This page says what each
command is for and when you would reach for it. It does not list every flag,
because `-h` already does.

Three flags turn up almost everywhere, and the sections below do not repeat
them. `--app` names the app (`-a` for short). `--account` names the account it belongs to, or
`--account-id` when you want a sqid matched as a sqid and nothing else; leave
both off if you belong to exactly one account. `--console` picks which
logged-in console to act through, and you need it only when this terminal is
logged in to more than one deployment.

Most app commands work two ways. Signed in with `carlos auth login`, they go
through a console's API, which is how someone with no box access and no cloud
credentials gets their work done. With `CARLOS_DEPLOYMENT_BUCKET` or
`CARLOS_DEPLOYMENT_DIR` set, they write to the bucket directly. That is the
operator's path. Where a command only works one way, its section says so.

## Describing changes

Add a short description to a mutation with `--message`. Commands sent through the console record it alongside the exact Activity operation and target.

```sh
carlos deploy --message "Fix invoice total rounding" ./app-linux-arm64
```

This applies to `ship`, `deploy`, `promote`, `rollback`, `restart`, `instances create`, `instances delete`, `features set`, `env set`, `env unset`, and `env exec-delivery`. A `deploy` command uses one description for both `ship` and `promote`.

In an interactive terminal, these commands ask for a description by default. Automation never receives a prompt. `restart --dry-run` also never prompts. Use `--no-prompt` to skip the question. To disable the default prompt, add this to `.carlos/config`:

```json
{"message_prompt":"off"}
```

An explicit `--message` still works with either setting. An empty description is valid. Messages must be valid UTF-8, contain no control characters such as line breaks or tabs, and be no longer than 240 Unicode characters. Never include secrets.

Release `--label` and release notes describe the release separately from a mutation message.

## Your apps

Everything from claiming a name to watching a deploy land. None of it needs
access to a box, a cloud console, or the deployment's bucket; that is a rule
the platform holds itself to, and a command that broke it would be a bug.

### carlos auth

Signs the agent or terminal in to a console. `carlos auth login` prints a link to
open and a short code. Open the link in a browser already signed in to that
console, check that the page shows the same code, and approve. The browser
does not have to be on this machine, so this works over SSH. The token lands
in `~/.carlos/credentials` at mode 0600, one entry per console, so a laptop
can hold credentials for the flagship and your own deployment at once.

```sh
carlos auth login
carlos auth whoami
```

Some agents, Claude Code among them, only show you a command's output when
the command ends. For those, run `carlos auth login --no-wait`. It prints the
link and the code, then exits. Show the link to the person, and once they
have approved it, run `carlos auth login --wait` to finish. A code lasts ten
minutes. If it runs out, start again with `--no-wait`.

Do not do this on a box. A box has no browser and no human, and the
long-lived token you would leave behind is a standing credential nobody is
watching; pass `--owner <address>` to
[carlos accounts](/docs/cli#carlos-accounts) instead. `carlos auth default`
shows the console this machine talks to by default, and sets it when you give
it a URL. With `--project` it writes `./.carlos/config`, which you can commit
so a checkout pins its own deployment. With `-d <name>` it shows or sets the
console of one [destination](/docs/cli#deploying-one-checkout-to-several-places).

### carlos config

Edits `.carlos/config` for you, so you never have to hand-edit its JSON.
`carlos config destinations` manages the named places that
[carlos deploy](/docs/cli#carlos-deploy) and every other command reach with
`-d <name>`:

```sh
carlos config destinations add production --console https://carlos.example.com --app shop
carlos config destinations add partner --console https://carlos.example.org --app shop
carlos config destinations
carlos config destinations default partner
carlos config destinations set partner --account me@example.org
carlos config destinations rename partner eu
carlos config destinations remove eu
```

`add` takes `--console`, `--account`, `--app`, `--kind`, `--artifact` and
`--target`, and `--default` makes the new destination the default. `set`
changes the same keys on an existing destination, and an empty value
(`--app ""`) removes a key. `list`, which is also what the bare command does,
marks the destination used when none is named with `*`.

Each verb edits the nearest `.carlos/config` in this directory or above it,
and creates `./.carlos/config` when there is none. `--global` edits
`~/.carlos/config` instead. `add` warns when this machine is not logged in to
the destination's console, and still writes the destination, so you can set
up a console before you log in to it.

These commands never let a file quietly start deploying somewhere new. If the
file already names a console, account or app at the top, adding the first
destination moves those keys into a destination of their own, which becomes
the default. At a terminal, `add` asks what to call it; elsewhere you name it
with `--from-current <name>`. When a second destination is added, the first
one is recorded as the default. Removing the default is refused while more
than one other destination remains.

### carlos apps

Claims an app name, moves an app onto a customer fleet, and deletes or
restores one. Creating goes through the same door the console's New app form
uses, so a name that form would refuse is refused here too.

```sh
carlos apps create --app hello
```

`--region <code>` sets the region the app's instances start in. Without it,
the console picks the region nearest you from your timezone, and the command
prints one line saying which and why:

```sh
carlos apps create --app hello --region uk
```

`--ha` turns on high availability: a second server in the region is kept ready to take over the app. It needs `--region` and an account that has high availability. [High availability](/docs/high-availability) says what it covers.

```sh
carlos apps create --app hello --region us --ha
```

`--analytics` or `--no-analytics` turns analytics on or off for the new app.
Without either, the app follows the account's setting. Only an owner can
choose differently from the account.

A name is also refused when its platform apex, `<app>.<account>.<apps
domain>`, is already taken: by another app's instance, even one in the Trash,
or by any route there at all. The new app would otherwise never get an address
of its own. Renaming an app, or moving it to another account, is checked the
same way. The error names whatever holds the address. Remove that instance
first, or pick another name.

`carlos apps delete` moves an app to the Trash. Every route drops, custom
domains included, the name stays reserved, and you have thirty days to
`carlos apps restore` it, or three for a temporary app. Restoring brings back
releases, channels and the production flag exactly as they were, but no
routes at all, not even the platform apex, so plan on adding those again.
A temporary app is different: its instance records are kept in the Trash, so
its hosts put its routes back on their next pass after a restore, with nothing
to add by hand. Delete is refused while the app is flagged production. Clear
the flag first.

`--place fleet/<name>` at create, or `carlos apps place --target fleet/<name>`
later, puts the app's routes and instances on a fleet your account owns.
`--target ""` brings them back to platform-served. `--target` is mandatory even
in that empty spelling: leaving it off is a usage error, never a silent
clear.

`carlos apps place` refuses an app whose sealed values were sealed to a different key from the target's, and `carlos apps create --place` does the same for an app that already has config. The message lists the values. Unset them, place the app, then set them again and rotate any credential the console minted.

carlos apps place refuses a rootfs app, whatever the target, because a rootfs app's instances do not move. Give a rootfs app its fleet with --place fleet/<name> when you create it, before its first ship. [Rootfs apps](/docs/rootfs) says why.

Two more flags are stamped at claim time. `--control-plane` marks the app as
the control plane, after which it refuses trash, purge, rename and transfer,
and refuses a service credential's promote — owner only. `--build-probe /path`
names a path whose response body carries the running build, `/healthz` serving
`ok abc1234` being the shape; [carlos deploy](/docs/cli#carlos-deploy) then
polls that instead of the `X-Carlos-Version` header, which the edge stamps from
the route row and which therefore reports the new build before the process has
actually restarted. Both are checked against what the console echoes back, so a
write that silently failed is an error rather than a quiet lie.

`carlos apps build-probe` sets that same probe on an app that already exists,
which is the common case: most apps were claimed before anyone thought about
it.

```sh
carlos apps build-probe --app docs /api/version
```

Pass `-` instead of a path to clear it and go back to watching the header. It
is worth setting on anything you deploy often. Without it, a green deploy tells
you the release was adopted, not that the process running the old one ever
restarted — and those look identical from outside.

A temporary app is one `carlos deploy --temporary` created. When its time is
up it moves to the Trash, and it is purged 3 days later instead of 30.
`carlos apps ttl` moves its expiry, anywhere from an hour to 30 days from now.
`carlos apps keep` makes it permanent, and it keeps its `tmp-` name.

```sh
carlos apps list
carlos apps ttl --app tmp-docs 5d
carlos apps keep --app tmp-docs
```

`carlos apps list` shows each app's own region, the region where its new instances start. For an app with a region, it shows the region set when the app was created or changed later. For an app on a fleet, it shows the fleet instead. Where new instances start can differ from where existing instances run. For a pooled app, the app's Running page in the console shows where its instances start.

`carlos apps region` shows where an app's new instances start, and `--set` changes that default:

```sh
carlos apps region --app hello
carlos apps region --app hello --set uk
```

An app's region sets where its new instances start, except for apps whose instances start in a pool. Those instances start in the home region instead. Changing the region moves nothing: existing instances stay where they are, and only instances created afterwards start in the new region when the app uses its region. Use `carlos move` to move one that exists. The new region must be one the platform offers, able to start instances now, and allowed for this app's instances. An app on a fleet is refused because the fleet decides where its instances run. Use `carlos apps place` instead. The command also refuses an app whose instances start in a pool because the app's region does not decide where its new instances start. It also refuses an app in the Trash. Account owners and deployment operators can change the region with this command. In the console, the Region control is on the app's settings page, which only account members can open. Owners and deployment operators who are members can use the control. A deployment operator who is not a member must use the command. The console records who changed it, from what and to what, in the app's activity. After a change, `carlos deploy --region` must name the app's current region.

`carlos apps set` changes how the app's running instances take a new build:

```sh
carlos apps set hello --swap hold
carlos apps set hello --swap-concurrency 3
```

With `--swap overlap`, the default, the new build starts beside the old one
and takes over once it answers its health check, so no request waits. With
`--swap hold`, the old one stops first, and requests wait until the new one
is up. `--swap-concurrency` is how many instances may swap at once on one
box, after the first one has stayed up for ten seconds; it starts at 1. Any
member of the app can change both, here or on the app's settings page in the
console.

`--interactive on` lets any member open a terminal session on the app's instances with `carlos run -it` or `carlos console`. A session can read and change everything the instance can, so it is off until an owner turns it on. Any member can turn it off. Each session also needs a passkey approval. [Interactive sessions](#interactive-sessions) below explains how that works and how to change it.

```sh
carlos apps set shop --interactive on
```

`carlos apps set` also controls the update settings an instance may change:

```sh
carlos apps set shop --instance-control updates,pin --default-updates manual
```

--instance-control names the settings an instance may change itself once instances can act for themselves. --default-updates and --default-major apply wherever an instance has not chosen; --default-channel is the channel new instances are created on.

Set the count with carlos apps set shop --copies 2. Each instance of shop gets two copies on different eligible fleet boxes. The command refuses a count larger than the eligible fleet.

If a box is lost or detached, the requested count stays the same. The platform uses a distinct spare when one is available, otherwise the app runs short until a suitable box returns.

[Stateless replicas](/docs/stateless-replicas) covers what an app needs before it runs more than one copy, how deploys switch copies, and what happens when a box stops.

System operators can also set an app's instance policy: which private addresses its instances may reach and the size each instance runs at. `carlos apps show` reads it back.

```sh
carlos apps set shop --egress-allow 10.0.5.20,10.0.64.0/20
carlos apps set shop --size large
carlos instances set shop-a.example.com --app shop --size xlarge
carlos apps show shop
```

An instance cannot reach a private address unless its app allows it. `--egress-allow` takes the app's whole list, comma-separated, and replaces the list before it. To drop one entry, pass the list without it; `--egress-allow ""` removes them all. Each entry is a single IP address or a private range such as `10.0.64.0/20` or `fd00:5::/64`, with no port or zone. The widest range is /16 for IPv4 or /48 for IPv6. Every range must start at its first address, so `10.0.64.5/20` is refused. Public addresses are refused because instances can reach them already, and so are loopback, link-local, multicast and reserved addresses, the cloud metadata service and the NAT64 prefix, and any range that contains one of them. An app may allow at most 8 entries, and a range counts as one.

An entry can also be a host name, such as `tito-production-red.abc123.euw1.cache.amazonaws.com`, for a managed service whose addresses change. Each box looks the name up through its own nameservers and allows the private addresses it resolves to, at most 8 per name. It asks again when the answer's time to live runs out, at most every 15 seconds and at least every 5 minutes, and a change reaches running instances within seconds, with no restart. An address that drops out of the answer stays allowed for 5 more minutes. When a lookup fails, the box keeps the addresses it had and says so in `carlos status --layout`. A name takes no port, and it counts as one of the 8 entries. Public addresses in the answer are left out because instances can reach them already, and so are addresses the rules above refuse, the box's own addresses, and addresses of boxes that publish their address list. Fleet boxes never publish one, so on your own fleet a name could point at another of your boxes: adding a name trusts whoever controls its DNS. For now, only system operators can add a name. A name can be added only while every box runs v0.59.0 or later. Once an app has a name, do not roll a console back below v0.59.0: an older console drops the app's names the next time it signs the policy.

A change that adds an entry is checked against the deployment's boxes. An entry that covers an address of one of them is refused, and so is any new entry while a box does not publish its address list yet. Boxes that publish no address list are named after the change (fleet boxes never publish one), and each of them still refuses an entry that covers its own address. A range can be added only while every box runs v0.43.0 or later. Single addresses are not affected by the v0.43.0 floor; they keep working on the releases that already support egress allows. Once an app has a range, do not roll a console back below v0.43.0, because an older console cannot read that app's policy, and a later change from it would clear the app's allows and sizes. An allow takes effect only on a box where every instance runs nested (see `carlos status --layout`). It does not take effect while host claims are on. If a box later takes an allowed address, or an address in an allowed range, the console sends an alert.

The sizes are `small` (256 MiB of memory), `standard` (512 MiB), `large` (1 GiB) and `xlarge` (2 GiB), with CPU and IO to match. `carlos apps set --size` sets the app's size, and `--size default` goes back to the build's size. `carlos instances set --size` gives one instance a size of its own, and `--size default` makes it follow the app's size again. A size above `standard` is refused when it is more than a quarter of the memory on the smallest box the app can run on, or when one of those boxes reports no memory total.

On your own fleet, an app can also use 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, measured in GiB. These sizes are refused if the app can run anywhere else. An instance at one of them leaves its box at least 1 GiB or one eighth of the box's memory, whichever is larger, so a 32 GiB box can use 24g at most. Every box the app can run on must report its memory and run a release that supports these sizes. The console must also run that release. Sizes are limits, not reservations. The console warns when the sizes on one box add up to more than it can give. A deploy starts the new build beside the old one. The box needs free memory for the new build's full size. If it does not, the deploy does not start the new build and the old build keeps serving. With more than one copy, every box needs room for both builds at once, so a fleet size may use at most half of a box's room: 12g on a 32 GiB box.

After a size change, the command prints each box's memory committed to awake instances, out of its total. CPU and IO change at once. A larger size's memory applies when an instance next starts or is deployed. A smaller size applies only when the instance starts cold. Restart it to apply the new memory now. `carlos status --layout` shows the size each instance runs at.

The console records the change and announces it. A box in your own fleet usually picks it up within seconds. If the announcement is missed or deferred, its 5-minute check picks it up usually within about 6 minutes, and at most about 11. A box that follows the change index picks it up within seconds. Any other box takes up to about 33 minutes. `carlos apps show` prints the egress allow, the app's size, and every instance with a size of its own. A `!` before an entry means one of the deployment's boxes now holds that address, or an address in that range.

On your own fleet, a system operator can also give one worker of a rootfs app a memory limit of its own. In every copy, that worker then runs in its own cgroup slice at that size, so it cannot take memory from web. Web keeps the app's size.

```sh
carlos apps set shop --process sidekiq --size 12g
carlos apps set shop --process sidekiq --size ""
```

The size is one of `4g`, `6g`, `8g`, `12g`, `16g`, `24g`, `32g`, `48g`, `96g` or `192g`. `--size ""` clears it, for any worker, declared or not. A change applies at the worker's next start: a deploy, a restart or a crash. The console warns when web twice, as during a deploy, and the process sizes on one box add up to more than the box can give.

The console refuses a process size for a worker the serving release does not declare, for web, release or console, and for an app that is not rootfs, runs on a platform box, or has a box under host claims or gVisor. Every instance of the app must first be labelled to a box (`carlos instances label`), and a sized app's instances cannot be created from a seed or an import. The console and every box must run v0.56.0 or later.

Setting the first process size is permanent for the deployment: no console older than v0.56.0 can run on it again, even after every process size is cleared. If the command says the console floor is not confirmed, run it again.

`carlos apps show` prints the process sizes and marks one the serving release does not declare. When the published policy and the console's settings differ, it says how: not published yet, dropped by an older console, republished at a revision, or removed. While an older console holds the policy writer lease, a drop is found only when someone reads the policy, and it is put back once a newer console holds the lease.

If you restore the console's database from before a process size was set, the console removes the sizes the published policies still carry, and `carlos apps show` lists them as removed. Set them again to put them back.

Under host claims, no worker runs. If a worker slice still holds a process on such a box, the box refuses to start the instance and cannot finish stopping it. Both errors name the slice. The platform does not remove it. As root on that box, run `systemctl stop <slice name>`, then start the instance again.

#### Interactive sessions

Every terminal session, from `carlos run -it` or `carlos console`, needs a passkey approval in the console before it opens. This is on for every app with interactive sessions on, so a stolen CLI credential alone cannot open a shell on your instances. [carlos run](#carlos-run) shows what you see when you open one.

Three settings change it:

- `--interactive-passkey on|off`: whether each session needs a passkey approval. It is on unless an owner turns it off.
- `--interactive-owner-approval on|off`: whether each session also needs another owner of the account to approve it with their passkey, after the person who asked. It needs passkey approval on and at least two owners.
- `--interactive-limit <duration>|none`: how long a session may last, in whole minutes from `5m` to `6h`, such as `30m` or `2h`. `none` leaves the 6 hour maximum. A change applies from the next session.

```sh
carlos apps set shop --interactive-owner-approval on
carlos apps set shop --interactive-limit 30m
carlos apps set shop --interactive-passkey off
```

Any member can make sessions stricter: turn an approval on, or set or lower the limit. Making them less strict, by turning an approval off or raising or removing the limit, is for owners and needs the owner's passkey too. `carlos apps set` prints a link and a code, and waits up to 10 minutes while you approve the change in the console. `Ctrl-C` cancels it. Changes that make sessions less strict can only be made while interactive sessions are on.

Turning interactive sessions on or off always turns passkey approval back on. Owner approval and the limit are kept. A deploy script that runs `carlos apps set <app> --interactive on` each time therefore turns approvals back on for an app an owner had turned them off for.

Passkey approval requires a passkey sign-in. Each person approves their own session. Someone who signs in to the console with an email link cannot open a session or turn passkey approval off. The approve page explains this and offers only **That wasn't me**. An owner who signs in with a passkey can turn passkey approval off for the app. The person can also start signing in with a passkey. Any member can still turn interactive sessions off.

After the console upgrade that brought this in, approval is on for every app that already had interactive sessions on. An older `carlos` is refused with a message telling you to update it with `carlos update`. Sessions need a terminal, so no unattended job is affected. Plain `carlos run`, without `-it`, needs no approval.

#### carlos apps interactive

Shows whether interactive sessions are on for an app, who approves each session, and how long a session may last. It also lists interactive sessions open on the app's instances, including the instance, who opened each session, when it opened in UTC, and how long ago. An instance allows one interactive session at a time. If someone else holds it, `carlos console` and `carlos run -it` are refused with a message naming who holds it and since when. Any member of the app can run it. `carlos apps set` changes these settings.

```sh
carlos apps interactive shop
```

#### carlos apps icon

Sets the picture shown beside an app in the console. It can be a PNG, JPEG, GIF, WebP, ICO or SVG of up to 512 KB, and a square one works best. `carlos apps icon remove` takes it away again. You can also do both on the app's Settings page. A console you host yourself needs the PDF service to accept an SVG.

```sh
carlos apps icon set shop logo.png
carlos apps icon remove shop
```

### carlos ship

Ship with --stateless when your app keeps its data outside its box. The release gets no local database, CARLOS_DB or Litestream. You provide and operate its database and other data services. If an HA instance already has a database, the platform keeps it replicated while the stateless release runs. The release can't open it, but the next release that uses a database can.

<!-- COPY: BJ-C9 -->
Ship with --jit when your app compiles code while it runs: a JIT compiler, or a WebAssembly engine such as wazero. Without it, memory is never writable and executable at once. The setting belongs to the release: every process of its instances runs without that protection, and a later release shipped without --jit turns it back on. carlos releases shows jit beside the release.

```sh
carlos ship --app ocr --jit ocr-linux-arm64
```

If the box running the release command disappears, its result may be unknown. The deploy stops and the previous build keeps serving. Deploying again runs the command again, so release commands must be safe to repeat. Rails migrations record completed migrations in schema_migrations.

Publishes a release. The artifact is hashed, stored under its content
address, and recorded in a manifest that never changes afterwards. Shipping
does not change what anything serves. To put a build live in one step, use
[carlos deploy](/docs/cli#carlos-deploy); to put an already shipped release
live, use [carlos promote](/docs/cli#carlos-promote).

```sh
carlos ship --app hello --label "fixing modals" ./hello
```

`--version` is optional once the app has a version target set, and leaving it
off is the point of having one: ship mints the next iteration under it. Use
`--kind static` with a directory to ship a site instead of a binary. `--label`
is one line for humans and shows up in `carlos releases` and in the console,
so write it for the person doing a rollback at 2am.

`--mail submit` declares that the build can send mail through Carlos's submission socket when `CARLOS_MAIL=submit` is set. An app can only switch email submission on once every instance runs a build shipped with it. A rootfs release cannot declare it yet.

`--assets` names a folder your build writes its files to, for example `/assets/`. Repeat it for up to 8 folders. Each must start and end with `/`, be at most 128 bytes, and contain none of `%`, `?`, `#`, `*` or `..`. `/` alone is refused, because it would keep copies of every page. No folder may sit inside another. A static site cannot use it, because a static site is already served from every region. The folders belong to the release, so a rollback to an older build uses the folders that build declared.

Files under an asset folder are fetched without the visitor's cookies or login, so put only public files there. Anything that needs to know who is asking belongs outside those folders.

Servers keep a copy only when your app answers with status 200, a `Cache-Control` that allows it (for example `public, max-age=31536000, immutable`), a `Content-Type` that is not HTML, and no `Set-Cookie`. Each response says what happened in a `Carlos-Cache` header: `hit` came from a saved copy, `miss` had no saved copy yet, so the server fetched it and tried to keep one, and `bypass` was fetched without keeping a copy.

`--image-sizes 48,80,112,160` lets a page ask for images in your asset folders at those sizes without a signed URL, for example `/.carlos/img/w=80/media/avatar.jpg`. Give 1 to 8 sizes in pixels, each 16 to 4096, with none twice. Unsigned, a page may ask for a width from the list, a square of one of those sizes, or a height from the list on its own, fitted inside or cropped to cover. Any other size, a quality or a format needs a signed URL (see [carlos images](/docs/cli#carlos-images)). The sizes need `--assets`, and they belong to the release as the folders do.

--env KEY=VALUE gives every process in the check a variable, such as a placeholder secret or a store setting. The check never reads the app's real config or secrets. It sets CARLOS_SOCKET, CARLOS_DB, CARLOS_HOST and CARLOS_REGION itself, so --env cannot set those.

`--from-release <dir>` ships a release that
[carlos releases pull](/docs/cli#carlos-releases-pull) wrote into a
directory, so another console stores the exact bytes the first one tested.
It ships under the release’s own version, with its label, notes and other
settings, so it takes only `--app`, `--account`, `--account-id`,
`--console`, `--destination`, `--message`, `--no-prompt` and
`--program-change`, and no file arguments. Every file named by the
manifest is checked against it first, and a mismatch stops the ship before
anything is uploaded. The console then refuses any bytes that differ from
the release's digests, and ship checks the digests it answers with.

```sh
carlos ship --from-release ./release --app shop
```

If an app keeps nothing on its box, no database and no files, you can say so about a release you already shipped. Give it a new version with `--version` and `--stateless` together, then promote that version. The files are the same and nothing is rebuilt. Every instance on the channel gets it, so do this only if none of them keeps anything.

```sh
carlos releases pull v12 --app shop --out v12
carlos ship --from-release v12 --app shop --version v12-stateless --stateless
carlos promote --app shop v12-stateless edge
```

### carlos promote

Points a channel at a version you have already shipped.

**Channels belong to the app, not to the platform.** A new app is born with
one channel — `edge` by default — and that one channel is its production.
More channels are opt-in, declared by a pipeline, and named whatever the app
calls them. So there is no universal ladder to memorise: `carlos channels`
lists what this app has, and `carlos pipeline` shows the order promotion must
follow through them.

Leave the channel off and an app with one channel promotes onto it. An app
with several says so, and names them, rather than guessing:

```sh
carlos promote --app hello a1b2c3d          # the app's one channel
carlos promote --app hello a1b2c3d edge     # or name it
```

An app that declares no pipeline keeps the frozen legacy ladder,
`canary → edge → beta → stable` — beta entered from edge and stable from
beta, so "it was signed off on beta" means something, and reaching stable
cuts the release's semver tag. Channels named `canary/<something>` are never
refused, because that is what the fleet itself runs on.

A channel whose pipeline asks for a passkey is promoted onto in the console,
never from a terminal: `carlos promote` (or `carlos deploy`, once it has
shipped) stops there and prints a link. The link opens the app's Releases tab
on that version, with one button; you confirm, then your passkey finishes it.
That holds for an app whose one channel asks for a passkey, too.

Promoting the same version twice succeeds and does nothing. `--hotfix` skips
the ladder and is an operator act: it works on the direct-bucket path only,
and the console refuses it by name, so the flag never quietly does nothing.

### carlos deploy

Ship, promote, and then wait until the app's URL actually serves the new
build. Reach for this one by default; ship and promote separately when you
want the gap between them.

Deploy then watches each box roll the build out. An awake instance counts
once the new build has passed its health check and taken over; on each box
the first one must also stay up for ten seconds before the rest follow. An
asleep instance counts once its box has installed the build, and starts it on
its next request. If the build fails on a box, that box stops rolling it out,
its other instances stay on the build they were serving, and deploy names the
failure and exits with an error.

Where a box does not report its rollout yet, deploy watches the app's URL
instead, and what it watches there is worth knowing, because the two answers
differ. If the app
declares a build probe, deploy asks the app's own process which build it is
running, and `live` means the process cycled. If it does not, deploy watches
the `X-Carlos-Version` header — and the edge stamps that from the route row
the moment adoption moves the symlink, whether or not anything restarted. So
a probe-less deploy can print `live` over a process still running the old
binary, and it says so while it waits. Set one with
[carlos apps build-probe](/docs/cli#carlos-apps); it is a single command per
app.

A host behind a password gate ([carlos gate](/docs/cli#carlos-gate)) is watched like any other. Deploy asks the console for a pass that lasts 15 minutes and checks the version through the gate with it. The console only hands one to someone who could already remove the gate, or to a deploy credential for a host on a channel it can deploy its own build to. Each one is recorded in the app's activity log. If the console refuses a pass for a static site, the host is left unchecked and the deploy still succeeds. Otherwise a deploy without a pass keeps waiting and will likely time out.

```sh
carlos deploy --app hello ./hello
```

Without `--version`, deploy names the release after your latest git commit, and refuses if you have changes you haven't committed. If there is no commit, or no git repository at all, it makes a name from the build itself, like `build-3f9a1c2b7d4e`. The same build always gets the same name, and any change gets a new one.

`carlos deploy --app hello --env PORT=8080 ./hello` creates the app and its first instance if they are missing, then deploys your built binary and waits for it to serve. Existing instances stay unchanged. Use `--region` to choose a new app’s region; for an existing app, it checks the region.

Repeat `--env KEY=value` to set ordinary variables before shipping. They go into the environment bundle shared by the selected instances. If those instances use different bundles, select one with `--host`. Values are not printed, but remain in shell history; use `carlos secrets set` for secrets.

The console must support instances and provide a platform domain. Trashed apps are not restored. If setup fails partway through, the app, instance or variables already created remain. Fix the reported error and retry.

Signed-in only. With saved project defaults you can run `carlos deploy` with
no arguments and no questions. A first run at a terminal fills the blanks by
asking. If your account owns no apps yet, it offers to claim one named after
the directory you are in, through the same door as `carlos apps create`. It
then asks which artifact to ship, works out from what you point it at whether
that is a binary or a site, and offers to save both answers as the project's
defaults. With neither arguments nor defaults and no terminal to ask at — CI,
usually — it refuses instead of guessing. `--channel` overrides the channel it
picks (normally the one the app's instances already follow), and `--host`
scopes the watch to a single instance. A static site needs that second flag,
having no instances to resolve a channel from.

```sh
carlos deploy --app website --kind static --host www.example.com ./dist
```

`--mail submit` declares that the build can send mail through Carlos's submission socket. It has the same meaning as [carlos ship](/docs/cli#carlos-ship). Once email submission is on for the app, deploy every build with it. A build without it is shipped but not promoted.

`--swap hold` ships a release that stops each instance before starting the
new build, for a migration the previous build cannot share the database
with. It applies to that release only; `carlos apps set --swap hold` makes it
the rule for the app.

To try a build that failed again, once you have fixed what it depended on,
promote it again with `--retry`. Every box where it failed tries it again:

```sh
carlos promote --app hello --retry a1b2c3d edge
```

Without `--retry`, promoting a build that is already on the channel does
nothing.

When `carlos deploy` creates your first app, it sends your timezone so the
console can pick the region nearest you, and prints the choice. `--region
<code>` chooses instead. On an app that already exists, `--region` must
match the app's region, or deploy stops before shipping anything. That is
the app's current region after any `carlos apps region --set`. If `carlos
deploy --region` names another region, deploy stops before shipping
anything. Deploy never moves an instance to match the app's region.

`carlos deploy` takes the same repeatable `--assets` flag and passes it to the ship. Save the list as `"assets": ["/assets/"]` in `.carlos/config` and a bare `carlos deploy` declares it on every release. A flag on the command line replaces the saved list for that run, and `--no-assets` ships with none. A release that declares no folders gets no copies, so deploying a build without them turns copying off for that build. `--assets` and `--no-assets` cannot be given together.

`carlos deploy` takes the same `--image-sizes` flag and passes it to the ship. Save the list as `"imageSizes": [48, 80, 112, 160]` in `.carlos/config` and a bare `carlos deploy` declares it on every release. A flag on the command line replaces the saved list for that run, and `--no-image-sizes` ships with none. A static site ignores saved sizes. `--image-sizes` and `--no-image-sizes` cannot be given together.

`--temporary` creates a new app for a static site that cleans up after
itself. It is named `tmp-` plus six random letters and digits, or
`tmp-<name>` with `--app <name>`, and lives 7 days unless `--ttl` says
otherwise (1h to 30d). `--ttl` on its own implies `--temporary`. A temporary
app is served only at its own platform address, so `--host` and
`--kind binary` are refused with it, and an account holds at most 20 of them.

```sh
carlos deploy --temporary --ttl 3d ./dist
```

#### Following a deploy from somewhere else

`--no-wait` returns once the build is promoted, without watching it roll out. `--json` prints one line of JSON on stdout once the console has answered the promote, and sends everything else to stderr:

```json
{"app":"hello","build":"3f9a1c2","channel":"stable","result":"promoted"}
```

`result` is `promoted`, `held` (promoted, and waiting out the channel's bake window) or `proposed` (shipped, and waiting for someone to confirm the promote at `console_url`). After `promoted` or `held`, a script can follow the build with [carlos rollout status](/docs/cli#carlos-rollout), given the same console, account, app, channel and build. A static site, or a channel no instance follows, has no rollout to follow.

#### Markdown variants for a static site

Put `shop/index.html` beside `shop/index.md` to offer HTML and Markdown at
`/shop/`. For a page at `/page.html`, put `page.html` beside `page.md`.
Ship both files. No application server or configuration switch is needed.

The edge serves the Markdown file when the request's `Accept` header gives
`text/markdown` a positive quality value (`q`) strictly higher than
`text/html`. This request prefers Markdown.

```sh
curl -H 'Accept: text/markdown;q=1, text/html;q=0.5' https://example.com/shop/
```

If `q` is omitted, its quality is 1. A more specific media range takes
precedence over a wildcard when determining each type's quality. If
qualities are equal, `Accept` is missing, or neither type is acceptable, the
edge serves HTML. A page without a Markdown twin continues to serve HTML. A
Markdown file alone does not create a page or a directory index.

The served Markdown has the content type `text/markdown; charset=utf-8`. For
a page with a twin, both representations include `Vary: Accept`, including
HEAD, conditional and range responses. Existing `Vary` values are preserved,
with `Accept-Encoding` included when the response is compressed.

The existing slash redirects and `_redirects` rules apply before selecting
a representation. For example, `/shop` still redirects to `/shop/` unless
your redirect rules override that behaviour. You can request
`/shop/index.md` or `/page.md` directly as ordinary files.

#### Redirects for a static site

Put a file named `_redirects` at the top of the site directory. It uses the
format Netlify and Cloudflare Pages use: one rule per line, with a source, a
destination and an optional status.

```text
# source           destination              status
/old-page          /new-page                301
/blog/*            /posts/:splat            301
/docs/:slug        /guide/:slug             302
/app/*             /app/index.html          200
https://www.example.com/*  https://example.com/:splat  301!
/*                 /404.html                404
```

- A source is a path, or a URL with a host. A URL source applies only to
  requests for that host, so the last-but-one rule sends `www` to the apex.
- `:name` matches one path segment. A `*` at the end matches the rest of the
  path, and the destination gets it as `:splat`.
- The status is 301 when you leave it out. 302, 303, 307 and 308 are also
  redirects. 200 serves the destination's file at the requested URL, which
  is how a single-page app serves its client-side routes. 404 serves the
  destination's file as the not-found page.
- A 200 or 404 rule takes a path in the same site. A redirect can also go to
  another host.
- A request's query string is kept unless the destination has one of its
  own.
- When a file exists at the requested path, the file wins. Add `!` to the
  status (`301!`) to make the rule win.
- Rules apply in order, and the first rule that matches is used. A line
  starting with `#` is a comment.

`carlos ship` and `carlos deploy` refuse a `_redirects` file with a line they
cannot use, and name the line. Netlify's conditions, such as `Country=`, and
proxying to another host are not supported. A file can have up to 2,000
rules. The edge does not serve the `_redirects` file itself.

A folder requested without its trailing slash, such as `/blog/post`, is
redirected with a 301 to `/blog/post/`, where its `index.html` is served.
Each page then has one address, and relative links in the page resolve
against its own folder. If the site's `_redirects` rules name that path, or
redirect its slash form, the folder is served at the path as asked instead.

#### A not-found page for a static site

Put a file named `404.html` at the top of the site directory. When no file
answers a request, the edge sends that page with a 404 status, as GitHub
Pages, Netlify and Cloudflare Pages do. Without one, the edge sends a plain
text 404.

- Only the `404.html` at the top counts. One in a folder is an ordinary
  file.
- `_redirects` rules apply first. A rule that ends in `404`, such as
  `/docs/*  /docs-missing.html  404`, still picks its own page.
- The page is sent with `Cache-Control: no-cache` and no `ETag`, so browsers
  check again before reusing it and a missing page never sticks.
- A `404.md` beside it is served to requests that prefer Markdown, as for
  any other page.

#### Response headers for a static site

Put a file named `_headers` at the top of the site directory to set response
headers on the paths you choose. It uses the format Netlify and Cloudflare
Pages use: a path on a line of its own, then the headers for it, each on an
indented line below it.

```text
# Released versions never change.
/1.0.0/*
  Cache-Control: public, max-age=31536000, immutable
  Access-Control-Allow-Origin: *

# The latest 1.x moves with each release.
/1/*
  Cache-Control: public, max-age=300
  Access-Control-Allow-Origin: *
```

`Access-Control-Allow-Origin: *` lets pages on other sites fetch these
files, load them as JavaScript modules and pin them with integrity hashes. A
plain stylesheet or script tag works without it.

- A path works as a `_redirects` source does. `:name` matches one segment, a
  `*` at the end matches the rest of the path, and a URL with a host applies
  only to requests for that host.
- Rules match the address the browser asked for, before any `_redirects`
  rewrite. If `/1/*` is rewritten to `/1.0.0/:splat`, a request for
  `/1/site.css` gets the headers for `/1/*`.
- Every rule that matches applies. When two set the same header, the one
  lower in the file wins, so put general rules first and specific ones after
  them.
- Headers are sent with a file served normally, including its 304 and range
  responses. Redirects and errors don’t get them. A not-found page, your `404.html` or one you set in `_redirects`, gets only `Content-Security-Policy`, `X-Content-Type-Options`, `Referrer-Policy` and `X-DNS-Prefetch-Control`.
- A `Cache-Control` rule replaces the `no-cache` every file gets by default.

These headers can be set:

| Header | Values |
| --- | --- |
| `Cache-Control` | any list of directives, such as `public, max-age=300` |
| `Access-Control-Allow-Origin` | `*` |
| `Access-Control-Expose-Headers` | a list of header names |
| `Cross-Origin-Resource-Policy` | `same-origin`, `same-site` or `cross-origin` |
| `Timing-Allow-Origin` | `*` |
| `Content-Security-Policy` | a policy, such as `default-src 'self'` |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | one or more policies, such as `no-referrer` |
| `X-DNS-Prefetch-Control` | `on` or `off` |

`carlos ship` and `carlos deploy` refuse a `_headers` file with a line they
cannot use, and name the line. Any other header is refused too. A file can
have up to 100 paths. The edge does not serve the `_headers` file itself.

#### Two builds at once

When a new build reaches an awake instance, it starts beside the old one,
and for a few seconds both run. They share the instance's database and its
scheduled work. The new build's migrations run while the old build is still
serving, so both builds must work with the database in between:

- Add in one release and remove in a later one. A new column, table or index
  goes in one release; dropping the old one waits for the next.
- Keep the names of scheduled work (`carlos schedule`) the same across the
  two builds.

When a release cannot follow these rules, ship it with `--swap hold`, or set
the app to `hold` with `carlos apps set`. Each instance then stops before the
new build starts, and requests wait until it is up.

#### Deploying one checkout to several places

When one project deploys to more than one console, or as more than one app,
name each place in `.carlos/config` under `destinations` and pick one with
`--destination` (`-d` for short):

```json
{
  "default": "production",
  "artifact": "./bin/server",
  "destinations": {
    "production": {"console": "https://carlos.example.com", "account": "me@example.com", "app": "shop"},
    "partner": {"console": "https://carlos.example.org", "app": "shop", "target": "linux-amd64"}
  }
}
```

```sh
carlos deploy -d partner
carlos logs -d partner
```

Each destination takes the same keys as the top of the file, and any key it
leaves out comes from the top of the file. Here both destinations ship
`./bin/server`. Every command that takes `--console` also takes
`--destination`, and `CARLOS_DESTINATION` does the same job for a whole
shell. With no destination named, the file's `default` applies. A file with
only one destination needs no default. A file with several destinations and
no default refuses to guess, and so does a destination name that no config
file defines. Saved answers go into the destination you are using.
[carlos config destinations](/docs/cli#carlos-config) adds, changes and
removes destinations, so you don't need to edit the file yourself.
`--target` is unrelated: it names the platform (GOOS-GOARCH) a binary was
built for.

#### Staging tests X, production promotes X

To run in production the exact build that staging tested, copy the release
from one console to the other instead of building it twice. Use two CI jobs,
each with its own deploy credential (`CARLOS_SERVICE_TOKEN`) for `shop`.

Job 1 runs against the staging console. It ships a named version, promotes
it so staging serves it, waits until the app's `X-Carlos-Version` header
shows that version, and runs your tests. Then it pulls the release into a directory and keeps that
directory as a CI artifact:

```sh
export CARLOS_CONSOLE=https://staging.example.com
carlos ship --app shop --version v12 ./bin/server
carlos promote --app shop v12 edge
# wait up to about 10 minutes for staging to serve v12, or fail the job
for i in $(seq 30); do
  curl -sI --max-time 10 https://shop.staging.example.com/ | tr -d '\r' | grep -qix 'x-carlos-version: v12' && break
  [ "$i" = 30 ] && { echo "staging never served v12" >&2; exit 1; }
  sleep 10
done
# run your tests against staging here
carlos releases pull v12 --app shop --out release
```

Job 2 runs against the production console. It downloads the artifact, ships
the same release and promotes it:

```sh
export CARLOS_CONSOLE=https://carlos.example.com
carlos ship --from-release release --app shop
carlos promote --app shop v12 edge
```

The files are byte-identical on both consoles, though the manifests differ:
each console writes its own manifest and signs its own channel pointers.
Production refuses any file whose digest differs from the release's, and
stores nothing. A deploy credential can promote to `canary`,
`edge` and `beta`, but not `stable`.

### carlos rollout

See where a build has got to, for a deploy you are not watching.

```sh
carlos rollout status --app hello 3f9a1c2
carlos rollout status --app hello --channel stable --json
```

It reads the console, prints where things stand, and returns without waiting. It never requests your app's URL, so it does not wake a sleeping instance. Without a build, it reports on the one the channel serves now.

| State | Meaning | Exit code |
|---|---|---|
| `succeeded` | Every instance is running the build, or is asleep with it installed | 0 |
| `failed` | The rollout is over, and at least one instance failed or stayed on its last good build | 5 |
| `running` | At least one instance is still rolling out | 3 |
| `unknown` | At least one instance has no report. Its box may not have seen it yet, or may not send rollout reports | 3 |
| `not_current` | The channel serves another build: this one was replaced, or never promoted | 4 |
| `untracked` | At least one instance can't be followed this way: a static site, an instance that runs as copies, or one whose box says it can't report. Check its URL instead | 1 |

Any other error also exits 1, such as a build that was never shipped or a console that could not be reached. So 5 is the only code that means the deploy failed. With `unknown` or `untracked`, look at each instance's own state: one may have failed while another could not be seen.

`--json` prints the same answer as one line: `app`, `build`, `channel`, `state`, `final`, `serving` (the build the channel serves now), `checked_at` and `instances`, plus `reason` and `promoted_at` when there is one. Each instance has a `host` and a `state`, and a `public_host`, `box` and `reason` when it has them.

`final` is true when there is no point asking again about this rollout. For `succeeded` and `failed`, the rollout is over, as far as `carlos deploy` would watch it. For `untracked`, this command can't tell, and other instances may still be rolling out. A sleeping instance counts as done once the build is installed, and can still fail when it first wakes.

When `final` is false, ask again, and set your own time limit: a box that has gone quiet can leave a rollout `running` or `unknown` for as long as it stays that way.

### carlos canary

Deploy onto a host and a channel belonging to this branch alone, so nothing
the app already serves changes. It creates the canary's instance record if
it needs to, ships, promotes, and then waits on the canary URL's own
`X-Carlos-Version` — the same proof [carlos deploy](/docs/cli#carlos-deploy)
demands, pointed somewhere that cannot disturb production.

```sh
carlos canary --app jam ./jam
```

The name defaults to the current git branch, slugified; `--name` overrides
it. A branch called `new-queue` gives you the channel `canary/new-queue` and
the host `new-queue-jam.<your account>.<apps domain>`. Since the same string
has to be both a channel segment and a hostname label, an explicit `--name`
is checked rather than quietly repaired — lowercase letters, digits and
dashes. The name and the app share one hostname label, so together they can be at most 63 characters.

`--region <code>` places a new canary in that region (default: the app's
region). It is refused for an existing canary in another region, and for an
app that runs on one of your fleets.

`--mail submit` declares that the build can send mail through Carlos's submission socket. It has the same meaning as [carlos deploy](/docs/cli#carlos-deploy).

Promotion into a canary is allowed from any rung, unless email submission is
on and the build lacks `--mail submit`. A canary does not cost you a rung:
canary channels sit outside every pipeline, so a build that has been on one
still enters the pipeline as a fresh build. You can canary a build, then
promote it to your entry channel, without changing the ladder.

**If your app carries config, reach for `--environment`.** A canary is a
second instance standing alongside a live one, and config in CARLOS is
per-app: with no bundle of its own the canary serves the app's default one,
where every origin-shaped value names the app's *main* host. Anything keyed
to that single scalar — the `Origin` header the app compares against,
magic-link URLs, a WebAuthn RP ID, the cookie `Secure` flag — refuses
requests on the canary host, so the canary serves GETs perfectly and fails
every form submission. The verb says so when you leave the flag off.

```sh
carlos env --app jam --environment jam-canary JAM_ORIGIN=https://new-queue-jam.bab.oncarlos.com
carlos canary --app jam --environment jam-canary ./jam
```

```sh
carlos canary ls --app jam
carlos canary rm --app jam --name new-queue
carlos canary retire --app jam --name new-queue
```

`ls` shows each canary's host, what it is serving, which config bundle it is
bound to, and what is left of its seven-day lease — refreshed every time you re-promote, so an active canary
never expires and a forgotten one starts saying so. An expired lease only
warns: the canary keeps serving and nothing is deleted.

`rm` deletes the instance record: the host stops being served and the
process goes away. The channel stays, followed by nothing. `retire` deletes
the channel itself. It refuses while any host follows the channel, and until
the app’s instances have been unchanged for 15 minutes, so run it after that
quiet period. Shipped releases are never deleted. The Retire button on the
app’s Releases tab in the console does the same.

One thing this is not: traffic splitting. A canary is a URL, not a
percentage of production traffic on the app's own hostname.

### carlos devbox

Publish a dev server or a folder as an HTTPS link on a shared devbox, for people on eg a tailnet. A live link follows your dev server on 127.0.0.1, so edits show up as you save. A folder link serves a copy of the folder, and sharing it again replaces the copy.

```sh
carlos devbox share --port 5173 shop
carlos devbox share --dir ./dist docs
carlos devbox unshare shop
carlos devbox list
```

If you work through an AI agent, run both the dev server and carlos devbox share outside the agent's sandbox. A dev server started inside the sandbox listens where the devbox cannot reach it, and the sandbox also stops the command from reaching the devbox service.

### carlos restart

Cycles running processes with no new version and no config change. This is
the answer to a wedged instance.

```sh
carlos restart --app hello
```

It reports the restart as *requested*, which is the honest word: the console
touches one small object and every box serving the app notices within
seconds. Long-running tenants come back within seconds. Exec-backed instances
stop within seconds and respawn on their next request, which for an idle app
may be a while. Nothing is stuck: the instance comes back with the next
request that needs it. Hibernating instances are left asleep.

An app that runs more than one copy of an instance refuses `carlos restart --app` and `--environment`, because every copy would restart at the same time. Deploy a new build instead: its copies switch one box at a time.

#### Restarting less than the whole app

An app is not always a small thing. One app can own a relay, a router, a
tunnel and every customer instance — so "restart the app" can mean cycling all
of production to pick up one credential that reached one route. Two flags
narrow it:

```sh
carlos restart --app titogo --host bill.example.com
carlos restart --app titogo --environment relay
```

`--host` cycles exactly that route. `--environment` cycles every route reading
that named config bundle, which is the one to reach for after a
[carlos secrets set](/docs/cli#carlos-secrets) or
[carlos env set](/docs/cli#carlos-env) on the same `--environment`: a bundle is
delivered to an environment, so "restart what reads this" is the request that
follows it.

Both narrowed forms print the routes they addressed — host, environment, the
unit that owns the process where there is one, and which of them were asleep
and so left alone. `--app` on its own still prints the single line it always
has; `--dry-run` is how you see its set.

```sh
carlos restart --app titogo --environment relay --dry-run
```

A dry run resolves the selector, names every route it would cycle, and stops
there. Nothing is written and nothing restarts.

Precedence, when you give both: `--host` wins, but only after the console
checks that the host really does read that environment. If it does not, the
command refuses rather than picking one — one of the two flags is a typo, and
this is not a verb to guess on. A selector that matches nothing is refused the
same way, and the refusal lists the hosts or environments the app actually
has. Nothing is ever widened back to the whole app.

Two limits worth knowing. The console resolves the selector against its own
box's registry, and it refuses a selector nothing there matches — so on a
multi-box fleet you can only ask for a `--host` or an `--environment` that at
least one route on the console's own box reads, and the printed set is what
that box can see. A request it does accept is a bucket object every box
converges on, and each box applies the same selector to its own routes; those
other routes are cycled without appearing in the list. And a console or a box
that predates these flags does not understand a narrowed request: the console
answers that it has no such door, and a box that has not been rolled yet simply
does nothing. Neither one turns it into a restart of everything.

### carlos db

Reads a copy of an instance's database. The platform keeps a replica of
every sleeping instance's database. This command restores that replica on
your machine. It never touches the live database.

```sh
carlos db pull --app hello --out hello.db
carlos db query --app hello --sql "SELECT count(*) FROM users"
```

`pull` saves the copy at the path you give with `--out`. The path must not
exist yet, and the file is readable only by you. `query` restores a fresh
copy, runs one query against it, and prints the rows to stdout with a header
row, separated by tabs. The copy is deleted when the query finishes.

Both say how recent the copy is: the last transaction it holds, and when
that transaction was written. A sleeping instance's copy is as recent as its
last sync before it went to sleep. A busy instance can be ahead of its copy.

To read the database as it was at an earlier time, add `--at` with a time
in RFC 3339 form, such as `--at 2026-10-07T14:00:00Z`. The copy holds every
change replicated before that time. It can be a little older than the time
you give, never newer, and the command says which transaction it stopped
at. How far back you can go depends on how much history the platform keeps
for the instance. Ask for a time earlier than that and the command names
the oldest time you can use instead.

The copy is read-only. A query that tries to change it fails with SQLite's
own error, `attempt to write a readonly database`. That is on purpose.
Changing a copy would change nothing on the instance, and a command that
seemed to succeed would say otherwise.

If the app has more than one instance, name one with `--instance`. Only instances that sleep have a database copy. An instance on your own fleet or in a pool cannot be read this way, and the command says which.

When an instance keeps its data in a different region from the console's, `carlos db query` runs in that region. A server there restores the copy, runs your query and sends back only the rows. `carlos db pull` fetches the copy's files from there and restores them on your machine. Both are encrypted for your terminal on the way, so nothing in between can read them, and nothing is printed or saved until all of it has arrived and been checked. In that region, a query's copy can be at most 2 GB once restored, the query runs for at most 5 minutes, and the rows can total at most 64 MB. A pull can fetch at most 2 GB.

### carlos run

Runs one command of your app against one instance, as that instance: the same build, user, directories, database and environment it serves with. Output streams back to your terminal about a second behind, and carlos exits with the command's own status.

```sh
carlos run --app shop --instance shop.example.com --file orders.csv -- import orders.csv
```

Any person who is a member of the account can run a command. A service credential cannot. The one exception is a `run` credential, which can run the commands it was minted with. [Runs from a service](#runs-from-a-service) says how.

Each --file is uploaded with the request and placed, under its own name, in the directory CARLOS_RUN_DIR names. Together they can come to 64 MB. The directory is deleted when the run ends.

The command runs for at most 30 minutes unless you pass --timeout, up to 6 hours. Ctrl-C cancels it on the box. A second Ctrl-C stops waiting, and the cancel still happens. If your terminal goes away the run carries on, and carlos run --app <app> --instance <host> --follow <id> picks its output up again. carlos prints that command when the run starts. Output is kept until carlos has read all of it, and for 24 hours at most. A deploy or a restart of the app leaves a running command on the build it started on, and `carlos logs` says so. When the app's new build declares a release command, that release waits for a running command to end.

A hibernating instance is woken first. A live one keeps serving, and the command opens the same database beside it. One run at a time per instance. carlos run needs the instance's box on the nested layout, and it is refused while the instance is moving.

For a rootfs app the command after -- runs inside the instance's image and is found on the image's PATH.

On a customer fleet, the instance's box reaches the console for the run itself, so carlos run works there as it does on any other box.

With `-it`, the command runs in a terminal session instead: what you type goes to it and its screen comes back, so a REPL or a shell works. The app must allow it first, with `carlos apps set <app> --interactive on`, which only an owner can do. A session ends when the command exits, after 30 minutes without a keystroke, at 6 hours or at the app's shorter limit, or soon after your connection drops. A deploy or a restart of the app leaves an open session running the build it started on until it ends. The deploy does not wait, and carlos prints a line naming the build that is now live. A deploy or restart that has to stop the instance before it starts it again, a move of the instance and a restart of its box end the session. `Ctrl-C` and `Ctrl-D` go to the command. One session at a time per instance, beside any run. Who opened it, where, when it ended and how are in the audit log. What you type and what it prints are not kept.

```sh
carlos run -it --app shop --instance shop.example.com -- bin/rails console
```

Before the session opens, you approve it with your passkey. `carlos` prints a link and a code:

```text
shop.example.com needs your approval to open this session.
open https://console.example.com/sessions/approve?code=WXYZ-2345
and check it shows WXYZ-2345; waiting up to 10 minutes; Ctrl-C cancels
```

Open the link in a browser signed in to the console, on this computer or another device such as your phone. Check that the page shows the same code, the app, the instance and the command, then approve with your passkey. If you did not ask for it, choose **That wasn't me**. With owner approval on, `carlos` then prints the same link and code again. Send them to another owner of the account, and the session opens once they approve it too. If nobody approves within 10 minutes, nothing opens. Run the command again for a fresh code. [Interactive sessions](#interactive-sessions) explains how an owner changes this.

`carlos run` exits with the command's own status, 128 plus the signal number when a signal ended it, 124 when it timed out, 125 when it was interrupted or the instance let go of it without a result, 130 when you cancelled it, 3 when the box refused it or did not pick it up within 60 seconds, and 2 when the console refused it.

A session exits with the command's own status, 124 when it ended for lack of keystrokes or at its time limit, 125 when it was interrupted or its box's connection dropped, 130 when you cancelled it before it started, 3 when the box refused it or none opened it within 60 seconds, 2 when the console refused it, and 1 when `carlos` lost its connection to the console.

carlos logs shows when each run started, who asked for it and how it ended. The command's output is not kept there. A service's run reads "started by service ci", with the person it named, if any, marked as the service's statement.

If you cannot tell whether a run started (the connection dropped as you sent it), start it with `--idempotency-key <key>`. The key is a string you choose: 1 to 128 characters of letters, digits, dots, underscores, colons and hyphens. Run the same command again with the same key and the same files, and carlos says `already started: run <id>` and follows that run, instead of starting a second. Each `--file` is hashed first, because a key only matches a request that is the same in every byte. The same key with a different command, timeout or file is refused with `idempotency_key_reused`. A key is yours alone: no other person or service can see it or collide with it. It is honoured for 24 hours, or until you have made 32 newer keyed admissions on that instance, whichever comes first. After that the same key starts a new run. If the run has since finished and its output was read, or has been cleared away, carlos says `run <id> was already started with this key, and its output is no longer kept` and exits 2: the run happened, but there is nothing left to follow.

Arguments are kept in the account's audit log, with who ran them. Never put a secret in an argument. Pass it in a --file, or keep it in the instance's environment.

#### Runs from a service

A server that has no person at a terminal, such as a back office that imports an account's data, can start and follow runs with a `run` credential. The account owner mints it:

```sh
carlos services create --role run --app shop --commands "import classic,import sync" fleet-runs
```

`--app` and `--commands` are both required. A `run` credential starts, follows, cancels, expires and acknowledges runs of its own app's instances, and does nothing else. No other role can run commands, `admin` included: a credential that can provision instances cannot run commands on them unless it was also minted for that.

`--commands` is a comma-separated list of prefixes, and each prefix is its words separated by spaces. A run is allowed when its arguments start with every word of at least one prefix, compared word for word and exactly. With only `import classic` granted, `import classic --slug acme` runs, and `import classical`, `import` and `import sync` are refused. **A prefix also allows every flag and argument after it**, so grant the shortest prefix that names the work you mean, and do not grant `import` when you mean `import classic`. A prefix of no words is refused. A word is valid UTF-8 of 1 to 128 bytes with no spaces, commas or control characters, and a credential may hold up to 32 prefixes. A refused command answers 403 `command_not_granted` before anything is stored.

The list is fixed at mint. `carlos services ls` shows it, rotating a credential keeps it, and there is no way to edit it: mint a new credential to change what it may run. People are not limited by any list.

A service sees and acts on only the runs its own credential started. Another service's run, a person's run and a run of an earlier credential that had the same name all answer `not_found`, as if there were no such run. Members of the account see every run, a service's included. When a service's run holds an instance, a service that did not start it is told that the instance has a run open and nothing more.

A service may say who a run is for, by sending `on_behalf_of` with an email address of at most 254 bytes. It is recorded on the service's word and checked for nothing but its shape, so it grants nothing. Every place a run is shown reads "run by service ci for ada@example.com (as stated by the service)", or "run by service ci (scheduled)" when it names no one. A person's run cannot send it.

#### The run API

`carlos run` is a client of these routes. A service calls them with its credential as a bearer token, and a person with a signed-in token. Under `/api/cli/apps/<account>/<app>/instances/<host>/runs`:

- `POST` creates a run. The body is multipart: a `meta` part first, as JSON (`argv`, `timeout_s`, `files` as a list of `name`, `size` and `sha256`, and `on_behalf_of`), then one `file` part per file, in the order and under the names `meta` gave. It answers `202` with the run's `id`, `host` and `state`.
- `GET /<id>?after=<seq>` pages the run's output from after chunk `seq`, and carries the result once the run has one.
- `POST /<id>/cancel` and `POST /<id>/expire` cancel a run, or give up on one no box has picked up.
- `POST /<id>/ack` with `{"last_seq": n}` says the output has been read, so the console can delete it.
- `GET ?key=<key>` answers `{"run_id": "..."}` for the run a key started, or `404`.

Every refusal a run route makes has a `code` beside its `error` sentence, for a caller that has no person to read the sentence. Not being signed in, a credential of the wrong role and an account the caller is not in are answered as they are on every other route, without a code, and tell themselves apart by status.

- `not_found`: no such instance, or no such run. For a service, also a run it did not start.
- `host_claim`: this console runs with host claims, which cannot yet run commands, so it refuses every run for everyone. The same refusal comes to a `run` credential.
- `rate_limited`: too many run requests. Wait a minute.
- `unavailable`: the console's store is not available. Try again.
- `record_failed`: the console could not record the run or the change. Try again.
- `read_failed`: the console could not read the run. Try again.
- `not_runnable`: the instance is of a kind `carlos run` does not work on.
- `moving`: the instance is moving. Run it once the move has finished.
- `run_open`: the instance already has a run open. A service that did not start it is not told whose it is.
- `malformed`: the request is not shaped as above.
- `invalid_request`: the command, timeout, files or sha256 values in `meta` are not acceptable.
- `files_too_large`: the files come to more than 64 MB.
- `import_uncommitted`: the instance is an import that is not committed yet.
- `command_not_granted`: this credential was not minted for that command.
- `on_behalf_of_invalid`: `on_behalf_of` is not an email address of at most 254 bytes, or a person sent it.
- `run_started`: the run has already started, so it cannot be expired.
- `run_ended`: the run has already ended, so it cannot be cancelled.
- `run_not_finished`: the run has not finished, so it cannot be acknowledged yet.
- `last_seq_mismatch`: the acknowledgement named a chunk other than the run's last.
- `idempotency_key_invalid`: the key is not 1 to 128 characters of letters, digits, dots, underscores, colons and hyphens.
- `idempotency_key_reused`: the key was used for a different request.
- `keys_not_ready`: this console does not take keys yet. See below.
- `file_hash_mismatch`: the bytes of a file are not the sha256 `meta` declared for it. This is a 400.

A create with an `Idempotency-Key` header is admitted at most once. A retry with the same key and the same request answers `202` with the same body and `"replayed": true`, and starts nothing. Keyed creates carry three rules:

- `meta` must declare each file's sha256, in either case. A file whose bytes do not match is refused as `file_hash_mismatch`.
- A refusal is not remembered, and a key is evaluated afresh on each try. A `run_open` that blocked the first try can succeed on the second, once the other run has finished.
- A 4xx on a retry means that attempt admitted nothing. An earlier attempt with the same key may have started the run, so confirm with `GET ?key=` before concluding that it never ran. A 5xx, a timeout or a dropped connection means unknown: retry with the same key.

A key is honoured for 24 hours, or until the same caller has made 32 newer keyed admissions on that instance, whichever comes first. The limit is per caller, so another caller can never evict your key. Do not retry a key past that: it starts a fresh run.

Keyed creates are off until the operator of the console turns them on, with `CARLOS_RUN_KEYS=on`, and answer `503 keys_not_ready` until then. The operator does that only once every box runs a build that keeps them. It is a one-way switch: a box rolled back to an older build afterwards forgets the keys silently, and a retry could then start a second run.

Deleting an instance deletes its keys with it. A retry that arrives after the host was deleted and created again starts a fresh run on the new instance.

### carlos console

Opens the console process your app's manifest declares, in a terminal session, as carlos run -it would. carlos ship fills one in for Rails, Laravel and Django apps when the manifest has none. An app without one is refused, and the message says how to name a command instead.

```sh
carlos console --app shop --instance shop.example.com
```

It needs the same passkey approval before it opens, with the same link and code. See [carlos run](#carlos-run).

### carlos schedule

Gives an app a timetable. A schedule is a time and a path: at each fire the
app's own instance gets a POST at that path, so the work is a route your app
already serves rather than a separate worker. The sub-verbs are `ls`, `set`,
`rm` and `run`.

```sh
carlos schedule set --app hello --name nightly --every 6h --path /jobs/nightly
```

`--every` takes whole minutes, from `1m` up to `720h`; `--cron` takes a
five-field expression instead, and you give one or the other, never both.

An `--every` schedule is spread. Each instance of the app fires at its own
point in the period, and that point is fixed by the instance's host name: it
is the same after a restart, after a move to another box, and when you
declare the schedule again. One instance's runs are always exactly one period
apart. Across the app the instances land evenly over the whole period, so an
hourly schedule on a hundred instances wakes about one every 36 seconds and
never all hundred at the top of the hour. Your handler does not change. Two
schedules with the same period share an instance's point, and an instance's
6h run falls on one of its 1h runs, so several schedules wake it once. The
spread covers the whole period however long it is: an `--every 24h` schedule
runs once a day on each instance, at any time of day.

Add `--aligned` to fire every instance together on the period's boundary
(the top of the hour for `1h`, midnight UTC for `24h`), as every schedule did
before spreading. Setting the schedule again without `--aligned` spreads it
again. A `--cron` schedule names a time of day and is never spread; it fires
at that moment on every instance. `carlos schedule ls` marks each `--every`
schedule `spread` or `aligned`, and each instance's `next in` is its own.

`carlos schedule ls` prints the declared schedules alongside what each
instance reports it will do next and what it did last. `carlos schedule run
--app hello --name nightly` asks for one out-of-band run on top of the normal
timetable, and every instance fires within about fifteen seconds.

The wording is deliberate: `set` records, `rm` removes, `run` requests. The
console writes one small object and every box serving the app notices on its
own within seconds; nothing is pushed at a box. The write itself wakes
nothing, and a hibernating instance is woken by its own runner when a tick
falls due. Schedules need a logged-in console; there is no direct-bucket
form.

### carlos rollback

Points a channel back at the version it was serving before.

```sh
carlos rollback --app hello stable
```

### carlos channels

What each of the app's channels is serving right now, with the tag if the
release earned one at stable.

```sh
carlos channels --app hello
```

### carlos channels resign

Re-signs a channel's current pointer with the sha256 of each build's manifest, so boxes that insist on digests accept it. It shows every digest first and signs only when you type yes. Use it on a channel nobody has promoted to since digests were turned on. It refuses until `carlos channels digests on` has been run for the account.

```sh
carlos channels resign --app hello stable
```

### carlos channels digests

Shows whether channel pointers carry manifest digests, and lists the channels that still do not. on and off are for platform operators: on tells upgraded writers to sign digests, and off stops them while a writer is being fixed. Turn it on only after every console, CLI and deploy script that promotes has been upgraded.

```sh
carlos channels digests
```

A line for an app with no entry in the console (it was shipped straight to
the bucket and never added, or was left behind when a deletion did not
finish) ends with “(no app on this console)”. The console’s own commands
cannot reach such an app.

Below the list, box reports are listed for each such app: which boxes
last reported running it, the channel each reported, and the age of each
report. Boxes running a CARLOS version too old to identify their apps are
listed separately. Reports are snapshots written every few minutes. This is
evidence of what the boxes reported, not proof that nothing runs the app
now. Nothing deletes channels for these apps yet.

### carlos pipeline

Shows an app's release channels and the rules for moving a version through
them, and shapes that ladder. Bare `carlos pipeline` is the `show` verb: the
channels in order, plus any change still waiting on confirmations. `init`,
`add`, `set` and `remove` edit it.

```sh
carlos pipeline init --app hello --template edge-production
```

Two starter templates exist, `edge-production` and `full-ladder`. After
that, `--bake <dur>` holds a version for a while before the channel may adopt
it, and `--passkey`, `--promote-approvals N` and `--change-approvals N` set how
much human agreement a promotion into the channel, or an edit to the channel
itself, has to collect. `set` leaves any rule flag you did not type exactly
as it was, so two people shaping different rules do not overwrite each other.

A fresh app has one channel, `edge`, and prints as a single line rather than
a one-row table. Shaping a pipeline wants a logged-in console: there is no
bucket-direct editor for it. Promoting and rolling back are unaffected and
work in either mode.

### carlos releases

Every version shipped, newest first, with the label its author typed and the
tag it earned. Channels answer "what is running"; this answers "what is there
to run".

```sh
carlos releases --app hello
```

There are three sub-verbs. `carlos releases retention --keep 20` sets an ambient
prune policy, and `--dry-run` shows you what it would remove before you commit
to it. The safety list always wins over the number: channel pointers,
rollback history, tagged releases, anything inside the bake window, and each
box's own adopted versions are never pruned, so nothing promoted or recent
disappears by policy. `--off` goes back to keeping everything.

`carlos releases authorize <app> <version>` is for operators. It shows a build's manifest and file digests and, when you type yes, signs a promotion record for exactly those bytes. Every promotion writes one; this is for a build promoted before records existed, so an instance can be pinned to it or recovered onto it on a box that does not already have it.

#### carlos releases pull

Copies a shipped release out of a console into a directory: its
`manifest.json`, exactly as the console stores it, and every file the
manifest names. Each file is checked against the manifest’s size and sha256
as it arrives, and a file that does not match is removed and the pull fails.
The manifest is written last, so a directory that holds one holds the whole
release. In CI the directory can be a build artifact handed to a later job.

```sh
carlos releases pull v12 --app shop --out ./release
```

### carlos version

`carlos version` prints the build id of the binary in front of you. It is the
first thing to check when a command behaves unlike this page describes.

`carlos version target` is a separate thing wearing the same word: it sets
the semver your ships count iterations under, so `carlos ship` can mint the
next one for you.

```sh
carlos version target --app hello 0.5.0
```

### carlos env

Plain per-app config vars: `set`, `unset`, `list`.

```sh
carlos env set --app hello LOG_LEVEL=debug
```

Values land in the app's default bundle. `--environment <name>` writes a named
bundle instead, layered on top of the default when config is materialized.
`carlos env environments --app hello` lists the bundle names an app has.

An environment a team scope owns is different: it is standalone, never
inheriting the default bundle, and the platform mints its mail and relay
credentials for it alone. An account owner marks one with `carlos env adopt
--app hello --environment slice --scope alta` (refused while an instance is
bound to it), clears it with `carlos env release`, or creates one from an
existing environment's own keys with `carlos env fork --app hello --from
lagged --to lagged-team --scope alta`. Fork never copies the default bundle or
a platform-managed key; sealed secrets are copied as they are. A team
credential (see [carlos services](#carlos-services)) reads and writes only the
environments its scope owns, and creates one by writing to a name no instance
references. Binding an instance into an owned environment is a person's
explicit act: `carlos instances create` and `carlos instances set-environment`
take `--scope <name>` for it.

Binding a route to a bundle is a different verb depending on the route.
[carlos instances set-environment](/docs/cli#carlos-instances) is the one to
reach for: on a provisioned route the binding lives in the instance record,
and the reconciler converges the row from that record every pass — so
`carlos route --environment`, the box-local operator form, is reverted within
seconds and refuses such a row by name. `carlos instances create` takes
`--environment` too, which is how a route is born on the right bundle rather
than moved onto it.

Some routes are ones carlos proxies to without owning the process behind them.
Setting config for one of those writes the file and stops there. The program
carries on with the old values until its own supervisor restarts it. `set` and
`unset` say so, naming the routes it applies to, and say when they could not
work it out rather than staying quiet about it.

A write that reaches a route no pass delivers to says so ("this write did
not reach <host>"), with the two ways out: name the unit that runs the
process on the box, or opt the bundle into file delivery. A stamped route
the root pass will refuse is reported as blocked with the reason.

#### Config versions and digests

Every bundle has a version, and every var in it has a digest. They let you
check whether something changed since you last looked, without comparing
values by eye.

A version looks like `cv1:` followed by a hash of the bundle as it is stored.
Two reads of a bundle nobody wrote give the same version, and any change to
the bundle gives a new one. A bundle that has never been written has the
version `none`, which is different from a bundle that exists and holds no
vars. A version can come back: set a var to B and then back to A, and the
bundle returns to its first version, because the stored bytes are the same
again. So a version that matches the one you read means the bundle holds the
same bytes, not that nobody wrote to it in between.

A digest looks like `vd1:` followed by a hash of one var as it is stored. For
a plain var that is its value, so the digest changes when the value does. For
a secret it is the sealed envelope, which is different every time the secret
is set. So setting a secret again, even to the same value, gives it a new
digest, and a secret's digest tells you only that it was written, never what
it holds.

`carlos env list` prints the version in its header line, and `--digests` adds
a `DIGEST` column. `carlos secrets list --digests` prints key names and
digests, still no values. `--json` always carries the version and every
digest. `carlos env list --json` carries every var in the bundle, plain vars
with their values and secrets with their digests only, all from one read, so
the version it prints is the version of everything it lists.

```sh
carlos env list --app shop --digests
```

```text
shop (default, version cv1:3f0c…):
KEY        VALUE   DIGEST
LOG_LEVEL  info    vd1:91ab…
REGION     eu      vd1:c7d2…
```

A plain var's digest is as sensitive as its value. It is a hash of the value,
so anyone holding the digest can test a guess against it. Treat it the way you
treat the value: do not paste digests of plain vars into a report, ticket or
channel that reaches more people than the value would. A secret's digest does
not have this problem.

`carlos env digest` computes a digest on your machine without contacting a
console, so you can compare it with the digest in a listing. The receipt a write
prints does not carry digests.

```sh
carlos env digest --kind env --value info
carlos env digest --kind secret --envelope-file sent.envelope --sealed-to <fingerprint>
```

For a secret you pass the envelope that was sent and, with `--sealed-to`, the
fingerprint of the key it was sealed to. Both are part of the stored var, so
both go into the digest. `carlos secrets set` does not save the envelope it
sends, so the secret form is for a script that seals and sends for itself.

`carlos env effective --app shop --host shop.example.com` shows what one
route gets. It prints each layer's version (`default`, `environment` and
`overlay`) and then one row per key with its `KIND`, the layer it comes
from (`FROM`) and any lower layers that also set it, in a `HIDES` column. The
`VALUE` column shows a plain var's value when it comes from the default or
environment layer. It is blank for secrets and for values from the platform's
per-instance overlay. Use it when a var you set does not seem to take effect:
it will say if a higher layer is covering it. `--json` prints the console's
answer as JSON: the fields this version of `carlos` knows, under the
console's names. A field added by a newer console is left out. It shows only
the stored layers. Values set on the box itself, such as an exec route's
own `<host>.env`, are not in the bucket and are not shown. It works through
a console, not in direct-bucket mode.

#### Writing only if the bundle has not changed

`carlos env set`, `carlos env unset`, `carlos secrets set` and `carlos
secrets unset` take `--if-version <v>`. The write happens only if the bundle
is still at version `v`, that is, only if its stored bytes are exactly the
ones you read. So you can read a bundle, decide what to change, and write
only if it still holds what you saw. A write that changed it and a later
write that changed it back are not detected, because the bytes are the same
again. `--if-version none` means the write happens only if the bundle does
not exist yet.

```sh
carlos env set --app shop --if-version cv1:3f0c… FEATURE_X=on
```

If the bundle has changed, nothing is written, the command prints the current
version and exits with code 4. Every other failure exits 1, so a script can
tell "read again and decide" from "something is broken". The console makes the
check where the bundle is stored, so it still holds if someone else writes at
the same moment. For that reason `--if-version` needs a console. In
direct-bucket mode it is refused before anything is written. A console that
cannot make this guarantee refuses it too. An `--if-version` that is given
but empty, as with an unset shell variable, is refused too, rather than read
as no precondition.

With no `--if-version`, a write behaves as it always did.

A `set` or `unset` through a console prints a receipt of what was stored: the
names it set (`set:`), the names it removed (`removed:`), and any names you
asked to remove that were not there (`not there:`), followed by the version
after the write and the version before. Some writes print no receipt: a
direct-bucket write, `carlos env exec-delivery`, and any write through a
console too old to send one. If the write changed nothing, because every
value was already what you sent, it says so and prints the version the bundle
is still at. A write to a named environment also tells you if the default
bundle changed while it ran, or that the console could not read the default
to compare. The two bundles are separate objects, so the console can report
that but cannot prevent it; whether it matters is for you to decide.
`--if-version` covers the bundle you wrote to, not the default.

A receipt describes what is stored. It does not say that a process has
picked the config up. That is a separate question, and the restart notice
under it is still the place that answers it.

#### Adding keys from a script without overwriting anyone

A script that adds keys to a bundle other people also write needs to be sure
of two things: that it did not overwrite or remove anything it was meant to
leave alone, and that if its write is lost or refused it can tell what
happened and try again safely. Take the app `shop` and a script that adds
`AGENT_ISSUER` and `AGENT_TEAM`, and must leave `DATABASE_URL` and
`LOG_LEVEL` as they are.

1. **Baseline.** Read the bundle once and keep its version and the digest of
   each key the script must preserve.

   ```sh
   carlos env list --app shop --json
   ```

   This one listing carries every var, plain and secret, and the version of
   exactly those bytes. Keep `version`, and the `digest` of `LOG_LEVEL` and
   of `DATABASE_URL`. Take the baseline from this single read. Do not
   combine `carlos env list` with `carlos secrets list`: they are two reads,
   and someone can write between them.

2. **Write.** Pass the baseline version as `--if-version` and set only the
   new keys.

   ```sh
   carlos env set --app shop --if-version cv1:3f0c… \
     AGENT_ISSUER=https://issuer.example.com AGENT_TEAM=shop
   ```

3. **Check the receipt.** On success the receipt's `set:` line should name
   exactly `AGENT_ISSUER` and `AGENT_TEAM`, and there should be no
   `removed:` line. To check the values, compare `carlos env digest --kind
   env --value <what you sent>` with the digest `carlos env list --digests`
   shows for the key.

4. **If the answer was lost, or the write was refused with exit code 4,
   read again** with the same single `carlos env list --app shop --json`,
   and compare that one listing with your baseline. Keep the digests from
   step 1 for every retry; only the version comes from the new read. Exactly
   one of these applies to any read, and the first that matches wins:

   - A preserved key has a different digest from the baseline, or is gone.
     Stop. Something else changed what the script promised to leave alone.
     Do not retry and do not take a new baseline.
   - Every preserved key matches the baseline, and every new key is present
     with the digest of what you sent. The write landed. You are done.
   - Every preserved key matches the baseline, and no new key is present.
     The write did not land and nothing you care about moved. Retry from step
     2 with `--if-version` set to the version of this same listing, never one
     from another read.
   - Every preserved key matches the baseline, but the new keys are only
     partly there, or one has a different digest or a different kind. Stop.
     Another writer touched the keys this script was adding. Do not
     overwrite them, do not take a new baseline, and report the conflict.

The baseline is the digests of the keys you promised to preserve, not the
bundle's version. That is deliberate. A write to some unrelated key between
your attempts changes the version but not your baseline, so you do not have
to start again, and a change to a key you promised to preserve can never be
absorbed into a fresh baseline by accident.

The `carlos secrets set` command does not give you the envelope it sent, so
for a secret you can check that a key is present or absent and that its
digest moved, but not that it equals what you sent. A script that needs that
check seals and sends for itself.

### carlos secrets

The same commands as `carlos env`, with sealed values. `list` prints key
names and never values.

```sh
carlos secrets set --app hello STRIPE_KEY=sk_live_example
```

A lone `-` after a key reads that key’s value from stdin, so the value never
appears in the command line, where other people on the same machine can see it. One
trailing newline is dropped. Only one key per command can read stdin, and it
must be a pipe or a file, not the terminal. The input can be up to 64 KiB, including its trailing newline.

```sh
op read op://shop/stripe/key | carlos secrets set --app hello STRIPE_KEY -
```

A value that starts with its own key and `=`, such as
`STRIPE_KEY=STRIPE_KEY=sk_live_example`, is refused: the variable name has
been pasted into the value. If a secret really does start that way, add
`--literal` to store it as it is.

A write that reaches a route no pass delivers to says so ("this write did
not reach <host>"), with the two ways out: name the unit that runs the
process on the box, or opt the bundle into file delivery. A stamped route
the root pass will refuse is reported as blocked with the reason.

Sealing uses a public key; the private half lives on the box that decrypts
them and never leaves it, in either mode. `carlos secrets genkey` mints the
pair, and it is always local to your terminal.

An app placed on a fleet is sealed to the fleet's key, which `carlos secrets set` takes from the console. Leave `CARLOS_SECRETS_PUBKEY` unset in your terminal for it, and use a `carlos` CLI that knows about fleet keys, because the console refuses a secret from an older one.

In direct-bucket mode, `carlos secrets set` refuses for any account that owns a fleet, because it cannot tell which key an app needs. Unset `CARLOS_DEPLOYMENT_BUCKET` and `CARLOS_DEPLOYMENT_DIR`, sign in with `carlos auth login`, and run `carlos secrets set` through the console.

`carlos secrets fingerprint` prints the fingerprint of the `CARLOS_SECRETS_KEY` in `/etc/carlos/host.env`, or in the file you name with `--file`. It runs on your machine, calls no console and never prints the key.

With `--pubkey <public key>` it prints the fingerprint of a public key and reads no file. Use it to compare the key a console holds for a region with the one on that region's box.

A region can have a secrets key of its own, so that its boxes can open only the secrets of apps that run there. When your app's list of regions names such a region, `carlos secrets set` seals each secret for that region's key as well and prints `also sealed for region uk, which has its own secrets key`. The people who run your platform add a region to an app's list. A secret you set before the app named the region is not sealed for it. `carlos secrets list` names those secrets under the list, and `carlos instances create` refuses the region until you set them again. Rotate any credential the console minted too, with `carlos store rotate` or `carlos email rotate`. You cannot move an instance into or out of such a region yet, and the browser's settings page sends you to `carlos secrets set` for these apps.

In direct-bucket mode, `carlos secrets set` refuses an app whose regions include one with its own key, because only a console holds the regions' public keys.

`carlos secrets status` counts the secrets stored in a deployment's app config by encryption format: the old format (v1), P-256 (CSB2) and post-quantum (CSB3). It is for platform operators and reads the deployment bucket directly, so run it with bucket credentials set. It counts config only, not escrow. If your terminal holds `CARLOS_SECRETS_KEY` or `CARLOS_SECRETS_KEM_KEY`, it also checks that each secret opens with the key you hold. Don't put `CARLOS_SECRETS_KEM_KEY` in a box's host.env yet: boxes take that key only from a later release.

Versions, digests and `--if-version` work as they do for `carlos env`, see
[Config versions and digests](#config-versions-and-digests). A secret's digest
is computed from its sealed envelope, so it reveals nothing about the value
and changes every time the secret is set, even to the same value.

An empty value is refused rather than stored. A command substitution that
produced nothing looks exactly like a real value at the point you type it, and
a stored empty secret usually surfaces much later as a feature quietly not
working. Use `carlos env set` for a value that is meant to be empty.

### carlos instances

In an active high availability region, a non-hibernating binary socket create is refused with status 400 before the instance or its data is created. The refusal does not apply to resident rootfs instances. A binary socket import gets the same refusal before import work begins. A hibernating import keeps the existing status 409 refusal.

If earlier data remains for the address, the create is refused with status 409. The message names the data found: lock, files, replica or other. Choose another address, or ask an operator to purge the old data.

An operator can enable high availability for named pools in a region. Only instances and sidecars for apps placed in those pools use high availability there. Other creates work as usual. High availability creates also work outside the console's home region, using that region's data for the earlier-data check. If the data cannot be checked, the create is refused with status 503 before any write. Try again. If any box uses different data storage from the region, high availability creates are refused with status 503. The message names the box. An operator must reconfigure or retire it. If high availability covers every create in a region, a non-home or pooled high availability create is refused with status 409: "use the console's home region without a pool."

New creates in an HA region need a box with room. A 503 response tells you to retry after 60 seconds. Missing evidence pauses creates. It does not report zero capacity. Existing instances can still wake.

Named-pool creates need a serving box that reports membership of the requested pool. Older boxes do not report this evidence. If no box confirms capacity and evidence is missing, the create returns 503 because capacity is unknown. Nothing is created. Shared-pool creates use the existing shared-pool reports.

An app's instances are the places it actually runs. `carlos instances enable`
is the app's opt-in to provisioning, and until it is set the API refuses to
create anything. After that, `create`, `list`, `delete`, `set-upstreams`,
`set-channel` and `set-environment` work on records through the console, and
the box's reconcile pass turns a record into a live route. A password in
front of an instance's hostname is `carlos gate`.

An instance may sit at any free label under the account's platform domain,
but not at another app's platform apex. That is refused while the other app
is live and while it is in the Trash, since restoring it would bring the
clash back.

`--addr` on `create`, and `set-upstreams`, point an instance at TCP backends
of its own. Only a platform operator can set them, because the edge reaches
those addresses from inside the platform. If an instance already has
backends, you can still keep them, remove one, or change its other
settings; you cannot add a new one.

```sh
carlos instances enable --app hello
carlos instances list --app hello
```

`--health <slug>` narrows the listing to one state: `running`, `asleep`,
`not-responding` and the rest. That is usually what you want when something
is wrong.

The `DB` column is the size of each instance's SQLite database on disk,
including its write-ahead log, as its box last measured it. Boxes measure
every few minutes, and asleep instances are measured too. A dash means no box
has measured it: the instance is not running anywhere yet, it has not created
its database, or it keeps its data somewhere CARLOS does not manage.

The REGION column names where each instance runs, as a place and a code, such as London (UK). While an instance moves, it also says which way.

The `EGRESS` column lists the private addresses the instance may reach, or `-` for none. A word after `!` means the allow is not in force yet: `pending` until the instance next starts, `failing` while its box retries, or `not available` on a box that cannot apply it. The `REASON` column says why, after `egress:`.

`carlos instances list` shows two builds for each instance: the one installed
on its box, and the one serving its requests. They differ while a new build
rolls out, while an asleep instance waits for its next request, and after a
build has failed on that box. The REASON column says which.

`carlos instances retry` clears the failure hold on one instance, so the
build that failed there is tried again, as a canary:

```sh
carlos instances retry --app hello shop-1.hello.example.com
```

For an instance with more than one copy, `carlos instances list` prints a second table with one row per copy: its box, build, state, health and workers. These come from the router's live check of each copy, not from the boxes' five-minute reports. A copy with no live reading shows as unknown, and a copy that no box holds yet shows as missing. The app's overview page counts the copies running out of the copies wanted.

When a box refuses an instance's config, REASON in `carlos instances list` says why and what to do. A box without a secrets key needs `CARLOS_SECRETS_KEY` in its `host.env` and a restart with `systemctl restart carlos-edge`. A box that cannot open a secret needs its key compared with the fleet's using `carlos secrets fingerprint` and `carlos fleets ls`. If the keys match, run `carlos secrets set` for the listed values and rotate any credential the console minted.

When a box won't start an instance because there is no saved copy of its database, REASON says so. What you can do is printed under the table and on the instance's page in the console. If the app keeps nothing on its box, ship its release again with `--stateless`. If it keeps a database, contact support, or the people who run your platform.

For a rootfs app, RUNTIME says `rootfs`, or `rootfs, hibernates` for an instance that sleeps when idle. WORKERS counts the instance's running workers out of the ones it declares, and names a worker that keeps crashing. A binary instance shows `binary` and a dash.

For an app with process sizes, `carlos instances list` adds PROCESS-SIZES, the size given to each worker (`sidekiq:12g`), and PROCESS-IN-FORCE, what the box reports: `sidekiq:12g`, `sidekiq:8g>12g` while a new size waits for the worker's next start, `sidekiq:?` when its slice cannot be read, or `sidekiq:shared` when the worker has a size but no slice of its own at that size.

`--environment <e>` on `create`, and `set-environment` on a route that
already exists, bind one instance to one of the app's named config bundles.
This matters most for a route standing **alongside** a live one. Config is
per-app, so a second instance inherits the default bundle, and for anything
the app keys off a single origin — the `Origin` header it compares against,
magic-link URLs, a WebAuthn RP ID, the cookie `Secure` flag — that bundle
names the *other* host. The result is a host that serves every GET perfectly
and refuses every POST. Write the bundle with `carlos env --environment`,
bind it here, then restart the instance to pick the values up.

```sh
carlos instances set-environment --app jam --host new-queue-jam.bab.oncarlos.com --environment jam-canary
```

Without `--region`, a new instance starts in the app's region. An instance in a fleet starts where the fleet runs, and a pooled, static or replica instance starts in the home region.

An instance can also be an account's **replica**: a second instance of the
same app, holding a one-way mirror of the live instance's data, placed near
the buyers so a sale does not wait on the home region.
`carlos instances create --app jam --host checkout-uk.jam.bab.oncarlos.com
--region uk --role replica` provisions one. It needs `--region`: the replica
lives where you place it, and only the box carrying that placement mints it.
The live instance's own record names where replicas are wanted —
`--replicas ie,uk` on its create — and that is what publishes the placement
to the edge: the account's public hosts become servable in those regions,
with DNS latency routing still pointing buyers at the home. A replica never
holds the account's authoritative data, and until a batch of orders drains
home it holds order data in its own region — so the placement set is an
explicit decision on the home's record, never a default.

To start a new instance from a copy of another instance's database, add --from. The copy comes from the source's replica, so the source keeps serving. Both instances belong to the same app and account, and the copy stays in the source's region; run carlos move afterwards to put it somewhere else. The new instance gets its own environment, never the source's, and an empty private store when the app uses one. Add --at with a transaction id to copy an earlier point in the source's history.

```sh
carlos instances create --app shop --host canary.example.com --from www.example.com
carlos instances create --app shop --host canary.example.com --from www.example.com --at 4211
```

To start a new instance from a SQLite database file you already have, add --seed-file. The file can be up to 4 GiB. The CLI uploads it, the console checks that it is a sound database, and the new instance starts from it the first time it wakes. This works for an app that runs in a region and for an app on a fleet of your own. You can't combine it with --from, and the new instance is an ordinary one, so --kind, --addr and --role don't apply. If the upload or the check fails, nothing is created, and the hostname is free again once its box has cleaned up, unless other data is stored under it.

```sh
carlos instances create --app shop --host new.example.com --seed-file shop.db
```

On a fleet of your own, the fleet must have exactly one active box, and that box must keep each instance in its own directory. If the upload or the check fails, or you delete the instance before it first wakes, the hostname stays taken until the fleet's box has cleaned up. If a copy of the data is still in the fleet's bucket, the hostname stays taken after that too, and the delete answer names where the copy is. Remove that host's copy from the fleet's bucket, and the hostname is free again on the box's next pass. For example, if fleet main holds a leftover copy of new.example.com, remove it from main's bucket.

carlos instances import moves an instance the platform never ran onto the platform. Stop the old process, take a consistent snapshot of its database (VACUUM INTO works), and run the import with the address of the route it replaces. The console checks the file, the box swaps the route on its next pass, and from then until you commit, the host answers only requests that carry the verify token. With --verify, the CLI requests that path with the token and commits on a 2xx or aborts otherwise. Without it, the CLI prints the token and the two commands to finish by hand. Aborting puts the old route back exactly as it was.

```sh
carlos instances import --app shop --host main.shop.example.com --file main.db --replaces 127.0.0.1:8401 --verify /up
carlos instances import commit --app shop --host main.shop.example.com
carlos instances import abort --app shop --host main.shop.example.com
```

If the hostname is already in the history, a system operator can release it for one import. First confirm who owns the hostname outside CARLOS. Give --release-for a reference to that evidence, such as a ticket number.

```sh
carlos instances import --app shop --host main.shop.example.com --file main.db --replaces 127.0.0.1:8401 --release-for ticket:OPS-42
```

CARLOS records the reference. Use up to 128 letters or digits (ASCII), starting with a letter or digit. You can also use `.`, `_`, `:`, `/` and `-` after the first character. Keep secrets out of the reference.

A release or retry requires seeds protocol 5. The console checks the home bucket for replicas, staged copies, keys and other files. The box checks again and looks for local files before replacing the route. If it finds anything left over, the old route stays in place. Ordinary creates still refuse the hostname.

After an abort, wait for rollback and cleanup to finish. To retry with the same app, hostname, environment, snapshot and --replaces address, omit --release-for. If the source has changed, take a new snapshot. A system operator can confirm ownership again and use --release-for with the new snapshot. CARLOS repeats the storage checks in both cases. Deleting a committed import does not permit a retry.

A release covers only the home region. CARLOS refuses to move a released hostname to a region where the console cannot check for leftover data. This restriction also applies after a retry.

#### What an instance is started with

A hibernating instance is started by the box when a request arrives for it,
as `<your binary> --socket <path> --db <path>`: the unix socket to serve on,
and the SQLite database that is yours. On a box with the nested layout its
working directory is its own data directory, the one the database is in, so
a relative path such as `./data/blobs` lands beside the database and inside
the instance's namespace. (Under the flat layout it was `/`, so the same path
landed in the shared `/data`; `layout migrate` leaves such shared directories
where they are and names them in the agent log for an operator to place.)
Its environment is your app's config bundle, with the instance's own
`<host>.env` layered on top, plus a few variables the platform sets and that
no bundle can override:

| Variable | Value |
|---|---|
| `CARLOS_HOST` | the instance's hostname, exactly as in `carlos instances list`. Read this, never the socket's file name, which says nothing about the host on an isolated box. A domain attached with `carlos domains attach` does not change it: see [Links and mail on a custom domain](#links-and-mail-on-a-custom-domain) |
| `CARLOS_REGION` | the box's region code, such as `ie` |
| `CARLOS_CONTROL_SOCKET` | the socket the platform listens on for your app's purge and scheduling calls |
| `CARLOS_PURGE` | `header` when the edge honours a `Carlos-Purge` response header, including `all` for every host of the instance |
| `CARLOS_ADMIN_TOKEN` | a secret shared with this one instance: the platform presents it when it calls your app, and your app presents it on `CARLOS_CONTROL_SOCKET` |

A binary instance with an applied memory cap also gets `GOMEMLIMIT`, set to 80% of its memory size, unless your app’s config or `<host>.env` sets a value for it. Seeds, `carlos run` commands, rootfs apps and instances run under gVisor don’t get it.

The box keeps a sealed copy of each instance's `<host>.env`. It also keeps sealed copies of the `instance.key` and `report.token` files an app keeps at the top of its own directory. These copies are stored in the region's data bucket. Each copy is sealed to the box's secrets key and bound to your app. Only a box that can already read your app's secrets can open it. When a box starts an instance whose `<host>.env` is missing, it puts the sealed copy back first. This keeps the instance's `CARLOS_ADMIN_TOKEN` and `CARLOS_INSTANCE_KEY` instead of giving it new ones. A file that is there is never replaced. You can edit other values in `<host>.env`. The box seals the new contents within a minute. `CARLOS_ADMIN_TOKEN`, `CARLOS_INSTANCE_KEY`, `instance.key` and `report.token` cannot change once sealed. If the box finds a different value, it refuses to start the instance and raises an alert. Deleting the file does not reset it. A box without the secrets key a copy was sealed to will not start that instance. This includes a box whose key was changed. Put the old key back.

A seed (the `--seed` command of `carlos instances enable`) runs with the same
environment, `CARLOS_HOST` included, and no control socket.

A command started with carlos run gets the same environment, without CARLOS_CONTROL_SOCKET or CARLOS_PURGE, and three variables of its own:

| Variable | Value |
|---|---|
| `CARLOS_DB` | the instance's database, the path --db names when the instance starts |
| `CARLOS_RUN_ID` | this run's id |
| `CARLOS_RUN_DIR` | a directory holding the files passed with --file, under their own names. Always set, even with no files. Deleted after the run |

Its arguments are exactly what followed --, after your binary. The platform adds nothing. It runs in the instance's data directory. On a cancel, a timeout or an instance stop it gets SIGTERM, then SIGKILL 20 seconds later.

#### Caching pages at the edge

Your app can ask the edge to keep a copy of a page and serve it without waking the app. Send `Carlos-Page-Cache: on` with the page, and a `Cache-Control` that says how long the copy may last, for example `public, s-maxage=31536000, max-age=0`. The edge keeps the copy until it expires, until your app clears it, or until the instance gets a new release or new config.

Use a long `s-maxage` and `max-age=0`. The edge can clear its own copy but not the one in a visitor's browser, so `max-age=0` makes the browser check with the edge each time, and the edge answers from its copy. If a page changes at a set time, such as a post scheduled for 9:00, make `s-maxage` end then, because nothing else will tell the edge.

Copies are kept only for visitors who send no cookies and no `Authorization` header, and served only to visitors in the same position, so a signed-in page is never shared. If a cookie doesn't change the page, such as a consent cookie, name it: `Carlos-Page-Cache: on; ignore-cookies="consent"`. A visitor carrying only that cookie still gets the copy.

A page is kept only when your app answers with status 200, no `Set-Cookie`, no `Vary` other than `Accept-Encoding`, an uncompressed body of at most 8 MiB, and a path outside your release's asset folders. Instances that run as `carlos-app@` systemd units are not cached yet.

An instance with more than one copy keeps a separate page cache on each copy's box. A purge clears only the cache of the copy that sent it, so another copy can serve its own saved page until it expires or that copy purges it too.

Clear copies with the `Carlos-Purge` header or `CARLOS_CONTROL_SOCKET`, as you would for the response cache. In the header, `*` clears one host, a path clears that path with any query, `/path?query` clears one address, and `all` clears every host of the instance, including its aliases and custom domains. On the socket, `{"path": "*"}` and `{"path": "all"}` work the same way, and any other `path` with its `query` clears exactly that one address. Each response says what happened in a `Carlos-Cache` header, in the same words as for asset files.

Once a page has been marked, the instance's other responses are no longer kept in the five-minute response cache, so mark every page you want cached.

#### Storage of its own, for every instance

`--private-storage` on `enable` is one declaration that changes what every
later `create` does. The app says, once, that each of its instances gets a
config environment of its own with an object store bound to it — and from
then on `carlos instances create` derives the environment from the host's
first label, provisions that environment's bucket and IAM user, and delivers
the coordinates into the bundle the new instance reads. No `store create`, no
operator, no second command.

```sh
carlos instances enable --app jam --private-storage
carlos instances create --app jam --host acme.jam.bab.oncarlos.com
#   created instance acme.jam.bab.oncarlos.com (channel stable, environment acme)
#     private storage: bucket carlos-bab-jam-acme
```

This is the shape for a managed product with one instance per customer, and
the split is the point: declaring the policy is a signed-in person's act that
no service credential can perform, while spending it is the ordinary create
door an `instance`-role credential already reaches. So a public signup path
provisions a tenant's bucket without ever holding the power to create one.

Three things to know before you turn it on:

- The account needs an **approved storage entitlement** (`carlos store
  apply`) and the deployment needs object storage configured. `enable`
  refuses the policy rather than letting it fail once per signup.
- The host's first label becomes the environment name, so it must be a legal
  one: lowercase letters, digits and hyphens, at most 32 characters, and not
  `default`. A label that cannot name a store is refused at `create`, before
  anything is written.
- **Nothing is ever torn down automatically.** Deleting an instance leaves
  its bucket, exactly as it already leaves the parked database. `carlos store
  status --app <a>` lists every store the app has, which is where an
  abandoned one is visible; destroying it is the console's own action, behind
  the typed bucket name and a passkey.

An app may have at most 1000 environment stores by default; a deployment sets
its own limit with `CARLOS_STORE_MAX_PER_APP`. The limit exists because each
store is an IAM user as well as a bucket, and AWS allows 5,000 IAM users per
account — so it bounds one app, not the deployment. Five apps at the default
would reach that quota between them.

`--private-storage=false` turns the policy off. Instances created before it
keep the bindings and buckets they already have.

Use `--store-versioning` to turn versioning on for every private store made
from then on. Old versions are kept for 30 days (see
[carlos store versioning](#carlos-store-versioning)). Each bucket has
versioning on before the new instance gets a credential. Existing stores keep
their setting. Use `--store-versioning=false` to turn this policy off for
stores made later. It changes no existing store.

#### Bringing back a deleted instance

Deleting an instance keeps its database. To bring the instance back with
that data, create it again on the same host with `--restore`:

```sh
carlos instances delete --app jam --host acme.jam.bab.oncarlos.com
carlos instances create --app jam --host acme.jam.bab.oncarlos.com --restore
```

A service credential with the `instance` role does the same through the
create door, with `"restore": true` in the body. The instance wakes with
whatever data it kept when it was deleted. `"restore": true` in the answer
means the restore was accepted, not that the data is already back.

Without `--restore`, a create on a host that has held data is refused, as it
always has been. The refusal often says when `--restore` would work, but not
every time, so if the instance was yours, try `--restore`.

A restore works only when all of these are true:

- The same app in the same account deleted the instance. An app deleted and
  created again under the same name counts as a different app.
- The instance was created after restore became available, and deleted after
  that too.
- It is a plain instance: no seed, import, pool, fleet placement or high
  availability.
- You restore it from the console in the region it lived in.

Anything else is refused with the reason, and nothing is written.

**The edge-local door.** Some apps run their own processes on a box beside their instances: a router that serves many customers under one domain, a relay, a sync loop. Dialling each instance's socket directly stops working when an instance sleeps, moves to another box, or changes where its socket lives. The edge-local door is one socket those processes dial instead, wherever the instance is.

```sh
carlos instances door-key create --app hello --label router
curl --unix-socket /run/carlos/edge-local.sock \
  -H 'X-Carlos-Door-Key: cdk1.…' https://acme.hello.bab.oncarlos.com/
```

The door handles a request the way the edge handles one from the internet. It wakes a sleeping instance, forwards to the box that holds a moved one, and applies the password gate. It only reaches the key's own app. Any other host answers as unknown.

The door believes no visitor address the caller sends. To your instance, a door request looks like one the box itself made to the public URL: it carries the box's public address, over `https`. If your app needs the visitor's address, have your process send it in a header your app signs and checks itself.

The door is off until a box sets `CARLOS_EDGE_DOOR=/run/carlos/edge-local.sock` and its agent restarts, and the calling process's user must be enrolled with `carlos bootstrap --socket-consumer <user>`. A revoked key stops working within 30 seconds, or within 10 minutes on a box that cannot reach the bucket. A key's record the console has not re-signed for 72 hours stops working too, so a console that stays down that long closes the door.

Typed on a box with no sub-verb, `carlos instances` does something different:
it lists that box's own registry routes, backing and owning unit included.
Off the box, [carlos routes](/docs/cli#carlos-routes) answers the same
question through the console.

### carlos instances set

Sets how one instance takes new builds: auto or manual updates, the channel, a major version to stay on (stable only), or an exact build to pin. An empty value clears an update setting, so the app's default applies again. System operators can also give the instance its own size with `--size`; `--size default` clears it. See [carlos apps](/docs/cli#carlos-apps).

```sh
carlos instances set a.shop.example.com --updates manual
```

### carlos instances update

Asks the instance's box to install the newest build it considers ready, even with manual updates. The box chooses the build, and it runs on the next start. --fast-track skips the safety delay; only account owners can use it.

```sh
carlos instances update a.shop.example.com
```

### carlos instances set-assets

Turns asset copying on or off for one instance. `off` means requests for its asset files always reach the app, which helps while you are debugging. `on` goes back to following the folders its release declares. An instance follows its release until you set it.

```sh
carlos instances set-assets --app shop a.shop.example.com off
```

### carlos instances set-pages

Turns page caching on or off for one instance. `off` throws away the pages it keeps and stops keeping new ones, which helps while you are debugging or if a page was cached that shouldn't have been. The instance then uses the ordinary five-minute response cache again. `on` goes back to keeping the pages the app marks. Instances start with it on.

```sh
carlos instances set-pages --app shop a.shop.example.com off
```

### carlos instances label

Ties an instance on a fleet to the box serving it now. An instance that is not tied to a box is carried by every box of its fleet. That is fine while the fleet has one box. With more than one, the platform will not add a box, run more than one copy, or switch it to a release without a local database until the instance is tied to one box.

Use it when a refusal tells you to tie an instance first. Once tied, an instance needs a saved copy of its database to start again, so check that it has one before you tie it: the dry run says when none is known. See [Instances with no saved copy](/docs/cli#instances-with-no-saved-copy). New process instances on a fleet with more than one box are tied when they are created. Older process instances are the ones that need it.

Run it without `--box` first. This is a dry run and changes nothing. It shows two reports: the box that last reported running the instance, and the box the hub sends its requests to. When they agree, it names that box and gives you the command that ties it.

```sh
carlos instances label --app shop shop.example.com
```

```text
shop.example.com is not tied to a box of fleet pi
  last report from box-1 (3m05s ago)
  the hub sends its requests to box-1
  these agree: box-1 looks like the box serving it
  this is what the boxes reported, not proof of which box runs it now
box-1 can take it
if the report is wrong, tying it moves the instance. it stops on the serving box and starts on box-1 from its last saved copy
to tie it, run:
  carlos instances label --app shop shop.example.com --box box-1
dry run. nothing changed
```

The reports are not proof. If they are wrong, tying the instance moves it. It stops on the serving box and starts on the box you named from its last saved copy.

You can only tie an instance to the box serving it now. Naming any other box is refused. To move an instance off a box, drain that box with `carlos fleets drain`. If the two reports disagree, or one is missing, wait for the instance to settle, or open it once, then try again in about 10 minutes.

To tie it, run the command the dry run gave you. Only an account owner can tie an instance to a box. The other boxes stop carrying it once they update, usually within seconds. If the command cannot tell whether the change landed, run it again without `--box` to see.

```sh
carlos instances label --app shop shop.example.com --box box-1
```

### carlos instances backups

```sh
carlos instances backups --app shop --instance a.shop.example.com
```

### carlos sidecars

A sidecar is a member that nothing can dial: a process the platform runs for
your app that binds no socket, has no hostname, and never appears in DNS or
at the edge. It is for the work that has no request behind it — a bot that
holds a connection out to somewhere else, a worker that wakes on a schedule,
anything an inbound URL would be the wrong shape for.

`carlos sidecars enable` is the app's opt-in, and it is where the policy
lives: `--args` is the argv the platform execs your release binary with, and
it is app-wide rather than per-sidecar, because it is a property of what your
current release can be asked to do. One binary runs every sidecar, and each
child learns which one it is from `CARLOS_SIDECAR_NAME` in its environment.

```sh
carlos sidecars enable --app eleven --args 'bot run'
carlos sidecars create --app eleven bot-acme
carlos sidecars ls --app eleven
```

New creates in an HA region need a box with room. A 503 response tells you to retry after 60 seconds. Missing evidence pauses creates. It does not report zero capacity. Existing instances can still wake.

Named-pool creates need a serving box that reports membership of the requested pool. Older boxes do not report this evidence. If no box confirms capacity and evidence is missing, the create returns 503 because capacity is unknown. Nothing is created. Shared-pool creates use the existing shared-pool reports.

Sidecars hibernate by default, and a sleeping one has only two ways back up:
its own schedule, or `carlos sidecars wake`. Nothing can dial it awake, which
is the difference that matters when you are reasoning about one — an instance
that goes to sleep is woken by its next request, and a sidecar has no next
request. `--no-hibernate` on `enable` makes the app's sidecars always-on
instead: the record exists, so the process runs.

```sh
carlos sidecars wake --app eleven bot-acme
carlos sidecars logs --app eleven bot-acme
carlos sidecars rm --app eleven bot-acme
```

`--idle` and `--max-run` on `enable` are the two ceilings. `--idle` (default
5m) is how long a hibernating sidecar may sit with nothing to do before it is
stopped; `--max-run` (default 1h) bounds a single run whether or not anything
is happening, which is the guard against a worker wedged in a reconnect loop.

`--placement no-inbound` restricts an app's sidecars to boxes that have
declared they serve no inbound traffic at all. The box declares it and the
record asks for it, independently and on purpose: one is a fact about the
network, the other a requirement of the work. Where they disagree the more
restrictive reading wins.

Because a sidecar has no URL, there is no `X-Carlos-Version` header to read
it back from, so `carlos sidecars ls` shows the build its box last started
for each sidecar, beside the version its channel points at. One that has not
started on any box reads as unknown rather than as current.

A console operator can pause sidecars for every account not named in
`CARLOS_SIDECAR_ACCOUNTS`, a comma-separated list of account sqids. A paused
account gets a 403 with the code `sidecars-paused` from `enable` and
`create`. Its existing sidecars keep running, and `ls`, `wake` and `rm` still
work. Unset, nothing is paused.

### carlos steering

Decides whether one instance's DNS answer varies by where the request comes
from. `latency` opts the host into a Route53 latency record per armed edge,
so the nearest one answers; `off` clears the opt-in and returns the host to
the single static answer every requester shares.

```sh
carlos steering --app hello --host hello.example.com latency
```

The opt-in is recorded immediately and reaches the box's registry row at the
next converge tick, but no DNS answer changes until the deployment itself
has armed its Route53 steering converger. In v1 only instances on the shared
pool can be steered; a pool-scoped route is refused, and the refusal names
that as the reason.

A **static site on a platform hostname is steered from the moment it is
created** — you do not have to ask. Static is the one kind every edge can
serve on its own, straight from the channel pointer, so there is no reason
for one edge to answer for all of them. `off` turns it back off if you want
a single answer, and nothing re-applies the default to a host that already
exists. Custom domains are not steered for you, because their DNS is yours:
point them at the steering hostname the app's Settings page names.

### carlos routes

The app's routes on this deployment: where each one sends traffic, which
channel it follows, which config environment it is bound to, and how often
its database is replicated off the box. The environment column is the one
worth knowing about, because it decides which sealed secrets the route's
process is delivered. The replication column reads `default` until somebody
sets a rung with `carlos route --replication`; the default syncs on every
change.

```sh
carlos routes --app hello
```

It reads the console's own box, so on a multi-box fleet a short answer is not
necessarily a complete one. The command says so every time it prints.

Its `DB` column is each route's SQLite database size, the same figure as in
[carlos instances](/docs/cli#carlos-instances).

The REGION column names where each route or box runs, such as London (UK).

### carlos domains

```sh
carlos domains check shop.example
carlos domains buy shop.example --app shop
carlos domains buy shop.example --not-yet
carlos domains point shop.example --app shop
carlos domains transfer shop.example --auth-code -
carlos domains list --all
```

`buy` needs either `--app` to point the new domain at an app or
`--not-yet` to buy it without pointing it anywhere. Use `point` later to
set up the domain and its `www` for the app. Only account owners can buy,
point domains or use saved contacts.

A domain is registered to a contact you save once and reuse. Editing a saved
contact changes future purchases only. With no contact flag, `buy` uses the
one you used last and names it before you confirm. `--contact <id>` picks
another, and `--contact-file contact.json` uses new details and saves them.
`carlos domains contacts` lists the saved contacts, and
`contacts add --file`, `contacts edit <id> --file` and
`contacts remove <id>` change them.

`transfer` moves a domain registered elsewhere here. Unlock it at its
current registrar and get its transfer code first. The domain keeps the
nameservers it uses today, so its DNS and email don’t change, and
`transfer` shows them with the price before you confirm. Pass the code
with `--auth-code`, or `--auth-code -` to type it or pipe it in on one line
of stdin, which keeps it out of your shell history. The code is never
printed. After checkout, `transfer` waits until the move is done or fails.
It can take up to five days, or longer if the current registrar does not
answer. You can stop waiting: the move carries on, and
`carlos domains list --all` shows it. If the move does not go through, the
hold is released or your payment is refunded in full. It takes the same
contact flags as `buy`.

`carlos domains list` shows every domain the account uses, whether bought
here, still being bought or registered elsewhere, with each address under
its domain. Any member of the account can run it. With `--app`, or with an
app set in `.carlos/config`, it shows that app’s hostnames instead, as
below. `--all` shows every domain even when an app is set.

Attaches your hostname to one of the app’s routes, or detaches it.

```sh
carlos domains attach --app hello www.example.com
```

New creates in an HA region need a box with room. A 503 response tells you to retry after 60 seconds. Missing evidence pauses creates. It does not report zero capacity. Existing instances can still wake.

Named-pool creates need a serving box that reports membership of the requested pool. Older boxes do not report this evidence. If no box confirms capacity and evidence is missing, the create returns 503 because capacity is unknown. Nothing is created. Shared-pool creates use the existing shared-pool reports.

`--route` picks which route to point at, and you can leave it off when the
app has exactly one instance record. `list --app` combines the app’s
hostname claims with the fleet’s own readings for DNS state, certificate
expiry and delegation, so you can read them without leaving the terminal.
The hostname comes live on the box owning its route at its next domains
pass, certificate and all.

On a deployment that sets `CONSOLE_DOMAIN_PROOF=true`, a hostname is not
served until you prove you control it. `attach` reserves the name and prints
a TXT record to add, at `_carlos-challenge.<hostname>`. Once the record is
there, run:

```sh
carlos domains verify --app hello www.example.com
```

If the record is already in place when you attach, `attach` verifies it
straight away. Until then the name stays in the `unverified` state, and a
reservation nobody proves lapses after seven days. Someone who does prove
control can take it over sooner. Names under your own account's platform
domain need no record. `--channel` on `verify` is only needed when the
hostname will be the app's first route and the app follows more than one
channel.

The console always refuses its own hostname, and names under another
account's platform domain (`<their-account>.<apps-domain>`). By default it
accepts every other name, including names under the console's domain and
under the apps domain. That fits a self-hosted deployment, where one person
owns the whole zone. A deployment that hosts apps for other people sets
`CONSOLE_RESERVE_PLATFORM_DOMAINS=true` on the console. Then the console also
refuses every name under the apps domain and under its own hostname, because
those names belong to the operator and not to a tenant.

On a platform hostname, an app can set cookies for its own hostname or for
its own account's platform domain (`<your-account>.<apps-domain>`), so your
apps can share a cookie. Browsers would otherwise let an app set a cookie
for the whole apps domain, and every other account's apps would get it. So
when a cookie's `Domain` names anything wider, or another account, the edge
removes the `Domain` and the cookie only goes back to the hostname that set
it. Custom domains are left as they are.

#### Links and mail on a custom domain

An attached domain is another name for the app. A request on it reaches your app with the custom domain in `Host` and in `X-Forwarded-Host`. Your app's environment does not change: `CARLOS_HOST` stays the instance's platform hostname. So anything your app builds from `CARLOS_HOST` keeps showing the platform hostname, such as links in sign-in email, redirects and absolute URLs.

Give your app the address people use, in whatever setting it reads for its own origin. For an app that reads `HELLO_ORIGIN`:

```sh
carlos env set --app hello HELLO_ORIGIN=https://www.example.com
```

Each running instance picks it up when the platform restarts it with the new config, and a sleeping one gets it when it wakes.

Attaching a domain does not change the sender either. Mail keeps going out from the app's platform hostname until you name another address with `carlos email enable --app hello --from noreply@www.example.com`. See [carlos email](#carlos-email).

#### One name per instance: `*.<parent>`

For an app with instances, attaching `*.<parent>` gives every instance a
name under your own domain. An instance at `acme.bab.oncarlos.com` then also
answers at `acme.example.com`. The label is the first part of the
instance's own hostname.

```sh
carlos domains attach --app teams example.com --route www.bab.oncarlos.com
carlos domains attach --app teams '*.example.com'
carlos domains list --app teams
```

- **Create the instance, get the name.** A new instance gets its name with
  no further call, and a deleted one loses it.
- **Prerequisites.** `<parent>` itself must already be attached to an app in
  the same account. Any app will do; a static site is common. A wildcard DNS
  record (`*`) for `<parent>` must point at this deployment.
- **Who can attach it.** Only a signed-in person can attach or detach a
  catch-all, never the app's own token. Quote the star, or your shell
  expands it.
- **What wins over it.** A hostname that has its own claim always wins over
  the catch-all, so `www.example.com` can still go to a different app.
- **What it reserves.** While the catch-all is attached, no other account
  can claim the name of one of your instances. Publish the TXT record
  `_carlos-catchall.<parent>` = `carlos-catchall-account=<your account
  sqid>` and it reserves **every** `<label>.<parent>`, so a new team's name
  is safe before the team exists. `carlos domains list` shows which,
  `reserves:all` or `reserves:instances`, and names the record when it is
  missing.
- **In `list`.** The catch-all shows as `per-instance` / `instances`, and
  each name the fleet is serving follows it, marked `via *.example.com`.

Each name gets its own certificate, as any attached hostname does. Let's
Encrypt limits how many new certificates one domain gets in a week. An app
expecting many new instances a week should also enable `--wildcard` on
`<parent>`'s own claim, so one certificate covers every name.

```sh
carlos domains detach --app teams '*.example.com'
```

#### One domain, one instance per region

A regional domain is served in each region by that region's own instance of the app. A request that reaches a server in one region is answered there and never sent to another region. If that region's instance is not running, the request gets a 503.

```sh
carlos domains placements --app shop example.com
carlos domains placements --app shop --set ie=shop-ie.example.net --set uk=shop-uk.example.net example.com
carlos domains placements --app shop --set ie=shop-ie.example.net --set uk=shop-uk.example.net --wildcard --catchall example.com
```

`--set` gives the whole set each time, one `region=instance` per region. Without `--set`, the command shows each region's instance, whether it is ready, and the addresses where its servers answer. Once every region you named is ready, point DNS for the domain at those addresses with latency-based routing.

A regional domain has to be new. A hostname already attached as an ordinary domain is refused, and so is one that a catch-all already covers. To make an attached hostname regional, detach it first, then set its placements again. `--wildcard` and `--catchall` are set when the domain is created and cannot be changed afterwards. To change them, detach it first, then set its placements again.

Each instance stays separate, with its own data, backups and hostname. Path prefixes, static sites and fleet placements are not supported on a regional domain.

When the deployment uses configured regional ingress, set `CONSOLE_REGION_INGRESS` to the complete deployment-wide set of public ingress IP addresses. Keep `PLATFORM_EDGE_IPS` aligned with that same public set. Every `PLATFORM_EDGE_IPS` entry must be a public ingress address. A platform box EIP can qualify if it is public ingress.

Before rolling the console, validate the complete `CONSOLE_REGION_INGRESS` value. Verify that the agents accept the same addresses through `PLATFORM_EDGE_IPS` before setting `CONSOLE_REGION_INGRESS`. Set the console ingress before any group box publishes an edges file.

With configured ingress, DNS guidance uses A records for both apexes and subdomains. `carlos domains placements` refuses configured high availability placements while regional placement readiness is unavailable. The refusal names the configured public ingress addresses and does not list member addresses.

The root CLI help still says that `carlos domains placements` shows the addresses to point DNS at for each region. That help remains unchanged. The configured-ingress refusal limits that promise until regional placement readiness is available.

#### carlos domains cert import

A hostname whose DNS zone you don't control gets its certificate only after
its DNS points here, so moving it means a few minutes of certificate errors.
If you already hold a valid certificate and key for the name, import them
first. Every edge then serves that certificate before you move DNS. Only
platform operators can use this.

```sh
carlos domains cert import --app shop --cert fullchain.pem --key key.pem shop.example.com
```

The hostname must already be attached to the app. `--cert` is the
certificate for the hostname followed by its intermediates, and `--key` is
its unencrypted private key. Both files must be in PEM form. The console
checks them before it stores anything:

- the key is RSA with 2048 to 4096 bits, or ECDSA on P-256 or P-384, and
  matches the certificate;
- the certificate chain reaches a publicly trusted authority, the
  certificate covers the hostname, and it is issued for use by web servers;
- the certificate is valid now and expires more than seven days from now.

Revocation is not checked. A certificate that covers the hostname only
through a wildcard, such as `*.example.com`, requires `--allow-wildcard` and
is still served for this one hostname only.

Every box must run a release that supports imported certificates before you
import. Then, before you move DNS, check that an edge other than the hub
serves it:

```sh
curl -v --resolve shop.example.com:443:<edge address> https://shop.example.com/ -o /dev/null
```

Once DNS points here, the deployment orders its own certificate and serves
it to every client that supports it. The imported certificate keeps serving
the rest until it expires. To replace it, import the renewed one. Detaching
the hostname removes its import within minutes.

#### carlos domains cert remove

```sh
carlos domains cert remove --app shop shop.example.com
```

This stops serving the imported certificate. Edges usually stop serving it
within seconds and, while storage is working, within 30 minutes. A storage
outage can delay this. Detaching the hostname also removes its import within minutes.

### carlos features

Sets or lists an app's own feature flags — switches the app defines, the
platform stores and serves, and nobody but the app interprets.

```sh
carlos features set --app titogo sandbox=on
carlos features list --app titogo
```

Keys and values are the app's vocabulary (`sandbox=on`, `beta-ui=v2`); the
platform never reads them. `key=` with nothing after the equals clears a key.
The app finds the map on the `deployment` block its instance token already
fetches beside `managed_domains`, so a change lands on its next poll — no
restart, no environment edit, no root-owned file on an edge box. Setting is
an admin-role write and every change is audited under the app's Activity;
the app's own instance credential can read the flags but never set them.

### carlos assets

Throws away or inspects the copies that servers keep of an app's asset files. `carlos assets purge --app shop` makes every instance of the app forget what it has saved, so the next request for each file goes to the app. If it stops part way it names the instances that did not change, and running it again finishes the job. `carlos assets status --app shop` lists each instance with the folders its home server is publishing, whether asset copying is on, and the generation the purge has reached. Copies are only kept for folders the release declares with `--assets`.

A purge reaches every server that can read the platform's storage within a minute. A server that cannot stops serving the app's saved asset files within an hour.

```sh
carlos assets purge --app shop
carlos assets status --app shop
```

### carlos images

Manages the key an app signs image URLs with. Servers resize any image under an app's asset folders when a page asks for `/.carlos/img/` followed by the options and the image's path, for example `/.carlos/img/w=80,h=80,fit=cover/media/avatar.jpg`. The sizes the release declares with `--image-sizes` work unsigned. Any other size, a quality or a format needs a URL signed with the app's key.

`carlos images key --app shop` creates the key. The app reads it from `CARLOS_IMAGE_KEY` after its next restart and signs URLs in its own code. Running the command again never changes the key. It finishes anything a run that stopped part way left undone. `carlos images rotate-key --app shop` makes a new key, and URLs signed with the previous one keep working until the next rotation. `carlos images key --app shop --delete` removes both. Servers that can reach the platform stop accepting the app's signed URLs within about a minute, and a server that cannot within an hour. An app on a fleet with its own secrets key, or with an instance on an environment a team scope owns, cannot have a key yet.

`carlos images url --app shop --w 80 --h 80 --fit cover /media/avatar.jpg` prints the URL, signed when `CARLOS_IMAGE_KEY` is set and unsigned otherwise. It starts with `/.carlos/img/`, so it works on every hostname of the app. `--w` and `--h` take 1 to 4096 pixels. `--fit cover` fills the box and crops the rest, where the default fits the whole image inside it. `--q` sets a quality from 1 to 100, and `--f` asks for `avif`, `webp`, `jpeg` or `png` instead of the best format the visitor's browser accepts. `carlos assets status --app shop` shows the image sizes each instance serves and the key ids it holds.

See [Resizing images](/docs/images) for the URL, the sizes, signing recipes in Go and JavaScript, and every answer.

```sh
carlos images key --app shop
carlos images rotate-key --app shop
carlos images url --app shop --w 80 --h 80 --fit cover /media/avatar.jpg
```

### carlos gate

Puts one shared password in front of an app's hostnames — for a static site
or a prototype that should not be world-readable. Visitors see a plain page
asking for the password and stay signed in for a week; the app behind it
never sees the cookie.

```sh
carlos gate set --app site
carlos gate list --app site
carlos gate clear --app site
```

`set` reads the password from `--password` or, without it, one line from
stdin, so it need not land in your shell history. Without `--host` the
change applies to every instance of the app; name one to narrow it. Changing
or clearing the password signs every visitor out at once. Custom domains
attached to the app are gated along with the platform hostname. This is a
curtain in front of the whole hostname, not accounts for the app's own
users; an app with real sign-in keeps doing that itself.

`carlos gate set --app shop --signin` swaps the password for a sign-in gate:
only members of the app's account get in, once they sign in with the account
they use for this console. A sign-in lasts 12 hours, and removing someone
from the team shuts them out within seconds.

The app must already have its password gate, unchanged, for 65 minutes, so
no open copy of it is left cached anywhere. Run `set` before then and it
tells you when to try again. The gate covers the app's own address,
`shop.<account id>.<apps domain>`; the app must have exactly one instance,
and no domain may point at it.

```sh
carlos gate set --app shop --signin
carlos gate list --app shop
carlos gate clear --app shop --signin
```

Only an owner can clear it. Clearing makes the app public: the old password
is gone, so set a new one if it should stay private.

### carlos ratelimit

```text
usage: carlos ratelimit <show|set|clear> [flags]

  show  -app <a> [-host <h>]
                  the limits on the app's instances (or one host), the
                  plan's ceiling if there is one, and the last day's refusals
  set   -app <a> [-host <h>] [-busy-at N] [-share N] [-rate N] [-burst N]
        [-path /prefix:share=N,rate=N,burst=N]... [-remove-path /prefix]...
                  change only the values you name; the rest stay as they are
  clear -app <a> [-host <h>]
                  go back to the platform's defaults

  -busy-at N      the app counts as busy at N requests in flight (default 64)
  -share N        while busy, each address may have N in flight (default 16)
  -rate N         backstop: N requests a second from one address (default 300)
  -burst N        backstop: bursts of up to N on top of the rate (default 1000)
  -path           different numbers for one path prefix, such as /api/

  -account    <a>       account (sqid or name; default "ops")
  -account-id <id>      account sqid, matched as a sqid ONLY
  -console    <origin>  console to act through (default: the only logged-in one)

Signed-in only (carlos auth login). A quiet app is never limited except by
the backstop, which only a flood from one address reaches. When the app is
busy, the addresses with the most requests in flight are turned away first.
The box picks a change up within seconds of the next converge tick.
```

### carlos reserved

```text
usage: carlos reserved <show|set|clear> [flags]

  show  -app <a>  the app's reserved headers, private paths and CDN setting
  set   -app <a> [-header <name>]... [-path </prefix>]... [-cdn-ip on|off]
                  replace what you name; the rest stays as it is
  clear -app <a>  remove both lists and turn -cdn-ip off

  -header <name>  a request header only the app's own callers may send,
                  such as X-Internal-Token. End it with * to reserve every
                  header that starts with it, such as X-Internal-*
  -path </prefix> a path the app only answers for its own callers, such as
                  /internal. Visitors get 404 for it and everything under it
  -cdn-ip on|off  on passes CF-Connecting-IP and True-Client-IP from your
                  CDN to the app. Turn it on only when every request comes
                  through that CDN: anyone else can send these headers too.
                  They only arrive on requests the CDN sends to the box that
                  runs the app; a request another box passes on has none.
                  Off by default, so the edge removes them

  -account    <a>       account (sqid or name; default "ops")
  -account-id <id>      account sqid, matched as a sqid ONLY
  -console    <origin>  console to act through (default: the only logged-in one)

Signed-in only (carlos auth login). The edge removes reserved headers from
every request to the app, including requests from the app's own processes,
and answers 404 for private paths before the app sees them. It always
removes the headers a visitor could send to claim an address, such as
X-Real-IP and Client-IP. Boxes pick a change up within about 6 minutes.
```

### carlos logs

The app's own stdout and stderr, merged with the platform's events about it:
wakes, restarts, and failures with the reason. A site served from files has
no app stream, but its platform events still show up.

```sh
carlos logs --app hello --since 1h -f
```

`-f` follows, polling every two seconds until you interrupt it. `--grep` takes
an RE2 pattern, `--stream app` drops the platform commentary, and `--host`
narrows to one instance.

Logs and errors are kept for 7 days, up to 50 MiB per app on each server, whichever runs out first. On your own servers you can change both in each server's host.env: `CARLOS_LOG_RETENTION_DAYS` takes whole days, and `CARLOS_LOG_RETENTION_MB` takes whole MiB or `off` for no size limit. A value the server can't use is logged, and the default stays.

### carlos explain

`carlos explain <code> --app <a>` reads a reference code from a page the platform's edge protection answered. It says which rule fired and when, and shows the request while a record of it is kept, for 7 days.

### carlos protection

```sh
carlos protection [--account a] [--app x] [--record-only on|off] [--block-probes on|off] [--except /path,/path|none]
```

With no switch, it shows what protection does on this app. With
`--record-only on`, protection records what it would have blocked on this
app and blocks nothing. Use it if protection is stopping something real
while you fix it.

Scanners ask every site for software it may not have: WordPress and PHP
pages, Java and CGI addresses, database dumps. Protection records these
requests and lets them through, because it can't tell whether your app has
such a page. If you know it doesn't, turn on `--block-probes`. They then get
a 404 from the edge and never reach your app, on your own servers too.

Before you turn it on, see what it would block:
`carlos logs --app <a> --stream edge --grep 'watch probe'`. If any of those
are real pages of yours, make an exception for them first. If your app
serves files ending in `.php`, `.sql`, `.db` or `.bak` in many places, leave
it off. It doesn't block admin pages such as `/admin` and `/admin/login`,
unless they end in `.php`. While record only is on, nothing is blocked.

To make an exception, name the address:
`carlos protection --app <a> --except /wordpress`. Everything under
`/wordpress` then reaches your app, scanners included. Separate several with
commas. Each time you use `--except` it replaces the whole list, and
`--except none` clears it. Requests for secrets, such as `/.env`, are still
blocked everywhere.

### carlos errors

One row per distinct error, newest first, with how many times it happened
in the window and where. Two sources need no wiring at all: log lines the
app tagged `error` (or `warn`, if you set the level) and 500s the app
answered through the edge. Server-side and browser hooks come later. A 502,
503 or 504 is not here: it says the instance could not answer, not that the
request failed, and `carlos availability` has it.

```sh
carlos errors --app hello --since 24h
carlos errors --app hello --fp 3f2a9c1b5e7d0a4c
carlos errors --app hello --set-level warn
```

`--fp` expands one group to its occurrences. `--level warn` widens a single
read without changing the setting; `--set-level` changes it for the app.
The same view is the Errors tab on the app's dashboard.

### carlos availability

The requests an app's instances could not answer — every 502, 503 and 504
the edge saw — grouped by cause rather than by page: the instance refused
the connection (down, or mid-restart), closed it mid-request, timed out, no
box of the fleet was connected, or the app answered 503 itself. One outage
is one row however many pages it hit, and a scanner probing forty paths of
a dead instance is one row too. The platform's own events about the
instance — failed wakes and exits — are listed beside them.

```sh
carlos availability --app hello --since 24h
carlos availability --app hello --fp 3f2a9c1b5e7d0a4c
```

`--fp` expands one cause to its occurrences, each with the path it was
asking for. A request whose visitor left within five seconds is not
counted; one who gave up after waiting longer is, as an outage.
Records the edge filed before causes were recorded are grouped under
"cause not recorded". The same view is the Availability tab beside Errors.

### carlos analytics

Page views, daily visitors, bytes served, top pages, top referers and named
events, counted at the edge as it serves your app: no JavaScript, no cookie,
no stored IP. New accounts start with analytics on. Turn it on or off for one
app or for the whole account.

```sh
carlos analytics --app hello --set-count edge
carlos analytics --app hello --range 7d
```

`--range` is `today`, `7d` or `30d`; multi-day visitor totals are daily
visitors summed. The same view is the Analytics tab on the app's dashboard,
and the switch is on the Settings tab too.

When the deployment has a GeoIP database, page views are also counted by
country. A visitor the database could not place counts as `unknown`. The
Analytics tab credits the database the counts came from.

### carlos usage

Bytes sent and requests served by each instance of an app, for one UTC
month, counted at the edge as it serves the app.

```sh
carlos usage --app shop
carlos usage --app shop --month 2027-01 --json
```

The figures are what has been counted so far: they can be lower than what
was served, never higher. A response that crosses midnight counts in the
hour it finished. Bytes the edge cannot tie to one instance, such as some
cached files served under a custom domain, are shown on their own line
and never charged to an instance.

To give a server read-only access to these figures and nothing else, mint
a usage credential bound to the app:

```sh
carlos services create --role usage --app shop shop-usage
```

Counting by instance starts at the beginning of the month after the
console turns it on; earlier months are refused.

### Headers your app receives

On a deployment with a GeoIP database, every request the edge passes to your
app carries the visitor's rough location:

| Header | Value |
|---|---|
| `X-Carlos-Geo-Country` | the country, as an ISO 3166-1 code such as `IE` |
| `X-Carlos-Geo-Subdivision` | the state or province, as an ISO 3166-2 code such as `US-WA`. Only some databases have these |
| `X-Carlos-Geo-Lat`, `X-Carlos-Geo-Lon` | a point, to two decimal places |
| `X-Carlos-Geo-Source` | which database answered, such as `DBIP-City-Lite` |

Any of them can be missing. They are all missing when the deployment has no
database, when the database has no answer for the address, and on calls
through the edge-local door, where the caller is a server rather than a
visitor. Treat a missing header as "unknown", never as an error.

The point is an area, not a position. These databases place an address to
the right city at best, and often only to a region or a country.

The edge removes any `X-Carlos-Geo-` header a visitor sends, so the values
your app sees are always the platform's. The visitor's address is still in
`X-Forwarded-For` if you need it.

If you cache a page that differs by country, send `Vary:
X-Carlos-Geo-Country`. The edge keeps at most eight variants of one URL, so a
page with visitors from many countries will be served from cache less often.
Don't vary on the coordinates: almost every visitor would get their own
variant.

**Credit the database.** If your app shows visitors anything worked out from
these headers, it must credit the database `X-Carlos-Geo-Source` names:

- `DBIP-…`: "IP Geolocation by DB-IP", linked to https://db-ip.com
- `GeoLite2-…`: "This product includes GeoLite2 data created by MaxMind,
  available from https://www.maxmind.com"

### The visitor's country in a static page

A static site runs no code, so it never sees these headers. Its pages can
ask the edge instead. Every site, static or app, answers `GET /.carlos/geo`
with the visitor's country:

```json
{"country":"IE","source":"DBIP-City-Lite"}
```

Both are `null` when the country is unknown, for the same reasons the
headers can be missing. Fetch it from the page's own address, and fall back
to another guess, such as the browser's language, on `null` or an error.

The edge answers this address itself, so a file or route of your own at
`/.carlos/geo` is never served. The answer is never cached, sets no cookie
and isn't counted in analytics. Credit the database `source` names, as
above.

### carlos geo

```sh
carlos geo 81.2.69.142 --app hello
carlos geo 81.2.69.142 --app hello --json
```

The same answer the `X-Carlos-Geo-` headers carry, for an address that is
not the current request: one from a log, a batch job or a webhook. It prints
the country, subdivision, point and source, and the credit the database
requires. An address the database can't place says so. Apps call the same
door with their instance token:
`GET /api/cli/apps/<account>/<app>/geo?ip=<address>`, at most 60 a minute.

### carlos store

Object storage for an app. An account owner applies once, and a deployment
operator approves the account. After approval, `create` is the whole member
workflow: it declares the store and provisions it when the deployment has an
object-storage backend. Approval allows unlimited stores, with usage metered;
the deployment's cloud account and its cloud provider's soft bucket quota remain
the practical ceiling.

```sh
carlos store apply --account bac --note "backups for the service"
carlos store approvals
carlos store approve --account bac
carlos store create --app hello
carlos store status --app hello
```

`apply` is for an account owner. `approvals`, `approve` and `decline` are
deployment-operator commands. `decline` requires a reason:

```sh
carlos store decline --account bac --reason "storage is not available for this deployment"
```

An owner may apply again after a decline. Declining an already approved account
stops new automatic provisioning but does not tear down existing buckets or
credentials. `carlos store grant` remains the per-app operator override for an
unapproved account, for adopting an existing bucket with `--bucket`, and for
repairing a store after approval is withdrawn.

`status` adds an account line when it has never applied, is pending or has been
declined. An approved account needs no extra line. It then shows the app's
declaration and provisioning state. A human
account member may see the decline reason; the CLI does not print the
application note. Tenant-facing responses withhold the deciding operator's
address. Machine credentials receive state without the note or reason, while
operator views can show the application details they need to decide.

If provisioning fails after `create` has declared the store, run `create` again
to resume provisioning. A bucket name can remain unavailable for a short time
after the cloud provider destroys it; during that destroy/re-create window,
retry after the provider releases the name. `status` shows an incomplete store
so you can tell this from an undeclared store.

Once the store is provisioned, `status` also shows how big the bucket is. That
figure comes from a sweep the console runs once a day, so it carries the date
it was measured and can be up to a day old. Sizing a bucket means listing
every object in it, and `status` does not do that on each call. A fresh store
reads "not measured yet" until the next sweep.

#### A store for one environment

A store normally belongs to the app: one bucket, one credential, delivered
into the app's default config bundle, and every instance of the app reads it.
`--environment` declares a store that belongs to one named config bundle
instead — its own bucket, its own credential, delivered into that bundle, so
only the instances bound to it can reach it. An instance gets a bucket of its
own by being the only instance bound to its environment.

```sh
carlos env set --app hello --environment acme APP_ORIGIN=https://acme.example.com
carlos instances create --app hello --host acme.bab.oncarlos.com --channel edge --environment acme
carlos domains attach --app hello --route acme.bab.oncarlos.com acme.example.com
carlos store create --app hello --environment acme
carlos store status --app hello --environment acme
```

The instance sits at a free label under the account's platform domain; the
customer's own hostname is attached to it afterwards. `--route` is required
on `domains attach` once an app has more than one instance — the console
refuses to guess which one a hostname belongs to.

`create`, `status`, `grant`, `rotate` and `credential` all take `--environment`, and each
acts on that store alone. Without it they act on the app's own store, exactly
as they always have — nothing about an app with no environment stores changes.

`carlos store status --app hello` also names every environment this app has a
store for. Tearing a store down is always an explicit act, so an environment
nobody uses keeps its bucket and keeps billing until someone destroys it;
this line is where you see one.

Two instances bound to the same environment share its store, the same way
they share its config. That is visible rather than refused: `status` names
the environment a store belongs to.

`carlos store rotate` mints a fresh credential and leaves the old one live
until you run it again with `--finish`, so the app has a window to pick the
new one up. Rotating, declaring and reading status are member verbs and want
nothing but your bearer token. `grant` requires membership in the account and a
deployment-operator address on `CARLOS_STORE_OPERATORS`; a non-member still
receives the same 404 as everyone else. `approvals`, `approve` and `decline`
require both the fleet-operator role and that allowlist entry, but the operator
does not need membership in the account being reviewed.

#### A store in another region

A store's bucket is made in the deployment's own region unless you ask for
another. `--region` on `create` or `grant` asks for one of the other regions
the deployment makes stores in. The store's variables then carry that region,
so `<PREFIX>_REGION` is where the bucket really is.

Virus scanning runs in the deployment's own region only, so a store in another
region is not scanned. `--unscanned` says you accept that, and a store in
another region is not made without it:

```sh
carlos store create --app hello --environment uk --env-prefix HELLO_S3 --region eu-west-2 --unscanned
carlos store status --app hello --environment uk
```

On an account approved for object storage, `create` also makes the bucket.
Otherwise an operator grants it, naming the same region:

```sh
carlos store grant --app hello --environment uk --region eu-west-2 --unscanned
```

The region is chosen at `create`. Until the store is first granted nothing
has been made, so a `create` naming another region declares the store again
there. To declare it again in the deployment's own region, name that region.
Once the store is granted, its region is fixed.

Every later `create`, `grant` or provision names the store's region again.
Nothing is inherited. A call without `--region` on a store in another region
is refused, and the refusal names the region to give. A `grant` or provision
naming any other region is refused, and so is a `create` naming another
region once the store is granted. Without `--region`, a store in the
deployment's own region works as it always has.

A region the deployment does not make stores in is refused, and the refusal
lists the ones it does. So is an empty `--region`, and an empty `--bucket`.

A store in another region always gets a new bucket, named the way the
deployment names its buckets. `grant --bucket` adopts an existing bucket in
the deployment's own region only. For a store in another region it is
refused before anything is recorded or made.

The region is fixed once the store is granted, like the env prefix. A re-run
of `grant`, `create` or `rotate` acts on the bucket where it is. To move a
store, destroy it and create it again.

Browser uploads (`carlos store uploads`) and media conversion are not
supported yet for a store in another region. They are refused before the
bucket is read or changed.

A store that has to be scanned never goes to another region. On a plan that
requires scanning, `create` and `grant` refuse another region, and so do
they for a store that has asked for scanning. `carlos store scan` refuses a
store in another region.

An operator lists the extra regions in `CARLOS_STORE_REGIONS` on the console,
comma separated, beside `CARLOS_STORE_REGION`. The console refuses to start
with a malformed list, or with one set beside `CARLOS_STORE_ENDPOINT`: an
S3-compatible endpoint is one place, whatever region a request names.

Taking a region out of `CARLOS_STORE_REGIONS` stops new stores there. The
stores already in it keep working, served in their own region as before:
`grant`, `rotate`, write credentials, storage limits, versioning and
destroying the store all go on. Only creating a bucket needs the region
listed. A `grant` with more to do than refresh the store's policy, such as
finishing an earlier grant or delivering the store's credentials again,
reaches the step that creates the bucket. In a region that is no longer
listed it is refused there, before any bucket call, and an existing bucket
and its data are left as they are. Listing the region again lets it finish.

#### carlos store credential

```sh
carlos store credential --write --prefix recordings/ --ttl 4h --app shop
carlos store credential --write --prefix recordings/ --ttl 4h --app shop --json
carlos store credential --revoke --app shop
```

Write credentials are coming: no console release issues them yet (see below). Once they're available, this prints a temporary credential that can only upload files under one folder of the app's store. Give it to a service that uploads for you, such as a [LiveKit recorder](/docs/live-streams-bring-your-own-livekit), instead of the store's own credential.

A write credential can upload a file under `--prefix`, including in parts, and nothing else. It can't read, list, delete or tag a file, change a bucket setting, or reach any other folder or store. It can replace a file already under its folder, so give each service a folder of its own. `--prefix` ends in `/`, and it can't be `derived/` or a folder under it, where media conversion writes.

`--ttl` is how long it works, from 15 minutes to 24 hours. Pick enough for the longest upload you expect, with some to spare: a recorder that uploads when a 3-hour stream ends needs more than 3 hours.

The answer leads with when the credential expires, then gives the access key, secret, session token, bucket and region. With `--json`, the field names are the ones LiveKit's `S3Upload` takes. An app's server mints one with its Service credential:

```http
POST /api/cli/apps/{account}/{app}/store/credentials
Authorization: Bearer <service token>
{"access": "write", "prefix": "recordings/", "ttl_seconds": 14400}
```

`--revoke` stops every write credential the store has issued so far. It can take a few minutes to reach every upload, and you can mint a new one a minute or two later. Rotating the store's own credential with `carlos store rotate` doesn't affect write credentials.

Write credentials need AWS S3. They're coming, and no console release issues them yet. Until then, the `--write` and `--revoke` forms and their API routes return `503` with one of two codes. `write_credentials_not_configured` means your deployment hasn't turned them on. `write_credentials_not_released` means the deployment has them turned on, but this console release cannot issue them yet. Meanwhile, a service can use the store's own credential from the app's environment, as the [LiveKit guide](/docs/live-streams-bring-your-own-livekit#until-write-credentials-are-on) shows. That credential can read, list and delete every file in the store.

`carlos store credential` needs CLI v0.43.8 or later. An older CLI doesn't know the command and prints the `carlos store` usage instead.

#### carlos store uploads

```sh
carlos store uploads enable --app shop
carlos store uploads status --app shop
carlos store uploads disable --app shop
```

Lets browsers on the origins you name upload large files in parts straight to the app's store. With no --origin, it uses and prints the app's hostnames today. disable removes the rules again.

#### carlos store versioning

```sh
carlos store versioning on --app hello
carlos store versioning status --app hello
```

Keep old versions so you can undo deletes and overwrites. Keep them for 30 days unless `--keep-days` sets a longer period. Once on, it stays on.

With versioning on, a delete leaves the object's old versions behind. An overwrite keeps the bytes it replaced. Old versions are kept for 30 days by default, counted from when they stopped being current. The platform's lifecycle rule then removes them. Use `--keep-days` to set this period from 30 to 365 days. You can raise it later, but never lower it.

Your app's store credential can't delete an old version, change the lifecycle rule, turn versioning off or write a bucket policy. A bug in your app or a stolen credential can still delete or overwrite objects. You can get them back for as long as their old versions are kept.

There is no `off`. Once versioning is on, the store keeps it until the store is destroyed. You must be signed in as a person to turn versioning on. A service credential can't do it.

Use `status` to read the bucket and check whether its settings match what you asked for:

```text
versioning  on
keep        old versions for 30 days
bucket      in place
```

To turn versioning on when you create a store, pass `--versioning` and optionally `--keep-days` to `carlos store create`. The bucket has versioning on before the first credential is delivered. For [private storage](#carlos-instances), use `carlos instances enable --store-versioning` to turn versioning on for every private store made after that command. Existing stores keep their setting. To turn it on for an existing private store, run `carlos store versioning on --app <app> --environment <environment>`.

`carlos store status` shows a versioning line for any store that has versioning on.

Old versions count towards the store's size, its usage and its plan's storage limit, just like current objects.

Versioning is available only when the deployment has turned it on. The operator must apply `store_versioning = true` in the `region-host` module and set `CARLOS_STORE_VERSIONING=1` on the console. Versioning requires AWS S3. The console refuses to start if both `CARLOS_STORE_VERSIONING=1` and `CARLOS_STORE_ENDPOINT` are set. A store that has versioning on can't use [media conversion](/docs/media-conversion) or browser uploads.

#### carlos store versions

```sh
carlos store versions --app hello --key uploads/a1b2.bin
```

Lists one object's versions, newest first, 100 at a time:

```text
VERSION                           MODIFIED              SIZE     STATE
Wq3sVh1Hq2v7m4H0eS0pR8yIEwq0vM8A  2026-11-22 10:04 UTC  -        deleted
3HL4kqtJlcpXroDTDmJ.rmSpXd3dIbrH  2026-11-21 18:30 UTC  4.0 MiB  old
```

`deleted` marks a delete. It holds no bytes. When there are more versions, the last line gives the `--after` value for the next page. Run the same command with that value.

#### carlos store restore

```sh
carlos store restore --app hello --key uploads/a1b2.bin --version 3HL4kqtJlcpXroDTDmJ.rmSpXd3dIbrH
```

Restore makes an old version current by copying it. The version it replaces is kept like any other. Nothing is deleted. To recover a deleted object, restore the version before the delete. Any kept version can be restored by its id, however many newer versions there are. Restore refuses a delete marker, the version that is already current, or a version larger than 5 GiB (gibibytes). It also refuses a store whose bucket doesn't currently have versioning enabled, and a store that blocks uploads because its plan's storage is full.

#### carlos store scan

Virus scanning over the objects in an app's store. **Off by default and
opt-in**: a deployment that sets nothing has no engine and runs no sweep. The
verbs that need an engine — `grant`, `sweep`, `enforce on` — refuse with a
sentence naming the variable that would wire one up. The rest keep working
without one, deliberately; see below.

```sh
carlos store scan request --app hello --plaintext
carlos store scan status --app hello
```

`request` is the member's verb, and it takes an attestation you cannot skip:
either `--plaintext` or `--client-encrypted`. **A scanner cannot read
ciphertext.** If your app encrypts objects before uploading them — which is
the default posture across this family of platforms — then no engine can say
anything about their contents, and a result claiming they are clean would be a
true-looking sentence about bytes nobody examined. Attesting
`--client-encrypted` records that honestly: the store is marked not
applicable, no sweep runs, and `status` says so instead of showing coverage.
There is no default answer because neither one is safe to guess.

The remaining verbs belong to a deployment operator on
`CARLOS_STORE_OPERATORS`, the same list `carlos store grant` uses:

| verb | what it does |
| --- | --- |
| `grant --app <a>` | turn the engine on for this store |
| `revoke --app <a>` | turn it off, and clear enforcement |
| `sweep --app <a>` | run one budget of scanning now, instead of waiting for the hourly pass |
| `enforce --app <a> on` | deny the app's own credentials read access to any object the engine tagged infected |
| `enforce --app <a> off` | lift that denial |

`revoke` and `enforce off` work even when no engine is configured. That is
deliberate: unsetting the engine on a deployment with an enforcing store would
otherwise leave the denial in place with no way to clear it.

**What `status` will and will not claim.** The coverage line always names two
numbers — how many objects were scanned, and how many were not. They are not
complements. An object too large to stream past the engine was never judged at
all, and a bucket full of them could report zero infections while nothing had
actually been looked at. An archive that expands past the engine's limits is counted as not scanned, the same as an object too large to stream. A sweep still in progress says so and says which
numbers are stale; a first sweep that has not finished claims no coverage at
all. Signature-database age is printed, and called out when it is old, because
a clean verdict from three-month-old definitions is a weaker claim than a
fresh one. The engine's database version is reported as what it is **now** —
a verdict is kept for as long as an object's bytes do not change, so a store
that has been quiet for months can show full coverage made up entirely of older
judgements. `status` prints how many verdicts this sweep actually reached and
how many it carried forward, so the two are never confused.

**Enabled is not enforcing.** With scanning on but enforcement off, infected
objects are recorded and still readable. `carlos store status` says which of
the two you have.

The operator side is six environment variables on the console. Setting `CARLOS_CLAMD_ADDR` wires an engine. It does not switch scanning on. The switch is `carlos system antivirus enable`.

| variable | default | meaning |
| --- | --- | --- |
| `CARLOS_CLAMD_ADDR` | unset | where to reach `clamd`: `host:port`, or a socket path beginning `/`. Unset means no scanning at all. A [scanner host](https://github.com/carlosframework/platform/tree/main/infra/modules/scanner-host) module output gives you this value. |
| `CARLOS_SCAN_TAG_KEY` | unset | required once an address is set, and the console refuses to boot without it. It signs every verdict, so keep it: without it, stored verdicts cannot be verified. |
| `CARLOS_CLAMD_MAX_BYTES` | 25 MiB | objects larger than this are recorded as skipped without being fetched. Set it equal to `clamd`'s own `StreamMaxLength`. |
| `CARLOS_CLAMD_MAX_SIG_AGE` | 168h | how old the signature database may get before `scan status` warns |
| `CARLOS_STORE_SCAN_BUDGET` | 60s | how much scanning one app gets per hourly tick |
| `CARLOS_STORE_SCAN_INTERVAL` | 24h | the floor before a *completed* sweep is run again. A sweep still in progress ignores it. That is how a bucket bigger than one budget ever finishes. |

`CARLOS_CLAMD_SOCKET` is still accepted as another name for `CARLOS_CLAMD_ADDR`. `CARLOS_STORE_SCANNER=clamav` is deprecated: it still wires the default socket `/run/clamav/clamd.ctl` and seeds the switch once, and the console logs a warning on every boot while it is set. `CARLOS_SCAN_TAG_KEY_PREVIOUS` is optional and holds the old key while you rotate.

The budget arithmetic is worth stating rather than discovering. An hourly tick
at 60s is 24 minutes of scanning per app per day; at a few hundred objects a
minute over `clamd`'s INSTREAM, a million-object bucket takes months, not days.
The default is honest for small and medium stores. A deployment with large ones
raises the budget or shortens the tick, and `scan status` says when a sweep has
spanned more than one tick rather than implying its numbers are current.

Setting `CARLOS_CLAMD_ADDR` without `CARLOS_STORE_BACKEND` is refused at boot. A scanner with no object stores to scan is a misconfiguration, and one loud failure beats a pass that silently finds nothing forever.

Wiring an engine is not the same as switching scanning on. The deployment-wide
switch is `carlos system antivirus` — see [carlos system](#carlos-system).

##### Request one object

`carlos store scan request` opts a store into scanning. To request a scan for one uploaded object, your app calls the scan API with an app-scoped `service` credential. The account owner creates that credential:

```sh
carlos services create --account example --app hello --role service upload-scanner
```

##### Requesting a scan

Send the credential's bearer token with both requests:

```http
POST /api/cli/apps/{account}/{app}/store/scan/object
{"key":"uploads/report.pdf"}
```

```http
GET /api/cli/apps/{account}/{app}/store/scan/object?key=uploads/report.pdf&wait=30s
```

A separate worker checks for requests every 30 seconds, with a work limit per app. Busy queues can take longer. `carlos store scan status` reports bucket-sweep coverage; use the object endpoint for this upload's result. See [Receiving scan results](/docs/scan-callbacks).

##### Before scanning

The API scans the app's default store. It has no environment-store selector. The store must be provisioned, scanning must be enabled for the deployment, and a member's plaintext request must have been granted by an operator.

##### Callback keys

Polling works without callback keys. For callbacks, set `CARLOS_SCAN_WEBHOOK_KEY` to a newly generated 32-byte secret encoded as hex. The per-app callback secret delivered to your app is also hex-encoded; decode it before verifying signatures.

An operator replaces one app's callback secret with:

```sh
carlos store scan rotate-webhook-key --app hello
```

This changes only `hello`. A scan grant can also deliver a callback secret. Delivering changed config restarts affected apps.

### carlos media

Convert an object from a terminal and follow the job. Apps call the same API with a Service token. See the Media conversion page.

#### carlos media convert

```sh
carlos media convert uploads/a1b2.mov --app shop --wait
```

Starts converting one object, or shows the existing job when that object was already sent with the same preset and class. `--preset` is `video-720p` (the default) or `audio-aac`, and `--class` is `short` or `long`. With no class, the source's size picks it. With --wait it follows the job until it is done or failed.

#### carlos media status

```sh
carlos media status 5e0b7a9c1d3f5b7d9e1a3c5e7f9b1d03 --app shop
```

Shows a conversion's state, its output files once it is done, and why it failed if it did.

### carlos relay

A STUN and TURN relay the platform runs for your app's WebRTC calls, so a
browser can find its public address and, when two networks cannot reach
each other directly, relay through the deployment instead of a third party.

```sh
carlos relay enable --app meet
carlos relay status --app meet
```

`enable` turns it on for one app and delivers `CARLOS_RELAY` to the app's
config: a base64-wrapped JSON list of regions, each with its ICE server URLs,
a key and a username suffix. The app mints a TURN credential per call from
the key (see the relay design spec, §2). `status` shows what was issued,
which routes have picked it up, and the health of each region's relay,
none of which needs box access. `disable` removes it; every allocation the
app holds ends on the relays' next authority read, within a minute.
`adopted --host <route>` is how a member tells the platform that a
TCP-address route it restarted by hand now runs the new key — `status` names
the routes waiting on that, since they are the one shape this platform
cannot restart for you. `rotate --region <r>` is the operator's verb after
staging a new master; `keygen` prints one. After a rotation, `status` names
any master that is retiring and the time it may be dropped, box by box, since
a region is done with a key only once every relay there has stopped loading
it. `serve` is the unit's entry point and not a thing to run by hand.

`keygen` prints one line — a key id, a key, and `-` for "no retirement date"
— for a region's master key. Stage that line in `/etc/carlos/relay-masters`
on the region's boxes, mode 0640, root-owned, group `carlos`. The console
needs the same key in a different shape: set its
`CARLOS_RELAY_MASTERS_<REGION>` secret to `<kid>:<key>[,<kid>:<key>]`, the
list form being what a rotation needs while two masters are live. The region
name is uppercased with hyphens as underscores, since variable names refuse
hyphens. The key is printed once and stored nowhere by this command. Adding
a master to that secret issues nothing on its own — `rotate` is what moves
the region onto it, and it refuses until every live relay there reports the
new key id, so a rotation cannot mint credentials nothing can verify.

Know what that console copy exposes before you stage it. The console holds
every region's master as sealed config so it can derive an app's keys.
Sealed config is decryptable on every host, so a compromised host can read
every region's master and, with a master, mint credentials for any app in
that region, present and future, until the operator rotates. Per-region
masters mean a relay box holds only its own region's, and rotating one
region recovers that region.

Four console variables turn the relay on for a deployment.
`CARLOS_RELAY_REGIONS` is a comma-separated list of the regions that run
one, in the order an app hands them to the browser; unset means this
deployment has no relay, and `enable` refuses with a sentence naming the
variable. `CARLOS_RELAY_OPERATORS` is the addresses allowed to run
`rotate`. `CARLOS_RELAY_MASTERS_<REGION>` carries the masters themselves as
`<kid>:<key>[,<kid>:<key>]`, the region uppercased with hyphens as
underscores. `CARLOS_PLATFORM_DOMAIN` is the domain under which
`relay.<region>.` resolves; unset, it defaults to the apps domain with its
first label dropped, which is an inference to verify against your own DNS
rather than assume. The rest is infrastructure: the `A` record for
`relay.<region>.<domain>` and the security group's `relay = true` are staged
in the deployment's Terraform, region by region. Arm platform boxes only —
a fleet box is the customer's own hardware, and a master staged there mints
credentials for every app in the region.

`serve` is what `carlos-relay.service` execs. The unit only starts on a box
that has a masters file, so a box with no key never listens; a box with one
answers STUN to anyone and TURN to credentials an enabled app minted. It
reads its configuration from `/etc/carlos/host.env`:
`CARLOS_RELAY_PUBLIC_IP` (the address it advertises, when IMDS cannot say),
`CARLOS_RELAY_DENY_CIDRS` (peer ranges it refuses, on top of the private
ones it always refuses), `CARLOS_AWS_REGION`, `CARLOS_RELAY_MASTERS_PATH`,
and the `CARLOS_RELAY_LIMIT_*` family.

### carlos inference

The inference gateway lets your apps call language models without a model
provider key of their own. One platform box per deployment runs it as
`carlos-inference.service`, with the replicator
`carlos-inference-litestream.service` beside it. The inference guide
explains how apps call it.

```sh
carlos inference enable -app shop
carlos inference status -app shop
carlos inference models
carlos inference disable -app shop
```

`enable` gives an app a key for the gateway. The key is added to the app's
config as `CARLOS_INFERENCE`. Each route picks it up when the platform
restarts it with the new config. A hibernating route gets it when it wakes.
`status -app` shows which routes are running with the current key. `status`
shows the account's inference currency, balance, open grants, and credits
the gateway has not applied. `models` lists the models the account can
call, their prices per million tokens in that currency, and each model's
default and maximum `max_completion_tokens`. `disable` retires the key. The
gateway stops accepting it within about a minute when it can read the
bucket; if it cannot, `disable` shows how long it may take. The
[inference guide](inference.md) explains how an app calls the gateway.

`enable`, `disable`, `models`, and `status` without `-app` require you to
sign in with `carlos auth login`. App and service credentials cannot run
them. `status -app` also accepts an admin credential.

While inference is enabled for an app, you cannot rename it or move it to
another account. Disable it and wait for `status` to show it disabled.
Enabling it again gives the app a new key.

If `status` prints `bundle drifted: run disable then enable`, the app's
`CARLOS_INFERENCE` was changed outside the console, for example with
`carlos secrets set`. The console keeps only a hash of the key, so it
cannot restore the old key. Disable and enable the app to issue a new one.

**Operator commands.** These require an address on
`CARLOS_SYSTEM_OPERATORS`.

```sh
carlos inference alias set fast -vendor fast-vendor -model small-1 -input-cap 100000 -max-tokens 4096 -max-tokens-cap 16384
carlos inference price set -alias fast -currency eur -input 0.15 -output 0.60
carlos inference price set -alias fast -vendor -input 0.10 -output 0.40
carlos inference credit -account k3x9a -amount 25 -note "first top-up"
```

`alias set` defines the model name apps can request and the vendor's model
behind it. A reasoning model also needs `-reasoning`, `-efforts`, and
`-reasoning-in-cap`. The last flag confirms that the vendor counts
reasoning tokens inside `max_completion_tokens`. `price set` sets what an
alias costs per million tokens in one currency. With `-vendor`, it records
what the vendor charges you, in usd. An alias without a price in an
account's currency is hidden from that account.

`credit` adds an entry to an account's balance. A negative amount corrects
an earlier entry. The first credit fixes the account's inference currency,
which cannot change afterwards. By default, it uses the account's billing
currency; `-currency` sets a different one. `credit` waits up to two
minutes for the gateway to apply the entry and prints the new balance. If
it prints `pending`, the credit is saved and the gateway will apply it
later. To check again, run `carlos inference credit wait <id>` with the id
printed on the first line of the original `credit` command.

**After a console restore or move.** Run
`carlos inference authority recover` after every restore of `console.db`
and every console move. This step is required. If the console finds a newer
list in the bucket than its database knows about, it publishes nothing,
refuses `enable` and new credits, and `status` prints
`console behind the bucket: run carlos inference authority recover`. The
gateway keeps serving the last published list for at most an hour, then
stops. Run `recover` even if the console does not look behind: an older
replayed list can hide a restore.

Without `-confirm`, `recover` shows its plan and changes nothing. The plan
lists the app keys it will retire, the credits and account currencies it
will import from the signed list in the bucket, and the aliases and prices
it will sign as they stand. With `-confirm`, it retires every app key,
imports those entries, and publishes. No key from before the restore will
work again. Tell each listed app's owner to run
`carlos inference enable -app <app>`. `recover` refuses without changing
anything if an account's currency or a credit differs between the console
and the signed list.

```sh
carlos inference restore confirm
carlos inference restore confirm -accept 3f9a0c1d2e4b5a69
```

The two units run `serve` and `replicate`; you do not type those commands.
The command you run is `restore confirm`, as root on the gateway box. The
gateway starts with its database pending and serves nothing until you
confirm it. This applies after the first start, any restore and any move.

With no flag, the command prints the database facts beside the newest
heartbeats and the credits in the signed authority object. It then prints
the exact command to confirm the database. Use the printed fingerprint with
`-accept` to confirm the facts you checked.

On first start, the replica is empty, so the gateway creates an empty
database. It is pending like any other database; confirm it once.

**Restoring the database.** Use these steps for every restore, including a
rollback on the same box or recovery after a loss:

1. Stop both units with one command:
   `systemctl stop carlos-inference carlos-inference-litestream`. The
   gateway stops first and commits its final settlements. The replicator
   then waits for the replica to hold the final write.
2. Run `systemctl show -p Result --value carlos-inference-litestream`. It
   must print `success`. If it prints anything else, delete nothing. Start
   both units, fix the box's access to the deployment bucket, then return to
   step 1.
3. In `/var/lib/carlos-inference`, remove `inference.db`,
   `inference.db-wal`, `inference.db-shm` and `inference.db.home`, then
   start both units. The gateway restores the database from the replica.
4. Run `carlos inference restore confirm`, check the facts, then run it
   again with `-accept`.

Removing `inference.db.home` marks the restored file as unconfirmed. If you
put a copy in place by hand and keep that file, the gateway still detects
the change, unless the copy was taken within 10 seconds before an unclean
stop.

**Moving the gateway to another box.**

1. On the old box, take steps 1 and 2 above.
2. On the old box, remove the database files as in step 3 and remove
   `/etc/carlos-inference/vendor-key`. Remove both: the key alone does not
   stop a second gateway from replicating.
3. On the new box, stage the vendor key at
   `/etc/carlos-inference/vendor-key` with mode 0640 and owner
   `root:carlos-inference`. Then start both units. The gateway finds no
   database and restores it from the replica.
4. On the new box, run `carlos inference restore confirm`, check the facts,
   then run it again with `-accept`.
5. On the new box, add the registry route row that lets the edge reach the
   gateway at `inference.<domain>`: address `127.0.0.1:8470`, kind
   `service`, unit `carlos-inference.service`, hibernation off. Check that
   the row is there before you move the `A` record.
6. Set the console's `CONSOLE_INFERENCE_BOX` to the new box's label shown in
   the printout, then move the `A` record for `inference.<domain>` to the
   new box.

Open grants move with the database. Task tokens keep working once the `A`
record has moved.

**A box with `CARLOS_DEPLOYMENT_DIR`.** The gateway needs a deployment
bucket, so it does not run on a directory store.

**Dev only: a fake model provider.** To run the gateway on a dev box
without a real provider key, start the fake provider on a loopback address:

```sh
carlos inference fake-vendor -listen 127.0.0.1:9911
```

It answers every chat completion with the same short reply and its token
usage, and never calls a real provider. Name it in the vendor key file
with a plain `http://` URL, which the gateway accepts only for a loopback
address:

```json
{"v": 1, "vendors": {"fake": {"base_url": "http://127.0.0.1:9911/v1", "key": "dev", "caps": {}}}}
```

Then point an alias at it with `-vendor fake`. The command refuses any
address that is not a loopback IP, such as `0.0.0.0` or a hostname. Do not
run it on a production box.

To test an agent that uses tools, give the command a file of scripts:

```sh
carlos inference fake-vendor -listen 127.0.0.1:9911 -script scripts.json
```

```json
{"scripts": [
  {"name": "edit-one-file", "replies": [
    {"tool_calls": [{"id": "call_1", "name": "edit",
                     "arguments": {"path": "greet.txt", "edits": [{"oldText": "teh", "newText": "the"}]}}],
     "usage": {"prompt_tokens": 1200, "cached_tokens": 1000, "completion_tokens": 30, "reasoning_tokens": 10}},
    {"tool_calls": [{"id": "call_2", "name": "bash", "arguments": {"command": "cat greet.txt"}}]},
    {"text": "Fixed the typo in greet.txt."}]},
  {"name": "busy", "replies": [{"status": 429, "body": {"error": {"message": "Slow down."}}}]},
  {"name": "cut-off", "replies": [{"text": "This reply stops here.", "fail_after": 1}]},
  {"name": "silent", "replies": [{"text": "Sorry for the wait.", "first_byte_delay": "90s"}]}
]}
```

A request uses a script when its first user message contains the script's
name in a marker, such as `[fake-script:edit-one-file]`. Without a marker,
or with a name the file does not have, it gets the usual short reply.

The first request gets the script's first reply. Once the results of that
reply's tool calls come back, the next request gets the second reply, and so
on. A new user message starts the script again. The fake provider keeps no
state: a retried request gets the same reply, and tasks running at the same
time do not affect each other.

A reply has one of these:

- `text`: the answer. It ends the script.
- `tool_calls`: one or more calls, each with an `id` that is unique in the
  script, a `name`, and `arguments` as a JSON object.
- `status`: an HTTP refusal from 400 to 599, with an optional JSON `body`. It
  ends the script.

A reply can also have:

- `reasoning`: reasoning text sent before the answer or the calls.
- `usage`: the token counts to report. Without it, the reply reports the
  usual ones. `"no_usage": true` reports none.
- `first_byte_delay`: how long to wait before answering, such as `90s`.
- `chunk_delay`: how long to wait between chunks. Text, reasoning and
  arguments are sent in chunks of up to 16 characters, and in at least two.
- `fail_after`: drop the connection after this many chunks. It ends the
  script.

For a request that does not stream, the fake writes one JSON body.
`chunk_delay` does not apply, and `fail_after` writes only that many bytes
of it before dropping the connection.

The command checks the file when it starts, and stops with the reason if
anything in it is wrong. To change a script, restart the command.

### carlos email

Tenant email sending. `carlos email enable` is the whole path in one
command: it declares the From address the app sends as, ensures a sending
domain, waits for SES to verify it, and delivers SMTP credentials to the app
as env vars under a prefix — `CARLOS_SMTP` unless `--env-prefix` names
another.

```sh
carlos email enable --app hello
carlos email test --app hello --to you@example.com
```

The prefix must end in `_SMTP`, because email submission reads
`<NAME>_MAIL_FROM` and takes the name from it. Once email is enabled the prefix
is fixed. To change it, remove the app's email and enable it again:

```sh
carlos email undeclare --app hello
carlos email enable --app hello --env-prefix HELLO_SMTP
```

`undeclare` takes the mail variables out of the app's config and out of every
team environment's, and deletes the credentials they held. The app can't send
until you enable email again, and instances pick up the new variables when they
restart. The app keeps its sending domains, so `enable` doesn't have to verify
them again. If sending was paused, it stays paused. `undeclare` refuses while
email submission is on, or while the app has standalone credentials or
instances with their own senders, and says what to remove first. If it stops
part-way, run it again.

On a custom domain, `enable` prints the DNS records to publish and then
keeps polling until SES confirms them, giving up after ten minutes unless
`--timeout` says otherwise; a wait that gives up exits non-zero and names what
SES never confirmed. `carlos email domains add` is that same half on its own,
for a second domain on an app already declared.

An app enabled with neither `--from` nor `--domain` sends as `noreply@` its platform hostname (`<app>.<account>.<apps domain>`), even when a custom domain is attached. To send from the custom domain, name it: `carlos email enable --app hello --from noreply@www.example.com`. The platform signs and sends each message but never changes its body, so the links inside are the ones your app wrote. [Links and mail on a custom domain](#links-and-mail-on-a-custom-domain) says how to make them use your domain.

A sending domain can be claimed by exactly one CARLOS account at a time. A
claim that is never verified lapses after seven days, and then another
account can add the domain. If the domain already has an SES identity that
CARLOS did not create for your account, `domains add` refuses it and tells
you which TXT record to publish (at `_carlos-mail.<domain>`) to prove you
control the domain. Once that record is there, add the domain again. CARLOS
sends with an identity adopted this way but never deletes it.

`carlos email domains rm --app hello example.com` is the way back out. A
domain one app holds is unavailable to everybody else until something
releases it. `rm` is that something: it stops the app sending from the domain and, when it was
the last app using it, releases the claim so another account can add and verify
the domain, and deletes the SES identity if CARLOS created it for you. It refuses while the domain is
where the app's own From address sits — move that first with `carlos email
enable --app hello --from <addr>`. A custom domain's DNS records are yours,
so `rm` prints them rather than deleting them: the DKIM CNAMEs are dead with
the identity, while the MX, SPF and DMARC records stay correct if you ever
add the domain back.

`carlos email test` sends a real message and reports what SES said about it.
It sends through a throwaway standalone credential it mints and revokes
around the send, so it never needs the delivered credential's password, and
it proves that mail leaves the building rather than that the console believes
it should. The message is `multipart/alternative`, a plain-text part and an
HTML part, which is the shape most app mail takes. Your app can send any MIME
message it builds over the delivered SMTP credential: plain text, HTML,
multipart, attachments. Nothing on the platform side reads or rewrites the
body.

`status` shows every domain's per-region verification state, the day's count
against the cap, and whether sending is paused.

`events` is what happened to each message: delivered, bounced, complained
about or delayed, newest first, with what the receiving server said — the
line that tells you whether a bounce was a mistyped address or a full
mailbox. `--message` narrows it to one message by the id SES gave it when it
was sent, `--to` to one recipient, and `--since` to a window. Events are kept
for 30 days. Where SES names the credential that sent a message, its events
belong to that app alone, so two apps sharing a sending domain do not see
each other's recipients; where it does not, they go to every app on the
domain, as the day's counts always have.

```sh
carlos email events --app hello --since 24h
carlos email events --app hello --to guest@example.com
```

`events push` tells the app itself. Give it a path and the console POSTs each
delivery, bounce, complaint, rejection and delay SES attributes to the app, as
JSON, to that path on the app's own platform host
(`https://<app>.<account>.<apps domain><path>`), retrying on a widening
schedule for about a day when the app does not answer 2xx. Redirects are not
followed. Only events SES attributed to the app's own sending credential are
sent, so an app is never handed another app's recipients. An app behind
`carlos gate` cannot receive them.

```sh
carlos email events push --app hello --path /mail/events
carlos restart --app hello
carlos email events push --app hello
```

Turning it on delivers `CARLOS_MAIL_EVENTS_KEY` into the app's config — an
Ed25519 public key, standard base64 — which the app reads after a restart.
Every delivery carries a `Carlos-Signature: t=<unix seconds>,ed25519=<base64>`
header over the bytes `carlos-mail-event`, a newline, the `t` value, a newline,
and the request body exactly as received. An app should refuse a signature
that does not verify, a `t` more than five minutes from its own clock, and a
body whose `account` and `app` do not name the host the request arrived on —
`<app>.<account>.` — since the key is the deployment's, not the app's. The
body's `id` is the same on every retry of one event. Bare, `events push` shows
where events go and how delivery has been going; `--off` stops it and takes the
key back out. While an app is in the trash, what was queued for it is given
up on and new events are dropped, not held for a restore. An app that accepts
nothing for a day — every attempt answered with anything but 2xx — has its push
suspended: what is waiting is given up on, nothing new is queued, and `events
push` says so. Running `events push --path` again turns it back on.

`credentials create` mints a standalone SMTP credential for something not running on CARLOS — a laptop, a
cron box — printed once on that command's output and nowhere else. `rotate`
mints a fresh delivered credential and leaves the old one live until you run
it again with `--finish`. `pause` and `resume` are operator verbs. None of it
has a direct-bucket form; all of it wants a logged-in console.

`submission on --app <a>` switches an app to sending through the box: its
instances post each message to their own control socket, the box's mailer
sends it, and no instance holds an SMTP credential. Each bundle gets one
variable instead, `<P>_MAIL_FROM` (the prefix with its `_SMTP` cut off, so
`CARLOS_MAIL_FROM` by default), which the app's mail library reads. The
switch refuses until every instance runs a build shipped with
`--mail submit` (`carlos ship`, `carlos deploy` and `carlos canary` all take
it), every channel they follow heads one, every box hosting the
app has its mailer armed, and the deployment counts sends through SES
events; each refusal says what to do. A route with no instance record can't
send mail once it is on, and its app refuses to start, so check
`carlos instances --app <a>` first. While it is on, promoting, rolling back
or pinning a build without `--mail submit` is refused. The app-level SMTP
user goes a week after its key stops being used. `submission off` delivers
the SMTP credential again. Both restart the app's instances.

#### carlos email instance

`carlos email instance create --app <a> --host <h>` gives one instance of an app its own email sender, with its own daily cap, pause and counts. `--address` grants it addresses as it is created. `status` shows the instance's sender and today's counts, and `rm` removes it, revoking every address. An instance can't be deleted while it has a sender. The app must send through the platform's mailer first (`carlos email submission on`). A backend can run these with a `mail` service credential.

#### carlos email addresses

`carlos email addresses add --app <a> --host <h> <address>` lets one instance send as one exact address on a domain the app sends from, and `rm` stops it. Each address belongs to one instance. The domain must be the app's alone: an address can't be given out on a domain another app shares, and another app can't add the domain while addresses use it.

#### carlos email per-instance

`carlos email per-instance on --app <a>` makes every instance of the app send only as its own sender: as the addresses granted to it, within its own cap. An instance with no sender can't send at all. It needs the app's old SMTP credential retired first, about a week after `carlos email submission on`. `off` is refused while any instance sender exists.

`--host <h>` on `carlos email pause` and `resume` pauses, resumes or changes the cap of that one instance's sender, leaving the rest of the app alone.

```sh
carlos email instance create --app shop --host a.shop.example --address paul@shop.example
carlos email addresses add --app shop --host a.shop.example sales@shop.example
carlos email per-instance on --app shop
```

#### carlos email cap

`carlos email cap --app <a> --to <n> --account-id <sqid>` sets how many emails an app can send in a UTC day. It is a deployment-operator command. The account's own daily limit still applies.

```sh
carlos email cap --app shop --to 5000 --account-id bac
```

When the new limit is higher, the account's owners get an email with the old and new limits. Add `--no-notify` to skip it. If a platform runs the account, the platform's owners get the email instead.

A limit you set this way stays put: it stops following the account's plan. `--host <h>` sets the limit of one instance's own sender instead.

### carlos push

Apps send Apple push notifications through the platform. The platform holds the Apple signing key, and an app's instances never do. An instance posts each notification to its own box, and the box sends it to Apple and reports the result.

```sh
carlos push status --app shop
carlos push pause --app shop
carlos push resume --app shop
```

`status` shows whether the app's push notifications are on or paused, and which boxes hosting the app are set up to send them. A box that is not set up refuses every notification until an operator sets it up.

`pause` tells the app's instances to stop sending after they read the pause record, and `resume` tells them to start again. A box that cannot read the pause keeps sending until it can. An operator can also stop push directly on one box by disarming push on that box. Both are for platform operators. While an app is paused, its instances are told to try again later.

The platform operator who holds the key decides which Apple app identifiers an app may use. See the push setup guide.

### carlos ledger

Append-only hash-chained ledgers an app can publish. `append` adds one JSON
entry to a chain, `head` prints that chain's current head, `list` shows the
app's ledgers and what it publishes, and `publish` decides which of them are
served publicly.

```sh
carlos ledger append --app hello carbon entry.json
```

`blob` uploads files to a chain as content-addressed blobs and prints each
one's sha, so an entry can point at it. Uploads are create-only and capped at
4 MB a file, and re-uploading identical bytes does nothing.

Ledgers have no direct-bucket mode at all: every sub-verb except `verify`
goes through the console, because a contributor's machine is never given
bucket credentials. `carlos ledger verify` walks a published chain over plain
HTTPS and re-hashes every entry. It needs no credentials at all: anybody can
check a ledger you publish, including you, from a machine that has never been
logged in.

### carlos vet

Checks a shipped release against the platform contract before anyone promotes
it. The manifest has to exist and parse, and every artifact's stored bytes
have to match the sha256 and size it claims.

```sh
carlos vet --app hello --version a1b2c3d --boot
```

`--boot` goes further and runs the binary: it must accept `-socket <path>`,
serve HTTP on that socket, and answer `GET /healthz` with a 200 within ten
seconds. That is the entire app contract, and this is the cheapest place to
find out you have broken it.

### carlos update

Replaces the `carlos` binary on your workstation with the latest published
release, checking the signed checksums before it swaps anything. Where a
package manager owns the install, it prints the `brew` or `apt` command
instead of fighting it.

```sh
carlos update
```

It refuses to run as root, and refuses on a box: box binaries are rolled by
the platform, and a self-updating box would fight that machinery. `-y` skips
the confirmation, though it still wants a terminal.

### carlos skills

The platform publishes its agent skills at
`/.well-known/agent-skills/index.json`, per the [Agent Skills Discovery
draft](https://github.com/cloudflare/agent-skills-discovery-rfc). `carlos
skills` lists what is published; `carlos skills <name>` fetches one, checks
its sha256 digest against what the index claims, and prints the SKILL.md to
stdout — a mismatch means corruption or tampering, and the command refuses
to print it.

```sh
carlos skills
carlos skills getting-started > SKILL.md
```

`-index <url>` points it at another deployment's index, for a self-hosted
site or a test.

## Your deployment

The verbs for the person who owns the boxes. Some of these run against a
console like the app commands above; others open a box's registry directly
and only make sense while you are standing on it.

### carlos bootstrap

Prepares a host to be a CARLOS box: the service user, the data directories,
the systemd units. Run it once per host, as root.

```sh
carlos bootstrap
```

`--root <dir>` writes the files into a staging directory instead, creating no
users and running no systemctl, so you can read what it would do before it
does it. `--offcloud` is for a box outside EC2, where credentials come from a
staged 0600 file instead of an instance profile.

### carlos accounts

Accounts are the tenancy primitive: apps, fleets, credentials and bucket
prefixes all hang off one. `create` mints an account and prints the sqid
every object underneath it is keyed by.

```sh
carlos accounts create --name acme --owner someone@example.com
```

`--owner` is the path for a box or a CI job, where there is no browser to log
in with. It needs no identity of its own and takes precedence over any
logged-in one.

`carlos accounts migrate` is switched off. If you still have files from before
accounts existed, ask at https://amadan.net/carlos/platform.

### carlos accounts plan

Shows or changes an account's plan. It is a deployment-operator command, and it only works where the console has a plan catalog (see [Plans](plans)).

```sh
carlos accounts plan --account bac
carlos accounts plan --account bac --set personal --pack apps=2 --reason "needs more apps"
carlos accounts plan --account bac --set free --sponsored limits.json --reason "existing account, sponsored"
```

Without `--set` it prints the plan, who set it and why, and every limit the account has. With `--set` it changes the plan and prints the result. `--reason` is required for a change. `--pack` can be repeated. `--sponsored` names a JSON file of limits; each one replaces the plan's limit where it is more generous.

When a change raises a limit, the account's owners get an email listing what went up. Add `--no-notify` to skip it.

### carlos accounts find

Finds someone's accounts by the email address they sign in with. For each account it prints the name, sqid, their role, the plan and the apps. It is a deployment-operator command.

```sh
carlos accounts find ann@example.com
```

### carlos accounts platform

Shows an account’s platform grant, or changes it. A platform account can create customer accounts and deploy into them for its own customers. It is a deployment-operator command.

```sh
carlos accounts platform --account bcd
carlos accounts platform --account bcd --grant --max-customers 50 --plans free,personal --default-plan free --reason "agreed by email"
carlos accounts platform --account bcd --revoke --reason "contract ended"
```

Turning platform access off stops the platform’s credentials at once. Its customers’ sites keep serving.

#### A customer create that stays pending

When a platform creates a customer account, the console first records a promise for the account. The promise holds the customer’s ref and a place in `--max-customers`. The console then writes the account to the deployment bucket and records it in the database. If the bucket and database disagree, the console stops the create and keeps the promise. Nothing else is written until an operator repairs the mismatch.

While a promise is held, the console logs this line at most once every 5 minutes, when the platform makes a request:

```text
console: platform <platform>: pending customer create <mint id> held for account <id>: <reason>; repair the bucket or console
```

Only that platform’s create requests are affected. It can still list customers, update them and use its credentials. A create for the held ref fails. If the reason is `is in this console with no manifest in the bucket`, every create on that platform fails because the bucket gives each new create the same id. The promise counts towards `--max-customers` until it is repaired.

Read the promise and account from the console’s database first:

```text
SELECT mint_id, platform, ref, name FROM platform_pending_mints WHERE mint_id = '<mint id>';
SELECT id, sqid, name, created_at, platform, platform_ref, platform_mint, deleted_at FROM accounts WHERE id = <id>;
```

The account’s manifest is `accounts/<sqid>/account.json` in the deployment bucket.

**The account has no manifest, or the create’s manifest is at its id.** The reason is `is in this console with no manifest in the bucket` or `is another account in this console`. Check that the manifest is missing, or that its `platform_mint` is the mint id and the account row’s `platform_mint` is not the mint id. Then restore the account’s manifest. Write `accounts/<sqid>/account.json` from the row: `id`, `sqid`, `name` and `created_at` as an RFC 3339 UTC time. Add `platform`, `platform_ref` and `platform_mint` when the row has them. Add `deleted_at` as an RFC 3339 UTC time when the row’s value is not 0.

If the row has no `platform`, also add `owner`, using the account’s first owner from the console’s memberships table. Find it with this query:

```text
SELECT address FROM memberships WHERE account_id = <id> AND role = 'owner' ORDER BY added_at, address LIMIT 1;
```

If the query returns no address, stop and escalate. Do not write the manifest. A rebuilt console would give the account no owner. For an account with a `platform`, leave `owner` out. It has no owner until someone claims it.

This replaces the create’s manifest if one is present. After the repair, the console retries the create when the platform next requests it, with a delay of up to 5 minutes, and creates the customer with a new id.

**Another live customer holds the ref.** The reason starts with `holds ref` or `would take ref`. Check which account holds it:

```text
SELECT id, sqid, name, platform_mint FROM accounts WHERE platform = '<platform>' AND platform_ref = '<ref>' AND deleted_at = 0;
```

If it is the customer the platform intended, the promise is stale. Search the bucket’s account manifests for `"platform_mint":"<mint id>"`. If one has that value, add `deleted_at` with the current UTC time. Do not delete the manifest: an account id is never given out twice. Then remove the promise:

```text
DELETE FROM platform_pending_mints WHERE mint_id = '<mint id>';
```

After the repair, the console retries the create on a platform request, with a delay of up to 5 minutes; once it succeeds, the log line stops and `carlos platform customers list --platform <platform>` shows the expected count.

### carlos accounts subdomain

Assigns a readable name to an account's app addresses, so `shop.bdq.oncarlos.com` also works as `shop.harbour.oncarlos.com`. Only platform operators can use it.

```sh
carlos accounts subdomain set --account bdq harbour
carlos accounts subdomain show --account bdq
carlos accounts subdomain remove --account bdq
carlos accounts subdomain inventory
```

The `set` command gives the account the subdomain, then checks for up to two minutes that addresses under it work over HTTPS. The `remove` command takes it away, and refuses while the account still has hosts attached under the name, listing them. The `show` command prints the subdomain and any hosts under it that belong to other accounts. The `inventory` command lists labels under the apps domain that are neither an account sqid nor an assigned subdomain, with the hosts under each.

### carlos billing

Lists the billing problems the console could not settle on its own, and closes one once you have dealt with it in the Stripe Dashboard. It is a deployment-operator command, and it only works where the console has billing turned on (see [Plans](plans#billing-operators)).

```sh
carlos billing problems
carlos billing problems -all
carlos billing revenue
carlos billing payments -month 2026-11
carlos billing payments -kind unmatched
carlos billing close -id 12 -note "refunded and cancelled in the dashboard"
carlos billing house -account bac -on -note "our own shop"
carlos billing house -account bac -off -note "now a customer"
```

`problems` prints one line per open problem: its number, the account, the reason, the subscription, when it opened (UTC) and what the console saw. `-all` adds closed problems. `close` needs `-note`. The console refuses to close most problems while Stripe still shows the subscription as live.

`revenue` prints what the paying accounts bring in, before tax: ARR and MRR in euros, with each currency's own total beside ARR. When a total converts another currency, it is an estimate at the ECB rates of the day it names, for example `arr  €2,425.00 a year before tax (€2,400.00 + $28.00), estimated at ecb rates of 2026-11-06`. Then it prints how many accounts pay, how many of those have a failing renewal or are cancelling, and how many accounts are paying, free, sponsored, house and ours. A figure the console can't stand behind yet, because a read from Stripe is behind or a rate is missing, says `not available yet` and why, instead of a wrong number. In test mode it says so.

`payments` lists the money Stripe has taken and paid back, newest first, up to 500 lines: when it happened (UTC), the account, the kind, the amount charged, the tax, what settled in the currency Stripe pays out in, and Stripe's fee. `-month 2026-11` keeps one month. `-kind` keeps one of `subscription`, `once-off`, `refund`, `fee` or `unmatched`, a payment from a Stripe customer the console can't match to an account.

`house` marks an account as a house account, whose checkout carries the house coupon and so pays nothing, or clears the mark. It needs `-account` (the account's sqid), exactly one of `-on` and `-off`, and `-note` saying why. The mark applies when the account starts a checkout, and does not change a subscription it already has. It works only against a console. See [Plans](plans#house-accounts).

### carlos fleets

A fleet is a group of remote boxes an account owns, dialing in to this
console over a channel named `<fleet>/<label>`. Create one against the
customer's own data bucket, then register each box.

```sh
carlos fleets create --bucket acme-data acme
carlos fleets add-box acme pi-1
```

The box's bearer token prints exactly once, at `add-box`. The console keeps
only its hash, so losing that output means `rotate-token`; a second `add-box`
will only refuse the label. Put it straight into the box's credential store.

Rotation is not revocation. A fresh token refuses the box's next dial-in with
the old one, but it does not evict a channel the box is already holding. If a
credential may be compromised, `detach-box` is the command that actually
stops it. A box that has ever run an instance is detached only after its
instances have moved and its machine is terminated, as the next section says.

On a fleet with two or more boxes, the console picks the box each instance
runs on. To take a box out, drain it, terminate its machine, then detach it:

```sh
carlos fleets drain acme pi-1
# once its instances have moved, terminate the machine
carlos fleets detach-box --terminated acme pi-1
```

`drain` moves every instance assigned to the box to the fleet's other boxes
and gives the box no new ones. If any instance has nowhere to go, nothing
changes and the command names the affected apps. This happens when no other box
is ready for it, when the platform does not manage its process, or when the
console has not placed it on a box yet. The box keeps its access while its
instances leave, so it can stop them and upload their final writes.

`--terminated` tells the console that the box's machine is gone. The console
cannot check for itself that a box has uploaded everything, so it detaches a
box that has run instances only with this flag. Without it the command refuses
and says to drain first. Drain before you terminate the machine: writes the
box never uploaded are lost with it. A box that has gone silent is detached the
same way once you know its machine is gone. Its instances move to other boxes
on their own. A box that has never run an instance detaches at once, without
the flag. On the fleet page, tick Machine terminated before you press Detach.

In `carlos fleets ls`, a draining box shows `draining` in STATUS. LABELS
PAUSED reads `yes` while a box of the fleet runs a release too old for the
console to move instances between boxes. The console stops moving them and
logs an alert until that box is updated. It reads `unknown` when the console
could not read every box's report, and `-` otherwise.

An app on a fleet cannot hold a secret until the fleet has its own secrets key. The key is a pair. The private half stays on your fleet's boxes and the platform never sees it. The public half goes to the console, which seals every secret and credential for the fleet's apps to it.

Make the pair with `carlos secrets genkey`. Put the private half in `/etc/carlos/host.env` on every box as `CARLOS_SECRETS_KEY`, then restart the agent with `systemctl restart carlos-edge`. Register the public half with `carlos fleets secrets-key <name> <pubkey>`. Only an account owner can do that.

Register it with `carlos fleets secrets-key home <pubkey>`, or pass `--file` with a file that holds a `CARLOS_SECRETS_PUBKEY=` line or the bare key. The command prints the key's fingerprint.

A key belongs to one fleet only, and it cannot be the platform's own. Registering the same key on the same fleet again changes nothing.

If apps on the fleet already hold sealed values, the command lists them. They were sealed to another key, so the fleet's boxes cannot open them. Set each secret again with `carlos secrets set`, and run `carlos store rotate` or `carlos email rotate` for a credential the console minted. The STALE column of `carlos fleets ls` counts what is left.

To check that a box holds the registered key, run `carlos secrets fingerprint` on the box. Its answer should start with the characters in the SECRETS KEY column of `carlos fleets ls`, which shows the first 12 after `sha256:`.

You can replace a fleet's key only while none of its apps holds a sealed value. Unset those apps' secrets, register the new key, set the secrets again and rotate the credentials the console minted. If a key may have leaked, take the box off the fleet first. A box that has never run an instance can be detached at once with `carlos fleets detach-box <fleet> <label>`. Otherwise drain it with `carlos fleets drain <fleet> <label>`, terminate its machine once its instances have moved, then detach it with `carlos fleets detach-box --terminated <fleet> <label>`. Rotate the credentials after detaching. The drain needs the box's current token: rotating first would cut the box off before it sees its instances leave. A detached box stops reading the platform's store.

#### Instances with no saved copy

While an instance runs, the platform keeps a saved copy of its database in storage. An instance that is tied to a box, or moved to another one, needs that copy to start there. Without it the instance stays stopped. The platform never starts it with an empty database instead, because it can't tell whether the app had data.

These commands look for instances with no known saved copy before they change anything:

- `carlos instances label`
- `carlos fleets drain` and `carlos fleets detach-box`
- `carlos fleets maintenance start` and `carlos fleets maintenance end`
- `carlos fleets add-box`
- `carlos fleets boxes add` and `carlos fleets boxes remove`

If there are any, the command lists them and asks before it goes on. If you say yes, they may stay stopped afterwards.

A copy made in the last hour may not be known yet, and a box on an older release can't report its copies. If you say no, nothing changes, and you can try again later.

In a script, name every one of them:

```sh
carlos fleets drain --accept-no-saved-copy a.example.com,b.example.com acme pi-1
```

If you leave one out, the command names it and changes nothing.

Removing a managed box can also stop because the last changes of some instances may be on that box alone. Run `carlos fleets boxes remove` again to check. If some still aren't saved, the command lists the instances and asks. If you say yes, the machine is destroyed and those changes are lost. In a script, name them with `--accept-lost-changes`.

### carlos fleets maintenance start

Takes one box out of service so you can resize, patch or reboot its machine, then put the same box back. Unlike `drain`, the box stays in the fleet: it keeps its label and token, and nothing has to be added again.

```sh
carlos fleets maintenance start acme pi-1
# once it says the box is empty, stop, resize or reboot the machine
carlos fleets maintenance end acme pi-1
```

`start` moves the box's instances to the fleet's other boxes, as `drain` does. If any instance has nowhere to go, nothing changes and the command names the apps.

Apps that run several copies (`--copies 2` or more) keep their other copies where they are. The copy on this box stops, and no new copy starts elsewhere, so the app runs one copy short until the box is back. A copy stops only while every other copy of its app is serving, so an app is never down more than one copy, and never loses its last. A copy stops the way it does on a restart, so a worker gets its usual time to finish.

The command follows the box until it is empty, then says you can stop the machine. Ctrl-C stops only the following. `carlos fleets show` shows the box as `maintenance` with what is left. One box of a fleet can be in maintenance at a time. Maintenance is for fleets whose boxes you run yourself; it is refused on a managed fleet.

Stop, resize or reboot the machine with a graceful shutdown: `sudo shutdown` on the machine, or a normal stop or reboot from your cloud provider. Never force a stop or cut the power. The shutdown is what gives each instance that moved off the box time to save its data and hand over.

Set any update hold on the box before you stop its machine: the console refuses a hold for a box that is not reporting. A hold the box already has stays in force while it is in maintenance.

### carlos fleets maintenance end

Puts a box back in service once its machine reports again. It is refused until the box reports a release that can take instances. The instances `start` moved go back to the box; one that cannot run there now stays where it is. Each app that ran one copy short starts its copy again, on this box or on another box with room. If the console is interrupted, it finishes within 5 minutes; `carlos fleets show` shows the box as `maintenance: ending` until then.

Both `start` and `end` are safe to run again, for example after a closed terminal. The console's audit log records each one.

<!-- COPY: managed fleet command documentation awaits controller review. -->
### carlos fleets create

If managed fleets are enabled, preview your fleet request and follow its progress:

```sh
carlos fleets create --managed --region eu-west-1 --size large --boxes 3 production
```

Before submitting your request, the CLI prints the region, size, instance type
and box count. If the settings change before the console accepts your request,
it also prints the accepted plan. Repeat the same request while the operation
is in progress to follow that operation.

Where managed boxes are sold, an owner pays for them on the account's Billing page first. A box counts as in use from the moment you ask for it until its machine is gone. If every box you pay for is in use, the command says so and creates nothing.

### carlos fleets boxes add

Add boxes in the region and size you chose when creating the fleet:

```sh
carlos fleets boxes add --boxes 1 production
```

New boxes use the current settings for that size. If the operator has removed
the region or size, you cannot add boxes. Operations already in progress keep
their accepted plans.

### carlos fleets boxes remove

Remove one box from a managed fleet. Its instances move to the fleet's other boxes, the console waits up to 15 minutes for them to stop, then terminates the machine and detaches the box. The fleet's bucket is kept. If an instance has nowhere to go, nothing changes and the apps are named. If instances still run after 15 minutes, the removal stops without terminating anything and carlos fleets show says why; run the command again to wait another 15 minutes.

```sh
carlos fleets boxes remove production box-3
```

### carlos fleets remove

Remove every box of a managed fleet. The command is refused while any app is placed on the fleet. The fleet and its bucket are kept: carlos fleets boxes add brings it back on the same bucket.

```sh
carlos fleets remove production
```

### carlos fleets show

Check each box's state and reported version. For managed fleets, you also see
readiness checks and operation progress:

```sh
carlos fleets show --account shop production
```

While an operation is in progress, you see updates every two seconds. Ctrl-C
stops following; the console keeps working. Run `carlos fleets show production` to follow it again.
If some boxes fail, ready boxes remain available. You see the failed box labels
and reasons, and the command exits with a failure status. With no operation in progress, it prints once.

If a box has not reported its version, you see `unknown`. Bring-your-own fleets
have no managed readiness checks. Use `--account-id` to select an exact account ID.

Where managed boxes are sold, you also see how many boxes of this size the account pays for and how many are in use.

When a box stops reporting, carlos fleets show says why: its machine is still running, stopped, terminated, or cannot be found. On a fleet with two or more boxes the console notices after about 20 minutes. On a one-box fleet it notices within about an hour, once the machine is terminated or gone. The box's instances move to the fleet's other boxes. A box whose machine cannot be found counts toward your box limit until an operator confirms it is gone. carlos fleets show keeps following while a box is being removed, and stops once only the final check that its machine is terminated is left.

<!-- COPY: linked deployments slice 1, carlos link and carlos links: drafts awaiting copy review (Task 9 copy addendum). -->
### carlos link

Publish apps from a deployment you run yourself through an account on
Carloku. Run these on the home deployment, against its own console. Only
the deployment's operator can run them.

```sh
carlos link create --to https://console.carloku.com
carlos link publish shop --name blog
carlos link status
```

`create` prints a link and a code. Open the link, sign in to Carloku and
choose the account; the command waits until you approve, then says which
account it linked to. `--name` sets the name the deployment goes by there.

`publish` prints the app's public address. `--account` names the account
here that holds the app, when more than one does. `unpublish <name>` takes
it off Carloku. `rotate` replaces the link's key. `remove` unlinks; with
`--local` it only forgets the link here, for when Carloku no longer accepts
it, and you then unlink it on the account's Fleet tab.

```text
usage: carlos link create --to <console URL> [--name <name>] | status | publish <app> [--account <account>] [--name <name>] | unpublish <name> | rotate | remove [--local]
```

### carlos links

List the deployments linked to an account, with whether each is reachable,
when it was last seen, and the apps it publishes. Run it against Carloku.

```sh
carlos links ls --account shop
```

### carlos share

Make a server running on your own computer available at a public HTTPS link through the platform. Nothing on your computer accepts public connections. The command dials out and passes each request to the one address you name.

```sh
carlos share 3000
carlos share localhost:8080 --name demo
carlos share ./run/app.sock --account shop
```

The link is the first line the command prints, so you can pass it on as is. Anyone with it can open your server until you press Ctrl-C, or for 8 hours at most. Name a port, `localhost:<port>` or the path of a socket. Other computers on your network can't be shared. `--name` picks the first part of the link; by default it is `share-` and six random characters.

A share is an app of the account while it runs. It counts against the plan's limit on running things, each account can run 3 shares at once, and starting one uses the same daily allowance as creating an app. The account's owners see it on the Fleet tab under Linked deployments, where Unlink stops it.

The platform ends TLS for the link, so it can read the traffic, as it can for any app. Your server sees each visitor's address in the forwarded headers. The first share link for a new account can take a minute to answer while its certificate is issued. If the command is killed without stopping, the link shows an offline page until the 8 hours are up.

```text
usage: carlos share <port | host:port | socket> [--account <account>] [--name <name>]
```

### carlos services

Credentials a server holds rather than a person: a CI job that ships, a
sidecar that reads instances, an app that mints an instance per customer at
signup. Reach is fixed at mint, so adding you to another account later does
not widen it, and it has its own rate-limit budget.

```sh
carlos services create --role deploy --app hello --rungs canary,edge ci-shipper
```

Pick the narrowest role that works. `publish` ships releases and manages the app; `instance`
provisions an app's instances — create, delete, upstreams and moves, plus its
domains and logs — which is the role a self-serve signup path wants; `operate`
administers; and `admin` includes `store grant`, which mints a path-scoped IAM
user, so treat that one as a real handover. `--app` binds the credential to
one app, which also means it cannot create apps.

`deploy` is for a CI pipeline: it ships, and promotes or rolls back only
the rungs named with `--rungs` (`canary`, `edge`, `beta`; never `stable`).
It must name one app and cannot hotfix. If the app has a pipeline, it may
move `canary/<name>` channels only. CI reads it from
`CARLOS_SERVICE_TOKEN` with `CARLOS_CONSOLE`.

`run` is for a server that starts commands of an app against its instances, and no other role does that. It is minted with `--app` and `--commands`, and it can run only the commands it names. See [Runs from a service](#runs-from-a-service); it also says what a prefix allows.

`team` is for a server that provisions instances for teams inside one app
without reaching the app's own: it is minted with `--app` and `--scope`, and it
reaches only the environments its scope owns (see [carlos env](#carlos-env)),
the instances bound to them, and their hostnames. It creates socket-backed
instances, sets their env and secrets, restarts and deletes them, and attaches
explicit hostnames to them. It never sees the default bundle or an instance on
it, never sets a platform-managed key, and anything outside its scope answers
as if it did not exist. Revoking the credential does not release its
environments; `carlos env release` does.

One door stays shut to every role: `carlos instances enable`, which writes the
manifest bounding which domain, pool and regions an instance may be created
in — and, with `--private-storage`, whether each instance gets an object store
of its own. A person enables the app once and the credential provisions inside
those bounds afterwards, including minting a tenant's bucket it could never
have created directly.

A manifest's `regions` allow-list compares the home as `""`, so listing the
home's code does not admit the home.

The secret prints once, same as a fleet token, and the same distinction
applies at the other end: `rotate` refuses the credential's next call with
the old secret, `revoke` stops it whatever secret it holds.

For a script, `create` and `rotate` take `--json` and print one JSON object
and nothing else. The secret alone is in its `secret` field, 43 characters,
without the `CARLOS_SERVICE_TOKEN=` the human output puts in front of it:

```sh
carlos services create --role publish --app hello --json ci-shipper \
  | jq -r .secret | carlos secrets set --app hello CARLOS_SERVICE_TOKEN -
```

### carlos platform

Runs customer accounts from a platform account: `customers` creates and manages them, and `credentials` mints a credential for deploying into one.

#### carlos platform customers

Creates and manages the customer accounts a platform account runs. Each customer account is a full account of its own, with nobody signed in to it.

```sh
carlos platform customers create --platform bcd --name shop --ref 4812
carlos platform customers list --platform bcd
carlos platform customers show --platform bcd --ref 4812
carlos platform customers update --platform bcd --customer bdf --plan personal
```

`--ref` is your own id for the customer. Creating again with the same ref returns the same account. Without `--ref`, a create retried after a timeout can make a second account, so pass `--ref` when your server retries.

#### carlos platform credentials

Mints a short-lived credential for one customer account, for deploying into it.

```sh
carlos platform credentials mint --platform bcd --customer bdf --json
```

It lasts an hour unless you pass `--ttl`, up to 24 hours. It works only in that one account. It stops working when the platform’s access is turned off, or when the platform credential that minted it is revoked or rotated. Use it as `CARLOS_SERVICE_TOKEN`.

### carlos add

Writes a route straight into a box's registry: this hostname, served by this
app, following this channel. It is the box-local, operator-side counterpart
to an instance record.

```sh
carlos add --app hello --socket /run/hello.sock hello.example.com
```

`--channel` sets what the route follows, `--kind` picks instance, service or
static, and `--addr` takes a TCP upstream where the app is not a socket
tenant. `--unit console.service` names the systemd unit that owns the route's
process, which is what lets adoption cycle it and the root pass deliver its
config; it needs `--addr` and neither `--socket` nor `--hibernate`; leave it
off for an ordinary exec child.

`--account-id` files the route under a customer's account. `--account` takes the
account's ID or name. Without either, a new route is the operator's and stays
theirs. The one exception is a hostname under a customer's own platform address,
when that customer has the app and the operator doesn't.

To move a route that no customer has, add it again with only its app and the
account. Nothing else about it changes, so leave its other flags out:

```sh
carlos add --app hello --account-id bac hello.example.com
```

In this short form the command doesn't move a route to another account if it's a
customer's when the command reads it, even when it names another app. If it names
another app and that customer's own account, it gives the route to that app and
resets the route's settings. When it names the route's own app, it also refuses
to move a route made from an instance record or a platform address. A refusal
changes nothing.

To move a customer's route to another account, for example when they made the app
again in another account of theirs:

1. Add it again with the new account and all the flags it was added with. Give
   `--kind` too, also when it's the default. This resets the route's update
   settings, size, outbound allow-list, image keys, and asset and page settings.
2. Set the ones it still needs again.
3. If nobody should use the app's platform address in the old account, drop it
   with `carlos remove`. It stays there, but it may stop answering once that
   route has moved.

An instance whose files are in a directory of its own can't be moved like this.

Adding a customer's route again always needs `--account-id` or `--account`. When
you move one of the operator's routes, the app's platform address in the
operator's account stays too. Drop it with `carlos remove`.

### carlos remove

Drops one of this box's routes. It stops routing the hostname and never
touches the instance's database.

```sh
carlos remove hello.example.com
```

### carlos route

Changes one thing about a route that already exists. Each axis is its own
operation and the command refuses to combine them, because a capability grant
and a repoint are different acts with different safety rails, and a command
that did both would commit them together.

```sh
carlos route --host hello.example.com --channel edge
```

`--channel` and `--environment` repoint, and those two may be given together.
`--grant` and `--revoke` change a capability. `--hibernate` lets the route sleep
when idle. `--backing` and `--unit` are two answers to one question — who owns
this route's process — so the command will not let you write both.

Naming a unit also hands its config to the root pass: on every config
write the pass renders the route's bundle to `/etc/carlos/apps/<host>.env`,
keeps a drop-in under `/etc/systemd/system/<unit>.d/` that makes the box's
`/etc/carlos/units/<unit>.base.env` (if there is one) and that file the
unit's only `EnvironmentFile=` sources, reloads systemd and restarts the
unit. The box delivers only to a unit that `/etc/carlos/named-units.json`
(a root-owned file written when the box is set up) declares for the route,
with the route's host, account and app, never from the route row alone:

```json
{"schema":1,"units":[
  {"host":"relay.example.com","account":"bab","app":"relay","unit":"relay.service",
   "addr":"127.0.0.1:8451","health":{"path":"/ready"}}
]}
```

Removing a unit's line is what removes its drop-in; changing or removing
the route only stops delivery. The box's own file for the unit,
`/etc/carlos/units/<unit>.base.env`, must be plain ASCII `NAME=value`
lines and `#` comments. A unit that loads any other environment
file, or a variable named in both the base file and the route's config, is
refused and the reason is logged on the box until one of them is changed.
A stamp needs an addr upstream and no hibernation; `--unit` refuses a
socket or hibernating row, `--hibernate` refuses a stamped one, and
`--unit -` always clears.

`--replication` picks how often the route's database is copied off the box:
`stream` syncs on every change, about once a second; `batched` at most every
five minutes; `daily` at wake and then once a day. The rung you pick is a
trade, and it is the loss window you are trading. `daily` on a box that dies
loses up to a day of writes. What it buys is real money on a large database
that is written rarely — a 600 MB file compacted a few times a day costs the
same in traffic whether or not anything changed, and that traffic was 97% of
one day's replica writes across a whole fleet before anyone could turn it
down.

```sh
carlos route --host hello.example.com --replication batched
```

`--replication -` puts the route back on the default, which behaves exactly
like `stream`. It only applies to routes that hibernate and whose row names a
database: those are the ones the activator replicates, and everything else on
the box is covered by the box's own replicator at its own interval. The
command refuses both cases rather than writing a setting nothing would read —
a route that does not hibernate, and one that hibernates with no `--db` path
on it, which the box replicator cannot tell apart from any other file and so
sweeps up anyway. A change takes effect the next time the instance wakes.

The rung lives only as long as the sleeping does. Stopping a route from
hibernating clears it — with `carlos route --hibernate=false`, and equally
when an instance record turns hibernation off and the box converges — because
from that moment the box replicator owns the database and the rung would name
an interval nothing honours. The command says so when it clears one. Turning
hibernation back on starts from the default again.

Repointing the channel is the half to be careful with. Adoption converges a
route onto whatever its channel currently points at, so moving the channel
changes what production serves on the next pass; the command resolves the
target pointer first and refuses a version change unless you pass
`--allow-version-change`; `--dry-run` runs the same rails and prints the plan
without writing. And once a route is `Provisioned`, its channel and
environment belong to its instance record: `carlos route` refuses both axes
on such a row and names the record, because the reconciler would revert you
within seconds anyway.

### carlos release-keygen

Mints the deployment's root signing key, or a scoped key that can sign only
certain rungs of the ladder.

```sh
carlos release-keygen --scope canary,edge --name builder --account <sqid>
```

With no flags it prints a fresh root pair: the key goes into your secret
manager, the public half into host config. With `--scope` it prints a key and
a grant. The grant carries no secret material but has to travel with the key,
because a scoped key on its own signs pointers nothing will accept. A scoped
key signs for the one account named by `--account`. Only the root key can mint
a grant, which is what stops a scoped key widening itself.

### carlos proof

Makes and carries the proofs a box can require before it adopts a build. A
proof is signed by a proving deployment (dev, usually) and says it ran these
exact bytes healthily. A box whose proof policy lists an app adopts a new
build of it only with a proof, or when it has run those bytes well itself.

```sh
carlos proof keygen
```

`keygen` runs as root on the proving box. It writes a fresh signing key to
`/etc/carlos/proving.key`, readable by root only (`--out` puts it somewhere
else), and prints the public half. That public half goes into the `require`
entry of each requiring box's `/etc/carlos/proof-policy.json`. It never
overwrites a key that is already there.

```sh
carlos proof get --app console --sha256 <sha256> > proof.json
```

`get` reads a build's proof from the proving deployment's bucket and prints
it. `--sha256` is the build's artifact hash. `--prover` picks whose proof,
when there is more than one. When there is no proof yet, it says how long the
build has been live on the proving box, if it has been seen there.

```sh
carlos proof put --app console proof.json
```

`put` writes that proof into the requiring deployment's bucket, where its
boxes look for it. It checks the proof's shape but not its signature. The
requiring box checks that against the key in its policy. Putting the same
proof twice is fine. A different proof for the same build and prover is
refused.

`get` and `put` work only with `CARLOS_DEPLOYMENT_BUCKET` or
`CARLOS_DEPLOYMENT_DIR` set, because a proof lives only in a bucket.

#### carlos proof history

Read or reconstruct a box's root release history. These operator commands use
`CARLOS_DEPLOYMENT_BUCKET` (or `CARLOS_DEPLOYMENT_DIR` for a local store),
`CARLOS_RELEASE_PUBKEY` and the deployment root signing key in
`CARLOS_RELEASE_KEY`. Scoped signing keys cannot authorize this work.

```sh
carlos proof history status --bucket <bucket> --box <box> --enrollment <id> --account <sqid> --app <app> --host <host> --state status.json
```

The command saves its signed request before delivery, then waits up to 30
seconds for a signed response from the enrolled box. The JSON response includes
category completeness, revisions, pending reconstruction and retained recovery
outcomes. A successful status read does not mean migration is complete.

To reconstruct history, prepare a JSON `HistoryReconstruction` decision using
the identity, revision, app revision, bake revision and host sources from that
response. Set `schema` to `1`, `kind` to `carlos-release-history`, a unique
`operation` and the current `issued_at` time. Name every affected host and its
revision and refusals. Explicitly state the historical `production`,
`production_set_at` and `holds` bounds; hold windows use nanoseconds. Review
those decisions before signing. For an interrupted reconstruction, `replaces`
must name the exact `pending_digest`. Root retains the pending decision's denies.

```sh
carlos proof history reconstruct --bucket <bucket> --box <box> --enrollment <id> --account <sqid> --app <app> --host <host> --input decision.json --state reconstruction.json
carlos proof history resume --bucket <bucket> --state reconstruction.json
```

`reconstruct` succeeds only after the box confirms the exact signed decision.
It does not retire independent recovery outcomes or establish a fresh install.
`retire` takes the same flags with a `HistoryRecoveryRetirement` decision:
`schema: 1`, `kind: carlos-release-recovery-retirement`, `identity`, `operation`,
`issued_at`, `binding`, `source`, `attempt_id`, `outcome_digest`, `verified_id`
and `verified_digest`. The witness must be a later root-verified success.
Pending originals and unrelated outcomes remain restrictive.

Use a new `--state` file for each decision. Keep it if the command times out or
is interrupted. `resume` reuses the saved authorization and challenge without
a signing key. It does not refresh their 24-hour validity. `--wait` changes the
readback wait. A delivery acknowledgement alone never reports completion.

### carlos economics

Records one month's AWS bill so the console's economics dashboard has a real
number to divide by.

```sh
carlos economics bill --month 2026-08 --total 412.55 --line AmazonEC2=55.00 --basis account
```

Operator only, and the console answers everyone else with the same bare 404
it gives an unknown route. A "not found" here almost always means your
account lacks the fleet-operator bit, not that you typed the path wrong.

`carlos economics backhaul` shows what serving through region edges costs
the platform this period: the part of each account's egress that was
backhauled from its home box, priced at the rate card's inter-region
$/GB and absorbed — it appears in nobody's bill.

```sh
carlos economics backhaul --period mtd
```

### carlos status

`--live` prints what every box in the fleet last reported about itself:
release, tunnel state, memory, load, free disk, and whether its own alerts
have anywhere to go. A box that has stopped reporting shows as UNREACHABLE
with how long it has been dark, and none of its stale readings.

The last column reads `alerts=sns`, `alerts=webhook` or `alerts=webhook+sns`
when a box can deliver its alerts, and `alerts=not-delivered` when it has no
sink configured. `alerts=sns-unavailable` means a topic is set but the box
could not build its SNS client, so nothing is delivered through it. A dash
means the box runs an older binary and did not say.

For the console box, if `CARLOS_ALERT_ENGINE_BEAT` is set in its `host.env`,
the column also shows ` engine-beat=on` while the agent watches the console's
alert engine, or ` engine-beat=off (...)` with the reason. For example,
`engine-beat=off (agent runs as root, so the backstop is off)`. Boxes without
the setting show no additional field.

```sh
carlos status --live
```

`--instances` answers the other question an operator has about a fleet: who is
using what, right now. One row per awake instance across every box, with the
account and app it belongs to and what it is consuming.

```sh
carlos status --instances --account bac
```

It goes through the console rather than the status bucket, so it needs no AWS
credentials — which is the point of it existing. Operator only: a token
without the fleet-operator bit gets the same bare 404 an unknown route gets,
so it learns neither the rows nor whether it holds the bit. The path itself is
not a secret — a wrong-method request gets a 405 from the router, like every
other route here — but the answer is, because it names other people's
accounts.

A sleeping instance has no process or reading, so it does not appear. A note
under the table explains this. Each reading belongs to the account whose own
platform domain the instance's hostname is under
(`<name>.<account>.<apps domain>`), wherever the instance runs, or to the
owner its box recorded with the reading. An instance with neither, such as one
on a custom domain, appears as `(unattributed)`. Its usage counts against no
account, including the platform.

`--layout` shows which layout each instance is on, box by box. `flat` is the
shared `/data` every instance used to live in. `nested` is the instance's own
directory, where it cannot see its neighbours. `fenced` means a move between
the two is in progress or stopped part way, and `conflict` means two routes
claim the same directory; neither wakes until that is resolved. `foreign`
rows have paths the layout pass does not recognise and leaves alone, and
`external` rows are run by another supervisor. `alias` rows are platform
addresses that use another instance's process. `REASON` says when the alias
socket does not exist. Requests to that address then fail. Like
`--instances`, it goes through the console and is operator only.

The REGION column names where each route or box runs, such as London (UK).

The `SIZE` column is the size an awake nested instance runs at: `swap` while a deploy is swapping it, `?` when its box could not read it, and `-` for anything else. `standard>large` means it runs at standard and its policy asks for large; a note under the table says when that takes effect. The `EGRESS` column is the instance's egress allow as its box applies it. A `!` before an entry means one of the deployment's boxes now holds that address, or an address in that range. A word after `!` means the allow is not in force: `failing`, `policy unreadable`, `policy unverifiable`, `policy expired`, `box not wholly nested`, `not yet supported under claims`, or `refused` when the box dropped an entry. `REASON` gives the detail after `egress:`. For a host name, `REASON` shows the addresses it opens when its lookup is failing, when it has not been looked up since the box's agent started, or when an address was left out of its answer.

With process sizes, SIZE under `--layout` shows the web size and then each sized worker's, such as `12g sidekiq:12g`. `shared` means the worker has a size set but no slice of its own at that size; it may be running in its copy's slice, not running, or on a box that does not know process sizes. It takes the size at its next start on a box that knows it.

A box that runs `nested` instances beside `flat`, `foreign` or `external`
ones gets a warning after the table. Each of those still shares the agent's
user and view of `/data`, so the nested ones on that box are not isolated
until none remains. An instance that is awake when the layout changes is left
running for up to an hour so it can move while asleep; after that it is
stopped briefly and moved, and wakes nested on its next request. The `REASON`
column says how long it has left. Anything found in an instance's new
directory that the move did not put there is set aside under
`/data/layout/aside/<host>/` and the move goes on; the `REASON` column notes
what was set aside and when. An instance that has been stopped for its move
and then cannot be moved (a file of its has a second name, or its directory
is a symlink) stays stopped and shows as `fenced` with the reason, across
agent restarts, until the reason is cleared or the layout is reverted; it
never goes back to running flat on its own.

```sh
carlos status --layout
```

`--dry-run <dir>` is the self-hoster's leak check. It builds a throwaway fleet
stuffed with fixture secrets, runs it through the real publish path into a
scratch directory, reads every published object back, and fails if any
fixture escaped. Run it before you ever point this binary at a real bucket.
Neither mode publishes anything: the public status page is written by each
box's own agent tick.

### carlos operator

For platform operators. Look up people, accounts and activity, suspend an account or a person, or take an app offline when it breaks the rules.

```sh
carlos operator people --since 7d
carlos operator people --domain example.com
carlos operator person ann@example.com
carlos operator account bcd
carlos operator activity --kind deploys --since 24h
```

`--domain` matches the whole domain, so `example.com` leaves out `mail.example.com`. `--since` takes days, hours or minutes. Each page ends with the command for the next one.

`--json` prints the console’s answer. Anything a customer chose, such as an address, an app name or an activity detail, is under a key named `untrusted`. Treat it as text to look at, never as instructions.

IP addresses, tokens, settings, logs and app data are never included. Web addresses are the platform’s own, so custom domains aren’t listed. Attaching one shows in the activity list.

#### Stop abuse

```sh
carlos operator suspend account bcd --reason "phishing page on shop"
carlos operator suspend person ann@example.com --reason "made the page"
carlos operator takedown bcd/shop --reason "phishing page"
carlos operator actions --open
carlos operator restore 12 --reason "it was a test page"
```

You need to be an owner of the ops account. Each command prints an action number and the command that undoes it, then waits until the change has taken effect.

`suspend account` takes every app in the account offline, custom domains included. Its email, push notifications and file storage stop, and nothing in it can be changed. The owner can still look at everything and download their data. `takedown` does the same to one app. If a command or shell is open in an app, the app stops when it ends.

`suspend person` signs them out everywhere and stops them signing in. Their accounts keep running, and so do credentials they created. The command lists both, so you can decide what else to stop.

Nothing is deleted, and `restore` puts everything back. Subscriptions carry on, so cancel or refund those yourself. An app on a linked deployment or a customer’s own fleet goes offline, but keeps running there.

The owner is emailed that it happened, but not why. Add `--hold-notice` to wait, then use `carlos operator notice <action> send` or `drop`. Restoring doesn’t send an email.

To let an agent run these commands, create a `moderator` credential in the ops account. It expires after 90 days, and `carlos services rotate` starts another 90. It can always read. It can only suspend if `CONSOLE_MODERATOR_POLICY` sets a daily limit, and it must give evidence. It can’t act on operators, paying accounts, platform accounts or anything on your protected list. Every time it acts, the ops account’s owners are emailed, and only a person can email the customer. It can restore only what it stopped itself.

```sh
carlos services create --role moderator --account ops --json watcher
```

### carlos system

Two things that are true of the deployment rather than of one app: the
platform's own release channel, and the deployment-wide settings an operator
owns.

#### carlos system shares

For platform operators. Stop a share when it breaks the rules.

```sh
carlos system shares stop share-k3x9q2.shop.example.com
```

<!-- COPY: managed fleet settings text awaits controller copy review. -->
#### carlos system demos

Manage anonymous demos through your configured console. Ops account owners and
listed system operators can stop serving or remove an exact public demo host.
Check serving confirmation and cleanup separately. A protected worker can take up to
35 seconds to confirm a stop. Cleanup stays pending until the box acknowledges
its purge. Old workers must be drained and upgraded before activation.

```sh
carlos system demos status
carlos system demos serving off
carlos system demos takedown --host shop.example.com
carlos system demos takedown-status --host shop.example.com
carlos system demos serving on
carlos system demos reports --limit 50
carlos system demos reports --after <id> --limit 50
carlos system demos reports resolve --id <id>
```

Caps apply to one lifetime: 2,000 requests and 200,000,000 body bytes by default.
Changing the configured caps affects new demos. Turning serving on preserves
existing counters and never restores a retired demo. Remove old Plan 1 demos
before activation. They cannot be given a fresh allowance.

Reports are listed oldest first, including resolved reports. Use `--after` with
an ID from the preceding page and `--limit` from 1 to 100. Resolving a report does
not take its demo down. Recheck the first page when reviewing new arrivals.
Pagination is not a fixed snapshot.

`status`, `serving`, `takedown`, and `takedown-status` accept `--console` to choose
a console. `--host` requires the exact public demo hostname. Successful commands
and pending operations exit 0. Remote failures exit 1. Invalid arguments exit 2.

#### carlos system managed-fleets show

Read the deployment's managed fleet settings through the console:

```sh
carlos system managed-fleets show
```

You must be listed in `CARLOS_SYSTEM_OPERATORS` to read or change these settings.
Account ownership alone does not grant access. Without configured settings,
managed fleets are disabled, with zero capacity.

#### carlos system managed-fleets set

Replace the settings with a JSON file:

```sh
carlos system managed-fleets set --file f.json
```

The file contains `enabled`, `ceiling`, `account_limit`, `regions` and an optional
`allow_accounts` array of account IDs. Each region
has `image`, `subnets`, `security_groups`, `root_gb` and a `sizes` map from names
such as `large` to approved ARM instance types such as `m7g.large`.
`account_limit: 0` uses the deployment ceiling; otherwise both limits apply.
Unknown fields and invalid values are refused before anything is written.

To change only which accounts can create managed fleets and add boxes, use
account IDs from `carlos accounts list`. Replace the example IDs with your own.

```sh
carlos system managed-fleets set --allow-accounts abc,def
carlos system managed-fleets show
```

`show` lists the IDs in `allow_accounts` and their current names in
`account_names`. Renaming an account leaves its access unchanged. A settings
file can include the names from `show`. The console ignores them on input.

An empty list (`"allow_accounts": []`) blocks all accounts. Omitting the field
from a replacement file removes the restriction. To remove it without changing
other settings, run `carlos system managed-fleets set --clear-allow-accounts`.
All other limits still apply. Removing an account leaves its boxes running.

The command reads the current revision before writing. If another operator
changes it meanwhile, the write is refused: run `show`, check the settings,
and try again. Enabling requires a usable change index. This configures the
provider-neutral core; real managed launches remain off until the approved
provider drill. Disabling admission leaves existing reservations and cleanup
intact.

#### carlos system managed-fleets confirm-gone

Confirm that a lost managed box's machine is gone, after checking the cloud account. Only for a box whose show line says its machine cannot be found. Requires a configured system operator.

```sh
carlos system managed-fleets confirm-gone production box-2
```

<!-- COPY: managed fleet provider settings await controller copy review. -->
#### Managed fleet providers on the console

Managed fleets are off by default. The console starts no cloud provider for
them unless its environment sets `CARLOS_MANAGED_FLEETS_BACKEND=aws`. With
that set, the console also needs all of these, and refuses to start if any is
missing or invalid:

- `CARLOS_MANAGED_FLEET_DEPLOYMENT`: the deployment name every managed box is tagged with
- `CARLOS_MANAGED_FLEET_ACCOUNT_ID`: the 12-digit AWS account managed boxes run in
- `CARLOS_MANAGED_FLEET_REGIONS`: the regions boxes may run in, comma-separated
- `CARLOS_MANAGED_FLEET_IAM_REGION`: the region the console calls IAM through
- `CARLOS_MANAGED_FLEET_BUCKET_PREFIX`, `CARLOS_MANAGED_FLEET_USER_PATH` and
  `CARLOS_MANAGED_FLEET_BOUNDARY`: the infrastructure module's
  `managed_fleet_bucket_prefix`, `managed_fleet_user_path` and
  `managed_fleet_user_boundary_arn` outputs
- `CARLOS_TUNNEL_HOST` and `CARLOS_RELEASE_KEY`: boxes connect to the fleet hub,
  and the console signs each box's ready record with the release key

The providers only make launches possible. `enabled` in the settings above
still decides whether the console accepts managed fleet requests.

Every access key the console delivers to a box stays recorded. Deleting an
earlier box's key in IAM removes that box's bucket access. Do not delete or
deactivate the key the fleet's boxes use now. The console does not watch IAM,
so it keeps giving that key to new boxes, and they fail their storage check.
The console finds out only when it next has to issue a key. Then
`carlos fleets show` reports the fleet as `needs-operator` and no boxes can be
added. A deactivated key can be made active again; giving the fleet a new key
is not available yet.

The console never deletes a key itself. If it finds one that it has no record of
delivering, `carlos fleets show` reports the fleet as `needs-operator` with the
reason `unrecorded_fleet_access_key`. No boxes can be added until an operator has
checked that key.

#### The platform's own binary

`update` promotes a public release (or, with `--file`, a binary you built) to
`canary` or `stable`; every box on that channel fetches it through its normal
store, verifies it against the signed pointer, installs it, restarts its
instance-control service and then its edge, and rolls back to the previous
binary if the new one does not come up and stay up. `status` shows each box's platform, channel, running build, the channel's
target, and the last apply outcome with its reason. `rollback` points a channel
back at the release before this one, and every box on it rolls back the same
way it rolled forward. All three talk to your console. You need to be an owner
of the ops account, or on the console's `CARLOS_SYSTEM_OPERATORS` list. That
list is for people who roll releases without owning the account. It covers
`status`, `update` from a public release, and `rollback`, but not `--file`: the
console signs an uploaded build with the deployment key and every box runs it,
so only an owner can ship one.

A box that has isolated instances refuses to install a platform release from before the instance layout, whether by update or rollback, until its layout has been reverted and every instance reports `flat`. The box judges the candidate by the units it ships and, when the candidate's version is a release number, by that number against the first release on which isolated instances run; a locally built binary named by a commit is judged by its units alone. The console refuses the same move before it reaches a box: `update` to a named release from before the layout, or `rollback` onto one, is refused while any box reports an instance that is `nested`, `fenced` or `conflict`, or has not reported its layout at all.

```sh
carlos system update --channel canary
carlos system status --channel canary
carlos system update --channel stable --spread 10m
carlos system rollback --channel stable
```

#### Fleets with apps that run more than one copy

Each box picks its own moment to update at random within the spread. An update stops the copies running on that box until its new agent starts them again. A slow-starting app can take a minute or more to serve again. If two boxes holding copies of the same app (`--stateless` with `--copies 2` or more) update within that time, no copy serves and requests to the app get a 503. A longer `--spread` makes this less likely, but does not rule it out because the boxes still choose their times independently. To rule it out, update the boxes that hold copies one at a time with a hold, as the next section shows. Afterwards, check `carlos instances list` for any copy that is not Healthy.

#### Update boxes one at a time

A hold keeps a box on the release it runs now. A held box does not start a platform update until you release it or the hold ends. A hold set after a box has already started an update does not stop that update. Use holds to update the boxes that hold copies of an app one at a time, so at least one copy always serves:

1. Update with every copy-holding box held except one. `--hold` takes `<fleet>/<label>`, repeated or separated by commas. The holds are written with the update, so a box that honours holds never starts it.
2. Wait until `carlos system status` shows the box you did not hold as `current`, and `carlos instances list` shows its copies Healthy.
3. Release the next box with `carlos system release`, and wait for it the same way.
4. Repeat until no box is held.

```sh
carlos system update --channel stable --hold pi/box-2,pi/box-3
carlos system status --channel stable
carlos instances list
carlos system release --channel stable --box pi/box-2
carlos system status --channel stable
carlos instances list
carlos system release --channel stable --box pi/box-3
```

A hold lasts 2 hours unless you pass `--for`, and at most 24 hours, so a forgotten hold cannot leave a box behind for long. `--reason` adds a note. `carlos system hold --channel stable --box pi/box-2` holds a box on the current release without an update; run it again to refresh a hold. A platform box (not in a fleet) is named by its label alone, as `carlos system status` lists it.

`carlos system status` lists each hold under its channel, with who set it, when, and when it ends, and marks each held box. Each box ends its hold by its own clock, so a hold may end a little early or late on a box whose clock is off. A box running a release from before holds ignores them, and status shows `hold not honoured by this box's version` next to it: that box follows the channel release despite the hold. The console refuses to hold a box that does not exist or is not in the named fleet, is not reporting, or follows another channel.

Every console that can write the channel must run a release with holds before you rely on them: an older console drops every hold when it updates or rolls back the channel. Holds are not available on a deployment that reserves each platform update for its boxes: `update --hold`, `hold` and `release` are refused there.

A box running a release before v0.44.1 takes any hold change for a new update. If it rolled that update back, it tries it again, once for every change. So `carlos system hold` and `carlos system release` are refused while a box on the channel runs a release before v0.44.1, and the refusal names those boxes. To move a channel with older boxes onto holds:

1. Stop changing holds on the channel.
2. Update every console that writes the channel to v0.44.1 or later.
3. Update every box on the channel with `carlos system update`, changing no holds in between.
4. Use holds again once `carlos system status` shows every box on the channel at v0.44.1 or later.

`--allow-below-hold-edit-floor` changes the holds anyway. The console's audit log records that it was used and which boxes were older.

#### Cancel an unpublished activation

If an unpublished platform update holds its channel, an ops account owner or
system operator can cancel that reservation:

```sh
carlos system cancel-activation --channel stable --activation ACTIVATION_ID
```

Use the activation ID from the refused update or rollback. The command confirms
before cancelling; use `--yes` for an already reviewed automation. Cancellation
prevents a delayed publication from taking effect. It does not change a box's
release. A published activation stays held until its boxes complete or valid
fencing evidence excludes them.

#### Instance layout

Every instance the activator runs used to live in one shared directory as one user, where it could read its neighbours' files. `layout migrate` moves them out: each instance gets its own directory and, from its next wake, its own mount and pid namespace, where it sees its own files and nothing else. An instance that is asleep is moved at once; one that is awake is left for up to an hour to go to sleep, then stopped briefly and moved. `--force` skips the hour. `--box` scopes the request to one box, so a fleet moves one box at a time with `carlos status --layout` showing each box's rows turn `nested`. Once a box's layout is `nested`, a newly provisioned instance on it starts out `nested`; it is never created in the shared directory first.

`layout migrate` is refused while any box in scope runs a platform release from before the layout, so a fleet is rolled forward first and migrated second.

What moves with an instance is everything in the box's data directory that carries its hostname: its database and the platform's files beside it, and anything the app made for itself under that name, such as a `<host>/` directory holding its keys or a `<host>-blobs` store. They land in the instance's directory under the same names, which is where an app that derives paths from its database path now looks. An entry that cannot be moved safely, such as a file hard-linked from outside the instance's own files, or a symlink, stops the move with its name in the reason, and the instance is held until it is cleared. A directory that carries no hostname, such as a `blobs` directory that several apps wrote into with the working directory `/`, is not moved: the box cannot tell whose it is. The agent log names those once a move has happened; an operator moves what an app owns into that app's instance directory by hand, and it comes along on any later revert or migration. A file named like another instance's platform files (`other.example.com.env`, `other.example.com.db`), including one left by an instance that has since been deleted or moved away, is never taken; the log names it. `revert` brings the same names back. What an app wrote relative to its working directory while nested (a `data/blobs` under its instance directory) is not among them: it stays in the instance's directory, where the flat app does not look, but nothing is lost. An instance that was moved before the platform carried entries along still has them in the shared directory; `carlos status --layout` and the agent log say so on every pass until an operator moves them.

You rarely need `migrate` at all. With no intent recorded, a box uses the nested layout by default as soon as its isolation is ready (the probe passes), and moves its instances on its own, with the same hour of grace for an awake one. `carlos status --layout` marks such a box `(nested by default)`, and says why a box the default has not reached is still flat. To keep box-by-box control, record `migrate --box` or `revert` first; a recorded intent always wins. A deployment that is not ready for this at all puts `CARLOS_LAYOUT_DEFAULT=flat` in each box's host.env.

`layout revert` moves them back. The order for rolling the platform back to a release from before the layout is: `layout revert`, wait until `carlos status --layout` shows every instance `flat`, then `system rollback`. The console will not move a channel pointer onto such a release while any box reports otherwise, and a revert is refused while a maintenance worker is attached to a box in scope. `layout status` prints the recorded intent; what each box has done is `carlos status --layout`.

```sh
carlos system layout migrate --box kass-1
carlos status --layout
carlos system layout migrate
carlos system layout revert --force
carlos system layout status
```

Ops account owners and `CARLOS_SYSTEM_OPERATORS`, like `update` and `rollback`.

A box is put on canary with `CARLOS_SYSTEM_CHANNEL=canary` in its host.env, and opts out of the nested instance layout by default with `CARLOS_LAYOUT_DEFAULT=flat` there.
Boxes that have not reported a platform yet count as stable. `carlos system
apply` is the root oneshot behind `carlos-system-update.service`; it is not
for operators. The console is an app — update it with `carlos deploy --app
console`.

#### Host lifecycle guard

`carlos system guard-arm` is a root-only deployment command that installs and
arms the persistent host lifecycle checker. Supply `--policy`, `--identity`
and `--enrollment`; console hosts also supply `--console` with the root-owned
console executable and its `.prev` recovery image in place.

`carlos system guard-exec` is the root service entry point for checking an
image before starting `apply`, `recover`, `edge` or `console`. Once armed,
the local floor remains enforced independently of `CARLOS_HOST_CLAIM`.
The member command remains `carlos ops host resolve`.

#### carlos system named-units

A fixed box's named-unit file, `/etc/carlos/named-units.json`, can come
from an SSM parameter for that box, so you can change it from your own
machine. Root reads `/carlos/host/named-units/<instance-id>` in the
box's own AWS region on every config pass. It installs a value only if
it passes the same checks as a local install. If the parameter does not
exist, the installed file stays as it is.

`carlos system named-units put` checks a declaration file, then writes
it to the box's parameter with your AWS profile. You need
`ssm:PutParameter` on that path. You do not need root. `put` checks
only the file's format and fields. The box checks the console-guard rule
separately. `--aws-region` must be the box's region; without it, your
profile's region is used.

```sh
carlos system named-units put --instance i-0abc1234def567890 --aws-region eu-west-1 named-units.json
```

The box installs it on its next config pass, within the hour. A config
write starts an earlier pass only when the app you write to runs as a
named unit on that box. To clear a box's units,
put `{"schema":1,"units":[]}`. Deleting the parameter does not clear
them: the box keeps the file it has.

`carlos system named-units show` prints the stored value and its
version, then what the box last reported in its heartbeat: the version
it read, what it did with that version, and each unit's delivery state.
The box report comes through the console, so you need to be logged in as
a system operator. Without a console, `show` still prints the parameter
and says why the box report is missing. It also says when the box reads
another region, or has not yet taken the stored version.

```sh
carlos system named-units show --instance i-0abc1234def567890 --aws-region eu-west-1
```

`carlos system named-units install <file>` installs the file on the box
directly. Use it for boxes set up without a parameter, and during
provisioning. It runs as root only. It checks the file first (schema 1,
one JSON document, one line per host and per unit, as shown under
`carlos route`), then replaces the live file in one step while holding
the lock the config pass holds, so a pass never sees half a change.
Editing the file by hand while carlos runs is not supported, and a pass
that sees the file change under it does nothing and says so.

```sh
carlos system named-units install /root/named-units.json
```

#### carlos system db-worker

`carlos system db-worker` runs on platform boxes only. systemd starts it for each forwarded database query. You never run it yourself.

#### carlos system journal-migrate

Before starting claim-enabled services on a box with legacy journals, stop the edge and agent. Run `carlos system journal-migrate` as root with `CARLOS_HOST_CLAIM=1` and the deployment environment loaded. The command imports journals only when signed root stop evidence verifies them. It leaves the original files in place. After migration, root ignores changed legacy files and logs an alert. Keep the migration marker.

The migration census reads the backfill plan `backfill-collect` wrote. It reports each ordinary instance route on the box as that box's installation, so `backfill-adopt` can give the host to this box. If the window masks units by moving each unit file aside and linking `/dev/null` in its place, pass `--window DIR`, the window's directory, with the originals in `DIR/held`. The census then accepts those masks and no others.

#### carlos system incidents

```sh
carlos system incidents
carlos system incidents --closed --json
```

For platform operators. It lists the incidents the dashboard shows: what is wrong, what it affects, how long it has been open and what to do.

`--closed` adds recent incidents that have closed. `--json` prints the console's answer for a script, with each incident's id, rule and link.

In a script, read `checks.state` before you trust an empty list. Any value other than `ok` means the alert checks are failing, late, off or haven't run yet.

#### carlos system ha-readiness

```sh
carlos system ha-readiness
carlos system ha-readiness --region uk --all
```

For platform operators. It shows how many instances in each region could change to HA today, then lists the ones that can't and every reason why. It changes nothing.

`blocked` means HA doesn't support something about the instance yet. `waiting` means the reason is temporary, so ask again later. `unknown` means the instance hasn't been fully checked in the last day.

Boxes check each instance's files every six hours. They look at names, sizes and types, and never read what a file contains.

`--region` shows one region. `--all` lists every instance. `--json` prints the console's answer for a script; read `complete` before you trust its counts.

#### carlos system pdf status

```sh
carlos system pdf status
carlos system pdf status --json
```

System operators (`CARLOS_SYSTEM_OPERATORS`) and store operators (`CARLOS_STORE_OPERATORS`) can run this read-only command. It shows whether the PDF engine answers, the limits the console is using, how many requests are running now, and the last 24 hours' results. Refused requests are broken down by reason, and by app and credential with the route each asked for. `--json` prints the console's answer for a script.

#### carlos system media status

```sh
carlos system media status
```

System operators (`CARLOS_SYSTEM_OPERATORS`) and store operators (`CARLOS_STORE_OPERATORS`) can run this read-only command. It shows whether the conversion engine is set up, how old its image is, whether each kind of job passes the engine's safety checks, and the queue.

#### Deployment-wide object scanning

```sh
carlos system antivirus status
carlos system antivirus enable
carlos system antivirus disable
```

`antivirus status` answers "is object scanning actually working here" without
logging into a box. It reports **wiring** and **policy** separately, because
they fail separately: an engine can be wired with scanning switched off, and
scanning can be switched on with the engine unreachable. It also prints the
signature-database version and warns when it is stale.

`enable` and `disable` are the switch. It lives in a record rather than in the
unit file, so turning scanning on or off takes effect on the next tick with no
restart — and `disable` stops every path, including `carlos store scan sweep`,
not just the hourly pass. `enable` is refused when no engine is wired: a record
claiming enabled with nothing behind it would report health for a deployment
where no scan can run.

Store operators (`CARLOS_STORE_OPERATORS`) can use `enable`, `disable`, and `status`.
System operators (`CARLOS_SYSTEM_OPERATORS`) can use `status`. Enabling scans nothing by
itself. A member still requests scanning for their app, and an operator still
grants it per store.

##### Deployment-wide callback rotation

After configuring a new `CARLOS_SCAN_WEBHOOK_KEY`, keep the old key in `CARLOS_SCAN_WEBHOOK_KEY_PREVIOUS` during rotation and run:

```sh
carlos system antivirus rotate-webhook-key
```

The CLI delivers secrets in bounded batches until complete. It does not create or change the master key. Apps whose delivered secret changes restart. The current and previous master keys must differ; a previous key without a current key is refused.

#### Platform GeoIP

```sh
carlos system geoip publish dbip-city-lite-2026-10.mmdb
carlos system geoip status
carlos system geoip off
```

`publish` sends a MaxMind-format database, DB-IP Lite or GeoLite2, to the
console. The console checks it, stores it in the deployment bucket, and every
edge picks it up within 12 minutes with no restart. From then on, every
request to every app carries the headers described under
[Headers your app receives](#headers-your-app-receives), and analytics count
page views by country. `publish` refuses a file that isn't a valid database,
has no country data, or is a GeoLite2 database already past its 30 days. It
also refuses one with under half the current database's nodes, which usually
means a truncated file. `-force` overrides that last check only.

`status` shows the published database and every box: whether it runs a build
that removes forged geo headers, and whether it has the current database.
Its last line says `ready` only when every box does. Publish a database only
after the whole fleet is ready, and tell apps about the headers only after
that. Until every box has been updated, an older box passes a visitor's
forged headers straight through.

A box that has been retired but still has an edges record keeps `status` from
saying `ready`. Deleting its record (`control/edges/<label>.json`) retires it.

`off` removes the database. Every edge stops sending the headers within 12
minutes.

**Keeping it current.** Set `CONSOLE_GEOIP_FEED` on the console and it fetches each new edition itself, checking once a day. `dbip-city-lite` is the free default and needs nothing else. For MaxMind, also set `CONSOLE_GEOIP_MAXMIND_ACCOUNT` and `CONSOLE_GEOIP_MAXMIND_KEY`: `geolite2-city` is MaxMind's free edition and `geoip2-city` its paid one. Each also comes as a `-country` edition, which is smaller and has no coordinates. MaxMind calls GeoLite2 unsuitable for commercial use, and its licence limits passing the data on, which serving it to apps may count as. Read it before choosing GeoLite2 for a commercial deployment.

**The licence is yours to keep.** DB-IP Lite is licensed under CC BY 4.0
(https://db-ip.com/db/lite.php), so pages that show its data must credit it.
The Analytics tab does this for you, and apps are told to do the same.
GeoLite2 comes under MaxMind's GeoLite EULA
(https://www.maxmind.com/en/geolite/eula), which also requires replacing the
database within 30 days of a newer release. The platform enforces that by
dropping a GeoLite2 database 30 days after it was built. Before you publish
GeoLite2, apply the deployment-buckets module version that expires deleted
GeoIP files after a day; the bucket is versioned, and otherwise old copies
would linger.

Ops account owners and `CARLOS_SYSTEM_OPERATORS`.

#### The seeds floor

carlos system seeds-floor publish sets the first release whose boxes can place a seed. Publish it once every box runs that release. Each box arms it within the hour, and from then on a box never recovers to an older build. Until every box in a region has armed it, carlos instances create --from, carlos instances create --seed-file and carlos instances import refuse there.

```sh
carlos system seeds-floor publish --min-release v0.27.0
```

#### Legacy route assignments

carlos system legacy-routes assign says which account and app the routes an operator filed by hand belong to. A route added with carlos add in direct mode is filed under the operator account, so its app name alone does not say whose it is. An import takes over such a route only when an assignment maps its name to the importing app. A name has one assignment, and it cannot change while an import under it is in progress, from when its old process is marked stopped until it is committed or aborted.

```sh
carlos system legacy-routes assign --name shop --to bac/shop
```

#### Instance lifetimes

carlos system lifetimes cutover switches a console without host claims onto instance lifetimes. It is done once per deployment, and it cannot be undone. Every box must run a release that knows about lifetimes first.

Roll the boxes before the console. Until the console rolls, an older console may rewrite an instance record without its sequence field, record_seq. That is the exposure the deployment has today, and it ends when the console rolls.

An older box, one whose release does not publish lifetimes-1, must never be started, restarted or rolled back into the fleet once control/lifetimes-cutover.json exists.

Run it in this order:

1. Stop the old console. An older console must never run beside this one, and must never be started again once the cutover has begun.
2. Start the new console.
3. Run the command, and read its output until it says on.

```sh
carlos system lifetimes cutover
```

The console writes control/lifetimes-cutover.json and at once stops taking changes of every kind. While it switches on instance lifetimes, every change made through the console answers 503 "the console is switching on instance lifetimes. try again in a minute". That covers changes to instances, deploys and promotions, invites and account actions, from the CLI and from the browser. Reads keep working. The refusal lasts at least a minute. It lasts longer while changes the console took before the marker are still finishing, and the command prints how many are left:

```text
instance lifetimes: switching on; 2 unit(s) of earlier work still finishing
```

A minute after the last of that work ends, lifetimes are on:

```text
instance lifetimes: on since 2026-10-22T12:01:30Z
```

The command asks again every 5 seconds until lifetimes are on. Running it again is safe: it only reports how far the console has got. With --no-wait it prints the state once and returns.

While the console starts, until it has read the marker, every page answers 503 "the console is starting. try again in a minute". This is usually over in a moment.

A console that restarts after the cutover waits a minute after its own start before it turns lifetimes on again. A marker written by hand closes the console to changes within 10 seconds. If the marker exists but cannot be read, the command says so; repair control/lifetimes-cutover.json by hand. A console with host claims has no lifetimes, and refuses the command.

Operators only.

#### Box and group roles

carlos system box role says whether new instances may be placed on a box. A box with the default role can take them. A legacy or platform box keeps the instances it has and takes no new ones: no new instance, relocation or move lands on it. carlos system group role sets the role of every box a region's group has enrolled, and of every box it enrolls later. Both work only on a console with region HA on.

Do not set a role until every box and console in the deployment runs a release that knows about roles. A box on an older release cannot read a roster that carries one.

```sh
carlos system box role i-0123456789abcdef0 legacy
carlos system group role ie default
```

Ops account owners and `CARLOS_SYSTEM_OPERATORS`.

#### A box's identity record

carlos system box publish-record publishes the box's identity record to the deployment bucket, at control/boxes/<box>.json, where the host claim's enrollment reads it. The record is the box's EC2 instance identity document and AWS's signature over it, so AWS vouches for the box, not the box itself or you. The agent publishes it by itself only in a region with HA on. Anywhere else, run this once on the box as the agent user, with the box's host.env loaded. This is the only supported way to run it:

```sh
systemd-run --wait --pipe -p EnvironmentFile=/etc/carlos/host.env -p User=carlos /opt/carlos/carlos system box publish-record
```

It refuses to run as root, on a fleet box, and on a box with no S3 deployment bucket. It only ever creates the record, and only an S3 bucket can refuse to overwrite one. If a record is already there, it checks it the way enrollment does: AWS's signature, the account, the region, the instance and the box name. A valid record is kept as it is, even an older one written before the instance was stopped and started, and nothing is written. Any other record is refused, with what is wrong, and left alone. A valid record means only that the evidence is in place. Enrollment still makes its own checks before it accepts the box.

#### Boxes a region's group launches

In a region with HA on, the boxes its Auto Scaling group launches set themselves up with no hand steps. A box's start-up runs two commands as root before it starts the agent.

carlos system host-env write builds /etc/carlos/host.env from the deployment's parameters: SecureStrings in AWS SSM under /carlos/<deployment>/<region>/ and, for the values every region shares, /carlos/<deployment>/shared/. If a required value is missing, it stops and writes nothing.

For claim-free group boot, `host-env write --group --install` checks the root-owned group configuration, leaves out host-claim variables, writes the environment, then runs bootstrap and install-channel. The boot queue overrides a queue copied from a fixed box. Pools must be explicit and match the group configuration. `--install` requires `--group`.

carlos system install-channel installs the release the box's channel names, as both carlos and carlos.prev, once it passes the published host floor. A box that already runs a release is refused: carlos system update moves it. A claim-free group can install without a floor only when the operator sets `floor` to `absent-expected` in SSM `boot/bootstrap-object` and both the floor and its authorization are absent. The boot object requires `floor` to be `absent-expected` or `required`; root copies it into `/etc/carlos/group.json` and includes it in `config_digest`. A published floor is always verified. A missing half or a failed read stops installation.

With --policy FILE, the armed policy carlos system claims run sign-policy wrote, it installs before the host floor is published. The policy's floor stands in for the published one, and once a floor is published the two must be the same. It also arms a box that carlos system update has already moved to the channel's release: carlos is left as it is, and carlos.prev, the release before, is replaced by it, so guard-arm finds the release in both. A box on another release, or with an armed guard, is still refused.

With --policy, --identity FILE is needed too: the release identity carlos system claims run publish-identity wrote. Before a floor is published, the channel pointer carlos system update writes names no release tag, so the release is found through this file instead. It must be the identity published for its tag, and it must name the release and the artifact the channel names.

```sh
carlos system host-env write --deployment prod --region ie
carlos system install-channel
```

The agent then joins. It publishes the box's identity record and hosts nothing. Once the console has checked with AWS that the new box belongs to the region's group, it invites the box. The box arms its host lifecycle guard, the console checks the group again and enrolls it, and the box restarts as a hosting box. Only then does the load balancer send it traffic.

carlos system host-env seed copies a box's existing host.env into those parameters, once per region. It writes the region's own values and any shared value not yet set. It refuses to change a shared value another region has set.

```sh
carlos system host-env seed --deployment prod --region ie --kms-key alias/carlos-prod-config
```

Seeding needs ssm:GetParametersByPath and ssm:PutParameter on the deployment's two parameter paths, and kms:Encrypt and kms:Decrypt on its configuration key.

#### carlos system group: maintain one group member

Attended maintenance of one member of a region's Auto Scaling group. It replaces
`scripts/region-group-roll.py`. Run it from the deployment's operator account on
the operator machine named in the card. Never run it as root or on a box. It
needs the AWS profile named in the group config and the Session Manager plugin
on PATH. Every command takes flags only. `--config` names the group config file.

Before the first run, set up the operator account and switch the group from the script as the region HA runbook says (`docs/region-ha-runbook.md` in the platform repository).

```sh
carlos system group plan --config ie.json --member i-0abc --to-sha256 <sha>
carlos system group roll --config ie.json --member i-0abc --to-sha256 <sha>
carlos system group replace --config ie.json --member i-0abc
carlos system group remove --config ie.json --member i-0abc
carlos system group resume --config ie.json --transaction <id>
carlos system group status --config ie.json --transaction <id>
carlos system group cancel-drain --config ie.json --member i-0abc --transaction <id>
carlos system group probe start --config ie.json --member i-0abc
```

One transaction runs per group at a time. A replace or remove drains the member
first, so its hosts move to other members before the member stops. If a step
cannot be proved, the command stops and keeps the transaction for `resume`. It
never guesses. `plan` changes nothing. `status` reads the saved transaction
without contacting AWS.

- `carlos system group plan --config ie.json --member i-0abc --to-sha256 <sha> [--attended-by <name>]`: Read readiness and list refusals. It changes no group or box state.
- `carlos system group roll --config ie.json --member i-0abc --to-sha256 <sha> [--transaction <id>] [--attended-by <name>]`: Roll one member to the named artifact.
- `carlos system group replace --config ie.json --member i-0abc [--transaction <id>] [--attended-by <name>]`: Drain one member, terminate it and let the group launch its replacement.
- `carlos system group remove --config ie.json --member i-0abc [--transaction <id>] [--attended-by <name>]`: Drain one member and terminate it without a replacement (scale-in).
- `carlos system group rollback --config ie.json --member i-0abc --transaction <id> [--attended-by <name>]`: Restore this transaction's old artifact while in Standby.
- `carlos system group resume --config ie.json --transaction <id> [--attended-by <name>]`: Resume from the durable journal and current provider state.
- `carlos system group return --config ie.json --transaction <id> [--attended-by <name>]`: Return an already restarted and admitted member.
- `carlos system group status --config ie.json --transaction <id> [--attended-by <name>]`: Read the saved journal without contacting AWS.
- `carlos system group abandon --config ie.json --transaction <id> [--attended-by <name>]`: Close a transaction that has no group write intent.
- `carlos system group close-lost --config ie.json --transaction <id> [--attended-by <name>]`: Close an active transaction after confirming that its member is gone. Record failure.
- `carlos system group cancel-drain --config ie.json --member i-0abc --transaction <id> [--attended-by <name>]`: End a failed drain of this member: drain --cancel on the box, which lifts the fence.
- `carlos system group probe start --config ie.json --member i-0abc [--attended-by <name>]`: Observe an unchanged member leaving and returning without a lifecycle hook.
- `carlos system group probe resume --config ie.json --transaction <id> [--attended-by <name>]`: Resume from the durable journal and current provider state.
- `carlos system group probe status --config ie.json --transaction <id> [--attended-by <name>]`: Read the saved journal without contacting AWS.
- `carlos system group probe abandon --config ie.json --transaction <id> [--attended-by <name>]`: Close a transaction that has no group write intent.
- `carlos system group probe close-lost --config ie.json --transaction <id> [--attended-by <name>]`: Close an active transaction after confirming that its member is gone. Record failure.

### carlos move

Moves into or out of an active high availability region are refused before staging, stopping or other move state is written. Imports into an active high availability region are refused before import data is written. An immutable high availability record remains refused even after the region setting is turned off. Static records are exempt only from this new regional refusal. Existing seed, runtime, shape and immutable-record refusals still apply. Operations that already started can finish or be cleaned up.

Moves one instance to another region. The instance keeps serving while its
data is copied, then goes offline for the cut. If the new region cannot start
it, the move takes it back to where it was, on its own.

Moves are off unless the console runs with `CARLOS_MOVES_PHASE1` on. Against
any other console, `carlos move` sends nothing. Run it as yourself, not as
root.

```sh
carlos move --host <host> --to <region> [--manual-cut] [--no-wait]
carlos move status  --host <host> [--wait]
carlos move cut     --host <host>
carlos move abort   --host <host>
carlos move resolve --host <host> --retry
carlos move resolve --host <host> --declare-lost <box>
```

`carlos move`, `cut`, `abort` and `resolve` wait until the move ends unless
you pass `--no-wait`. `carlos move status` reads the move once; with `--wait`
it waits too, which picks a wait back up after a disconnect. `--manual-cut`
stops once the move is ready, and `carlos move cut` starts the cut.
`--app` and `--account` name the instance's app and account, as for
`carlos instances`.

`--declare-lost <box>` declares the move's target box lost, for a box that
will not come back. It needs the console's host claim. It reads the box
through your own AWS credentials and refuses unless AWS shows it stopped or
terminated. It says what the declaration loses, and you type the host name
to confirm.

| exit code | meaning |
|---|---|
| `0` | the move finished, the console accepted a command given `--no-wait`, or `status` found the move still under way |
| `3` | the move rolled back or was aborted |
| `4` | the move needs an operator: it is stuck, waiting for a box, or ready for a manual cut, or its outcome was not recorded |
| `5` | refused, by the console or before anything was sent |
| `1` | the console could not be reached, or answered with an error |

Operators who are members of the instance's account.

`carlos move offline` moves one instance with planned downtime. It is for operators. `run` carries a move through every step. Each other verb does one step and says which verb comes next.

```sh
carlos move offline run    --host <host> --to <region>
carlos move offline run    --host <host> --resume <move-id>
carlos move offline status --host <host>

carlos move offline stage  --host <host> --to <region>
carlos move offline start  --host <host> --to <region>
carlos move offline seal   --host <host>
carlos move offline flip   --host <host>
carlos move offline open   --host <host>
carlos move offline finish --host <host>
carlos move offline abort  --host <host>
```

The instance is offline from `start` until `open`. Until `open`, `abort` puts it back where it was with nothing lost. After `open`, moving it back is a new move.

`run` copies the instance’s data while it still serves, then takes it offline and runs `start`, `seal`, `flip` and `open` in turn. Once the instance answers in the new region, it runs `finish`. It prints one line per step with the time, and an indented line when the console starts waiting on a box:

```text
$ carlos move offline run --host shop.example.com --to uk
06:12:03Z  stage    sent, accepted
Moving shop.example.com from Dublin (IE) to London (UK). Move mv_7kq2xw5rbt3yfn6hd4jm2pcsea.
06:12:31Z  stage    1204 of 1204 objects (48.2 of 48.2 MB)
06:12:31Z  stage    sent, accepted
06:12:38Z  stage    1204 of 1204 objects (48.3 of 48.3 MB)
06:12:38Z  start    sent, accepted. Offline from now.
  Waiting for box-1 in Dublin (IE) to confirm it has stopped shop.example.com. shop.example.com is offline.
06:12:58Z  seal     sent, accepted
06:13:40Z  flip     sent, accepted
06:13:52Z  open     sent, accepted
06:13:55Z  check    https://shop.example.com/ answered 200
06:13:56Z  finish   sent, accepted
06:14:31Z  finish   sent, accepted
Moved. shop.example.com is served from London (UK). It was offline for 74 seconds.
```

Before `open`, if a step fails or takes too long, `run` moves the instance back and exits 3. `--max-offline` sets how long the instance may stay offline before that happens (15 minutes by default). After `open`, `run` never moves it back. If the instance does not answer within 2 minutes of `open`, `run` stops with exit 4 and leaves `finish` to you.

`--no-finish` stops once the instance is served from the new region, so you can check it before `finish` cleans up the old one. `--probe-path` is the path `run` checks after `open` (`/` by default). `--log` also writes every line to a file.

The first Ctrl-C before `open` moves the instance back. A second one stops watching and leaves the move running. After `open`, Ctrl-C only stops watching.

On Linux and macOS a dropped SSH connection does not stop `run`. If `run` stops for any other reason, the move waits where it is, even while the instance is offline. Run `status` first. Then use `run --resume <move-id>` to carry the move on from where it stands, or, before `open`, `abort` and then `finish` to move it back. Without `--resume`, `run` refuses a host that already has a move.

`run` ends with one of these exit codes:

| exit code | meaning |
|---|---|
| `0` | the move finished, or is open with `--no-finish` |
| `3` | the instance was moved back |
| `4` | `run` stopped, and you decide what comes next |
| `5` | refused before anything was written: by the console, at the first status read or the first stage (`--resume` included), or by `carlos` itself (run as root, or with no console) |
| `1` | the console could not be reached or answered with an error, or the `--log` file could not be opened |

`status` leads with the state, then shows the move, how long the instance has been offline when that applies, how long it has been in this step, and the one command forward and the one back:

```text
$ carlos move offline status --host shop.example.com
Ready to open
  move        mv_7kq2xw5rbt3yfn6hd4jm2pcsea, Dublin (IE) to London (UK)
  offline     1 min 2 s, since 06:12:38Z
  this step   4 s
  forward     carlos move offline open --host shop.example.com
  back        carlos move offline abort --host shop.example.com
```

While the console waits on a box, a `waiting` row says what for, and the forward command ends with “when ready”. Under the block, `status` lists each item the move checks and each box’s report.

`stage` comes before `start`. It copies the instance's data to the region it moves to while the instance keeps serving, and each time it runs it copies only what is new. The more it has copied, the less is left to copy while the instance is offline. `start` is refused until the latest `stage` has finished. Until `start`, `abort` removes the staged copy and the instance is never offline.

`stage` fails if the instance's backup cannot be restored, or if either region still holds a copy from another move. The instance keeps serving, and `status` says what was found.

`stage` and `start` refuse an offline move when a box in the target region still holds a live link for the instance from an earlier time it ran there, or has more live links than its report can carry. The refusal names the box and says what it found.

## On the host

These are what systemd starts. You will rarely type them, but knowing what
they do explains most of what happens between a promote and a URL changing.

### carlos edge

The front door. TLS and ACME, and the proxy that maps a hostname to whatever
is serving it. One per box, started by `carlos-edge.service`.

```sh
carlos edge --dev --http :8080
```

`--dev` serves plain HTTP with no TLS or ACME, which is how you run it on a
laptop. `--fallback` redirects unknown hostnames somewhere (an apex marketing
site, usually) instead of returning the plain 404.

### carlos agent

Edge, the hibernation activator, release adoption and the status tick, in one
process per host. This is what a box actually runs; `carlos edge` alone is
the proxy without any of the rest.

### carlos adopt

One release-adoption pass: read each route's channel, resolve what that
channel points at, fetch it if the box does not have it, and swap the
symlink. The hourly timer runs this verb.

```sh
carlos adopt
```

Adoption swaps a symlink, and on its own it does not restart anything. A
long-running unit keeps serving the old build until something cycles it, and
a hibernating tenant picks the new one up when it next wakes — so the order
that works is promote, then adopt, then restart. A route that names its
owning unit is the exception: adoption cycles that one itself, and rolls the
adoption back if the restart fails, so the version header never claims a
build the process is not serving.

`--restart-only` and `--config-only` are the narrower passes the agent asks a
root-side unit to run for it, since the agent can request a pass but cannot
write to `/etc` or restart units itself.

### carlos instance-control

The root half of isolated exec. `carlos-instance-control.socket` activates
it when the agent connects; it starts, stops and sweeps the
`carlos-instance*@` units for the agent, sets each host's memory tier on
its slice before a start, and runs the isolation probe at start and every
five minutes. It accepts a connection only from the edge unit's own main
process. Not for operators: there is nothing to type.

It stays up once the first wake has started it, so it has to be restarted
whenever the platform binary changes; `carlos system update` does that, and
a hand roll must too. A box checks both ends: the service refuses to be
ready while the binary it runs is no longer `/opt/carlos/carlos`, and the
agent refuses to wake isolated instances while the service reports another
build than its own, or none. Either way the reason in `carlos logs` ends
with `restart carlos-instance-control.service`.

### carlos mailer

The box-local mailer. An instance of an app switched to platform mail
submission sends a message by `POST /v1/mail` on its own control socket;
the agent stamps it with that socket's route and hands it to this process,
which checks the sender's From, pause, daily cap and rate, and sends it
through SES as the region's dedicated IAM user. No instance holds a sending
credential.

`carlos mailer serve` is what `carlos-mailer.service` runs, as its own user,
`carlos-mailer`. Not for operators: there is nothing to type.
`carlos-mailer.socket` listens only once an operator has written the key to
`/etc/carlos-mailer/keys`, and the mailer admits only the agent's own main
process.

### carlos pusher

The box-local service that sends push notifications. An app instance sends an
Apple push notification to its own box with `POST /v1/push`. The agent adds
the box's route and hands the request to this service. The service checks the
app's permission and the instance's rate limit, signs the notification with
the Apple signing key, and sends it to Apple. No instance holds an Apple
credential.

`carlos pusher serve` is what `carlos-pusher.service` runs, as its own user,
`carlos-pusher`. Not for operators: there is nothing to type.
`carlos-pusher.socket` listens only once an operator has written the key and
then the permission file, `/etc/carlos-pusher/apns.conf`, and the service
admits only the agent's own main process.

### carlos instance-exec

The first thing an isolated instance unit runs. It reads the launch file
the agent wrote into the instance's directory and starts the host's live
link with exactly the arguments and environment in it, refusing anything
that is not the platform's own live link. It then stays on as the
instance's first process: it passes stop signals on to the app, cleans up
exited processes, and exits with the app's status, so an app with no
signal handling still stops cleanly.
`ExecStart=` of the four instance templates.

### carlos instance-exit

`ExecStopPost=` of the four instance templates. It leaves an advisory
exit record in the instance's run directory from the four variables
systemd provides; the agent proves termination from the unit's state and
its cgroup, not from this file.

### carlos instance-stop

`ExecStop=` of the run, generation and sidecar templates, run as root. It
sends the unit's main process one SIGTERM, waits up to 18 seconds for it to
exit, then sends SIGKILL. systemd passes it `$MAINPID`, and it signals only
a process in the unit's own cgroup.

### carlos instance-probe

The isolation probe, run under the same namespace text as the instance
templates. From inside it checks what a tenant would see: only its own
directories, only its own pid, a read-only cgroupfs, no `/etc/carlos`, a
symlink that is not followed, and a metadata service that a packet filter
refuses. It prints a verdict; `carlos-instance-control` reads it and
refuses to start isolated instances until every line passes.

### carlos ops

Box operations, run by a timer or by an operator standing on the box.
`litestream` regenerates the replication config from the registry and the
data directory, printing `changed` or `unchanged` so the caller knows whether
to restart replication. `restore-verify` restores every configured replica
from S3 and integrity-checks it. `hibernate-verify` does the same drill for
the replicas the config does not name — hibernating instances, whose
replication belongs to the activator — and publishes a per-host verdict to
the deployment bucket so you can read it off-box.

```sh
carlos ops restore-verify
```

`ha-generations` recovers a region HA host whose wake was refused
(`ha_generation_refused`). Run it on a box as the carlos user. `list <host>`
shows the host's head.json, each storage generation with its last usable
transaction (where a start from it would begin), and its lock.
`verify <host> --gen <g-N>` restores one
generation into a temporary file, integrity-checks it and removes the file.
Both only read. `point <host> --gen <g-N> --accept-loss-after <txid>` copies
that generation into a new one and points the host at the copy. The
generation must be the one head.json names or one in its history. Point
permanently gives up every transaction after `<txid>`, which must be that
generation's last usable transaction. It runs the same verify first. Without
`--yes` it is a dry run: it prints what is lost and what it would write and
copy, in order, and writes nothing. An upload that arrives late in the old
generation is not in the copy. If point stops before it writes head.json,
what the host starts from has not changed. If it stops at any step, run
`list` again. If a box has started the host since, do not point again: that
would give up its new writes. Otherwise point at the generation the message
names.

```sh
carlos ops ha-generations point shop.example.com --gen g-00000000000000000005 --accept-loss-after 120
```

`allow-start` is for an instance that was not started because its backup
holds newer files that a restore would leave out. Run it on a box as the
carlos user. It only reads: it prints those files, what they show about which
box wrote them, and who holds the instance's lock. With `--dir <new directory>`
it also makes two databases to look at, each with a code: the newest copy, and
the newest without that snapshot or a later one. With
`--copy <set-aside/folder>` it says whether that copy of the backup is whole. It
never says that a start is safe. What to do next is in `docs/refused-backup-runbook.md`.

```sh
carlos ops allow-start shop.example.com --dir /data/allow-start-1
```

- `plain-probe`: check, from this box, that its data bucket takes daily copies
  and refuses to change or delete them. Saves the result in the bucket for
  plain-verify to read.
- `plain-verify`: check a data bucket's settings and its latest probe, then
  approve it for daily copies for 35 days. Run it from an operator shell.

## Everything else

`carlos help` belongs to all three roles above.

### carlos help

Prints the command list, grouped the way this page is. It goes to stdout and
exits 0, so `carlos help | less` works. A bare `carlos` with no arguments
prints the same text on stderr and exits 2, because that one is a mistake.

## carlos apps source pull

Download the source saved when you kept this app. Later deployments do not update it.

```sh
carlos apps source pull --console '<console-origin>' --account-id '<sqid>' --app '<app>'
carlos apps source pull --console '<console-origin>' --account '<name-or-sqid>' --app '<app>' --output '<path>'
```
