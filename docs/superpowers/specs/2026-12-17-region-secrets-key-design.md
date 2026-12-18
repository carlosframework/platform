# Region secrets key: a region's box opens only what was sealed for its region

Status: DRAFT rev 3, 2026-12-17. Built on branch
`one-platform-p9-region-secrets-key`. Rev 2: Astra round 1 (two P1, four
P2 fixed; two P3 listed in §8). Rev 3: Astra round 2 and Paul's two
rulings of 2026-12-17: no refusal names a secret, to anyone (§2), and the
fleet history check takes only whole evidence, with region key history a
hard switch-on blocker (§8.12, §11). Awaiting review round 3. Discussion:
amadan carlos/platform #202, requirement R2.

**Not switched on anywhere, and not to be: `CONSOLE_REGION_SECRETS_PUBKEYS`
must not be set in any environment until region key history is built
(§11, "Before region keys are turned on").** A deployment without it behaves
exactly as before.

## 1. Why

A deployment has one secrets keypair. Every platform app's secrets are
sealed to `CARLOS_SECRETS_PUBKEY`, and every box that should run those apps
holds `CARLOS_SECRETS_KEY`. Giving a box in a second region that key gives
it every app's secrets in the deployment, whether or not the app ever runs
there. A region box in another jurisdiction, or with another operator, is
then as trusted as the home boxes.

Today the choice is all or nothing: a region box either holds the
deployment key, or it holds none and the region is ineligible for any app
with a secret (`regioncandidates.go` compares each box's published
fingerprint with the deployment key's and marks the region
`no_secrets_key`).

This design gives a region a keypair of its own. The region's boxes hold
only that key. It opens the secrets of the apps that named the region, and
nothing else.

## 2. Invariants

Mirrors the fleet secrets key design's split (2026-10-29, §2.1).

**R1, confidentiality (hard).** The private key of region R opens a secret
of app X only if X's instances manifest named R when the secret was sealed.
Three things hold it:

- The only further keys a console sealer seals to are the ones
  `appSealRegions` returns, read inside `chooseSealKey`, which the seal
  guard test pins as the one place a sealer's keys are chosen.
- The config PUT stores a client's further envelopes only when they are
  filed under exactly those keys' fingerprints (`configCheckSealedAlso`).
  This is a check of labels and shape; see the boundary below.
- A region key is none of: the deployment key, another region's key, a key
  any fleet registered, now or ever. `checkRegionSecretsKeys` and
  `checkRegionKeysAgainstFleets` refuse at console start, the second against
  every fleet owner record in the bucket (its `secrets_key_fps` is
  append-only, so a replaced key and a deleted fleet's key count) and the
  registry's rows. The fleet key door refuses the other order, a region's
  key registered as a fleet's.

  For a deleted fleet the owner record is the only evidence left of a key
  it held, so the start check takes a record only as whole evidence
  (`fleetOwnerHistory`). Each of these stops the start: a list or a read
  that fails; a record that was listed and is gone at the read; a record
  that does not name its own fleet and account, `null` and `{}` among them;
  a fingerprint that is empty, malformed or listed twice; a field the
  record does not have; a registry row holding a key its record does not
  list, or with no record at all. The identity rule is the console's own
  (`fleetOwnerNamed`, shared with `fleetOwnerRecorded`) and the rest is the
  write boundary's judgement of the same body
  (`hostops.ClassifyMutation`), so the check accepts exactly what the
  console could have written. A record that lists no key, for a fleet whose
  row holds none, is a fleet that never registered one, and passes.

  What this bullet does NOT cover is a key that an earlier configuration
  gave to another region. The console keeps no history of region keys, so
  R1 is hard only once that history exists. That is why the variable must
  not be set yet (§8.12, §11).

**The trusted-sealer boundary.** R1 is a guarantee about what the console
seals and what an honest CLI seals on the console's word. It is not a
guarantee about ciphertext a client makes:

- The PUT sees fingerprint labels and envelope structure. It cannot tell
  which key a client's ciphertext was sealed to, nor that a further
  envelope holds the same value as the primary. A client that holds a
  plaintext can seal it to any key it likes; it could as easily send the
  plaintext anywhere. What the check buys is that an old CLI and an honest
  mistake are caught, and that the stored set of declared recipients is the
  set the app names.
- A box is handed only the envelope filed under its own key's fingerprint,
  else the primary. An envelope filed under another key's name is never
  offered to it (`EnvelopeFor`). A mislabelled envelope fails closed on the
  box it was filed for.
- CSB2 binds account and app, not the variable's name. Someone who can
  write an app's config can move an envelope from one variable to another
  of the same app, for the primary envelope and the further ones alike.
  That is how CSB2 has always been; binding the name would change the
  format for every sealer and opener, so it is left to the PQ format work
  (§8, §10).

**A refusal names nothing outside the caller's scope (hard).** Held the
simple way: no regional refusal names a secret, to anyone. The create door
and the set-environment door say how many of the instance's secrets lack
the region's copy and that an operator can list them. There is one sentence
for every caller, the check returns a count and never a name
(`regionStale`), and the doors take no principal, so there is no per-caller
branch to get wrong. Names come only from the config GET
(`carlos secrets list`), under its own read check. Rounds 1 and 2 each
found a caller the per-caller rule missed (a team outside its scope, then
an `Instance` credential), which is why the rule was removed and not
repaired.

The config PUT's refusals still say the variable the request itself set
(`<K> is not sealed for region ...`). That is the caller's own input handed
back, as every other config refusal does, and tells them nothing they did
not send.

**R2, availability (best effort).** A secret of an app that names region R
should carry an envelope for R's key. One sealed before the app named R, or
before R had a key, has none, and R's box then refuses the instance (the
existing config guard, `cannot_open`). The create door refuses up front
where it can see that; the box's guard is the last line.

**Backwards compatibility (hard).** The deployment key stays the first
recipient of every platform secret. Everything that opens today still
opens, with the same key, from the same field. The home region never has a
key of its own.

## 3. Region keys are console configuration

`CONSOLE_REGION_SECRETS_PUBKEYS=uk=<base64>,de=<base64>` on the console.
Each value is the `CARLOS_SECRETS_PUBKEY` line of a `carlos secrets genkey`
run for that region. The private half goes in the `host.env` of that
region's boxes as `CARLOS_SECRETS_KEY`, and nowhere else.

The console refuses to start (`checkRegionSecretsKeys`) when the variable
is set and any of these holds: there is no deployment key; a code is the
home region, is not a region code, or is a `fleet/` placement; a key does
not parse; a key is the deployment key; two regions share a key.

Operator configuration is the trust root on purpose. A box's
self-published fingerprint is never used to choose a key to seal to: a box
could publish any key. The console publishes the fingerprints it holds in
`control/moves-console.json` as `region_secrets_key_fps` (public halves
only), for direct-mode checks.

A region key that a fleet registered, now or ever, also stops the start
(§2). That check lists `accounts/` in the bucket once per start, and only
on a console that has region keys.

The console does not record which region a key was given to on an earlier
start, so it cannot tell that a key has moved from one region to another,
or that a retired region key came back as something else. An operator rule
("never reuse a region's key") is not enough for a hard guarantee, so this
is a switch-on blocker: §8.12 and §11.

## 4. One secret, more than one envelope

`appconfig.Var` gains `SealedAlso map[string]string` (JSON `sealed_also`):
fingerprint of a further key, to a CSB2 envelope of the same value bound to
the same account and app. `Envelope` and `SealedTo` are unchanged and still
name the deployment key.

- `Sealer` takes further keys (`NewSealer(pub, binding, bound, also...)`)
  and fills `SealedAlso` with one `SealBound` each. It drops a nil key, a
  repeat, and the primary key. An unbound sealer takes none.
- A box opens with `OpenVar(keys, binding, var)`: the envelope filed under
  its own key's fingerprint when there is one, else `Envelope`. When that
  fails and the claimed recipient is another key, the error is a
  `RecipientMismatchError` naming both fingerprints. `RenderEnv`, the config
  ack and `secretstatus` all go through it.
- The store refuses a manifest whose further envelopes are malformed
  (`CheckSealedAlso`, run in `putManifestAt`): secret vars only, at most 16,
  each key a fingerprint other than `SealedTo`, each value exactly a CSB2
  envelope with a non-empty payload.
- `Digest` covers the further envelopes, sorted, and is unchanged for a var
  with none.

Each further envelope is bound (GCM additional data) to the account and
app, so a region box cannot open one copied under another app's config.

Why copies and not one key per app: an app with instances in the home
region and in uk must be readable by both key holders. Keeping the
deployment key as primary is what makes the change additive.

## 5. Where sealing happens

**Which regions.** `appSealRegions(account, app)`: the regions in the app's
instances manifest allow-list (`apps/<account>/<app>/instances.json`
`regions`, written by `carlos instances enable --regions`) that have a
registered key. No manifest, or an empty list, is none. The manifest is
read only when the console has region keys. A read failure is an error, not
"none".

**Console seals.** `chooseSealKey` adds those regions' keys for an app
placed nowhere; `sealKeyFor` passes them to `NewSealer`. Every
console-minted credential (store, mail, relay and the rest) therefore gets
the copies with no change at its call site. A fleet-placed app gets none:
its fleet key is its only recipient.

**Config GET.** `secrets_region_keys: [{region, pubkey, fingerprint}]`, the
sealer's own further keys, so a client is told to seal to exactly what a
console seal would use. Each secret row gains `missing_regions` when it
lacks an envelope for a region the app names.

**Config PUT.** Accepts `sealed_also` per var. For an app placed nowhere,
the set of fingerprints must equal the set `appSealRegions` returns: a
missing one is refused (an old CLI would store a secret the region's box
cannot open), an extra one is refused (R1). For a fleet-placed app any
`sealed_also` is refused. A console with no usable deployment key has no
region keys; it accepts the primary envelope as it always has and refuses
any `sealed_also`. These are checks of labels and shape (§2, the
trusted-sealer boundary).

**CLI.** `carlos secrets set` in API mode seals one further envelope per
served region key, computes each fingerprint itself, and prints one line
saying so. A terminal `CARLOS_SECRETS_PUBKEY` replaces the first key only.
Direct-bucket mode holds one key, so it refuses an app whose manifest names
a region listed in the console record, and refuses when it cannot read
either. `carlos secrets list` prints one line per region some secret is not
sealed for.

**Diagnostics.** `carlos secrets fingerprint --pubkey <key>` prints the
fingerprint of a public key. Run it with the value the console holds for a
region and compare with `carlos secrets fingerprint` on the box.

## 6. Eligibility and the create door

- `regionCandidatesKeyed`: a box in a region with its own key must publish
  that key's fingerprint; a box in any other region must publish the
  deployment key's, as before. A region whose boxes still hold the
  deployment key after the console is given a region key for it is
  `no_secrets_key`, which is the safe direction.
- The create door, for an app placed nowhere, refuses an instance (and each
  of its replica regions) in a region with its own key when:
  - the app's region list does not name the region. An empty list lets an
    app run anywhere, but nothing would seal its later secrets for that
    region. The list is an operator's to change (the signed-in CLI refuses
    `--regions`), so the refusal sends the caller to the people who run
    the platform and names no command; or
  - a secret the instance would read has no envelope for the region.

  What the instance would read is the view a box renders, from the code a
  box renders with (`appconfig.LoadMerged`): the default bundle, a named
  environment over it, or an owned environment alone. So an instance bound
  to an owned environment is not refused for a default-bundle secret it
  never reads. The environment is the record's final one: the check runs
  after the private-storage policy has derived an environment from the
  host, beside the owned-environment binding check (whose refusal comes
  first) and before anything is provisioned. An environment that does not
  exist yet reads as the default.

  The refusal says how many secrets lack the region's copy and names none
  of them, whoever asks (§2).

  The check (`regionKeyCreateRefusal`) asks for every kind of instance, a
  static one included, so there is one rule. That over-refuses a static
  site in a keyed region for an app with stale secrets; the message's fix
  works for it too.
- `carlos instances set-environment` asks the same of the environment it
  is about to bind, for an instance already in a keyed region.

## 7. Moves

Refused up front, both live and offline, when either end is a region with
its own key. A move's archive is sealed on the source to its own key, and
the env report is keyed from the secrets key on both ends
(`moves.ReportKeyFromSecrets`); two boxes with different keys cannot hand
an instance over. Create the instance in the region instead.

## 8. Limits of this slice, and follow-ups

All fail closed.

1. Moves into or out of a keyed region: refused (§7). Follow-up: seal the
   archive to the destination's key.
2. The HA and claim executor (`hostops` `SecretsKeyFP`) and
   `selectMoveBoxes` still compare with the deployment fingerprint only, so
   a keyed region is ineligible there.
3. The browser settings form cannot seal further envelopes in the page, so
   secret editing is off for an app that needs them, with a line pointing
   at the CLI.
4. Rootfs image keys (`apiimages.go`) are stored as one sealed string and
   get no copy. A rootfs app with an image key cannot start in a keyed
   region.
5. Granularity is the app: every bundle of an app that names uk gets uk
   envelopes on new seals, including environments bound only to home
   instances. Follow-up: narrow by environment.
6. No reseal tool. When an app starts naming a region, set its secrets
   again and rotate console-minted credentials. PQ slice 3's `reseal` is the
   natural place (§10).
7. Removing a region from an app's list while it has instances there is not
   refused; later seals then lack the copy and the box's guard refuses at
   the next start. `secrets list` stops flagging it. Follow-up: refuse the
   narrowing, or count instance records.
8. Other doors that place an instance in a region (sidecars, region
   default, the region picker) rely on the candidates check and the box's
   guard, not the up-front stale check. So does a rebind to no environment.
9. Adding a region to an app's list is an operator step with no door of its
   own. Store-mode `carlos instances enable` writes a whole new manifest
   and has no flag for `moves` or `updates` (§11). Follow-up, wanted before
   the first switch-on: an operator door that adds or removes one region
   and keeps the rest of the manifest.
10. The infrastructure module has no variable for
    `CONSOLE_REGION_SECRETS_PUBKEYS` yet; the README names it.
11. Removing a region's key from the console leaves `sealed_also` entries
    for it in stored config. They are inert ciphertext for a key the
    console no longer names; the PUT check then refuses to carry them
    forward on a re-set, which is right.
12. **Region key history. Not built in this slice, and a hard switch-on
    blocker (§11).** The console keeps no history of region keys. A key
    moved from one region to another gives the second region's boxes every
    secret sealed for the first, for apps that never named the second. A
    retired region key registered later as a fleet's gives a customer's
    boxes the same. Neither is caught today, because the only evidence is
    configuration that has since changed. The follow-up, its own slice with
    its own spec section and review:
    - Persist region to fingerprints, append-only, the way a fleet owner
      record keeps `secrets_key_fps`. Write a key's entry before the key is
      first used to seal. Start the record before the first activation, so
      there is nothing to migrate.
    - Enforce it at console start: refuse a configuration that gives a
      region a key any other region ever held, or that any fleet ever
      registered, judged against the record and not only the variable. A
      record that cannot be read, or is not whole, stops the start, by the
      rule §2 sets for fleet owner records.
    - Enforce it at fleet key registration (`registerFleetSecretsKey`):
      refuse a key any region ever held, one no longer configured included.
    - Then a start-time comparison with the fingerprints the region's boxes
      publish.
13. An envelope does not bind its variable's name (§2). Follow-up with the
    PQ format.

Review round 1, P3, listed and not fixed:

14. The home-region check at start reads `cfg.HomeRegion`. In claim mode the
    effective home can come from the hibernation region
    (`dbClaimHomeRegion`); use the same calculation.
15. An app that names more than 16 keyed regions passes the start checks
    and then cannot store a newly sealed secret (`MaxSealedAlso`). Refuse
    the count before sealing or provisioning.

Review round 3, P3, listed and not fixed:

16. On create and environment rebind, `cmp.Or` evaluates both arguments.
    A refused binding still triggers regional manifest and configuration
    reads. Return on the binding refusal before making those reads
    (`internal/console/apiinstances.go`, lines 2527 and 3364).

## 9. Copy

Paul approved all 35 strings from this section and the code at `e7d40b8fc`
without edits on 2026-12-18 (copy review `hytqkttlgbvh45yqcbgd3no2ri`).
All are plain sentences with no key material.

| Where | String |
| --- | --- |
| `secrets set` | `also sealed for region uk, which has its own secrets key` |
| `secrets set`, several | `also sealed for regions de, uk, which each have its own secrets key` |
| `secrets list` | `! not sealed for region uk: A, B. set them again with carlos secrets set` |
| `secrets fingerprint --pubkey` | `that public key has fingerprint sha256:...` |
| `secrets fingerprint --pubkey`, bad key | `that is not a valid secrets public key. it is the CARLOS_SECRETS_PUBKEY line carlos secrets genkey prints` |
| `secrets set`, console with no account | `the console names region secrets keys but no account to bind them to, so nothing was sealed. upgrade the console` |
| direct `secrets set` | `<app> can run in region <r>, which has its own secrets key, and a direct write cannot seal for it. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR in your terminal and run carlos secrets set through a signed-in console` |
| direct `secrets set`, unreadable | `cannot check this bucket for region secrets keys, so nothing was set. check your access to the bucket and run the command again` |
| config PUT, missing | `<K> is not sealed for region <r>, which <app>'s instances can run in and which has its own secrets key. upgrade the carlos CLI and set <K> again` |
| config PUT, extra | `<K> was sealed to a key that is not one of <app>'s. unset CARLOS_SECRETS_PUBKEY in your terminal and set <K> again` |
| config PUT, fleet app | `<K> was sealed to more keys than <fleet>'s boxes hold. upgrade the carlos CLI and set <K> again` |
| create door, not named | `region <r> has its own secrets key, and <app> is not set up to run there. ask the people who run your platform to add <r> to <app>'s regions` |
| create and set-environment doors, stale, every caller (new in rev 3; replaces the two rev 2 sentences, which named secrets or branched on the caller) | `region <r> has its own secrets key, and <n> of <app>'s secrets are not sealed for it. an operator can list them with carlos secrets list. set them again with carlos secrets set, and rotate any credential the platform made (carlos store rotate, carlos email rotate)` |
| the same, one secret | `region <r> has its own secrets key, and 1 of <app>'s secrets is not sealed for it. an operator can list them with carlos secrets list. set them again with carlos secrets set, and rotate any credential the platform made (carlos store rotate, carlos email rotate)` |
| create door, unreadable | `could not read the config to check <app>'s secrets for region <r>. try again` |
| move doors (MV-N530) | `region <r> has its own secrets key, and an instance cannot be moved into or out of such a region yet. create the instance there instead` |
| settings page | `This app runs in a region with its own secrets key, so set its secrets with carlos from your terminal. Regular settings still work.` |
| README, the variable's entry (operator; new in rev 3) | `do not set this yet, in any environment. It is blocked until the console keeps a history of which keys each region was given and enforces it at start and when a fleet registers a key. Without that history, a key moved from one region to another gives the second region's boxes the first region's secrets, and nothing notices.` |
| console start (operator) | the five `CONSOLE_REGION_SECRETS_PUBKEYS: ...` refusals in `checkRegionSecretsKeys`, and the two in `checkRegionKeysAgainstFleets` (a key a fleet registered; a check that could not run, which names the record and why it was not taken) |

## 10. Post-quantum secrets (PQ envelope design, 2026-12-06)

- Region envelopes are CSB2 to P-256 keys, the same choice that design's
  decision 8 makes for fleet keys. A region has no KEM key in this slice.
- PQ slice 2 changes the primary recipient and format through its
  activation record. It touches `Envelope` and `SealedTo` only;
  `SealedAlso` is independent of the primary's format, and `CheckSealedAlso`
  pins the copies to CSB2 until a slice says otherwise.
- The shared seams are `Sealer` / `sealKeyFor` on the console, the config
  GET's key advert, and `EnvelopeFor` / `OpenVar` on the box. A PQ slice
  that adds a sealer path must go through `sealKeyFor`, and then gets the
  copies for free.
- PQ slice 3's `reseal` and any format-aware reconciler must carry
  `SealedAlso` through (re-seal each copy, or keep it), or a region loses
  its envelopes on the first reseal.
- `Var` is no longer comparable with `==` (it holds a map). Use
  `Var.Equal`. PQ slice 1b is plan-only today (`origin/pq-slice1b-plan`);
  its code will need this.

## 11. Switching it on

### Before region keys are turned on

**Do not set `CONSOLE_REGION_SECRETS_PUBKEYS` in any environment yet: not
on a dev console, not on the flagship, not on a self-hosted one. It is
blocked on region key history (§8.12), which this slice does not build.**
Both conditions below must hold first, on every console of the deployment.

1. **The console must persist which keys each region was ever given.** A
   record of region to fingerprints, append-only, written before a key is
   first used to seal. Today the console knows only the keys in its current
   configuration.
2. **That history must be enforced at console start and at fleet key
   registration.** Start refuses a configuration that gives a region a key
   another region ever held or a fleet ever registered. The fleet key door
   refuses a key any region ever held, one no longer configured included.

Until both hold, R1 is not a hard guarantee. Moving a key from one region
to another, by mistake or to save a step, hands the second region's boxes
every secret sealed for the first. Nothing in this slice can see that it
happened. **Do not work around it with an operator rule, a runbook line or a
one-off check of the current configuration.** The history has to start
before the first activation, so that there is never a key the console
sealed to and has no record of.

This slice merges dormant. With the variable unset the console reads no
manifest for it, makes no extra request at start, and writes nothing new
(`TestNoRegionKeysIsUnchangedE2E`). Record the release that carries the
history here when it lands, and only then schedule the first region.

### Order for one region

Nothing changes until an operator sets `CONSOLE_REGION_SECRETS_PUBKEYS`,
which the section above forbids for now. The switch-on date for the first
region is the day the uk box gets a key of its own, which is Decision 2 of
the one-platform plan and Paul's call, and cannot come before the history.

Order for one region, with instances already running there under the
deployment key:

0. Check the blocker above is lifted: the console runs a release that
   persists and enforces region key history.
1. `carlos secrets genkey` for the region. Keep the private half for
   step 5. A new pair for every region, every time: never a key another
   region or a fleet has held.
2. Give every app that runs there the region in its list. This is an
   operator step, in store mode: the signed-in CLI refuses `--regions`,
   and there is no console door for it yet (§8.9). Store-mode
   `carlos instances enable` writes a whole new manifest, so read the app's
   current one first (`apps/<account>/<app>/instances.json`) and restate
   every setting it holds: domain, pool, channel, seed, private storage,
   store versioning, and the full region list with the new region added.
   The command has no flag for `moves` or `updates`. For an app whose
   manifest carries either, do not use it: wait for the door in §8.9.
3. Set the console's `CONSOLE_REGION_SECRETS_PUBKEYS` and restart it. The
   region becomes ineligible for new placements (its boxes publish the
   deployment key), and running instances keep running.
4. Set those apps' secrets again and rotate their console-minted
   credentials. `carlos secrets list` shows what is left.
5. Put the region's private key in its boxes' `host.env` and restart
   `carlos-edge` (a bare restart costs about 11 seconds of tenant downtime
   on that box). The region is eligible again, and the boxes can no longer
   open any other app's secrets.

Step 5 before step 4 stops those instances at their next start. Rolling
back is step 5 undone, then step 3 undone; stored `sealed_also` entries are
harmless.

Both the console and the boxes must run a release with this change before
step 3: an older box ignores `sealed_also` and tries `Envelope` with the
region key.

## 12. Tests

- `internal/appconfig/sealedalso_test.go`: sealing to further keys; a
  region key opens only what was sealed for it; the copy keeps the app
  binding; the deployment key reads as before; `CheckSealedAlso` refusals;
  the store's refusal; `CanProvideConfig` and `RenderEnv` per box.
- `internal/console/regionsecrets_test.go`: parsing and start refusals; the
  seal choice per app; fleet apps; the fleet key door; config GET and PUT;
  candidates per region key; the create door's refusals, replicas
  included; the move refusal; the console record; the settings page.
- `internal/console/regionsecrets_doors_test.go` (rounds 1 and 2): a key a
  fleet registered, current, replaced or orphaned, stops the start, and so
  does a check that cannot run;
  `TestRegionKeyStartCheckDemandsWholeFleetHistory`, one case per kind of
  record that is not whole evidence (vanished mid-read, not JSON, `null`,
  `{}`, another fleet, another account, an empty, malformed or repeated
  fingerprint, an unknown field, a row ahead of its record, a row with no
  record), each for a deleted fleet and a fleet with a row; the stale check
  on owned, named and missing environments, by count;
  `TestRegionalRefusalsNameNoSecretToAnyPrincipal`, the create and
  set-environment doors through HTTP for a user session and an Admin,
  Instance, Operate and Team credential, and a team outside its scope, none
  of whose answers holds a secret's name; the create door through HTTP
  on the derived environment, with the minted store credentials opening on
  the region's box; the unnamed-region refusal; the keyless console; the
  trusted-sealer boundary.
- `region_secrets_key_cli_test.go` (root): end to end through a real
  console and store with the CLI's own commands, then three boxes loading
  keys as the host binary does; a console with no region keys writes
  nothing new; direct mode; `secrets fingerprint --pubkey`; the console as
  its binary builds it refusing a region key a fleet registered.
- Guards: `TestOnlySealKeyForBuildsSealers` (with `Sealer.Also` added to
  its read-only method list, which that test calls a ruling),
  `TestBoxOpenersUseLoadedKeys`.
- Ratchet: `.amadan/code-health.tsv` raises `cmd/console` `serve` by one
  line for the new Config field, as the last field did. Everything else
  stays within the record.
- Root-read census: no unit changed. Four envelopes are re-pinned (`.`,
  `internal/appconfig`, `internal/moves`, `internal/secretstatus`); the card
  is `docs/superpowers/notes/census-proposal-one-platform-p9-region-secrets-key.md`.
  Rev 3 moves none of them.
- Record-write census (`TestPlan9B8RecordWriteCensus`):
  `internal/provision/region_secrets_key_census_test.go`, added in rev 3.
  The first two commits changed four listed sites without re-pinning them,
  and that test was not among the ones run; it failed on both. Rev 3 adds
  the inventory: four re-pins with class and kinds unchanged (a refusal
  before the same write, and the console record's new field), and one new
  `reference` site, `fleetOwnerHistory`, which names `Put` only as the
  method of the target it hands the classifier and writes nothing. It
  awaits the reviewer's census approval.
