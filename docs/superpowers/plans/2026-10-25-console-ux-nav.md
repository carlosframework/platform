# Console navigation and layout (Part 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One-level app tab bar, a single Releases page, a Running tab that names itself and has one tidy toolbar, a settings sidebar that holds Placement and "Errors and analytics", and the small consistency fixes of spec 1.6, all in the console's existing style.

**Architecture:** Template and handler changes inside `internal/console`. Old URLs become gated 303 redirects through one helper (`appRedirect`) that runs the same session and membership gate as the page, so a non-member still gets the byte-identical 404. CSS stays inline in `templates/layout.html`; one new `.toolbar` rule replaces `form.listctl`, the `#logs-filter` stacked-label rules and the ad hoc `form.small` filter rows. Every new or changed string comes from one copy deck, reviewed by a Luna pass before any template changes.

**Tech Stack:** Go 1.26, `html/template` (embedded `templates/*.html`), `net/http` mux patterns, the console test fixture (`newConsoleFixture`, `newBrowser`, `get`, `postForm`, `assertNonMember404` in `server_test.go`), headless Chromium for the visual check.

**Spec:** `docs/superpowers/specs/2026-10-25-console-ux-perf-design.md`, Part 1 (sections 1.1 to 1.4 and 1.6). Section 1.5 is out of scope (see Global Constraints). Part 2 has its own plans.

**Merge order:** this plan lands BEFORE perf plan 2 (`2026-10-25-console-perf-2-fixes.md`). Perf plan 2 is rewritten against the templates and handlers this plan leaves behind, and owns converting this plan's Releases, Running and Settings tests to the page-plus-fragment shape when it defers those parts (coordinator ruling on Astra finding 12, 2026-10-25). Perf plan 1 (`2026-10-25-console-perf-1-measure.md`) lands BEFORE this plan, and this plan is written against its signatures: `Versions(ctx context.Context, s release.Store, acct, app string) ([]VersionView, error)` and `Assemble(ctx, …)` (perf 1 Task 4, `view.go:552,941`), with callers already passing a request context.

## Global Constraints

- **Scope.** Spec 1.1, 1.2, 1.3, 1.4, 1.6 only. Section 1.5 (operator nav for `/fleet*`) is replaced by a separate Rastrillo redesign: do not plan or touch it. Do not restyle any `/fleet*` operator template or any economics template: `fleet.html`, `store_approvals.html`, `metrics.html`, `economics.html`, `economics_accounts.html`, `architecture.html`, `fleetdetail.html` stay byte-identical. That drops the store "Decline" button and the economics accounts toolbar from 1.6. The account pages `/a/{sqid}/fleet` and `/a/{sqid}/fleet/byo` are not operator pages; only `fleet_byo.html`'s one copy row (NAV-C16) changes there.
- **Look.** The console's overall look stays the same. These are structure and consistency fixes using the existing variables (`--accent`, `--rule`, `--bad`, `--ink`, `--muted`, `--bg`, `--accent-soft`); new CSS uses only those, so dark mode keeps working.
- **Copy deck first.** Task 1 builds `docs/superpowers/plans/2026-10-25-console-ux-nav-copy.md`: every new or changed user-facing string with id, where, old, new, checked by, status. A Luna pass (codex, `gpt-5.6-luna`) reviews it before any template changes. Later tasks use the approved deck text **verbatim** and add their ids to `navCopyBuilt` (Task 1's gate). A string not in the deck is not written.
- **House voice.** No em dashes in new or changed strings: use a full stop and a new sentence, continuing in lower case where the string is CLI or error text, normal sentence case in page prose. Human text only. Error fragments, diagnostics, JSON keys and URLs stay out of the deck. No tenant names in code, tests, fixtures or copy: new tests and examples use neutral names (`shop`, `example.com`, `web-1.example.com`). Existing fixtures (`kass`, `titogo`) are reused as they are, never newly introduced.
- **Copy scope trap.** Before applying a rewrite, count the string's occurrences at the base commit (`git grep -n '<text>' 0d2e2762 -- internal/console`) and change only the occurrences the deck row names. "Instances" as a column header or a count noun ("Instances: 3 / 4") stays.
- **URLs keep working.** Old URLs answer with a 303 redirect, never a 404: `/deployments` to `/releases`, `/pipeline` (GET) to `/settings/pipeline`, `/settings/advanced` to `/settings`. `POST /pipeline`, `POST /place`, and every other POST keep their path and behaviour. No new routes are registered, so `testdata/claim-routes.txt` does not change. **The perf walk moves with them:** perf plan 1 (landed first) walks every screen in `TestConsoleScreensMeetTheBudget` through `perfTargets` in `internal/console/perfwalk_test.go` (`type perfTarget struct { Path string; Expect int; Anonymous bool }`, keyed by route pattern) and checks every target's status, `over` records included. The commit that turns a page into a 303 also changes that screen's `perfTargets` entry to `Expect: 303` and adds a 200 target for the canonical page when the walk does not already reach it (Tasks 3, 5, 7). A new target whose warm call count exceeds the screen's allowance gets a `perf-budgets.txt` record with a reason, in perf 1's grammar, never a `skip`.
- **Gate order unchanged.** Console security gates stay session, CSRF, owner (byte-identical 404), `requireFreshAuth` last. Redirects run the session and membership gate (`accountApp`) before answering, so a non-member gets the same 404 an unknown account gets, never a 303.
- **Part 2 seam.** This plan lands first (see Merge order). Perf plan 2 later edits `handleAppInstances`, `handleAppSettings`/`populateAppSettings` and `handleAppReleases`, so keep each page's data flow explicit: Task 3 names every `p.Detail` field and store read the Releases page uses, in one place, so perf 2 can move them behind its cache without re-deriving them. Put new logic in named helpers. Behaviour perf 2 must keep: a failed version listing costs only the Versions part, never Live now (`TestReleasesLiveNowSurvivesListingFailure`). Do not add caching or timing here, and do not touch `instances.Report` or `assembleChannels`.
- **Tests.** Run only touched packages' tests, with `-run`. Never full `make test` locally; CI does the full run. `gofmt -l internal/console` prints nothing; `go vet ./internal/console/` is clean; `GOOS=darwin go build ./...` and `GOOS=windows go build ./...` pass. Leave `GOCACHE` at its default. Heavy runs (`TestClaimConsoleMutationInvariant`) go through `nice -n 19`, once per task that changes its tables.
- **Commits.** One commit per task, on branch `console-ux-perf`. Every message ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Never `git checkout -- <file>` in this worktree. Per Paul (2026-10-23), open one amadan task per plan task on the branch and advance it as the task closes.
- **Scratch.** Under a directory made with `mktemp -d "$TMPDIR/…"`, removed by its exact path at the end. Never delete by pattern or glob. Nothing started (Chromium, test servers) outlives the task.

## Review Focus

1. **A form posted from a page loaded before the change** carries `back=deployments`. It must land on `/releases` (directly, not through a 404). Pinned in Task 3: `TestReleaseBackTabOnlyAcceptsLocalDestinations` maps `deployments` to `releases`.
2. **A non-member or unknown account opening an old URL** (`/deployments`, `/pipeline`, `/settings/advanced`) must get the byte-identical 404, not a 303 that confirms the app exists. Pinned in Tasks 3 and 6 with `assertNonMember404` on each old URL.
3. **The release listing fails** (bucket hiccup) on the merged page. Live now must still render with its Roll back and instance links; only the Versions part says it could not list. Pinned in Task 3: `TestReleasesLiveNowSurvivesListingFailure`.
4. **A plain member opens Settings, Placement.** They must see where the app runs but get no Move form; on Running they no longer see Placement at all. Pinned in Task 5: `TestAppSettingsPlacementSection` (member half).
5. **A filtered Running list** (`?health=Asleep` or a search): "All" must show the app's whole count, not the filtered count, and clicking it must clear only the health filter. Pinned in Task 4: `TestInstancePageAllCountIsUnfiltered` plus the `All <n>` assertion in `TestRunningTabHeadingAndToolbar`.

---

## File Structure

| File | Responsibility | Tasks |
|---|---|---|
| `docs/superpowers/plans/2026-10-25-console-ux-nav-copy.md` | The copy deck (create) | 1 |
| `docs/superpowers/plans/LUNA-COPY-BRIEF-CONSOLE-UX-NAV.md` | Luna's brief (create) | 1 |
| `docs/superpowers/plans/LUNA-COPY-REVIEW-CONSOLE-UX-NAV.md` | Luna's answer, unedited (create) | 1 |
| `internal/console/approved_nav_copy_test.go` | Deck gate and `navCopyBuilt` (create) | 1, then each task adds ids |
| `internal/console/appnav_test.go` | Tab bar tests and `appTabLabels`, `cssBlock` helpers (create) | 2, 4, 8 |
| `internal/console/navsnapshot_test.go` | Opt-in HTML snapshots for the visual check (create) | 2 |
| `internal/console/appredirect.go` | `appRedirect` gated 303 helper (create) | 3 |
| `internal/console/templates/appnav.html` | Nine tabs; `lognav` deleted | 2 |
| `internal/console/templates/app_releases.html` | The single Releases page | 3 |
| `internal/console/templates/app_deployments.html` | Deleted | 3 |
| `internal/console/deployments.go` | `deploymentsCopy`, `liveNowTargets`, `releaseBackTab`, `versionsPageParam` | 3 |
| `internal/release/candidates.go`, `internal/console/view.go` | `VersionCandidatesPage`, `VersionsPage` (older versions, newest 20 per page) | 3 |
| `internal/console/templates/app_instances.html`, `app_instance.html`, `account_review.html`, `fleet_byo.html` | Running heading, toolbar, leftovers | 4, 5 |
| `internal/console/browserrestart.go`, `listquery.go` | `AppButton`, `AllCount` | 4 |
| `internal/console/templates/layout.html` | `.toolbar`, `.btn-secondary`, `.sectionhead`, fold summaries, header wrap | 3, 4, 6, 8 |
| `internal/console/templates/app_logs.html`, `app_errors.html`, `app_availability.html`, `app_analytics.html` | Toolbar, hint links | 6, 7 |
| `internal/console/appsettings.go`, `server.go` (`handleAppSettings`, `setAppSettingsSection`), `fleets.go` (`handleAppPlace`), `controlplane.go`, `pipelinepage.go` | Settings sections and redirects | 5, 7 |
| `internal/console/templates/app_settings.html` | Placement, Errors and analytics, Advanced folded | 5, 7 |
| `internal/console/templates/apps.html`, `trash.html`, `newaccount.html`, `account_settings.html` | Page heads, danger style, settings rows | 8 |

---

### Task 1: Copy deck, Luna review and the deck gate

**Files:**
- Create: `docs/superpowers/plans/2026-10-25-console-ux-nav-copy.md`
- Create: `docs/superpowers/plans/LUNA-COPY-BRIEF-CONSOLE-UX-NAV.md`
- Create: `docs/superpowers/plans/LUNA-COPY-REVIEW-CONSOLE-UX-NAV.md` (Luna's output)
- Create: `internal/console/approved_nav_copy_test.go`

**Interfaces:**
- Produces: the deck, one Markdown table with columns `| id | where | old | new | checked by | status |`. `where` is a path relative to `internal/console/` plus a short location note in parentheses. `new` is `(removed)` for a string that goes. `checked by` is `gate` (a plain string the gate finds literally) or the name of the owning task's test. `status` is `pending`, then `approved` or `removed`.
- Produces: `var navCopyBuilt = map[string]bool{}` in `approved_nav_copy_test.go`. Each later task adds the ids it applies.
- Produces: `func parseNavCopyDeck(t *testing.T) []navCopyRow` with `type navCopyRow struct{ ID, Where, Old, New, CheckedBy, Status string }`.

- [ ] **Step 1: Write the deck** with these rows (proposed text, before Luna). `<n>`, `<app>`, `<name>` are placeholders; HTML shown is the markup the string sits in.

| id | where | old | new | checked by |
|---|---|---|---|---|
| NAV-C01 | deployments.go (`deploymentsCopy.Title`: tab label, Overview tile heading, every "Managed on" pointer) | Deployments / Release history | Releases | TestAppTabBarIsOneLevel |
| NAV-C02 | templates/appnav.html (tab 5, was a Logs sub-tab) | Errors | Errors | TestAppTabBarIsOneLevel |
| NAV-C03 | templates/appnav.html (tab 6, was a Logs sub-tab) | Availability | Availability | TestAppTabBarIsOneLevel |
| NAV-C04 | templates/appnav.html (tab 7, was a Logs sub-tab) | Analytics | Analytics | TestAppTabBarIsOneLevel |
| NAV-C10 | templates/app_instances.html (heading) | Instances | Running | TestRunningTabHeadingAndToolbar |
| NAV-C11 | browserrestart.go (`AppButton`, Running heading row) | Restart | Restart app | gate |
| NAV-C12 | templates/app_instances.html (health links) | All | All `<n>` | TestRunningTabHeadingAndToolbar |
| NAV-C13 | templates/app_instance.html (back link) | Instances | Running | TestRunningLeftoversNameTheTab |
| NAV-C14 | templates/account_review.html (banner link) | Instances | Running | TestRunningLeftoversNameTheTab |
| NAV-C15 | templates/app_settings.html (General, Account, no-instances link) | Instances | Running | TestRunningLeftoversNameTheTab |
| NAV-C16 | templates/fleet_byo.html ("Then") | The box appears on your fleet page within minutes — it self-reports on a heartbeat cadence, not instantly. From there, place an app on it with `carlos apps place` or from the app's Instances tab. | The box appears on your fleet page within minutes. It reports in on a heartbeat, so not instantly. From there, place an app on it with `carlos apps place`, or in the app's Settings under Placement. | TestRunningLeftoversNameTheTab |
| NAV-C21 | templates/app_releases.html (callout heading) | (new) | What's next | gate |
| NAV-C22 | templates/app_releases.html (section heading) | (new) | Live now | gate |
| NAV-C23 | deployments.go (`Target`, Live now column) | Target version | Should run | TestReleasesPageOrder |
| NAV-C24 | deployments.go (`Observed`, Live now column) | Observed versions | Running | TestReleasesPageOrder |
| NAV-C25 | deployments.go (`NoTarget`) | No target published | Nothing published yet | gate |
| NAV-C26 | deployments.go (`NoChannels`, Live now empty state) | Open Release history for the commands to publish your first version. | Nothing is live yet. Ship your first version with the commands under Versions. | gate |
| NAV-C27 | deployments.go (`Instances`, link text in the Instances cell) | View instances | (removed: the count itself links to Running) | TestReleasesPageOrder |
| NAV-C28 | templates/app_releases.html (under Live now; replaces the "Rolling back" section) | Puts the previous build back in front of everyone straight away — rollbacks skip the safety delay. You'll be asked to confirm, and told which build it lands on. | Roll back puts the previous build back straight away and skips the safety delay. You are asked to confirm first, and told which build it lands on. | gate |
| NAV-C29 | templates/app_releases.html (section heading) | All versions (`<n>`) | Versions | TestReleasesTab |
| NAV-C30 | templates/app_releases.html (link under Versions when an older page exists) | (new) | Older versions | TestReleasesOlderVersionsAreReachable |
| NAV-C35 | templates/app_releases.html (link under Versions on page 2 and later) | (new) | Newer versions | TestReleasesOlderVersionsAreReachable |
| NAV-C45 | templates/app_releases.html (Versions, a page past the last one) | (new) | No versions on this page. | gate |
| NAV-C31 | templates/app_releases.html (fold) | Release pipeline — channels, test versions, and the promotion ladder | Channels and the promotion ladder | gate |
| NAV-C32 | templates/app_releases.html (fold; was a heading, and part of "Test versions and rolling back") | Canaries | Canaries | TestReleasesPageOrder |
| NAV-C33 | templates/app_releases.html (fold; was a heading) | Tags | Tags | TestReleasesPageOrder |
| NAV-C34 | templates/app_releases.html (one-channel fold, and the "Rolling back" heading) | Test versions and rolling back / Rolling back | (removed) | TestOneChannelAppKeepsCanariesAndRollback |
| NAV-C36 | templates/app_overview.html (safety delay, unreadable) | Safety delay: this app's setting can't be read right now, so the delay stays on. Repair it on the Release history tab. | Safety delay: this app's setting can't be read right now, so the delay stays on. Repair it on the Releases tab. | TestNoLinkPointsAtDeployments |
| NAV-C37 | templates/app_overview.html (safety delay, on) | Safety delay: **on** — new versions wait before going live. Managed on Release history. | Safety delay: **on**. New versions wait before going live. Managed on Releases. | TestNoLinkPointsAtDeployments |
| NAV-C38 | templates/app_overview.html (safety delay, off, with nudge) | Safety delay: off — new versions go live as soon as they're promoted. This app looks like it's serving real users — consider turning it on, on Release history. | Safety delay: off. New versions go live as soon as they're promoted. This app looks like it's serving real users. Consider turning it on, on Releases. | TestNoLinkPointsAtDeployments |
| NAV-C39 | templates/app_settings.html (Delete, production note) | It is marked as production right now, which blocks deletion — turn the safety delay off on the Release history tab first. | It is marked as production right now, which blocks deletion. Turn the safety delay off on the Releases tab first. | TestNoLinkPointsAtDeployments |
| NAV-C40 | server.go (`setAppSettingsSection`) | (new) | Placement | TestAppSettingsSectionRoutes |
| NAV-C41 | server.go (`setAppSettingsSection`) | (new) | Errors and analytics | TestAppSettingsSectionRoutes |
| NAV-C42 | server.go (`setAppSettingsSection`) | Advanced | (removed) | TestAppSettingsSectionRoutes |
| NAV-C43 | templates/app_errors.html (help line) | The level is set on the Settings tab. | The level is set in `<a>`Settings, under Errors and analytics`</a>`. | TestTelemetryHintsLinkTheSection |
| NAV-C44 | templates/app_analytics.html (analytics off) | Turn it on for this app or for the whole account on the `<a>`Settings`</a>` tab. | Turn it on for this app in `<a>`Settings, under Errors and analytics`</a>`, or for the whole account in the account's `<a>`Settings`</a>`. | TestTelemetryHintsLinkTheSection |
| NAV-C50 | server.go (`appLogsCopy.Level` field, set in `handleAppLogs`; the Logs level label) | All levels (label repeating its own first option) | Level | TestLogsToolbar |
| NAV-C60 | templates/apps.html (eyebrow) | (new) | Account · `<name>` | TestPageHeadsOnAccountPages |
| NAV-C61 | templates/apps.html (h1 when the account has apps) | `<name>` | Apps | TestPageHeadsOnAccountPages |
| NAV-C62 | templates/trash.html (eyebrow) | (new) | Account · `<name>` | TestPageHeadsOnAccountPages |
| NAV-C63 | templates/newaccount.html (eyebrow) | (new) | Accounts | TestPageHeadsOnAccountPages |
| NAV-C64 | templates/trash.html (row button) | Delete “`<app>`” permanently | Delete permanently | TestTrashDeleteSitsInItsRow |
| NAV-C65 | templates/trash.html (heading) | Delete now | (removed; its paragraph stays, above the table) | TestTrashDeleteSitsInItsRow |
| NAV-C66 | templates/newaccount.html (help paragraph) | Names are deliberately not unique — two accounts may both be called “blog”. Identity is the short id in the URL, so there is nothing to squat. You will be its first owner, and you can invite teammates from the account's page. | Names are deliberately not unique. Two accounts may both be called “blog”. Identity is the short id in the URL, so there is nothing to squat. You will be its first owner, and you can invite teammates from the account's Team page. | gate |

Header text: what the deck is, the column rules above, that redirects carry no flash (none is added), and that strings moved unchanged (the Placement section's sentences, the Errors and Analytics settings blocks, the Control plane card, the canary and tag contents) are not rows.

- [ ] **Step 2: Write the Luna brief** in the shape of `LUNA-COPY-BRIEF-ROOTFS.md`: Paul delegated the review; read the deck and the spec's Part 1; house rules (no em dashes, full stop and a new sentence; plain words; neutral names; keep placeholders, `<a>` boundaries and backticked commands exactly; do not change facts; NAV-C26 and NAV-C28 must not use the words "Promote", "edge" or "ladder", because one-channel apps hide that vocabulary; tab and section labels stay short nouns); flag anything not human text. Also ask one question: should the Logs filter keep visible labels beside each control (the plan's default) or stack them; answer in the flags list. Output: changes table `ID | current | new | why`, flags list, one count line.

- [ ] **Step 3: Run the Luna pass.** Put the command in a script under a scratch dir and run it with the Bash sandbox disabled (codex writes under `~/.codex`):

```bash
codex exec -m gpt-5.6-luna -c model_reasoning_effort="medium" -s read-only \
  -c 'sandbox_permissions=["disk-full-read-access"]' \
  -C /home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-ux-perf \
  -o docs/superpowers/plans/LUNA-COPY-REVIEW-CONSOLE-UX-NAV.md \
  "Read docs/superpowers/plans/LUNA-COPY-BRIEF-CONSOLE-UX-NAV.md and follow it." </dev/null
```

Expected: the review file exists with a changes table. Check the startup header does not say `reasoning effort: none`.

- [ ] **Step 4: Apply Luna's changes** to the `new` column verbatim, set every row `approved` or `removed`, and add the line "Approved 2026-10-25 by delegation: Luna pass (LUNA-COPY-REVIEW-CONSOLE-UX-NAV.md)." Rows Luna flags as fact conflicts go to Paul before Task 2 starts; the rest of the plan waits only on those rows.

- [ ] **Step 5: Write the gate test** `TestNavCopyDeckIsApprovedAndApplied` in `approved_nav_copy_test.go`:
  - `parseNavCopyDeck` reads `../../docs/superpowers/plans/2026-10-25-console-ux-nav-copy.md`; fails if fewer than 40 rows parse.
  - Every row's status is `approved` or `removed`; none is `pending`.
  - No `new` cell contains `—` (U+2014).
  - For each row with `CheckedBy == "gate"` and `navCopyBuilt[ID]`: the file named by the first token of `Where` contains `New` after collapsing runs of whitespace to one space in both.
  - For each row in `navCopyBuilt` whose `CheckedBy` is not `gate`: that test function exists in some `internal/console/*_test.go` file (scan the sources for `func <name>(`).

- [ ] **Step 6: Run it.** `go test ./internal/console/ -run '^TestNavCopyDeckIsApprovedAndApplied$' -count=1`. Expected: PASS with `navCopyBuilt` empty. Then set one status cell to `pending` temporarily, confirm it FAILS, and set it back.

- [ ] **Step 7: Commit** the deck, brief, review and test: `git commit -m "Console nav copy deck, Luna-reviewed, and its gate"` (message ends with the Co-Authored-By line).

---

### Task 2: One-level app tab bar

**Files:**
- Modify: `internal/console/templates/appnav.html:13-30` (nine tabs; delete the `lognav` define)
- Modify: `internal/console/templates/app_logs.html:5`, `app_errors.html:5`, `app_availability.html:5`, `app_analytics.html:5` (drop `{{template "lognav" .}}`)
- Modify: `internal/console/templates/app_deployments.html:7-10`, `app_releases.html:5-8` (drop the Deployments sub-tab bars)
- Modify: `internal/console/deployments.go:23-31` (`Title: "Releases"`, per NAV-C01; keep `History` for now, Task 3 removes it)
- Create: `internal/console/appnav_test.go`, `internal/console/navsnapshot_test.go`
- Modify: `internal/console/server_test.go:522` (`TestReleasesTab`), `internal/console/deployments_test.go:45` (both assert the old Deployments `aria-current`)

**Interfaces:**
- Produces: `func appTabLabels(t *testing.T, body string) (labels []string, current string)` in `appnav_test.go`. It cuts `<nav class="tabs" aria-label="App sections">` to the next `</nav>` and returns each `<a>`'s text in order plus the one carrying `aria-current="page"` (fails the test on zero or two).
- Produces: `TestNavSnapshots`, skipped unless `CONSOLE_SNAPSHOT_DIR` is set. It signs in on `newConsoleFixture`, adds route `web-1.example.com` (`App: "kass", Account: fx.sqid, Kind: "instance", Status: "ready"`), and writes the body of each GET to `$CONSOLE_SNAPSHOT_DIR/<name>.html`: `overview` `/apps/kass`, `running` `/apps/kass/instances`, `releases` `/apps/kass/releases`, `logs`, `errors`, `availability`, `analytics`, `activity`, `settings` `/apps/kass/settings`, `placement` `/apps/kass/settings/placement`, `apps` `/`, `trash` `/trash`, `account-settings` `/settings`. A non-200 page is written anyway.
- Tab `ActiveTab` keys (unchanged, set by `appPage`): `overview`, `instances`, `releases`, `logs`, `errors`, `availability`, `analytics`, `activity`, `settings`. Releases tab href is `{{.Nav}}/apps/{{.AppName}}/releases`.

- [ ] **Step 1: Write the failing test** `TestAppTabBarIsOneLevel` in `appnav_test.go` (fixture `newConsoleFixture`, `signInPaul`):

```go
want := []string{"Overview", "Running", "Releases", "Logs", "Errors", "Availability", "Analytics", "Activity", "Settings"}
for path, current := range map[string]string{
	"/apps/kass": "Overview", "/apps/kass/instances": "Running", "/apps/kass/releases": "Releases",
	"/apps/kass/logs": "Logs", "/apps/kass/errors": "Errors", "/apps/kass/availability": "Availability",
	"/apps/kass/analytics": "Analytics", "/apps/kass/activity": "Activity",
	"/apps/kass/settings": "Settings", "/apps/kass/settings/domains": "Settings",
} {
	status, _, body := get(t, c, fx.u(path))
	// status == 200
	labels, cur := appTabLabels(t, body)
	// reflect.DeepEqual(labels, want); cur == current
	// strings.Count(body, `class="tabs"`) == 1   (no sub-tab bar)
	// !strings.Contains(body, `aria-label="Logs"`)
	// strings.Contains(body, `href="`+fx.path("/apps/kass/releases")+`" `) // the Releases tab
}
```

- [ ] **Step 2: Run it.** `go test ./internal/console/ -run '^TestAppTabBarIsOneLevel$' -count=1`. Expected: FAIL, labels are the six-tab list.
- [ ] **Step 3: Implement.** Rewrite the `tabs` nav in `appnav.html` to nine `<a>` elements, one `eq .ActiveTab` per tab, Releases linking `/releases`. Delete `{{define "lognav"}}` and every `{{template "lognav" .}}`. Delete both `<nav class="tabs" aria-label="{{.DeploymentsCopy.Title}}">` blocks. Set `deploymentsCopy.Title` to the approved NAV-C01 text.
- [ ] **Step 4: Update the two old assertions:** `server_test.go:522` and `deployments_test.go:45` now look for `/apps/kass/releases" aria-current="page">` on `/releases`; on `/deployments` drop the `aria-current` expectation (Task 3 turns that URL into a redirect).
- [ ] **Step 5: Write `TestNavSnapshots`** per the Interfaces block. Add NAV-C01 to C04 to `navCopyBuilt`.
- [ ] **Step 6: Run** `go test ./internal/console/ -run 'TestAppTabBarIsOneLevel|TestReleasesTab|TestDeploymentRoutesAndHistory|TestNavCopyDeck|TestNavSnapshots' -count=1`. Expected: PASS (snapshots SKIP).
- [ ] **Step 7: Visual check, tab bar.**

```bash
SNAP=$(mktemp -d "$TMPDIR/console-nav-snap.XXXXXX")
CONSOLE_SNAPSHOT_DIR="$SNAP" go test ./internal/console/ -run '^TestNavSnapshots$' -count=1
for p in overview logs; do for w in 1280 390; do
  chromium --headless=new --no-sandbox --disable-gpu --hide-scrollbars \
    --user-data-dir="$SNAP/profile" --window-size=$w,900 \
    --screenshot="$SNAP/$p-$w.png" "file://$SNAP/$p.html"
done; done
```

Open each PNG with the Read tool. Pass: nine tabs in order with Overview (or Logs) underlined; no second tab row on Logs; at 390 px the tab bar wraps onto two or three lines with nothing cut off. Leave `$SNAP` for later tasks' checks or remove it with `rm -r -- "$SNAP"`.
- [ ] **Step 8: Commit** `appnav.html`, the four tab templates, both deployment templates, `deployments.go`, the tests: `git commit -m "Console: one-level app tab bar with Errors, Availability and Analytics as tabs"`.

---

### Task 3: Releases as one page; /deployments redirects

**Files:**
- Create: `internal/console/appredirect.go`
- Modify: `internal/console/server.go:1527` (register `s.appRedirect("/releases")` for `GET /a/{sqid}/apps/{app}/deployments`), `server.go:3587-3644` (`handleAppReleases`), `server.go:3965` (activity channel link to `/releases`)
- Modify: `internal/console/deployments.go` (copy struct, `liveNowTargets`, `releaseBackTab`, `versionsPageParam`)
- Modify: `internal/release/candidates.go:41-67` (`VersionCandidatesPage`; `VersionCandidates` becomes a wrapper), `internal/console/view.go:930-971` (`VersionsPage`; `Versions` becomes a wrapper)
- Test: `internal/release/versions_test.go`, `internal/console/view_test.go`
- Modify: `internal/console/templates/app_releases.html` (whole page body; `canaries`, `apptags` defines keep their contents; delete `solorollback`)
- Delete: `internal/console/templates/app_deployments.html`
- Modify: `internal/console/templates/app_overview.html:55,69,71,75`, `app_settings.html:563` (`DeploymentsCopy.History` becomes `.Title`; NAV-C36 to C39 text)
- Modify: `internal/console/templates/layout.html` (`.reveal > summary h2 { display: inline; font-size: inherit; margin: 0; }`)
- Test: `internal/console/deployments_test.go`, `server_test.go` (`TestReleasesTab`), `pipelinepage_test.go:23-60,129-180`, `claim_invariant_fixtures_test.go:792`, `claim_invariant_probes_read_test.go:124`, `perfwalk_test.go` (`perfTargets`)

**Interfaces:**
- Produces: `func (s *Server) appRedirect(sub string) http.HandlerFunc` in `appredirect.go`. Calls `s.accountApp(w, r)`; on `ok` answers `http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/apps/"+url.PathEscape(app)+sub, http.StatusSeeOther)`. No flash, query string dropped. Task 7 reuses it.
- Produces: `func liveNowTargets(view *AppView, targets []deploymentTarget) []deploymentTarget` in `deployments.go`. For `view.OneChannelPipeline()` it keeps only targets whose `Channel` is declared in `view.Pipeline.Channels`; otherwise it returns `targets` unchanged.
- Produces: `func VersionCandidatesPage(ctx context.Context, s Store, acct, app string, offset, max int) (versions []string, more, ranked bool, err error)` in `release/candidates.go`. Same single listing as today (`rankedVersionStamps` on a ModLister, `s.List` otherwise); a ranked answer is `cands[offset:offset+max]` clamped to the slice, `more` true when `len(cands) > offset+max`. An unranked answer returns every version with `more` false (the caller pages after sorting, as today). `VersionCandidates(ctx, s, acct, app, max)` becomes `VersionCandidatesPage(ctx, s, acct, app, 0, max)` minus `more`, so its five callers see no change.
- Produces: `func VersionsPage(ctx context.Context, s release.Store, acct, app string, page int) (views []VersionView, more bool, err error)` in `view.go`. `ctx` flows into `VersionCandidatesPage` and every `release.GetManifest` read (no `context.Background()`), so perf 1's spans and cancellation cover the new reads. `page` is 1-based; offset `(page-1)*versionsCap`. Ranked: manifest reads only for the page's at most 20 candidates, then the existing built_at sort within the page. Unranked: fetch and sort all (today's fake-store path), then slice the page and set `more`. Perf 1's `Versions(ctx, s, acct, app)` keeps its signature and becomes `VersionsPage(ctx, s, acct, app, 1)` minus `more`, so Overview and the API keep their exact output and their callers do not change.
- Produces: `func versionsPageParam(r *http.Request) int` in `deployments.go`: `?page=` parsed as an integer in `[1, maxVersionsPage]` with `const maxVersionsPage = 1000`; anything else (absent, `0`, negative, non-numeric, over the cap) is 1.
- Page fields: `VersionsPageNum int`, `VersionsMore bool` on `page` (server.go, beside `Versions`).
- **S3 cost per Releases view, unchanged from today on every page:** one listing of `apps/<app>/releases/` (a paginated LIST, as now) plus at most 20 manifest GETs. Page 2 and later cost the same as page 1. For the perf plans: these are the reads perf 2 caches; page 1 is the hot entry, pages 2+ are rare and may stay uncached, but their count is bounded the same way.
- **Releases data flow** (the one list perf 2 moves behind its cache): from `appPage`: `p.Detail.Channels` (Live now targets, What's next via `assembleReleaseSummary`, the Channels fold, promote options), `p.Detail.Routes` (Live now running versions and instance counts via `assembleDeploymentTargets`), `p.Detail.Pipeline` and `p.Detail.OneChannelPipeline` (Live now columns and rows, folds), `p.Detail.Canaries` (Canaries fold), `p.Detail.Production` (ladder). Per-request reads in `handleAppReleases`: `PendingChangesForContext` plus `pendingPipeline` (pending card), `VersionsPage` (Versions), `release.ListTags` (tag pills and Tags fold), `release.GetRetention` (retention line), `attachHint` (canary form copy). Live now reads only `p.Detail`; Versions reads only `VersionsPage` and `ListTags`.
- Changes: `deploymentsCopyStrings` becomes `struct{ Title, NoTarget, Target, Observed, NoChannels string }` (History and Instances removed). `releaseBackTab` returns `"releases"` for both `"releases"` and `"deployments"`.
- Page shape (ids are the test's anchors), multi-channel app:
  1. `{{with .ReleaseSummary}}{{if .NextVersion}}<section class="banner" id="whats-next">` with `<h2>` NAV-C21, `CandidateText`, and the existing Make-live form or owner note, unchanged. The old observed-deployment paragraphs (`StatusCopy.ObservedLabel` and friends) are dropped: Live now shows the same per channel.
  2. `{{template "pending" .}}`
  3. `<section id="live-now">` with `<h2>` NAV-C22, the old Deployments table over `liveNowTargets`: columns Channel, NAV-C23, NAV-C24, Instances (the count is `<a href="…/instances?channel=<ch>">{{.Total}}</a>`), and the row's Roll back form (condition and fields verbatim from `app_deployments.html:22-26`, with `back` = `releases`). Then NAV-C28 as `<p class="small">` when `.CanPromote` and Live now has rows. Empty state NAV-C26.
  4. `<section id="versions">` with `<h2>` NAV-C29, the retention line, the versions table (no `<details>`), then the pager: `<a href="{{.Nav}}/apps/{{.AppName}}/releases?page=<n+1>#versions" rel="next">` NAV-C30 when `.VersionsMore`, and `<a href="…/releases?page=<n-1>#versions" rel="prev">` NAV-C35 when `.VersionsPageNum` is above 1 (page 1's link drops `?page=`). With no versions: page 1 shows the existing "Nothing shipped yet" block, a later page shows NAV-C45 and the NAV-C35 link. The rest of the page (What's next, Live now, folds) renders the same on every page.
  5. `<details class="reveal" id="channels-ladder">` summary NAV-C31: `{{template "ladder" .}}`, `<h2>Channels</h2>` and the Channels table **without** its Roll back column (the empty `<th></th>` and the rollback `<td>` go), its two `small` notes.
  6. `<details class="reveal" id="canaries"><summary>` wrapping the `canaries` template's `<h2>Canaries</h2>`; the rest of the template follows inside the details.
  7. `{{if .Tags}}<details class="reveal" id="tags"><summary>` wrapping `apptags`' `<h2>Tags</h2>`.
- One-channel app (`.Detail.OneChannelPipeline`): the same order, minus item 5; the Live now table has no Channel column; the one-channel hint paragraph links `/settings/pipeline`.

- [ ] **Step 1: Write the failing tests** in `deployments_test.go`:
  - `TestReleasesPageOrder`: `newConsoleFixture`; `shipVersion(t, fx, "kass", "v3")`; `seedChannel(t, fx, "kass", "beta", "v3")`; `seedChannel(t, fx, "kass", "stable", "v2")`; publish and `release.EnsureTag` a `0.5.0-1` release as `server_test.go:2262-2278` does. GET `/apps/kass/releases` as Paul. Assert the indexes of `id="whats-next"`, `id="live-now"`, `id="versions"`, `id="channels-ladder"`, `id="canaries"`, `id="tags"` are all found and strictly increasing; `<details class="reveal" id="channels-ladder">`, `id="canaries">`, `id="tags">` appear without ` open`; the Live now section (from `id="live-now"` to `id="versions"`) contains the approved NAV-C23 and NAV-C24 headers and `href="`+fx.path("/apps/kass/instances?channel=stable")+`"`, and not the string `View instances`.
  - `TestReleasesPageHasOneRollBack`: same setup. `_, main, _ := strings.Cut(body, "<main>")`; `strings.Count(main, ">Roll back</button>") == 1` and that index lies between `id="live-now"` and `id="versions"`; `strings.Count(main, "/rollback\"") == 1`; that form carries `name="back" value="releases"`.
  - `TestDeploymentsRedirectsToReleases`: GET `/apps/kass/deployments` gives `303` and Location `fx.path("/apps/kass/releases")`; `assertNonMember404(t, fx, "/apps/kass/deployments")`.
  - `TestReleasesLiveNowSurvivesListingFailure` (replaces `TestDeploymentsDoNotDependOnReleaseListing`, which is deleted): `fx.srv.cfg.Releases = listFailStore{fx.rel}`; GET `/releases` is 200, contains "Could not list this app", `id="live-now"`, and `/apps/kass/instances?channel=stable`.
  - `TestReleasesOlderVersionsAreReachable`: with the fixture's two versions page 1 has no `rel="next"` link. After `shipVersion` of `v10` through `v30` (21 more, 23 in all): page 1 has exactly 20 `<tr id="version-` rows and a `rel="next"` link whose href ends `/releases?page=2#versions` with text NAV-C30; GET `/releases?page=2` has exactly 3 rows, a `rel="prev"` link (NAV-C35) and no `rel="next"`; the union of the `version-` ids on pages 1 and 2 is all 23 shipped versions, with no id on both pages (so version 21 and beyond are reachable). `?page=3` is 200 with zero rows and NAV-C45. `?page=0`, `?page=-1`, `?page=x` and `?page=1001` render page 1's rows.
  - `TestVersionCandidatesPage` (`internal/release/versions_test.go`, the `TestVersionCandidatesRanked` setup with `modStamp`): with five stamped versions, `VersionCandidatesPage(ctx, s, "bab", "kass", 0, 2)` gives the two newest and `more == true`; offset 2 gives the next two, `more == true`; offset 4 gives one, `more == false`; offset 10 gives none, `more == false`. Through `plainStore{s}` it returns all five, `more == false`, `ranked == false`. `VersionCandidates` with max 4 still returns `TestVersionCandidatesRanked`'s exact want.
  - `TestVersionsPageMatchesVersionsOnPageOne` (console): for the fixture, `Versions(context.Background(), fx.rel, fx.sqid, "kass")` equals the views of `VersionsPage(context.Background(), fx.rel, fx.sqid, "kass", 1)`.
  - `TestNoLinkPointsAtDeployments`: GET each of the nine tab URLs from Task 2's table; none contains `/deployments"`; `/apps/kass` contains the approved NAV-C01 text inside the Releases tile's `<h2>`.
  - `TestLiveNowTargetsHidesUndeclaredChannelsOnOneChannelApps` (unit): `AppView{Pipeline: &release.Pipeline{Channels: []release.PipelineChannel{{Name: "edge"}}}}` with targets `edge`, `canary/rc1` keeps only `edge`; a nil pipeline keeps both.
  - Update `TestReleaseBackTabOnlyAcceptsLocalDestinations`: want `"releases"` for both `"releases"` and `"deployments"`, `""` for the rest.
  - Rewrite `TestDeploymentRoutesAndHistory` to read `/releases` only: it contains `/apps/kass/releases#version-v1`, `/apps/kass/instances?channel=stable` and `id="version-v1"`.
- [ ] **Step 2: Update existing assertions:** `TestReleasesTab`: `"All versions ("` becomes `<h2>` + NAV-C29 text + `</h2>`; keep `<h2>Channels</h2>`, `<h2>Canaries</h2>` and the `back=releases` count of 4. `TestOneChannelAppHidesChannelVocabulary`: `aria-label="Release status"` becomes `id="live-now"`. `TestOneChannelAppKeepsCanariesAndRollback`: add `strings.Count(main, ">Roll back</button>") == 1`. Claim tables: fixture reason `claimRead("redirects to the releases page")`; probe `claimRedirectRead("/a/bab/apps/kass/deployments", http.StatusSeeOther, "/a/bab/apps/kass/releases")`.
- [ ] **Step 3: Run** `go test ./internal/console/ -run 'TestReleases|TestDeployment|TestNoLinkPointsAtDeployments|TestLiveNowTargets|TestReleaseBackTab|TestOneChannelApp|TestChannelsTableAndPipelineCardAgreeOnBakeWindow|TestReleaseSummaryStripRenders|TestVersionsPage' -count=1` and `go test ./internal/release/ -run 'TestVersionCandidates' -count=1`. Expected: the new tests FAIL (the release one does not compile until Step 4).
- [ ] **Step 4: Implement** per the Interfaces block. Add `VersionCandidatesPage` and `VersionsPage`; in `handleAppReleases` replace the `Versions(r.Context(), …)` call with `VersionsPage(r.Context(), s.cfg.Releases, acct.Sqid, p.AppName, versionsPageParam(r))` and set `VersionsPageNum`, `VersionsMore`. Delete the `/deployments` branch, set `p.DeploymentTargets = liveNowTargets(p.Detail, assembleDeploymentTargets(p.Detail, acct.Sqid))` and load `p.Pending` exactly as the deleted branch did, before the existing release reads. Register the redirect. Point the activity channel link at `/releases`. Swap `DeploymentsCopy.History` for `.Title` and apply NAV-C36 to C39. Delete `app_deployments.html` and the `solorollback` define.
- [ ] **Step 5: Run** the Step 3 commands plus `go test ./internal/console/ -run 'TestAppTabBarIsOneLevel|TestNavCopyDeck|TestActivity|TestOverview|TestAPIVersion|TestRetention' -count=1` and `go test ./internal/release/ -run 'TestVersionCandidates|TestProgram|TestRootfsShip' -count=1` and `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`. Expected: PASS. Add NAV-C21 to C39 and NAV-C45 to `navCopyBuilt` first.
- [ ] **Step 6: Visual check.** Snapshot `releases` at 1280 and 390 (Task 2 Step 7 commands). Pass: callout, Live now, Versions open; three closed folds whose summaries read as headings; one Roll back.
- [ ] **Step 6b: Update the perf walk in this commit.** In `perfTargets`: `"GET /a/{sqid}/apps/{app}/deployments"` becomes `[]perfTarget{{Path: "/a/" + fx.sqid + "/apps/kass/deployments", Expect: 303}}`; `"GET /a/{sqid}/apps/{app}/releases"` becomes two targets, `/a/<sqid>/apps/kass/releases` and `/a/<sqid>/apps/kass/releases?page=2`, both `Expect: 200` (the fixture's page 2 is the empty-page state, which still runs the listing). Run `go test ./internal/console/ -run '^TestConsoleScreensMeetTheBudget$' -count=1`. Expected: PASS, structural checks clean and every status matching. If `?page=2`'s warm call count exceeds the releases screen's allowance, record it per the Global Constraints.
- [ ] **Step 7: Commit:** `git commit -m "Console: Releases is one page; /deployments redirects to it"` (includes `perfwalk_test.go` and any `perf-budgets.txt` line).

---

### Task 4: Running heading, Restart app and the shared toolbar

**Files:**
- Modify: `internal/console/templates/app_instances.html:6-30`
- Modify: `internal/console/browserrestart.go:15-31` (`AppButton`)
- Modify: `internal/console/listquery.go:124-150` (`AllCount`)
- Modify: `internal/console/templates/layout.html:56-58` (replace `form.listctl` with `.toolbar`; add `.btn-secondary`, `.sectionhead`)
- Modify: `internal/console/templates/app_instance.html:5`, `account_review.html:7`, `app_settings.html:202`, `fleet_byo.html:75-77` (NAV-C13 to C16)
- Test: `internal/console/appnav_test.go`, `listquery_test.go`, `server_test.go:1236,2114`

**Interfaces:**
- Produces: `BrowserRestartCopy.AppButton string`, approved NAV-C11. `Button` stays "Restart" for the per-instance button.
- Produces: `instancePage.AllCount int`, the number of rows before any filter (`len(rows)` in `pageInstanceRows`).
- Produces (Task 6 uses): CSS class `toolbar` on a `<form>`, with rules
  `.toolbar { display: flex; align-items: center; gap: 0.6rem; flex-wrap: wrap; margin: 0 0 0.6rem; }`,
  `.toolbar input, .toolbar select, .toolbar button { height: 2rem; margin: 0; }`,
  `.toolbar label { display: inline-flex; align-items: center; gap: 0.35rem; }`.
  Buttons in a toolbar carry `class="btn-sm"`.
- Produces: `.btn-secondary { background: transparent; color: var(--accent); border: 1px solid var(--rule); }` with `:hover { background: var(--accent-soft); }`, and `.sectionhead { display: flex; align-items: center; justify-content: space-between; gap: 1rem; flex-wrap: wrap; }` with `.sectionhead h2 { margin: 0; }`.
- Produces: `func cssBlock(t *testing.T, body, selector string) string` in `appnav_test.go`: the declarations of the first rule in the page's `<style>` whose selector list equals `selector` exactly; fails if none.
- Markup: `<div class="sectionhead"><h2>Running</h2>{{if .CanRestartApp}}<form … class="inline"><button type="submit" class="btn-sm btn-secondary">{{.BrowserRestartCopy.AppButton}}</button></form>{{end}}</div>`, then `<form method="get" class="toolbar">` holding, in order, the search input, the visually-hidden channel label and select, the checkbox label, `<button type="submit" class="btn-sm">Filter</button>`. Health links: `All {{.InstancePage.AllCount}}`.

- [ ] **Step 1: Write the failing tests.**
  - `TestRunningTabHeadingAndToolbar` (`appnav_test.go`): `newConsoleFixture`; `fx.addRoute` of `web-1.example.com` and `web-2.example.com` (`App: "kass"`, `Account: fx.sqid`, `Kind: "instance"`, `Status: "ready"`). GET `/apps/kass/instances` as Paul. Assert: contains `<h2>Running</h2>`, not `<h2>Instances</h2>`; `class="btn-sm btn-secondary">` + NAV-C11 + `</button>` appears after `<div class="sectionhead">` and before `<form method="get" class="toolbar">`; the toolbar form (cut to its `</form>`) contains `type="search"`, `name="channel"`, `type="checkbox"`, and `<button type="submit" class="btn-sm">Filter</button>`; the health line contains `>All ` followed by the total route count for kass, read from the page's own row count (`strings.Count(body, `class="instance-address"`)`) on an unfiltered GET.
  - `TestToolbarStyle`: `cssBlock(t, body, ".toolbar")` contains `display: flex`, `align-items: center`, `flex-wrap: wrap`; `cssBlock(t, body, ".toolbar input, .toolbar select, .toolbar button")` contains `height: 2rem`; the body has no `form.listctl` rule.
  - `TestInstancePageAllCountIsUnfiltered` (`listquery_test.go`): three `InstanceRow`s with `HealthWord` `Serving`, `Asleep`, `Asleep`; `pageInstanceRows(rows, instanceQuery{Health: "Asleep"}, 50)` gives `AllCount == 3` and `Total == 2`; with `instanceQuery{Q: "nomatch"}` gives `AllCount == 3`, `Total == 0`.
  - `TestRunningLeftoversNameTheTab`: render `accountreviewbanner` through `templates.ExecuteTemplate` with `page{Nav: "/a/bab", AppName: "shop", AccountReview: AccountReview{NoInstances: true}}`  and assert `/apps/shop/instances">` + NAV-C14 + `</a>`; GET `/a/<sqid>/fleet/byo` contains NAV-C16 (whitespace-normalised) and not `Instances tab`; after adding the `web-1.example.com` route as above, GET `/apps/kass/instances/web-1.example.com` contains `>` + NAV-C13 + `</a>`.
  - Update `server_test.go:1236` and `:2114` from `<h2>Instances</h2>` to `<h2>Running</h2>`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestRunningTab|TestToolbarStyle|TestInstancePageAllCount|TestRunningLeftovers|TestAppInstances|TestInstancesTab|TestBrowser' -count=1`. Expected: new tests FAIL.
- [ ] **Step 3: Implement** per Interfaces; apply NAV-C10 to C16 verbatim. The Placement section on this page is untouched here (Task 5 moves it).
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestPageInstanceRows|TestNavCopyDeck|TestAppInstancesPlacement'`. Expected: PASS. Add NAV-C10 to C16 to `navCopyBuilt`.
- [ ] **Step 5: Visual check.** Snapshot `running` at 1280 and 390. Pass: "Running" with "Restart app" at the right end of the same row, outlined, smaller than a primary button; search, select, checkbox and Filter on one line with equal heights and the checkbox text on the controls' centre line; at 390 px the toolbar wraps and Restart app drops under the heading without overflow.
- [ ] **Step 6: Commit:** `git commit -m "Console: Running tab heading, Restart app and one toolbar row"`.

---

### Task 5: Placement moves to Settings

**Files:**
- Modify: `internal/console/appsettings.go:56-66` (add `"placement"`)
- Modify: `internal/console/server.go:3692-3702` (remove the Placement block from `handleAppInstances`; keep the region line), `server.go:3980-4024` (`handleAppSettings` calls the helper for `placement`; nav item)
- Modify: `internal/console/fleets.go:812-815` (`handleAppPlace` back to `/settings/placement`)
- Modify: `internal/console/templates/app_instances.html:60-79` (the region line stays, without the `<h2>Placement</h2>`), `app_settings.html` (new `placement` section)
- Test: `internal/console/fleets_test.go:1243-1410`. `perfwalk_test.go` needs no edit: the `settings/{section}` targets derive from `appSettingsSections`, so adding `placement` adds `/settings/placement` with `Expect: 200`.

**Interfaces:**
- Produces: `func (s *Server) populateAppPlacement(p *page, acct *Account)` in `fleets.go`, beside `appPlacementSection`. It sets `AppPlacement`, `OwnedFleetNames`, `AppPlacementKnown`, and `FlashErr` from the warning when `FlashErr` is empty (the lines removed from `handleAppInstances`, moved verbatim).
- Settings section `placement`: `{{if eq .SettingsSection "placement"}}<h2>Placement</h2>` followed by the old block from `app_instances.html:62-79` verbatim (statement, owner-only Move form posting `{{.Base}}/apps/{{.AppName}}/place`, the data-does-not-move note, the could-not-read line).
- `handleAppPlace`'s `back` redirects to `appSettingsURL(acct.Sqid, app, "placement")`. Its gate order and the `renderClaimAccepted` path are unchanged.
- The region line (`id="app-region-line"`) stays on Running, directly under the toolbar block: it is about where new instances start. *(My call.)*

- [ ] **Step 1: Rename and retarget the tests in `fleets_test.go`:**
  - `TestAppPlacePageMovesAndClears`: both `loc` checks want `fx.path("/apps/titogo/settings/placement")`; the flash GETs read that URL.
  - `TestAppInstancesPlacementSection` becomes `TestAppSettingsPlacementSection`: the owner and member GETs read `/apps/titogo/settings/placement` with the same `want` list and member assertions; add that the owner's `/apps/titogo/instances` contains neither `<h2>Placement</h2>` nor `fx.path("/apps/titogo/place")`.
  - `TestAppInstancesPlacementShowsFleet` becomes `TestAppSettingsPlacementShowsFleet` on `/settings/placement`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAppPlacePage|TestAppSettingsPlacement|TestInstancesTabRegionLine|TestFleetPagePlaceForm' -count=1`. Expected: the three retargeted tests FAIL (404 on the section).
- [ ] **Step 3: Implement** per Interfaces. Add the `placement` nav item after Domains in `setAppSettingsSection` with the approved NAV-C40 label (Task 7 finishes the order).
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestAppSettingsSectionRoutes|TestClaimConsoleMutationInvariant'` (the claim run under `nice -n 19`). Expected: PASS; `TestAppSettingsSectionRoutes` may still list the old nav until Task 7 and must not fail here (it checks presence, not order). Add NAV-C40 to `navCopyBuilt`.
- [ ] **Step 4b: Run the perf walk:** `go test ./internal/console/ -run '^TestConsoleScreensMeetTheBudget$' -count=1`. Expected: PASS, with `/settings/placement` answering 200. Over-allowance calls get a budgets record per the Global Constraints.
- [ ] **Step 5: Commit:** `git commit -m "Console: Placement moves from Running to Settings"`.

---

### Task 6: The toolbar on Logs, Errors, Availability and Analytics

**Files:**
- Modify: `internal/console/templates/app_logs.html:9-49`, `app_errors.html:9-35`, `app_availability.html:9-19`, `app_analytics.html:15-24`
- Modify: `internal/console/server.go:2177` (`type appLogsCopy` gains `Level string`) and `server.go:3753-3757` (the literal in `handleAppLogs` sets it)
- Modify: `internal/console/templates/layout.html:198-201` (delete the four `#logs-filter` rules; the toolbar rules cover it)
- Test: `internal/console/appnav_test.go`, `apilogs_test.go:311`

**Interfaces:**
- Consumes: `.toolbar` from Task 4.
- Produces: `appLogsCopy.Level string` (NAV-C50), used as the level `<label>` text; `AllLevels` stays as the first option.
- Each of the four forms becomes `<form method="get" class="toolbar" …>` (Logs keeps `id="logs-filter"` and every `data-*` attribute); labels stay inline beside their control unless Luna's flags answer said stack them, in which case keep the `#logs-filter` rules and only add the class; every submit or button in these forms gets `class="btn-sm"` (Logs' Follow and Pause buttons too, keeping their ids and `hidden`).

- [ ] **Step 1: Write the failing test** `TestLogsToolbar` in `appnav_test.go`: for `/apps/kass/logs`, `/errors`, `/availability`, `/analytics`, the body contains `class="toolbar"` on the filter form and no `<form method="get" class="small"`; every `<button` inside that form (cut to `</form>`) has `class="btn-sm"`. On Logs: `id="logs-filter"` and `data-url=` survive; the label text before `<select name="level">` is the approved NAV-C50, and `{{.LogCopy.AllLevels}}` appears once, as the first option.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestLogsToolbar|TestAppLogs|TestLogsPage|TestAppErrors|TestAppAvailability|TestAppAnalytics' -count=1`. Expected: `TestLogsToolbar` FAIL.
- [ ] **Step 3: Implement** per Interfaces. Keep `apilogs_test.go:311`'s "All levels" check (the option still says it).
- [ ] **Step 4: Run** the Step 2 command. Expected: PASS. Add NAV-C50 to `navCopyBuilt`.
- [ ] **Step 5: Visual check.** Snapshot `logs` and `errors` at 1280 and 390. Pass: one line of equal-height controls at 1280; clean wrapping at 390; the log terminal still below.
- [ ] **Step 6: Commit:** `git commit -m "Console: one toolbar pattern on Logs, Errors, Availability and Analytics"`.

---

### Task 7: Settings sidebar, Errors and analytics, Advanced folded, /pipeline redirect

**Files:**
- Modify: `internal/console/appsettings.go:56-66` (sections map: add `"errors-analytics"`, remove `"advanced"`)
- Modify: `internal/console/server.go:3980-4024` (`handleAppSettings`, `setAppSettingsSection`), `server.go:1561` (GET `/pipeline` registers `s.appRedirect("/settings/pipeline")`)
- Modify: `internal/console/pipelinepage.go:213-222` (delete `handlePipelineSettings`; keep `handlePipelineSettingsPage` and the POST)
- Modify: `internal/console/controlplane.go:81,223,280` (`"advanced"` becomes `"general"`)
- Modify: `internal/console/errorsview.go:310` (`handleAppErrorLevel`'s `back`) and `internal/console/analyticsview.go:99` (`handleAppAnalyticsSetting`'s `back`): `appSettingsURL(acct.Sqid, app, "general")` becomes `appSettingsURL(acct.Sqid, app, "errors-analytics")`. That one variable carries every success and refusal redirect in each handler (errorsview.go:316,321,329,334; analyticsview.go:105,110,118,126). The account-level handlers below them are unchanged.
- Test: `internal/console/apianalytics_test.go:73-91` (`TestSettingsPagesShowAnalyticsSwitch` reads `/settings`)
- Modify: `internal/console/templates/app_settings.html:356-404` (Errors and Analytics blocks move to `errors-analytics`), `:521-551` (Control plane card moves to the end of General), `app_errors.html:78` (NAV-C43), `app_analytics.html:10-13` (NAV-C44), `app_releases.html` one-channel hint (already `/settings/pipeline` from Task 3)
- Test: `internal/console/appsettings_sections_test.go`, `controlplane_test.go:58,346,359,442,450,495,928,1135,1188`, `claim_invariant_probes_read_test.go:130,133`, `claim_invariant_fixtures_test.go:798`, `perfwalk_test.go` (`perfTargets`)

**Interfaces:**
- Consumes: `appRedirect` (Task 3).
- Sidebar order and keys: `general` General, `domains` Domains, `placement` Placement, `pipeline` Release pipeline, `environments` Environments, `storage` Storage, `email` Email, `features` Feature flags, `errors-analytics` NAV-C41, `delete` Delete. *(URL key `errors-analytics` is my call.)*
- `handleAppSettings`: before `appPage`, `if r.PathValue("section") == "advanced" { s.appRedirect("/settings")(w, r); return }`. `populateAppSettings` is unchanged (it already resolves the telemetry the moved blocks read).
- `appSettingsURL(acct, app, "general")` (already `/settings`) is where the control-plane refusal and both control-plane POSTs point.

- [ ] **Step 1: Write the failing tests** in `appsettings_sections_test.go`:
  - Rewrite `TestAppSettingsSectionRoutes`: each of `general`, `domains`, `placement`, `environments`, `storage`, `email`, `features`, `errors-analytics`, `delete`, `pipeline` answers 200 on `/apps/titogo/settings/<s>`. From `<nav class="settings-nav"` to `</nav>` the link texts are exactly the ten labels in the order above; `Advanced` is absent. GET `/settings/advanced` gives 303 with Location `fx.path("/apps/titogo/settings")`; `assertNonMember404` on `/apps/titogo/settings/advanced` and `/apps/titogo/settings/domains`.
  - `TestErrorsAndAnalyticsSection`: owner GET `/settings` contains neither `/apps/titogo/errors/level"` nor `/apps/titogo/analytics/setting"`, and contains `/apps/titogo/control-plane/set"`; GET `/settings/errors-analytics` contains both form actions, `<h2>Errors</h2>` and `<h2>Analytics</h2>`.
  - `TestTelemetrySavesReturnToTheirSection`: owner POSTs with a valid CSRF. `/apps/titogo/errors/level` with `level=warn` gives 303, Location `fx.path("/apps/titogo/settings/errors-analytics")`, and that page shows the success flash; with `level=bogus` the same 303 and Location, and the page shows "Choose error or warn."; `/apps/titogo/analytics/setting` with `count=edge`, `door=on` (the fields the claim fixture at `claim_invariant_fixtures_test.go:1013` sends) gives the same 303 and Location; with `count=bogus` the same Location and the handler's refusal flash. A member gets the byte-identical 404 on both (unchanged gate).
  - Retarget `TestSettingsPagesShowAnalyticsSwitch`: both GETs read `/apps/titogo/settings/errors-analytics`.
  - `TestTelemetryHintsLinkTheSection`: `/apps/titogo/errors` contains `/apps/titogo/settings/errors-analytics"`; `/apps/titogo/analytics` (analytics off by default) contains the same href and the account settings href `/settings"` inside the NAV-C44 sentence.
  - `TestPipelineSettingsCanonicalSectionURL`: the legacy GET `/apps/titogo/pipeline` gives 303 with Location `fx.path("/apps/titogo/settings/pipeline")`; the POST half is unchanged; add `assertNonMember404(t, fx, "/apps/titogo/pipeline")`.
  - `controlplane_test.go`: every `/settings/advanced` expectation becomes the `/settings` URL. Where the test reads the refusal text, match `"/a/bab/apps/<app>/settings)"` (the message's closing parenthesis), so a leftover `/settings/advanced` fails; `loc` checks at 450 and 495 want `fx.path("/apps/titogo/settings")`; page reads at 346, 359, 442 GET `/settings`.
  - Claim tables: probe for `GET …/pipeline` becomes `claimRedirectRead("/a/bab/apps/titogo/pipeline", http.StatusSeeOther, "/a/bab/apps/titogo/settings/pipeline")`, fixture reason `claimRead("redirects to the pipeline settings section")`; the `settings/{section}` probe reads `/a/bab/apps/titogo/settings/general` for `/apps/titogo/control-plane/set`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAppSettings|TestErrorsAndAnalyticsSection|TestTelemetryHints|TestTelemetrySaves|TestSettingsPagesShowAnalyticsSwitch|TestAppErrorLevel|TestAppAnalytics|TestPipelineSettings|TestControlPlane|TestBucketlessSettings' -count=1`. Expected: new and rewritten tests FAIL.
- [ ] **Step 3: Implement** per Interfaces; apply NAV-C41 to C44 verbatim. Moved blocks move unchanged.
- [ ] **Step 4: Run** the Step 2 command, then `nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1`. Expected: PASS. Add NAV-C41 to C44 to `navCopyBuilt`.
- [ ] **Step 4b: Update the perf walk in this commit.** In `perfTargets`: `"GET /a/{sqid}/apps/{app}/pipeline"` becomes `[]perfTarget{{Path: "/a/" + fx.sqid + "/apps/kass/pipeline", Expect: 303}}`; `"GET /a/{sqid}/apps/{app}/settings/{section}"` keeps its targets derived from `appSettingsSections` (now walking `errors-analytics` and `placement`, still walking `pipeline` as `/settings/pipeline`, no longer deriving `advanced`) and appends one explicit `{Path: "/a/" + fx.sqid + "/apps/kass/settings/advanced", Expect: 303}`. Run `go test ./internal/console/ -run '^TestConsoleScreensMeetTheBudget$' -count=1`. Expected: PASS, with 303 for `/pipeline` and `/settings/advanced` and 200 for `/settings/pipeline`, `/settings/errors-analytics` and `/settings/placement`.
- [ ] **Step 5: Commit:** `git commit -m "Console: settings sidebar gains Placement and Errors and analytics; Advanced folds into General"` (includes `perfwalk_test.go`).

---

### Task 8: Page heads, danger buttons, account settings rows, help text

**Files:**
- Modify: `internal/console/templates/apps.html:78-100`, `trash.html`, `newaccount.html`, `account_settings.html:146,170,178,191,199,217-220`
- Test: `internal/console/appnav_test.go`, `deletion_test.go`

**Interfaces:**
- Page head markup is the existing `.pagehead` (`<div class="pagehead"><p class="eyebrow">…</p><h1>…</h1>[<p class="lede">…</p>]</div>`), as `team.html` uses it. Apps: eyebrow NAV-C60, h1 NAV-C61 when there are apps; the empty state keeps "Welcome to …" as its h1 inside the same head. Trash: eyebrow NAV-C62, h1 "Trash". New account: eyebrow NAV-C63, h1 "New account", the existing lede moves inside. Flash banners stay above the head, as on app pages.
- Trash rows: the last cell holds the Restore form, then (owners only) the delete form `class="settings-row"` with the visually-hidden label, the confirm input and `<button type="submit" class="btn-sm btn-danger">` NAV-C64. The "Delete now" paragraph sits above the table for owners; its h2 goes.
- Account settings: the four `class="signin"` forms become `class="settings-row"`; their buttons get `btn-sm`; "Delete account" gets `btn-sm btn-danger`.

- [ ] **Step 1: Write the failing tests:**
  - `TestPageHeadsOnAccountPages` (`appnav_test.go`): GET `/` (kass exists) has `<div class="pagehead">` before `<h1>` + NAV-C61 + `</h1>` and contains the NAV-C60 eyebrow with the account name; GET `/trash` (via `trashPageFixture`) has the pagehead before `<h1>Trash</h1>`; GET `fx.ts.URL+"/accounts/new"` has the pagehead, the NAV-C63 eyebrow, `<h1>New account</h1>` and NAV-C66 (whitespace-normalised).
  - `TestTrashDeleteSitsInItsRow` (`deletion_test.go`): owner GET `/trash`; the `<tr>` that contains `<td>kass</td>` (cut to `</tr>`) contains `/trash/restore"`, `/trash/delete"` and `class="btn-sm btn-danger">` + NAV-C64; the body has no `<h2>Delete now</h2>`. A plain member's trash page has no `/trash/delete"` (reuse the member setup from `deletion_test.go:320-335`).
  - `TestAccountSettingsFormsUseSettingsRow`: `fx.st.CreateAccount(42, "cdef", "shop", "paul@keymail.dev", time.Now())`; GET `/a/cdef/settings` as Paul; `_, main, _ := strings.Cut(body, "<main>")`; `main` has no `class="signin"`; contains `<form class="settings-row" method="post" action="/a/cdef/delete">` (match the attribute order the template ends up with) and `class="btn-sm btn-danger">Delete account</button>`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestPageHeads|TestTrash|TestAccountSettings|TestCreateAppPage|TestNewAccount' -count=1`. Expected: new tests FAIL.
- [ ] **Step 3: Implement** per Interfaces; apply NAV-C60 to C66 verbatim.
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestDeletion|TestRestore|TestPurge|TestNavCopyDeck'`. Expected: PASS. Add NAV-C60 to C66 to `navCopyBuilt`.
- [ ] **Step 5: Commit:** `git commit -m "Console: page heads, one danger style, settings rows on account settings"`.

---

### Task 9: Header at 390 px, final visual pass and gate

**Files:**
- Modify: `internal/console/templates/layout.html:64-74` (`header`, `header nav`, `header .addr`)
- Test: `internal/console/appnav_test.go`

**Interfaces:**
- CSS: `header { … flex-wrap: wrap; row-gap: 0.5rem; }`; `header nav { … flex-wrap: wrap; gap: 0.5rem 1rem; }`; `header .addr { max-width: 16rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }` (keeps the full address in `title`). Declarations already on those rules stay.

- [ ] **Step 1: Write the failing test** `TestHeaderWrapsOnNarrowScreens`: on any signed-in page, `cssBlock(t, body, "header")` and `cssBlock(t, body, "header nav")` both contain `flex-wrap: wrap`; `cssBlock(t, body, "header .addr")` contains `text-overflow: ellipsis`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run '^TestHeaderWrapsOnNarrowScreens$' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the three rules.
- [ ] **Step 4: Run** it. Expected: PASS.
- [ ] **Step 5: Full visual pass.** Run Task 2 Step 7's commands for every snapshot name at 1280 and 390. Pass, at 390: the header wraps (switcher, then Apps · Fleet · Team · Settings, then the address and Sign out) with nothing past the right edge; the tab bar wraps; the Running toolbar, Logs toolbar and settings sidebar wrap or scroll as before. At 1280: no layout change from before this branch beyond the items this plan names. Then `rm -r -- "$SNAP"`.
- [ ] **Step 6: Branch gate.**

```bash
gofmt -l internal/console internal/release   # prints nothing
go vet ./internal/console/ ./internal/release/
GOOS=darwin go build ./... && GOOS=windows go build ./...
go test ./internal/console/ -run 'TestNavCopyDeck|TestAppTabBar|TestReleases|TestDeployment|TestRunning|TestToolbar|TestLogsToolbar|TestAppSettings|TestErrorsAndAnalytics|TestTelemetryHints|TestPipelineSettings|TestControlPlane|TestPageHeads|TestTrash|TestAccountSettings|TestHeaderWraps|TestOneChannelApp|TestAppPlace|TestInstancePage|TestVersionsPage|TestTelemetrySaves' -count=1
go test ./internal/release/ -run 'TestVersionCandidates' -count=1
nice -n 19 go test ./internal/console/ -run '^TestClaimConsoleMutationInvariant$' -count=1
go test ./internal/console/ -run '^TestConsoleScreensMeetTheBudget$' -count=1
```

Expected: all clean and PASS. Confirm `navCopyBuilt` holds every deck id.
- [ ] **Step 7: Commit:** `git commit -m "Console: header wraps at 390 px"`.

---

## Self-review notes

- **Spec coverage.** 1.1: Task 2 (tabs, no sub-tabs), Task 9 (390 px header). 1.2: Task 4 (heading, Restart app, toolbar, All count, leftovers), Task 5 (BYO pointer now says Settings, Placement). 1.3: Task 3. 1.4: Tasks 5 and 7; "each section is built on its own" is Part 2's (spec 2.4, `populateAppSettings`), named in the Part 2 seam constraint. 1.5: out of scope by instruction. 1.6: toolbar (Tasks 4, 6; economics excluded), danger style (Tasks 3, 8; store Decline excluded as a `/fleet*` page; app delete and Roll back already use it), page heads (Task 8; operator pages excluded), account settings rows (Task 8), help-text pointers (Tasks 7, 8), Trash per-row delete (Task 8). 1.3's "link to older ones": Task 3's pager.
- **Astra review (e9f42e19) dispositions.** Finding 9: accepted, Task 3 now pages Versions (`VersionsPage`, `?page=`) and tests that version 21 onward is reachable; cost stays one listing plus 20 manifest reads per page. Finding 15: accepted, Task 7 moves both app-level POST handlers' redirects and asserts them. Round 6 finding 5: accepted, Tasks 3, 5 and 7 update `perfTargets` in the commit that changes each status (303 for `/deployments`, `/pipeline`, `/settings/advanced`; 200 targets for `/releases`, `/releases?page=2`, `/settings/pipeline`, `/settings/errors-analytics`, `/settings/placement`). Round 2 finding 2: accepted, `VersionsPage` and `VersionCandidatesPage` take `ctx` and the plan uses perf 1's `Versions(ctx, …)`. Finding 12: merge order stated in the header; Task 3 lists the Releases data flow for perf 2; perf 2 owns the fragment-test conversion.
- **Spec citations re-checked against 0d2e2762.** The Overview pointer is now `app_overview.html:69,71,75` (spec says :62) and the tile heading at :55; the settings pointer is `app_settings.html:563` (spec says :494); `fleet_byo.html:76-77`; `lognav` now holds Availability as a fourth sub-tab; an extra leftover link sits at `app_settings.html:202`; the activity feed links channel targets to `/deployments` at `server.go:3965`.

## Decisions taken as my call

1. The region line ("New instances start in …") stays on Running; only the placement statement and Move form move.
2. The fleet BYO guide points at Settings, Placement, not "Running", because the Move form now lives there.
3. The folded Channels table loses its Roll back column, so Live now's is the only one ("only Roll back" outranks "contents unchanged").
4. The old observed-deployment summary paragraph on Releases is dropped; Live now shows the same facts per channel.
5. One-channel apps: Live now hides the Channel column and undeclared channels (canaries), keeping the vocabulary rule.
6. Older versions are reached with `?page=<n>` on the Releases page (newest 20 per page, `rel="next"`/`rel="prev"` links), not a `?before=<version>` cursor: same-second ship stamps tie, so a version cursor could skip or repeat rows, while an offset into the one ranked listing cannot. Revised after Astra finding 9: `carlos releases` is capped at 20 too, so it was no path at all.
7. Pending changes render between What's next and Live now.
8. Fold summaries wrap the existing `<h2>Canaries</h2>` and `<h2>Tags</h2>`, so the headings stay and are not repeated.
9. The settings key for Errors and analytics is `errors-analytics`.
10. Redirects are silent (no flash) and drop the query string.
11. Availability gets the toolbar too, though the spec lists only Running, Logs, Errors and Analytics.
12. Page heads cover Apps, Trash and New account; auth and interstitial pages (`message`, `check`, `picker`, `cli_approve`, `email_link`, `stepup_email`) are left alone.
13. The "View instances" link text goes; the Instances count is the link.
