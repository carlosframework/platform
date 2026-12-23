# Keep the Platform Pages Current: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every CARLOS release leaves the Platform page, the self-host guide and the self-host template on that release, and somebody hears about it within two days when it doesn't.

**Architecture:** One script moves the versions, one script checks the live pages, and the release recipe isn't finished until the check passes. A daily job runs the same check. The template refuses a new pin until somebody has compared it with the platform's own infrastructure.

**Tech Stack:** Node (carlosframework/website), Bash and OpenTofu (carlos/opentofu), GitHub Actions for the daily job.

**Spec:** This section. There is no separate document.

## Why it went stale

- The guide and template stayed on v0.28.15 for two months, across more than 130 releases. The Platform page stayed on v0.28.9.
- The steps existed in the README, but nothing failed when they were skipped.
- The changelog stayed current, because it has a script and a check.
- On 23 December `main` moved the hosts' pin to v0.68.0 without the bucket and IAM changes, and left the console on an older pin. A bare version bump passes today.
- There is about one release a day, so the usual case has to need no copy review.

| What | Moves | Who |
|---|---|---|
| Changelog and docs | every release | the releasing agent, by script (works today) |
| Template pins | every release | the releasing agent, by script, after the comparison |
| Guide versions and template commit | every release | the releasing agent, by script, no copy review |
| "Checked against" line | every release | the same script, after reading the release notes against the list |
| Platform page features | when a release adds one | drafted with the release notes, one copy review with Paul |
| Live install and update test | when the infrastructure or first boot changes | the releasing agent, in the dev account |

## Global Constraints

- A version move alone needs no copy review. Any other wording change does.
- The website ships only through `hack/release-start.mjs --execute`, from a clean clone of `main`.
- Never advertise or link the inference and image-resizing docs (website commit 95e58c2).
- The daily job reads public pages only. It holds no credentials and changes nothing.
- The live test runs only in dev account 640012953448, eu-west-1, under the name `carlos-shtest`, and always deletes what it made. Paul gave standing approval for this on 23 December 2026, for releases that change how a new host is set up.
- Commit subjects are under 80 characters.

## Review Focus

- A release published an hour ago, with pages still on the last one: the daily job passes, because the limit is 48 hours. (Task 2)
- GitHub or the site is unreachable: the check says it could not tell, with its own exit code, and never "current". (Task 2)
- A page's version was reworded so the pattern no longer matches: the move script fails and writes nothing. (Task 1)
- The template commit in the guide is not on `carlos/opentofu` main, or pins another release: the check fails. (Task 2)
- The live test dies halfway: teardown still runs, and a second run starts clean. (Task 4)

---

### Task 1: One command moves every version on the site

**Files:** in `carlosframework/website`
- Create: `hack/platform-pins.mjs`, `hack/bump-platform.mjs`
- Test: `test/platform-pins.test.mjs` (add it to `check:start` in `package.json`)

**Interfaces:**
- Produces: `readPins({platformHtml, guideHtml}) -> {page: string, checked: string, guide: string[], template: string}`. `guide` holds each distinct version on the guide except v0.28.15 in the reinstall note.
- Produces: `movePins({platformHtml, guideHtml}, {version, date, template}) -> {platformHtml, guideHtml}`. It throws when a pattern does not match.
- Command: `node hack/bump-platform.mjs vX.Y.Z --template <full sha> [--date YYYY-MM-DD]`

- [ ] **Step 1:** Write tests `moves every pin`, `leaves the v0.28.15 reinstall note alone`, `a page without its checked line throws and writes nothing`, `refuses a version not shaped vX.Y.Z`. The first asserts `readPins(movePins(pages, {version:"v0.69.0", date:"2026-12-24", template:sha}))` equals `{page:"v0.69.0", checked:"24 December 2026", guide:["v0.69.0"], template:sha}`.
- [ ] **Step 2:** Run `node --test test/platform-pins.test.mjs`. Expected: FAIL, module not found.
- [ ] **Step 3:** Implement both files. The command computes both pages before writing either.
- [ ] **Step 4:** Run the test again, then `npm run check`. Expected: PASS.
- [ ] **Step 5:** Commit: `Move every platform version with one command`.

### Task 2: One command says whether the live pages are current

**Files:** in `carlosframework/website`
- Create: `hack/check-current.mjs`
- Test: `test/check-current.test.mjs` (add it to `check:start`)

**Interfaces:**
- Consumes: `readPins` from Task 1.
- Produces: `judge({releases, now, graceHours, pins, changelogTop, templatePins}) -> {state: "current"|"behind"|"waiting", problems: string[]}`. `releases` is `[{tag, publishedAt}]`, newest first. `templatePins` is `{host, console, onMain}`, read from the guide's template commit.
- Command: `node hack/check-current.mjs [--grace-hours 48]`. The default is 0. Exit 0 is current or waiting, 1 is behind, 2 is could not tell.

- [ ] **Step 1:** Write tests: `all on the latest is current`; `a guide one release behind is behind, and names the page and both versions`; `behind within 48 hours is waiting`; `behind after 48 hours is behind`; `template host and console pins that differ are behind`; `a template commit not on main is behind`; `a failed fetch exits 2`; and `a new release every day does not reset the clock`: pages on v0.60.0, v0.61.0 published 72 hours ago, v0.63.0 published 1 hour ago, grace 48, gives `behind`.
- [ ] **Step 2:** Run `node --test test/check-current.test.mjs`. Expected: FAIL, module not found.
- [ ] **Step 3:** Implement. Read the releases from the GitHub API, the three live pages from carlosframework.com, and the template with a shallow public clone of `https://amadan.net/carlos/opentofu`. Measure the 48 hours from the oldest release the pages are missing, not the newest.
- [ ] **Step 4:** Run both test files and `node hack/check-current.mjs` against the live site. Commit: `Check the live platform pages against the latest release`.

### Task 3: The template can't take a pin nobody compared

**Files:** in `carlos/opentofu`
- Create: `UPSTREAM` (one line: the release this template was last compared with), `scripts/compare-upstream`
- Modify: `scripts/check-pin`, `scripts/bump-carlos`
- Test: `scripts/test-compare-upstream` (called from `scripts/check`)

**Interfaces:**
- `scripts/compare-upstream vNEW [--platform <checkout>]` prints, from the version in `UPSTREAM` to `vNEW`: the diff of `infra/modules/region-host/` and `infra/modules/deployment-buckets/`, and each release's "For operators" notes. It changes nothing.
- `scripts/compare-upstream vNEW --done` writes `vNEW` to `UPSTREAM`.
- `scripts/check-pin` fails when `UPSTREAM` is not the pinned version, or the host and console pins differ.

- [ ] **Step 1:** Write tests in a temporary git repo: `a pin ahead of UPSTREAM fails check-pin`, `different host and console pins fail`, `--done records the version`, `a changed module file appears in the output`.
- [ ] **Step 2:** Run `scripts/test-compare-upstream`. Expected: FAIL, no such script.
- [ ] **Step 3:** Implement, and set `UPSTREAM` to the pinned release. `bump-carlos` ends by printing the `compare-upstream` command to run.
- [ ] **Step 4:** Run `scripts/check` and `scripts/check-pin`. Expected: PASS.
- [ ] **Step 5:** Commit: `Refuse a pin that nobody compared with upstream`.

### Task 4: The live test is one command

**Files:** in `carlos/opentofu`
- Create: `scripts/live-check`, `scripts/live-teardown`
- Test: `scripts/live-check --plan-only`, which makes nothing

**Interfaces:**
- `scripts/live-check --profile P --zone-id Z --domain D [--from vOLD]` installs `vOLD` (default: the release before the pin) from a scratch copy of `examples/single-host`, checks first boot, delivers a throwaway signing key, checks public HTTPS, runs the guide's console update to the pinned release, checks `ok <pin>`, and calls the teardown from an exit trap.
- `scripts/live-teardown --profile P --name carlos-shtest` removes the DNS records, host, retained disk, snapshots, buckets and roles, then lists anything left and exits 1 if there is any.
- Signing in and deploying an app need a person's Keymail approval. They stay a manual step, once for each change to sign-in or first deploy.

- [ ] **Step 1:** Turn the commands from the 23 December test into the two scripts. Both refuse any account other than the one in `--account`, and any name that does not start with `carlos-shtest`.
- [ ] **Step 2:** Run `scripts/live-check --plan-only`. Expected: a plan, and no resources in the account.
- [ ] **Step 3:** With Paul's approval, run it in full. Expected: `ok <pin>`, then `nothing left`.
- [ ] **Step 4:** Commit: `Add a live install and update check`.

### Task 5: The release recipe ends with the check

**Files:** in `carlos/platform`
- Modify: `README.md`, "Releasing the platform", steps 6, 12 and 13, plus a new step 14

- [ ] **Step 1:** Step 6 gains: read the release against the Platform page's feature list, and put any new or changed bullets in the same copy review as the notes. If there are none, say so in the review.
- [ ] **Step 2:** Step 12 becomes the text Paul approved on 13 December (`recipe.step12` in `copy-selfhost-guide`), plus `scripts/compare-upstream` before the bump, and `scripts/live-check` when that comparison shows a change to first boot, IAM or buckets.
- [ ] **Step 3:** Step 13 becomes `node hack/bump-platform.mjs vX.Y.Z --template <sha>`, shipped together with step 11.
- [ ] **Step 4:** Step 14: run `node hack/check-current.mjs`. The release is not finished until it exits 0.
- [ ] **Step 5:** Put the new wording through copy review. Commit: `readme: end a release with the platform pages check`.

### Task 6: A daily check, for when a release skips a step

**Files:** in `carlosframework/website`
- Create: `.github/workflows/platform-pages.yml`

- [ ] **Step 1:** Run `node hack/check-current.mjs --grace-hours 48` once a day at 07:00 UTC and on demand, with `permissions: contents: read` and no secrets. Exit 2 retries once after ten minutes.
- [ ] **Step 2:** Start it by hand. Expected: green, with each page's version in the log. GitHub emails when a scheduled run fails, so there is no mail unless the pages are over two days behind.
- [ ] **Step 3:** Commit: `Check the platform pages every day`.

## Order

Tasks 1, 2 and 3 are independent of each other apart from `readPins`. Do them first, then 5, then 6. Task 4 can come at any point. Tasks 1 to 3 and 5 are enough to stop the pages falling behind.

## Not in this plan

- A setting to close sign-ups on a self-hosted console: platform discussion 2111. When it ships, the template turns it on and the guide drops its warning.
- A built-in backup of the console's own database. Daily disk snapshots cover it for now.
