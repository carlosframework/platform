# Devbox mode: copy deck (draft, 2026-10-30)

Every user-facing string the devbox mode series writes: the `carlos devbox`
usage and help, its output, every refusal the CLI renders, and the runbook
prose in `infra/devbox/README.md`. The gate is `approved_devbox_copy_test.go`
at the repo root (Task 1). It reuses the moves gate's parser, so the format is
the same: one table per heading, columns id, file, text, status.

The rules:

- A row is `pending` until Paul approves it in the copy review (the
  `copy-review` skill). His edits are applied to the text here verbatim and
  the row becomes `approved`.
- No task writes a row's text into code or docs while the row is pending.
  The task that writes it adds the id to `devboxCopyBuilt` in
  `approved_devbox_copy_test.go` in the same commit; from then on the gate
  fails unless the row is `approved` and its text is in the file it names.
- In a Go file the text is one string literal, or one `fmt.Sprintf`,
  `fmt.Errorf` or `errors.New` format, equal to the row with `%s` or `%d`
  where the row has a `<placeholder>`. Never a trailing newline inside the
  literal: print with `Fprintln`. The one exception is a row whose file cell
  says "a fragment": its text is a piece of a larger literal (the top-level
  usage text), and the gate looks for it inside one.
- No em dashes. A full stop and a new sentence instead. CLI sentences are
  lower case after the first word.

The registrar (the devbox service) answers with a machine code and data
only, never prose. Every word a person reads is rendered by the CLI from this
deck, so each refusal below is the CLI's rendering of one registrar code.

Placeholders: `<url>` a link's full address, such as
`https://shop.devbox.example.com`; `<name>` a link's name, one DNS label;
`<owner>` the username of the account that owns a link; `<port>` a port
number; `<path>` a local folder path as the person typed it; `<file>` a file
inside the folder, relative to it; `<branch>` the current git branch;
`<socket>` the registrar socket's path; `<age>` a link's age, a count and one
letter (`5m`, `3h`, `2d`); `<command>` the word the person typed after
`carlos devbox`.

The `list` table is columns separated by padding: name, owner, kind, target,
age, state. A live link's target is `127.0.0.1:<port>` and a folder link's
target is the folder's name as it was shared.

## Usage and help

| id | file | text | status |
|---|---|---|---|
| DBX-C1 | main.go (a fragment of the usage text) | publish a dev server or a folder as a link on this devbox | approved |
| DBX-C2 | devbox_cli.go | usage: carlos devbox share [--port <port> or --dir <path>] [<name>] | approved |
| DBX-C3 | devbox_cli.go | usage: carlos devbox unshare [<name>] | approved |
| DBX-C4 | devbox_cli.go | usage: carlos devbox list | approved |
| DBX-C5 | devbox_cli.go | unknown devbox command <command>. use share, unshare or list | approved |
| DBX-C6 | devbox_cli.go | share publishes https://<name>.<devbox domain> to people on the tailnet. without a name it uses your git branch | approved |
| DBX-C7 | devbox_cli.go | the port your dev server listens on, on 127.0.0.1. the link follows it live | approved |
| DBX-C8 | devbox_cli.go | a folder of static files to publish. the link serves a copy, and sharing again replaces it | approved |
| DBX-C9 | devbox_cli.go | unshare removes a link you published. without a name it uses your git branch | approved |
| DBX-C10 | devbox_cli.go | list shows every link on this devbox, who owns it and whether it is answering | approved |
## Output

| id | file | text | status |
|---|---|---|---|
| DBX-C11 | devbox_cli.go | <url> | approved |
| DBX-C12 | devbox_cli.go | removed <url> | approved |
| DBX-C13 | devbox_cli.go | name owner kind target age state | approved |
| DBX-C14 | devbox_cli.go | no links yet. publish one with: carlos devbox share --port <port> <name> | approved |
| DBX-C15 | devbox_cli.go | live | approved |
| DBX-C16 | devbox_cli.go | folder | approved |
| DBX-C17 | devbox_cli.go | answering | approved |
| DBX-C18 | devbox_cli.go | not answering | approved |
| DBX-C19 | devbox_cli.go | serving | approved |
| DBX-C20 | devbox_cli.go | account removed | approved |
## Refusals

| id | file | text | status |
|---|---|---|---|
| DBX-C21 | devbox_cli.go | <name> is taken by <owner>. pick another name | approved |
| DBX-C22 | devbox_cli.go | <name> is not a name a link can have. use 1 to 63 lower case letters, digits or hyphens, with no hyphen at the start or end | approved |
| DBX-C23 | devbox_cli.go | the branch <branch> has no letters or digits to make a name from. give a name: carlos devbox share <name> | approved |
| DBX-C24 | devbox_cli.go | no name given, and there is no git branch to take one from. give a name: carlos devbox share <name> | approved |
| DBX-C25 | devbox_cli.go | <port> is not a port. use a number from 1 to 65535. the link points at 127.0.0.1 on this machine | approved |
| DBX-C26 | devbox_cli.go | give either --port for a dev server or --dir for a folder, not both and not neither | approved |
| DBX-C27 | devbox_cli.go | <path> is not a folder | approved |
| DBX-C28 | devbox_cli.go | <path> is over 200 MiB once packed. share a smaller folder | approved |
| DBX-C29 | devbox_cli.go | <file> is a symbolic link or a special file. only plain files and folders can be shared. remove it and try again | approved |
| DBX-C30 | devbox_cli.go | the devbox has no room for another folder. remove one you no longer need with carlos devbox unshare, or tell whoever runs this devbox | approved |
| DBX-C31 | devbox_cli.go | not your link. ask its owner, <owner>, to remove it | approved |
| DBX-C32 | devbox_cli.go | no link called <name>. see what exists with: carlos devbox list | approved |
| DBX-C33 | devbox_cli.go | could not reach the devbox service at <socket>. check that it is running, or tell whoever runs this devbox | approved |
| DBX-C34 | devbox_cli.go | if you are inside an agent sandbox, that is the likely cause: the sandbox blocks the socket. run this command outside the sandbox | approved |
| DBX-C35 | devbox_cli.go | the devbox service answered with something this carlos does not understand. update carlos and try again | approved |
| DBX-C53 | devbox_cli.go | <name> is already in use on this devbox. pick another name | approved |
| DBX-C54 | devbox_cli.go | the devbox service could not finish that. try again, or tell whoever runs this devbox | approved |
## Runbook: infra/devbox/README.md

Headings, the purpose paragraph, one sentence for each one-time root step and
each smoke-check item. Commands, paths and the environment file's contents
sit in code blocks under these sentences and are not copy.

| id | file | text | status |
|---|---|---|---|
| DBX-C36 | infra/devbox/README.md | # Devbox mode: one-time install | approved |
| DBX-C37 | infra/devbox/README.md | Devbox mode lets anyone with an account on this machine publish a link such as https://shop.devbox.example.com. The link is open to the tailnet only, and it points at their own dev server or at a folder of static files. Someone with root does the steps below once. After that nobody needs root or sudo, and nothing runs as root. | approved |
| DBX-C38 | infra/devbox/README.md | ## Install, once, as root | approved |
| DBX-C39 | infra/devbox/README.md | Create the service user. It is a system account with no login, and nobody else can read its files. | approved |
| DBX-C40 | infra/devbox/README.md | Install the carlos binary and the unit file. The unit runs as that user and may bind port 443 and nothing else. | approved |
| DBX-C41 | infra/devbox/README.md | Write the environment file, readable only by the service user. It holds the devbox's tailnet address and domain, and the AWS key for the certificate challenge record. | approved |
| DBX-C42 | infra/devbox/README.md | Create the IAM policy from route53-acme-policy.json, attach it to the key, and enable the unit. | approved |
| DBX-C43 | infra/devbox/README.md | ## DNS | approved |
| DBX-C44 | infra/devbox/README.md | Add one A record, by hand, once: *.devbox.example.com pointing at this machine's tailnet IPv4 address. | approved |
| DBX-C45 | infra/devbox/README.md | ## Check that it works | approved |
| DBX-C46 | infra/devbox/README.md | As an ordinary user, then again as an agent account, run a dev server on 127.0.0.1, publish it, open the link from another device on the tailnet, and see an edit appear through live reload. | approved |
| DBX-C47 | infra/devbox/README.md | Publish a folder and see it with its _headers file applied. | approved |
| DBX-C48 | infra/devbox/README.md | Try to repoint or remove the other account's link. Both must be refused, and carlos devbox list must show both links with their owners. | approved |
| DBX-C49 | infra/devbox/README.md | Check that no certificate order was placed for any name the wildcard does not cover, and that nothing listens on any address except the tailnet one. | approved |
| DBX-C50 | infra/devbox/README.md | A dev server that checks the Host header needs the devbox domain added once per project. In Vite that is server.allowedHosts, and in Rails it is config.hosts. | approved |
| DBX-C51 | infra/devbox/README.md | Live reload must connect on port 443. In Vite, set hmr.clientPort to 443. | approved |
| DBX-C52 | infra/devbox/README.md | Loopback ports are shared by every account on this machine. The owner of a link controls where its name points, but not who is listening on that port. | approved |

## Docs: docs/site/cli.md and the runbook's sandbox note (added after the final review)

| id | file | text | status |
|---|---|---|---|
| DBX-C55 | docs/site/cli.md | Publish a dev server or a folder as an HTTPS link on a shared devbox, for people on eg a tailnet. A live link follows your dev server on 127.0.0.1, so edits show up as you save. A folder link serves a copy of the folder, and sharing it again replaces the copy. | approved |
| DBX-C56 | docs/site/cli.md | If you work through an AI agent, run both the dev server and carlos devbox share outside the agent's sandbox. A dev server started inside the sandbox listens where the devbox cannot reach it, and the sandbox also stops the command from reaching the devbox service. | approved |
| DBX-C57 | infra/devbox/README.md | If you work through an AI agent, run both the dev server and carlos devbox share outside the agent's sandbox. A dev server started inside the sandbox listens where the devbox cannot reach it, and the sandbox also stops the command from reaching the devbox service. | approved |
