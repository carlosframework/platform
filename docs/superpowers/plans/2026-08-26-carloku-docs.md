# Carloku Docs Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship `carloku.com/docs` — eleven customer-facing pages plus an index, rendered by the same Eleventy pipeline that now serves carlosframework.com/docs.

**Architecture:** The corpus is authored in the carloku repo at `src/docs/` (unlike the platform corpus, which is vendored). Eleventy renders it at authoring time; `_site/` is gitignored and shipped. `hack/check-docs.mjs` is the only gate — there is no Go here to hold the docs against, which the spec records as an accepted risk.

**Tech Stack:** Eleventy 3, `markdown-it` 14, `markdown-it-anchor` 9 as devDependencies. No runtime JavaScript beyond the existing 2KB `site.js`.

**Spec:** `docs/superpowers/specs/2026-08-24-docs-sites-design.md` (stage 4 of its rollout)

## Global Constraints

- **Work in the worktree `~/.herdr/worktrees/carloku/docs`, branch `docs-site`.** Another session is using the shared checkout at `~/github.com/carlosframework/carloku` on branch `tenant-email`. Never `cd` there, never switch its branch, never `git stash`.
- **The reference is live and proven:** `~/github.com/carlosframework/website` at `origin/main`. Its `eleventy.config.js`, `src/docs.njk`, `src/docs-index.njk`, `src/docsmd.njk`, `src/_includes/docs.njk`, `hack/check-docs.mjs` and its `AGENTS.md` deploy runbook all shipped today. Port them; do not reinvent.
- **No pricing language anywhere.** Billing does not exist; `carlosframework/platform#226` is unmerged. The site says nothing about price and neither do these docs.
- **Brand boundary:** Carloku is the hosted platform brand; CARLOS is the framework, CLI and console name. Never rename CARLOS things to Carloku.
- **Anchor rule, matching the platform's Go `Anchor`:** lowercase ASCII alphanumerics kept; every other run becomes a single `-`; no leading or trailing `-`.
- **AI-written prose carries a visible 🤖**, never hidden in a comment or a meta tag. Commit messages take the 🤖 prefix.
- **Prose follows the `humane-docs` skill** at `/home/paulca/.claude/skills/humane-docs/SKILL.md`. rastrillo.org is the structural model and explicitly not the prose model.
- **Commit trailer:** `Co-Authored-By: Claude Opus 5 (1M context) <noreply@anthropic.com>`
- **`_site/` and `node_modules/` are gitignored and never committed.**

## What Carloku docs are NOT

The boundary was ruled during design and holds here: these pages teach the jobs a customer does. Platform internals, self-hosting, fleets, signing keys and the full CLI reference live at carlosframework.com/docs, which is live as of 2026-08-26 and which these pages link out to.

`/get-started` stays exactly where it is. It covers installing the CLI, signing in, creating and deploying an app, and adding a pipeline. It does marketing work as much as documentation work and it is current. The docs index links to it; no page restates it.

---

## File Structure

| File | Responsibility |
|---|---|
| `package.json`, `eleventy.config.js`, `.gitignore` | Build config, `slugify`, docs collections and filters. |
| `src/` | Existing hand-written pages move here: `index.html`, `get-started/`, `site.css`, `site.js`, `favicon.svg`, `fonts/`, `img/`. |
| `src/docs.njk`, `src/docs-index.njk`, `src/docsmd.njk` | Page, index and raw-markdown outputs. |
| `src/_includes/docs.njk` | Shell: breadcrumb, sidebar, sub-nav, skip link, landmarks. |
| `src/docs.css` | The docs skin, in Carloku's world (Geist, `--accent: #5b3e96`). |
| `src/_data/docsnav.json` | The table of contents. Authored here, not vendored. |
| `src/_data/docsanchors.json` | Slug fixture. Authored here, and must include the two non-ASCII cases. |
| `src/docs/*.md` | Eleven pages plus `index.md`. |
| `hack/check-docs.mjs` | The gate: built pages exist, hrefs resolve, ids exist, slugify agrees, whole-site assets present. |

---

### Task 1: The pipeline

**Files:**
- Create: `package.json`, `eleventy.config.js`, `.gitignore`, `src/docs.njk`, `src/docs-index.njk`, `src/docsmd.njk`, `src/_includes/docs.njk`
- Move: the hand-written site under `src/`

**Interfaces:**
- Consumes: nothing.
- Produces: `slugify` (exported from `eleventy.config.js`, read by Task 6's gate); the `docs` and `docsIndex` collections; the `docsSections`, `docsTitle`, `docsRawFor`, `docsBlurb` filters.

- [ ] **Step 1: Read the reference in full**

Read every file named in Global Constraints from `~/github.com/carlosframework/website`. Four things there are load-bearing and were each paid for during that build:

1. `slugify` must match the platform's Go `Anchor` exactly. `src/_data/docsanchors.json` is the contract.
2. `docsRawFor` must NOT go through `eleventyComputed` — a computed value in Nunjucks front matter is a string interpolation, which HTML-escapes it, turning `carlos's` into `carlos-39-s` in every derived anchor.
3. `templateFormats: ["njk","md"]` stops the hand-written HTML being run through Liquid in addition to its passthrough copy.
4. `docsSections` must match fences the way the Go parser does — record the opening marker's character and run length, close only on the same character at a length greater than or equal to the opener. A ``` block nested inside a `~~~` fence otherwise desynchronises the sub-nav.

- [ ] **Step 2: Enumerate what the site serves BEFORE moving anything**

This is the step whose omission cost the website build two rounds. Do it first and write the answer down.

```bash
cd ~/.herdr/worktrees/carloku/docs
git ls-tree -r HEAD --name-only
for p in / /get-started/ /site.css /site.js /favicon.svg; do
  printf "%-16s %s\n" "$p" "$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 https://carloku.com$p)"
done
grep -ohE '(href|src)="[^"]*"' index.html get-started/index.html | sort -u
grep -oE 'url\([^)]*\)' site.css | sort -u
```

Every file that a URL returns must end up under `src/` with a passthrough copy. **`fonts/` and `img/` exist in this repo and the website had no equivalent** — do not assume the website's file list transfers. Record the full served-vs-repo table in your report.

- [ ] **Step 3: Write `package.json`**

```json
{
  "name": "carloku",
  "private": true,
  "type": "module",
  "scripts": {
    "build": "eleventy",
    "serve": "eleventy --serve",
    "check": "eleventy && node hack/check-docs.mjs"
  },
  "devDependencies": {
    "@11ty/eleventy": "^3.0.0",
    "markdown-it": "^14.1.0",
    "markdown-it-anchor": "^9.2.0"
  }
}
```

- [ ] **Step 4: `.gitignore`**

```text
node_modules/
_site/
```

- [ ] **Step 5: Move the site under `src/` and add passthrough copies**

```bash
mkdir -p src
git mv index.html get-started site.css site.js favicon.svg fonts img src/
touch src/docs.css   # Task 7 writes it; the passthrough must exist from the start
```

`src/docs.css` is created empty here on purpose. Task 6's gate asserts every
served asset exists, and Task 7 is what fills this file in — without the
placeholder the gate would be dishonest for two tasks.

Add a passthrough copy for each. Then verify byte-identity for every page before committing:

```bash
npx eleventy
for f in index.html get-started/index.html; do
  diff <(git show HEAD:$f) _site/$f >/dev/null && echo "identical: $f" || echo "DIFFERS: $f"
done
```

Both must be identical. If either differs, stop and report — the live site would regress.

- [ ] **Step 6: Port the templates**

`docs.njk`, `docs-index.njk`, `docsmd.njk` port nearly verbatim. `_includes/docs.njk` needs: the breadcrumb reading `Carloku / docs`, a `<head>` matching `src/index.html`'s conventions (including its font preloads and `site.js`), `<nav>` for the sidebar with an accessible name, `<main id="main">` around the article, and a skip-to-content link as the first focusable element.

- [ ] **Step 7: Commit**

```bash
git add -A && git commit -m "🤖 Eleventy, and the site moves under src/

The pipeline carlosframework.com/docs has run since 2026-08-26, ported.
The hand-written pages move under src/ and pass through untouched — both
build byte-identical to their committed versions, which the build checks.

Co-Authored-By: Claude Opus 5 (1M context) <noreply@anthropic.com>"
```

---

### Task 2: The nav, the fixture, and the index page

**Files:**
- Create: `src/_data/docsnav.json`, `src/_data/docsanchors.json`, `src/docs/index.md`

**Interfaces:**
- Consumes: the collections from Task 1.
- Produces: the slug list every later task writes against, and the fixture Task 6's gate asserts.

- [ ] **Step 1: Write `src/_data/docsnav.json`**

Three sections. Slugs are exactly these — later tasks create files matching them:

```json
{
  "sections": [
    {
      "title": "Running your app",
      "pages": [
        { "slug": "deploying", "label": "Deploying", "blurb": "Ship a version, put it in front of people, and know it landed." },
        { "slug": "channels", "label": "Channels", "blurb": "How a release reaches production, and how to put it back." },
        { "slug": "domains", "label": "Custom domains", "blurb": "Your own hostname on your app, and the DNS record it needs." },
        { "slug": "config", "label": "Env and secrets", "blurb": "Two stores for configuration, and which one a value belongs in." },
        { "slug": "storage", "label": "Object storage", "blurb": "A bucket per app: creating one, granting access, rotating keys." },
        { "slug": "logs", "label": "Logs", "blurb": "One timeline of your app's output and the platform's events about it." },
        { "slug": "sleeping", "label": "Restarting and sleeping", "blurb": "Cycling an app, and what hibernation means for your visitors." }
      ]
    },
    {
      "title": "Your account",
      "pages": [
        { "slug": "console", "label": "The console", "blurb": "What each page shows, and what you can do from it." },
        { "slug": "members", "label": "Members and service credentials", "blurb": "Who can act on your apps, and credentials a server holds." },
        { "slug": "limits", "label": "Limits and getting help", "blurb": "The rate limits you can hit, and where to ask when stuck." }
      ]
    }
  ]
}
```

That is ten pages. The eleventh is `index.md`, which sits outside the nav because it is the page the sections are listed on.

- [ ] **Step 2: Write `src/_data/docsanchors.json`**

Copy the platform's `docs/site/anchors.json` (at `~/.herdr/worktrees/platform/docs/docs/site/anchors.json`) as the starting point — the two implementations must agree, and reusing its cases is the cheapest way to stay honest. **Keep both non-ASCII cases**: `"Ship — then promote"` → `ship-then-promote` and `"Montréal edge"` → `montr-al-edge`. They look wrong and are correct — an accented letter is a separator on both sides.

- [ ] **Step 3: Write `src/docs/index.md`**

Under a screen. Two plain sentences on what Carloku is. Then: what these docs cover, that `/get-started` is where to begin if you have not deployed yet, and that platform internals and the full CLI reference live at `https://carlosframework.com/docs`. The index's prose renders above the nav cards, so do not list the pages.

- [ ] **Step 4: Commit**

```bash
git add -A && git commit -m "🤖 The docs table of contents, the slug fixture, and the index

Ten pages in two sections. The fixture is the platform's, non-ASCII
cases included, because this repo's slugify and the platform's Go Anchor
have to agree or a fragment link resolves in one and 404s in the other.

Co-Authored-By: Claude Opus 5 (1M context) <noreply@anthropic.com>"
```

---

### Task 3: "Running your app" — the first four pages

**Files:**
- Create: `src/docs/deploying.md`, `channels.md`, `domains.md`, `config.md`

**Interfaces:**
- Consumes: the slugs from Task 2.
- Produces: pages later tasks may link to.

- [ ] **Step 1: Get the facts from the CLI, not from memory**

The commands these pages describe are documented accurately at
`~/.herdr/worktrees/platform/docs/docs/site/cli.md` — that reference shipped today and was verified against source by a review that ran 22 factual checks. **Read the relevant sections there first.** Where you need more, read the implementation in the platform worktree (`deploy.go`, `domains_cli.go`, `retention.go`, and the `env`/`secrets` handling in `cli.go`).

Facts that matter and are easy to get wrong:
- The ladder is `canary → edge → beta → stable`; reaching stable cuts the release's semver tag.
- `carlos deploy` is ship + promote + wait until the URL serves the new version.
- A new app's single channel is `edge`; pipelines are opt-in. `/get-started` already says this — stay consistent with it.
- Verify a deploy by the `X-Carlos-Version` header, never a cached answer.
- Secrets are sealed; env vars are not. Say which a value belongs in and why.

- [ ] **Step 2: Write the four pages**

Each opens with what the job is and why you would care, in plain sentences, then the common case as one runnable ```sh fence, then the one or two flags people actually change. Not every flag — `carlos <command> -h` prints the rest.

Link out to `https://carlosframework.com/docs/cli/#carlos-<command>` for the full reference rather than restating it. Those anchors exist and are live; verify each one you write with `curl -s https://carlosframework.com/docs/cli/ | grep 'id="carlos-<command>"'`.

Say "you". Vary sentence shapes — do not let all four pages share one rhetorical closing.

- [ ] **Step 3: Build and eyeball the output**

```bash
npx eleventy && ls _site/docs/
```
Four new directories plus their `.md` twins.

- [ ] **Step 4: Commit**

```bash
git add -A && git commit -m "🤖 Deploying, channels, domains, config

Co-Authored-By: Claude Opus 5 (1M context) <noreply@anthropic.com>"
```

---

### Task 4: "Running your app" — the last three pages

**Files:**
- Create: `src/docs/storage.md`, `logs.md`, `sleeping.md`

- [ ] **Step 1: Read the source**

Same rule as Task 3: start from the platform's shipped `cli.md` sections for `carlos store`, `carlos logs` and `carlos restart`, then read `store.go`, `logs.go` and `restart.go` in the platform worktree for anything they do not cover.

Facts that matter:
- `carlos logs` merges the app's own output with platform events about it — wakes, restarts, and the reason a wake failed. `-f` follows live.
- Hibernation: an idle app sleeps to the bucket and wakes on demand. Nothing is stuck; the instance comes back with the next request that needs it. Say what a visitor experiences.
- `carlos restart` cycles instances with no version or config change.
- Object storage is per-app, with grant and rotate verbs.

- [ ] **Step 2: Write the three pages**, same shape as Task 3.

- [ ] **Step 3: Build, then commit**

```bash
npx eleventy && git add -A && git commit -m "🤖 Storage, logs, restarting and sleeping

Co-Authored-By: Claude Opus 5 (1M context) <noreply@anthropic.com>"
```

---

### Task 5: "Your account" — three pages

**Files:**
- Create: `src/docs/console.md`, `members.md`, `limits.md`

- [ ] **Step 1: Establish what is true, and what is not yet**

- The console is at `console.carloku.com` and requires Keymail sign-in.
- Service credentials are held by a server, not a person; they print exactly once, and a compromised one needs `revoke`, not `rotate`.
- **The ship rate limit is 2 per minute** (platform PR #262, live). Do not state a different number without checking `~/.herdr/worktrees/platform/docs` for the current value.
- **No pricing language.** If a sentence needs a price to make sense, cut the sentence.

For `console.md`, describe what each page shows. **You cannot see the console** — do not invent screenshots or describe UI you have not verified. Read `internal/console/` in the platform worktree for the pages that exist, and say plainly in your report which claims you could not confirm.

- [ ] **Step 2: Write the three pages.**

`limits.md` covers the rate limits a customer can actually hit and where to ask for help. It says nothing about price.

- [ ] **Step 3: Build, then commit**

```bash
npx eleventy && git add -A && git commit -m "🤖 The console, members and service credentials, limits and help

Co-Authored-By: Claude Opus 5 (1M context) <noreply@anthropic.com>"
```

---

### Task 6: The gate

**Files:**
- Create: `hack/check-docs.mjs`

**Interfaces:**
- Consumes: `_site/`, `src/_data/docsnav.json`, `src/_data/docsanchors.json`, the exported `slugify`.
- Produces: `npm run check`.

- [ ] **Step 1: Port from the website's shipped version**

`~/github.com/carlosframework/website/hack/check-docs.mjs`. It carries four fixes that were each paid for during that build — keep all of them:

1. **The whole-site asset check.** Every served path must exist in the build, failing with a message naming the missing file and pointing at the passthrough config. Without it, deleting a passthrough line produces a site with no homepage and the gate still prints `docs ok`. **Adapt the file list to this repo** — it has `site.js`, `fonts/` and `img/`, which the website did not.
2. **The empty-nav floor.** A `sections: []` must fail, not report `docs ok — 0 pages`.
3. **Strict nav shape.** A section missing its `pages` key must fail loudly, not be swallowed.
4. **Link matching anchored to `/docs` exactly or the `/docs/` prefix**, so `href="/docs.css?v=0"` is not treated as a docs link.

The anchor fixture is read from `src/_data/docsanchors.json`, and any `"//"` metadata key must be skipped when iterating it.

- [ ] **Step 2: Prove each check fires**

Demonstrate all four, reverting after each, and put the real output in your report:
- delete a passthrough line → names the missing asset
- `{"sections":[]}` → fails with the sync/empty message
- a section with no `pages` key → fails naming that section
- break `slugify` to return the input lowercased → fails naming a fixture case
- add a link to a page that does not exist → names it

Then confirm `npm run check` exits 0 on the clean tree.

- [ ] **Step 3: Commit**

```bash
git add -A && git commit -m "🤖 The gate: rendered output, links, ids, and the slug contract

Ported from the website's, keeping the four fixes that build paid for —
the whole-site asset check most of all, without which a build missing
its own homepage still reports docs ok.

Co-Authored-By: Claude Opus 5 (1M context) <noreply@anthropic.com>"
```

---

### Task 7: The skin

**Files:**
- Create: `src/docs.css`

- [ ] **Step 1: Read Carloku's world**

`src/site.css` and `AGENTS.md`. The palette is `--accent: #5b3e96` (purple), `--bg-tint: #f8f7fb`, `--band-bg: #221a35`, with self-hosted Geist and Geist Mono in `src/fonts/`. This must read as Carloku, not as carlosframework.com in different colours — the two are siblings, not the same page.

Read `~/github.com/carlosframework/website/src/docs.css` for the structure that works, then reskin it.

- [ ] **Step 2: Write `src/docs.css`**

Requirements, all of which the sibling implementation got right and which a review checked:
- Reuse `site.css`'s tokens; define nothing it already defines.
- Sidebar at the site's wrap measure, collapsing to one column under about 60rem with the sidebar above the content.
- Body copy near 36rem so it stays inside 65–75ch.
- **Long fenced code blocks scroll inside their own box.** Put `min-width: 0` on any grid or flex child containing code and use `minmax(0, 1fr)` in the grid template, or the page scrolls sideways instead.
- Mono carries identifiers and measurement, not prose.
- Style `aria-current="page"` and the skip link (visually hidden until focused).
- Both light and dark must work. **Check which mechanism `site.css` actually uses** — do not assume `prefers-color-scheme` and `[data-theme]` are both present; the website had only the former and a brief that wrongly claimed otherwise.

- [ ] **Step 3: Audit selectors both directions**

Grep the class names out of `_site/docs/index.html` and `_site/docs/*/index.html`; every emitted class should be styled, and no rule should target a class that does not exist. Report both directions.

- [ ] **Step 4: Commit**

```bash
git add -A && git commit -m "🤖 The docs skin, in Carloku's world

Co-Authored-By: Claude Opus 5 (1M context) <noreply@anthropic.com>"
```

---

### Task 8: The runbook, and the PR

**Files:**
- Modify: `AGENTS.md`, `README.md`

- [ ] **Step 1: Rewrite the deploy runbook**

`AGENTS.md`'s current deploy section says shipping publishes the repo tree. **That is now false and dangerous** — a tree ship has no `_site/` in it and would publish a site with no `/docs` and `index.html` buried under `src/`. Delete that wording; do not leave it beside the new instructions.

Port the sequence from `~/github.com/carlosframework/website/AGENTS.md` "Deploying", which shipped today: clean `git archive` export, `npm ci`, `npm run check`, cache-bust, then ship `_site/` and promote.

**The cache-bust is not optional.** Read the website's section on it. Static CARLOS routes send no `Cache-Control`, so the stylesheet link token must be bumped on every deploy. Two traps that section documents and this one must carry too: bump **every** stylesheet the pages link (this repo has `site.css` and will have `docs.css`) across **every** built HTML file; and anchor both the `sed` and its verification `grep` on the closing quote, because a sha beginning with `0` makes `?v=0abc123` contain the literal `?v=0`.

Read this repo's existing runbook for its real app name, bucket, profile and channel. **Do not invent them and do not leave placeholders.**

Add a "Building the docs" section covering `npm run check` and `npm run serve`, and stating that `src/docs/` is authored here (unlike the platform corpus, which is vendored into the website repo).

- [ ] **Step 2: Update `README.md`**

State the rule the website build had to learn the hard way: **if a URL should return it, the file goes under `src/`.** Correct any line claiming the site has no build step.

- [ ] **Step 3: Full verification**

```bash
npm ci && npm run check
for f in index.html get-started/index.html; do diff <(git show origin/main:$f) _site/$f >/dev/null && echo "identical: $f"; done
```
Both identical, check green.

- [ ] **Step 4: Push and open the PR**

```bash
git push -u origin docs-site
gh pr create --title "🤖 /docs: eleven customer pages, the pipeline, and a ship runbook that keeps them"
```

The PR body must state: that this repo now has a build step so the tree must never be shipped; the served-surface change (any repo file that returned 200 under tree-shipping and will now 404); and that **nobody has viewed the pages in a browser**.

- [ ] **Step 5: Do not merge.** The PR waits for Paul.

---

## Self-Review

**Spec coverage.** Stage 4 of the rollout: corpus authored in the carloku repo (Tasks 2–5), the pipeline (Task 1), the JS-only gate (Task 6), the skin (Task 7), the runbook (Task 8). The task/platform boundary holds — every page here is a customer job, and CLI reference and internals link out to carlosframework.com/docs. No pricing language anywhere. `/get-started` untouched.

**Placeholders.** None. Task 8 deliberately instructs reading the existing runbook for real values rather than carrying `<app>`/`<channel>`.

**Type consistency.** The ten slugs in Task 2's `docsnav.json` are exactly the files created in Tasks 3–5: `deploying`, `channels`, `domains`, `config` (Task 3); `storage`, `logs`, `sleeping` (Task 4); `console`, `members`, `limits` (Task 5). `slugify` is exported in Task 1 and consumed in Task 6. `docsanchors.json` is written in Task 2 and asserted in Task 6.

**Known risk, carried from the spec.** This corpus has no Go gate holding it to the console's behaviour. A console change that renames a page will not fail anything here. Accepted at design time; the alternative was a Go toolchain in a static site repo.
