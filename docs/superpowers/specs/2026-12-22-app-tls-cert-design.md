# An app's own TLS certificate, for the raw ports it is granted

Discussion #2082. Approach chosen by Paul, 2026-12-22: the edge keeps the
app's certificate and key up to date in a folder only that app can read.

## The problem

A route granted `port:<n>` gets that port straight from systemd. The edge
terminates TLS for HTTP only, so an app that speaks IMAP on 993 or SMTP on
465 has to do its own TLS, and it has no certificate: the edge holds the one
for its hostname, in a cache the app cannot read. The app cannot get one
itself either, because the edge answers every ACME challenge for the name.

First user: keymail's `mailhost` (IMAP 993, SMTP 465). It is merged and
switched off, waiting for this. It switches on when this is on the flagship.

## What an app sees

A release declares `"tls_cert": true`. An operator grants `tls-cert` to the
route on its box. The app's unit then has one more environment variable,
`CARLOS_TLS_FILE`, naming a file with the private key and then the
certificate chain, in PEM.

- One file, replaced by rename: one read always gets a matching pair. An app
  should read it once and parse both from those bytes. Software that takes
  two paths can be given this one twice, but it opens the file twice, and a
  renewal between the two gives a pair that does not match; loading again
  fixes it.
- The app reads it again to pick up a renewal. No restart is involved.
- The file may not exist yet when the app starts: on a first grant the edge
  may still be ordering the certificate. The app must wait for it.

## Who does what

| Step | By | Where |
|---|---|---|
| Make `/etc/carlos/tls`, `0750 root:carlos` | root | tmpfiles, on bootstrap and every system update |
| Make `/etc/carlos/tls/<host>`, `0755 carlos` | root | `caps.Converge`, when the route declares and holds the grant |
| Bind it read-only into the app's unit | root | the capability drop-in, `BindReadOnlyPaths=/etc/carlos/tls/%i:/opt/carlos/tls` |
| Write `tls.pem`, `0444`, and renew it | the agent | `internal/host/apptls.go`, every 30 s |
| Delete it when the grant or the route goes | the agent | same loop |

Root never opens a certificate. The agent, which already holds every
certificate, cannot choose what root binds: it cannot create, replace or
link an entry in `/etc/carlos/tls`.

The folder is under `/etc/carlos` because every unit template that runs a
tenant as uid `carlos` already hides that tree. `/var/lib` is visible to
them. A `carlos-app@` tenant runs as its own uid and is stopped by `0750`.
The inference gateway is in group `carlos`; its units already see an empty
`/etc/carlos`.

What runs as the agent itself, in its namespace, can read and write every
folder: flat exec-backed instances and their sidecars. They can already read
and write `/data/acme`, so this gives them nothing new. A nested instance runs
in its own unit, which hides `/etc/carlos`.

The mount point is inside the `/opt/carlos` tmpfs the app template already
has. Binding the folder and not the file is what lets a rename show inside
the unit; checked with systemd 257.

## What is handed out

Only an entry of the edge's cache that is named exactly the route's host,
serves right now, and whose certificate names that host and nothing else.
Never a wildcard: its key is every sibling's key too. Never an imported
certificate, whose names the account chose. So a host that only a wildcard
covers gets nothing, and the agent says so once in its log.

An unusable or missing cache entry leaves the last published file alone. An
unreadable registry or grants column changes nothing in either direction.

The agent goes by the grant alone. A release that stops declaring `tls_cert`
loses the bind when the box adopts it, but the file stays in its folder, read by nobody,
until the grant is revoked.

A write cut short by a crash leaves a `0700` stage that only the agent can
open. The loop removes it once it is an hour old.

## The cost

A compromised app can leak the private key of its own hostname. Until that
certificate expires, whoever has it can impersonate the hostname, HTTPS
included. That is why it takes an operator's grant and is not self-service.

## Rolling out and back

Update every box before a release declares `tls_cert`: an older build refuses
a manifest with a capability it does not know. Revoke the grant before rolling
a box back past this build. The older one cannot read a caps column that holds
`tls-cert`, so it would neither renew nor remove the file.

## Not done

- Aliases. The certificate is for the route's own host.
- Exec-backed and isolated instances. Grants need a unit-backed route.
- Terminating TLS at the edge for raw ports. It would keep the key out of
  the app, and Paul chose against it here.
