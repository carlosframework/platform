# Imported certificates for custom domains before a DNS move (#1429)

Rev 3, 2026-11-26. Discussion: amadan carlos/platform #1429 (ask), #1293
(DNS-01 pre-issue, merged 042e1af and 49bcf97). Review budget: at most
three rounds each for Astra and Fable (AGENTS.md "Stopping rules").

Round history:
- R1: Astra NOT READY (3 P1, 2 P2); Fable READY AFTER FIXES (6 P2, 6 P3).
- R2: Astra NOT READY (4 P1), with stopping rule 2 triggered for two fault
  families (binding to the claim; per-client selection); Fable READY AFTER
  FIXES (2 P2, 7 P3).
- Paul chose option A on 2026-11-26: one invariant per family, each
  enforced in one function, with a randomized interleaving test; then
  round 3, the last.

## Why

A custom domain whose zone we don't control can only get a CARLOS
certificate over HTTP-01, after its DNS points at us. Tito Pro has about
70 such names, each with a valid cert-manager certificate on Kubernetes,
all reached through one Tito-controlled CNAME target. Moving that target
gives every name minutes of TLS errors (the 5 to 7 minute DNS stamp, then
the order). DNS-01 pre-issue (#1293) can't help: the zones are the
customers'.

An operator who already holds a valid certificate and key imports them.
Every edge serves the import from that moment, the alias is relayed by
every edge before DNS points here, and once DNS has moved CARLOS orders
its own certificate, which takes over for every client it suits. The
import serves the clients only it suits until it expires.

## Preconditions

- Every box runs a release with this change. An old edge does not serve
  imports and an old home box does not publish early. The docs and the
  import's answer say to check with `curl --resolve` on a non-hub edge
  before moving DNS.
- The edges that end TLS and the box that publishes the alias run with
  the deployment bucket. For a fleet app (Tito Pro: fleet
  tito-production, boxes without the bucket) that is the case already:
  the hub (IE) holds the fleet's forward rows and publishes their
  aliases in its edges file, and the region edges end TLS from
  `control/certs/` and relay to the hub and over the tunnel. The fleet
  boxes never see the certificate. Tested (host: a fleet forward row's
  alias on a hub publishes early with a usable import).
- The console is not in host-claim mode (`CARLOS_HOST_CLAIM`); the door
  is closed there, as domain buying and fleet drain are. Tito production
  confirmed unset.

## Who may import, and for which account

`carlos domains cert import <host> --app <a> --cert fullchain.pem --key
key.pem [--allow-wildcard]` and `carlos domains cert remove <host> --app
<a>`, through `PUT` and `DELETE /api/cli/apps/{account}/{app}/domains/{host}/cert`.
All of these, in order, else refused:

1. `domainsGate`: signed in, a member of `{account}` with `{app}`
   (byte-identical 404 otherwise), rate limited, bucket configured. No
   service credential (`svcrole.Set{}`), refused for linked credentials,
   closed on host-claim consoles.
2. `principalPlatformOperator`: a person who is an ops account owner or
   a system operator. Anyone else: 403.
3. The claim exists, is held by `{account}` and `{app}`, is not pending,
   is exact (not `*.`, not an instance catch-all), and has a
   `created_at`. Otherwise the neutral 404.

## Validation (console, before any write)

Body capped at 64 KiB (413 above). Key: one unencrypted private key block
(PKCS#8, PKCS#1, SEC 1) and no other PEM block; RSA 2048 to 4096, ECDSA
P-256 or P-384. Chain: one to five CERTIFICATE blocks, leaf first,
nothing else. Key matches leaf. `leaf.Verify` with the supplied
intermediates, server-auth usage, `DNSName` = host, against the Mozilla
roots from `x509roots/fallback/bundle` (per-root constraints kept). Leaf
not a CA. Wildcard-only coverage refused without `--allow-wildcard`.
`NotBefore` ≤ now and `NotAfter` more than 7 days away. Revocation not
checked. Refusals are fixed sentences, never input bytes.

## Storage

`control/certs/<host>+import`: a `CARLOS IMPORT BINDING` PEM block
(headers `Host`, `Account`, `App`, `Claim-Created`), the key re-encoded
as PKCS#8, then the leaf and the intermediates `Verify` used. Same at-rest
protection as CARLOS-issued keys (SSE-S3 bucket default; 0600 on disk).
Nothing logs key or certificate bytes; answers and audit rows carry the
leaf's SHA-256, issuer, SAN count and expiry. Autocert never reads
`+import` names and the backfill never republishes them (old binaries
too), so deletions stick without a tombstone.

## Invariant 1: an import stays bound to the claim acquisition that authorized it

Stated once, in `internal/domains/certimport_invariant.go`:

> `control/certs/<host>+import` holds only an entry whose binding matched
> the host's claim at the moment it was confirmed; an entry is withdrawn
> only by the revision that was read, so no writer or deleter acting on a
> stale view can replace or delete an entry bound to a newer acquisition;
> an unreadable claim is never read as a detached one.

Authority is (Host, Account, App, `created_at`). `acq` is a host-claim
field, and those consoles refuse this door. Two acquisitions that collide
on all four within one second are the same account and app, so the same
authority.

Enforced in `internal/domains/certimport_invariant.go`, each function the
only implementation of its decision. Every one reads the entry's revision
FIRST, then the claim, then acts on that revision only: a claim read
before the entry could judge a successor's entry by a predecessor's
claim (the simulation catches the other order).

- **`WriteImport`**, the only writer (the console door calls it). Each of
  at most three attempts starts from fresh reads: the object's revision,
  then the claim (refused unless the caller's account and app hold it,
  live, exact, with a `created_at`, not quarantined), then a `Put`
  conditioned on that revision (create-only when absent). A conflict
  starts a new attempt from fresh reads; never a retry with only a fresh
  ETag. After the `Put` it re-reads the claim; if it no longer matches,
  or the re-read fails, it withdraws its own write with `DeleteIfMatch`
  on the revision it wrote, and fails.
- **`RemoveImport(host, account, app)`**, the operator's remove: read the
  revision, refuse unless `account`/`app` still hold the claim, then
  `DeleteIfMatch` on that revision; a conflict re-reads. Never an
  unconditional delete, so a remover on a stale view cannot delete a
  successor's import.
- **`StaleImport`**, the only delete decision: stale when the binding
  doesn't parse or names another host, when the leaf expired more than
  30 days ago, when the claim was read and is absent, or present and not
  matching. An unread claim keeps the import.
- **`ReconcileImport(host)`**, the one place that applies it: entry
  revision, then claim, then `StaleImport`, then `DeleteIfMatch`. The
  issuer's minute pass uses `ClaimCache.ListWithUnread` only as a
  prefilter (which hosts to look at); it never deletes on the cached
  view. A failed listing decides nothing; at most five
  `ReconcileImport` calls a pass; issuer only.

Known consequence of second-granular stamps: if an account detaches and
re-attaches the same name to the same app within one second, a
reconcile that read the claim as gone in between may remove the import.
The operator re-imports. (Simulation seed 757.)

The generic cert sweep skips `+import` names (it deletes unconditionally),
so the reconcile is the only expiry path for imports.

Two consumers check the binding without being deleters: the home box's
early publication requires the alias row's account and app to equal the
binding's, and serving requires a deployment host. Between a detach and
the next reconcile pass, an import bound to the old acquisition can still
be served for the name. It is valid for that name and its key never
leaves our edges. The new holder gets no early relay from it, and the
reconcile removes it.

**Guard:** a randomized interleaving simulation
(`internal/domains/certimport_sim_test.go`). Over thousands of seeds it
interleaves writes by two accounts and apps, detaches, re-attaches
(including same-second ones), removes, reconcile passes, and injected
read, list, Put and delete failures, cancelled contexts and a store
without conditional delete. After every step it checks: a successful
write leaves its own binding matching the claim; a write leaves a
non-matching binding of its own behind only when it returned
`ErrImportWithdrawFailed`, and the next clean reconcile removes it; a
write whose confirm failed but whose claim still matches leaves a valid
import, which stays (the operator is told to import again or remove it);
a store without conditional delete is never written; a reconcile never removes an
in-date import bound to the current claim; after a clean pass every
remaining import matches; nothing but the holder's own write or remove
replaces or deletes an import bound to the current claim. Each rule is
mutation-checked (ten weakenings, listed on the branch).

The opener that reads an import from a box's cert cache uses
`O_NOFOLLOW|O_NONBLOCK` and an `fstat` of that descriptor (linux,
darwin). Elsewhere it refuses every entry: no edge or agent runs there.

## Invariant 2: each hello gets a certificate it supports

Stated once, beside `chooseCert` in `internal/edge`:

> For a name with a usable import, the certificate returned is one the
> hello supports (`hello.SupportsCertificate`) whenever any usable
> candidate is; a supported CARLOS certificate is preferred over the
> import; nil only when no usable candidate is supported.

The handshake layer (between the mirror's `wrapGetCertificate` and the
wildcard wrapper, above the warm's `perHostCert`):

1. A hello offering only `acme-tls/1` goes to the inner chain.
2. A name with no usable import (in date, binding names the host) for a
   deployment host goes to the inner chain: every other name is
   unchanged.
3. Otherwise the candidates are the mirror snapshot's usable `<host>` and
   `<host>+rsa` entries and the import, and the layer returns
   `chooseCert`'s answer itself. It never asks the inner chain to choose,
   so no second choice can disagree (Astra R2 P1-4: the inner mirror
   classifies TLS 1.3-only hellos by cipher suite). A nil answer goes to
   the inner chain, where the HostPolicy below refuses before pointing.

On the issuer, autocert's renewal timers for these names are armed by the
warm, which calls the chain below this layer every pass.

**Guard:** a randomized test over hello shapes (TLS 1.2 and 1.3,
TLS 1.3-only suites, ECDSA-only, RSA-PSS-only, P-384 or not) and
candidate sets (CARLOS ECDSA and RSA present, absent or expired; an RSA
or ECDSA import), plus the R2 P1-4 regression through the whole chain
on a non-issuer. Mutation-checked.

## Imports are served from mirror memory only

Never from the local disk fallback. A box that restarts with a stale disk
copy does not serve it, and a box that boots while the bucket is
unreachable serves no import until its first listing (CARLOS entries
still come from disk). A running mirror whose refresh fails keeps its
last good snapshot, imports included, until it lists again.

## No order before DNS points

The issuer's HostPolicy refuses a name for which the mirror holds a
usable import unless some box, this one included, publishes it pointing
(`homes.OwnServedHosts()`, `homes.ServedHosts()`). That includes the
issuer as home box. A box with no label fails closed.

## Relay before DNS points

The home box's edges-file writer publishes a not-pointing alias,
`dns_pointing: false`, when the edge's cert cache directory holds a
usable `<host>+import` bound to the alias row's account and app (beside
49bcf97's DNS-01 rule). `AliasNotPointing` and the warm set's
`dns_pointing` filter then apply unchanged.

## Mirror

`<host>+import` is parsed into its own snapshot map (binding and
certificate), never into the map the existing serving paths read. Disk
copies are reconciled by identity: rewritten when the bytes differ, and
deleted after every successful listing (full or changed-only) whose key
set lacks them. A failed listing, or a listed key whose Get failed,
deletes nothing. The backfill skips `+import`.

## After the DNS move

The home box stamps the alias pointing on its next sweep (5 to 7
minutes; the import serves throughout). The warm orders an ECDSA
certificate over HTTP-01, and from then on every client that supports it
gets CARLOS's certificate. An RSA import keeps serving RSA-only clients
until it expires. After that, those clients are treated as on any other
custom domain. No early retirement.

## Expiry, replacement, removal

- An import is served while its leaf is in date. CARLOS can't renew it
  before DNS points; if the move slips past its expiry, the operator
  imports the renewed certificate. A re-import replaces the object, and
  disk copies follow by identity.
- The import's answer, and the console's GET of the hostname
  (`imported_cert`, shown only when its binding matches the current
  claim), carry the issuer, SHA-256 and expiry. No new CLI read verb in
  this slice.
- Remove deletes the object. Mirrors stop serving it on their next
  listing, normally seconds through the `control/certs` change index and
  at worst the mirror's full-rebuild backstop (30 minutes). The docs say
  so for a compromised key. Old boxes keep a disk copy they never serve,
  deleted when they upgrade.

## Audit

`domain-cert-import` and `domain-cert-remove` Activity rows as the
operator: host, SHA-256, issuer, expiry, "(wildcard allowed)" when the
flag was sent. The reconcile logs one line per delete (host, reason).

## Not in scope

Wildcard claims, catch-alls, apps-domain names, revocation, a browser
door, automatic re-import, host-claim consoles, a CLI read verb.

## Dispositions, round 2

Astra R2:
- P1-1 (binding authority, stale writer, second-granular stamp):
  Invariant 1, `WriteImport` with fresh-read attempts and self-withdrawal,
  conditional deletes only, account and app on publication; the
  same-second case argued above.
- P1-2 (unread claim as gone): `ListWithUnread`, unread keeps.
- P1-3 (sweep deletes a replacement): the sweep skips imports; expiry
  goes through the conditional reconcile.
- P1-4 (inner chain picks): Invariant 2, `chooseCert` returns the
  certificate itself.
- P3 (memory-only overstated): reworded above.

Fable R2:
- P2-1 (unread claim): as Astra P1-2.
- P2-2 (home box class): Preconditions, fleet apps via the hub, tested.
- P3s: `created_at` required by gate 3, binding host checked by every
  reader, bundle root constraints kept, boot-in-outage stated, removal
  backstop stated, conditional delete supported by the production stores
  (S3 and dir). `ownership_state`: host-claim consoles are closed, so the
  ordinary claim states apply.
