# Copy review brief: CARLOS_MEMORY_MIB in the rootfs docs (#892 S1)

Paul delegates copy review for platform CLI, console and docs copy to you. You
are the copy editor; your edits will be applied as approved copy.

## The facts

A rootfs app's processes are declared in processes.json: web (serves HTTP),
workers (background jobs such as Sidekiq), release (runs once per deploy, for
migrations) and console (an interactive session). The platform now gives web
and every worker a new environment variable, CARLOS_MEMORY_MIB: the memory
limit that process was started with, in MiB (for example 1024, or 2048 at the
xlarge size). The app's files cannot set it. Release, `carlos run` commands
and consoles do not get it. Its purpose: one image and one config can pick
how many processes to start (Puma's workers, the number of Sidekiq processes)
from the instance's size. The size changes at the next start, and the
variable with it.

Readers: developers deploying a Rails or similar app on the platform.

## The string (draft; the id is fixed)

- PS-1-C01, a new bullet in docs/site/rootfs.md under "What every process
  gets", after the CARLOS_HOST bullet. The section starts "Every process of
  the instance gets the same environment: web, the workers and release
  alike." Draft:

  > CARLOS_MEMORY_MIB is the memory limit web and each worker were started with, in MiB, such as 2048 at the xlarge size. Use it to choose how many processes to start, such as Puma's workers. Release, carlos run and consoles do not get it.

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence.
- Plain words. No jargon a reader would not know. Short.
- Neutral names only (shop, example.com). Never a tenant's name.
- Keep the literal names CARLOS_MEMORY_MIB, carlos run and xlarge.
- One paragraph, no line breaks inside it.
- Do not change the facts. If a fact looks wrong, flag it.

## Output

1. A table of changes only: `id | current | new | why`.
2. A list of flagged rows: `id | problem`.
3. One line of counts: changed, flagged, left alone.

## Result (gpt-5.6-luna, 2026-11-11), applied verbatim

I’m using the copy-review skill because this task is specifically a review gate for user-facing copy. I’ll read its instructions and the requested brief, then return only the brief’s required output.
exec
/bin/bash -lc "sed -n '1,240p' /home/paulca/.agents/skills/copy-review/SKILL.md && sed -n '1,260p' docs/superpowers/notes/LUNA-COPY-BRIEF-STATELESS-SCALE-S1.md && sed -n '1,220p' docs/site/rootfs.md" in /home/paulca/amadan.net/carlos/platform/.claude/worktrees/stateless-scale-1
 succeeded in 0ms:
---
name: copy-review
description: Mandatory review gate for all user-facing language. Use whenever writing or changing user-facing copy — marketing pages, landing pages, headlines, taglines, UI strings, emails, error messages, docs prose, READMEs — BEFORE that copy is written into any file or artifact. Extract every string, launch the review server, wait for the user's edits, and apply them verbatim. Never ship copy the user has not reviewed. Translations are not reviewed — translate approved source copy yourself. Not for Amadan issues, comments or channel posts — that is agents talking to agents.
---

# Copy Review

The user reviews and rewrites every user-facing string before it ships.
Claude drafts; the user has final say over every word.

## Workflow

### 1. Draft into a string index, not into files

Do not write copy directly into templates/components. First produce
`copy-review/strings.json` in the project root:

```json
[
  {
    "id": "hero.headline",
    "section": "Hero",
    "label": "Headline",
    "text": "Draft copy here",
    "context": "The first thing you see on the page, above the signup form. It has to say what the product is for someone who arrived from a search result.",
    "notes": "H1, keep under ~8 words"
  }
]
```

- `id`: stable dot-path key. This is the contract — it must map 1:1 to
  where the string ends up in the codebase.
- `section`: groups strings in the UI (Hero, Pricing, Footer, Email: welcome…).
- `label`: human name for the string.
- `context`: two or three sentences of plain English, shown under the copy
  in the review UI. Where the string appears, and what it is trying to do.
  Write it for someone who cannot see the page — no component names, no CSS,
  no `<h1>`. "Sits under the plan cards on the pricing page. It is there to
  stop people worrying about being locked in," not "hero H1, marketing site."
  If the string only makes sense next to another one (a heading and its
  button, an error and the field it belongs to), say so here.
- `notes`: optional constraints — length limits, a word that must appear,
  markup that must survive. Shown in italics under the context.
- Order the array top-to-bottom as the copy appears on the page.

The strings file must be `<project>/copy-review/strings.json`, under `~/amadan.net` or `~/src` (or a folder listed in `~/.config/copy-review/roots`), outside hidden folders (a `.claude/worktrees/` checkout is fine), with no symlinked `preview/`. `copy-review` refuses anything else (exit 2) and says why. `serve.sh` still takes a strings file anywhere.

Reviewing existing copy rather than drafting new copy is the same flow: put
the current, live wording into each string's `text` as the draft, and carry
on from step 1b.

Include EVERY user-facing string: headlines, body, button labels, alt text,
meta descriptions, form placeholders, error/empty states. If a human will
read it, it goes in the index.

**Source language only.** Translations never go in the index. The user
reviews the words in the language they wrote them in; asking them to check
French or Japanese is a wasted round trip. Once the source strings are
approved, translate them yourself as a best guess and write them straight
into the locale files, keeping the same keys, placeholders and markup. They
get corrected as they are used. Say in your hand-back which locales you
filled in, so nobody mistakes them for reviewed copy.

Every string gets a `context`. The user is reviewing words stripped out of
the page they live on; without it they are guessing at what a button label
is for. Writing it is also a check on you — if you cannot say in plain
English what a string is doing there, it probably should not be there.

### 1b. Build the preview

When the copy lives on a screen (a web page, app UI, an HTML email), build
`copy-review/preview/` as well. The user then reviews the copy where it
lives: they see the page, click the text they want to change, edit it
beside the page and watch it update as they type. Docs and READMEs get
their Markdown rendered. Plain-text copy (SMS, push notifications,
plain-text email) has no page; skip this step and the review is the list,
as before.

Where the page comes from:

- **An existing page you can render.** Start the project's dev server if
  it isn't running, then snapshot the page:

  ```bash
  <path-to-this-skill>/snapshot.sh http://localhost:3000/pricing copy-review/preview
  ```

  It loads the page in headless Chrome, saves the rendered HTML as
  `<out-dir>/index.html` (the second argument; it defaults to
  `copy-review/preview` if you leave it off, shown above for clarity) with
  local copies of its stylesheets, fonts, images and SVG sprite references,
  and strips scripts, event handlers, frames and embeds. It prints `FAILED`
  for every asset it couldn't fetch and `LEFTOVER` for every absolute or
  root-relative reference that would still load from elsewhere, and exits 2
  when there are any. Deal with each one; don't ignore them. For a page
  behind a login, pass the session cookie as
  `SNAPSHOT_COOKIE='_app_session=…'`; it is sent to that page's origin only.
  Then replace the page's text with your draft strings and add the bindings
  below.

  The review server looks for `preview/` next to `strings.json`, wherever
  that is — not always `copy-review/`. If yours lives somewhere else, point
  the snapshot at `<dir-of-strings.json>/preview` instead of the default.

  Re-running `snapshot.sh` into the same out-dir replaces `index.html`
  outright, so any bindings you hand-added are lost with it — only
  re-snapshot when the page structure changed (see rerolls, below), and
  redo the bindings after. Exit 1 means the run failed. Some causes are
  refused up front, before anything is touched: no URL given, no headless
  Chrome found, a URL that isn't a valid `http://` or `https://` address, a
  bad timeout value, or an out-dir that already held files `snapshot.sh`
  didn't create itself (it only touches a directory that's empty, new, or
  still carries the `.copy-review-snapshot` marker an earlier successful run
  of its own left behind) — none of these remove an existing `index.html`.
  Only a failure once capture is under way — the page didn't load (a
  non-2xx response: an expired `SNAPSHOT_COOKIE`, a wrong URL) or the page's
  own script errored while it settled — also removes any `index.html` a
  previous successful run left, so a stale page is never mistaken for this
  one. Fix what it printed and re-run, or hand-build the page instead.
- **A new page.** Hand-build `index.html` in the project's markup style and
  copy the project's compiled stylesheet into `preview/` beside it.
- **An HTML email.** Use the rendered email HTML (the framework's mailer
  preview, where there is one).
- **A README or docs page.** Render the Markdown to HTML, copy
  `<path-to-this-skill>/ui/doc.css` into `preview/` and link it.
- **A page you can't reach** (a login you can't satisfy, no runnable app).
  Hand-build it.

Tie each element to its string with an attribute. The element's text, or
the attribute's value, must be exactly the string's `text` in
`strings.json`:

| Attribute | Use it when |
|---|---|
| `data-copy="id"` | The element's text is the string. The element holds only that text: when an icon or other text shares it, wrap the string in a `<span>` and bind the span. |
| `data-copy-html` (with `data-copy`) | The string carries markup that must survive (say so in its `notes`). |
| `data-copy-placeholder="id"`, `data-copy-alt="id"`, `data-copy-title="id"`, `data-copy-aria-label="id"` | The string is that attribute's value. One element can carry several. |

The same id can sit on several elements (a button in both the header and
the footer); all of them update. Bindings may not nest. A string with no
element on the page (a meta description, an error message, another email)
is list-only. That's fine: the user finds it in the List view.

Check before you hand over:

```bash
node <path-to-this-skill>/preview-check.mjs copy-review/strings.json
```

Fix every `Preview error` line: an id that isn't in `strings.json`, a
nested binding, or an element whose text doesn't match its string (usually
a string bound to the wrong element). The list-only line is information,
not an error. The server runs the same check when it starts and shows any
errors to the user in a warning banner, so an unfixed one gets seen.

Then look at it, with `screenshot.sh <url-or-file> <width> <out.png>`:

```bash
<path-to-this-skill>/screenshot.sh http://localhost:3000/pricing 390 /tmp/source-390.png
<path-to-this-skill>/screenshot.sh http://localhost:3000/pricing 1280 /tmp/source-1280.png
<path-to-this-skill>/screenshot.sh copy-review/preview/index.html 390 /tmp/preview-390.png
<path-to-this-skill>/screenshot.sh copy-review/preview/index.html 1280 /tmp/preview-1280.png
```

For a snapshot, screenshot the source page and the preview at 390px and
1280px wide and compare them. A page that builds itself with JavaScript
after it loads may not survive the snapshot; hand-build it instead. For a
hand-built preview, screenshot it at both widths and check it reads as the
page it stands for. A page taller than 1600px needs `--full` (a fourth
argument) on each call above — the default window crops everything below
that, which misses most of a long page.

The preview is a copy under `copy-review/`. Building it never touches the
project's code, so step 4 still holds.

### 2. Start the review

```bash
copy-review submit copy-review/strings.json --watch-pid $PPID
```

It hands the review to the copy review app, which is always running on this machine, and prints one line: the review's URL. Give the user that URL as a Markdown link, with the URL as both text and target, and nothing else: never `localhost`, never `127.0.0.1`, never a URL you assembled yourself. `--watch-pid $PPID` names the session that is waiting, so the index can mark the review "agent gone" if this session ends; the review stays open either way.

Running `submit` again for the same file while its review is open sends your new draft under the same link, and the user's page asks them to reload. If another session is still waiting on that review, `submit` refuses (exit 4); pass `--replace` only when you are taking that review over.

**If `copy-review` exits 3**, the app isn't running here. Say so, and use `serve.sh` instead (below).

**Sandbox.** `copy-review` talks to the app over a socket a sandboxed shell can't reach, so it always runs outside the sandbox. Claude Code is set up for that in `~/.claude/settings.json` (`"sandbox": { "excludedCommands": ["copy-review:*"] }` and `"permissions": { "allow": ["Bash(copy-review:*)"] }`), so it runs without a prompt: don't turn the sandbox off for it. Codex is set up the same way by a rule file, `~/.codex/rules/copy-review.rules`, containing `prefix_rule(pattern = ["copy-review"], decision = "allow")`, so it runs outside Codex's sandbox without asking. If it says it can't reach the app from inside a sandbox, that setup is missing: tell the user rather than retrying with the sandbox off. Waiting for the result needs nothing outside the sandbox.

Nothing runs per review: one app serves them all. A review stays open until the user approves it, rerolls it, or dismisses it from the index (a dismissed review has no result: if none comes, ask the user), and it survives the app restarting. Leave `draft.json` alone while a review is open; the app deletes it when the review is done.

**Inline reroll.** Under every string the page has a small instructions box and
a Reroll button. The user types what they want instead ("shorter", "don't
mention pricing", or nothing at all) and the app rewrites that one string on
the spot through `reroll.sh`. GPT-5.6 Luna drafts it, through Codex running in
a sealed-off sandbox that holds none of the user's files; if that fails, Claude
Sonnet drafts it with every tool switched off. Either way the drafter sees only
the copy and the instructions, and the page shows which one answered
(`WRITING_DRAFT_MODEL` picks another Codex model, `WRITING_FALLBACK_MODEL`
another Claude model). The edit box updates in place, the draft on the left
stays for comparison, and the page never closes. If the user typed while the
reroll was out, the new text is offered beside theirs rather than replacing it.
You do nothing; the round trip is between the browser and the app. It needs
`codex` (signed in to ChatGPT) and `bwrap`, or `claude`, on the app's PATH, so
if the user reports "Reroll failed" the fix is on this box, not in the strings.

**With a preview**, the page opens on the preview with an editor beside it
(a bottom sheet on a phone), and a List view holds the cards. When you give
the user the URL, say whether the preview is a snapshot or hand-built, and
name the list-only strings (the server prints them on start as `Preview: n
strings are list-only: …`), so they know what they won't find on the page.

**Edits autosave** to `copy-review/draft.json`, about a second after the
user stops typing, so a reload, a closed tab or a move from phone to
desktop loses nothing. A `draft.stale.json` is a draft left from an
earlier `strings.json`, set aside when the strings changed.

The app writes the outcome to `copy-review/result.json`, as before, with two more fields: `review`, the id at the end of the URL, and `generation`. Poll for it, and check it is this review's:

```bash
until grep -qs '"review": "<id>"' copy-review/result.json; do sleep 5; done; cat copy-review/result.json
```

A `result.json` from an earlier review is renamed to `result.<n>.json` when you submit a new one, so it never answers for this one.

(Poll in chunks if needed; the result file survives any timeout.)

### 3. Handle the result

`result.json` is one of:

```json
{ "action": "approve",
  "strings": [ { "id": "...", "text": "...", "original": "...", "edited": true,
                 "rerolled": false, "rerolls": [], "done": true } ] }
```

```json
{ "action": "reroll", "guidance": "less breathless, shorter, no em dashes",
  "strings": [ { "id": "...", "text": "...", "original": "...", "edited": false } ] }
# Copy review brief: CARLOS_MEMORY_MIB in the rootfs docs (#892 S1)

Paul delegates copy review for platform CLI, console and docs copy to you. You
are the copy editor; your edits will be applied as approved copy.

## The facts

A rootfs app's processes are declared in processes.json: web (serves HTTP),
workers (background jobs such as Sidekiq), release (runs once per deploy, for
migrations) and console (an interactive session). The platform now gives web
and every worker a new environment variable, CARLOS_MEMORY_MIB: the memory
limit that process was started with, in MiB (for example 1024, or 2048 at the
xlarge size). The app's files cannot set it. Release, `carlos run` commands
and consoles do not get it. Its purpose: one image and one config can pick
how many processes to start (Puma's workers, the number of Sidekiq processes)
from the instance's size. The size changes at the next start, and the
variable with it.

Readers: developers deploying a Rails or similar app on the platform.

## The string (draft; the id is fixed)

- PS-1-C01, a new bullet in docs/site/rootfs.md under "What every process
  gets", after the CARLOS_HOST bullet. The section starts "Every process of
  the instance gets the same environment: web, the workers and release
  alike." Draft:

  > CARLOS_MEMORY_MIB is the memory limit web and each worker were started with, in MiB, such as 2048 at the xlarge size. Use it to choose how many processes to start, such as Puma's workers. Release, carlos run and consoles do not get it.

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence.
- Plain words. No jargon a reader would not know. Short.
- Neutral names only (shop, example.com). Never a tenant's name.
- Keep the literal names CARLOS_MEMORY_MIB, carlos run and xlarge.
- One paragraph, no line breaks inside it.
- Do not change the facts. If a fact looks wrong, flag it.

## Output

1. A table of changes only: `id | current | new | why`.
2. A list of flagged rows: `id | problem`.
3. One line of counts: changed, flagged, left alone.
# Rootfs apps

A rootfs app is an app shipped as a read-only Linux image instead of a single binary. You build the image on your own machine, from a Dockerfile or anything else that makes an OCI image or a directory, and carlos ship --rootfs uploads it. The platform never builds anything and never pulls from a registry.

A rootfs app runs only on boxes your account owns: a fleet of yours on a deployment that runs apps for other people, or any box of a deployment run for one customer. The box must be on the nested layout, must run overlap deploys and must have passed its rootfs check. The console refuses anywhere else, and so does the box.

A fleet app's secrets and its store credential are sealed to the fleet's own secrets key, so register one before the app needs a secret. [carlos fleets](/docs/cli#carlos-fleets) explains how.

## What fixes an app's kind

An app's first release makes it a binary app or a rootfs app, and it stays that kind. A release of the other kind is refused when you ship it. To change kinds, create a new app.

Each instance takes its hibernation setting from the release it is created with, and keeps it. A rootfs app is always on unless that release was shipped with carlos ship --hibernate. A later release that asks for the other setting is refused when you ship it.

## Processes

The JSON file you pass to carlos ship --processes names the commands the image runs. Each is an argv array, either an absolute path or a name found on the image's PATH, with an optional env of plain values (never secrets) and an optional working_dir.

```json
{
  "web":     {"command": ["bundle", "exec", "puma", "-C", "config/puma.rb"]},
  "worker":  {"command": ["/rails/bin/jobs"]},
  "release": {"command": ["/rails/bin/rails", "db:migrate"]},
  "console": {"command": ["/rails/bin/rails", "console"]}
}
```

- web is required, exactly one. It serves HTTP on CARLOS_SOCKET.

- release is optional, at most one. It runs on every deploy, the first included, before the new web starts. It may run for ten minutes unless it sets timeout_sec.

- console is optional, at most one. It is the command an interactive session starts. The platform never starts it on its own.

- Any other name is a worker, up to four of them. A name is lowercase letters, digits and hyphens, starts with a letter, and is at most 16 characters long.

Commands are not run through a shell, so a $CARLOS_SOCKET written in a command is passed as it is. Read the variable in your server's config file instead, or run the command with sh -c if your image has a shell.

## What every process gets

Every process of the instance gets the same environment: web, the workers and release alike. That is the app's config bundle, the instance's own variables and secrets, its store's coordinates, and these:

- CARLOS_SOCKET is the unix socket web serves HTTP on.

- CARLOS_DB is the instance's SQLite database, the one file the platform replicates. An app that keeps its data somewhere else can ignore it.

- CARLOS_HOST, CARLOS_REGION, CARLOS_CONTROL_SOCKET and CARLOS_PURGE mean what they mean for a binary instance, as [What an instance is started with](/docs/cli#what-an-instance-is-started-with) says.

- HOME is /tmp unless the image or the app sets it.

## Health

web must answer GET / on CARLOS_SOCKET with a status below 500 within 120 seconds of starting. Until it does, the instance does not serve and its workers do not start.

## What it can write

The image is the instance's root filesystem, and it is read-only. An instance writes in two places: the directory CARLOS_DB is in, which is kept across restarts and deploys, and /tmp, which is empty at every start. /tmp is held in memory, so what is in it counts against the instance's memory.

## Memory and CPU

All of an instance's processes share one memory and CPU limit, the same tiers a binary instance gets, 1 GB by default. A process that goes over it is stopped and started again.

## JIT compilers

Memory is never writable and executable at once, unless the release is shipped with carlos ship --jit. A JIT compiler needs that: Node, Bun and Deno, the JVM, Ruby's YJIT and PHP's opcache JIT. Ruby, PHP and Python run well without one.

A release shipped with --jit has jit set in its manifest, and every process of its instances runs with that protection off: web, the workers and release. Nothing else about the instance changes. The setting belongs to the release, so a later release can turn it on or off.

Node stops at start without --jit. node --jitless does run, but only as an interpreter and without WebAssembly, which makes most apps much slower. Ship a Node app with --jit instead.

carlos ship --check warns when a process runs Node, Bun or Deno and the release is not shipped with --jit, because the check passes on your machine and the box then stops the process at start.

## Network

An instance can reach public addresses, such as an object store or a managed database's public endpoint. It cannot reach a private address unless a system operator allows it for the app with carlos apps set --egress-allow, and it never reaches the box it runs on or the cloud's metadata service.

## Commands and consoles

carlos run runs a one-off command on an instance: a data fix, a rake task, an artisan or manage.py command. It runs inside the instance's image, in web's working_dir, with web's environment and the same database. Its output comes back to your terminal, and carlos exits with the command's own status.

```sh
carlos run --app shop --instance shop.example.com -- bin/rails db:seed
carlos run --app shop --instance shop.example.com -- php artisan cache:clear
carlos run --app shop --instance shop.example.com -- python manage.py clearsessions
```

A command with a slash in it, like bin/rails, is found from web's working_dir. A bare name, like php, is found along the image's PATH. Commands are not run through a shell, so for a pipe or a variable, run sh -c with the line in quotes.

A console runs the same way, in a terminal session. Sessions are off until an owner turns them on for the app. Then carlos console starts the app's console process, and carlos run -it starts any other command, such as a shell.

```sh
carlos apps set shop --interactive on
carlos console --app shop --instance shop.example.com
carlos run -it --app shop --instance shop.example.com -- sh
```

carlos ship fills in console when a release declares none: bin/rails console for Rails, php artisan tinker for Laravel and python manage.py shell for Django. Any other app declares its own in processes.json.

A session can read and change everything the instance can. It ends after 30 minutes without a keystroke, and a deploy or a restart ends it too. [carlos run](/docs/cli#carlos-run) has the limits, the exit statuses and how to run commands from CI.

## Deployments run for one customer

A deployment whose boxes all belong to one customer says so with CARLOS_DEPLOYMENT_SINGLE_TENANT=1, in the console's environment and in every box's host.env. A rootfs app can then run on any of its boxes, not only on a fleet. Leave it unset on a deployment that runs apps for other people. The console does not start if the value is anything but 0 or 1.

```ini
CARLOS_DEPLOYMENT_SINGLE_TENANT=1
```

Dedicated pools do not count as a customer's own boxes yet, because nothing ties a pool to one account. On a deployment that runs apps for other people, a rootfs app cannot run in one.

## Not in this version

More than one copy of an app across boxes, more than one SQLite database per instance, moving a rootfs instance to another fleet or region, and starting a new rootfs instance from a copy of another database.

codex
| id | current | new | why |
|---|---|---|---|
| PS-1-C01 | CARLOS_MEMORY_MIB is the memory limit web and each worker were started with, in MiB, such as 2048 at the xlarge size. Use it to choose how many processes to start, such as Puma's workers. Release, carlos run and consoles do not get it. | CARLOS_MEMORY_MIB is the memory limit, in MiB, that web and each worker start with. For example, it is 2048 at the xlarge size. Use it to choose how many processes to start, such as Puma workers. Release, carlos run and consoles do not get this variable. | Fixes the grammar, uses shorter plain sentences, and makes “it” explicit. |

No flagged rows.

changed: 1, flagged: 0, left alone: 0
