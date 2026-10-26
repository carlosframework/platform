# Luna copy result: carlos apps region (app-region-set)

Approved by delegation (Luna). Model gpt-5.6-luna via codex, reasoning high, read-only, run 2026-10-26 against docs/superpowers/specs/LUNA-COPY-BRIEF-APP-REGION-SET.md and the deck docs/superpowers/notes/copy-app-region-set.md (commit 1f11e665). Applied verbatim. Luna flagged nothing.

The brief asked for full stops on form labels and buttons by mistake, so Luna's AR-15 and AR-16 ended in one. A follow-up pass with that rule corrected (label and button take no final full stop, like the neighbouring Change fleet button) answered the second table below, and that is what is applied.

## Pass 1

| key | new | why |
|---|---|---|
| AR-1 | only an account owner or a deployment operator can change an app's region | unchanged |
| AR-2 | %s is in the Trash. restore it before you change its region | lower-case continuation; no final stop |
| AR-3 | %s runs on your fleet %s, which decides where its instances run. use carlos apps place to change that | lower-case continuation; no final stop |
| AR-4 | %s starts its instances in a pool, so an app region would not be used. nothing was changed | lower-case continuation; no final stop |
| AR-5 | name the region to set, for example --set uk | unchanged |
| AR-6 | region %s is not offered by this platform. choose from: %s | plainer wording; required casing |
| AR-6b | region %s is not offered by this platform right now | plainer wording |
| AR-7 | region %s cannot be used by this app's instances. allowed: %s | plainer wording; required casing |
| AR-7b | region %s cannot be used by this app's instances, and none of the regions this app can use is offered right now | plainer wording |
| AR-8 | this app's region changed while this ran. run it again | lower-case continuation; no final stop |
| AR-9 | could not read this app's instance policy, so its region was not changed. try again | lower-case continuation; no final stop |
| AR-9b | could not read the regions this platform offers, so the app's region was not changed. try again | lower-case continuation; no final stop |
| AR-10 | could not change this app's region. nothing was changed. try again | lower-case continuation; no final stop |
| AR-11 | changed %s's region from %s to %s | unchanged |
| AR-12 | Changed after the app was created. | unchanged |
| AR-13 | New instances now start in %s. Existing instances stay where they are. | unchanged |
| AR-14 | This app's region is already %s. | unchanged |
| AR-15 | Region for new instances. | added required full stop |
| AR-16 | Change region. | added required full stop |
| AR-17 | Changing the region moves nothing. Only instances created after the change start in the new region. | unchanged |
| AR-19 | region %s can't start new instances right now (%s), so the app's region was not changed | aligned wording with the stated fact; no final stop |
| AR-20 | could not confirm that region %s can start new instances, so the app's region was not changed. try again | lower-case continuation; no final stop |
| AR-21 | changing an app's region is not supported on a console with host claims on | unchanged |
| AR-30 | usage: carlos apps region --app <name> [--set <region>] [--account <sqid\|name>] [--account-id <sqid>] [--console <origin>] | unchanged |
| AR-31 | the region where this app's new instances start. existing instances stay where they are. only account owners and deployment operators can change it | clearer flag help |
| AR-32 | %s's region is %s. new instances start there. | unchanged |
| AR-33 | %s runs on your fleet %s, which decides where its instances run. | unchanged |
| AR-34 | %s's region changed from %s to %s. new instances start in %s. existing instances stay where they are. | unchanged |
| AR-35 | %s's region is already %s. nothing changed. | unchanged |
| AR-36 | apps region works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). log in instead: carlos auth login --console <url> | unchanged |
| AR-37 | not found: either %s is not an app in this account, or this console is too old for carlos apps region (deploy a console built from current main) | plainer wording |
| AR-38 |   region --app <name> [--set <region>]   show the region where the app's new<br>                  instances start, or change it with --set. existing<br>                  instances stay where they are. changing it is for account<br>                  owners and deployment operators. | clearer wording; preserved indentation and line breaks |
| AR-40 | `carlos apps list` shows each app's own region, the region where its new instances start. For an app with a region, it shows the region set when the app was created or changed later. For an app on a fleet, it shows the fleet instead. Where new instances start can differ from where existing instances run. For a pooled app, the app's Running page in the console shows where its instances start. | clarified region, fleet, pooled, and existing-instance behavior |
| AR-41 | `carlos apps region` shows where an app's new instances start, and `--set` changes that default: | clarified that the region is the default for new instances |
| AR-42 | An app's region is only where its new instances start. Changing it moves nothing: instances that already exist stay where they are, and only instances created afterwards start in the new region. Use `carlos move` to move one that exists. The new region must be one the platform offers, able to start instances now, and allowed for this app's instances. An app on a fleet is refused because the fleet decides where its instances run. Use `carlos apps place` instead. The command also refuses an app whose instances start in a pool or an app in the Trash. Account owners and deployment operators can change the region with this command or in the Region section of the app's settings in the console. The console records who changed it, from what and to what, in the app's activity. After a change, `carlos deploy --region` must name the app's current region. | clarified restrictions and deploy behavior |
| AR-43 | That is the app's current region after any `carlos apps region --set`. If `carlos deploy --region` names another region, deploy stops before shipping anything. Deploy never moves an instance to match the app's region. | made the deploy constraint explicit |

**Flags**

- None.
## Pass 2 (AR-15, AR-16)

| key | new | why |
|---|---|---|
| AR-15 | Region for new instances | Form label; no final full stop. |
| AR-16 | Change region | Button label; no final full stop, matching “Change fleet”. |

**Flags**

- None.
## Pass 3 (after Astra round 1: AR-22 new, AR-32 and AR-42 revised)

| key | new | why |
|---|---|---|
| AR-22 | this console names no home region (CONSOLE_HOME_REGION is unset), so an app's region cannot be changed | added the missing refusal reason |
| AR-32 | %s's region is %s. for apps not using a pool, new instances start there; pooled apps start new instances in the home region | avoids claiming the region always controls new instances |
| AR-42 | An app's region sets where its new instances start, except for apps whose instances start in a pool. Those instances start in the home region instead. Changing the region moves nothing: existing instances stay where they are, and only instances created afterwards start in the new region when the app uses its region. Use `carlos move` to move one that exists. The new region must be one the platform offers, able to start instances now, and allowed for this app's instances. An app on a fleet is refused because the fleet decides where its instances run. Use `carlos apps place` instead. The command also refuses an app whose instances start in a pool because the app's region does not decide where its new instances start. It also refuses an app in the Trash. Account owners and deployment operators can change the region with this command. In the console, the Region control is on the app's settings page, which only account members can open. Owners and deployment operators who are members can use the control. A deployment operator who is not a member must use the command. The console records who changed it, from what and to what, in the app's activity. After a change, `carlos deploy --region` must name the app's current region. | corrected pooled-app behavior and console access rules |

**Flags**

- The overlap check could not reach its service because network/DNS access was blocked. No files were edited.