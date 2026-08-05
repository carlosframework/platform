# Carloku Launch Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** carloku.com serves the Carloku (hosted platform) landing page, dashboard.carloku.com serves the console, the old URLs point forward, and nothing a CLI user has today breaks.

**Architecture:** New static-site repo (`carlosframework/carloku`) shipped bucket-mode as a CARLOS app on flagship; console gains a second hostname via a mirrored route and a `CONSOLE_ORIGIN` flip (Keymail is registration-free — client_id *is* the origin); platform-repo change is one constant + text. Infra cuts over **before** the code change merges, because `defaultConsole` must never reach a CLI release ahead of the hostname serving.

**Tech Stack:** Static HTML (zero-dependency, light/dark), Go (textual changes), DNSimple (records only — certs are per-host autocert), CARLOS ship/promote via pinfra scripts.

**Spec:** `docs/superpowers/specs/2026-08-05-carloku-launch-design.md`

> **REVISION (2026-08-05, mid-execution — Paul):** carloku.com is the
> *commercial cloud offering*; `carlosframework.com/platform` STAYS as the
> open-source platform project's page (no redirect). Task 7 as executed was
> reworked: `platform/index.html` is restored to its open-source content
> plus a short "hosted at Carloku" pointer; the homepage footer link stands.
> Task 8 Step 3's redirect grep is replaced by: platform page serves 200 and
> contains the carloku.com pointer. Spec §5 carries the full revision.

## Global Constraints

- **Brand boundary:** Carloku = hosted platform brand only. CARLOS stays the name of the framework, CLI, and console UI. No renames beyond URLs.
- **Platform repo gates:** `go build ./... && go vet ./... && go test ./... -count=1` clean (all 14 packages); `gofmt -l` clean on touched files. Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`.
- **Website repo rules:** AI prose carries a visible 🤖 marker; person-emoji blocks are off-limits; zero dependencies, no JS, light+dark both work. Same rules apply to the new carloku repo.
- **Ordering:** Tasks 1–5 (site + infra) before Task 6 (platform code) — see Architecture. Task boundaries marked **[operator]** run on production paths: Paul runs them via `!`, or the session runs them with explicit go-ahead; a previous session's classifier blocked `carlos`/`aws` keymail commands.
- **Deploy pre-flight (memory rule):** before ANY deploy step, check open PRs (`gh pr list -R carlosframework/platform`) and for parallel-session deploys in flight.
- **Delegation (CLAUDE.md):** Task 6 is Haiku-grade (exact strings below); Tasks 1 and 7 Sonnet-grade; operator tasks are not subagent work. Opus reviews Tasks 4–6 output (production-touching).

---

### Task 1: Carloku site repo + landing page

**Files:**
- Create: `~/github.com/carlosframework/carloku/index.html`
- Create: `~/github.com/carlosframework/carloku/CLAUDE.md`
- Create: `~/github.com/carlosframework/carloku/README.md`
- Copy: `LICENSE` from `~/github.com/carlosframework/website/LICENSE`

**Interfaces:**
- Produces: a repo whose `git archive` export is the app content Task 3 ships as app **`carloku`**. Links out to `https://dashboard.carloku.com` and `https://carlosframework.com` only.

- [ ] **Step 1: Create the repo locally**

```bash
mkdir -p ~/github.com/carlosframework/carloku && cd ~/github.com/carlosframework/carloku
git init -b main
cp ~/github.com/carlosframework/website/LICENSE .
```

- [ ] **Step 2: Write `index.html`** — complete content:

```html
<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Carloku — the hosted CARLOS platform</title>
<meta name="description" content="🤖 Ship immutable releases with instant canary URLs, promote the same bytes to production, and let idle apps sleep for free. Carloku is the hosted home of the CARLOS platform.">
<meta property="og:title" content="Carloku">
<meta property="og:description" content="Ship immutable releases with instant canary URLs, promote the same bytes to production, and let idle apps sleep for free.">
<meta property="og:type" content="website">
<meta property="og:url" content="https://carloku.com/">
<style>
  :root {
    --bg: #ffffff;
    --ink: #201d29;
    --muted: #6f6480;
    --accent: #5b3e96;
    --accent-soft: rgba(91, 62, 150, 0.09);
    --rule: #eae7f0;
    --max: 42rem;
    --mono: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
    --sans: ui-sans-serif, system-ui, -apple-system, sans-serif;
  }
  @media (prefers-color-scheme: dark) {
    :root {
      --bg: #16141c;
      --ink: #f0eef6;
      --muted: #a99ebd;
      --accent: #b394f2;
      --accent-soft: rgba(179, 148, 242, 0.12);
      --rule: #2c2836;
    }
  }
  * { box-sizing: border-box; margin: 0; }
  body {
    background: var(--bg); color: var(--ink);
    font-family: var(--sans); line-height: 1.6;
    padding: 0 1.25rem;
  }
  main, footer { max-width: var(--max); margin: 0 auto; }
  header.hero { max-width: var(--max); margin: 0 auto; padding: 5rem 0 3rem; }
  .eyebrow { font-family: var(--mono); font-size: 0.8rem; color: var(--muted); letter-spacing: 0.08em; }
  h1 { font-size: 2.6rem; line-height: 1.15; margin: 0.5rem 0 1rem; }
  h1 .dot { color: var(--accent); }
  .lede { font-size: 1.15rem; color: var(--muted); max-width: 36rem; }
  .cta { margin: 2rem 0 0; display: flex; gap: 1rem; flex-wrap: wrap; }
  .cta a.primary {
    background: var(--accent); color: var(--bg); text-decoration: none;
    padding: 0.65rem 1.2rem; border-radius: 0.4rem; font-weight: 600;
  }
  .cta a.secondary { color: var(--accent); text-decoration: none; padding: 0.65rem 0; font-weight: 600; }
  .cta a.secondary:hover, footer a:hover { text-decoration: underline; }
  section { border-top: 1px solid var(--rule); padding: 2.5rem 0; }
  h2 { font-size: 1.3rem; margin-bottom: 1.25rem; }
  ol.ship { list-style: none; counter-reset: step; display: grid; gap: 1.25rem; }
  ol.ship li { counter-increment: step; padding-left: 2.4rem; position: relative; }
  ol.ship li::before {
    content: counter(step); position: absolute; left: 0; top: 0.1rem;
    width: 1.6rem; height: 1.6rem; border-radius: 50%;
    background: var(--accent-soft); color: var(--accent);
    font-family: var(--mono); font-size: 0.85rem;
    display: grid; place-items: center;
  }
  code { font-family: var(--mono); font-size: 0.9em; background: var(--accent-soft); padding: 0.1em 0.35em; border-radius: 0.25em; }
  ul.features { list-style: none; display: grid; gap: 0.9rem; }
  ul.features li strong { display: block; }
  ul.features li span { color: var(--muted); }
  footer { border-top: 1px solid var(--rule); padding: 2rem 0 3rem; font-size: 0.9rem; color: var(--muted); }
  footer p { margin-bottom: 0.6rem; }
  footer a { color: var(--accent); text-decoration: none; }
</style>
</head>
<body>
<header class="hero">
  <p class="eyebrow">🤖 CARLOKU</p>
  <h1>Ship it. Promote it. Sleep<span class="dot">.</span></h1>
  <p class="lede">Carloku is the hosted home of the CARLOS platform. One command packs
  your app into an immutable release with an instant canary URL; one more promotes the
  same bytes to production. Idle apps hibernate and wake on the next request.</p>
  <div class="cta">
    <a class="primary" href="https://dashboard.carloku.com">Open the dashboard</a>
    <a class="secondary" href="https://carlosframework.com">About CARLOS →</a>
  </div>
</header>
<main>
  <section>
    <h2>How shipping works</h2>
    <ol class="ship">
      <li><strong><code>carlos ship</code></strong> — packs your working tree into a
      content-addressed release and uploads it. You get a canary URL serving exactly
      those bytes, immediately.</li>
      <li><strong><code>carlos promote</code></strong> — signs that release onto a
      channel. Production adopts the same bytes the canary served; nothing is rebuilt
      on the way.</li>
      <li><strong>Roll back by promoting the previous release.</strong> Releases are
      immutable, so going back is the same operation as going forward.</li>
    </ol>
  </section>
  <section>
    <h2>What you get</h2>
    <ul class="features">
      <li><strong>Signed releases</strong> <span>every release is signature-verified
      before a box will run it.</span></li>
      <li><strong>Channels with bake time</strong> <span>canaries pick a release up
      first; production holds until it has baked.</span></li>
      <li><strong>Hibernation</strong> <span>apps sleep when idle and wake on request —
      a quiet app costs nothing to keep.</span></li>
      <li><strong>Custom domains, automatic TLS</strong> <span>point DNS at Carloku;
      certificates are minted and renewed for you.</span></li>
      <li><strong>Sign in with Keymail</strong> <span>passkey-backed sign-in — no
      passwords, on the dashboard or the CLI.</span></li>
    </ul>
  </section>
</main>
<footer>
  <p>🤖 Written by an LLM (Claude), on the ideas, instruction, and editing of humans.
  AI-written text here is always marked and always disclosed — see
  <a href="https://11factor.org/#x">factor X</a>.</p>
  <p>Carloku runs on <a href="https://carlosframework.com">CARLOS</a> — the framework
  is open, and this site is itself a CARLOS app, shipped with <code>carlos ship</code>.</p>
  <p><a href="https://github.com/carlosframework/carloku">Source for this site on GitHub</a>.</p>
</footer>
</body>
</html>
```

- [ ] **Step 3: Write `CLAUDE.md`** — complete content:

```markdown
# 🤖 CLAUDE.md

The marketing site for **Carloku** — the hosted CARLOS platform
(dashboard.carloku.com). Brand boundary: Carloku is the *hosted platform*
brand; CARLOS is the framework/CLI/console name. Never rename CARLOS things
to Carloku here.

Rules inherited from the `website` repo, which governs the sibling site:

- **One page, zero dependencies.** No frameworks, no fetched fonts, no
  analytics, no JavaScript, no build step.
- **Light and dark** via `prefers-color-scheme` — keep both working.
- **AI authorship is always marked** with a visible 🤖 (cascades from a
  heading); person-emoji (👨/👤/🧑) blocks are certified human and
  off-limits to LLM edits. Baseline: everything here is AI-written unless
  marked otherwise.
- **Don't overclaim.** The dashboard requires Keymail sign-in; pricing does
  not exist yet, so the site says nothing about it.

Deploys: bucket-mode CARLOS app `carloku` on flagship — ship a clean
`git archive` export via the pinfra `scripts/ship-app.sh` / `promote-app.sh`
(see the platform repo's CLAUDE.md "Deploy reality"). Merging does NOT
publish; the site is stale until someone ships.
```

- [ ] **Step 4: Write `README.md`** — complete content:

```markdown
# carloku.com

🤖 Marketing site for Carloku, the hosted CARLOS platform. One static page,
no build step. See CLAUDE.md for the rules; see
https://carlosframework.com for the framework itself.
```

- [ ] **Step 5: Sanity-check the page** — serve and eyeball both themes:

Run: `cd ~/github.com/carlosframework/carloku && python3 -m http.server 8899` and load http://localhost:8899 (light + dark via devtools emulation). Verify: no external requests in the network tab, 🤖 visible in hero eyebrow and footer.

- [ ] **Step 6: Commit and publish the repo**

```bash
cd ~/github.com/carlosframework/carloku
git add -A && git commit -m "carloku.com v1: single landing page for the hosted platform brand"
gh repo create carlosframework/carloku --public --source . --push
```

### Task 2: DNS records **[operator]**

**Interfaces:**
- Consumes: nothing. Produces: `carloku.com`, `www.carloku.com`, `dashboard.carloku.com` A records → flagship, prerequisite for Tasks 3–5 (autocert can't mint until DNS resolves to the box).

- [ ] **Step 1: Confirm the flagship IP and the DNSimple account**

Run: `dig +short A carlosframework.com` — expected `99.81.104.219` (the flagship edge; if it differs, use the actual value everywhere below).
In DNSimple, confirm carloku.com is in account **74881** (Paul's — same as oncarlos.com; Eleven's 176940 is the wrong one). If it landed elsewhere, note it in the deploy comment but proceed — records are records.

- [ ] **Step 2: Add three A records in the carloku.com zone (DNSimple UI)**

| Name | Type | Value | TTL |
|---|---|---|---|
| (apex) | A | 99.81.104.219 | default |
| www | A | 99.81.104.219 | default |
| dashboard | A | 99.81.104.219 | default |

- [ ] **Step 3: Verify against the authoritative server, not the local cache**

Run: `for h in carloku.com www.carloku.com dashboard.carloku.com; do dig @ns1.dnsimple-edge.com +short A $h; done`
Expected: three lines of `99.81.104.219`. (Local-resolver staleness burned the www.carlosframework.com flip — always verify authoritatively.)

### Task 3: Ship + promote the `carloku` app **[operator]**

**Interfaces:**
- Consumes: Task 1's repo. Produces: app `carloku` with a promoted release in the flagship bucket, which Task 4's routes will serve.

- [ ] **Step 1: Pre-flight (memory rule)**

Run: `gh pr list -R carlosframework/platform` and confirm no parallel session is mid-deploy on flagship (a parallel upload once tripped the roll script's sha256 gate).

- [ ] **Step 2: Get the pinfra checkout**

The canonical scripts live in `carlosframework/platform-infrastructure` ("pinfra"), not checked out on this box. If absent: `gh repo clone carlosframework/platform-infrastructure ~/github.com/carlosframework/platform-infrastructure`. Read the usage header of `scripts/ship-app.sh` and `scripts/promote-app.sh` before invoking — arguments below follow the website deploy recipe; trust the script header if they disagree.

- [ ] **Step 3: Ship a CLEAN export (PackDir packs dotfiles/.git — never ship the checkout)**

```bash
cd ~/github.com/carlosframework/carloku
rm -rf "$TMPDIR/carloku-export" && mkdir -p "$TMPDIR/carloku-export"
git archive HEAD | tar -x -C "$TMPDIR/carloku-export"
export AWS_PROFILE=keymail AWS_REGION=eu-west-1 CARLOS_DEPLOYMENT_BUCKET=carlos-flagship-271376211898
# per ship-app.sh usage header, app name: carloku, dir: $TMPDIR/carloku-export
~/github.com/carlosframework/platform-infrastructure/scripts/ship-app.sh carloku "$TMPDIR/carloku-export"
```

- [ ] **Step 4: Promote onto the same channel the website app rides**

The website shipped via `canary/*` + rehearsal channels (bake.go gotcha: a route's FIRST sighting on `stable` bakes 72h with no incumbent → downtime for a brand-new route; `canary/*` is exempt). Check the channel the `carlosframework.com` route follows in Task 4 Step 2 — promote `carloku` onto the same channel name via `promote-app.sh` (signing key comes from SSM inside the script, never a terminal).

### Task 4: Routes on the flagship box **[operator]**

**Interfaces:**
- Consumes: Task 2 (DNS live), Task 3 (release promoted). Produces: three routes; autocert mints per-host LE certs on first HTTPS request (route table is the HostPolicy).

- [ ] **Step 1: SSM onto the flagship box**

Box `i-092c0c1eea75723cb` (keymail account). Binary `/opt/carlos/carlos`, env from `/etc/carlos/host.env`:
```bash
aws ssm start-session --target i-092c0c1eea75723cb --profile keymail --region eu-west-1
set -a; . /etc/carlos/host.env; set +a
```

- [ ] **Step 2: Read the three precedent routes before writing anything**

```bash
/opt/carlos/carlos route -host carlosframework.com
/opt/carlos/carlos route -host www.carlosframework.com      # the second-host-same-app precedent
/opt/carlos/carlos route -host platform.carlosframework.com # the console route
```
If `carlos route` doesn't print a route's full flags, fall back to the registry directly: `sqlite3 /data/registry.db ".schema routes"` then select the three rows. Record: app, account, kind, channel, socket/addr, backing for each.

- [ ] **Step 3: Add the marketing routes, mirroring the apex/www pair exactly**

```bash
/opt/carlos/carlos add carloku.com     -app carloku -account <acct-from-step-2> -kind <kind> -channel <channel>
/opt/carlos/carlos add www.carloku.com -app carloku -account <acct-from-step-2> -kind <kind> -channel <channel>
```
(Every flag value comes from the `carlosframework.com` route read in Step 2 — only host and app name differ.)

- [ ] **Step 4: Add the dashboard route the way www was added for the apex**

Mirror the console's route (`platform.carlosframework.com`) with only the host changed, pointing at the SAME upstream socket/addr — do NOT let a unit-backed default spawn a second console unit (`carlos-app@dashboard.carloku.com`). If the console route is unit-backed, pass its existing socket explicitly:
```bash
/opt/carlos/carlos add dashboard.carloku.com -app console -account <acct> -kind <kind> -channel <channel> -socket <exact-socket-from-console-route>
```
Sanity: `systemctl list-units 'carlos-app@*'` afterwards must NOT show a new `carlos-app@dashboard.carloku.com` unit.

- [ ] **Step 5: Trigger cert mints and verify serving (from your machine, not the box)**

```bash
for h in carloku.com www.carloku.com; do curl -sSI "https://$h/" | head -3; done
curl -sSI https://dashboard.carloku.com/ | head -3
```
Expected: `HTTP/2 200` (or the console's normal landing response for dashboard) with valid LE certs. First request may take a few seconds while autocert mints.

### Task 5: Console origin cutover **[operator]**

**Interfaces:**
- Consumes: Task 4 (dashboard route serving). Produces: console whose OAuth client_id/redirect URIs are `https://dashboard.carloku.com`. No Keymail-side step exists — client_id IS the origin (keymail docs/apps.md); expect a fresh consent screen per user on first sign-in at the new origin.

- [ ] **Step 1: Find where CONSOLE_ORIGIN is set today**

Prefer the appconfig path (fast convergence, ~2s): `carlos env list -app console` (authed CLI or on-box). If `CONSOLE_ORIGIN` is listed there, use Step 2a; if not, it's static unit env — `systemctl cat carlos-app@platform.carlosframework.com | grep -in env` on the box shows the file; use Step 2b.

- [ ] **Step 2a: Flip via appconfig**

```bash
carlos env set -app console CONSOLE_ORIGIN=https://dashboard.carloku.com
```

- [ ] **Step 2b: (only if not appconfig-managed) Edit the unit env file on the box**

Edit the environment file found in Step 1, replacing the CONSOLE_ORIGIN value with `https://dashboard.carloku.com`.

- [ ] **Step 3: Restart the console (env is read at process start; adopt never restarts)**

```bash
sudo systemctl restart 'carlos-app@platform.carlosframework.com'
```

- [ ] **Step 4: Verify the flip took, on the process that's actually running**

```bash
curl -sSI https://dashboard.carloku.com/ | head -3          # console responds on new host
# Start a sign-in from the new host; the Keymail authorize URL must carry:
#   client_id=https%3A%2F%2Fdashboard.carloku.com
# and redirect_uri on the same origin. Then confirm the OLD host still
# answers API traffic (Task 8 does the full CLI round-trip).
```
Rollback if wrong: set the old value back, restart — old-hostname API access was never affected.

### Task 6: Platform repo hostname flip

**Files:**
- Modify: `config.go:35`, `auth.go:11`, `auth.go:55`, `README.md:78`, `cmd/console/main.go:2,30,194`, `internal/console/store.go:2`, `auth_test.go` (lines 44, 78, 83, 132–135, 142, 149), `internal/console/keymail_test.go` (lines 306, 317–318, 331, 340, 369, 381, 392, 453)
- Leave alone: `internal/caps/converge_test.go:1243` and `cli.go:317` — those spell the *route host*, which continues to exist in production; and everything under `docs/superpowers/` (history).

**Interfaces:**
- Produces: `defaultConsole = "https://dashboard.carloku.com"` (config.go) — the built-in `carlos auth login` fallback. **Merge only after Task 5 is verified**; the next CLI release (brew tap) inherits this default.

- [ ] **Step 1: Replace the hostname in exactly the files above**

```bash
sed -i 's|platform\.carlosframework\.com|dashboard.carloku.com|g' \
  config.go auth.go auth_test.go README.md cmd/console/main.go \
  internal/console/store.go internal/console/keymail_test.go
```

- [ ] **Step 2: Verify the survivors are exactly the intentional ones**

Run: `grep -rn "platform\.carlosframework\.com" --include="*.go" --include="*.md" . | grep -v "^./docs/superpowers"`
Expected: exactly two hits — `internal/caps/converge_test.go:1243` and `cli.go:317`.

- [ ] **Step 3: Build, vet, test, format**

Run: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go build ./... && go vet ./... && go test ./... -count=1` — all pass; `gofmt -l config.go auth.go auth_test.go cmd/console/main.go internal/console/store.go internal/console/keymail_test.go` — empty.

- [ ] **Step 4: Commit**

```bash
git add -A && git commit -m "console hostname: dashboard.carloku.com is the default and documented origin

The route platform.carlosframework.com stays live for existing CLI configs;
route-host examples and fixtures that name it are deliberately unchanged."
```

### Task 7: Website repo — redirect page + hosted-platform link

**Files:**
- Modify: `~/github.com/carlosframework/website/platform/index.html` (full replacement below)
- Modify: `~/github.com/carlosframework/website/index.html` (one footer line)

**Interfaces:**
- Consumes: carloku.com serving (Task 4). Produces: a website PR; the pages go live only when someone re-ships the website app (Task 8 Step 1).

- [ ] **Step 1: Check for human-certified blocks first (repo rule)**

Run: `grep -n "👨\|👤\|🧑" ~/github.com/carlosframework/website/platform/index.html ~/github.com/carlosframework/website/index.html`
Any hit inside text you'd touch → STOP and ask Paul. (Expected: none in the footer/platform page.)

- [ ] **Step 2: Branch**

```bash
cd ~/github.com/carlosframework/website && git checkout -b carloku-launch origin/main
```

- [ ] **Step 3: Replace `platform/index.html` entirely** — complete content:

```html
<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="0; url=https://carloku.com/">
<link rel="canonical" href="https://carloku.com/">
<title>Moved — carloku.com</title>
<link rel="icon" href="../favicon.svg" type="image/svg+xml">
<style>
  body { font-family: ui-sans-serif, system-ui, sans-serif; margin: 4rem auto; max-width: 42rem; padding: 0 1.25rem; line-height: 1.6; color: #1d2029; background: #fff; }
  @media (prefers-color-scheme: dark) { body { color: #eef0f6; background: #14151c; } a { color: #b394f2; } }
</style>
</head>
<body>
<p>🤖 The hosted platform now lives at <a href="https://carloku.com/">carloku.com</a>.
You're being redirected; follow the link if not.</p>
</body>
</html>
```

- [ ] **Step 4: Add the hosted-platform line to the homepage footer**

In `index.html`, inside `<footer>` (currently lines 347–351), insert as a new `<p>` immediately before the "Source for this site" paragraph:

```html
  <p>Want it hosted? The platform's hosted home is <a href="https://carloku.com">Carloku</a>.</p>
```
(The footer's opening 🤖 marker cascades over the whole footer, so no new marker is needed.)

- [ ] **Step 5: Verify locally, commit, push, PR**

Serve (`python3 -m http.server 8899`), check `/platform/` bounces to carloku.com and the footer line renders in both themes. Then:
```bash
git add platform/index.html index.html
git commit -m "platform page moved to carloku.com; footer points at the hosted home"
git push -u origin carloku-launch
gh pr create --draft --title "Carloku launch: /platform redirect + footer link" --body "Pairs with platform repo Carloku launch. Apex is stale until re-shipped after merge.

🤖 Generated with [Claude Code](https://claude.com/claude-code)"
```

### Task 8: Go-live tail + full verification **[operator]**

**Interfaces:**
- Consumes: all prior tasks. Produces: verified launch; deploy comments on the PRs.

- [ ] **Step 1: Merge + re-ship the website app** (merge does not publish; apex is stale until shipped)

Merge the Task 7 PR, then re-run the website's own bucket-mode ship/promote recipe (same as Task 3, app + dir per the website deploy memory) from a clean `git archive` export of website main.

- [ ] **Step 2: Merge the platform PR** (Task 6 branch) — only now, with Task 5 verified.

- [ ] **Step 3: Full verification sweep** (spec's list, with the binary/DNS actually live — no stale-anything "verified" claims)

```bash
# TLS + serving, bypassing local DNS cache:
IP=99.81.104.219
for h in carloku.com www.carloku.com dashboard.carloku.com; do
  curl -sSI --resolve "$h:443:$IP" "https://$h/" | head -2
done
# Old marketing URL forwards:
curl -s https://carlosframework.com/platform/ | grep -c "carloku.com"   # expect >= 2
```
- Browser: sign in at https://dashboard.carloku.com (expect ONE fresh Keymail consent for the new origin), then perform one step-up-gated action (e.g. view/approve a device grant) to prove `/auth/stepup/callback` works on the new origin.
- CLI, new origin: `carlos auth login -console https://dashboard.carloku.com` then `carlos apps list`.
- CLI, old origin (must still work — this is the whole point of keeping the route): a pre-existing login against `https://platform.carlosframework.com` runs `carlos apps list` successfully.

- [ ] **Step 4: Batch bookkeeping (standing rules)**

- Website-feature-sync rule: the website PR shipped in this batch ✓; the CLI release batch (brew tap) that carries the new `defaultConsole` cuts from origin/main AFTER Step 2 (stale-checkout trap: build from origin/main, not a local checkout).
- Leave deploy comments on both PRs: what shipped, box, sha, verification output.
- Someday-task (tracked, not now): retire `platform.carlosframework.com` route once configs have migrated.

---

## Self-review notes

- **Spec coverage:** §1 → Tasks 1, 3, 4; §2 → Task 2 (+ autocert note in Task 4); §3 → Tasks 4 (route), 5 (origin flip), 8 (old-host CLI check); §4 → Task 6; §5 → Task 7 + Task 8 Step 1; spec Verification → Task 8 Step 3. Out-of-scope items untouched.
- **Ordering hazard covered:** `defaultConsole` merge gated behind Task 5 verification (Task 6 Interfaces + Task 8 Step 2).
- **Unknowns made explicit, not hidden:** ship-app.sh argument order (read the script header, Task 3 Step 2), route flag values (read from live routes, Task 4 Step 2), CONSOLE_ORIGIN's storage (discovery step, Task 5 Step 1). Each has a discovery step with an exact command and a decision rule — no invented values.
