# Console navigation: copy deck

Every new or changed user-facing string of the console navigation plan
(`2026-10-25-console-ux-nav.md`, spec `2026-10-25-console-ux-perf-design.md`,
Part 1). The gate is `internal/console/approved_nav_copy_test.go`
(`TestNavCopyDeckIsApprovedAndApplied`).

Approved 2026-10-25 by delegation: Luna pass (LUNA-COPY-REVIEW-CONSOLE-UX-NAV.md).
Luna changed 4 rows (NAV-C16, C28, C38, C66), flagged none, and left 40
alone. Its answer to the Logs filter question: labels sit beside their
controls.

Fix round 1: NAV-C38 was re-run alone (LUNA-COPY-BRIEF-CONSOLE-UX-NAV-C38.md,
answer appended to the review file). Luna kept the condition (KEEP) and
restored it in the text below.

The rules:

- One table, columns `| id | where | old | new | checked by | status |`. A row
  is one line.
- `where` is a path relative to `internal/console/`, then a short location
  note in parentheses. The gate searches the file named by the first token.
- `new` is the approved text, used verbatim by the task that writes it. It is
  `(removed)` for a string that goes.
- `checked by` is `gate` (a plain string the gate finds literally in the
  file, once the owning task lists its id in `navCopyBuilt`) or the name of
  the owning task's test, which the gate only checks exists.
- `status` is `pending`, then `approved` or `removed`. No pending row may
  reach code or a template.
- No em dashes in `new`. A full stop and a new sentence instead.
- Human text only. Error fragments, diagnostics, JSON keys and URLs are not
  rows.
- Placeholders: `<n>` a whole number, `<app>` an app's name, `<name>` an
  account's name. `<a>` marks where a link starts and ends.
- Redirects (`/deployments`, `/pipeline`, `/settings/advanced`) carry no
  flash. None is added.
- Strings that move unchanged are not rows: the Placement section's
  sentences, the Errors and Analytics settings blocks, the Control plane
  card, and the canary and tag contents.
- Ids are not renumbered. The gaps (C05 to C09, C17 to C20 and so on) are
  deliberate.

| id | where | old | new | checked by | status |
|---|---|---|---|---|---|
| NAV-C01 | deployments.go (`deploymentsCopy.Title`: tab label, Overview tile heading, every "Managed on" pointer) | Deployments / Release history | Releases | TestAppTabBarIsOneLevel | approved |
| NAV-C02 | templates/appnav.html (tab 5, was a Logs sub-tab) | Errors | Errors | TestAppTabBarIsOneLevel | approved |
| NAV-C03 | templates/appnav.html (tab 6, was a Logs sub-tab) | Availability | Availability | TestAppTabBarIsOneLevel | approved |
| NAV-C04 | templates/appnav.html (tab 7, was a Logs sub-tab) | Analytics | Analytics | TestAppTabBarIsOneLevel | approved |
| NAV-C10 | templates/app_instances.html (heading) | Instances | Running | TestRunningTabHeadingAndToolbar | approved |
| NAV-C11 | browserrestart.go (`AppButton`, Running heading row) | Restart | Restart app | gate | approved |
| NAV-C12 | templates/app_instances.html (health links) | All | All `<n>` | TestRunningTabHeadingAndToolbar | approved |
| NAV-C13 | templates/app_instance.html (back link) | Instances | Running | TestRunningLeftoversNameTheTab | approved |
| NAV-C14 | templates/account_review.html (banner link) | Instances | Running | TestRunningLeftoversNameTheTab | approved |
| NAV-C15 | templates/app_settings.html (General, Account, no-instances link) | Instances | Running | TestRunningLeftoversNameTheTab | approved |
| NAV-C16 | templates/fleet_byo.html ("Then") | The box appears on your fleet page within minutes — it self-reports on a heartbeat cadence, not instantly. From there, place an app on it with `carlos apps place` or from the app's Instances tab. | The box appears on your fleet page within minutes. It reports in on a heartbeat, so the page does not update instantly. From there, place an app on it with `carlos apps place`, or in the app's Settings under Placement. | TestRunningLeftoversNameTheTab | approved |
| NAV-C21 | templates/app_releases.html (callout heading) | (new) | (removed: the console pages of 2026-12 replaced it, copy review r5uqlcpitur4e46toanlu3il4i) | TestReleasesPageOrder | removed |
| NAV-C22 | templates/app_releases.html (section heading) | (new) | (removed: the console pages of 2026-12 replaced it, copy review r5uqlcpitur4e46toanlu3il4i) | TestReleasesPageOrder | removed |
| NAV-C23 | deployments.go (`Target`, Live now column) | Target version | (removed: the console pages of 2026-12 replaced it, copy review r5uqlcpitur4e46toanlu3il4i) | TestReleasesPageOrder | removed |
| NAV-C24 | deployments.go (`Observed`, Live now column) | Observed versions | (removed: the console pages of 2026-12 replaced it, copy review r5uqlcpitur4e46toanlu3il4i) | TestReleasesPageOrder | removed |
| NAV-C25 | deployments.go (`NoTarget`) | No target published | (removed: the console pages of 2026-12 replaced it, copy review r5uqlcpitur4e46toanlu3il4i) | TestReleasesPageOrder | removed |
| NAV-C26 | deployments.go (`NoChannels`, Live now empty state) | Open Release history for the commands to publish your first version. | (removed: the console pages of 2026-12 replaced it, copy review r5uqlcpitur4e46toanlu3il4i) | TestReleasesPageOrder | removed |
| NAV-C27 | deployments.go (`Instances`, link text in the Instances cell) | View instances | (removed: the count itself links to Running) | TestReleasesPageOrder | removed |
| NAV-C28 | templates/app_releases.html (under Live now; reworded for #1776 once Live now gained a Before column, approved in copy review nnoahsipml5f4ljk77zlbwtubm, 2026-12-09) | Roll back puts the previous build back straight away and skips the safety delay. You confirm first and see which build it lands on. | Roll back puts the build before back straight away and skips the safety delay. You confirm first. | gate | approved |
| NAV-C29 | templates/app_releases.html (section heading) | All versions (`<n>`) | Versions | TestReleasesTab | approved |
| NAV-C30 | templates/app_releases.html (link under Versions when an older page exists) | (new) | Older versions | TestReleasesOlderVersionsAreReachable | approved |
| NAV-C35 | templates/app_releases.html (link under Versions on page 2 and later) | (new) | Newer versions | TestReleasesOlderVersionsAreReachable | approved |
| NAV-C45 | templates/app_releases.html (Versions, a page past the last one) | (new) | No versions on this page. | gate | approved |
| NAV-C31 | templates/app_releases.html (fold) | Release pipeline — channels, test versions, and the promotion ladder | (removed: the console pages of 2026-12 replaced it, copy review r5uqlcpitur4e46toanlu3il4i) | TestReleasesPageOrder | removed |
| NAV-C32 | templates/app_releases.html (fold; was a heading, and part of "Test versions and rolling back") | Canaries | Canaries | TestReleasesPageOrder | approved |
| NAV-C33 | templates/app_releases.html (fold; was a heading) | Tags | Tags | TestReleasesPageOrder | approved |
| NAV-C34 | templates/app_releases.html (one-channel fold, and the "Rolling back" heading) | Test versions and rolling back / Rolling back | (removed) | TestOneChannelAppKeepsCanariesAndRollback | removed |
| NAV-C36 | templates/app_overview.html (safety delay, unreadable) | Safety delay: this app's setting can't be read right now, so the delay stays on. Repair it on the Release history tab. | Safety delay: this app's setting can't be read right now, so the delay stays on. Repair it on the Releases tab. | TestNoLinkPointsAtDeployments | approved |
| NAV-C37 | templates/app_overview.html (safety delay, on) | Safety delay: **on** — new versions wait before going live. Managed on Release history. | Safety delay: **on**. New versions wait before going live. Managed on Releases. | TestNoLinkPointsAtDeployments | approved |
| NAV-C38 | templates/app_overview.html (safety delay, off, with nudge) | Safety delay: off — new versions go live as soon as they're promoted. This app looks like it's serving real users — consider turning it on, on Release history. | Safety delay: off. New versions go live when you make them live, without a delay. This app looks like it's serving real users. Consider turning it on from Releases. | TestNoLinkPointsAtDeployments | approved |
| NAV-C39 | templates/app_settings.html (Delete, production note) | It is marked as production right now, which blocks deletion — turn the safety delay off on the Release history tab first. | It is marked as production right now, which blocks deletion. Turn the safety delay off on the Releases tab first. | TestNoLinkPointsAtDeployments | approved |
| NAV-C40 | server.go (`setAppSettingsSection`) | (new) | Placement | TestAppSettingsSectionRoutes | approved |
| NAV-C41 | server.go (`setAppSettingsSection`) | (new) | Errors and analytics | TestAppSettingsSectionRoutes | approved |
| NAV-C42 | server.go (`setAppSettingsSection`) | Advanced | (removed) | TestAppSettingsSectionRoutes | removed |
| NAV-C43 | templates/app_errors.html (help line) | The level is set on the Settings tab. | The level is set in `<a>`Settings, under Errors and analytics`</a>`. | TestTelemetryHintsLinkTheSection | approved |
| NAV-C44 | templates/app_analytics.html (analytics off) | Turn it on for this app or for the whole account on the `<a>`Settings`</a>` tab. | Turn it on for this app in `<a>`Settings, under Errors and analytics`</a>`, or for the whole account in the account's `<a>`Settings`</a>`. | TestTelemetryHintsLinkTheSection | approved |
| NAV-C50 | server.go (`appLogsCopy.Level` field, set in `handleAppLogs`; the Logs level label) | All levels (label repeating its own first option) | Level | TestLogsToolbar | approved |
| NAV-C60 | templates/apps.html (eyebrow) | (new) | Account · `<name>` | TestPageHeadsOnAccountPages | approved |
| NAV-C61 | templates/apps.html (h1 when the account has apps) | `<name>` | Apps | TestPageHeadsOnAccountPages | approved |
| NAV-C62 | templates/trash.html (eyebrow) | (new) | Account · `<name>` | TestPageHeadsOnAccountPages | approved |
| NAV-C63 | templates/newaccount.html (eyebrow) | (new) | Accounts | TestPageHeadsOnAccountPages | approved |
| NAV-C64 | templates/trash.html (row button) | Delete “`<app>`” permanently | Delete permanently | TestTrashDeleteSitsInItsRow | approved |
| NAV-C65 | templates/trash.html (heading) | Delete now | (removed; its paragraph stays, above the table) | TestTrashDeleteSitsInItsRow | removed |
| NAV-C66 | templates/newaccount.html (help paragraph) | Names are deliberately not unique — two accounts may both be called “blog”. Identity is the short id in the URL, so there is nothing to squat. You will be its first owner, and you can invite teammates from the account's page. | Names are deliberately not unique. Two accounts may both be called “blog”. Identity is the short id in the URL, so nobody can reserve a name. You will be its first owner, and you can invite teammates from the account's Team page. | gate | approved |
