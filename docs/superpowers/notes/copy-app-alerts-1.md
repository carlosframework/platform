# App alerts slice 1: approved copy

Approved by Paul in the copy review on 2026-12-08, with no edits (review `ula7scpx5qmx4epata4byyrzhu`). Each id is the key in `alertPageCopy` (`internal/console/alertpages.go`) or `alertCopy` (`internal/console/alertnotify.go`). Change a string here first, then in the code.

## Fleet > Alerts, Rules

- `rules.when.copy_unhealthy` (Fires when): A copy of a replicated app has not been running for longer than the threshold. Each box is its own alert, listing the app copies on it.
- `rules.th.copy_unhealthy` (Threshold label): Not running for (minutes)
- `rules.off_default.copy_unhealthy` (Off by default note): Off until you turn it on. On a fleet that hosts other people's apps, it reports their copies too.
## Fleet > Alerts, Rules, per-app settings

- `rules.apps.heading` (Heading): Per-app settings
- `rules.apps.help` (Help): Give one app its own threshold, or turn the rule on or off for that app alone. Every other app follows the rule above.
- `rules.apps.account` (Account field label): Account
- `rules.apps.app` (App field label): App
- `rules.apps.on` (On choice): On for this app
- `rules.apps.off` (Off choice): Off for this app
- `rules.apps.save` (Save button): Save for this app
- `rules.apps.row.minutes` (Row: own threshold): %[1]s: %[2]d minutes
- `rules.apps.row.off` (Row: off): %s: off
- `rules.apps.row.on` (Row: on, rule's threshold): %s: on
- `rules.apps.remove` (Remove button): Remove
- `rules.apps.saved` (Saved message): Saved for %s.
- `rules.apps.removed` (Removed message): Removed. %s follows the rule again.
- `rules.apps.err.unknown` (Unknown app error): There is no app %[2]s in account %[1]s.
## Fleet > Alerts, Rules, notes under the rule

- `rules.copy.note.old` (Hubs on an older release): These hubs need a newer release before their copies are checked: %s.
- `rules.copy.note.size` (Hubs over the size limit): These hubs report too much to include copy health, so their copies are not checked: %s.
- `rules.copy.note.multihub` (Copies seen by two hubs): More than one hub reports these copies, so they are not checked: %s.
## Alert message (Slack, email, webhook)

- `rule.copy_unhealthy.title` (Rule name): Copies not running
- `rule.copy_unhealthy.what` (What is wrong): App copies on %s have stopped running.
- `rule.copy_unhealthy.what.none` (What is wrong, no box named): App copies have stopped running.
- `rule.copy_unhealthy.how_long` (How long you have): Each app still serves from its other copies, with less room to spare. If those stop too, the app is down.
- `rule.copy_unhealthy.what_to_do` (What to do): Open the app's page to see which copy stopped, then check the box it runs on.
