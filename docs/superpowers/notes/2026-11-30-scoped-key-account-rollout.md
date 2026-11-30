# Scoped keys bound to one account: rollout (hunt H3-M2)

Status: for the controller. Branch `sec-h3-m2-scoped-key`, fix round 2.

## What changes

A key grant now names one account. Every binary on this branch (CLI,
console, box) refuses a channel pointer or promotion record signed under a
grant that names no account (`ErrGrantUnbound`), on every read that acts on
it. Writers mint only bound grants. Older binaries ignore the field, so a
bound grant works on them as before.

Two kinds of signer produced grants that name no account:

- every console deploy-credential promote and rollback since v0.24.2
  (`deploy.<credential>`, a 5-minute grant per request);
- every `carlos release-keygen --scope` key minted before this branch.

## Why the console cannot simply go first

The console uses the same verifiers as boxes. The moment a console on this
branch rolls, it refuses every head and record last signed by one of those
grants: channel reads, the ladder check (edge to beta), pins, console
copies, fleet create, and API rollback (strict `Channel`). The next deploy to
a channel heals its head; idle channels and old records stay broken until an
operator repairs them. So the listing has to be run, and emptied, before the
console rolls as well as before boxes do.

## How big it is

Every console deploy-credential promote since v0.24.2 wrote a promotion
record under an account-less grant. So the listing is roughly every
retained version of every console-deployed app, plus the heads they lead.
Each record needs one root-key `carlos releases authorize`, and each line
whose grant is not obviously the account's own needs checking first (see
"Before you re-sign anything" below).

Choose the two-release split (last section; it would have to be built
first) instead of this order if step
1 lists more lines than the operators can check and repair inside one
maintenance window, or if any account has lines whose grant nobody can
identify quickly. Otherwise follow the order below.

## Order

Every scan below uses a CLI built from this branch in direct-store mode,
bare, with no `--account-id`. In that mode it reads every account directory
in the bucket, as the console's door does, and its clean line ("nothing to
repair: every head and promotion record in the bucket...") covers the
whole bucket. With `--account-id` it reads only the accounts named, and its
clean line names them; that is fine for a repair loop on one account, but
it is never the gate. Do not scan through a console that is not on this
branch: it lists neither records nor heads under account-less grants.

```sh
CARLOS_DEPLOYMENT_BUCKET=<bucket> CARLOS_RELEASE_PUBKEY=<pub> carlos channels digests
```

A bare report only reads and needs no key. Do dev first, then flagship.

1. **Size it, before anything rolls (the controller, live).** Run the bare
   scan. Its lines:

   - a head not bound to its account (the pointer names none, or the grant
     it was signed under names none): promote that version again, after
     the check below;
   - a promotion record not bound to its account, for any version, whether
     or not a channel names it: `carlos releases authorize`. Promoting the
     head again does not repair a record: the head is re-signed, but no
     record is written for an unchanged head;
   - a promotion record refused for another reason (another account's
     grant, a bad signature, outside its grant's window, an invalid
     payload): `carlos releases authorize`;
   - a promotion record whose build is gone: see "Records with no build";
   - a promotion record that could not be read (a store error): run the
     scan again. It ends the command with exit 1, and the scan reads clean
     only when every record was read.

   For lines signed under an account-less grant, the SIGNED UNDER column
   names the grant and its mint date.

2. **Replace or pause every old writer.** Anything still signing under an
   account-less grant after the final scan creates new lines that consoles
   and boxes then refuse.
   - Builders on a pre-branch `--scope` key: mint a replacement with `carlos
     release-keygen --scope ... --account <sqid>` and switch the builder to
     it, or pause the builder. Every box that understands grants accepts a
     bound grant, so the switch can happen now. A CLI from this branch
     refuses to load an account-less key at all.
   - Console deploy credentials: an old console mints an account-less grant
     on every deploy, and nothing but the console's upgrade changes that.
     From step 3 until consoles have rolled in step 4, pause
     deploy-credential deploys (the maintenance window).

3. **Final repair and clean scan.** With every old writer replaced or
   paused, repair what the bare scan lists, from the branch CLI in
   direct-store mode with the root key. (An older CLI's ladder promote
   treats a repeat onto a head that names an account as a no-op, so it does
   not repair a grant-unbound head.) Repeat until the bare scan reads clean.

4. **Roll consoles**, then end the deploy pause. From here the console
   mints bound grants. Run the bare scan again (direct-store, or now the
   rolled console's door, which also reads every account). It should still
   be clean; a new line means a writer step 2 missed. Find it, replace or
   pause it, and repair the line.

5. **Roll boxes** on a deployment only once its bare scan is clean (dev
   first). Boxes refuse what the scan lists.

## Before you re-sign anything

The SIGNED UNDER name and mint date identify a grant; they do not prove
whose it was. `deploy.<name>` is the deploy credential's own name
(`deploySigner`), not unique across accounts, so another account's
credential with the same name looks the same. Telling a planted head apart
by it rests on the console's per-request seeds never leaving the request.

A repair re-signs more than the head. Promote inherits the old head's
history and history digests, a rollback takes its `History[0]`, and resign
re-signs all of it. Promoting a version you trust over a planted head does
not remove the plant: the planted version becomes the root-signed rollback
target.

So for any line whose grant is not plainly the account's own builder or
one of its deploy credentials, or that nobody can identify: stop. Do not
promote, roll back, resign or authorize on that channel or version. First
verify the whole head and every version in its history: that the account
shipped each one (the version's manifest and its digest are the account's
own build) and that the account promoted each one (its audit trail and the
console's activity log). Re-sign only once all of it checks out. If any of
it does not, treat it as an incident, not a repair.

The listing and the resign plan show the grant. Promote and `releases
authorize` do not show it at signing time, so the listing is the check for
those.

## Records with no build

A line "promotion record for a build that is gone" stays in the listing,
and blocks the gate, until it is resolved. `carlos releases authorize`
cannot replace it, since there is no manifest to authorize. Two cases:

- **The build is needed** (a channel head or any history entry names the
  version, or someone expects to launch it): restore the build from where
  it was shipped from, then run `carlos releases authorize`.
- **The build was being deleted.** Version deletion (box retention's
  `DeleteVersion`) removes the manifest first and the promotion record
  last, so a record with no manifest is a half-finished delete. No CLI verb
  deletes a version, so finish it the way the delete would have: once you
  have checked that no channel head or history names the version, remove
  the object `releases/<account>/<app>/promoted/<version>` from the bucket.

## What stays open until the listing is empty

The write verbs' read of the head they replace (`verifyPredecessor`) still
accepts a head under a grant that names no account. This is what lets
promote, rollback and resign repair such a head, and it stays until the
listing is empty on dev and flagship. Remove it then, in a follow-up (Fable
P3).

Until then, or until a root key rotation, anyone holding a scoped key
minted before this branch (a lapsed one too, by backdating `promoted_at`)
keeps this path. With bucket write access they can plant a head in another
account. Boxes and consoles refuse to act on it, but the write verbs copy
from it: resign, fast-track and `accounts migrate` re-sign its version and
history; an ordinary promote inherits its history and history digests; a
rollback takes its `History[0]`. The check in "Before you re-sign anything"
is the operator's defence meanwhile.

Inventory of those keys: the SIGNED UNDER names in the step 1 scan on
dev and flagship, plus whatever the operators recorded when they minted
`--scope` keys. Nothing in the bucket lists a grant that no longer signs
any object there, so a key that signed nothing still present is known
only from the operators' own records.

## A two-release split (described, not built)

The refusal is one branch in one function: `Grant.allowsAccount` returning
`GrantUnboundError` when `g.Account == ""` (plus the matching check in
`ScopedSigner`). A split would be:

- **Release N:** that branch accepts. Writers mint bound grants, bound
  grants are checked for their account everywhere, and the listing ships.
  The listing must still name account-less grants, so it needs its own
  predicate, separate from the refusal.
- **Release N+1:** the branch refuses, as this branch does now.

The switch has to be compiled in. It must not be an environment variable
or config a box reads, since that would give a way to weaken the check.

The cost is that the cross-account hole stays open through all of release
N, for every pre-branch scoped key and every old deploy-credential head:
an old key, lapsed or leaked, still signs for any account. It also takes a
second release and a second full roll. The gain is that no console ever
refuses a live head. Once N is on consoles, deploys mint only bound grants,
so the listing only shrinks and can be emptied at leisure before N+1.
