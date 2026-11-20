| ID | file/surface | approved text | changed? (yes/no) | note |
|---|---|---|---|---|
| grant.ops | internal/console/platform_copy.go | `the ops account can’t be a platform account` | no |  |
| grant.linked | internal/console/platform_copy.go | `a customer account can’t be a platform account` | no |  |
| grant.reason | internal/console/platform_copy.go | `--reason is required` | no | Direct and consistent with CLI tone. |
| grant.max | internal/console/platform_copy.go | `--max-customers must be a whole number from 1 to 10000` | no |  |
| grant.plans | internal/console/platform_copy.go | `--plans must name plans in this console’s catalog, and --default-plan must be one of them` | no |  |
| grant.no_catalog | internal/console/platform_copy.go | `this console has no plan catalog, so a grant can’t name plans` | no |  |
| grant.not_platform | internal/console/platform_copy.go | `this account isn’t a platform account` | no |  |
| grant.failed | internal/console/platform_copy.go | `could not save the grant. try again` | no |  |
| door.not_platform | internal/console/platform_copy.go | `this account isn’t a platform account. an operator can make it one with carlos accounts platform` | no |  |
| door.revoked | internal/console/platform_copy.go | `this account’s platform access is turned off. ask the operator who granted it` | no |  |
| door.not_owner | internal/console/platform_copy.go | `only an owner of this account can manage its customer accounts` | no |  |
| door.rate | internal/console/platform_copy.go | `too many requests. wait a minute and try again` | no |  |
| create.name | internal/console/platform_copy.go | `an account name appears in URLs and --account: 1-63 characters of a-z, 0-9 and hyphen, no leading or trailing hyphen` | no |  |
| create.ref | internal/console/platform_copy.go | `a customer reference is 1 to 64 letters, digits, dots, colons, hyphens or underscores` | no |  |
| create.plan | internal/console/platform_copy.go | `this platform can put customer accounts on these plans: %s` | no |  |
| create.no_catalog_plan | internal/console/platform_copy.go | `this console has no plan catalog, so leave out the plan` | no |  |
| create.cap | internal/console/platform_copy.go | `this platform has %d customer accounts, the most its grant allows. ask the operator for more` | no |  |
| create.rate | internal/console/platform_copy.go | `too many customer accounts were created today. try again tomorrow, or ask the operator` | no |  |
| create.failed | internal/console/platform_copy.go | `could not create the customer account. try again` | no |  |
| update.empty | internal/console/platform_copy.go | `nothing to change. pass a new name, a new plan, or both` | no |  |
| update.operator_plan | internal/console/platform_copy.go | `an operator set this account’s plan. ask them to change it` | no |  |
| update.failed | internal/console/platform_copy.go | `could not change the customer account. try again` | no |  |
| cred.role | internal/console/platform_copy.go | `a customer credential is publish for the whole account, or deploy for one app with its rungs` | no |  |
| cred.ttl | internal/console/platform_copy.go | `a customer credential lasts from 1 minute to 24 hours` | no |  |
| cred.failed | internal/console/platform_copy.go | `could not mint the credential. try again` | no |  |
| host.not_static | internal/console/platform_copy.go | `channel %s serves %s, which isn’t a static site, so it can’t be given a static host` | no |  |
| svc.platform_app | internal/console/platform_copy.go | `a platform credential works for the whole platform account, so it takes no --app` | no |  |
| svc.not_platform | internal/console/platform_copy.go | `only a platform account can hold a platform credential. an operator grants that with carlos accounts platform` | no |  |
| billing notice.platform | internal/console/billingpage_copy.go | `Your plan is managed by %s.` | no |  |
| billing notice.platform_generic | internal/console/billingpage_copy.go | `This account’s plan is managed by the platform account that runs it.` | no |  |
| domainbuy platform | internal/console/domainbuy_copy.go | `buying a domain isn’t available on an account run by %s. attach a domain registered elsewhere instead` | no |  |
| delete.platform_has_customers | platform_copy.go | `This account has linked customer accounts (%d), so it can’t be deleted.` | yes | Count remains grammatical for one or many. |
| delete.linked | platform_copy.go | `This account is run by %s. Ask them to delete it.` | no |  |
| email.platform.subject | internal/console/plancaps_copy.go | `[carlos] Customer account %s (%s): plan usage` | no |  |
| email.platform.intro | internal/console/plancaps_copy.go | `Customer account %s (%s), run by %s, is near or over its plan limits:` | no |  |
| email.platform.lapse_off_list | internal/console/plancaps_copy.go | `Turned off: %s.` | no |  |
| email.platform.ways_out | internal/console/plancaps_copy.go | `To stay within the plan, move the account to a bigger plan or clean it up.\n\nSee its usage:\n  carlos platform customers show --platform %s --customer %s\n\nChange its plan:\n  carlos platform customers update --platform %s --customer %s --plan <plan>` | no |  |
| audit.grant | internal/console/platform_copy.go | `made this a platform account: up to %d customer accounts, plans %s, new ones on %s. reason: %s` | no |  |
| audit.grant_no_plans | internal/console/platform_copy.go | `made this a platform account: up to %d customer accounts. reason: %s` | no |  |
| audit.revoke | internal/console/platform_copy.go | `turned off platform access. credentials stopped working: %d. reason: %s` | yes | Avoids singular/plural mismatch. |
| audit.customer_create | internal/console/platform_copy.go | `created customer account %s (%s)` | no |  |
| audit.customer_created_by | internal/console/platform_copy.go | `created by platform account %s` | no |  |
| audit.customer_rename | internal/console/platform_copy.go | `renamed customer account %s to %s` | no |  |
| audit.customer_plan | internal/console/platform_copy.go | `moved customer account %s to the %s plan` | no |  |
| audit.credential | internal/console/platform_copy.go | `minted a %s credential for %s, valid until %s` | no | Caller must consistently name the target. |
| NeedsConsole | platform_copy.go | `carlos %s works through a console, and this shell is in direct bucket mode\n(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set).\nunset the store env, then run carlos auth login --console <url> or set CARLOS_SERVICE_TOKEN` | no |  |
| FlagAccount | platform_copy.go | `platform account sqid to show or change` | no |  |
| FlagGrant | platform_copy.go | `make the account a platform account, or change its grant` | no |  |
| FlagRevoke | platform_copy.go | `turn the account’s platform access off` | no |  |
| FlagMaxCustomers | platform_copy.go | `how many customer accounts it may have` | no |  |
| FlagPlans | platform_copy.go | `plans its customer accounts may be on, comma-separated` | no |  |
| FlagDefaultPlan | platform_copy.go | `the plan new customer accounts start on` | no |  |
| FlagReason | platform_copy.go | `why. it is kept with the change` | no |  |
| FlagPlatform | platform_copy.go | `your platform account’s sqid` | no |  |
| FlagCustomer | platform_copy.go | `the customer account’s sqid` | no |  |
| FlagRef | platform_copy.go | `your own id for the customer, instead of --customer` | no |  |
| FlagName | platform_copy.go | `the customer account’s name` | no |  |
| FlagPlan | platform_copy.go | `plan to put the account on` | no |  |
| FlagRole | platform_copy.go | `publish (the whole account) or deploy (one app)` | no |  |
| FlagApp | platform_copy.go | `the app a deploy credential is for` | no |  |
| FlagRungs | platform_copy.go | `the rungs a deploy credential may move, comma-separated` | no |  |
| FlagTTL | platform_copy.go | `how long the credential works, 1m to 24h` | no |  |
| FlagJSON | platform_copy.go | `print JSON for scripts` | no |  |
| GrantAndRevoke | platform_copy.go | `--grant and --revoke can’t be used together` | no |  |
| GrantFlagsAlone | platform_copy.go | `--max-customers, --plans and --default-plan go with --grant` | no |  |
| ReasonRequired | platform_copy.go | `--reason is required` | no | Direct and consistent with existing CLI errors. |
| ReasonAlone | platform_copy.go | `--reason goes with --grant or --revoke` | no | Direct and actionable enough. |
| Usage | platform_copy.go | `show or change an account’s platform grant (deployment operators)` | no |  |
| OneHandle | platform_copy.go | `pass --customer or --ref, not both` | no |  |
| NoHandle | platform_copy.go | `pass --customer or --ref` | no |  |
| NoRef | platform_copy.go | `no customer account has the reference %s` | no |  |
| IsPlatform | platform_copy.go | `%s is a platform account` | no |  |
| NotPlatform | platform_copy.go | `%s isn’t a platform account` | no |  |
| LabelStatus | platform_copy.go | `status` | no |  |
| ValueOn | platform_copy.go | `on` | no |  |
| ValueOff | platform_copy.go | `off` | no |  |
| LabelCustomers | platform_copy.go | `customers` | no |  |
| ValueCustomers | platform_copy.go | `%d of %d` | no |  |
| LabelPlans | platform_copy.go | `customer plans` | no |  |
| LabelDefault | platform_copy.go | `default plan` | no |  |
| LabelGrantedBy | platform_copy.go | `granted by` | no |  |
| LabelTurnedOffBy | platform_copy.go | `turned off by` | no |  |
| ValueByOn | platform_copy.go | `%s on %s` | no |  |
| LabelReason | platform_copy.go | `reason` | no |  |
| Granted | platform_copy.go | `%s is now a platform account` | no |  |
| Revoked | platform_copy.go | `turned off platform access for %s. credentials that stopped working: %d` | no |  |
| ListHeading | platform_copy.go | `%d of %d customer accounts` | no |  |
| ListOver | platform_copy.go | `, %d over a limit` | no |  |
| ListNear | platform_copy.go | `, %d near a limit` | no |  |
| ListEmpty | platform_copy.go | `no customer accounts yet. create one with carlos platform customers create` | no |  |
| ColAccount | platform_copy.go | `ACCOUNT` | no |  |
| ColName | platform_copy.go | `NAME` | no |  |
| ColRef | platform_copy.go | `REF` | no |  |
| ColPlan | platform_copy.go | `PLAN` | no |  |
| ColOwned | platform_copy.go | `CLAIMED` | no |  |
| ColUsage | platform_copy.go | `USAGE` | no |  |
| Yes | platform_copy.go | `yes` | no |  |
| No | platform_copy.go | `no` | no |  |
| UsageOK | platform_copy.go | `ok` | no |  |
| UsageNear | platform_copy.go | `near: %s` | no |  |
| UsageOver | platform_copy.go | `over: %s` | no |  |
| ShowHeading | platform_copy.go | `%s (%s)` | no | Used only without a plan. |
| ShowOK | platform_copy.go | `%s (%s) is within its limits` | no |  |
| ShowNear | platform_copy.go | `%s (%s) is near a limit` | no |  |
| ShowOver | platform_copy.go | `%s (%s) is over a limit` | no |  |
| LabelRef | platform_copy.go | `ref` | no |  |
| LabelPlan | platform_copy.go | `plan` | no |  |
| LabelOwned | platform_copy.go | `claimed` | no |  |
| LabelCreated | platform_copy.go | `created` | no |  |
| UsageHeading | platform_copy.go | `usage` | no |  |
| UsageRow | platform_copy.go | `%s of %s` | no |  |
| UsageNearLimit | platform_copy.go | `near the limit` | no |  |
| UsageOverLimit | platform_copy.go | `over, grace until %s` | no |  |
| CapPDF | platform_copy.go | `PDFs a month` | no |  |
| Created | platform_copy.go | `created %s (%s) on the %s plan` | no |  |
| CreatedNoPlan | platform_copy.go | `created %s (%s)` | no |  |
| Exists | platform_copy.go | `%s (%s) already exists for reference %s` | no |  |
| Renamed | platform_copy.go | `%s (%s) is now called %s` | no |  |
| Replanned | platform_copy.go | `%s (%s) is now on the %s plan` | no |  |
| Minted | platform_copy.go | `minted a %s credential for %s in customer account %s` | yes | The caller should pass `customer <name>` for publish and `app <name>` for deploy. |
| LabelValidUntil | platform_copy.go | `valid until` | no |  |
| MintedToken | platform_copy.go | `token` | no |  |
| MintedUse | platform_copy.go | `use it as CARLOS_SERVICE_TOKEN with --account %s` | no |  |
| FlagCreateRef | platform_copy.go | `your own id for the customer. pass it so a retried create returns the same account` | no |  |
| CreateRetry | platform_copy.go | `a create retried without --ref can make a second account.\npass --ref so a retried create returns the same account` | no |  |
| SqidRequired | platform_copy.go | `%s requires an account sqid` | no |  |
| SqidInvalid | platform_copy.go | `%s %q is not an account sqid` | no |  |
| HelpLine | platform_copy.go | `customer accounts a platform runs: customers \| credentials` | no |  |
| PlatformHostUnreadable | platform_copy.go | `platform host: unreadable response: %w` | no |  |
| accounts plan: cliPlanCopySourcePlatform | accounts_plan_copy.go | `set by its platform account: %s` | no |  |
| docs.accounts_platform | docs/site/cli.md | `Shows an account’s platform grant, or changes it. A platform account can create customer accounts and deploy into them for its own customers. It is a deployment-operator command.` | no |  |
| docs.platform_customers | docs/site/cli.md | `Creates and manages the customer accounts a platform account runs. Each customer account is a full account of its own, with nobody signed in to it.` | no |  |
| docs.platform_credentials | docs/site/cli.md | `Mints a short-lived credential for one customer account, for deploying into it.` | no |  |
| docs.platform | docs/site/cli.md | `Runs customer accounts from a platform account: customers creates and manages them, and credentials mints a credential for deploying into one.` | no |  |
| docs.platform_customers_retry | docs/site/cli.md | `Without --ref, a create retried after a timeout can make a second account, so pass --ref when your server retries.` | no |  |

## Flags for Paul

- `email.lapse_grace` in `internal/console/plancaps_copy.go`: recommend removing the keep-page promise for platform recipients: `- %s. On %s, anything not covered is turned off. Apps, instances and workers go newest first. Custom domains are all turned off when the plan does not include them. Settings and data are kept.`
- `Minted` requires the caller to label the interpolation consistently: `customer shop` for publish and `app site` for deploy.
- `audit.credential` should pass `customer shop (bdf)` for publish and `app site in customer shop (bdf)` for deploy.

## Mismatches

- `delete.platform_has_customers`: shipped `This account runs %d customer accounts, so it can’t be deleted.` → approved `This account has linked customer accounts (%d), so it can’t be deleted.`
- `audit.revoke`: shipped `turned off platform access, %d credentials stopped working. reason: %s` → approved `turned off platform access. credentials stopped working: %d. reason: %s`
- `Minted`: shipped `minted a %s credential for %s (%s)` → approved `minted a %s credential for %s in customer account %s`