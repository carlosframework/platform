# Multi-account — accounts as projects, app identity scoped to them

Accounts are the platform's tenancy primitive: a project or team that owns
apps and has members. Kass, Keymail and Woodstar each get their own account
rather than sharing one flat list, and a self-hosted single-app deployment
can give team A and team B separate accounts that deploy independently.

**Supersedes §2 of `2026-08-02-custom-domains-design.md`** (accounts +
manifests) and resolves the durable-identity prerequisite that spec records
in §8 — which is what currently blocks enabling `PLATFORM_APPS_DOMAIN`.

## 1. The model

An **account** is `{id, sqid, name, created_at}`:

- **`id`** — a **sequential integer** minted at creation (next free id;
  `1` is reserved for ops). Corrected 2026-08-02 after seeing the result:
  40-bit random ids encode to NINE-character sqids
  (`kass.nyfbskdye.oncarlos.com`), which is not a URL anyone can read or
  type. Sequential ids keep them short and grow the length linearly with
  account count, with no cap.
- **`sqid`** — the frozen encoder (`internal/domains`) over that id; the
  account's public identity, appearing in every platform domain
  (`kass.<sqid>.oncarlos.com`) and every bucket key.
- **`name`** — free text, **deliberately not unique**. Two accounts may
  both be called "Blog". Identity is the sqid, so there is nothing to
  squat; this is why vanity names were rejected for the domain scheme.

**Membership** is `{account_id, address, role, added_at}` with exactly two
roles:

| Role | Can |
|---|---|
| **owner** | everything a member can, plus invite, remove members, rename, transfer ownership, delete the account |
| **member** | deploy, promote, rollback, create/retire canaries, add custom domains, view everything in the account |

Two roles, not a matrix: enough authority to make invites safe, without
inventing a permissions model before there is a second user to test it
against. Every account has at least one owner; the last owner cannot be
removed or demoted (transfer first).

### Durable identity — why the id is minted into the bucket

Account identity must survive a registry rebuild and be identical on every
box in a deployment. Deriving it from an AUTOINCREMENT registry row id (the
domains spec's original approach) fails both: ids are assigned in
bucket-listing order at first reconcile, so a rebuild — or a second box
materializing accounts in a different order — silently re-homes every
platform domain.

Instead: **the id is minted once, into the bucket**, at
`accounts/<sqid>/account.json`:

```json
{"id": 3, "sqid": "bad", "name": "Kass",
 "created_at": "2026-08-02T09:00:00Z",
 "owner": "paul@keymail.dev"}
```

**`owner` (added 2026-08-02, after the migration ran).** `carlos accounts
create` recorded an owner nowhere at all, so the accounts kass and keymail
were migrated into had no members — and membership *is* authorization, so
the operator could not open either of them in the console. The manifest now
carries the intended first owner and the console's materialization pass
turns it into an owner membership. The field is **additive**: absent means
ownerless, which is what every earlier manifest is and stays. `-owner` is
required on `accounts create`, so manifests are born carrying their owner.

**Adopted at birth only.** The console applies `owner` on the pass that first
creates its own row for the account, and never again. The manifest is **not
write-once**: `MintAccount` claims it with a create-only `Put`, but that is a
convention of one code path, not a property of the object — `Store.Put` takes
its `ifMatch` from the caller, the bucket has no Object Lock, and the host IAM
role holds unconditional `s3:PutObject` across it. Adopting on any later pass
would make rewriting that object an authority grant: name yourself owner of a
vacant account, wait for the next console start or `console member` call, and
you own a live account. That is a genuine widening — forging a channel pointer
needs `CARLOS_RELEASE_KEY`, this would need no key at all.

The trade-off is accepted and explicit: **an owner added to a manifest after
first materialization is not adopted**, and an account that materialized
ownerless stays ownerless. Changing ownership is `console member -add
<address> <sqid> -role owner` — box-side authority, which is the point.

Once an owner exists, they cannot be silently re-granted after removal
either, and that rests on `lastOwnerGuard`: the account can never return to
vacancy, so there is nothing for a re-read to fill. That coupling is
exercised end to end by a test, so a future change to member removal or
account deletion cannot quietly reopen the path.

This is also why the owner lives in the bucket rather than in a flag that
tells the operator to run `console member -add` afterwards: the carlos binary
must never open the console's database (console state is the console's
authority, like grants), and a follow-up step only works if somebody runs it
— which is precisely the step that got skipped.

The registry only ever *materializes* what the bucket says — it never
assigns. The bucket is the control plane; identity belongs there like
everything else. **Durability comes from minted-once-and-recorded, not
from randomness** — which is why sequential ids are safe here and the
original AUTOINCREMENT approach was not: that one let the *registry*
assign in bucket-listing order, so a rebuild reassigned them.

Minting must use a **create-only write**, retrying with the next id on
conflict, so two concurrent minters can never claim the same integer.
Built as `domains.MintAccount`: list the manifests, take `max+1`, claim it
with a create-only `Put`; the loser of a race re-lists and takes the next id
rather than overwriting a live account's identity. Retries are bounded and
exhausting them fails loudly, because a store that conflicts forever is a
broken deployment, not something to spin on.

Sequential ids are enumerable, and that is accepted: every platform
domain gets a Let's Encrypt certificate, and Certificate Transparency
publishes those hostnames publicly regardless of how the sqid is
generated — so sqids were never secret. The only genuine disclosure is
the rough account count, which for a platform that publishes a fleet
status page is not a secret worth an unreadable URL.

`ops` keeps the fixed id `1` (sqid `bab`), created by migration on every
deployment — so a console-less self-hoster is unaffected and every app
always has an account.

## 2. App identity

App identity becomes account-scoped. App names are unique **within an
account**, never globally.

- **Bucket**: `apps/<account-sqid>/<app>/releases/…` and
  `apps/<account-sqid>/<app>/channels/…`. The app→account linkage is the
  key path itself — no separate linkage manifest (this replaces the domains
  spec's `apps/<app>/account.json`, which is retired by migration).
- **Console**: apps table primary key becomes `(account_id, app)`.
- **Registry**: routes already carry `account` (added by the domains work);
  it holds the account sqid, and `App` + `Account` together build bucket
  keys.
- **CLI**: `-account` flag on every app verb, defaulting to `ops`. It
  accepts a sqid, or a name when exactly one account matches (ambiguous
  names require the sqid — friendly without being guessy).

**Read-fallback, so there is no flag day**: every read path tries the
qualified key first and falls back to the legacy unqualified
`apps/<app>/…`. Writes always use the qualified key. The fallback is
deleted once both deployments are migrated and verified (§5).

### Permissions collapse into membership

The console's `grants` table (address → app) is **replaced by
memberships** (address → account). App access follows from account
membership; there is no per-app grant any more. This is a simplification,
not a feature loss: every existing grant maps to a membership in the
account that owns the app.

## 3. Console

**Account switcher, top left** — lists the accounts you're a member of,
plus "New account". Switching is one click and sets your current account.

**Landing on the most recently used account**: `users` gains an additive
`last_account` column, written on every switch and on any account-scoped
page view. Signing in lands you there; a user with no history lands in
their first membership by creation order; a user with no memberships at
all gets a personal account minted on the spot (§1).

**URLs are explicit and shareable**: `/a/<sqid>/apps/<app>` rather than
account-by-session-only, so a link a teammate opens lands where you meant.
`/` redirects to the MRU account. A signed-in non-member requesting an
account URL gets the **same 404 as a nonexistent page** — account
existence is not probeable, matching the operator-role gate.

**Inviting a teammate by keymail address** reuses the machinery already
built for sign-in confirmations (console slice 1): the owner enters a
keymail address, the console creates a single-use invite token and
delivers a **sealed link into that address's Keymail Apps inbox** — the
platform never emails anyone; the invite arrives in the mailbox the
identity itself is anchored to. Clicking it, signed in as that address,
creates the membership. Invites expire after 7 days, are revocable, and
pending ones are listed on the account page. An invite to an address that
has never signed in works: the OAuth ceremony happens first, then the
invite is accepted.

## 4. Agent

The reconcile pass (`internal/domains`) changes shape with the manifests:

- Materialize accounts from `accounts/*/account.json` — take the `id` as
  given, never assign. A malformed manifest is logged and skipped.
- App→account comes from the bucket key path, not a linkage manifest.
- Everything else (platform-domain minting, canary hosts for static apps,
  DNS/TLS stamping) is unchanged.

## 5. Migration

One deliberate pass, not a flag day — the read-fallback (§2) means the code
can land days before the data moves.

**Mapping**: `kass` → its own account (owner: paul@keymail.dev), `keymail`
→ its own account (same owner), `console` + `platform-site` + `status` →
`ops` (they are platform components, not tenant apps), `titogo` → `ops` on
the Tito deployment.

**Mechanics**, per app: create the account (console or a
`carlos accounts create` verb) → server-side copy the app's objects to the
qualified prefix (`aws s3 cp --recursive`, bytes never leave the account) →
update the console apps row and the registry routes' `account` → verify
`carlos channels` and an adopt pass resolve against the new keys → only
then delete the legacy objects.

**Verification gate before deleting anything**: every app's current channel
pointer must resolve, and one adopt pass must be a no-op, from the
qualified keys with the fallback *disabled* in a dry run.

**Then, and only then**, `PLATFORM_APPS_DOMAIN=oncarlos.com` gets set on
the flagship — so every app mints exactly one platform domain, under its
real account, with a durable sqid. That ordering is the whole reason
domains shipped inert.

## 6. Testing and guard rails

- **Registry**: accounts materialize from manifests with the given id (a
  test proves a rebuilt registry re-materializes *identical* sqids from
  the same bucket — the durability property this spec exists for);
  additive-only migrations; ops is always id 1.
- **Sqid**: existing frozen goldens still pass (the encoder is unchanged;
  only what feeds it changes).
- **Bucket keys**: table-driven over qualified/legacy paths, including
  the fallback and its removal.
- **Console**: membership gates every account-scoped route; non-member
  gets a byte-identical 404; owner-only actions refuse members; the last
  owner cannot be removed; invite tokens are single-use, expiring, and
  revocable; MRU lands correctly for the three cases (history, no
  history, no memberships).
- **Migration**: a dry-run verb reports what would move and what would
  break, and refuses to delete legacy objects while any pointer still
  resolves only via the fallback.

## 7. Rollout

1. Code lands behind the read-fallback (no behavior change).
2. Ship/adopt both deployments.
3. Create accounts; migrate kass and keymail; leave platform components
   under `ops`.
4. Verification gate; delete legacy objects; remove the fallback.
5. Enable `PLATFORM_APPS_DOMAIN` on the flagship.
6. Woodstar migrates as the first app *born* into its own account.

## 7a. Passkey step-up for sensitive actions (approved 2026-08-02)

Membership authorization answers *who you are*; it does not answer *are
you here right now*. A stolen session cookie is currently enough to
approve a CLI login, remove a member, or delete an account.

**Sensitive actions require a fresh authenticator gesture.** The route is
**fresh Keymail authentication**, not console-native WebAuthn: Keymail
already performs WebAuthn with `UserVerification: VerificationRequired`,
and identity belongs in one place per this platform's design — a console
that stored its own credentials would be a second identity system with a
second attack surface. The missing piece is a way for a client to
*demand* re-authentication: Keymail's OAuth needs `prompt=login` /
`max_age` support, which benefits every Keymail OAuth consumer, not just
this console.

**The step-up set**: approving a `carlos auth login` device grant,
removing a member, transferring ownership, deleting an account, revoking
CLI tokens. Deliberately **not** promote/rollback — those already require
the release signing key, and a passkey touch on every promotion would be
felt daily for little gain.

Honest trade-off: step-up depends on the identity provider supporting it.
Console-native WebAuthn would bind the assertion to the console's own
origin (marginally stronger against relay) and would let the platform
stand alone without Keymail — it stays a named alternative if the
platform ever needs IdP independence.

## 7b. Deleting an account is a tombstone (approved 2026-08-02)

An account can be retired once it holds no apps. Deletion is refused while
any app is homed there — an app's objects, registry routes and platform
domains are not one click's to destroy — and the ops account is never
deletable.

**The deletion happens in the bucket, and only then in the console.**
Account identity lives at `accounts/<sqid>/account.json`, and every console
start materializes from it, so emptying the console's own tables deletes
nothing durable: the next deploy re-creates the account and re-adopts the
owner the manifest names — which, after an ownership transfer, is not even
the person who deleted it. A console that cannot write to the bucket
refuses the deletion outright rather than performing a local one that
undoes itself.

**The manifest is rewritten, not removed.** `deleted_at` marks it; the id
stays spent, because `NextAccountID` takes one past the highest id any
manifest claims and a reused id is a reused sqid — a hostname already in
Certificate Transparency, in DNS caches and in somebody's bookmarks, handed
to a stranger. `owner` is cleared, so a consumer too old to know about
`deleted_at` at worst materializes an account nobody holds rather than one
it hands back to a former owner.

The split that governs every consumer of this manifest: anything that
**materializes** it must skip a tombstone (`console.MaterializeAccounts`,
`domains.Reconcile` — which also drops the registry row so the deletion
reaches every box, not just the console that performed it); anything that
**allocates** against it must still count it (`NextAccountID`). Backwards
in either direction resurrects a deleted account or reissues its identity.

## 8. Future work (named, not built)

- **Roles beyond owner/member** — read-only members, deploy-but-not-invite.
  Revisit when a real team asks, not before.
- **Per-account apps domain** — the bring-your-own
  `*.platform.company.com` from the domains spec §8 becomes an
  account-level setting once accounts exist.
- **Account-level billing/quotas** — the natural home if the flagship ever
  charges; deliberately absent now.
- **Transfer an app between accounts** — mechanically the migration
  procedure with one app; needs a UI and a domain-rehoming answer
  (platform domains would change, which is exactly what §1's durability
  work makes tractable).
