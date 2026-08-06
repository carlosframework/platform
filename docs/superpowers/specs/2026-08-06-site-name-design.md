# Per-deployment site name

2026-08-06. Approved by Paul.

Each console deployment presents its own name — "Carloku" on
dashboard.carloku.com, "Tito platform" on tito — instead of the
hardcoded "CARLOS console" / "the CARLOS platform" wordmarks.

## Config

- New env var `CONSOLE_SITE_NAME`, read once in `cmd/console/main.go`
  `serve()` alongside `CONSOLE_ORIGIN`, carried as `Config.SiteName`
  (`internal/console/server.go`).
- Unset ⇒ default `CARLOS console`. Deployments that set nothing keep
  today's chrome byte-identical (title, brand, eyebrow).
- Flagship sets `Carloku` (at the PR #62 cutover), tito sets
  `Tito platform`.

## Web UI

- `page` struct gains `SiteName string` and `CustomName bool`.
- Both are populated centrally in `render()` and `renderCLI()` right
  before `ExecuteTemplate` — NOT in `basePage()`, because ~13 handlers
  build `page{}` literals directly and would miss it. `cliPage` embeds
  `page`, so CLI-approval templates get it for free.
- Template edits:
  - `layout.html:6` — `<title>{{.Title}} · {{.SiteName}}</title>`
  - `layout.html:266` — signed-out brand div → `{{.SiteName}}`
  - `home.html:3` — eyebrow → `🤖 {{.SiteName}}`
  - `apps.html:23` — `Welcome to {{.SiteName}}`
- The package-level template FuncMap cannot carry the name (no server
  in scope at init); it flows through page data only.

## Emails (keymail)

The seven hardcoded subject/body strings swap `the CARLOS platform` /
`the CARLOS platform console` for the site name, used verbatim as a
proper noun:

- `server.go:808-809` — invite subject + body ("…on Carloku")
- `server.go:903-904` — sign-in subject + body ("Sign in to Carloku")
- `authcli.go:525-526` — CLI-approved alert subject + body
- `alertwatch.go:281,286` — operator-role line

Known, accepted drift: default-named deployments read "on CARLOS
console" where they previously read "on the CARLOS platform". Uniform
grammar for proper-noun names wins. The `From` address stays
origin-derived (`keymail.go`), untouched.

## CLI

- Additive wire change only: `/auth/cli/whoami` response
  (`handleCLIWhoami`, `internal/console/authcli.go`) gains
  `"site_name"`.
- `carlos whoami` prints `addr on <site_name> (<console-url>)` when the
  field is present; falls back to today's `addr at <console-url>`
  against older consoles. No other CLI strings change — login-flow
  messages show URLs because they are instructions to open URLs.

## Attribution

When `CustomName` is true (SiteName differs from the default), the
layout footer renders a quiet "powered by CARLOS" link to
carlosframework.com. Default-named deployments render exactly what they
do today.

## Testing

- Update the three existing wordmark assertions
  (`server_account_test.go:417,480`, `server_test.go:409`).
- New coverage: custom name reaches title, brand div, welcome heading,
  one email body, and the whoami JSON; default config yields today's
  chrome unchanged and no powered-by footer.

## Out of scope

No settings table or admin edit page (env var only), no logo/theming
(weft territory), no `defaultConsole` change (gated PR #62), no
localization.
