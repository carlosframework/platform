# Review brief: branch alias-publish-precert-1293 (#1293 follow-up), round 2 of 3

Repo carlos/platform, branch `alias-publish-precert-1293`, commit named in the prompt.
Under review: the diff `origin/main...HEAD`.
Authorities on main: `internal/host/edgesfile.go` (the edges-file writer,
its alias publication bounds), `internal/edge/homemap.go` and
`internal/edgesfile/edgesfile.go` (readers and the dns_pointing mark),
`internal/edge/certwarm.go` (the HTTP-01 warm set), `internal/edge/precert.go`
(merged 042e1af: DNS-01 pre-issue, reviewed by you in
`docs/superpowers/reviews/precert-dns01-1293/`), AGENTS.md ("Stopping
rules", "The census").

## The problem

Tito staging rehearsal of 042e1af: a fleet app's custom domain had its
pre-issued certificate on every edge, but non-hub edges answered 503
"Almost ready" for 5 to 7 minutes after the DNS switch. The home box
publishes an alias to control/edges/ only once its DNS sweep stamps it
"pointing" (the #287 bound: attach needs no DNS proof, so publishing
every alias would let a tenant make the shared issuer order for an
unbounded set of names). Until then other edges cannot relay the name.

## The change

The writer also publishes an alias that is not pointing when
`edge.DNS01Scope` (CARLOS_DNS01_ZONES + CARLOS_DNS01_ACCOUNTS, the same
operator rule the pre-issuer uses, now one exported type) allows the
alias's account and name AND the alias row's cert_expires_at is in the
future. It is marked dns_pointing false (explicitly, even where no apps
domain would normally leave the mark off), so readers relay it and the
cert warm excludes it.

## Fixed: do not re-argue

- The pre-issue design and its R1/R2 rulings (operator zones AND accounts).
- The console's CNAME advice stays; no console change.

## What to check

1. Does a remote edge actually relay the name end to end before DNS
   points (home map, backhaul, the home box's own serving of the alias,
   fleet apps behind a hub), and serve the pre-issued certificate?
2. Can the published-not-pointing alias make the issuer place any ACME
   order (warm set, HostPolicy via deploymentHost, autocert renewal
   timers, tls-alpn) or otherwise widen #287's amplification envelope?
3. Interactions: alias collisions with routes on other boxes, aliases
   of withheld/refused primaries, the asset cache, regional names,
   steering, the domains-door state, failure records, cert sweep,
   the edges-file write trigger (cert_expires_at is not in the
   fingerprint: is the timer enough?).
4. The cert_expires_at stamp: can it be current for a name whose
   certificate does NOT cover it, or be stale and keep a name published
   after its certificate is gone? Consequence if so.
5. Tests prove the behaviour (writer and reader)?
6. Census: card `docs/superpowers/notes/census-proposal-alias-publish-precert-1293.md`.
   Units `internal/edge/edge.go` `RunWithActivatorReady` and
   `internal/host/edgesfile.go` `edgesFileWriteClaims` (root: the box
   agent), envelopes `internal/edge`, `internal/host`. Verdict per
   AGENTS.md step 4.

## Round 2

Earlier rounds: R1 by Astra (`CODEX-FINDINGS-R1.md`, NOT READY: one P1,
one P2; census items APPROVE). The fixes:

- R1 P1 (published alias enables handshake-driven orders): the home map
  folds a `nonAlias` class and exposes `AliasNotPointing(host)` (published
  only as alias entries, none pointing: since before this branch an alias
  was only ever published pointing, this is exactly the pre-issued shape).
  `issuerHostPolicyAt` refuses with `errAliasNotPointing` when the name is
  not this box's own (`!e.Allowed`) and `AliasNotPointing`. autocert
  therefore never orders for it (RSA-only hellos, cache misses) and never
  loads it, so never arms a renewal timer; the mirror fallback serves the
  cached cert. Custom routes with dns_pointing false and pointing aliases
  are unaffected. `TestIssuerRefusesOrdersForAnAliasNotPointingYet`.
- R1 P2 (stamp is not readiness): the writer no longer reads
  cert_expires_at; it calls `domains.UsablePerHostCert(acmeDir, alias,
  now)` (Lstat regular file under 64 KiB, key pair parses, leaf names the
  host, inside validity), read every pass, so removal unpublishes on the
  next pass. Tests: wrong name, cert-only, expired, symlink, missing,
  removal, non-host names. Wildcard files are never consulted.

The census changed: new root-read unit `internal/domains/certusable.go`
`UsablePerHostCert` (the agent reads the edge cache file for an
operator-scoped alias), plus `edgesFileWriteClaims` and envelopes
`internal/domains`, `internal/edge`, `internal/host`. Re-check them.

First give one line per R1 finding: resolved, partly, or not. Then only
new findings.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line).

## Output

Findings ranked P1, P2, P3 with evidence, failure scenario, fix and fault
family. Then census verdicts (each unit and envelope, APPROVE or REJECT,
lines read). End with exactly one verdict: READY, READY AFTER FIXES, or
NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents.
Do not run full suites.
