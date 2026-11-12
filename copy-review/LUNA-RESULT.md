| id | new text (or “keep”) | why |
|---|---|---|
| `cli.subdomain.short` | `give an account a name for its app addresses` | Shorter and avoids “readable.” |
| `cli.subdomain.set.short` | `give an account a name` | Plain and consistent with the feature. |
| `cli.subdomain.remove.short` | `remove an account's name` | Shorter, clearer action. |
| `cli.subdomain.show.short` | `show an account's name` | Matches the revised terminology. |
| `cli.subdomain.inventory.short` | `list unused labels under the apps domain` | “Unused labels” is clearer than “nobody holds yet.” |
| `cli.subdomain.flag.account` | keep | Clear and specific. |
| `cli.subdomain.set.done` | `account %s now has the name %s. its apps answer at <app>.%s and at their old addresses too` | Leads with the result and avoids repeating “subdomain.” |
| `cli.subdomain.set.serving` | keep | Short and clear. |
| `cli.subdomain.set.issuing` | `the certificate for *.%s is still being issued. addresses under it should work in a minute or two` | “Should” avoids overpromising timing. |
| `cli.subdomain.remove.done` | `account %s no longer has a subdomain. its apps answer only at their %s addresses` | More direct word order. |
| `cli.subdomain.show.none` | keep | Clear. |
| `cli.subdomain.show.name` | `account %s has the name %s` | Matches the operator-facing terminology. |
| `cli.subdomain.show.foreign` | `these hosts belong to other accounts:` | Complete sentence and clearer heading. |
| `cli.subdomain.inventory.heading` | `unused labels under %s. give one to an account to add hosts under it:` | Shorter and clearer next step. |
| `cli.subdomain.inventory.empty` | `every label under %s is an account sqid or an assigned subdomain` | Explains both kinds of occupied label. |
| `refuse.shape` | `%q cannot be a subdomain. use lowercase letters, digits and hyphens, up to 63 characters, and do not start or end with a hyphen` | Smoother instruction. |
| `refuse.sqid_shaped` | `%q could be another account's own label later. pick a name with 7 or more letters, or with i, l, o, a digit or a hyphen in it` | “Later” is plainer; “with” makes the choice clearer. |
| `refuse.reserved` | keep | Clear. |
| `refuse.held` | keep | Clear without identifying the account. |
| `refuse.infrastructure` | `%q would conflict with an address this deployment uses. pick another name` | Avoids the jargon in “sit over.” |
| `refuse.occupied` | `other accounts already have hosts under %s:` | Clear enough as a list heading. |
| `refuse.has_one` | keep | Clear next step. |
| `refuse.unreadable` | `could not check which accounts hold names under %s. nothing changed. try again` | “Which accounts” is clearer than “who.” |
| `refuse.rolled_back` | `something else appeared under %s while it was being set. the name was not set:` | Clearer result and follows the full-stop rule. |
| `refuse.rollback_failed` | `could not undo the change, so %s is still held by account %s. run \`carlos accounts subdomain remove --account %s\`` | Removes the unclear “it” while preserving the command exactly. |
| `refuse.remove_blocked` | keep | Clear next step. |
| `refuse.not_operator` | keep | Clear. |
| `refuse.host_claims` | `subdomains cannot be changed while host assignment is on` | Avoids the internal-sounding “claims.” |
| `refuse.create.unassigned` | `nothing can be added under %s until an account has that subdomain. ask a platform operator to assign it to this account` | Clearer ownership and next step. |
| `refuse.create.other_account` | keep | Clear and neutral. |
| `refuse.create.unreadable` | `could not check which account holds %s. try again` | “Which account” is precise. |
| `console.settings.subdomain.label` | keep | Title case and clear. |
| `console.settings.subdomain.none` | keep | Appropriate single-word state. |
| `console.app.sqid_url.label` | keep | Clearly distinguishes the lasting sqid URL. |

FLAGS:

- `refuse.occupied`: the context does not explicitly say what `%s` contains. I assumed it is the proposed subdomain or label.
- `cli.subdomain.set.done`: the three placeholders are understandable from context, but `%s` is reused for both the account name and full hostname. Consider documenting them as `account sqid`, `name`, and `name.apps-domain`.
- `refuse.host_claims`: Paul should confirm the operator-facing term for the shelved mode. “Host assignment” is plainer, but may not match the feature’s established name.
- `cli.subdomain.set.issuing`: confirm whether “a minute or two” is an intentional user-facing estimate.