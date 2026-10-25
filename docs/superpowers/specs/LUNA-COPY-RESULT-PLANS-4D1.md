# Luna copy result: plans 4d-1

Model gpt-5.6-luna (codex exec, reasoning medium), run on docs/superpowers/specs/LUNA-COPY-BRIEF-PLANS-4D1.md, 2026-10-25. Applied verbatim. Copy approved by delegation (Luna).

| key | new | why |
|---|---|---|
| `usage.sidecars` | `%d above the per-app worker limit of %d` | Avoids “1 workers” while keeping both counts clear. |
| `usage.custom_domains` | `%d custom domains, all of which this plan does not include` | Makes clear that all domains are affected. |
| `banner.lapse_grace` | This account's plan no longer covers %s. On %s, anything not covered is turned off. For apps, instances and workers, the newest go first unless you choose what stays. Custom domains are all turned off when the plan does not include them. Settings and data are kept, and covered things come back within a few minutes. Only owners can choose. | Handles each affected type without wrongly applying “newest” to domains. |
| `cli.lapse_grace` | this account's plan no longer covers %s. on %s, anything not covered is turned off. apps, instances and workers go newest first unless you choose what stays. custom domains are all turned off when the plan does not include them. settings and data are kept. covered things come back within a few minutes. only owners can choose | Lower case, no final full stop, and accurate for each resource type. |
| `email.lapse_grace` | - %s. On %s, anything not covered is turned off. Apps, instances and workers go newest first unless you choose what stays. Custom domains are all turned off when the plan does not include them. Settings and data are kept. | Preserves the email format while covering the grace-period facts. |
| `banner.lapse_off` | Turned off because this account's plan no longer covers them: %s. Settings and data are kept. Covered things come back within a few minutes. Only owners can choose what stays. | States that items are turned off, not deleted, and avoids promising permanent retention. |
| `cli.lapse_off` | turned off because this account's plan no longer covers them: %s. settings and data are kept. covered things come back within a few minutes. only owners can choose what stays | Lower case, no final full stop, and preserves the recovery behavior. |
| `email.lapse_off` | - Turned off: %s. Settings and data are kept. Covered things come back within a few minutes. | Gives the email recipient the key post-grace facts. |
| `email.lapse_off_list` | Turned off: %s.\n\nChoose what stays for apps, instances and workers:\n%s | Avoids implying that custom domains can be selected when they are all affected. |
| `audit.turned_off` | plan: %s turned off because %s | No change needed. It follows the audit format. |
| `audit.turned_on` | plan: %s turned back on | No change needed. |
| `audit.reason.running_things` | the plan covers %d apps and instances | No change needed. |
| `audit.reason.sidecars` | the plan covers %d workers per app | No change needed. |
| `audit.reason.custom_domains` | the plan does not include custom domains | No change needed. |
| `keep.title` | Choose what stays | No change needed. |
| `keep.intro` | This account's plan covers %d apps and instances, with a per-app limit of %d workers. Choose what stays. Anything else is turned off. For apps, instances and workers, the newest go first. Custom domains are all turned off when the plan does not include them. Settings and data are kept either way. | Fixes the singular/plural issue and distinguishes domains from ordered resources. |
| `keep.save` | Save | No change needed. |
| `keep.too_many` | You chose %d, but the plan covers %d. Choose fewer and save again. | Shorter and clearer. |
| `keep.stale` | Something you chose is no longer there. Look at the list again and save. | “Chose” is clearer than “ticked” and works across controls. |
| `keep.saved` | Saved. The change reaches your apps within a few minutes. | No change needed. |
| `keep.nothing` | Nothing to choose. This account's plan covers everything it runs. | Replaces the colon with a full stop. |
| `keep.link` | Choose what stays | No change needed. |
| `keep.failed` | Could not read what this account runs. Try again in a moment. | No change needed. |
| `keep.on` | On | No change needed. |
| `keep.off` | Turned off | No change needed. |
| `edge.title` | Not available | No change needed. |
| `edge.heading` | This site is not available right now | No change needed. |
| `edge.body` | If you own this site, sign in to the console for help. | Removes references to plans, payment, billing and the account. |

## Flags

- The brief does not explicitly say whether custom domains appear on the keep page. These strings assume they do not offer individual choices: when the plan excludes custom domains, all of them are turned off.
- The brief uses “workers” in user-facing copy even though the key is `sidecars`. I kept “workers” because that is the approved terminology in the examples.