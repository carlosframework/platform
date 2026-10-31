# Devbox mode: named HTTPS links on a shared workstation

Status: design, 2026-10-30. Discussion: amadan #474 (the first devbox's host
and domain are recorded there; this document uses neutral names).

## 1. Why

Several people and their agents build features on one shared Linux
workstation on the tailnet (the "devbox"). Each feature lives in its own git
worktree and runs a live dev server on a loopback port. Before pushing, the
author opens it in a browser over HTTPS to check the work, and sometimes
sends the link to a colleague on the tailnet.

Today the only way to get an HTTPS link is `tailscale serve`. That breaks down
in four ways:

- Tailscale allows one operator user per machine. Nobody else can publish a
  link without `sudo`, and the machine rules forbid agents from using `sudo`.
- Every link is the machine's one `ts.net` name on a different port, so every
  link shares one cookie jar. Signing in to one app's admin on one link signs
  you out of the others.
- A port number says nothing about which feature is behind it.
- There is no way to share a static mockup without creating a site in
  production.

## 2. What it is

The devbox runs the platform edge as a service. Anyone with an account on the
machine can publish a link at `https://<name>.devbox.example.com` (no port),
reachable only from the tailnet, in one of two forms:

1. **A live link**: `<name>` proxies to the publisher's dev server on
   `127.0.0.1:<port>`. Live reload works, because the edge already passes
   WebSocket upgrades through.
2. **A folder link**: `<name>` serves a static folder (mockups, decks,
   prototypes), with no app and nothing in production.

## 3. Goals, non-goals, anti-goals

Goals:

- One command publishes a link, run by the user or their agent, with no
  `sudo` and no help from anyone.
- Each link is its own hostname, so cookies and sign-ins don't collide.
- A link is owned by the account that published it. Nobody else can take
  over, repoint or remove it.
- Links last until their owner removes them.
- A list shows every link, its owner, its age and whether it's answering.

Non-goals:

- Public sharing. Anything wider is deployed to the hosted platform as
  usual, or uses an app's own tunnel.
- Running deployed apps, instances, hibernation or anything else from the
  box layer (`carlos agent`, instance-control, system apply).
- Password gates. Being on the tailnet is the gate.
- Automatic expiry (not in the first cut).

Anti-goals (a failure even if it works):

- Anything running as root after the one-time install, or any step that
  needs `sudo` for day-to-day use.
- Listening on anything but the devbox's private (tailnet) address. Never
  `0.0.0.0`, never the office LAN.
- Failed certificate orders against Let's Encrypt for names the box can
  never validate (the box isn't publicly reachable).
- One user able to repoint or remove another user's link.
- A live link serving stale content from the edge's response cache.

## 4. Decided

Paul's rulings in conversation, 2026-10-30. They are fixed for this design:

- **URLs carry no port.** The edge listens on 443 on the devbox's tailnet
  address. A one-time root install that grants the bind capability is
  acceptable; nothing runs as root after it.
- **Names come from a wildcard DNS name we own**, `*.<devbox>.dev.<platform
  domain>`, pointing at the devbox's tailnet address. Not Tailscale Services
  (each service needs admin approval, publishing still goes through the one
  Tailscale operator, and every service name lands in public certificate
  transparency logs). Discussion #474 has the reasoning.
- **Audience is the tailnet only**: mostly authors checking their own work,
  sometimes a colleague.
- **Both live dev servers and static folders are in scope.**
- **This is a platform feature**, built on the existing edge, not a script on
  one box.

## 5. Shape

### 5.1 The devbox service

One systemd system unit runs `carlos devbox serve` as a dedicated
unprivileged service user, with `AmbientCapabilities=CAP_NET_BIND_SERVICE`
(the same pattern as `internal/host/units/carlos-edge.service:28-33`). The
process holds two things:

- **The edge**, from `edge.Run`'s building blocks, listening on
  `<tailnet-ip>:443` only. Its data directory is the service user's, not
  `/data` (`CARLOS_DATA_DIR`, and `CARLOS_OPT_DIR` if static serving needs
  it).
- **The registrar** (§5.3), which owns the route registry. The registry file
  is private to the service user.

Installing the unit, creating the service user and placing the DNS
credential are the only root steps. A person with root does them once, from
a runbook. Agents never run them.

### 5.2 Certificates: wildcard only

The edge already obtains wildcard certificates by DNS-01
(`internal/edge/wildcard.go`, enabled by `CARLOS_WILDCARD_DOMAINS`, Route53
via `CARLOS_DNS_PROVIDER=route53`, `internal/edge/route53dns.go`). What it
can't do today is run with **only** the wildcard. Outside `--dev`, `edge.Run`
always binds `:80` and always falls through to autocert's per-host issuance
for any name the wildcard doesn't cover, including every name before the
wildcard first arrives (`wildcard.go:929-942`, `edge.go:4019-4140`).

Devbox mode needs a wildcard-only setting:

- no `:80` listener;
- no per-host autocert path. A name the wildcard doesn't cover, or a
  handshake before the wildcard exists, fails the TLS handshake instead of
  placing an order.

The DNS credential covers only the devbox's challenge record. An IAM policy
allows `route53:ChangeResourceRecordSets` on the one hosted zone, limited by
`route53:ChangeResourceRecordSetsNormalizedRecordNames` to
`_acme-challenge.<devbox>.dev.<platform domain>` and by record type to TXT. It
also allows the read calls `wildcard.go` makes: `ListHostedZonesByName` and
`GetChange`. The devbox isn't a cloud instance, so the credential is a static
key in the unit's environment file, readable only by the service user.

DNS is one record, made once by hand: `*.<devbox>.dev.<platform domain>`, an
A record to the devbox's tailnet IPv4 address.

### 5.3 The registrar: who may publish what

The registrar listens on a Unix socket that any local account can connect
to. It identifies each caller by `SO_PEERCRED` uid, reusing the pattern in
`internal/instancectl/peer_linux.go` (`peerCred` plus a vetting listener),
and acts on that uid alone. Nothing the client sends can claim another
identity.

- **Ownership.** The registrar keeps an owner record for each name, holding
  the uid and username, kept beside the registry rather than in it. Only the
  owner can repoint or remove a name. A name that is free goes to whoever
  publishes it first.
- **Names** are one DNS label (`[a-z0-9-]`, 1-63 characters, no leading or
  trailing hyphen), because the wildcard covers exactly one label.
- **Routes** are written into the edge's registry with the existing writers
  (the path `carlos add` takes to `UpsertUnlessRootfs`). The edge's
  two-second fingerprint watcher picks them up, so there's no new reload
  path.
- **Agent accounts** (separate Unix users that run agents) are users like any
  other. Their links belong to them.

### 5.4 Live links

A live link is an `Addr` route to `127.0.0.1:<port>`. The registrar refuses
any address that isn't loopback. This already works in the edge today:
`carlos add --kind service --addr 127.0.0.1:<port> <host>` gives a served
route (`fleetforward.go:144-165`, `edge.go:961-990`), and WebSocket upgrades
and `Host` pass through (`edge.go:2103-2140`).

What must change for devbox routes:

- **No shared response cache.** Live content must never be cached
  (`edge.go:2216`).
- **No rate limiting or edgeguard blocking** that a single developer
  reloading hard could trip.

The `Host` header reaching the dev server is the link's own name. Dev
servers with a host allowlist (Vite's `server.allowedHosts`, Rails'
`config.hosts`) need the devbox domain added once per project. Live reload
clients must connect on 443 (Vite: `hmr.clientPort`). This goes in the user
docs.

Loopback ports are shared by every account on the machine, so a name's owner
controls where the name points but not who is listening on that port. That's
acceptable on a machine whose users trust each other. The docs say so.

### 5.5 Folder links

The service user can't read users' home directories, which are mode 0700 on
the devbox. So the client reads the folder, as the user, and streams it to
the registrar as an archive. The registrar stores a snapshot in the service
user's own space and serves it. Re-running the command replaces the
snapshot. **My call:** a snapshot, not a live view of the folder. An optional
watch mode that re-sends on change is the builder's call, and can be cut.

There are two ways to serve the snapshot. The builder picks after reading
the code:

- **(a) Reuse the release pipeline.** Write the snapshot as a static release
  into a `release.DirStore` (`CARLOS_DEPLOYMENT_DIR`), signed by a key only
  the service holds, and serve it through `staticSite`. This gets
  `_headers`, `_redirects` and the existing file serving unchanged. The
  catch: setting a static store also turns on the geo mirror, cert mirror,
  home map, the door and cert warm (`edge.go:3895-4069`). Each must be
  provably inert or off in devbox mode.
- **(b) A local-directory static source**: a route that serves a directory
  the registrar owns, reusing `staticSite`'s file serving and `_headers`
  parsing but not its store, signing or extraction.

Prefer (a) if turning off the side effects is one clean switch, and (b)
otherwise. Either way, folder links keep `_headers` behaviour, so a mockup
behaves as it would once deployed.

A size cap per snapshot (my call: 200 MB) and a total cap for the spool
protect the machine's disk.

### 5.6 The command

`carlos devbox` gets these verbs. The names are provisional and the copy
goes through copy review in the plan.

- `share <name> --port <n>` publishes a live link.
- `share <name> --dir <path>` publishes a folder link.
- `unshare <name>` removes the caller's own link.
- `list` shows every link: name, owner, kind, target, age, and whether a
  live link's port is answering (a TCP connect at list time; nothing polls
  in the background).
- `serve` is what the unit runs. Nobody types it by hand.

`<name>` defaults to the current git branch, folded into a valid label
(**my call**). Output is the full `https://` URL on its own line, so an
agent can hand it over as is.

### 5.7 Agent sandboxes

On the first devbox, Claude Code's command sandbox runs each command in its
own network namespace and refuses to create Unix sockets. Checked on
2026-10-30: from inside the sandbox, a connection to a host loopback port
failed, and creating an `AF_UNIX` socket returned EPERM. So:

- a dev server started inside the sandbox listens on the sandbox's own
  loopback, which the edge can't see;
- `carlos devbox share` can't reach the registrar socket from inside the
  sandbox.

That's already true of today's `tailscale serve` flow. Agents start dev
servers and publish links as unsandboxed commands. The design keeps that and
doesn't try to tunnel through the sandbox. The user docs and the
`share` error say so: on a connection refused from inside a sandbox, name the
sandbox as the likely cause.

## 6. Boundaries and budgets

- **Provider boundary.** Nothing here is Tailscale-specific in code: the edge
  binds a configured private address. DNS-01 uses the existing provider
  interface (`internal/edge/dns.go`). AWS appears only as the Route53 DNS
  provider for the first devbox.
- **Request budget.** No S3 requests. Folder snapshots are local
  (`DirStore` or a directory). Route53 calls happen only at certificate
  issuance and renewal: a few calls every 60 or so days.
- **Census.** The devbox unit runs no root code after install, and adds no
  readers of production storage.

## 7. Outside this repo

- After the first devbox is live, the app repos that document
  `tailscale serve` review links switch their docs and review-link skills to
  `carlos devbox share`. Their per-person shared admin token workaround
  becomes optional, since each link has its own cookies.
- The stopgap port block on the first devbox (#474) is removed once devbox
  links work.

## 8. Left to the builder

- Option (a) or (b) in §5.5, by the rule given there.
- How the registrar and edge share a process, and the owner store's format.
- The wire protocol on the registrar socket (HTTP over the Unix socket, like
  instance-control, is the obvious fit).
- How `list` shows a link whose owner's account is gone.
- The runbook for the one-time install, written alongside the unit.

## 9. Done when

On the first devbox, an unprivileged user, and separately an agent account,
can each:

1. run a dev server on `127.0.0.1:<port>`, publish it, open
   `https://<name>.<devbox>…` from another tailnet device, and see an edit
   appear through live reload;
2. publish a folder and see it with its `_headers` applied;
3. fail to repoint or remove the other's link;

and `list` shows both links with their owners. No order is ever placed for a
name the wildcard doesn't cover, and nothing listens on any address but the
tailnet one.
