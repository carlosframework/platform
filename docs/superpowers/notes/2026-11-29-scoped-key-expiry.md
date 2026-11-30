# Scoped release keys: expiry and revocation on boxes (hunt H3-M2, second half)

Status: open, for Paul. Branch `sec-h3-m2-scoped-key` fixes the first half
(a scoped key now signs for one account) and leaves this half alone.

## The problem

A grant's expiry is checked against the pointer's own `promoted_at`
(`Grant.allowsRung`, spec §5), and the key's holder writes `promoted_at`. A box
cannot tell when a signature was made. So the holder of a lapsed or leaked
scoped key can still sign today a pointer dated inside the grant's old
window, and it verifies on every box for good. The hunt witness is
`TestHunt_H3_M2_LapsedScopedKeyStillSigns` (skipped on this branch, pointing
here).

What limits it today:

- Since this branch, the key reaches only its own account, and never stable.
- A box's floor (watermark, hunt H3-M5) refuses a pointer not newer than the
  one it last took. A backdated pointer has to be dated after the channel's
  current head, so any promote made after the grant lapsed shuts it out on
  boxes that saw that promote. A fresh or replaced box has no floor.

What any fix has to respect:

- Console deploy credentials mint a 5-minute grant per request
  (`deployGrantTTL`), and their pointers must keep verifying for as long as
  they are heads. A wall-clock expiry would take them dark after 5 minutes.
- Adoption checks the head again on every pass, so a pointer that stops
  verifying takes running routes dark.
- No new per-box polling (the S3 request-cost rule).
- A bucket writer can delete or roll back anything a box does not hold a
  floor for.

## Options

None is built. Paul decides.

**A. Wall-clock expiry plus a root re-sign.** Boxes refuse a scoped pointer
or record once `now > expires_at` plus a grace period. This does enforce
expiry on boxes. Its costs:

- Before each grant runs out, the root key has to re-sign every head that
  grant signed, and every promotion record a box still needs (records of
  versions in a head's history, or launched by rootfs, proof binding,
  console copies or fleet create), not only heads.
- A re-sign has to stamp later than the head it replaces (strict
  ordering), which moves bake and floor reasoning.
- It needs a plan for a missed renewal. If the sweep does not run in time,
  heads and records go dark and running routes lose their channel.
- A direct-mode deployment with no console has nothing to run the sweep,
  so its scoped heads go dark.

**B. A revocation list in a root-signed object boxes already read.** Add
`revoked_grants` (scoped public keys) to an object every box already
verifies and holds a floor for each pass (the system pointer, say). Boxes
refuse any pointer or record signed by a listed key, whatever its date. No
new reads. This enforces explicit revocation, but only if every admission
path checks it. A design would have to say, for each path:

- rollback of the object carrying the list (its floor must stop a writer
  replaying an older list without the key);
- what a box does when the object is missing or unreadable (refuse, or
  keep its last list);
- a fresh box's bootstrap, which has no floor and no last list;
- old verifiers, which ignore the field and keep accepting a revoked key
  until they upgrade.

It does not expire anything: a lapsed key nobody listed keeps signing.
Other costs: a box sees a revocation only when that object is next
published; app trust starts depending on the system channel; and heads
under a revoked key must be repaired before it is listed, or they go dark.

**C. Scoped keys stay inside the console.** Customers' CI uses deploy
credentials (console service tokens with rungs, revocable in the console
database, in use since v0.24.2) instead of `release-keygen --scope` keys,
and boxes cap a grant's life (`expires_at` minus `minted_at`) at a few
minutes on verification. Today `maxGrantTTL` is 365 days.

C does **not** close the lapsed-key finding on boxes. The cap bounds the
length of a grant's window and nothing else; it says nothing about when a
signature was made. Anyone who copies a 5-minute seed can sign tomorrow
with a `promoted_at` inside yesterday's window, and a fresh box accepts it.
Deleting the deploy credential does not invalidate what its seed signs.
Nor can boxes tell that a short grant came from the console: a short grant
minted by hand with the root key verifies the same.

What C does is reduce exposure. It assumes the per-request seeds never
leave the console's request (they are not stored or logged); if that holds,
no long-lived scoped secret exists to lapse or leak. Costs: `release-keygen
--scope` stops working for CI (self-hosted direct mode would sign with the
root key or run a console), and heads and records signed under long grants
need the same repair as this branch's account-less grants before boxes
roll. If C is chosen, that repair can run together with this branch's so
it is done once.

## In short

- A enforces expiry, at the cost of a re-sign sweep over heads and records
  and a plan for when it misses.
- B enforces revocation of keys someone lists, if every admission path
  checks it; it does not expire unlisted keys.
- C removes the long-lived secret but enforces nothing on boxes by itself.

## Questions for Paul

1. Can customers' CI move to deploy credentials (C), or do scoped keys have
   to keep working outside the console?
2. Is box-enforced expiry (A) or revocation (B) needed on top, and if B, is
   a revocation that lands with the next system publish fast enough?
