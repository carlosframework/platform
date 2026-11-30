# Secret envelopes: retiring v1 (hunt H3-M3)

Branch `sec-h3-m3-envelope`, 2026-11-29 (round 2: 2026-11-30).

## The problem

A v1 secret envelope carries no binding, so a box opens it under any
account's config. Anyone who can read the bucket and write their own app's
config could copy another tenant's v1 envelope into their app, and the box
would decrypt it into their environment. v2 (bound to account and app with
GCM associated data) has existed since v0.23.0, but every deployment still
wrote v1: the switch (`CONSOLE_SECRETS_ENVELOPE_V2`) was on nowhere.

## What this branch does

1. **Every seal is v2.** `appconfig.Seal` always binds. The console names the
   account on every app (`secrets_account`), so the CLI and the settings page
   seal v2 too. CLI direct-bucket mode seals v2. The console switch is
   retired: a value left in the environment is logged and ignored.
2. **The config store keeps a v1 envelope only where it already sits.** Every
   manifest write through a door (`applyAtExpecting`,
   `applyEnvironmentOwned`) refuses a secret whose envelope `Open` would read
   as v1, unless it is byte for byte the value already stored under that
   name in that bundle. A copy into another app, another bundle, another
   name or an instance layer is refused, and so is a fresh v1 from an old
   CLI. The console door answers with its existing `sealed-old` refusal.

   **One exception: environment forks.** `ForkEnvironment` writes the new
   bundle directly, so it copies a v1 secret from the source environment
   into the new one unchanged. The copy stays in the same account and app,
   under the same name (`TestForkStaysInItsOwnAccountAndApp`), so it crosses
   no tenant boundary: the envelope already opened for that app. The sweep
   below re-seals it with the rest.
3. **Boxes still open stored v1 envelopes** for the config they sit in. No
   secret is lost.
4. **`carlos accounts migrate` refuses an app with v2 secrets.** The migration
   copies config bundles byte for byte and then stamps the new account on
   the app's routes. A v2 secret is sealed to the old account, so after the
   move it would not open and the app's config would stall.
   - Before writing anything, the verb reads every bundle it will copy
     (default, environments, instance layers) once, and checks those bytes.
     If any holds a v2 secret it names them and stops, with source and
     destination untouched.
   - The copy then writes exactly the bytes it checked and never reads the
     source config again, so a v2 secret set while the migration runs cannot
     slip into the copy.
   - The refusal says how to remove each secret from the object that holds
     it: `carlos secrets unset` (with `--environment` for an environment)
     for a bundle under `apps/<account>/<app>/`. That command cannot edit
     a legacy, account-less bundle (`apps/<app>/…`, taken with
     `--from legacy` or beside the qualified keys), and no command sets or
     removes a var in one instance's layer, so for those it names the
     object and says an operator must edit it by hand. Then migrate, and
     set the secrets again under the new account.
   - **Migrate in a quiet window.** A config change made at the source while
     the migration runs is not in the copy. After the copy the verb reads
     each bundle it copied once more: one that changed or is gone is listed
     with advice to make those changes again under the new account; one it
     could not read is listed apart, to compare by hand. This sees only the
     bundles it copied, at the moment it re-reads each: a bundle created
     during the migration, or a write after that re-read, is not reported.
   - Re-sealing during the move would need the deployment's private key,
     which the CLI does not hold, so it is not built.

This closes the finding's attacker: after the console rolls, no door accepts
a v1 envelope it did not already hold.

## Rollout gate

v2 can only be opened by boxes on v0.23.0 or later. Both writers in this
branch produce v2 unconditionally: the console, and the CLI in
direct-bucket mode (which talks to no console and checks nothing).

- **Before the console rolls, and before anyone uses this release's CLI in
  direct-bucket mode,** every box that renders platform-app config must be
  on v0.23.0 or later: dev, flagship, Tito, devboxes, every fleet, and any
  offline or replacement box that may come back.
- **No rollback below v0.23.0** on any of those boxes after that.

Nothing in code enforces this. Suggested release-kit line:

> H3-M3 reader floor: every box that renders app config (dev, flagship,
> Tito, devboxes, every fleet, offline and replacement boxes) reports
> v0.23.0 or later. Checked before rolling the console or handing out the
> CLI; no box rolled back below it.

## What is left

- v1 envelopes already stored stay v1 until their owners set them again.
- A v1 envelope copied into another app **before** the console rolls is
  indistinguishable from that app's own.
- Someone with direct bucket write can still plant a v1. They are past every
  door anyway.

Closing these needs boxes to refuse v1, which needs every stored v1 gone
first.

## Options for the sunset

| Option | Data loss | Closes the residual | Cost |
|---|---|---|---|
| A. Refuse v1 on boxes now | Every v1 secret stops rendering, and each app's whole config stalls | Yes | Unacceptable |
| B. Wait for owners to re-set secrets, then refuse v1 | None, if we wait until the count is zero | Eventually; may never reach zero | A keyless count of v1 envelopes per app |
| C. One-time re-seal sweep, then refuse v1 | None | Yes | A tool run where the deployment private key already lives (a box) |
| D. Pin each stored v1 with a MAC keyed from the private key | None | Yes | Same key handling as C plus a new format; no benefit over C |

## Recommendation

**C, after this branch has rolled.** A sweep, run once on a box that holds
`CARLOS_SECRETS_KEY`, walks every bundle (default, environments, instance
layers).

- **Tenant-set secrets only.** It skips secrets the console issues itself:
  the relay identity (`CARLOS_RELAY`), mail (`CARLOS_MAIL`), store and
  scan-key secrets. The console checks those against the digest of the
  envelope it last wrote (`relayenv.go:125`, `relayops.go:2397`), so a
  re-sealed one would read as not current and be reissued anyway. Let the
  console reissue them.
- **Quietly, keeping `SealedTo`.** For each tenant-set v1 envelope sealed to
  the deployment key, it opens the envelope and writes the v2 re-seal for
  that same (account, app) at the bundle's etag. The rendered bytes are
  identical, so no unit restarts. The bundle's version does change, so a
  settings save or a `--if-version` write that was in flight at the time
  will conflict and has to be retried. Run it when that is acceptable.

### Duplicates are leads, not proof

Before re-sealing, the sweep lists every v1 envelope found byte for byte in
more than one (account, app). v1 envelopes come from fresh randomness, so a
duplicate was copied from somewhere. That makes the list a set of
candidates to investigate, not proof of an attack, and not a complete set:

- **`accounts migrate` duplicates legitimately.** It copies an app's config
  to the new account and leaves the source in place. Reconcile each
  duplicate against the migration history before treating it as suspect.
- **A planted copy can be a singleton.** If the victim has since rotated or
  unset the secret, the attacker's copy is the only one left, appears on no
  list, and the sweep re-seals it as the attacker's own v2.
- **If bucket versioning is on,** also compare against noncurrent versions
  of every bundle, which still hold rotated originals. If it is off, the
  singleton case cannot be detected and has to be accepted.

The sweep does not re-seal listed duplicates. Paul decides what happens to
those secrets.

### Box-side refusal

Ship v1 refusal in `appconfig.Open` one release after a keyless count of v1
envelopes reads zero on every deployment. The same release deletes
`SealUnbound`, the CLI's v1 fallback for old consoles, and the `bound`
parameter of `NewSealer`.

Implemented now: steps 1 to 4 above (the safe part, which needs no
decision). Not implemented: the sweep and the floor. Both need Paul to
decide who runs a tool with the deployment private key, and when.

## Not bound: the variable name (deferred)

v2's associated data is (account, app), not the variable name. Deferred
because a name swap stays inside one app and one tenant, while a v3 would
cost another reader-first rollout for no tenant boundary gained.
