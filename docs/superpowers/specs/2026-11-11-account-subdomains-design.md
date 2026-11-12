# Account subdomains: `<app>.<name>.<apps-domain>` beside `<app>.<sqid>.<apps-domain>`

**Date:** 2026-11-11
**Status:** approved by Paul 2026-11-11 (with the canonical-URL change in §2 and §4.8), branch `design-account-name-hosts`. Rev 2: enforcement moved to the console (Astra plan review round 1). Rev 3: the label under the apps domain is platform-owned (Paul's choice B after round 2, §4.2).  Rev 4: remove retires the name for an hour before another account can have it (Paul, 2026-11-12, §4.3).
Astra builder check done (`CODEX-FINDINGS-account-subdomains-builder-check.md`;
all five questions answered in this revision).

## 1. Why

Every app's platform URL is `<app>.<sqid>.<apps-domain>`, where the sqid
is the account's frozen identity label (`internal/domains/sqid.go`). The
sqid is deliberately meaningless, and `sqid.go` says why vanity names were
left out: on a shared platform anyone can sign up, so a name in the
platform domain invites squatting, and custom domains are the vanity
mechanism.

That reason does not hold on a deployment where one operator runs every
account, such as a self-hosted company platform. There the operator wants
URLs people can read and remember: `shop.harbour.apps.example.com`
instead of `shop.bdq.apps.example.com`. Today the only way is a custom
domain claim per app, by hand, and nothing stops a second account from
claiming `other.harbour.apps.example.com`, because no account owns the
`harbour` label.

## 2. What it looks like

An operator gives account `bdq` the subdomain `harbour`:

```
carlos accounts subdomain set --account bdq harbour
```

From then on, every route host the account has under its sqid answers
under the name too, with no further step:

| Existing URL | Also answers at |
| --- | --- |
| `shop.bdq.apps.example.com` | `shop.harbour.apps.example.com` |
| `team1.bdq.apps.example.com` (an instance) | `team1.harbour.apps.example.com` |
| an app created next week, `blog.bdq...` | `blog.harbour...` the moment its route exists |

Once set, the name URL is the app's URL: every link the platform shows or
sends points there, and the console and API give it as the app's URL
(Paul, 2026-11-11: "they should be the default rather than the sqid"). The
sqid URL keeps serving underneath. Nothing about identity changes: the
sqid stays in bucket paths, CLI flags, logs and records.

## 3. Goals, non-goals, anti-goals

**Goals**

- An operator can give an account one readable subdomain under the apps
  domain, and every one of the account's apps answers there.
- The name belongs to that account the way its sqid label does: no other
  account can attach anything under it.
- New apps and instances are covered automatically; nothing per app to
  keep in sync.
- Where an account has a subdomain, the name URL is canonical: the
  platform links to it and reports it as the app's URL everywhere (§4.8).

**Non-goals**

- Tenants choosing their own subdomain. Only a platform operator assigns
  one, which is what removes the squatting problem. This holds on shared
  platforms too: Paul (2026-11-11) wants operators there to be able to
  grant names, later as a paid extra. Billing and any self-serve purchase
  flow are a later spec; nothing here should make them harder (the door
  takes the account and the name, and does not care why it was granted).
- Replacing the sqid as identity anywhere (paths, flags, records,
  manifests).
- Redirecting the sqid URL to the name URL. Both serve. The sqid URL may
  already be pinned in webhooks, OAuth callbacks and bookmarks, and a
  redirect would break POSTs to it. A redirect option can come later.
- Changing `CARLOS_HOST` in the app's environment. It stays the route
  host (the sqid host), because the activator and storage treat it as the
  route's identity (`internal/activator/backend_exec.go`). Telling apps
  their canonical host is a follow-up (§9).
- More than one subdomain per account.

**Anti-goals** (failure even if it works)

- A name that ever resolves to a different account than the one it was
  given to, or that collides with a sqid some account holds or will hold.
- A name that takes an address the deployment itself stands on (`edge`,
  `dev`, `www`, the tunnel host, console hosts, operator deny entries).
- One certificate per app under the name, published to Certificate
  Transparency and spending the ACME budget, where a sqid account gets one
  wildcard.

## 4. Design

### 4.1 The record: a namespace claim

A subdomain is a `domains.Claim` at `domains/*.<name>.<apps-domain>.json`
with `Host: "*.<name>.<apps-domain>"`, `Account: <sqid>`, a new field
`AccountNamespace: true` (`json:"account_namespace,omitempty"`) and
nothing else: no App, Route, Wildcard, Catchall, Paths, Instances or
Placements.

This follows the instance catch-all
(`docs/superpowers/specs/2026-10-05-instance-catchall-design.md`):

- The bucket key is the uniqueness gate. Claim writes are create-only, so
  two accounts racing for one name cannot both win, and a namespace claim
  and an instance catch-all on the same parent cannot coexist.
- No attach door accepts a `*` (`NormalizeAliasHost`), so the ordinary
  domain doors cannot write, rewrite or detach one.
- The field is additive: a binary that predates it decodes a claim with no
  Route, no Instances and no Wildcard, the shape every pass already skips,
  and derives nothing. Declare it in `Claim` in the same change that first
  writes it (the round-trip rule in `claims.go`).

### 4.2 Which names are allowed

A name is one DNS label: the account-name shape in `slugname.go`
(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`), refusing `xn--` style labels
(hyphens in positions 3 and 4). It is refused when any of these holds:

1. **It is a sqid an account holds**, live or deleted
   (`AccountAnyBySqid`).
2. **It could become a sqid soon.** If `domains.ValidSqid(name)` and the
   name is shorter than 7 letters, refuse it. A 7-letter sqid needs an
   account id past 23⁶ − 529, about 148 million accounts, so a 7+ letter
   name cannot meet a minted sqid in practice. Names with i, l, o, a
   digit or a hyphen are never sqids and have no length floor.
3. **It is in `domains.ReservedSqids()`** (`dev`, `edge`, `www`).
4. **The deployment stands on it.** `domainHostPolicy` says
   `hostReserved` for `<name>.<apps-domain>` or for a probe host under it
   (covers the steering host, tunnel host, console hosts and demo hosts).
   `CONSOLE_DENY_DOMAINS` entries covering it refuse it too (those give
   `hostPlatform`, not `hostReserved`, so the check reads both tiers), and
   so does any reserved or deny entry, console host or demo host that
   sits at or below `<name>.<apps-domain>`. With
   `ReservePlatformDomains` on, `reservedDomains` lists the whole apps
   domain, which would refuse every name. This door drops exactly that one
   synthetic entry and keeps every other one, including an operator deny
   entry that names the apps domain or an ancestor. (It cannot reuse
   `denyEntries(…, true)`, which drops every covering entry.)
5. **Something already lives there.** Any claim or instance record held
   by another account at `<name>.<apps-domain>` or under it (the walk
   below), or a one-label claim at `<name>.<apps-domain>` held by
   another account.
   Same-account claims are fine (they become exact names inside the
   account's own namespace, §4.4).

**Where the namespace is enforced: the label under the apps domain is
platform-owned (rev 3, Paul's choice B, 2026-11-11).** For any host two or
more labels under the apps domain, the label directly under it (`bdq` in
`shop.bdq.<apps>`, `harbour` in `shop.harbour.<apps>`) must belong to the
account creating the host: its own sqid, or a subdomain it holds. Nothing
else can be created there, by any console door, operators' platform door
included. The same holds for a claim on a one-label host `L.<apps>` that
would serve names below it (Wildcard+Catchall, or an instance catch-all on
`*.L.<apps>`).

- **One predicate, every door.** Domain attach, first-route attach,
  regional placements, catch-alls, the platform door and instance create
  all ask it. Instance create checks the host's own label, not the app's
  manifest domain.
- **Only new hosts.** The rule refuses creating a claim, record or route.
  Changing or re-attaching something an account already holds is
  unaffected, so existing hosts under unassigned labels keep working.
- **Reads that fail refuse.** A namespace claim that is listed but cannot
  be read counts as held by an unknown account: creating under that label
  is refused for everyone, and assigning that name is refused, until the
  read succeeds.
- **What existed before.** At assignment, the door walks the claim keys
  and instance record keys under `<name>.<apps>` and refuses if any
  belongs to another account, or if any read fails. That is the only
  scan, and after release it can only find hosts made before the rule
  (or by direct bucket writes, below). A release inventory lists every
  existing host under an unassigned non-sqid label, with the account that
  holds it, so an operator can assign that label to that account and keep
  adding hosts under it.
- **The race.** Assignment and a create under the same label can both
  pass their checks at once. The assignment door re-reads after its write
  and rolls back if anything foreign appeared or the account now holds two
  names. Because a create needs the label to be the account's already,
  the only create that can race an assignment is the owner's own.
- **Direct bucket writes** (an operator's store-mode CLI) skip the console
  and every rule in it. `show` reports any foreign host it finds under the
  name.

History: rev 1 enforced ownership on the boxes, which leaked (fleet boxes
cannot read other accounts' claims; failed reads; direct routes). Rev 2
enforced it at assignment with a scan, and each review found another
source the scan missed (instance records whose claim was released,
pending operations). Rev 3 makes foreign hosts under a name impossible to
create instead of trying to find them.

The console suggests the account's name when it fits these rules. The
subdomain is a separate value from the account name, because account names
are non-unique by design, can be renamed, and auto-minted personal
accounts are named after an email address.

### 4.3 The door

`POST /api/cli/accounts/{account}/subdomain` (set), `GET` (show) and `DELETE` (remove), beside the plan door in `routedecls.go`, allowed
only to a platform operator (`platformOperator`: an owner of the ops
account or an address on `CARLOS_SYSTEM_OPERATORS`), and only from a
person, never an app token. The CLI is
`carlos accounts subdomain set|remove|show`.

- **Set** checks §4.2, then writes the claim create-only, then re-reads
  (§4.2, the race). An account that already has a subdomain is refused;
  changing it is remove then set.
- **Show** returns the name, its host and any foreign names under it.
- **Remove** is refused while the account still holds exact claims or
  routes under the name (`blog.harbour...` attached by hand), and the
  refusal lists them. Otherwise it **retires** the claim
  (etag-conditional): the claim stays, stamped `retired_at`, and boxes
  stop deriving from it on the next alias pass. The same account can set
  the name again at once (the retirement is cleared). Another account can
  have it only from one hour after `retired_at`; before that, set answers
  when it becomes available. After the hour, set replaces the retired
  claim and runs the normal occupancy walk, which refuses while anything
  of the old holder's is still under the name.

  Why an hour (rev 4, Paul's choice after the final review, 2026-11-12):
  a create the old holder started before removal can land after it, at
  most one request later (the console reads a body within 5 minutes).
  During the hour that write sits under a name nobody else can take and
  no box serves. When another account asks for the name, the occupancy
  walk sees it and refuses until an operator clears it. So a name never
  reaches a new account carrying the old holder's hosts, and boxes have
  dropped the old rows before it changes hands. Reuse after the hour is
  the operator's deliberate choice.
- **Account deletion** leaves the claim in place. It stays held by the
  tombstoned account, its routes are gone so it derives nothing, and an
  operator can remove it afterwards: show and remove resolve tombstoned
  accounts (`AccountAnyBySqid`); set does not.
- Every effective set and remove bumps the deployment serial
  (`bumpSerial`), as other claim writes do, so boxes reconcile at once.
- With host claims on (`CARLOS_HOST_CLAIM`, shelved since 2026-10-25),
  the door refuses: the claim mutation boundary has no account-level
  writes.

There is no environment switch. The door is operator-only on every
deployment, and nothing changes until an operator sets a subdomain.

### 4.4 Serving: derived alias rows on each box

`domains.ReconcileAliases` gains a pass beside `deriveInstanceAliases`.
For each namespace claim (account `A`, name `N`), and for each route on
this box that is `Provisioned` **or** `Platform` (the app URLs minted by
`mintedRoute` are `Platform` and not `Provisioned`), is not a sidecar or
replica row, has account column `A`, and whose host is
`<prefix>.<Sqid A>.<apps-domain>`, it derives the alias row
`<prefix>.<N>.<apps-domain>` → that route's host. `<prefix>` may be more
than one label (canary hosts); those get whatever certificate their sqid
twin gets (per-host today, §4.6).

The precedence rules are the instance catch-all's:

- An exact claim on the derived name wins. That lets the account attach
  `blog.harbour...` to a different app if it wants.
- A real route on this box, or one any live box publishes, wins.
- A listing failure, or a namespace claim body that failed to read,
  keeps the existing derived rows and held-name table for that pass
  instead of dropping them. A body the store door refuses because it
  belongs to another account (a fleet box seeing a foreign namespace key)
  is not a failure and keeps nothing.
- A derived row starts with its sqid twin's DNS status, since the apps
  wildcard answers both (§4.7). The edges file then publishes it at once,
  so the canonical URL works on every edge as soon as the app's does.

A box on a customer fleet reads its own account's claims through the
store door, so it sees its own namespace claim and needs nothing else.

The mapping swaps one label, so it is one-to-one: two routes can never
derive the same name. Rows are ordinary `route_aliases` rows, so the
edge, edges file, readings sweep and issuer treat them like any alias.
Every other path that reads aliases (HA ingress via
`deriveHAIngressAliases`, regional placements, replicas) must treat a
derived row exactly as it treats an alias from an exact claim. The
builder checks each one; the instance catch-all made the same walk.

The derived rows share a per-box cap with instance aliases
(`maxInstanceAliases`) or get their own of the same size; overflow is
logged, as there.

### 4.5 Namespace protection in the console

The console's checks that know `<sqid>.<apps-domain>` means "this
account's namespace" learn the name too. `appsNamespace(host)` resolves
the label under the apps domain to an account sqid when it is a sqid
**or** a held subdomain (one claim read, through the existing claim
cache, with unread keys treated as held, §4.2). With that one change:

- `otherAccountsNamespace` refuses other accounts anything under
  `harbour.<apps-domain>`, operators' platform door included, as it does
  for sqids today. A removed subdomain stops protecting at once.
- Every door that mints a host under the apps domain goes through it,
  instance create included; the builder lists them from the callers of
  `appsNamespace` and `otherAccountsNamespace`.
- `domainProofExempt` treats the account's own subdomain as proof-exempt,
  like its sqid namespace.
- `firstRouteOutsideNamespace` treats a held name as a namespace.

### 4.6 Certificates

`edge.parentsFor` makes `<sqid>.<apps-domain>` a wildcard parent for every
route two labels under the apps domain. It gains the same rule for a held
subdomain, so the account gets one `*.harbour.<apps-domain>` certificate,
issued the same way the deployment issues its sqid wildcards. The edge
learns the held names from its registry (the builder picks how: a column
on the derived rows, or a small table written by the alias pass). On a
deployment that issues per-host certificates for sqid hosts, names fall
back to per-host, the same as sqids.

### 4.7 DNS

No new records, and no new DNS behaviour: a name gets exactly what a sqid
gets. The apps domain's wildcard (`*.<apps-domain>`) answers
`shop.harbour.<apps-domain>` as it answers `shop.bdq.<apps-domain>`.

The known wildcard hazard applies to both alike. Any record at an exact
name under `harbour.<apps-domain>`, including the
`_acme-challenge.harbour.<apps-domain>` TXT that wildcard issuance
publishes while it validates, makes `harbour.<apps-domain>` an empty
non-terminal, and while it exists siblings stop matching `*.<apps-domain>`
(RFC 4592; written up in
`2026-10-01-nearest-region-default-design.md` §13.1). Sqid parents have
lived with the challenge window since wildcard certs shipped; this spec
does not fix it for either, and any later fix must cover both. Derived
names are never handed to the steering converger as exact records, the
same as other aliases. The builder confirms both on each deployment type
(§4 of the instance catch-all spec lists them).

### 4.8 Surfaces

- `carlos accounts subdomain set|remove|show` (§4.3). `set` waits until
  one name host answers over TLS (the wildcard is usually issued within a
  minute) and says so; if it is still issuing when the wait ends, it says
  that instead of failing.

**The name URL is canonical.** The console gets one function,
`canonicalHost(host)`: for a host `<prefix>.<sqid>.<apps-domain>` of an
account with a subdomain it returns `<prefix>.<name>.<apps-domain>`, and
otherwise the host unchanged. Every place the platform shows, returns or
sends an app's URL goes through it, so the rule lives in one place:

- API responses that carry an app or instance URL (`url` and similar
  fields). The CLI prints what the API returns, so `carlos apps`,
  `carlos instances`, deploy and ship output follow without CLI changes
  wherever the URL comes from the API. Any CLI path that builds a URL
  itself is changed to ask the API or apply the same rule.
- Console app, instance and account pages: the name URL is the link; the
  sqid URL is shown second, labelled as the permanent address.
- Emails and notifications that link to an app.
- Agent-facing output (skills, `/start` demo text) where it names an app
  URL.

The builder inventories these call sites first (grep for where route
hosts become `https://` links) and the plan lists them. A custom domain
keeps whatever precedence it has today: the name URL replaces the sqid
URL, never a custom domain. Removing the subdomain flips every surface
back to the sqid URL on the next read.
- The account settings page shows the subdomain, read-only for everyone
  in this slice. Operators set and remove it with the CLI; console
  controls can follow.
- Refusals name the rule that refused (taken, reserved, sqid-shaped and
  too short, held by another account).

All strings go through copy review, and the console changes get the UX
pass (AGENTS.md), before they are written.

### 4.9 Mixed versions

Boxes roll before the console that writes namespace claims. An old box
derives nothing from one (§4.1), so the worst a too-early claim does is
serve nothing until the box rolls. The console checks in §4.5 ship in the
same release as the door, so no window exists where a name is held but
unprotected.

## 5. Security cases

- **A member tries to take a name:** no door. Only the operator door
  writes namespace claims.
- **Another account attaches `x.harbour...`:** refused by §4.2: the label
  is not theirs. No race is possible, because creating under a label
  needs the label to be the creator's already.
- **A claim body fails to read:** its label counts as held; attaches
  under it are refused until the read succeeds (§4.2).
- **An app token sets a subdomain:** refused; the door needs a person.
- **A name equal to a future sqid:** refused by §4.2 rules 1-2.
- **A name over infrastructure:** refused by §4.2 rules 3-4.
- **A derived name shadows something:** it cannot; exact claims and real
  routes beat it (§4.4).
- **A removed name is reused by another account:** possible, and only
  by an operator choosing to. Old links then reach the new account. This
  is the accepted cost of operator-only assignment (§8).

## 6. Slices and witness

One slice. The first merge is something Paul can see: on dev, set a
subdomain on a test account and open `<app>.<name>.<dev apps-domain>` in a
browser, served with a wildcard certificate for `*.<name>`.

Witness steps on dev: set; load an existing app and an instance through
the name; create a new app and load it through the name without any other
step; try to attach `x.<name>...` from a second account (refused); remove;
confirm the names stop serving and the certificate parent drops.

Who is asking: Paul, for a self-hosted deployment. Switch-on: the release
it ships in; there is no switch (§4.3).

## 7. Left to the builder

- Where the held-name list reaches the edge (§4.6).
- Whether derived rows share the instance-alias cap (§4.4).
- Exact API paths and response shapes, following the existing account
  doors.
- Test layout, following the instance catch-all's derivation tests and
  `production-wired` witnesses.

## 8. Calls made in drafting (check these)

- The subdomain is its own value, not the account name (§4.2).
- Sqid-shaped names need 7+ letters (§4.2 rule 2).
- Operator-only, no switch (§4.3). Available on every deployment,
  shared platforms included, is Paul's decision (§3).
- Remove retires the name: the same account can retake it at once,
  another account only an hour later (Paul, 2026-11-12). It refuses while
  the account still has hand-attached names under it (§4.3).
- The label under the apps domain is platform-owned: only its sqid owner
  or subdomain holder can create hosts under it (§4.2, rev 3, Paul's
  choice B). New hosts under unassigned non-sqid labels are refused on
  every deployment; existing ones keep working.
- Console controls for set/remove wait; the CLI does it in this slice
  (§4.8).
- Names get the sqid's DNS and certificate behaviour exactly, including
  the existing `_acme-challenge` wildcard window (§4.7).
- Both URLs serve; no redirect. The name URL is canonical on every
  platform surface (Paul's decision), the sqid URL serves underneath
  (my call, §3).
- `CARLOS_HOST` stays the sqid host; apps learn their canonical host in
  a follow-up (§9).
- The name URL replaces the sqid URL but never outranks a custom domain
  (§4.8).
- Every route under the sqid is mirrored, instances included (§4.4).

## 9. Follow-ups (not in this spec)

- **Telling apps their canonical host.** A new variable beside
  `CARLOS_HOST` (say `CARLOS_PUBLIC_HOST`) carrying `canonicalHost`, so
  an app that builds absolute links (emails, OAuth redirects) uses the
  name. It changes the environment, so assigning a name would restart the
  account's apps; that cost needs its own decision.
- **Optional redirect** from the sqid URL to the name URL (GET/HEAD only),
  per account.
- **Paid self-serve names** on shared platforms (§3).
