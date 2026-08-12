# Fleet API Surface: the deployment bucket behind the edge (issue #73)

**Date:** 2026-08-11
**Status:** All six implementation tasks built on branch `worktree-fleet-api`
(edge store door, `internal/fleetapi` client, host env-driven store
selection + F6 retention skip, this doc + BYO page + region-pi.md +
region-remote-host module updates) — pending merge to `main` and the edge
roll; designed autonomously in the unattended fleets session, Paul
pre-approved the direction in issue #73 (2026-08-07: "don't paper over it
with a bucket policy — abstract the bucket behind the carlos API").
**Depends on:** customer fleets v1+v2 (merged, main 00c3344); the tunnel
dynamic-auth table (edge/tunnel.go).
**Closes:** #73. **Unblocks:** untrusted-customer fleets, the Amadan
cross-account fleet, the Eleven→Carloku flip without platform-bucket creds.

## The problem (from the #73 inventory, verified at 00c3344)

A fleet box holds AWS credentials with RW on the PLATFORM's deployment
bucket. Every consumer flows through `release.Store` handles built in
exactly three places on the box: `openDeployStore` (agent.go, 10 call
sites), and `release.NewS3Store` in statusLoop + metricsLoop (status-bucket
resolution). What those handles actually touch, complete inventory:

- **Reads**: `control/serial` (every 2s); `apps/<sqid>/<app>/…` channel
  pointers, production flags, release manifests + artifacts, restart-gen,
  instance records, config bundles + environments + config-gen, trash
  markers; `accounts/` list + records; `bootstrap/carlos` has NO in-repo
  fetch path today (pinfra pushes over SSM — a customer box has no update
  path at all).
- **Writes (CAS)**: heartbeats/metrics/alerts under the
  `fleets/<name>/…` prefix rebase; fleet bindings at
  `fleets/<name>/bindings/<host>.json` (unprefixed handle, same keyspace).
- **Deletes**: metrics 48h prune under own prefix; `retentionLoop` would
  delete RELEASE artifacts platform-wide — armed on any box with the
  pubkey, which is exactly the tamper surface to close.
- **Not on fleet boxes** (verified gates): status-lease election
  (`shouldSkipPublisherElection`), `ReconcileFleetBindings`, domainsLoop
  (no `PLATFORM_APPS_DOMAIN`). Instance leases + litestream live entirely
  in the customer's own hibernate bucket — untouched by this spec.

## Design: `release.Store` over HTTPS, ACL'd server-side

One new mechanism, not N endpoints: an edge-hosted **store door** that
speaks the five `release.Store` operations over plain HTTPS, authenticated
per-request by the credential the box already holds (its fleet token), with
a server-side ACL derived from the fleet's identity. The box swaps its S3
store handle for an HTTP one; every loop — adoption, fast-converge,
reconcile, config, status, metrics, bindings — runs unchanged.

### Decisions

| # | Decision | Why |
|---|---|---|
| F1 | **Transport is the edge's reserved tunnel hostname**, new paths beside `/register`: `GET/PUT/DELETE /store/o/<key>`, `GET /store/list?prefix=`, `GET /store/dirs?prefix=`. Same headers as the tunnel dial: `Authorization: Bearer <token>` + `Carlos-Tunnel-Name: <fleet>/<label>`. | The reserved host is already TLS'd, already routed, already carries the only box-shaped credential the platform can verify. No new hostname, cert, or credential mint. |
| F2 | **Auth = the dynamic-auth table**, via a new `TunnelHub.VerifyDynamic(name, token) (fleet string, ok bool)` refactored from ServeHTTP's dynamic branch (constant-time hash compare, single-401 shape preserved; static `CARLOS_TUNNEL_CLIENTS` names never authenticate here — this door is for fleet boxes only). | One credential, one hash table, one revocation path: detach/rotate already converge to the edge in seconds and now revoke API access with the same motion. |
| F3 | **ACL is account-scoped + own-prefix**, derived server-side from the authenticated fleet's registry row (`fleets.account` → sqid): READ allows `control/serial`, `bootstrap/carlos`, `accounts/<own-sqid>/**` (the account manifest is `accounts/<sqid>/account.json` — `domains.AccountManifestKey`, one path level deep — NOT `accounts/<sqid>.json`; a box that cannot read it sees zero accounts and `provision.Reconcile` retires every provisioned route on it), and `apps/<own-sqid>/**`; list of `accounts/` and `apps/` answers only the own-account subset, INCLUDING the delimiter-aware listing — `ListDirs("accounts/")` returns one child prefix per account on the platform, so it is filtered per tenant, not against the prefix it was listed under. WRITE/DELETE allow `fleets/<own-fleet>/**` and `apps/<own-sqid>/<one app segment>/logs/**` (the app-log chunks `logshipLoop` writes and prunes — `applog.Prefix`), and nothing else. Everything else: byte-identical 404 (never 403 — the keyspace must not be an oracle).<br><br>The logs grant is **segment-exact**, and the exactness is the security property: `apps/<sqid>/<app>/logs/**`, never `apps/<sqid>/**` and never a "the key contains `logs/`" test. A blanket own-account write would let a box pin its own `channels/*.json` (self-promoting any build it likes) or mint `instances/*.json` records (self-authorizing routes) — the exact writes this door exists to prevent.<br><br>**Caveat (accepted):** the `<box>` segment inside an app's log subtree is an unverifiable pseudonym (`status.Label` of a machine id the box chose), so one box of an account can delete a same-account sibling box's chunks. Blast radius is inside a single account's own logs — no other tenant, no release data — and pruning its own subtree is what logship must do hourly. Optional hardening if it ever matters: bind the box segment to the authenticated channel label, which needs a per-box identity the door does not carry today. Wider than the sibling-box case, and accepted on the same terms: the logs grant is **account-wide**, so a compromised fleet box can forge or delete log chunks for *any* of its account's apps — including apps that run on the account's PLATFORM boxes and never touch the fleet at all — and there is no server-side quota on what it writes beyond the 32 MiB per-PUT cap; a door-side chunk shape/size guard is a filed follow-up, not part of v1.<br><br>**Deliberately NOT granted:** provisioning record writes (`apps/<sqid>/<app>/instances/*.json`). A box's `provision.Reconcile` makes zero store writes — every `Put`/`Delete` on those keys is console- or CLI-side — so there is nothing to grant, and granting it would hand a box self-authorization over its own routes. | This is the issue's "account-scoped surface" literally: a fleet reads only its owning account's estate, and writes only its own corner plus the log chunks it produces about its own tenant's apps. A compromised customer box can no longer read other tenants or touch platform releases. |
| F4 | **CAS passes through**: Get returns the backing etag in `ETag`; Put requires `If-Match` (or `If-None-Match: *` for create), maps conflict to 412; the client maps 412 back to `release.ErrCASConflict`. Deletes are idempotent 204. | The lease-adjacent writers (heartbeat CAS, binding takeover guard) keep their exact semantics through the proxy. |
| F5 | **Client = `internal/fleetapi.Store`**, implementing `release.Store` over the F1 wire with the box's existing `CARLOS_TUNNEL_URL`/`_NAME`/`_TOKEN` env. Selection: `openDeployStore` (and the status/metrics bucket resolution) returns the API store **when fleet identity resolves AND `CARLOS_DEPLOYMENT_BUCKET`/`CARLOS_STATUS_BUCKET` is unset**; a bucket still set wins (the issue's migration fallback — platform boxes and grandfathered fleet boxes keep direct S3, byte-for-byte unchanged). Log shipping arms off the same selection (so `carlos logs` keeps working on a bucketless box, with keys left UNPREFIXED — the console reads the platform layout). On the door branch only, an empty `CARLOS_STATUS_PREFIX` defaults to `fleets/<fleet>/`: status/metrics at the shared root are outside the door's write ACL and would 404 forever. | Env-driven cutover, box by box, no flag day: drop the bucket var + AWS creds from a box's env and it is on the API; put them back and it is off. |
| F6 | **retentionLoop does not arm on a fleet box** (fleet identity present → skip with one log line). | A customer box scheduling deletes of platform-bucket releases was wrong under direct S3 too; the ACL would refuse it anyway — skipping avoids an hourly error loop. Platform boxes keep retention. |
| F7 | **`bootstrap/carlos` is readable through the door** (F3 allowlist). | Gives customer boxes their first sanctioned self-update path (#73's §9 gap): customer tooling can fetch the platform binary with the fleet token; sha256 discipline stays the operator's, as with pinfra's script. |
| F8 | **Artifact reads stream** (no presigned-URL redirect in v1). | Presigning re-exposes the bucket identity this spec exists to hide; edge egress for one fleet's artifacts is small, and the edge already streams tunnel traffic. Revisit only if a real fleet's adoption traffic hurts. |

### What this deletes (when a box flips)

`CARLOS_DEPLOYMENT_BUCKET` and the platform-bucket half of
`/etc/carlos/credentials` on fleet boxes; the cross-account bucket-policy
requirement (Amadan); the "trusted customers only" caveat on fleets. The
`region-remote-host` module's `deployment_bucket_arn` input becomes
optional (omitted = fleet-API consumer; the grant is not emitted).

## Security invariants (test-pinned)

- The door answers ONLY on the reserved hostname; every other host 404s it.
- Auth failures, unknown keys, and out-of-scope keys are byte-identical
  404s after a single constant-time verify; no response distinguishes
  "wrong token" / "no such key" / "someone else's key".
- Static tunnel names (no `/`) never authenticate; a detached box's token
  fails from the moment `SetDynamicAuth` swaps the table (same bound as
  tunnel revocation).
- Key canonicalization refuses `..`, empty segments, leading `/`, and
  keys >1024 bytes BEFORE the ACL runs; the ACL is prefix-string exact.
- The proxy never logs tokens, and never forwards client-supplied AWS
  headers; it holds the deployment store handle the edge already has.

## Testing

Unit: ACL matrix table (every §inventory key class × read/write/delete ×
own/other account → allow/404); VerifyDynamic refutes static names, wrong
tokens, detached boxes; canonicalization rejects. Integration: fleetapi
client against a real edge handler over `httptest` backed by a DirStore —
Get/Put CAS round-trip incl. 412→ErrCASConflict, List/ListDirs prefix
strip, artifact streaming; then the FULL existing fleet e2e (two fake
boxes) re-run with the boxes' deploy store swapped to the API client —
adoption, serial poll, reconcile, heartbeat, binding takeover all through
the door. Fallback: bucket-set env still builds S3 stores (platform boxes
regression-pinned).

## Rollout

1. This branch: edge door + client + env switch + F6 + docs (BYO page env
   contract gains the no-bucket form; region-pi.md notes the flip).
2. Platform binary roll (edge gains the door; no behavior change for any
   existing box).
3. Pi fleet flips first (drop bucket env, keep hibernate creds), then
   Amadan joins API-native (no cross-account policy ever), then Eleven per
   its runbook.
4. `region-remote-host` module: `deployment_bucket_arn` optional, README
   reframed (customer artifact = hibernate-bucket-only IAM).

## Out of scope

Presigned redirects (F8); per-app (finer than account) ACL; device tokens
for non-fleet boxes; moving platform boxes off S3; hibernate-bucket
abstraction (the customer owns that bucket by design); revoking the pi
fleet's existing IAM user (operator step after its flip).
