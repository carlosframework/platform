# Carloku launch — marketing site + console hostname

**Date:** 2026-08-05
**Status:** Approved (Paul, 2026-08-05)

## What and why

Paul registered **carloku.com**. It becomes the brand and home of the *hosted
platform*: marketing at `carloku.com`, console at `dashboard.carloku.com`.

The brand boundary is Heroku-shaped: **Carloku is the hosted platform brand;
CARLOS stays the name of the technology.** The framework, the `carlos` CLI,
and the console UI keep their names. The only in-product changes are URL
references. Nothing else is renamed.

Replaces: `carlosframework.com/platform` (marketing page) and
`platform.carlosframework.com` (console hostname).

## 1. Marketing site — carloku.com

- New repo `carlosframework/carloku`, structured like the existing `website`
  repo: static site, shipped bucket-mode as a CARLOS app on flagship, with
  `carloku.com` and `www.carloku.com` as custom domains. The site selling the
  platform runs on the platform.
- **v1 is a single landing page**: what Carloku is, the ship→promote flow,
  CTA to `dashboard.carloku.com` and to the CARLOS framework docs at
  carlosframework.com. No pricing page, no docs stub.
- Page design happens at implementation time (frontend design pass), not in
  this spec.

## 2. DNS + certs

- carloku.com is already on DNSimple (verified: `dnsimple-edge` nameservers),
  same provider as carlosframework.com, so the existing DNS-01 cert machinery
  (token at SSM `/carlos/dnsimple-token`) applies unchanged.
- Records: `carloku.com` apex + `www` → flagship; `dashboard` → flagship.
- **Open item for the plan:** confirm carloku.com landed in DNSimple account
  74881 (Paul's), not another account.

## 3. Console cutover — dashboard.carloku.com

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

1. **Keymail app registration** (keymail.dev, account `bae`): add redirect
   URIs `https://dashboard.carloku.com/auth/callback` and
   `https://dashboard.carloku.com/auth/stepup/callback`, keeping the old ones.
2. **Cert + route** for `dashboard.carloku.com` → console app on flagship.
3. **Flip `CONSOLE_ORIGIN=https://dashboard.carloku.com`** and restart the
   console (long-running unit — adopt does not restart it; promote → adopt →
   restart order applies).
4. **Keep `platform.carlosframework.com` routed to the same console.** CLI
   tokens keep working untouched. A browser sign-in started on the old
   hostname lands on the new one automatically, because the redirect URIs
   point there. Retiring the old hostname to a 301 is a someday-task once
   configs have migrated — not a launch blocker.

## 4. Code changes in this repo

Textual only — the new hostname in login help text and docs:

- `auth.go` (doc comment and the "which console?" error), `README.md`
  login example, and the tests that assert those strings.
- New docs/examples reference `https://dashboard.carloku.com`.

## 5. Old marketing URL

- `carlosframework.com/platform` → permanent redirect to `carloku.com`.
  The website is a static bucket-mode app, so the plan verifies whether
  CARLOS routes can serve a 301; fallback is meta-refresh + `rel=canonical`
  on that page.
- The framework site keeps a one-line "Hosted platform → carloku.com" link
  (nav/footer) — this satisfies the website-sync rule in the same batch.

## Error handling

- Cert issuance failure on any new hostname blocks that hostname's cutover
  step only; nothing in the sequence strands the old hostname, which stays
  fully functional until step 3 and API-functional after it.
- If the Keymail redirect-URI update is wrong, sign-in on the new hostname
  fails closed (Keymail refuses the redirect_uri); old-hostname API access is
  unaffected. Fix registration, retry — no rollback needed.
- `CONSOLE_ORIGIN` flip is reversible by setting it back and restarting.

## Verification

- `go build ./... && go vet ./... && go test ./... -count=1` after the
  textual changes (all 14 packages).
- Live, with the binary actually deployed (not a stale one):
  - TLS handshake on `carloku.com`, `www.carloku.com`,
    `dashboard.carloku.com`.
  - Browser login on `dashboard.carloku.com` including one step-up action.
  - `carlos` CLI round-trip against **both** console hostnames.
  - `curl -I https://carlosframework.com/platform` shows the redirect (or
    fallback meta-refresh page).

## Out of scope

- Renaming anything CARLOS-branded (CLI, console UI, framework site).
- Pricing/docs pages on carloku.com.
- Retiring `platform.carlosframework.com` (someday-task, tracked at cutover).
- Tito / customer fleets — flagship only.
