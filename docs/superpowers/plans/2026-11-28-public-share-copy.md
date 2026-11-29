# Public shares slice 1: copy record

Every user-facing string slice 1 adds (spec
`docs/superpowers/specs/2026-11-28-public-share-design.md` §7), one row per
string. Placeholders are in braces and filled by the code: `{target}` is the
local address being shared, `{lifetime}` a duration such as "24 hours",
`{account}` the account's name, `{limit}` a number, `{app}` the share's
name, `{person}` an address, `{host}` a hostname, `{reason}` one of the
reason rows. CLI refusals print through the CLI's existing `error:` prefix;
the text is what follows it. Code carries only `approved` rows (`TestShareBuiltCopyIsApproved`).

**Approved 2026-11-28 by delegation to Luna** (`gpt-5.6-luna`, medium;
brief `docs/superpowers/notes/LUNA-COPY-BRIEF-public-share.md`, result
`LUNA-COPY-RESULT-public-share.md`). Luna changed 16 rows, flagged none,
and left the rest. Its text is applied verbatim except by this controller
ruling: SH-C8 and SH-C29 drop Luna's "8-hour", because the lifetime is a
setting (`CONSOLE_SHARE_LIFETIME`) and those strings cannot know it; SH-C3
carries it as `{lifetime}`. The docs rows keep "8 hours", the default.

The terminal layout the CLI rows ship in (UX pass, spec §7): the link alone
on stdout's first line, then two lines on stderr, the state first.

    $ carlos share 3000
    https://share-k3x9q2.acme.carloku.app

    Sharing 127.0.0.1:3000. Anyone with the link can open it.
    Press Ctrl-C to stop. It stops by itself in 8 hours.

| id | file | text | status |
|----|------|------|--------|
| SH-C1 | share_cli.go | usage: carlos share <port | host:port | socket> [--account <account>] [--name <name>] | approved |
| SH-C2 | share_cli.go | Sharing {target}. Anyone with the link can open it. | approved |
| SH-C3 | share_cli.go | Press Ctrl-C to stop. It stops by itself in {lifetime}. | approved |
| SH-C4 | share_cli.go | Lost the connection. Reconnecting. | approved |
| SH-C5 | share_cli.go | Connected again. | approved |
| SH-C6 | share_cli.go | Stopped. The link no longer works. | approved |
| SH-C7 | share_cli.go | This share was stopped elsewhere. The link no longer works. | approved |
| SH-C8 | share_cli.go | The share stopped here, but the console did not confirm it. The link shows an offline page until its lifetime ends. | approved |
| SH-C9 | share_cli.go | Share a port on this computer, such as 3000 or localhost:3000, or a Unix socket path. | approved |
| SH-C10 | share_cli.go | The share could not connect within 30 seconds, so it was stopped. Try again in a minute. | approved |
| SH-C11 | internal/share/share.go | Nothing answered on {target}. Is your server running? | approved |
| SH-C12 | share_cli.go | The account the link belongs to. | approved |
| SH-C13 | share_cli.go | The name at the start of the link. | approved |
| SH-C14 | internal/console/shares_copy.go | Sharing is turned off on this deployment. | approved |
| SH-C15 | internal/console/shares_copy.go | This deployment can't share links. | approved |
| SH-C16 | internal/console/shares_copy.go | You can't share from {account}. Your role must allow you to create apps in this account. | approved |
| SH-C17 | internal/console/shares_copy.go | You have used today's app-create allowance. Try again tomorrow. | approved |
| SH-C18 | internal/console/shares_copy.go | {account} has reached its live-share limit ({limit}). Stop one, then try again. | approved |
| SH-C19 | internal/console/shares_copy.go | This share already serves {app}. A share serves one app. | approved |
| SH-C20 | internal/console/shares_copy.go | You can't replace a share's access key. Stop the share and start a new one. | approved |
| SH-C21 | internal/console/shares_copy.go | {app} runs from {person}'s computer, so you can't change it here. It stops when they stop it, or when an owner unlinks it on the account's Fleet tab. | approved |
| SH-C22 | internal/console/shares_copy.go | Runs on a person's computer | approved |
| SH-C23 | internal/console/shares_copy.go | Stopped the share at {host}. | approved |
| SH-C24 | internal/console/shares_copy.go | No share is serving {host}. | approved |
| SH-C25 | system_shares.go | usage: carlos system shares stop <host or URL> | approved |
| SH-C26 | internal/console/shares_copy.go | Started a share at {host} | approved |
| SH-C27 | internal/console/shares_copy.go | Share at {host} ended: {reason} | approved |
| SH-C28 | internal/console/shares_copy.go | stopped by the person sharing | approved |
| SH-C29 | internal/console/shares_copy.go | its lifetime ended | approved |
| SH-C30 | internal/console/shares_copy.go | the person sharing left the account | approved |
| SH-C31 | internal/console/shares_copy.go | sharing was turned off | approved |
| SH-C32 | internal/console/shares_copy.go | an owner unlinked it | approved |
| SH-C33 | internal/console/shares_copy.go | stopped by the operator | approved |

Docs (`docs/site/cli.md`): one row per paragraph, headings and fenced
examples not included.

| id | file | text | status |
|----|------|------|--------|
| SH-C34 | docs/site/cli.md | Make a server running on your own computer available at a public HTTPS link through the platform. Nothing on your computer accepts public connections. The command dials out and passes each request to the one address you name. | approved |
| SH-C35 | docs/site/cli.md | The link is the first line the command prints, so you can pass it on as is. Anyone with it can open your server until you press Ctrl-C, or for 8 hours at most. Name a port, `localhost:<port>` or the path of a socket. Other computers on your network can't be shared. `--name` picks the first part of the link; by default it is `share-` and six random characters. | approved |
| SH-C36 | docs/site/cli.md | A share is an app of the account while it runs. It counts against the plan's limit on running things, each account can run 3 shares at once, and starting one uses the same daily allowance as creating an app. The account's owners see it on the Fleet tab under Linked deployments, where Unlink stops it. | approved |
| SH-C37 | docs/site/cli.md | The platform ends TLS for the link, so it can read the traffic, as it can for any app. Your server sees each visitor's address in the forwarded headers. The first share link for a new account can take a minute to answer while its certificate is issued. If the command is killed without stopping, the link shows an offline page until the 8 hours are up. | approved |
| SH-C38 | docs/site/cli.md | For platform operators. Stop a share when it breaks the rules. | approved |
