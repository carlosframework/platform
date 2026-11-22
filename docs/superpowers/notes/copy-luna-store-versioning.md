# Copy pass, store versioning (delegated review, Paul 2026-10-25)

The repo's copy reviews use Luna (`gpt-6-luna`). This Codex account refuses it (`The 'gpt-6-luna' model is not supported when using Codex with a ChatGPT account`), so this pass ran on Astra (`gpt-6-astra`, effort high, `codex exec -s read-only`) with the Luna brief, `docs/superpowers/notes/copy-luna-brief-store-versioning.md`, as Rastrillo did (rastrillo/rastrillo #375).

## What was applied

Applied as suggested, except:
- **Every `off` string and paragraph is gone**, not reworded. Code review round 1 cut `off` (decision 3), which also answers the copy flags "Suspension and protection" and "Recovery guarantee". D3 now promises recovery "for as long as their old versions are kept", not "for the next 30 days".
- **`cli.versioning.status_line_on` keeps the `label: value` form.** It is a line inside `carlos store status`, whose neighbours (`size:`, `environment:`) use that form. The two-column shape is for `carlos store versioning status`.
- **`restore.failed`** was not "nothing changed": a lost response after a successful copy would make that untrue (flag "Failure guarantee"). It now reads "%s may not have been restored; run carlos store versions to check, then try again".
- **`restore.no_version`** dropped "among its newest 100": restore now finds any version by id (code round 1 P1).
- **`versioning.lifecycle_in_use`** now says who acts: "ask your deployment operator to remove it, then run this again" (flag "Lifecycle recovery").
- **D6** names the full command for an existing private store (flag "Incomplete command").
- **D9 and the media sentence** say "a store that has ever had versioning on" (flag "Permanent incompatibility").
- **`versioning.claims_console`** reads "isn't available on this console while host claims are on". "Store user boundary" and "sibling staging buckets" stay in the operator-facing module text, where those are the module's own variable names.
- **New strings** written in the review's style, for the round 1 fixes: `versioning.permanent`, `versioning.person_only`, `restore.not_enabled`, `cli.versioning.bad_keep_days`, `cli.versioning.old_console`, `cli.instances.old_console`, `cli.versioning.flag_after`, `cli.versions.more`. They go through the round 2 copy check.

## Reply, whole

| key | verdict (keep/change) | new text (full, if changed) | why |
|---|---|---|---|
| cli.versioning.usage | keep | | Clear syntax. |
| cli.versioning.store_usage | change | `  versioning <on\|off\|status> --app <a> [--environment <e>] [--keep-days <n>]<br>                          keep old versions so you can undo deletes and<br>                          overwrites. Keep them for 30 days unless<br>                          --keep-days sets a longer period.<br>  versions --app <a> --key <key> [--environment <e>]<br>                          list one object's versions, newest first.<br>  restore --app <a> --key <key> --version <id> [--environment <e>]<br>                          make an old version current again. Nothing is deleted.` | Shorter, direct instructions. |
| docs.cli.store_versioning | change | Keep old versions so you can undo deletes and overwrites. Keep them for 30 days unless `--keep-days` sets a longer period. | Direct wording. |
| cli.versioning.flag_app | change | app whose store to use | Avoids using “version” as a verb for an option that also checks status or turns versioning off. |
| cli.versioning.flag_env | change | config environment whose store to use (default: the app's own) | Removes “act on.” |
| cli.versioning.flag_keep | change | days to keep old versions, from 30 to 365 (default: the store's current setting, or 30 if unset); can't be lowered | Makes the default's precedence clear. |
| cli.versioning.flag_key | change | the object's key (name) | Defines “key.” |
| cli.versioning.flag_version | keep | | Gives the source of the required value. |
| cli.versioning.flag_create | keep | | Clear effect and command reference. |
| cli.versioning.flag_create_kd | keep | | States the range, default and implied flag. |
| cli.versioning.on | keep | | Clear label and value. |
| cli.versioning.off | keep | | Clear label and value. |
| cli.versioning.never | keep | | Distinguishes suspension from never being enabled. |
| cli.versioning.keep | keep | | Clear label and value. |
| cli.versioning.off_note | change | `note        existing old versions still expire after %d days` | Replaces vague “versions from before.” |
| cli.versioning.bucket_ok | keep | | Short status value. |
| cli.versioning.bucket_pending | keep | | Explains when the setting takes effect. |
| cli.versioning.bucket_stale | keep | | Gives the next action. |
| cli.versioning.bucket_foreign | keep | | Identifies the conflict; see terminology flag. |
| cli.versioning.status_line_on | change | `  versioning  on, old versions kept %d days` | Uses the required two-column shape. |
| cli.versioning.status_line_of | change | `  versioning  off; existing old versions expire after %d days` | Uses two columns and replaces vague wording. |
| cli.versions.none | keep | | Clear empty state. |
| cli.versions.header | keep | | Clear table headings. |
| cli.versions.current | keep | | Clear state. |
| cli.versions.old | keep | | Clear state. |
| cli.versions.deleted | keep | | Explained in the command documentation. |
| cli.restore.done | keep | | Preserves aligned labels and all three values. |
| cli.versioning.unreadable | change | `store versioning: can't read the response: %w` | Uses a direct sentence and preserves error wrapping. |
| cli.versioning.need_key | keep | | Clear required flag. |
| cli.versioning.need_version | keep | | Clear required flag. |
| versioning.not_configured | keep | | Identifies the deployment setting. |
| versioning.claims_console | keep | | Clear refusal structure; “host claims” needs a definition. |
| versioning.unsupported | change | this deployment's storage service doesn't support bucket versioning | Replaces “backend” and “version” as a verb. |
| versioning.no_store | change | `%s has no store here; run carlos store create --app %s --versioning` | Keeps the refusal lowercase and gives the next action. |
| versioning.no_bucket | keep | | Clear refusal. |
| versioning.bad_keep_days | change | old versions must be kept for 30 to 365 days | Replaces the unclear noun phrase “keep days.” |
| versioning.keep_days_lowered | change | `this store keeps old versions for %d days; you can't lower that setting` | Names what cannot be lowered. |
| versioning.in_use_by_media | keep | | Names both incompatible features. |
| versioning.lifecycle_in_use | change | the bucket has a lifecycle rule this platform didn't write; remove it, then run this again | Preserves the action and refusal format; see flags. |
| versioning.bucket_failed | change | versioning is recorded, but the bucket wasn't changed; run the same command again | Preserves partial success and the recovery action. |
| versioning.create_existing | change | `this store already exists; turn versioning on with carlos store versioning on` | Preserves the next action and refusal format. |
| versions.no_key | keep | | Direct instruction. |
| versions.bad_key | keep | | Clear refusal with the rejected value. |
| versions.not_versioned | keep | | Explains why no old versions exist. |
| restore.no_version | change | `%s has no version %s among its newest 100 versions` | Makes the search limit explicit. |
| restore.delete_marker | keep | | Explains the marker without relying on jargon. |
| restore.already_current | keep | | Clear refusal. |
| restore.too_large | change | `version %s is larger than 5 GiB (gibibytes), so restore can't copy it` | Defines the unit and preserves the exact limit. |
| restore.writes_denied | change | this store refuses uploads because its plan's storage is full; you can't restore into it until space is available | Makes the condition and required remedy direct. |
| restore.failed | change | `%s wasn't restored, and nothing changed; try again` | Preserves the guarantee and refusal format; see flags. |
| audit.versioning_on | change | `turned versioning on%s, keeping old versions for %d days (cli)` | Adds the missing preposition. |
| audit.versioning_off | keep | | Clear audit action. |
| audit.restore | keep | | Clear audit action with placeholders preserved. |
| instances.flag_store_versioning | change | turn versioning on for every private store made from now on, keeping old versions for 30 days (see carlos store versioning); --store-versioning=false turns this policy off | Avoids “version” as a verb and preserves future-store scope. |
| instances.enable_line | keep | | Clear scope and duration. |
| infra.variable_store_versioning | change | Allow this host's role to turn bucket versioning on or off under store_bucket_prefix. Allow it to keep old versions using a platform lifecycle rule, list old versions, copy one back for a restore, and delete every version when a versioned store is destroyed. Off by default: the role gets no new permissions. The store user boundary does not change whether this is on or off. Set it only on the box that runs the console. Also set CARLOS_STORE_VERSIONING=1 on the console. Use a dedicated store_bucket_prefix ending in -store-, such as carlos-store-. No deployment, data or sibling staging bucket may start with that prefix. It must not overlap managed_fleet_bucket_prefix. | Splits long sentences and makes setup requirements direct; boundary terminology remains flagged. |
| infra.readme_store_versioning | change | Set `store_versioning = true` to let this host's role turn versioning on or off for buckets under `store_bucket_prefix`. The role can write the platform's one lifecycle rule, which removes old versions after the store's retention period. It can list old versions, copy one back for a restore, and delete every version when a versioned store is destroyed. Store users get none of these permissions. Their own policy denies every action that deletes a version or changes a bucket's versioning, lifecycle or policy. This setting is off by default. A deployment that has not switched it on plans no change. Set it only on the box that runs the console. Also set `CARLOS_STORE_VERSIONING=1` on the console. Like `store_conversion`, it requires a dedicated `store_bucket_prefix` ending in `-store-`. | Preserves the permissions and restrictions in shorter sentences. |
| docs.media_conversion_versioning | change | A store that has ever had [versioning](/docs/cli#carlos-store-versioning) turned on cannot use media conversion or browser uploads. S3 can only suspend versioning once it has been turned on. Turning versioning on permanently rules out both features for that store. `carlos store versioning on` refuses a store that already uses either feature. | Replaces “never passes” with the actual consequence. |
| docs.cli_instances_store_versioning | change | Use `--store-versioning` to turn versioning on for every private store made from then on. Old versions are kept for 30 days (see [carlos store versioning](#carlos-store-versioning)). Each bucket has versioning on before the new instance gets a credential. Existing stores keep their setting. Use `--store-versioning=false` to turn this policy off for stores made later. It changes no existing store. | Direct instructions with the timing and scope preserved. |
| D1 | change | Keep old versions so you can undo deletes and overwrites. Keep them for 30 days unless `--keep-days` sets a longer period. | Shorter, direct wording. |
| D2 | change | With versioning on, a delete leaves the object's old versions behind. An overwrite keeps the bytes it replaced. Old versions are kept for 30 days by default, counted from when they stopped being current. The platform's lifecycle rule then removes them. Use `--keep-days` to set this period from 30 to 365 days. You can raise it later, but never lower it. | Makes 30 days the default rather than an unconditional duration. |
| D3 | change | Your app's store credential can't delete an old version, change the lifecycle rule, suspend versioning or write a bucket policy. A bug in your app or a stolen credential can still delete or overwrite objects. You can get them back for the next 30 days. | Shortens the sentences while preserving the stated recovery claim; see flags. |
| D4 | change | Use `status` to read the bucket and check whether its settings match what you asked for: | Direct instruction. |
| D5 | change | Use `off` to suspend versioning. Existing versions are kept until they expire. Only objects written after `off` lose their protection. You must be signed in as a person to turn versioning on or off. A service credential can't do it. | Shorter sentences; the protection claim needs factual confirmation. |
| D6 | change | To turn versioning on when you create a store, pass `--versioning` and optionally `--keep-days` to `carlos store create`. The bucket has versioning on before the first credential is delivered. For [private storage](#carlos-instances), use `carlos instances enable --store-versioning` to turn versioning on for every private store made after that command. Existing stores keep their setting. Turn versioning on for each existing store with `--environment`. | Removes “version” as a verb and clarifies timing; the final instruction remains incomplete. |
| D7 | change | `carlos store status` shows a versioning line for any store that has ever had versioning on. | Replaces the ambiguous “it.” |
| D8 | change | Old versions count towards the store's size, its usage and its plan's storage limit, just like current objects. | Removes redundant explanation without dropping any accounting claim. |
| D9 | change | Versioning is available only when the deployment has turned it on. The operator must apply `store_versioning = true` in the `region-host` module and set `CARLOS_STORE_VERSIONING=1` on the console. Versioning requires AWS S3. The console refuses to start if both `CARLOS_STORE_VERSIONING=1` and `CARLOS_STORE_ENDPOINT` are set. A versioned store can't use [media conversion](/docs/media-conversion) or browser uploads. | Separates prerequisites and restrictions into short sentences. |
| D10 | keep | | Clear ordering and limit. |
| D11 | change | `deleted` marks a delete. It holds no bytes. | Explains the state without introducing another term. |
| D12 | change | Restore makes an old version current by copying it. The version it replaces is kept like any other. Nothing is deleted. To recover a deleted object, restore the version before the delete. Restore refuses a delete marker, the version that is already current, or a version larger than 5 GiB (gibibytes). It also refuses a store that blocks uploads because its plan's storage is full. | Splits the explanation and refusal conditions while preserving each claim. |

Flags

- **Suspension and protection:** D5 says only objects written after `off` lose protection. Confirm this covers objects already present when versioning is suspended, including any versions with a `null` version ID.
- **Recovery guarantee:** D3 promises recovery for the next 30 days. Confirm its scope when versioning is suspended or the store is destroyed.
- **Failure guarantee:** `restore.failed` says nothing changed. Confirm this is guaranteed for every failure that produces this message, including a lost response after a successful copy.
- **Permanent incompatibility:** D9's “versioned store” could mean only a store with versioning currently on. The media conversion paragraph says any store that has ever enabled versioning is permanently excluded.
- **Incomplete command:** D6's instruction to use `--environment` does not show the command or environment value needed to select an existing private store.
- **Undefined terms:** “host claims,” “store user boundary,” and “sibling staging buckets” need definitions. Standalone messages using “lifecycle rule” also need accessible wording or a linked explanation.
- **Lifecycle recovery:** `versioning.lifecycle_in_use` tells the reader to remove the rule without identifying how or who can do that. The supplied facts say the app's credential cannot change it.