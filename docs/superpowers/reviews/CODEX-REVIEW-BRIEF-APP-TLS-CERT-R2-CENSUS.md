# Census verdict: app-tls-cert, round 2 of 3

Repo carlos/platform, branch `app-tls-cert`, commit named in your prompt; the
diff is against its merge base with `origin/main`. This is the ordinary
approval AGENTS.md ("The census: the reviewer decides") asks for before one of
our own branches merges. We wrote this code, nothing is deployed, and the
question for each unit is whether to approve it, with a fix where the answer
is no.

You are an independent reviewer (the author is a Claude model). Read the card,
`docs/superpowers/notes/census-proposal-app-tls-cert.md`, then the code each
unit names. Authorities: AGENTS.md and the spec
`docs/superpowers/specs/2026-12-22-app-tls-cert-design.md`, whose approach Paul
ruled on (2026-12-22, #2082): the app gets its own hostname's certificate and
key, on an operator's grant as well as its own declaration.

Round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-APP-TLS-CERT-R1.md`) reviewed
function and withheld every census verdict. First say, one line each, whether
its three P2s are resolved. Then:

Approve a unit unless the change lets root open, run, query or follow anything
it did not before from a path or input a tenant, an app or a box agent can
create, write or name; weakens a check, refusal, validation, argument or
environment root relies on; has a disposition wrong for the unit's reads; or
the diff cannot settle it.

## Which process runs what (the author's account; check it)

- Root: tmpfiles' `d /etc/carlos/tls 0750 root carlos`; `caps.Converge` in the
  adopt pass, which calls `makeTLSDir`; systemd, which binds
  `/etc/carlos/tls/%i` read-only into the granted route's own unit.
- uid carlos, in carlos-edge.service: all of `internal/host/apptls.go` and
  `internal/domains/certusable.go`.
- Root opens no certificate.

## What to confirm

1. `makeTLSDir` acts only on `/etc/carlos/tls/<host>`: the checks on the parent
   and the entry hold, given who owns the parent.
2. `RenderService` adds only constant lines, and only when the capability is
   declared and granted; every other route's drop-in is unchanged.
3. The folder's readers are the ones the spec's table names: compare the
   permissions with the `User=`, `Group=` and hiding lines of the units in
   `internal/host/units`.
4. `domains.ExactHostCert` returns only an entry whose certificate names
   exactly the host.
5. The record-write layer `internal/provision/app_tls_cert_census_test.go`
   re-pins three units and adds no record write.

## Output

A table: each unit and each re-pinned envelope, APPROVE or REJECT, the lines
read, and the reason. Then any findings, P1 (blocks merge), P2 (fix, no new
round) or P3, each with file:line and a concrete fix. Then one line: CENSUS
APPROVED or CENSUS REJECTED. If you cannot decide a unit, say so rather than
approve it.

Do not edit files, spawn agents, or run the full suite.
