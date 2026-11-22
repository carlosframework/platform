# Store versioning copy deck

**Status: copy-reviewed, round 1** (Astra, as Luna is refused on this account: `docs/superpowers/notes/copy-luna-store-versioning.md`). Strings added by code review round 1's fixes are checked in round 2.
Spec: `docs/superpowers/specs/2026-11-22-store-versioning-design.md`.

The text lives in two maps: `storeVersioningCopy` (`store_versioning.go`, the CLI) and `versioningCopy` (`internal/console/store_versioning_copy.go`, the console's refusals and audit rows). This deck is generated from them, so apply edits to the map and regenerate. The docs pages (`docs/site/cli.md` `#### carlos store versioning`, `versions`, `restore`, the `--store-versioning` paragraph under `carlos instances`, the versioning sentence in `docs/site/media-conversion.md`), the `--store-versioning` flag help and enable line in `instances_cli.go`, and the module's `store_versioning` variable description and README paragraph are in scope for the same review.

`%s` and `%d` are filled in by the code.

## CLI (`storeVersioningCopy`)

| key | text |
|---|---|
| `cli.versioning.usage` | usage: carlos store versioning <on\|status> --app <a> [--environment <e>] [--keep-days <n>] |
| `cli.versioning.store_usage` |   versioning <on\|status> --app <a> [--environment <e>] [--keep-days <n>]<br>                          keep old versions so you can undo deletes and<br>                          overwrites. Keep them for 30 days unless<br>                          --keep-days sets a longer period. Once on, it<br>                          stays on.<br>  versions --app <a> --key <key> [--after <id>] [--environment <e>]<br>                          list one object's versions, newest first.<br>  restore --app <a> --key <key> --version <id> [--environment <e>]<br>                          make an old version current again. Nothing is deleted. |
| `docs.cli.store_versioning` | Keep old versions so you can undo deletes and overwrites. Keep them for 30 days unless --keep-days sets a longer period. Once on, it stays on. |
| `cli.versioning.flag_app` | app whose store to use |
| `cli.versioning.flag_env` | config environment whose store to use (default: the app's own) |
| `cli.versioning.flag_keep` | days to keep old versions, from 30 to 365 (default: the store's current setting, or 30 if unset); can't be lowered |
| `cli.versioning.flag_key` | the object's key (name) |
| `cli.versioning.flag_version` | the version to make current again (from carlos store versions) |
| `cli.versioning.flag_after` | list the versions older than this one (from the more line of the last page) |
| `cli.versioning.flag_create` | keep old versions of this store's objects from the start (see carlos store versioning) |
| `cli.versioning.flag_create_kd` | days to keep old versions, from 30 to 365 (default 30); implies --versioning |
| `cli.versioning.bad_keep_days` | --keep-days must be from 30 to 365 |
| `cli.versioning.old_console` | this console is older than store versioning, so this command stopped before provisioning. Ask your deployment operator to upgrade it, then run this command again |
| `cli.instances.old_console` | this console is older than store versioning, so it did not turn on --store-versioning. Ask your operator to upgrade the console, then run this again |
| `cli.versioning.on` | versioning  on |
| `cli.versioning.off` | versioning  off |
| `cli.versioning.never` | versioning  never turned on |
| `cli.versioning.keep` | keep        old versions for %d days |
| `cli.versioning.bucket_ok` | bucket      in place |
| `cli.versioning.bucket_pending` | bucket      set when the store is provisioned |
| `cli.versioning.bucket_stale` | bucket      not set yet. Run the same command again |
| `cli.versioning.bucket_foreign` | bucket      changed: it has a lifecycle rule this platform didn't write |
| `cli.versioning.status_line_on` |   versioning: on, old versions kept %d days |
| `cli.versions.none` | no versions of %s |
| `cli.versions.header` | VERSION⇥MODIFIED⇥SIZE⇥STATE |
| `cli.versions.current` | current |
| `cli.versions.old` | old |
| `cli.versions.deleted` | deleted |
| `cli.versions.more` | more: run the same command with --after %s |
| `cli.restore.done` | restored  %s<br>from      %s<br>new       %s |
| `cli.versioning.unreadable` | store versioning: can't read the response: %w |
| `cli.versioning.need_key` | --key is required |
| `cli.versioning.need_version` | --version is required |

## Console (`versioningCopy`)

| key | text |
|---|---|
| `versioning.not_configured` | store versioning isn't switched on for this deployment (CARLOS_STORE_VERSIONING) |
| `versioning.claims_console` | store versioning isn't available on this console while host claims are on |
| `versioning.unsupported` | this deployment's storage service doesn't support bucket versioning |
| `versioning.no_store` | %s has no store here; run carlos store create --app %s --versioning |
| `versioning.no_bucket` | this store has no bucket yet |
| `versioning.bad_keep_days` | old versions must be kept for 30 to 365 days |
| `versioning.keep_days_lowered` | this store keeps old versions for %d days; you can't lower that setting |
| `versioning.permanent` | versioning can't be turned off once it is on; old versions still expire after the store's retention period |
| `versioning.person_only` | sign in as a person to turn versioning on; a service credential can't do it |
| `versioning.in_use_by_media` | this store is set up for media conversion or browser uploads, and both need versioning off |
| `versioning.lifecycle_in_use` | the bucket has a lifecycle rule this platform didn't write; ask your deployment operator to remove it, then run this again |
| `versioning.bucket_failed` | versioning is recorded, but the bucket wasn't changed; run the same command again |
| `versioning.create_existing` | this store already exists; turn versioning on with carlos store versioning on |
| `versions.no_key` | name the object with --key |
| `versions.bad_key` | %q isn't an object key |
| `versions.not_versioned` | this store has never had versioning on, so it keeps no old versions |
| `restore.not_enabled` | versioning isn't enabled on this store's bucket; run carlos store versioning on for this store, then try again |
| `restore.no_version` | object %s has no version %s; list its versions with carlos store versions |
| `restore.delete_marker` | version %s marks a delete, so it holds nothing to restore |
| `restore.already_current` | version %s is already the current one |
| `restore.too_large` | version %s is larger than 5 GiB (gibibytes), so restore can't copy it |
| `restore.writes_denied` | this store refuses uploads because its plan's storage is full; you can't restore into it until space is available |
| `restore.failed` | object %s may not have been restored; check its current version with carlos store versions before trying again |
| `audit.versioning_on` | turned versioning on%s, keeping old versions for %d days (cli) |
| `audit.restore` | restored %s from version %s%s (cli) |
