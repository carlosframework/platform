You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run any skill or start any server, and do not modify files. You are writing a review report.

House rules (Paul's): plain, direct, short sentences; no jargon left undefined; no em dashes or en dashes; no throat-clearing; second person ("you") is fine; tell the reader what to do rather than explaining the design; facts must stay exactly as given (do not add or drop technical claims). Code identifiers, flags, env vars and the `%s`/`%d` placeholders stay as written. CLI status lines are label and value pairs aligned in two columns (`versioning  on`); keep that shape. Refusal messages are lowercase-first sentences without a final period, as the console's other refusals are.

Context: CARLOS platform, object storage. A store is a bucket an app owns. This change lets an owner turn on versioning: deletes and overwrites keep the old bytes as old versions for 30 days (30 to 365, can be raised, never lowered) on a platform lifecycle rule, the app's own credential cannot delete old versions or change the setting, `off` suspends versioning but keeps existing old versions until they expire, `carlos store versions` lists one object's versions, `carlos store restore` copies an old version back as the current one and deletes nothing. A versioned store can't use media conversion or browser uploads. The deployment switches it on with `store_versioning = true` in the region-host module and `CARLOS_STORE_VERSIONING=1` on the console; AWS S3 only.

Strings (key: text). Multi-line values show line breaks as <br>.

cli.versioning.usage: usage: carlos store versioning <on\|off\|status> --app <a> [--environment <e>] [--keep-days <n>]
cli.versioning.store_usage:   versioning <on\|off\|status> --app <a> [--environment <e>] [--keep-days <n>]<br>                          keep old versions of the store's objects, so a<br>                          delete or an overwrite can be undone. Old versions<br>                          are kept 30 days unless --keep-days says longer.<br>  versions --app <a> --key <key> [--environment <e>]<br>                          list one object's versions, newest first.<br>  restore --app <a> --key <key> --version <id> [--environment <e>]<br>                          make an old version current again. Nothing is deleted.
docs.cli.store_versioning: Keeps old versions of the store's objects, so a delete or an overwrite can be undone. Old versions are kept 30 days unless --keep-days says longer.
cli.versioning.flag_app: app whose store to version
cli.versioning.flag_env: the config environment whose store to act on (default: the app's own)
cli.versioning.flag_keep: days to keep old versions, from 30 to 365 (default 30, or the store's current setting); can't be lowered
cli.versioning.flag_key: the object's key
cli.versioning.flag_version: the version to make current again (from carlos store versions)
cli.versioning.flag_create: keep old versions of this store's objects from the start (see carlos store versioning)
cli.versioning.flag_create_kd: days to keep old versions, from 30 to 365 (default 30); implies --versioning
cli.versioning.on: versioning  on
cli.versioning.off: versioning  off
cli.versioning.never: versioning  never turned on
cli.versioning.keep: keep        old versions for %d days
cli.versioning.off_note: note        versions from before still expire after %d days
cli.versioning.bucket_ok: bucket      in place
cli.versioning.bucket_pending: bucket      set when the store is provisioned
cli.versioning.bucket_stale: bucket      not set yet. Run the same command again
cli.versioning.bucket_foreign: bucket      changed: it has a lifecycle rule this platform didn't write
cli.versioning.status_line_on:   versioning: on, old versions kept %d days
cli.versioning.status_line_of:   versioning: off; versions from before expire after %d days
cli.versions.none: no versions of %s
cli.versions.header: VERSION\tMODIFIED\tSIZE\tSTATE
cli.versions.current: current
cli.versions.old: old
cli.versions.deleted: deleted
cli.restore.done: restored  %s<br>from      %s<br>new       %s
cli.versioning.unreadable: store versioning: unreadable response: %w
cli.versioning.need_key: --key is required
cli.versioning.need_version: --version is required
versioning.not_configured: store versioning isn't switched on for this deployment (CARLOS_STORE_VERSIONING)
versioning.claims_console: store versioning isn't available while host claims are on
versioning.unsupported: this deployment's storage backend can't version buckets
versioning.no_store: %s has no store here. Run carlos store create --app %s --versioning
versioning.no_bucket: this store has no bucket yet
versioning.bad_keep_days: keep days must be from 30 to 365
versioning.keep_days_lowered: this store keeps old versions for %d days, and that can't be lowered
versioning.in_use_by_media: this store is set up for media conversion or browser uploads, and both need versioning off
versioning.lifecycle_in_use: the bucket has a lifecycle rule this platform didn't write. Remove it, then run this again
versioning.bucket_failed: versioning is recorded, but the bucket wasn't changed. Run the same command again
versioning.create_existing: this store already exists. Turn versioning on with carlos store versioning on
versions.no_key: name the object with --key
versions.bad_key: %q isn't an object key
versions.not_versioned: this store has never had versioning on, so it keeps no old versions
restore.no_version: %s has no version %s among its newest 100
restore.delete_marker: version %s marks a delete, so it holds nothing to restore
restore.already_current: version %s is already the current one
restore.too_large: version %s is over 5 GiB, which restore can't copy
restore.writes_denied: this store refuses uploads while its plan's storage is full, so nothing can be restored into it
restore.failed: %s wasn't restored, and nothing changed. Try again
audit.versioning_on: turned versioning on%s, keeping old versions %d days (cli)
audit.versioning_off: turned versioning off%s (cli)
audit.restore: restored %s from version %s%s (cli)

instances.flag_store_versioning (flag help, `carlos instances enable`): version every private store made from now on, keeping old versions 30 days (see carlos store versioning); --store-versioning=false turns the policy off
instances.enable_line (printed after enable when the policy is on):   every new private store keeps old versions for 30 days
infra.variable_store_versioning (Terraform variable description): Let this host's role version the buckets under store_bucket_prefix, keep their old versions on a platform lifecycle rule, list and copy old versions back for a restore, and delete every version when a versioned store is destroyed. Off by default: the role gets no new grant, and the store user boundary never changes either way. Set it only on the box that runs the console, together with CARLOS_STORE_VERSIONING=1 on the console. Requires a dedicated store_bucket_prefix ending in -store-, such as carlos-store-, that none of the deployment, data or sibling staging buckets start with and that does not overlap managed_fleet_bucket_prefix.
infra.readme_store_versioning (region-host README paragraph): `store_versioning = true` lets this host’s role version the buckets under `store_bucket_prefix`: turn versioning on or off, write the platform’s one lifecycle rule that removes old versions after the store’s retention, list old versions, copy one back for a restore, and delete every version when a versioned store is destroyed. Store users get none of this, and their own policy denies every action that deletes a version or changes a bucket’s versioning, lifecycle or policy. It is off by default, so a deployment that has not switched it on plans no change. Set it on the console’s box only, along with `CARLOS_STORE_VERSIONING=1` on the console. Like `store_conversion`, it needs a dedicated `store_bucket_prefix` ending in `-store-`.
docs.media_conversion_versioning (sentence in docs/site/media-conversion.md): A store with [versioning](/docs/cli#carlos-store-versioning) on, or ever turned on, never passes: S3 can't turn versioning off again, only suspend it. So turning versioning on is final for conversion and browser uploads on that store, and `carlos store versioning on` refuses a store that already uses either.
docs.cli_instances_store_versioning (paragraph in docs/site/cli.md under carlos instances): `--store-versioning` versions every private store made from then on, keeping old versions for 30 days (see [carlos store versioning](#carlos-store-versioning)). Its bucket is versioned before the new instance gets a credential. Stores made before it keep their setting. `--store-versioning=false` turns the policy off for stores made later; it changes no existing store.

docs.cli_store_versioning_sections (docs/site/cli.md, three sections; review each paragraph, key them D1, D2, ... in order):

#### carlos store versioning

```sh
carlos store versioning on --app hello
carlos store versioning status --app hello
carlos store versioning off --app hello
```

Keeps old versions of the store's objects, so a delete or an overwrite can be undone. Old versions are kept 30 days unless `--keep-days` says longer.

With versioning on, a delete leaves the object's old versions behind and an overwrite keeps the bytes it replaced. Each old version is kept for 30 days after it stopped being current, then the platform's own lifecycle rule removes it. `--keep-days` sets from 30 to 365 days. You can raise it later, but never lower it.

The store's own credential, the one your app holds, can't delete an old version, change the lifecycle rule, suspend versioning or write a bucket policy. So a bug in your app or a stolen credential can delete or overwrite objects, but you can still get them back for the next 30 days.

`status` reads the bucket and says whether it matches what you asked for:

```text
versioning  on
keep        old versions for 30 days
bucket      in place
```

`off` suspends versioning. Versions that already exist are still kept until they expire. Only objects written after `off` lose their protection. Turning versioning on or off needs a person signed in: a service credential can't do it.

To version a store from the start, pass `--versioning` (and optionally `--keep-days`) to `carlos store create`. Its bucket is versioned before the first credential is delivered. For [private storage](#carlos-instances), `carlos instances enable --store-versioning` versions every private store made after it. Stores that already exist keep their setting; turn each one on with `--environment`.

`carlos store status` shows a versioning line when a store has ever had it on.

Old versions take up space, so they count towards the store's size, its usage and its plan's storage limit, the same as current objects.

Versioning works only where the deployment has turned it on: the operator applies `store_versioning = true` in the `region-host` module and sets `CARLOS_STORE_VERSIONING=1` on the console. It needs AWS S3: the console refuses to start with it set alongside `CARLOS_STORE_ENDPOINT`. A versioned store can't use [media conversion](/docs/media-conversion) or browser uploads.

#### carlos store versions

```sh
carlos store versions --app hello --key uploads/a1b2.bin
```

Lists one object's versions, newest first, at most 100:

```text
VERSION                           MODIFIED              SIZE     STATE
Wq3sVh1Hq2v7m4H0eS0pR8yIEwq0vM8A  2026-11-22 10:04 UTC  -        deleted
3HL4kqtJlcpXroDTDmJ.rmSpXd3dIbrH  2026-11-21 18:30 UTC  4.0 MiB  old
```

`deleted` is the marker a delete leaves. It holds no bytes.

#### carlos store restore

```sh
carlos store restore --app hello --key uploads/a1b2.bin --version 3HL4kqtJlcpXroDTDmJ.rmSpXd3dIbrH
```

Makes an old version current again by copying it, so the version it replaces is kept like any other. Nothing is deleted. A deleted object comes back the same way: restore the version before the delete. Restore refuses a delete marker, the version that is already current, a version over 5 GiB, and a store that refuses uploads because its plan's storage is full.

Answer ONLY with a Markdown table: key | verdict (keep/change) | new text (full, if changed) | why. Then a "Flags" list for any fact conflict or unclear term (or "none").
