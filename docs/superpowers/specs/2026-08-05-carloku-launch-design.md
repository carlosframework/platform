# Carloku launch — marketing site + console hostname

**Date:** 2026-08-05
**Status:** Approved (Paul, 2026-08-05)

## What and why

Paul registered **carloku.com**. It becomes the brand and home of the *hosted
platform*: marketing at `carloku.com`, console at `console.carloku.com`.

The brand boundary is Heroku-shaped: **Carloku is the hosted platform brand;
CARLOS stays the name of the technology.** The framework, the `carlos` CLI,
and the console UI keep their names. The only in-product changes are URL
references. Nothing else is renamed.

Replaces: `platform.carlosframework.com` (console hostname).
`carlosframework.com/platform` is NOT replaced (revised 2026-08-05, Paul):
it stays as the open-source platform's page — the platform Tito self-hosts —
while carloku.com is the flagship *hosted* deployment's site. Billing on
Carloku comes later (out of scope).

## 1. Marketing site — carloku.com

- New repo `carlosframework/carloku`, structured like the existing `website`
  repo: static site, shipped bucket-mode as a CARLOS app on flagship, with
  `carloku.com` and `www.carloku.com` as custom domains. The site selling the
  platform runs on the platform.
- **v1 is a single landing page**: what Carloku is, the ship→promote flow,
  CTA to `console.carloku.com` and to the CARLOS framework docs at
  carlosframework.com. No pricing page, no docs stub.
- Page design happens at implementation time (frontend design pass), not in
  this spec.

## 2. DNS + certs

- carloku.com is already on DNSimple (verified: `dnsimple-edge` nameservers),
  same provider as carlosframework.com.
- Records: `carloku.com` apex + `www` → flagship; `console` → flagship.
  `dashboard` also → flagship (2026-08-08: kept resolvable so the console
  can serve it a permanent redirect — see §3 — not as a second serving
  hostname).
- Certs need no DNSimple involvement: these are single hostnames, and the
  edge mints per-host Let's Encrypt certs via autocert with the route table
  as HostPolicy (`internal/edge/edge.go`) — a cert is requested automatically
  once the DNS record and the route exist. (The DNS-01 wildcard machinery is
  for `*.<acct>` app domains and is not involved here.)
- **Open item for the plan:** confirm carloku.com landed in DNSimple account
  74881 (Paul's), not another account.

## 3. Console cutover — console.carloku.com

2026-08-08: canonical host is console.carloku.com — matches the product's
own "console" vocabulary (CARLOS_CONSOLE, the console binary, the docs);
dashboard.carloku.com becomes a permanent redirect served by the console
itself (CONSOLE_REDIRECT_HOSTS).

The console has **no native WebAuthn** — sign-in and step-up are both fresh
Keymail authentications (`internal/console/stepup.go`), so passkeys are bound
to Keymail's domain and the hostname move does not touch them. What the move
touches is the Keymail app registration and `CONSOLE_ORIGIN`
(`cmd/console/main.go` — the console is single-origin by design; its OAuth
redirect URIs are built from this one value).

A blanket 301 on the old hostname would break the CLI: existing
`~/.carlos/config` files and minted tokens send API calls (POSTs) to
`platform.carlosframework.com`, and POSTs don't survive redirects cleanly.
But `CONSOLE_ORIGIN` only governs *browser auth redirects* — API calls with
bearer tokens work on any hostname routed to the console. So the cutover is:

1. **No Keymail registration step exists.** Keymail has no app-registration
   database: `client_id` **is** the app's origin, and `redirect_uri` must be
   same-origin with it (keymail `docs/apps.md`). Flipping `CONSOLE_ORIGIN`
   is self-registering; users may see a fresh consent screen for the new
   origin on first sign-in, which is expected.
2. **Cert + route** for `console.carloku.com` → console app on flagship.
3. **Flip `CONSOLE_ORIGIN=https://console.carloku.com`** and restart the
   console (long-running unit — adopt does not restart it; promote → adopt →
   restart order applies).
4. **Keep `platform.carlosframework.com` routed to the same console.** CLI
   tokens keep working untouched. A browser sign-in started on the old
   hostname lands on the new one automatically, because the redirect URIs
   point there. Retiring the old hostname to a 301 is a someday-task once
   configs have migrated — not a launch blocker.

## 4. Code changes in this repo

- One functional constant: `config.go` `defaultConsole` becomes
  `https://console.carloku.com` — the built-in fallback for a `carlos auth
  login` with no config. This must not reach a CLI release before the new
  hostname serves, so the infra cutover lands first and the code change
  merges after it is verified.
- The rest is textual: `auth.go` doc comment and usage text, `README.md`
  login example, `cmd/console/main.go` comments and the `CONSOLE_ORIGIN`
  example in its fatal message, `internal/console/store.go` comment, and
  test fixtures that spell the old origin. The live route host
  `platform.carlosframework.com` keeps its name where it appears as a route
  example (`cli.go`) or route fixture (`internal/caps/converge_test.go`) —
  that route continues to exist.

## 5. carlosframework.com/platform (REVISED 2026-08-05, mid-execution)

Original decision (301 to carloku.com) reversed by Paul: the page STAYS.

- `carlosframework.com/platform` remains the **open-source platform
  project's** page — the platform that carloku.com itself runs, and that
  adopters like Tito self-host. No redirect.
- The page gains a short "hosted at Carloku" pointer: carloku.com is the
  commercial cloud offering of this open-source platform.
- The framework site homepage keeps the one-line hosted-platform footer
  link — this satisfies the website-sync rule in the same batch.
- (For the record, from the abandoned redirect investigation: CARLOS routes
  cannot serve a path-level 301 — routes are host-level, kinds
  instance/static only, and no serving code emits StatusMovedPermanently.
  If a redirect is ever wanted, it's meta-refresh or new edge capability.)

## Error handling

- Cert issuance failure on any new hostname blocks that hostname's cutover
  step only; nothing in the sequence strands the old hostname, which stays
  fully functional until step 3 and API-functional after it.
- If the origin flip is wrong (typo, wrong scheme), sign-in fails closed —
  Keymail refuses a `redirect_uri` that isn't same-origin with `client_id`;
  old-hostname API access is unaffected. Fix the env var, restart — no
  rollback needed.
- `CONSOLE_ORIGIN` flip is reversible by setting it back and restarting.

## Verification

- `go build ./... && go vet ./... && go test ./... -count=1` after the
  textual changes (all 14 packages).
- Live, with the binary actually deployed (not a stale one):
  - TLS handshake on `carloku.com`, `www.carloku.com`,
    `console.carloku.com`.
  - Browser login on `console.carloku.com` including one step-up action.
  - `carlos` CLI round-trip against **both** console hostnames.
  - `https://carlosframework.com/platform` still serves the open-source
    platform page (200) and contains the carloku.com hosted pointer.

## Out of scope

- Renaming anything CARLOS-branded (CLI, console UI, framework site).
- Pricing/docs pages on carloku.com. Billing is planned for the Carloku
  cloud offering but is a later project; until it exists the site says
  nothing about pricing.
- Retiring `platform.carlosframework.com` (someday-task, tracked at cutover).
- Tito / customer fleets — flagship only.
