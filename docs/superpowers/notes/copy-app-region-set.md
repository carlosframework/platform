# Copy deck: carlos apps region (app-region-set)

Every new human string of branch `app-region-set`: changing an existing app's region, the default for its NEW instances (Paul, 2026-10-26). Placeholders in order. `|` inside a cell is escaped.

| id | kind | placeholders | text |
|---|---|---|---|
| AR-1 | door refusal, printed by the CLI as "apps region: <text>" |  | only an account owner or a deployment operator can change an app's region |
| AR-2 | door refusal, printed by the CLI as "apps region: <text>" | app | %s is in the Trash. Restore it before you change its region. |
| AR-3 | door refusal, printed by the CLI as "apps region: <text>" | app, fleet name | %s runs on your fleet %s, which decides where its instances run. Use carlos apps place to change that. |
| AR-4 | door refusal, printed by the CLI as "apps region: <text>" | app | %s starts its instances in a pool, so an app region would not be used. Nothing was changed. |
| AR-5 | door refusal, printed by the CLI as "apps region: <text>" |  | name the region to set, for example --set uk |
| AR-6 | door refusal, printed by the CLI as "apps region: <text>" | code, list | region %s is not one this platform offers. Choose from: %s. |
| AR-6b | door refusal, printed by the CLI as "apps region: <text>" | code | region %s is not one this platform offers right now. |
| AR-7 | door refusal, printed by the CLI as "apps region: <text>" | code, list | region %s is not one this app's instances may use. Allowed: %s. |
| AR-7b | door refusal, printed by the CLI as "apps region: <text>" | code | region %s is not one this app's instances may use, and none of the regions they may use is offered right now. |
| AR-8 | door refusal, printed by the CLI as "apps region: <text>" |  | this app's region changed while this ran. Run it again. |
| AR-9 | door refusal, printed by the CLI as "apps region: <text>" |  | could not read this app's instance policy, so its region was not changed. Try again. |
| AR-9b | door refusal, printed by the CLI as "apps region: <text>" |  | could not read the regions this platform offers, so the app's region was not changed. Try again. |
| AR-10 | door refusal, printed by the CLI as "apps region: <text>" |  | could not change this app's region. Nothing was changed. Try again. |
| AR-11 | activity row (lower case, like "made shop permanent") | app, old label, new label | changed %s's region from %s to %s |
| AR-12 | browser sentence |  | Changed after the app was created. |
| AR-13 | flash | new label | New instances now start in %s. Existing instances stay where they are. |
| AR-14 | flash | label | This app's region is already %s. |
| AR-15 | form label |  | Region for new instances |
| AR-16 | button |  | Change region |
| AR-17 | help paragraph |  | Changing the region moves nothing. Only instances created after the change start in the new region. |
| AR-19 | door refusal, printed by the CLI as "apps region: <text>" | code, reason text (R-*) | region %s can't take new instances right now (%s), so the app's region was not changed. |
| AR-20 | door refusal, printed by the CLI as "apps region: <text>" | code | could not confirm that region %s can take new instances, so the app's region was not changed. Try again. |
| AR-21 | door refusal, printed by the CLI as "apps region: <text>" |  | changing an app's region is not supported on a console with host claims on |
| AR-22 | door refusal, printed by the CLI as "apps region: <text>" |  | this console names no home region (CONSOLE_HOME_REGION is unset), so an app's region cannot be changed |
| AR-30 | usage line |  | usage: carlos apps region --app <name> [--set <region>] [--account <sqid\|name>] [--account-id <sqid>] [--console <origin>] |
| AR-31 | flag help for --set |  | the region this app's new instances start in. existing instances stay where they are. account owners and deployment operators only |
| AR-32 | CLI line | app, region label | %s's region is %s. new instances start there. |
| AR-33 | CLI line | app, fleet name | %s runs on your fleet %s, which decides where its instances run. |
| AR-34 | CLI line | app, old label, new label, new label | %s's region changed from %s to %s. new instances start in %s. existing instances stay where they are. |
| AR-35 | CLI line | app, label | %s's region is already %s. nothing changed. |
| AR-36 | CLI refusal |  | apps region works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). log in instead: carlos auth login --console <url> |
| AR-37 | CLI refusal | app | not found: either %s is not an app in this account, or this console predates carlos apps region (deploy a console built from current main) |
| AR-38 | help paragraph in carlos apps usage (keep the indentation) |  |   region --app <name> [--set <region>]   show the region the app's new<br>                  instances start in, or change it with --set. existing<br>                  instances stay where they are. changing it is for account<br>                  owners and deployment operators. |
| AR-40 | docs (docs/site/cli.md) |  | carlos apps list shows each app's own region, the one it was given when it was created or changed to since, or the fleet it runs on. Where new instances start can differ. For a pooled app, the app's Running page in the console shows where they start. |
| AR-41 | docs (docs/site/cli.md) |  | `carlos apps region` shows an app's region, and `--set` changes it: |
| AR-42 | docs (docs/site/cli.md) |  | An app's region is only where its new instances start. Changing it moves nothing: instances that already exist stay where they are, and only instances created afterwards start in the new region. Use carlos move to move one that exists. The new region must be one the platform offers and can start instances in now, and one the app's instances may use. An app on a fleet is refused, because the fleet decides where its instances run; use `carlos apps place` instead. So is an app whose instances start in a pool, and an app in the Trash. Account owners and deployment operators can change the region, here or in the Region section of the app's settings in the console. The console records who changed it, from what and to what, in the app's activity. After a change, `carlos deploy --region` has to name the new region. |
| AR-43 | docs (docs/site/cli.md) |  | That is the region the app has now, after any `carlos apps region --set`, and deploy never moves an instance to match it. |

Drafts as first sent to Luna; the applied text is in docs/superpowers/specs/LUNA-COPY-RESULT-APP-REGION-SET.md (pass 3 revises AR-32 and AR-42 and adds AR-22).
