# Fleet secrets key: secrets for apps on a customer's own boxes

Status: APPROVED rev 5, 2026-10-29 (Paul, no round 4). Rev 2: the builder check (B1-B9). Rev 3: Astra round 1 (A1-A6, `CODEX-FINDINGS-fleet-secrets-key-R1.md`, all accepted). Rev 4: Astra round 2 (`-R2.md`) tripped stopping rule 2 in A1's and A4's families; Paul's cut (2026-10-29): split the invariant (§2.1). Rev 5: Astra round 3 (`-R3.md`): direct mode's key check (P1), the guard test and the §5.7 join (P2). Discussion: amadan carlos/platform #366
(found by rootfs Plan 4 Task 11). Branch `design-fleet-secrets-key`.

Rev 5 note, build: request costs corrected (branch review R1).

## 1. Why

An app placed on a customer's fleet (`carlos apps create --place fleet/<f>`)
cannot have a secret today. Every sealed value (a `carlos secrets set`
value, a store credential, a mail credential, a relay credential) is sealed
to the deployment's one `CARLOS_SECRETS_PUBKEY` and opens only with
`CARLOS_SECRETS_KEY` (`internal/appconfig/crypto.go:17-21`). A fleet box
belongs to one customer and must never hold that key, because it opens
every tenant's secrets. The box's config guard does the right thing and
refuses the instance (`internal/appconfig/canprovide.go`, reason `no_key`).

Found on dev, 2026-10-29: the rootfs sample (`examples/rails-shop`) on
fleet `r10r` needs `SECRET_KEY_BASE`; with it set, box-1 logs
`config guard: refusing shop.bab.dev.oncarlos.com: cannot provide this
instance's config: no_key`, and without it `db:migrate` aborts. The same
applies to every fleet app with a secret, binary apps included, and to the
Rails tenant's move that rootfs apps exist for (#366).

Paul's ruling (2026-10-29, recorded on #366): each fleet gets its own
secrets key. Its private half lives only on that fleet's boxes; its public
half is on the fleet record; the CLI and the console seal a fleet-placed
app's secrets and store credential to it. Not taken: giving a fleet box the
deployment key, or carrying the sample's secrets as plain config.

## 2. Goals, non-goals, anti-goals

Goals:
- G1. A fleet owner registers a public key for their fleet; the platform
  never sees the private half.
- G2. Everything sealed for an app placed on a fleet is sealed to that
  fleet's key: `carlos secrets set` values, and every credential the
  console mints and seals (store, mail, relay, scan callback, plan-storage
  deny).
- G3. The confidentiality invariant I1 (§2.1) holds on every path and
  under every race. Enforced in one place, checked by a guard test.
- G4. The owner can see, per fleet, whether a key is registered, and per
  instance, when a box refused its config and why (B1, B6).
- G5. A value sealed to a key the app's boxes do not hold is refused when
  it is written wherever the console can see it (I2, best effort), and
  whatever slips past is refused by the box and shown with its fix
  (§5.7).

Non-goals (v1):
- Key rotation with both keys live. v1 allows replacing a fleet's key only
  while no app placed on it has a sealed value (§5.6).
- Re-sealing on a move. `carlos apps place` refuses an app whose sealed
  values were sealed to a different key (§5.5).
- Managed fleets (#457) provisioning the key for the owner. That design
  can call the same door; §8 names the seam.
- Any change to platform (non-fleet) boxes or the deployment key.

Anti-goals (a failure even if it works):
- The console, the deployment bucket or any platform box ever holding a
  fleet's private key.
- A fleet box able to open a value sealed for another account's app.
- A secret silently missing at start: the box guard stays the last line,
  never the first.

### 2.1 Two invariants, one hard (Paul, 2026-10-29)

Astra rounds 1 and 2 found two fault families: a writer that cannot know
an app's placement (direct-bucket mode, A1 and round 2 #1), and copy or
write paths racing a key or placement change (A4 and round 2 #2). Neither
family exposes a secret; each can only leave a value sealed to a key the
app's boxes do not hold. Paul's cut under stopping rule 2:

- **I1, confidentiality (hard).** A value sealed for app X of account A
  opens only on platform boxes (the deployment key, held by the operator
  as today) or on boxes of a fleet owned by A. It holds on every path and
  under every race because the only keys anything can seal to are the
  deployment key and keys from `sealKeyFor`, which returns either the
  deployment key or the key of a fleet whose owner is A (§5.2), and fleet
  keys are unique (§5.1). Enforced in `sealKeyFor`, the unique index and
  the guard test; no other mechanism is relied on for it. Within one
  account, a fleet's boxes can open values sealed to that fleet's key for
  any of A's apps (the store door reads the whole account, A3); that is the
  same customer and accepted.
- **I2, availability (best effort).** A value for X should be sealed to
  the key X's boxes hold. The console refuses a mismatch at write time
  where it can see one (§5.3, §5.5, §5.6, the lock of §5.2.1). It is not
  a guarantee: direct-bucket mode, copy paths (`env fork`, adopt,
  imports) and races may still leave a mismatched value. The box's config
  guard refuses such an instance, and §5.7 shows the refusal on `carlos
  instances list` with the fix. No further mechanism is added for I2 in
  v1, and reviews do not reopen it.

## 3. What exists (main 0c39af30)

- Fleet enrollment is by hand. `fleets create` writes a registry `Fleet`
  row (`internal/registry/fleets.go:29-46`) and the bucket owner record
  `accounts/<acct>/fleets/<f>.json` (`release.FleetOwner`,
  `internal/release/release.go:174-185`). `fleets add-box` mints a tunnel
  token, shown once (`internal/console/fleets.go:315`). The owner writes
  the box's `host.env` from the BYO page
  (`internal/console/templates/fleet_byo.html`); it has no
  `CARLOS_SECRETS_KEY` line.
- A box opens config with whatever `CARLOS_SECRETS_KEY` its host.env holds
  (`internal/host/agent.go:1532`, `configguard.go:110`) and publishes that
  key's fingerprint as `secrets_key_fp` (`internal/host/edgesfile.go:329-336,946`).
  A fleet box reads its apps' manifests from the deployment store through
  the store door (`internal/edge/storedoor.go:530-544`, `apps/<sqid>/**`).
  So a fleet box with a fleet key in host.env opens envelopes sealed to it
  with **no box code change**.
- `carlos secrets genkey` already mints a P-256 pair
  (`appconfig_cli.go:1117`, `appconfig.GenerateKey`).
- The CLI seals to the `secrets_pubkey` the console's config GET returns
  (`internal/console/apiconfig.go:264`; `secretsPubKeyAPI`,
  `appconfig_cli.go:855`), unless `CARLOS_SECRETS_PUBKEY` is set in the
  terminal, which wins. Only `secrets set` seals (`runSecretsSet`, :903).
  The console's PUT checks envelope shape only (`apiconfig.go:392`,
  `appconfig.CheckEnvelope`): sealing records no recipient, so the console
  cannot tell which key an envelope was sealed to.
- Console seal sites all parse `s.cfg.SecretsPub`: `storeSealKey`
  (`apistore.go:687`, used by store grant/rotate/provision, scan, system,
  instance private store), `mailSealKey` (`apimail.go:151`), relay
  (`relayops.go:591`, `relayenv.go:73`), scan callback (`scankeysync.go:41`),
  plan-storage deny (`planstorage.go:85`), team credentials
  (`teamcreds.go:60`). Each has `(acct, app)` in hand.
- Placement: `apps.placement` in the console store (`store.go:527`), read
  by `appPlacement` (`fleets.go:543`), written by `apps create --place` and
  `placeAppTarget` (`fleets.go:623,755`). Only the fleet's own account can
  place onto it (`fleets.go:569`). `placeAppTarget` writes no config.
- Envelopes: v1 unbound, v2 bound to `(account, app)` as GCM associated
  data (`crypto.go`, `Binding`). v2 is a deployment switch
  (`CONSOLE_SECRETS_ENVELOPE_V2`, advertised as `secrets_account`).
  `KeyFingerprint` is `sha256:<hex>` of the public point (`fingerprint.go:16`).

## 4. The idea in one paragraph

The owner mints a keypair with the existing `carlos secrets genkey`, puts
the private half in each fleet box's host.env as `CARLOS_SECRETS_KEY`, and
registers the public half with `carlos fleets secrets-key <fleet>
<pubkey>`. The console stores the public key and its fingerprint on the
fleet's registry row. One console function, `sealKeyFor(acct, app)`, answers
"which public key does this app's sealed config go to": the fleet's key if
the app is placed on a fleet, the deployment key otherwise. Every seal site
and the config GET call it. The CLI writes the fingerprint it sealed to
beside each envelope (`sealed_to`), and the console's PUT refuses an
envelope whose `sealed_to` is not `sealKeyFor`'s answer. Boxes do not
change.

## 5. Design

### 5.1 Registering a key (the first thing Paul can see)

- `carlos fleets secrets-key <fleet> <base64 pubkey>` (and `--file <path>`
  reading a `CARLOS_SECRETS_PUBKEY=` line or a bare key, so the owner can
  pipe `carlos secrets genkey` output through a file). The CLI parses the
  key locally (`appconfig.ParsePublicKey`) and prints its fingerprint.
- Console door: `PUT /api/cli/fleets/{account}/{fleet}/secrets-key` with
  `{"pubkey": "<base64>"}`, beside the existing fleet routes
  (`authcli.go:939`; account resolved from the path as `apicli.go:232`
  does), registered with the zero service-role set like them (`svcrole.Set{}`, pinned by `TestNoRoleReachesAMintFleetOrPolicyDoor`).
  (A5) Authority: an explicit **owner** check on the account. `fleets
  add-box` does not check a role today (`fleets.go:315`, `apiFleet`), so
  "the same as add-box" would be weaker than intended: whoever sets the
  key decides who can read the fleet's future secrets. (Whether add-box
  itself should be owner-only is a separate question, filed, not changed
  here.) Refuses: an unknown fleet or one of another account (same answer,
  as `fleets.go:1107`); a key that does not parse; the deployment's own
  public key (fingerprint equal to `expectedSecretsFP()`); (A3) a key
  whose fingerprint is already registered on ANY other fleet, of any
  account; a replacement while sealed values exist (§5.6). Registering the
  same key again on the same fleet is a no-op success.
- (A3) Why keys must be unique: the store door lets every box of a fleet
  read the whole account's `apps/<sqid>/**` (`storedoor.go:541`), and v2
  binding does not stop a holder of the private key who supplies the
  original account and app (`crypto.go:245`). Two fleets sharing a key
  could open each other's apps' secrets. The registry enforces it with a
  unique index on the non-empty `secrets_key_fp`, so two concurrent
  registrations cannot both win. A two-fleet isolation witness (fleet B's
  box cannot render an app placed on fleet A) is part of the plan.
- Storage: three columns on the registry `fleets` table,
  `secrets_pubkey`, `secrets_key_fp`, `secrets_key_set_at` (plus who set
  it, as the other fleet writes record). (R3 #1) Registration also
  writes the key's fingerprint onto the fleet's bucket owner record
  (`release.FleetOwner` gains `secrets_key_fp`), creating the record if it
  is missing, BEFORE the registry row commits; a failed bucket write fails
  the registration. So every registered fleet key is listed in the bucket,
  which is what direct mode checks (§5.3). Nothing on a box reads it.
- Shown: `carlos fleets ls` gains the key's short fingerprint per fleet
  (`-` when none), and the fleet's console page shows it. The BYO page's
  host.env block gains the `CARLOS_SECRETS_KEY=` line with one sentence
  on where it comes from.
- (B1, my call) No per-box "holds key" column in v1. Fleet boxes publish
  no key fingerprint anywhere: `secrets_key_fp` is written only into
  `control/edges/<box>.json`, whose loop exits on fleet boxes
  (`internal/host/edgesfile.go:1012-1014`, `shouldSkipPublisherElection`
  at `agent.go:4085`), and the store door would refuse the write
  (`storedoor.go:644-679`). Showing it needs a box change, a release floor
  and a roll, which this design otherwise avoids. A box that cannot open
  its config is shown instead through §5.7. A positive per-box fingerprint
  (in the fleet box's status snapshot) is a follow-up for the next box
  change.
- (R2 #3) `carlos secrets fingerprint [--file <host.env or key file>]`,
  a local command (no console), prints the fingerprint of the
  `CARLOS_SECRETS_KEY` it reads (default: `/etc/carlos/host.env`), so an
  owner can check on a box that it holds the fleet's registered key. It
  never prints the key.
- (B2, my call) Registering the FIRST key does not refuse, but its answer
  lists every app placed on the fleet that has sealed values not sealed to
  the new key (no `sealed_to`, or another one), with the fix: set those
  secrets again, and `carlos store rotate` / `mail rotate` / `relay rotate`
  for credentials the console minted. Those values never opened on a fleet
  box, so nothing that works today stops working; the list is what makes
  G5 hold for them. `carlos fleets ls` repeats the count until it is zero.

### 5.2 One answer for "which key": `sealKeyFor`

`func (s *Server) sealKeyFor(ctx, acctSqid, app string) (sealer, error)`:

1. (A2) Resolve the account from its sqid inside the function, and refuse
   if it does not resolve. Callers pass the sqid, never a hand-built
   `Account`: `rotateWebhookBudget` builds `&Account{Sqid: ...}` with a
   zero `ID` (`apisystem.go:134`), and `AppPlacement` queries by `ID` and
   reads a missing row as "not placed" (`store.go:1929`), which would pick
   the deployment key for a fleet app.
2. (A2) The app's row in the console store must exist; a missing row is a
   refusal, never "not placed". The `apps.placement` column is the
   authority. At console start, before the first seal, a one-time backfill
   writes `placement` from routes (`fleetFromRoutes`) for every app whose
   column is empty and whose routes say `fleet/<f>`; after that,
   `sealKeyFor` does not consult routes. The plan checks dev and flagship
   for fleet apps with an empty column after the backfill.
3. `fleet/<f>`: load the fleet row; it must belong to the account. No key
   registered: a typed refusal, `errFleetNoSecretsKey{fleet}`, whose
   message tells the owner to run `carlos fleets secrets-key <f>`.
4. Not placed: the deployment key, with today's refusals when the console
   has none or it does not parse.

Every site in §3's seal-site list calls it instead of parsing
`s.cfg.SecretsPub`, and so do the config GET's `secrets_pubkey` and
`rotateWebhookBudget` (`apisystem.go:92`, B7), which today sweeps every
app with the one key and must take each app's key in turn. On a keyless
fleet the config GET omits `secrets_pubkey` rather than refusing, because
the same GET serves `env` and `secrets list` (`apiconfig.go:240-276`); the
CLI's existing "no key here" path then refuses `secrets set` and the
console's PUT names the fix (B8).

(R3 #2) The guard test is over sealing calls, not field reads. A go/ast
test over the whole module lists every call to `appconfig.Seal`,
`appconfig.SealBound` (or whatever the sealer's constructor and seal
methods are named once built) and every construction of the sealer type,
and fails on any call site not in a small allowlist of named functions:
`sealKeyFor` itself, the CLI's two sealing paths (API mode seals to the
console's answer; direct mode after §5.3's check), and the package sealers
(`objstore`, `mail`) that take a sealer as an argument and never build
one. Inside `internal/console` the only constructor of a sealer is
`sealKeyFor`. Negative fixtures prove it bites: a new seal site handed an
arbitrary public key, a second seal site added in `sealKeyFor`'s own file,
and a sealer for account A used on account B's app (a runtime check in the
sealer: it carries the account and app it was chosen for and refuses any
other binding). `expectedSecretsFP` stays for the platform regions' box
checks. Background walks (store, mail, plan storage, scan
callback) call it per app, so an app placed on a keyless fleet is skipped
with a log line and retried on the next pass, never sealed to the
deployment key as a fallback.

Fleet-key envelopes are always v2 (bound), whatever the deployment switch
says, so a fleet box opens an envelope only while rendering the app it was
sealed for. The config GET therefore always sends `secrets_account` for a
fleet-placed app. (B5) Store and mail seal inside their own packages
(`internal/objstore/walk.go:898`, `internal/mail/walk.go:985`) through
`appconfig.Seal`, which follows the deployment switch
(`crypto.go:155-163`). So `sealKeyFor` returns a sealer (key, fingerprint,
bound or not), and `objstore.GrantIn` and `mail.EnableEnvironment` take
that sealer instead of a bare public key; they also fill `sealed_to`.

### 5.2.1 One lock from key choice to commit (A4)

A PUT that chose key A must not commit after a replacement installed key
B, and a placement change must not slip between a seal and its write.
This lock serves I2 only (§2.1); I1 does not depend on it. Every
operation below runs under one console lock keyed by the account sqid,
held from `sealKeyFor` (or, for a copy, the source read) through the
commit of the write:

- the config PUT (`apiconfig.go:483`, `Apply` / `ApplyEnvironment`) for
  any request carrying a sealed value;
- every console seal site's seal-and-write (store, mail, relay, scan
  callback, plan storage, team credentials, `rotateWebhookBudget`);
- key registration and replacement (§5.1, §5.6), including their "no
  sealed values" check;
- placement changes (`placeAppTarget`, `apps create --place` onto an
  existing app), including §5.5's check;
- `env fork` (`apienv.go:301`, `owned.go:229`), which copies envelopes
  without sealing, because it is one handler and cheap to cover. Other
  copy paths are left to the box guard and §5.7 (I2).

The check that refuses (replacement while sealed values exist, a move
with stale values) reads the config under the same lock, so it sees every
committed write. `release.WithAppMutation` is not this lock: it passes
straight through while host claims are off.

Assumption, stated so it can be checked: the console is one writer
process per deployment (one `console.db`). A deployment that ever runs two
console writers needs this lock moved into a shared fence first; the plan
records where the assumption is made. Deterministic witnesses for the
PUT-vs-replacement race and the fork-vs-replacement race are part of the
plan; they test the lock, not I1.

### 5.3 What the CLI sends, and what the console refuses

- Each sealed `Var` gains `sealed_to` (the fingerprint, omitted for plain
  vars): `Var{Kind, Value, Envelope, SealedTo}` (`appconfig.go:160`). The
  CLI fills it from the key it sealed with; console seal sites fill it too.
- The console's PUT, for each sealed var in the request:
  - app placed on a fleet: `sealed_to` must equal `sealKeyFor`'s fp.
    Absent (an older CLI) or different: refused, naming the var, the
    fleet, and the fix (upgrade the CLI; unset `CARLOS_SECRETS_PUBKEY` in
    the terminal if set). The envelope must be v2.
  - app not placed: `sealed_to` absent is accepted (older CLIs, today's
    behaviour); present and not the deployment fp is refused.
- The terminal's `CARLOS_SECRETS_PUBKEY` override keeps winning in the
  CLI; the PUT check is what stops it sealing a fleet app's secret to the
  wrong key.
- (B3, A1) Direct-bucket mode (`appconfig_cli.go:987-1000`, operators
  with bucket access, no console) never meets the PUT, and it cannot know
  an app's placement: the placement column lives in the console's
  database, and a laptop has no registry at all (`appconfig_cli.go:59`).
  So it uses the evidence it can read from the bucket: direct-mode
  `secrets set` refuses for any account that has a fleet owner record
  (`accounts/<acct>/fleets/*.json`), and says to use the console; a read
  error refuses too. This is best effort for I2 (round 2 #1: the owner
  record can be missing for a fleet that exists, `fleets.go:211`,
  `fleetowner.go:135`). (R3 #1) Direct mode seals to whatever
  `CARLOS_SECRETS_PUBKEY` the terminal holds (`appconfig_cli.go:827`), so
  I1 needs one more check there, and it is authoritative: before sealing,
  direct mode lists every account's fleet owner records
  (`accounts/*/fleets/*.json`) and refuses if the terminal key's
  fingerprint matches any `secrets_key_fp` among them, or if the listing
  fails. Every registered fleet key is in that listing (§5.1), so a direct
  write can only seal to a key no fleet holds through the platform, in
  practice the deployment key. A witness puts account B's fleet key in the
  terminal and targets account A. A miss of the owner-record check above
  then seals to the deployment key, which only
  platform boxes and the operator running direct mode hold, so I1 holds;
  the fleet box refuses the instance and §5.7 shows it. (Paul's ruling,
  branch review R1) That lookup cannot see a fleet that registers the key
  after it reads, so direct mode also requires the terminal key's
  fingerprint to equal the deployment key's as the console publishes it in
  `control/moves-console.json` at every start with a secrets key, a key
  fleet registration refuses (§5.1), and refuses when that record cannot be
  read. With no console record it seals only while the bucket holds no
  fleet owner record at all.
- (B9) `scanSecretHash` hashes the whole `Var`
  (`internal/console/scankeysync.go:16-23`), so adding `SealedTo` changes
  what it covers: the plan keeps the hash's input as it is today (or
  accepts one re-delivery of the scan callback secret per app) and says
  which.
- Refusals run before the first store call, as the PUT's existing ones do.

### 5.4 Store, mail and relay credentials

They go through `sealKeyFor` (§5.2) with no other change: the console
mints, seals to the fleet key, writes `sealed_to`. `carlos store create`
(and grant) for an app on a keyless fleet refuses before the first backend
call, as `storeSealKey` does today for a keyless console (a minted key that
cannot be delivered is the state that code exists to prevent).

### 5.5 Moves

(B4) `placeAppTarget` already refuses every move once the hostname
history is active (`fleets.go:627-639`), which it is on dev and flagship,
so there the only live path is `apps create --place` adopting an app whose
bucket objects already exist (`adoptingExistingApp`, `server.go`). That
door writes placement after creating the app row, best effort
(`server.go:5131-5139`), so the check below runs before
`createClaimAppRow`. One helper serves both doors.

`carlos apps place` (and `apps create --place` onto an app name that has
config) refuses when the app has any sealed value, in any bundle or
environment, whose `sealed_to` differs from the target's key or is absent.
The message lists the vars and the order that works: `carlos secrets unset`
the listed names, place, set them again; `carlos store rotate` (or `mail` /
`relay rotate`) after placing re-seals what the console minted. Rootfs,
seeded and HA apps are already refused by `placeAppTarget` (`fleets.go:627-722`),
so v1 never re-seals.

### 5.6 Replacing a fleet's key

Allowed only while no app placed on the fleet has a sealed value. Otherwise
refused, naming the apps. This keeps v1 free of a two-key window on the
box. A lost or exposed key is handled by unsetting those apps' secrets,
replacing the key, setting them again and rotating minted credentials; the
docs say so. Detaching a box (`fleets detach-box`) already stops it reading
the deployment store, which is what an exposed box needs first.

### 5.7 Instance create and ship, and showing a refusal

No new refusal at `instances create` beyond §5.3 and §5.4: an app with no
sealed values on a keyless fleet works today and keeps working. An app
whose sealed values a box cannot open is still refused by the box's config
guard.

(B6) Today that refusal reaches no one but the box's journal: nothing in
`internal/console` or the CLI reads `config_refusals`, and the REASON
column is built only from rollout and update-settings reasons
(`instances_cli.go:651-657`). The data is there: a box's status snapshot
carries `Metrics.ConfigRefusals` (`internal/status/snapshot.go:663-672`),
and for a fleet box it is stored under `fleets/<f>/status/boxes/`, which
the console already loads for the fleet page (`fleets.go:1186`). In scope:
a console join of those refusals into the instance rows (under the same
tenant check as the rollout join), and a REASON cell naming the reason and
the fix (`no_key`: put the fleet's key in the box's host.env and restart the
agent; `cannot_open`: first check the box's key matches the fleet's
registered fingerprint (`carlos secrets fingerprint` on the box against
`carlos fleets ls`), and fix the key and restart the
agent if not; otherwise set the listed secrets again, and rotate any
credential the console minted). Console and CLI only.

(R3 #3) The join covers platform boxes' snapshots too (an I2 miss can
leave a fleet-key value on a platform instance), not only fleet boxes'.
A box publishes at most 100 refusals with their total beside them
(`configguard.go:50`, `:335`). When a snapshot's total exceeds its list,
every instance on that box without a listed refusal shows the REASON
"this box refused more instances than it reports; check its journal for
config guard lines" rather than nothing. Witnesses: a platform instance
holding a fleet-key value, and a box with more than 100 refusals.

## 6. Boxes

No box change. A fleet box with `CARLOS_SECRETS_KEY` set runs the config
sync loop over the store door for the first time in production, so the
plan carries a production-wired witness: a fleet-mode box test (store door,
`CARLOS_REGION=fleet/<f>`) that renders a v2 envelope sealed to a fleet key
into `<host>.config.env`, and one that refuses (`cannot_open`) a v2
envelope sealed to the deployment key. The rootfs path reads
`<host>.config.env` like the binary path; Task 11 proves it live.

The platform-region box checks that compare a box's `secrets_key_fp` with
`expectedSecretsFP()` (`boxchoice.go:141`, `regioncandidates.go:197`,
`apiinstancemove_offline.go:435`, `apiinstances.go:1735`) never see a
fleet box: all four read the edges snapshot under `control/edges/`
(`instancesplacement.go:88`), which fleet boxes never write (B1). No
exclusion is needed; a guard test pins it.

## 7. Copy, docs, census, cost

- Copy: new CLI and console strings (the command's help and output, the
  refusals in §5.1-5.6, the `fleets ls` column, the BYO line, the fleet
  page) go through copy review as a deck before they are written.
- Docs: the fleets page (registering a key, the BYO step), the rootfs and
  Rails guides (a fleet app's secrets need the fleet key first), `carlos
  secrets` reference.
- Census: the registry schema change and the console seal sites are in
  scope; `make census-card` decides. Boxes unchanged.
- Cost and requests: `sealKeyFor` reads the console's own store and
  registry, no bucket. Two user-invoked commands add bucket reads, and
  nothing polls:
  - direct-mode `carlos secrets set` reads `control/moves-console.json`,
    lists `accounts/` and reads each fleet owner record, to refuse a
    fleet's key (§5.3);
  - `carlos fleets ls`, and the key door's answer, read the config bundles
    of each keyed fleet's placed apps to count stale values (§5.1).
- Provider boundary: no cloud API. The fleet key is ECDH-P256 like the
  deployment key; nothing here is AWS-specific.

## 8. Seams for later

- Managed fleets (#457): the provisioner can mint the key on the box and
  call the same door, so the owner never handles it.
- Two-key rotation: a `CARLOS_SECRETS_KEY_PREVIOUS` on boxes plus a
  re-seal pass, if owners ask.

## 9. Rollout and Task 11

No box code change, but not console only (A6): the new `fleets
secrets-key` command and `sealed_to` need a CLI from the same release, so
the release ships the CLI (tap, apt) as usual and owners update before
registering. Roll order as usual (dev console, then flagship).

Installing a key on a box is: write `CARLOS_SECRETS_KEY=` into
`/etc/carlos/host.env`, then restart the agent (`carlos-edge.service`,
and `carlos-instance-control` if it caches config). The running agent
reads the key once: the guard at start (`configguard.go:99`) and both
config loops exit when the key is absent (`agent.go:1531`, `:2269`). The
BYO page, the docs, the `no_key` REASON text (§5.7) and the replacement
procedure (§5.6) all say "then restart the agent". On dev:
register r10r's key (`carlos secrets genkey` on DOCS-T1 into a 0600 file,
the private half into box-1's host.env by one SSM command reading it from
a presigned URL, never in command parameters), restart box-1's agent, set shop's secrets again
(§5.1's list names them) with the new CLI, grant shop's store, check `instances list` shows
no config refusal, and resume rootfs Plan 4 Task 11. The dev
store backend (approved by Paul, 2026-10-29) is configured beside it.

## 10. Calls made without Paul (check these)

- C1. The owner mints the key with `carlos secrets genkey` on their own
  machine; the platform never generates it. (Alternative: the box mints it
  and registers the public half itself over its tunnel.)
- C2. Setting the key needs the same authority as `fleets add-box`.
- C3. Moves refuse instead of re-sealing (§5.5); key replacement refuses
  while sealed values exist (§5.6).
- C4. Fleet-key envelopes are always v2, independent of the deployment
  switch.
- C5. `sealed_to` is plaintext metadata beside the envelope, not a new
  envelope version: boxes need no change, and it only affects the
  writer's own app if a client lies about it.
- C6. Keyless fleet in a background walk: skip and retry, never fall back
  to the deployment key.
- C7. (B1) No per-box key column in v1; refusals shown per instance
  instead (§5.7). No box change.
- C8. (B2) The first key's registration warns with a list instead of
  refusing.
- C9. (B3, A1) Direct-bucket `secrets set` refuses for any account that
  owns a fleet.
- C10. (A4) One in-process lock per account, assuming one console writer.
- C11. (A5) Key registration is owner-only, stricter than `add-box`
  today.
- C12. (R2 #3) A local `carlos secrets fingerprint` instead of a box
  change to publish fleet boxes' key fingerprints.
- C13. (R3 #1) Registered fleet key fingerprints go on the bucket owner
  record so direct mode can refuse them.
