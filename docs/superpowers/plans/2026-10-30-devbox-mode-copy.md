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

DBX-C2 and DBX-C4 are superseded by DBX-C94 and DBX-C113, respectively.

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

DBX-C13 is superseded by DBX-C109.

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

DBX-C26 is superseded by DBX-C97.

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

## macOS (#488): serve's environment file, the launchd socket and the runbook's macOS section

Drafted 2026-10-31 for docs/superpowers/plans/2026-10-31-devbox-macos.md.
`carlos devbox serve` prints these when it stops. The runbook rows are one
sentence or heading each; commands, paths and the plist sit in code blocks
under them and are not copy.

More placeholders: `<env file>` the environment file's path as given to
`--env-file`; `<line>` a line number in that file; `<key>` a variable's
name, such as `CARLOS_DATA_DIR`; `<socket name>` the name of a socket in the
plist's `Sockets` entry, such as `Listeners`; `<count>` a number;
`<address>` an IP address and port, such as `100.64.0.10:443`.

| id | file | text | status |
|---|---|---|---|
| DBX-C58 | devbox_cli.go | usage: carlos devbox serve [--env-file <env file>] | approved |
| DBX-C59 | devbox_cli.go | serve runs the devbox service. its systemd unit or launchd daemon starts it, and nobody else needs to | approved |
| DBX-C60 | devbox_cli.go | a file of KEY=VALUE lines to read before serving. blank lines and lines starting with # are skipped, and values are taken as written, with no quotes. a setting in the file replaces one already in the environment. the file must belong to this account, and only this account may read or change it | approved |
| DBX-C61 | devbox_cli.go | could not read the environment file <env file>. check that it exists and that this account can read it | approved |
| DBX-C62 | devbox_cli.go | other accounts can read or change the environment file <env file>. make it private with: chmod 600 <env file> | approved |
| DBX-C63 | devbox_cli.go | the environment file <env file> belongs to another account. it must belong to the account the service runs as | approved |
| DBX-C64 | devbox_cli.go | line <line> of <env file> is not KEY=VALUE, where KEY is letters, digits and underscores and does not start with a digit. each line must be a setting, a comment starting with #, or blank | approved |
| DBX-C65 | devbox_cli.go | <key> is set twice in <env file>, on lines <line> and <line>. keep one | approved |
| DBX-C66 | devbox_cli.go | CARLOS_DEVBOX_LAUNCHD_SOCKET is set, but launchd did not start this process, so there is no socket to take. start the service with launchctl, or unset CARLOS_DEVBOX_LAUNCHD_SOCKET to run it by hand | approved |
| DBX-C67 | devbox_cli.go | launchd has no socket called <socket name> for this service. the Sockets entry in the plist and CARLOS_DEVBOX_LAUNCHD_SOCKET must use the same name | approved |
| DBX-C68 | devbox_cli.go | launchd handed over <count> sockets called <socket name>, and the service serves on exactly one. set SockFamily to IPv4 in the plist | approved |
| DBX-C69 | devbox_cli.go | CARLOS_DEVBOX_LAUNCHD_SOCKET is set, but only macOS hands over sockets this way. unset it, and the service binds CARLOS_DEVBOX_LISTEN itself | approved |
| DBX-C70 | devbox_cli.go | launchd's socket listens on every interface, <address>. set SockNodeName in the plist to the tailnet address in CARLOS_DEVBOX_LISTEN | approved |
| DBX-C71 | devbox_cli.go | launchd's socket listens on <address>, but CARLOS_DEVBOX_LISTEN is <address>. make SockNodeName and SockServiceName in the plist match it | approved |
| DBX-C72 | infra/devbox/README.md | ## Install on macOS, once, as root | approved |
| DBX-C73 | infra/devbox/README.md | On a Mac, launchd binds port 443 on the tailnet address as root and hands the open socket to the service. | approved |
| DBX-C74 | infra/devbox/README.md | The service runs as its own user, so no carlos process runs as root. | approved |
| DBX-C75 | infra/devbox/README.md | Follow these steps instead of the Linux ones above. | approved |
| DBX-C76 | infra/devbox/README.md | Create the service user and its group, both called _carlos-devbox. | approved |
| DBX-C77 | infra/devbox/README.md | It is a hidden account with no login and no home folder. | approved |
| DBX-C78 | infra/devbox/README.md | Give both the same ID, a number below 500 that no user or group has yet. | approved |
| DBX-C79 | infra/devbox/README.md | The commands below use 451. | approved |
| DBX-C80 | infra/devbox/README.md | Create the service's folders: one for its data, private to the service user, and one for the registrar socket, which every account can reach. | approved |
| DBX-C81 | infra/devbox/README.md | Create the log file as well, owned by the service user. | approved |
| DBX-C82 | infra/devbox/README.md | Write the environment file, private to the service user. | approved |
| DBX-C83 | infra/devbox/README.md | It holds this Mac's tailnet address, the devbox domain, the data folder and the AWS key for the certificate challenge record. | approved |
| DBX-C84 | infra/devbox/README.md | The service reads this file itself, because every account can read a plist. | approved |
| DBX-C85 | infra/devbox/README.md | Install the carlos binary and the plist. | approved |
| DBX-C86 | infra/devbox/README.md | In the plist, replace 100.64.0.10 with this Mac's tailnet address, the same one as in CARLOS_DEVBOX_LISTEN. | approved |
| DBX-C87 | infra/devbox/README.md | The service refuses to start if launchd hands it a socket on any other address. | approved |
| DBX-C88 | infra/devbox/README.md | Create the IAM user, key and policy as in the Linux steps above, then load the service. | approved |
| DBX-C89 | infra/devbox/README.md | If the tailnet is not up when launchd loads the service, launchd cannot bind the address. | approved |
| DBX-C90 | infra/devbox/README.md | Once the tailnet is up, start the service again. | approved |
| DBX-C91 | infra/devbox/README.md | Then add the DNS record and run the checks below. | approved |
| DBX-C92 | infra/devbox/README.md | On a Mac, use lsof instead of ss to see what is listening, and read the log file instead of journalctl. | approved |
| DBX-C93 | devbox_cli.go | the environment file <env file> has an access control list, which can let other accounts read or change it. remove it with: chmod -N <env file> | approved |

## Identity and private targets (#486 A): socket links, --allow, list access, the private page and the runbook section

Drafted 2026-11-01 for docs/superpowers/plans/2026-11-01-devbox-identity.md and
approved by Paul 2026-11-02, unedited. More placeholders: `<sockets dir>` the
shared sockets folder, /run/carlos-devbox/sockets; `<user>` the devbox service
account, usually carlos-devbox; `<login>` one tailnet login, such as
alice@github; `<logins>` a comma-separated list of them.

| id | file | text | status |
|---|---|---|---|
| DBX-C94 | devbox_cli.go | usage: carlos devbox share [--port <port>, --socket <path> or --dir <path>] [--allow <logins>] [<name>] | approved |
| DBX-C95 | devbox_cli.go | a Unix socket your tool listens on, inside <sockets dir>. share makes it private to you and the devbox service. if your tool restarts and makes a new socket, share again | approved |
| DBX-C96 | devbox_cli.go | tailnet logins that may open the link, separated by commas, such as alice@github. anyone else sees a page saying the link is private. without --allow, everyone on the tailnet can open it. sharing again replaces the list | approved |
| DBX-C97 | devbox_cli.go | give one of --port for a dev server, --socket for a socket or --dir for a folder | approved |
| DBX-C98 | devbox_cli.go | <path> is not directly inside <sockets dir>. have your tool create its socket there, then share it | approved |
| DBX-C99 | devbox_cli.go | <path> is not a socket. give the path of the Unix socket your tool listens on | approved |
| DBX-C100 | devbox_cli.go | <path> belongs to another account. you can only share a socket you created | approved |
| DBX-C101 | devbox_cli.go | nothing is answering on <path>. start your tool, then share again | approved |
| DBX-C102 | devbox_cli.go | could not let the devbox service open <path>. check that the socket is yours, or tell whoever runs this devbox | approved |
| DBX-C103 | devbox_cli.go | this machine has no devbox service user called <user>. tell whoever runs this devbox | approved |
| DBX-C104 | devbox_cli.go | --socket works on Linux devboxes only for now. on this devbox, use --port | approved |
| DBX-C105 | devbox_cli.go | --allow works on Linux devboxes only for now. on this devbox, every link is open to the tailnet | approved |
| DBX-C106 | devbox_cli.go | <login> is not a tailnet login. give logins such as alice@github, separated by commas, with no spaces | approved |
| DBX-C107 | internal/edge/devboxfront.go | This link is private | approved |
| DBX-C108 | internal/edge/devboxfront.go | Only the people it was shared with can open it, from their own devices on the tailnet. | approved |
| DBX-C109 | devbox_cli.go | name owner kind target access age state | approved |
| DBX-C110 | devbox_cli.go | socket | approved |
| DBX-C111 | devbox_cli.go | private | approved |
| DBX-C112 | devbox_cli.go | tailnet | approved |
| DBX-C113 | devbox_cli.go | usage: carlos devbox list [--allowed] | approved |
| DBX-C114 | devbox_cli.go | also show who can open your private links | approved |
| DBX-C115 | devbox_cli.go | private: <logins> | approved |
| DBX-C116 | infra/devbox/README.md | ## Visitor identity and private links | approved |
| DBX-C117 | infra/devbox/README.md | The service tells each link's upstream who is visiting, in the Carlos-Visitor-Login, Carlos-Visitor-Name and Carlos-Visitor-Node headers. It removes any a visitor sends, so a tool behind a link can trust them. | approved |
| DBX-C118 | infra/devbox/README.md | Tailscale names a device's owner, not the person using it. So a visit from this machine, or from any node listed in CARLOS_DEVBOX_SHARED_NODES, carries no identity, and a link shared with --allow refuses it. | approved |
| DBX-C119 | infra/devbox/README.md | Add every other shared machine, such as another devbox, to CARLOS_DEVBOX_SHARED_NODES in the environment file, as machine names separated by commas. | approved |
| DBX-C120 | infra/devbox/README.md | The service user asks tailscaled who each visitor is. If it cannot, every visitor is anonymous, and links shared with --allow refuse everyone. | approved |
| DBX-C121 | infra/devbox/README.md | The service creates /run/carlos-devbox/sockets when it starts. Any account can create a socket there, but nobody can list the folder, and only a socket's owner can remove it. | approved |
| DBX-C122 | infra/devbox/README.md | Share a socket link and open it from another device. Check that another account on this machine cannot connect to the socket. | approved |
| DBX-C123 | infra/devbox/README.md | Share a link with --allow and your own login. Check that it opens from your own device and shows the private page from a browser on this machine. | approved |
