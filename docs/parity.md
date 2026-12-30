# CLI and console parity

This page is generated from `parity/parity.tsv` and `parity/packages.tsv` by `make parity-doc`. Edit those files, then run `make parity-doc`.

## Counts

Only customer rows are counted. Rows outside customer parity appear at the end.

CLI rows are checked against the command registry (`parity/cli.tsv`).

| Status | Rows |
|---|---:|
| both | 50 |
| partial | 10 |
| gap | 82 |
| cli-only | 23 |
| console-only | 22 |
| Total | 187 |

## account

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| accounts-create | both | `accounts create` | `GET /accounts/new`<br>`POST /accounts/new` |  |  |
| accounts-list | both | `accounts list` | `GET /accounts` |  |  |
| services | both | `services create`<br>`services ls`<br>`services rotate`<br>`services revoke` | `GET /a/{sqid}/settings`<br>`POST /a/{sqid}/services/new`<br>`POST /a/{sqid}/services/rotate`<br>`POST /a/{sqid}/services/revoke` |  |  |
| cli-tokens | gap |  | `GET /settings`<br>`GET /auth/cli/tokens`<br>`POST /auth/cli/tokens/revoke` | [wp-cli-verbs](#wp-cli-verbs) | The CLI can only log itself out. |
| auth-login | cli-only | `auth login` |  |  | Signs this terminal in; the browser half is an auth row. |
| auth-identity | cli-only | `auth whoami`<br>`auth logout`<br>`auth default` |  |  | This terminal's own identity and default console. |
| account-delete | console-only |  | `POST /a/{sqid}/delete` |  | Deleting an account needs a passkey. |
| dpa-accept | console-only |  | `GET /a/{sqid}/settings`<br>`GET /a/{sqid}/settings/dpa`<br>`GET /a/{sqid}/settings/dpa.pdf`<br>`POST /a/{sqid}/dpa/accept` |  | An owner accepts the data processing agreement, and confirms with a passkey. |
| plan-keep | gap |  | `GET /a/{sqid}/plan/keep`<br>`POST /a/{sqid}/plan/keep` | [wp-cli-verbs](#wp-cli-verbs) | Choosing which apps to keep when a plan lapses. |
| getting-started | console-only |  | `POST /a/{sqid}/getting-started/hide`<br>`POST /a/{sqid}/getting-started/show`<br>`POST /a/{sqid}/getting-started/skip`<br>`POST /a/{sqid}/getting-started/done` |  | A checklist in the page. |
| nav-index | console-only |  | `GET /a/{sqid}/index`<br>`GET /a/{sqid}/apps/{app}/index`<br>`GET /a/{sqid}/apps/{app}/settings/index` |  | Phone navigation pages that list sections. |

## apps

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| apps-list | both | `apps list` | `GET /a/{sqid}/{$}`<br>`GET /a/{sqid}/apps/{app}` |  |  |
| apps-create | partial | `apps create` | `GET /a/{sqid}/apps/new`<br>`POST /a/{sqid}/apps/new`<br>`POST /a/{sqid}/apps/new/region` |  | The new app form has no place, control-plane or build-probe choice at create. |
| apps-place | both | `apps place` | `POST /a/{sqid}/apps/{app}/place`<br>`POST /a/{sqid}/fleets/{fleet}/place`<br>`GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| apps-region | both | `apps region` | `GET /a/{sqid}/apps/{app}/settings`<br>`GET /a/{sqid}/apps/{app}/settings/{section}`<br>`POST /a/{sqid}/apps/{app}/region` |  |  |
| apps-build-probe | gap | `apps build-probe` |  | [wp-settings](#wp-settings) |  |
| apps-swap | both | `apps set [--swap,--swap-concurrency]` | `POST /a/{sqid}/apps/{app}/swap`<br>`GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| apps-icon | both | `apps icon set`<br>`apps icon remove` | `POST /a/{sqid}/apps/{app}/icon`<br>`GET /a/{sqid}/apps/{app}/icon/{hash}` |  |  |
| apps-interactive | gap | `apps set [--interactive,--interactive-passkey,--interactive-owner-approval,--interactive-limit]`<br>`apps interactive` |  | [wp-settings](#wp-settings) |  |
| apps-copies | gap | `apps set [--copies]` |  | [wp-settings](#wp-settings) | The overview shows copy counts only. |
| apps-update-defaults | gap | `apps set [--instance-control,--default-updates,--default-major,--default-channel]` |  | [wp-settings](#wp-settings) | Instance pages set updates one instance at a time. |
| apps-delete | both | `apps delete` | `POST /a/{sqid}/apps/{app}/delete` |  |  |
| apps-restore | both | `apps restore` | `GET /a/{sqid}/trash`<br>`POST /a/{sqid}/trash/restore` |  |  |
| apps-ttl | partial | `apps ttl` | `POST /a/{sqid}/apps/{app}/extend` |  | The console extends by 1, 7 or 30 days; it cannot set any duration or shorten. |
| apps-keep | both | `apps keep` | `POST /a/{sqid}/apps/{app}/keep` |  |  |
| apps-source | both | `apps source pull` | `GET /a/{sqid}/apps/{app}/source` |  |  |
| apps-rename | gap |  | `POST /a/{sqid}/apps/{app}/rename` | [wp-cli-verbs](#wp-cli-verbs) | Rename before the first ship. |
| apps-control-plane-set | gap |  | `POST /a/{sqid}/apps/{app}/control-plane/set` | [wp-cli-verbs](#wp-cli-verbs) | The CLI sets it only at apps create. |
| apps-control-plane-clear | console-only |  | `POST /a/{sqid}/apps/{app}/control-plane/clear` |  | Needs a passkey. |
| apps-move-account | console-only |  | `POST /a/{sqid}/apps/{app}/move` |  | Moving an app to another account needs a passkey. |
| apps-purge | console-only |  | `POST /a/{sqid}/trash/delete` |  | Deleting from Trash now needs a passkey. |
| apps-production | console-only |  | `POST /a/{sqid}/apps/{app}/production` |  | Turning the production flag on or off needs a passkey. |
| apps-star | console-only |  | `POST /a/{sqid}/apps/{app}/star` |  | A browser list preference. |
| apps-account-review | console-only |  | `GET /a/{sqid}/apps/{app}/account-review` |  | A page that explains an account mismatch to the person in the browser. |
| media-convert | cli-only | `media convert`<br>`media status` |  |  | Apps call the conversion door; the CLI is how a person tries it. |

## billing

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| billing | console-only |  | `GET /a/{sqid}/billing`<br>`GET /upgrade`<br>`POST /a/{sqid}/billing/confirm`<br>`POST /a/{sqid}/billing/checkout`<br>`GET /a/{sqid}/billing/continue`<br>`GET /a/{sqid}/billing/done`<br>`POST /a/{sqid}/billing/change`<br>`POST /a/{sqid}/billing/renewal`<br>`POST /a/{sqid}/billing/portal`<br>`POST /a/{sqid}/billing/card`<br>`POST /a/{sqid}/billing/boxes`<br>`POST /a/{sqid}/billing/boxes/stop` |  | Payment goes through the Stripe pages in a browser. |

## config

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| env | both | `env set [--environment, existing bundle]`<br>`env unset`<br>`env list` | `GET /a/{sqid}/apps/{app}/settings/{section}`<br>`POST /a/{sqid}/apps/{app}/settings/environments` |  |  |
| env-new-bundle | gap | `env set [--environment, new bundle]` |  | [wp-settings](#wp-settings) | The form edits bundles that already exist. |
| env-environments | both | `env environments` | `GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| env-exec-delivery | gap | `env exec-delivery` |  | [wp-settings](#wp-settings) |  |
| env-sync | gap | `env sync` |  | [wp-settings](#wp-settings) |  |
| env-ownership | gap | `env adopt`<br>`env release`<br>`env fork` |  | [wp-settings](#wp-settings) |  |
| env-effective | gap | `env effective` |  | [wp-settings](#wp-settings) | Which config layer each of one route's keys comes from. The settings page shows each bundle, not one route's result. |
| env-digest | cli-only | `env digest` |  |  | Computes a digest on this machine. |
| secrets | both | `secrets set`<br>`secrets unset`<br>`secrets list` | `GET /a/{sqid}/apps/{app}/settings/{section}`<br>`POST /a/{sqid}/apps/{app}/settings/environments` |  | The browser seals the value before it is sent. |
| secrets-genkey | cli-only | `secrets genkey` |  |  | The private key must stay on this machine. |
| secrets-fingerprint | cli-only | `secrets fingerprint` |  |  | Reads a key file on this machine. |
| features-list | both | `features list` | `GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| features-set | gap | `features set` |  | [wp-settings](#wp-settings) | The Features section prints the CLI command. |

## data

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| run | gap | `run [without -it]` |  | [wp-db-run](#wp-db-run) |  |
| run-interactive | gap | `run [-it]`<br>`console` |  | [wp-terminal](#wp-terminal) | An interactive terminal needs a browser terminal design first. |
| db-query | gap | `db query` |  | [wp-db-run](#wp-db-run) |  |
| db-pull | gap | `db pull` |  | [wp-db-run](#wp-db-run) |  |
| door-keys | gap | `instances door-key create`<br>`instances door-key list`<br>`instances door-key revoke` |  | [wp-db-run](#wp-db-run) |  |
| instances-import | gap | `instances import`<br>`instances import commit`<br>`instances import abort` |  | [wp-import](#wp-import) |  |
| ledger-read | gap | `ledger list`<br>`ledger head` |  | [wp-settings](#wp-settings) |  |
| ledger-publish | gap | `ledger publish` |  | [wp-settings](#wp-settings) |  |
| ledger-write | cli-only | `ledger append`<br>`ledger blob` |  |  | Programmatic writes by the app or CI. |
| ledger-verify | cli-only | `ledger verify` |  |  | Verification runs on the client, by design. |

## domains

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| domains-list | both | `domains list [--app]` | `GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| domains-account | both | `domains list [--all]` | `GET /a/{sqid}/domains` |  | The account's domains, bought here and registered elsewhere, each with its addresses; list shows them too when no app resolves. |
| domains-account-page | console-only |  | `GET /a/{sqid}/domains/{domain}` |  | One domain's addresses, expiry and the records to set; the CLI list shows the addresses and expiry, and domains list --app the records. |
| domains-check-now | console-only |  | `POST /a/{sqid}/domains/check/{domain}` |  | Check now on a domain's page looks at its addresses' DNS at once; the CLI list shows the boxes' last reading and has no on-demand check. |
| domains-attach | both | `domains attach`<br>`domains detach` | `POST /a/{sqid}/apps/{app}/domains/attach`<br>`POST /a/{sqid}/apps/{app}/domains/detach` |  |  |
| domains-verify | partial | `domains verify` | `POST /a/{sqid}/apps/{app}/domains/attach` |  | There is no Verify button; attaching again verifies. |
| domains-buy | both | `domains check`<br>`domains buy` | `GET /a/{sqid}/domains/buy`<br>`POST /a/{sqid}/domains/buy/check`<br>`POST /a/{sqid}/domains/buy`<br>`GET /a/{sqid}/domains/purchases/{id}`<br>`GET /a/{sqid}/domains/purchases/{id}/status`<br>`GET /a/{sqid}/apps/{app}/domains/buy`<br>`POST /a/{sqid}/apps/{app}/domains/check`<br>`POST /a/{sqid}/apps/{app}/domains/buy`<br>`GET /a/{sqid}/apps/{app}/domains/purchases/{id}`<br>`GET /a/{sqid}/apps/{app}/domains/purchases/{id}/status` |  | The app-scoped routes only redirect to the account's. |
| domains-contacts | both | `domains contacts list`<br>`domains contacts add`<br>`domains contacts edit`<br>`domains contacts remove` | `POST /a/{sqid}/domains/contacts`<br>`POST /a/{sqid}/domains/contacts/{id}`<br>`POST /a/{sqid}/domains/contacts/{id}/remove` |  | Saved contacts are added, edited and removed on the Domains page and with domains contacts; a purchase with no contact named uses the most recently used one. |
| domains-transfer | both | `domains transfer` | `GET /a/{sqid}/domains/transfer/{domain}`<br>`POST /a/{sqid}/domains/transfer/{domain}` |  | Moving a domain registered elsewhere here (Move to Carloku): the form and its start, and domains transfer, which moves one by name; the move's card is the purchase card, and the CLI waits on its status. |
| domains-point | both | `domains point` | `POST /a/{sqid}/apps/{app}/domains/point` |  |  |
| domains-paths | partial | `domains paths [--set,--file,--clear]` | `GET /a/{sqid}/domains/{domain}` |  | The domain page shows each address's path routes; only the CLI writes them. |
| domains-placements | gap | `domains placements` |  | [wp-settings](#wp-settings) |  |
| gate | both | `gate set`<br>`gate clear`<br>`gate list` | `POST /a/{sqid}/apps/{app}/gate`<br>`POST /a/{sqid}/apps/{app}/signin-gate`<br>`GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| signin-begin | console-only |  | `GET /signin/begin` |  | A step of a visitor's sign-in to a sign-in-gated app, reached from the app's Sign-in page. |
| signin-authorize | console-only |  | `GET /signin/authorize` |  | A step of a visitor's sign-in to a sign-in-gated app; the CLI's deploy watch gets its pass from its own door. |
| ratelimit | both | `ratelimit show`<br>`ratelimit set`<br>`ratelimit clear` | `POST /a/{sqid}/apps/{app}/ratelimit`<br>`GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| reserved | gap | `reserved show`<br>`reserved set`<br>`reserved clear` |  | [wp-settings](#wp-settings) |  |
| assets | gap | `assets status`<br>`assets purge` |  | [wp-settings](#wp-settings) |  |
| images-key | gap | `images key` |  | [wp-settings](#wp-settings) | Creates the app's image signing key, finishes a key change that stopped part way, and with --delete removes the keys. |
| images-rotate-key | gap | `images rotate-key` |  | [wp-settings](#wp-settings) |  |
| images-url | cli-only | `images url` |  |  | Signs with the key in this machine's environment. |

## email

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| email-enable | gap | `email enable` |  | [wp-email-storage](#wp-email-storage) | The Email section prints the CLI command. |
| email-status | both | `email status` | `GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| email-undeclare | gap | `email undeclare` |  | [wp-email-storage](#wp-email-storage) | Removes an app's email: its variables, its credential and its declaration. |
| email-domains | gap | `email domains add`<br>`email domains rm` |  | [wp-email-storage](#wp-email-storage) | add waits for the domain to verify. |
| email-test | gap | `email test` |  | [wp-email-storage](#wp-email-storage) |  |
| email-events | gap | `email events`<br>`email events push` |  | [wp-email-storage](#wp-email-storage) |  |
| email-credentials | partial | `email credentials create`<br>`email credentials list`<br>`email credentials revoke` | `GET /a/{sqid}/apps/{app}/settings/{section}` |  | The console lists credentials read-only; it cannot create or revoke them. |
| email-rotate | gap | `email rotate` |  | [wp-email-storage](#wp-email-storage) |  |
| email-submission | gap | `email submission on`<br>`email submission off` |  | [wp-email-storage](#wp-email-storage) | Switches an app to sending through the box: no SMTP credential in its instances. |
| email-instance | gap | `email instance create`<br>`email instance status`<br>`email instance rm` |  | [wp-email-storage](#wp-email-storage) | Gives one instance of an app its own email sender, shows it, or removes it. |
| email-addresses | gap | `email addresses add`<br>`email addresses rm` |  | [wp-email-storage](#wp-email-storage) | Lets one instance send as one exact address on the app's domain, or stops it. |
| email-per-instance | gap | `email per-instance on`<br>`email per-instance off` |  | [wp-email-storage](#wp-email-storage) | Makes every instance of an app send only as its own sender. |

## fleets

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| fleets-ls | both | `fleets ls` | `GET /a/{sqid}/fleet`<br>`GET /a/{sqid}/fleet/byo` |  |  |
| fleets-show | partial | `fleets show` | `GET /a/{sqid}/fleets/{fleet}` |  | The fleet page has no managed-operation progress. |
| fleets-create-byo | gap | `fleets create [--bucket]` |  | [wp-fleets-relay](#wp-fleets-relay) | The bring-your-own page prints the CLI command. |
| fleets-create-managed | gap | `fleets create [--managed]` |  | [wp-fleets-relay](#wp-fleets-relay) |  |
| fleets-add-box | gap | `fleets add-box` |  | [wp-fleets-relay](#wp-fleets-relay) | The fleet page prints the CLI command. |
| fleets-boxes-add | gap | `fleets boxes add` |  | [wp-fleets-relay](#wp-fleets-relay) | Managed boxes. |
| fleets-boxes-remove | gap | `fleets boxes remove` |  | [wp-fleets-relay](#wp-fleets-relay) | Managed boxes. |
| fleets-remove | gap | `fleets remove` |  | [wp-fleets-relay](#wp-fleets-relay) | Managed fleets. |
| fleets-rotate-token | both | `fleets rotate-token` | `POST /a/{sqid}/fleets/{fleet}/rotate` |  |  |
| fleets-tag-box | both | `fleets tag-box` | `POST /a/{sqid}/fleets/{fleet}/tags` |  |  |
| fleets-detach-box | both | `fleets detach-box` | `POST /a/{sqid}/fleets/{fleet}/detach` |  |  |
| fleets-drain | gap | `fleets drain` |  | [wp-fleets-relay](#wp-fleets-relay) |  |
| fleets-maintenance-start | gap | `fleets maintenance start` |  | [wp-fleets-relay](#wp-fleets-relay) |  |
| fleets-maintenance-end | gap | `fleets maintenance end` |  | [wp-fleets-relay](#wp-fleets-relay) |  |
| fleets-secrets-key | gap | `fleets secrets-key` |  | [wp-fleets-relay](#wp-fleets-relay) | The fleet page shows the fingerprint and prints the CLI command. |
| links-unlink | gap |  | `POST /a/{sqid}/links/{id}/unlink` | [wp-cli-verbs](#wp-cli-verbs) |  |
| links-ls | both | `links ls` | `GET /a/{sqid}/fleet` |  |  |

## inference

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| inference | gap | `inference enable`<br>`inference disable`<br>`inference status`<br>`inference models` |  | [wp-inference](#wp-inference) | The gateway has no console page yet. |

## instances

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| instances-list | both | `instances list` | `GET /a/{sqid}/apps/{app}/instances`<br>`GET /a/{sqid}/apps/{app}/instances/{host}` |  |  |
| instances-enable | gap | `instances enable` |  | [wp-instances](#wp-instances) |  |
| instances-create | gap | `instances create [host, channel, environment, region, role, --from, --seed-file, --at, --restore]` |  | [wp-instances](#wp-instances) | The empty Running page prints the CLI command. |
| instances-delete | gap | `instances delete` |  | [wp-instances](#wp-instances) |  |
| instances-set-channel | gap | `instances set-channel` |  | [wp-instances](#wp-instances) |  |
| instances-set-environment | gap | `instances set-environment` |  | [wp-instances](#wp-instances) |  |
| instances-set-assets | gap | `instances set-assets` |  | [wp-instances](#wp-instances) |  |
| instances-set-pages | gap | `instances set-pages` |  | [wp-instances](#wp-instances) | Page caching on or off for one instance. |
| instances-updates | both | `instances set [--updates,--major,--pin]` | `POST /a/{sqid}/apps/{app}/instances/{host}/updates` |  |  |
| instances-update | both | `instances update` | `POST /a/{sqid}/apps/{app}/instances/{host}/updates/install` |  |  |
| instances-retry | both | `instances retry` | `POST /a/{sqid}/apps/{app}/instances/{host}/retry` |  |  |
| instances-backups | both | `instances backups` | `GET /a/{sqid}/apps/{app}/instances/{host}` |  |  |
| instances-label | cli-only | `instances label [--box, --dry-run]` |  |  | Ties an instance on a fleet to the box serving it now; owner only. The console has no labelling action yet (fleet record labels spec, out of scope). |
| steering | gap | `steering` |  | [wp-instances](#wp-instances) |  |
| routes | partial | `routes` | `GET /a/{sqid}/apps/{app}/instances`<br>`GET /a/{sqid}/apps/{app}/settings/{section}` |  | The console shows host and channel but no environment or replication column. |
| restart | partial | `restart` | `POST /a/{sqid}/apps/{app}/restart`<br>`POST /a/{sqid}/apps/{app}/instances/{host}/restart` |  | The console has no environment scope and no dry-run list. |
| move | gap | `move`<br>`move status`<br>`move cut`<br>`move abort`<br>`move resolve [--retry]`<br>`move offline stage`<br>`move offline start`<br>`move offline seal`<br>`move offline flip`<br>`move offline open`<br>`move offline finish`<br>`move offline abort`<br>`move offline status`<br>`move offline run` |  | [wp-instances](#wp-instances) | Region moves; the instance page shows only that a move is running. |

## observe

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| logs | both | `logs` | `GET /a/{sqid}/apps/{app}/logs`<br>`GET /a/{sqid}/apps/{app}/logs/data` |  |  |
| errors | both | `errors` | `GET /a/{sqid}/apps/{app}/errors`<br>`POST /a/{sqid}/apps/{app}/errors/level` |  |  |
| availability | both | `availability` | `GET /a/{sqid}/apps/{app}/availability` |  |  |
| analytics | both | `analytics` | `GET /a/{sqid}/apps/{app}/analytics`<br>`POST /a/{sqid}/apps/{app}/analytics/setting` |  |  |
| analytics-live | console-only |  | `GET /a/{sqid}/apps/{app}/analytics/live` |  | A live view that updates in the page. |
| protection | both | `protection` | `GET /a/{sqid}/apps/{app}/protection`<br>`POST /a/{sqid}/apps/{app}/protection/setting` |  |  |
| usage | gap | `usage` |  | [wp-instance-usage](#wp-instance-usage) | Bytes per instance; a console view is later. |
| protection-events | gap |  | `GET /a/{sqid}/apps/{app}/protection`<br>`GET /a/{sqid}/apps/{app}/protection/data` | [wp-cli-verbs](#wp-cli-verbs) | What the guard did; the CLI shows only the mode. |
| activity | gap |  | `GET /a/{sqid}/apps/{app}/activity` | [wp-cli-verbs](#wp-cli-verbs) | The audit trail; logs has platform events, not this. |
| geo | gap | `geo` |  | [wp-settings](#wp-settings) |  |
| explain | gap | `explain` |  | [wp-settings](#wp-settings) |  |
| account-error-level | gap |  | `POST /a/{sqid}/errors/level` | [wp-cli-verbs](#wp-cli-verbs) | The account default error level. |
| account-analytics | gap |  | `POST /a/{sqid}/analytics/setting` | [wp-cli-verbs](#wp-cli-verbs) | The account default for analytics. |

## platform

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| platform-customers-list | gap | `platform customers list`<br>`platform customers show` |  | [wp-platform-customers](#wp-platform-customers) |  |
| platform-customers-manage | cli-only | `platform customers create`<br>`platform customers update`<br>`platform credentials mint` |  |  | A platform's own servers act through the API and CLI; v1 has no pages that act in a customer account. |

## push

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| push-status | gap | `push status` |  | [wp-settings](#wp-settings) | Shows whether an app's push is paused and which boxes hosting it are set up to send. |

## relay

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| relay | gap | `relay enable`<br>`relay status`<br>`relay disable`<br>`relay adopted` |  | [wp-fleets-relay](#wp-fleets-relay) |  |

## releases

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| ship | cli-only | `ship` |  |  | Builds and uploads from this machine. |
| deploy | cli-only | `deploy` |  |  | Builds on this machine, then ships and promotes. |
| rollout-status | cli-only | `rollout status` |  |  | Reads a promoted build's rollout once, without waiting. |
| promote | both | `promote` | `GET /a/{sqid}/apps/{app}/releases`<br>`POST /a/{sqid}/apps/{app}/promote` |  |  |
| rollback | both | `rollback` | `GET /a/{sqid}/apps/{app}/releases`<br>`POST /a/{sqid}/apps/{app}/rollback` |  |  |
| canary-deploy | partial | `canary deploy` | `POST /a/{sqid}/apps/{app}/canary` |  | The console points a canary at a shipped version but gives it no host of its own. |
| canary-list | both | `canary ls` | `GET /a/{sqid}/apps/{app}/releases` |  |  |
| canary-rm | gap | `canary rm` |  | [wp-instances](#wp-instances) | Deletes the canary's instance and leaves its channel. The console has no instance delete (instances-delete); its Retire is a different operation (canary-retire). |
| canary-retire | both | `canary retire` | `POST /a/{sqid}/apps/{app}/canary/retire` |  | Retires the canary's channel and refuses while any host follows it. canary rm deletes the instance and leaves the channel. |
| channels | both | `channels` | `GET /a/{sqid}/apps/{app}/releases` |  |  |
| releases-pull | cli-only | `releases pull` |  |  | Copies a shipped release out of a console and checks each named file against the manifest's recorded size and digest. |
| channels-resign | gap | `channels resign` |  | [wp-settings](#wp-settings) |  |
| pipeline | both | `pipeline show`<br>`pipeline init`<br>`pipeline set`<br>`pipeline add`<br>`pipeline remove` | `GET /a/{sqid}/apps/{app}/pipeline`<br>`POST /a/{sqid}/apps/{app}/pipeline`<br>`GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| releases | both | `releases` | `GET /a/{sqid}/apps/{app}/releases`<br>`GET /a/{sqid}/apps/{app}/deployments` |  |  |
| releases-retention | partial | `releases retention` | `GET /a/{sqid}/apps/{app}/releases` |  | The console shows the keep count only; it cannot set it or do a dry run. |
| version-target | gap | `version target` |  | [wp-settings](#wp-settings) |  |
| fast-track | console-only |  | `POST /a/{sqid}/apps/{app}/fasttrack` |  | Needs a passkey; instances update --fast-track covers one instance. |
| pending-confirm | console-only |  | `POST /a/{sqid}/apps/{app}/pending/{id}/confirm`<br>`POST /a/{sqid}/apps/{app}/pending/{id}/reject` |  | A passkey quorum by design; pipeline show lists what is waiting. |

## schedules

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| schedule | gap | `schedule ls`<br>`schedule set`<br>`schedule rm`<br>`schedule run` |  | [wp-schedules-sidecars](#wp-schedules-sidecars) | No console page shows schedules. |

## sidecars

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| sidecars | gap | `sidecars enable`<br>`sidecars create`<br>`sidecars ls`<br>`sidecars wake`<br>`sidecars rm`<br>`sidecars logs` |  | [wp-schedules-sidecars](#wp-schedules-sidecars) |  |

## storage

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| store-create | gap | `store create` |  | [wp-email-storage](#wp-email-storage) | The Storage section prints the CLI command. |
| store-status | both | `store status` | `GET /a/{sqid}/apps/{app}/settings/{section}` |  |  |
| store-apply | both | `store apply` | `GET /a/{sqid}/settings`<br>`POST /a/{sqid}/store/apply` |  |  |
| store-rotate | gap | `store rotate` |  | [wp-email-storage](#wp-email-storage) |  |
| store-credential | gap | `store credential` |  | [wp-email-storage](#wp-email-storage) |  |
| store-scan | gap | `store scan request`<br>`store scan status`<br>`store scan grant`<br>`store scan revoke`<br>`store scan sweep`<br>`store scan enforce`<br>`store scan rotate-webhook-key` |  | [wp-email-storage](#wp-email-storage) |  |
| store-uploads | gap | `store uploads enable`<br>`store uploads status`<br>`store uploads disable` |  | [wp-email-storage](#wp-email-storage) |  |
| store-versioning | gap | `store versioning on`<br>`store versioning status`<br>`store versions`<br>`store restore` |  | [wp-email-storage](#wp-email-storage) | The console has no versioning page yet; store status shows whether it is on. |
| store-destroy | console-only |  | `POST /a/{sqid}/apps/{app}/store/destroy` |  | Needs a passkey. |

## team

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| team-list | gap |  | `GET /a/{sqid}/team` | [wp-cli-verbs](#wp-cli-verbs) | The CLI cannot list members. |
| team-invite | gap |  | `POST /a/{sqid}/invite`<br>`POST /a/{sqid}/invite/revoke` | [wp-cli-verbs](#wp-cli-verbs) |  |
| team-accept | console-only |  | `GET /invite/{token}`<br>`POST /invite/{token}` |  | The invite arrives as an email link and is accepted in the browser. |
| team-remove | gap |  | `POST /a/{sqid}/members/remove` | [wp-cli-verbs](#wp-cli-verbs) |  |
| team-transfer | console-only |  | `POST /a/{sqid}/members/transfer` |  | Transferring ownership needs a passkey. |
| team-role | console-only |  | `POST /a/{sqid}/members/role` |  | Changing someone's role needs a passkey. |

## tooling

| Row | Status | CLI | Console | Package | Note |
|---|---|---|---|---|---|
| config-destinations | cli-only | `config destinations list`<br>`config destinations add`<br>`config destinations set`<br>`config destinations default`<br>`config destinations remove`<br>`config destinations rename` |  |  | Named deploy targets in a local file. |
| devbox | cli-only | `devbox share`<br>`devbox unshare`<br>`devbox list` |  |  | Publishes a dev server running on this machine. |
| share | cli-only | `share` |  |  | Puts a server on this computer at a public link through the console's hub; it shows on the Fleet tab under Linked deployments. |
| vet | cli-only | `vet` |  |  | Checks a local release against the contract. |
| update | cli-only | `update` |  |  | Updates this binary. |
| skills | cli-only | `skills` |  |  | Prints the public agent skills for an agent to read. |
| version | cli-only | `version` |  |  | Prints this binary's build. |
| help | cli-only | `help` |  |  | Prints usage. |

## Work packages

<a id="wp-instances"></a>

### wp-instances: Instances in the console: create, delete, channel, environment, assets, steering and region moves

Discussion #734.

- `canary-rm` (releases), CLI has `canary rm`
- `instances-enable` (instances), CLI has `instances enable`
- `instances-create` (instances), CLI has `instances create [host, channel, environment, region, role, --from, --seed-file, --at, --restore]`
- `instances-delete` (instances), CLI has `instances delete`
- `instances-set-channel` (instances), CLI has `instances set-channel`
- `instances-set-environment` (instances), CLI has `instances set-environment`
- `instances-set-assets` (instances), CLI has `instances set-assets`
- `instances-set-pages` (instances), CLI has `instances set-pages`
- `steering` (instances), CLI has `steering`
- `move` (instances), CLI has `move`, `move status`, `move cut`, `move abort`, `move resolve [--retry]`, `move offline stage`, `move offline start`, `move offline seal`, `move offline flip`, `move offline open`, `move offline finish`, `move offline abort`, `move offline status`, `move offline run`

<a id="wp-settings"></a>

### wp-settings: Small settings forms over existing CLI doors

Discussion #735.

- `apps-build-probe` (apps), CLI has `apps build-probe`
- `apps-interactive` (apps), CLI has `apps set [--interactive,--interactive-passkey,--interactive-owner-approval,--interactive-limit]`, `apps interactive`
- `apps-copies` (apps), CLI has `apps set [--copies]`
- `apps-update-defaults` (apps), CLI has `apps set [--instance-control,--default-updates,--default-major,--default-channel]`
- `channels-resign` (releases), CLI has `channels resign`
- `version-target` (releases), CLI has `version target`
- `env-new-bundle` (config), CLI has `env set [--environment, new bundle]`
- `env-exec-delivery` (config), CLI has `env exec-delivery`
- `env-sync` (config), CLI has `env sync`
- `env-ownership` (config), CLI has `env adopt`, `env release`, `env fork`
- `env-effective` (config), CLI has `env effective`
- `features-set` (config), CLI has `features set`
- `domains-placements` (domains), CLI has `domains placements`
- `reserved` (domains), CLI has `reserved show`, `reserved set`, `reserved clear`
- `assets` (domains), CLI has `assets status`, `assets purge`
- `images-key` (domains), CLI has `images key`
- `images-rotate-key` (domains), CLI has `images rotate-key`
- `geo` (observe), CLI has `geo`
- `explain` (observe), CLI has `explain`
- `ledger-read` (data), CLI has `ledger list`, `ledger head`
- `ledger-publish` (data), CLI has `ledger publish`
- `push-status` (push), CLI has `push status`

<a id="wp-schedules-sidecars"></a>

### wp-schedules-sidecars: Schedules and sidecars in the console

Discussion #736.

- `schedule` (schedules), CLI has `schedule ls`, `schedule set`, `schedule rm`, `schedule run`
- `sidecars` (sidecars), CLI has `sidecars enable`, `sidecars create`, `sidecars ls`, `sidecars wake`, `sidecars rm`, `sidecars logs`

<a id="wp-email-storage"></a>

### wp-email-storage: Email and storage self-serve in the console

Discussion #737.

- `store-create` (storage), CLI has `store create`
- `store-rotate` (storage), CLI has `store rotate`
- `store-credential` (storage), CLI has `store credential`
- `store-scan` (storage), CLI has `store scan request`, `store scan status`, `store scan grant`, `store scan revoke`, `store scan sweep`, `store scan enforce`, `store scan rotate-webhook-key`
- `store-uploads` (storage), CLI has `store uploads enable`, `store uploads status`, `store uploads disable`
- `store-versioning` (storage), CLI has `store versioning on`, `store versioning status`, `store versions`, `store restore`
- `email-enable` (email), CLI has `email enable`
- `email-undeclare` (email), CLI has `email undeclare`
- `email-domains` (email), CLI has `email domains add`, `email domains rm`
- `email-test` (email), CLI has `email test`
- `email-events` (email), CLI has `email events`, `email events push`
- `email-rotate` (email), CLI has `email rotate`
- `email-submission` (email), CLI has `email submission on`, `email submission off`
- `email-instance` (email), CLI has `email instance create`, `email instance status`, `email instance rm`
- `email-addresses` (email), CLI has `email addresses add`, `email addresses rm`
- `email-per-instance` (email), CLI has `email per-instance on`, `email per-instance off`

<a id="wp-cli-verbs"></a>

### wp-cli-verbs: CLI verbs for console-only actions: team, activity, rename and account defaults

Discussion #738.

- `apps-rename` (apps), console has `POST /a/{sqid}/apps/{app}/rename`
- `apps-control-plane-set` (apps), console has `POST /a/{sqid}/apps/{app}/control-plane/set`
- `protection-events` (observe), console has `GET /a/{sqid}/apps/{app}/protection`, `GET /a/{sqid}/apps/{app}/protection/data`
- `activity` (observe), console has `GET /a/{sqid}/apps/{app}/activity`
- `account-error-level` (observe), console has `POST /a/{sqid}/errors/level`
- `account-analytics` (observe), console has `POST /a/{sqid}/analytics/setting`
- `links-unlink` (fleets), console has `POST /a/{sqid}/links/{id}/unlink`
- `team-list` (team), console has `GET /a/{sqid}/team`
- `team-invite` (team), console has `POST /a/{sqid}/invite`, `POST /a/{sqid}/invite/revoke`
- `team-remove` (team), console has `POST /a/{sqid}/members/remove`
- `cli-tokens` (account), console has `GET /settings`, `GET /auth/cli/tokens`, `POST /auth/cli/tokens/revoke`
- `plan-keep` (account), console has `GET /a/{sqid}/plan/keep`, `POST /a/{sqid}/plan/keep`

<a id="wp-fleets-relay"></a>

### wp-fleets-relay: Fleets and relay self-serve in the console

Discussion #739.

- `relay` (relay), CLI has `relay enable`, `relay status`, `relay disable`, `relay adopted`
- `fleets-create-byo` (fleets), CLI has `fleets create [--bucket]`
- `fleets-create-managed` (fleets), CLI has `fleets create [--managed]`
- `fleets-add-box` (fleets), CLI has `fleets add-box`
- `fleets-boxes-add` (fleets), CLI has `fleets boxes add`
- `fleets-boxes-remove` (fleets), CLI has `fleets boxes remove`
- `fleets-remove` (fleets), CLI has `fleets remove`
- `fleets-drain` (fleets), CLI has `fleets drain`
- `fleets-maintenance-start` (fleets), CLI has `fleets maintenance start`
- `fleets-maintenance-end` (fleets), CLI has `fleets maintenance end`
- `fleets-secrets-key` (fleets), CLI has `fleets secrets-key`

<a id="wp-db-run"></a>

### wp-db-run: Database query and pull, non-interactive run, and door keys in the console

Discussion #740.

- `run` (data), CLI has `run [without -it]`
- `db-query` (data), CLI has `db query`
- `db-pull` (data), CLI has `db pull`
- `door-keys` (data), CLI has `instances door-key create`, `instances door-key list`, `instances door-key revoke`

<a id="wp-terminal"></a>

### wp-terminal: A browser terminal for run -it and console

Discussion #741.

- `run-interactive` (data), CLI has `run [-it]`, `console`

<a id="wp-import"></a>

### wp-import: Instance import through the console

Discussion #742.

- `instances-import` (data), CLI has `instances import`, `instances import commit`, `instances import abort`

<a id="wp-platform-customers"></a>

### wp-platform-customers: The platform account's Customers section (platform accounts slice 3)

Discussion #1289.

- `platform-customers-list` (platform), CLI has `platform customers list`, `platform customers show`

<a id="wp-instance-usage"></a>

### wp-instance-usage: Usage by instance in the console

Discussion #1536.

- `usage` (observe), CLI has `usage`

<a id="wp-inference"></a>

### wp-inference: Inference in the console

Discussion #1645.

- `inference` (inference), CLI has `inference enable`, `inference disable`, `inference status`, `inference models`

## Outside customer parity

### operator

| Row | Area | CLI | Console | Note |
|---|---|---|---|---|
| apps-show | apps | `apps show` |  | Operator only: the policy read needs a system operator (apiSystemRoller). Reads the instance policy (egress, size). |
| op-secrets-status | operator | `secrets status` |  | Platform operators only, with the deployment bucket's credentials. Counts config secrets by format; checks recipients only with the keys in the operator's own terminal. |
| domains-cert | domains | `domains cert import`<br>`domains cert remove` |  | Operator only: a platform operator imports a certificate and key they already hold for an attached hostname, so it is served before its DNS moves, and removes it. |
| email-pause | email | `email pause`<br>`email resume`<br>`email cap` |  | Operator only: pause, resume and cap need a console operator on the mail-operator allowlist (CARLOS_MAIL_OPERATORS). |
| push-pause | push | `push pause`<br>`push resume` |  | Operator only: pause and resume need a platform operator. |
| inference-operator | inference | `inference credit`<br>`inference credit wait`<br>`inference alias set`<br>`inference price set`<br>`inference authority recover` |  | Operator only: a system operator (CARLOS_SYSTEM_OPERATORS) credits accounts, sets aliases and prices, and recovers after a console restore. |
| op-pages | operator |  | `GET /fleet`<br>`GET /fleet/index`<br>`GET /fleet/metrics` | Operator pages with no CLI read. |
| op-people | operator | `operator people`<br>`operator person` | `GET /fleet/people`<br>`GET /fleet/people/{address}` | Who has signed in, their accounts and apps; the CLI also filters by domain and by when they joined. |
| op-activity | operator | `operator activity` | `GET /fleet/activity` | What people did, newest first. |
| op-accounts | operator | `operator account` | `GET /fleet/accounts` | The page lists every account; the CLI reads one, with its members and apps. |
| op-actions | operator | `operator suspend account`<br>`operator suspend person`<br>`operator takedown`<br>`operator restore`<br>`operator actions`<br>`operator notice` |  | Suspending an account or a person, taking an app offline, and undoing it. Owners of the ops account, and a moderator credential within its limits. No console page. |
| op-apps | operator |  | `GET /fleet/apps` | Every app, its address, state and last deploy. |
| op-alerts | operator | `system incidents` | `GET /fleet/alerts`<br>`GET /fleet/alerts/history`<br>`/fleet/alerts/connectors`<br>`/fleet/alerts/connectors/{id}/test`<br>`/fleet/alerts/connectors/{id}/confirm-link`<br>`/fleet/alerts/connectors/{id}/delete`<br>`/fleet/alerts/rules/{rule}`<br>`/fleet/alerts/rules/copy_unhealthy/apps`<br>`/fleet/alerts/rules/copy_unhealthy/apps/delete` | Fleet alert connectors and rules, operator pages only. |
| op-ha-readiness | operator | `system ha-readiness` |  | Which instances could change to HA, and what stops the rest; no console page. |
| op-alert-links | operator |  | `GET /alerts/confirm/{token}`<br>`POST /alerts/confirm/{token}`<br>`GET /alerts/unsubscribe/{token}`<br>`POST /alerts/unsubscribe/{token}`<br>`GET /alerts/snooze/{token}`<br>`POST /alerts/snooze/{token}` | Links in fleet alert emails; the token is the credential. |
| op-protection | operator |  | `GET /fleet/protection`<br>`GET /fleet/protection/data` | The fleet-wide protection view. |
| op-backups | operator |  | `GET /fleet/backups` | What the nightly restore tests found, region by region. |
| op-legal | operator |  | `GET /fleet/legal`<br>`/fleet/legal/publish`<br>`/fleet/legal/letterhead` | Publishing legal documents, the letterhead, and the accounts with a DPA in force. |
| op-architecture | operator | `status [--instances,--layout]` | `GET /fleet/boxes`<br>`/fleet/architecture`<br>`/fleet/architecture/refresh` | The console shows counts and the map, not one row per instance. |
| op-status-live | operator | `status [--live]` | `GET /fleet/boxes` | What every box reported. |
| op-store-approvals | operator | `store approvals`<br>`store approve`<br>`store decline` | `GET /fleet/store`<br>`POST /fleet/store/{account}/{decision}` | Deciding storage applications. |
| op-store-grant | operator | `store grant` |  | A per-app storage override; no ops page. |
| op-economics | operator | `economics bill`<br>`economics backhaul` | `GET /fleet/economics`<br>`/fleet/economics/bill`<br>`/api/economics/bill`<br>`/api/economics/backhaul`<br>`/fleet/economics/scenarios` | The bill and backhaul inputs; the CLI posts to the /api/economics doors. |
| op-accounts-plan | operator | `accounts plan` | `GET /fleet/economics/accounts`<br>`/fleet/economics/tier` | The console sets the pool tier only. |
| op-accounts-find | operator | `accounts find` |  | The accounts of one person, by email address, with the sqid each operator command asks for. |
| op-accounts-platform | operator | `accounts platform` |  | The operator account pages show grants in slice 3. |
| op-accounts-migrate | operator | `accounts migrate` |  | A one-off migration of an app's objects. |
| op-accounts-subdomain | operator | `accounts subdomain set`<br>`accounts subdomain remove`<br>`accounts subdomain show`<br>`accounts subdomain inventory` |  | Platform operators only. The account settings page shows the subdomain, read-only. |
| op-billing | operator | `billing problems`<br>`billing close`<br>`billing house` |  | Billing problems and house accounts. |
| op-billing-pages | operator |  | `/fleet/billing`<br>`/fleet/billing/accounts`<br>`/fleet/billing/payments`<br>`/fleet/billing/sync`<br>`/fleet/billing/sync/status` | The operator Billing pages: the overview, paying accounts and payments, and their background sync. |
| op-instance-policy | operator | `apps set [--egress-allow,--size,--process]`<br>`instances set [--size]` |  | Instance policy is set by an operator. |
| op-upstreams | operator | `instances set-upstreams`<br>`instances create [--addr]` |  | TCP backends are set by an operator. |
| op-digests | operator | `channels digests [on, off]` |  | The digest signing switch. |
| channels-digests | operator | `channels digests [report]` |  | Operator only: the report needs a system operator (apiSystemRoller). Shows which channel pointers are digest-signed. |
| op-releases-authorize | operator | `releases authorize` |  | Signs a promotion record for an old build. |
| op-relay-rotate | operator | `relay rotate` |  | Rotates a region's relay master. |
| op-move-lost | operator | `move resolve [--declare-lost]` |  | Declares a box lost in the middle of a move. |
| op-host-resolve | operator | `ops host resolve` |  | Host-claim resolution for a lost host. |
| op-system-update | operator | `system update`<br>`system status`<br>`system rollback`<br>`system cancel-activation`<br>`system hold`<br>`system release` |  | Platform self-update. |
| op-system-antivirus | operator | `system antivirus status`<br>`system antivirus enable`<br>`system antivirus disable`<br>`system antivirus rotate-webhook-key` |  | Deployment-wide scanning. |
| op-system-pdf | operator | `system pdf status` |  | The PDF service. |
| op-system-media | operator | `system media status` |  | The media conversion engine. |
| op-system-layout | operator | `system layout status`<br>`system layout migrate`<br>`system layout revert` |  | Instance layout; the Architecture page reads it. |
| op-system-geoip | operator | `system geoip publish`<br>`system geoip status`<br>`system geoip off` |  | The platform GeoIP database. |
| op-system-cutovers | operator | `system seeds-floor publish`<br>`system legacy-routes assign`<br>`system lifetimes cutover`<br>`system hosts-used status` |  | One-off cutovers and floors. |
| op-system-roles | operator | `system box role`<br>`system group role` |  | Box and group roles. |
| op-system-group-roll | operator | `system group plan`<br>`system group status`<br>`system group roll`<br>`system group resume`<br>`system group rollback`<br>`system group return`<br>`system group abandon`<br>`system group close-lost`<br>`system group replace`<br>`system group remove`<br>`system group cancel-drain`<br>`system group probe start`<br>`system group probe resume`<br>`system group probe status`<br>`system group probe abandon`<br>`system group probe close-lost` |  | Group maintenance from an operator machine. |
| op-system-demos | operator | `system demos status`<br>`system demos serving`<br>`system demos takedown`<br>`system demos takedown-status`<br>`system demos sandbox-intent`<br>`system demos reports`<br>`system demos reports resolve` |  | Demo serving, takedowns and reports. |
| op-system-shares | operator | `system shares stop` |  | Ends one public share; ops owners and system operators (apiSystemRoller). |
| op-system-managed-fleets | operator | `system managed-fleets show`<br>`system managed-fleets set` |  | The managed-fleet catalog. |
| system-managed-fleets-confirm-gone | operator | `system managed-fleets confirm-gone` |  | Confirms a lost managed box's machine is gone, after a fresh lookup. |
| op-system-named-units | operator | `system named-units put`<br>`system named-units show` |  | A fixed box's named-unit declarations, through its parameter. |
| op-link | operator | `link create`<br>`link status`<br>`link publish`<br>`link unpublish`<br>`link rotate`<br>`link remove` |  | Operator only: a link speaks for the whole deployment, so its doors need a system operator (apiSystemRoller). |

### box-local

| Row | Area | CLI | Console | Note |
|---|---|---|---|---|
| bootstrap | box | `bootstrap` |  | Prepares a host, as root. |
| box-routes | box | `add`<br>`remove`<br>`route`<br>`instances` |  | This box's own registry routes. |
| box-daemons | box | `edge`<br>`agent`<br>`adopt` |  | Run under systemd on a box. |
| box-instance | box | `instance-control`<br>`instance-exec`<br>`instance-exit`<br>`instance-stop`<br>`instance-probe` |  | Instance plumbing run under systemd. |
| box-ops | box | `ops litestream`<br>`ops restore-verify`<br>`ops hibernate-verify`<br>`ops ha-generations list`<br>`ops ha-generations verify`<br>`ops ha-generations point`<br>`ops allow-start`<br>`ops plain-probe`<br>`ops plain-verify` |  | Checks run on a box. |
| release-keygen | box | `release-keygen` |  | Mints signing keys; the private key stays local. |
| proof | box | `proof keygen`<br>`proof get`<br>`proof put`<br>`proof history` |  | Dev proofs a box needs to adopt. |
| relay-box | box | `relay serve`<br>`relay keygen` |  | Runs the relay, or mints a region master key. |
| mailer-serve | box | `mailer serve` |  | Runs the box-local mailer; the unit's entry point. |
| pusher-serve | box | `pusher serve` |  | Runs the box-local pusher; the unit's entry point. |
| inference-box | box | `inference serve`<br>`inference replicate`<br>`inference restore confirm` |  | Runs the inference gateway and its replicator, or confirms a restored database. |
| inference-fake-vendor | box | `inference fake-vendor` |  | Dev only: a fake model provider on loopback for a dev gateway. |
| system-box | box | `system apply`<br>`system files`<br>`system guard-arm`<br>`system guard-exec`<br>`system floor-allows-prev`<br>`system exec-sandbox-allows-prev`<br>`system runsc-ensure`<br>`system image-ensure`<br>`system install-channel`<br>`system host-env`<br>`system named-units install`<br>`system managed-boot`<br>`system db-worker`<br>`system journal-migrate`<br>`system group-maintenance`<br>`system edge trust-barrier`<br>`system edge trust-resume`<br>`system edge trust-status`<br>`system proxy-allows-prev`<br>`system generations-allows-prev`<br>`system box publish-record` |  | Root oneshots and units on a box. |
| status-dry-run | box | `status [--dry-run]` |  | A leak check against a fixture fleet, run locally. |
| devbox-serve | box | `devbox serve` |  | The devbox service under systemd. |

### auth

| Row | Area | CLI | Console | Note |
|---|---|---|---|---|
| browser-signin | auth |  | `GET /{$}`<br>`POST /auth/continue`<br>`GET /auth/email/link`<br>`POST /auth/email/link`<br>`POST /auth/email/code`<br>`GET /auth/signin`<br>`GET /auth/callback`<br>`GET /auth/confirm`<br>`POST /auth/signout` | Browser sign-in and sign-out. |
| step-up | auth |  | `GET /auth/stepup/callback`<br>`POST /auth/email/stepup/code` | Re-authentication before a passkey action. |
| cli-auth-doors | auth |  | `POST /auth/cli/start`<br>`POST /auth/cli/poll`<br>`GET /auth/cli`<br>`POST /auth/cli/approve`<br>`GET /auth/cli/whoami`<br>`POST /auth/cli/revoke`<br>`POST /auth/cli/accounts` | The browser half of auth login and the identity doors the CLI calls (whoami, logout, accounts create). |
| session-approve | auth |  | `GET /sessions/approve`<br>`POST /sessions/approve` | The browser half of a passkey approval the CLI asks for: a console or run -it session, or a loosening of an app's interactive settings. |

### demo

| Row | Area | CLI | Console | Note |
|---|---|---|---|---|
| demo-claim | demo |  | `GET /demo/claim`<br>`GET /demo/claim/kept`<br>`POST /demo/claim/kept`<br>`GET /demo/claim/status`<br>`POST /demo/claim/intent`<br>`POST /demo/claim/prove`<br>`POST /demo/claim/select` | The browser claim flow for a demo app. |
| demo-api | demo |  | `POST /api/demo/apps`<br>`GET /api/demo/jobs/{jobID}`<br>`POST /api/demo/claims`<br>`POST /api/demo/claims/verify`<br>`POST /api/demo/claims/select`<br>`GET /api/demo/claims/status` | The demo API agents call. |
| demo-box | demo |  | `POST /api/box/demo-retirements/ack`<br>`GET /api/box/demo-builds`<br>`POST /api/box/demo-builds/{jobID}/pickup`<br>`POST /api/box/demo-builds/{jobID}/result`<br>`POST /api/box/demo-claims/{operationID}/pickup`<br>`POST /api/box/demo-claims/{operationID}/snapshot`<br>`POST /api/box/demo-claims/{operationID}/ack` | Doors the demo box calls. |
| demo-report | demo |  | `GET /demo/report`<br>`POST /demo/report` | The public form to report a demo. |

### asset

| Row | Area | CLI | Console | Note |
|---|---|---|---|---|
| static | platform |  | `GET /static/{hash}/{file...}` | Hashed static files for the pages. |

### internal

| Row | Area | CLI | Console | Note |
|---|---|---|---|---|
| healthz | platform |  | `GET /healthz` | Health check for the load balancer. |
| alert-signing-key | platform |  | `GET /alerts/signing-key` | The public key alert webhook receivers fetch. |
| legacy-apps | platform |  | `GET /apps`<br>`GET /apps/{app}` | Old URLs kept as redirects into the account. |
| billing-webhook | platform |  | `POST /billing/webhook` | Stripe calls it. |
| ses-events | platform |  | `POST /api/ses/events`<br>`POST /api/ses/events/{token}` | Amazon SES delivery events. |
| box-doors | platform |  | `POST /api/fleet/enrol`<br>`POST /api/fleet/enrol/seed`<br>`POST /api/fleet/managed/secrets-key`<br>`GET /api/box/interactive/{id}`<br>`GET /api/box/runs/{id}`<br>`POST /api/fleet/replicas/{account}/{app}/{host}/coordinator`<br>`POST /api/fleet/replicas/{account}/{app}/{host}/release`<br>`POST /api/fleet/replicas/{account}/{app}/{host}/deploy`<br>`POST /api/fleet/seeds/{account}/{app}/{host}/placed`<br>`POST /api/fleet/seeds/{account}/{app}/{host}/failed`<br>`POST /api/fleet/seeds/{account}/{app}/{host}/rolledback` | Doors boxes and managed fleets call, not people. |
| plumbing | platform | `__demo-snapshot`<br>`__registry-child`<br>`__rootfs-check-probe`<br>`__rootfs-check-prepare`<br>`__cgexec`<br>`__cgprobe` |  | Words the binary runs itself as, dispatched before the command switch. |
