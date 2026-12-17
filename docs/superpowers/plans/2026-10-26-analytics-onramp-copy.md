# Analytics on-ramp: copy deck

Every new or changed user-facing string of the analytics on-ramp plan
(`2026-10-26-analytics-onramp.md`). The gate is
`internal/console/approved_analytics_onramp_copy_test.go`
(`TestAnalyticsOnrampCopyDeckIsApprovedAndApplied`).

Approved 2026-10-26 by delegation: Luna pass, round 1
(LUNA-COPY-REVIEW-ANALYTICS-ONRAMP.md, brief LUNA-COPY-BRIEF-ANALYTICS-ONRAMP.md).
Luna changed 7 rows (AN-C02, C04, C06, C15, C21, C22, C40), flagged none, and
left 21 alone. A round with nothing flagged ends the review (AGENTS.md,
stopping rule 1). The text below is Luna's, verbatim.

The create-app journey (2026-12-17) moved AN-C10, C11 and C16 into
`journeycopy.go`, shortened C10, and replaced C12 to C15 with one link to
Account settings. The owner approved that design and Luna reviewed its copy.

AN-C42 was added after round 1 and reviewed alone
(LUNA-COPY-BRIEF-ANALYTICS-ONRAMP-C42.md, answer appended to the review
file): Luna added one sentence, flagged nothing.

The rules (the same as the console navigation deck,
`2026-10-25-console-ux-nav-copy.md`):

- One table, columns `| id | where | old | new | checked by | status |`. A row
  is one line.
- `where` is a path relative to `internal/console/`, then a short location
  note in parentheses. The gate searches the file named by the first token.
- `new` is the approved text, used verbatim by the task that writes it. It is
  `(removed)` for a string that goes.
- `checked by` is `gate` (a plain string the gate finds literally in the
  file, once the owning task lists its id in `onrampCopyBuilt`) or the name of
  the owning task's test, which the gate only checks exists.
- `status` is `pending`, then `approved` or `removed`. No pending row may
  reach code or a template.
- No em dashes in `new`. A full stop and a new sentence instead.
- Human text only. Error fragments, diagnostics, JSON keys and URLs are not
  rows.
- Placeholders: `<app>` an app's name, `<state>` the word on or off,
  `<count>` the word edge or off. `<a>` marks where a link starts and ends.
- Strings that stay as they are are not rows: the Analytics tab's tables,
  chart and range toolbar, and the settings forms' own labels.

What the strings are for:

- The Analytics tab, when analytics is off for the app, stops pointing at
  Settings. It says what is counted and, for an owner, offers one button that
  turns analytics on for this app and comes back to the tab. A member sees a
  line saying an owner can turn it on. The empty tables and chart are hidden
  while it is off.
- The Create an app form gets a checkbox, ticked when the account's default
  is on. Choosing differently from the account gives the new app its own
  setting. An owner also gets a button that makes the current choice the
  account default, which covers every app in the account without its own
  setting. A member sees the checkbox but cannot change it.
- New accounts start with analytics on. Existing accounts are unchanged.
- `carlos apps create` gains `--analytics` and `--no-analytics`.

| id | where | old | new | checked by | status |
|---|---|---|---|---|---|
| AN-C01 | templates/app_analytics.html (analytics off, first sentence, bold) | Analytics is off for this app (from the account). | Analytics is off for this app. | gate | approved |
| AN-C02 | templates/app_analytics.html (analytics off, what is counted) | When on, the edge counts HTML page views and daily visitors as it serves them: no JavaScript, no cookie, no stored IP. A visitor is a salted hash that changes every day. | When analytics is on, the edge counts HTML page views and daily visitors. No JavaScript, no cookie, no stored IP. | gate | approved |
| AN-C03 | templates/app_analytics.html (analytics off, owner's button) | (new) | Turn on analytics | gate | approved |
| AN-C04 | templates/app_analytics.html (analytics off, what a member sees instead of the button) | (new) | An account owner can turn on analytics. | gate | approved |
| AN-C05 | templates/app_analytics.html (analytics off, the pointer to Settings; was NAV-C44) | Turn it on for this app in `<a>`Settings, under Errors and analytics`</a>`, or for the whole account in the account's `<a>`Settings`</a>`. | (removed) | TestAnalyticsTabOffStateOwner | removed |
| AN-C06 | analyticsview.go (flash on the Analytics tab after Turn on analytics) | (new) | Analytics is on for this app. Page views appear here as they are counted. | gate | approved |
| AN-C10 | journeycopy.go (checkbox label) | Count page views and visitors with analytics | Count page views and visitors | gate | approved |
| AN-C11 | journeycopy.go (under the checkbox) | (new) | No JavaScript, no cookie, no stored IP. | gate | approved |
| AN-C12 | templates/app_new.html (under the checkbox, the account's default is on) | This account's default is on. | (removed) | TestNewAppFormAnalyticsFollowsAccount | removed |
| AN-C13 | templates/app_new.html (under the checkbox, the account's default is off) | This account's default is off. | (removed) | TestNewAppFormAnalyticsFollowsAccount | removed |
| AN-C14 | templates/app_new.html (owner's button under the checkbox) | Make this the account default | (removed) | TestNewAppFormAnalyticsFollowsAccount | removed |
| AN-C15 | templates/app_new.html (owner's note beside the button) | The account default also applies to every existing app without its own setting. | (removed) | TestNewAppFormAnalyticsFollowsAccount | removed |
| AN-C16 | journeycopy.go (member's note; the checkbox is shown but cannot be changed) | (new) | Only an owner can change this. | gate | approved |
| AN-C17 | analyticsonramp.go (flash: a member's form chose differently from the account default) | (new) | Only an owner can change analytics for a new app. Nothing was created. | gate | approved |
| AN-C18 | analyticsonramp.go (flash: the app was created but its analytics setting failed to save) | (new) | Created app `<app>`, but its analytics setting could not be saved. Set it in Settings, under Errors and analytics. | TestNewAppAnalyticsWriteFailureSaysSo | approved |
| AN-C19 | analyticsview.go (flash on the create form after Make this the account default, on) | (new) | Analytics is now on for every app in this account without its own setting. | gate | approved |
| AN-C20 | analyticsview.go (flash on the create form after Make this the account default, off) | (new) | Analytics is now off for every app in this account without its own setting. | gate | approved |
| AN-C21 | templates/account_settings.html (Analytics, last sentence of the help) | Whether that needs consent where your visitors are is your call, which is why it is off until you turn it on. | Whether that needs consent where your visitors are is your call. New accounts start with analytics on. | gate | approved |
| AN-C22 | templates/app_settings.html (Errors and analytics, last sentence of the Analytics help) | Whether that needs consent where your visitors are is your call, which is why it is off until you turn it on. | Whether that needs consent where your visitors are is your call. New accounts start with analytics on. | gate | approved |
| AN-C30 | ../../apps.go (`carlos apps create` flag help, `--analytics`) | (new) | turn analytics on for the new app (default: follow the account) | gate | approved |
| AN-C31 | ../../apps.go (`carlos apps create` flag help, `--no-analytics`) | (new) | turn analytics off for the new app (default: follow the account) | gate | approved |
| AN-C32 | ../../apps.go (`carlos apps create` output, the app has its own setting) | (new) | analytics: `<state>`, set for this app | TestAppsCreateAnalyticsLine | approved |
| AN-C33 | ../../apps.go (`carlos apps create` output, the app follows the account) | (new) | analytics: `<state>`, following the account | TestAppsCreateAnalyticsLine | approved |
| AN-C34 | ../../apps.go (`carlos apps create` error, the console did not confirm the choice) | (new) | the app `<app>` was created, but the console did not confirm its analytics setting. Set it with: carlos analytics --app `<app>` --set-count `<count>` | TestAppsCreateAnalyticsMismatch | approved |
| AN-C35 | ../../apps.go (`carlos apps create` error, both flags given) | (new) | choose --analytics or --no-analytics, not both | gate | approved |
| AN-C36 | analyticsonramp.go (`carlos apps create` refusal printed to a member) | (new) | only an owner can choose analytics for a new app. Leave out --analytics and --no-analytics to follow the account | gate | approved |
| AN-C40 | ../../docs/site/cli.md (carlos analytics, first paragraph) | Off until you turn it on, for one app or for the whole account. | New accounts start with analytics on. Turn it on or off for one app or for the whole account. | gate | approved |
| AN-C41 | ../../docs/site/cli.md (carlos apps, after the `--region` example) | (new) | `--analytics` or `--no-analytics` turns analytics on or off for the new app. Without either, the app follows the account's setting. Only an owner can choose differently from the account. | gate | approved |
| AN-C42 | ../../analytics_cmd.go (`carlos analytics --help`, first paragraph; found after round 1, reviewed alone in a second Luna pass) | Off until you turn it on. | New accounts start with analytics on. Existing accounts keep their current setting. | gate | approved |
