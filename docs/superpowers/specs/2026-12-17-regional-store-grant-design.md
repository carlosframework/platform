# Regional object stores: `carlos store create/grant --region`

Written 2026-12-17, revised through review round 4 (2026-12-18). Status:
built on branch `one-platform-p14-regional-store`. Where an earlier round's
section below and a later round's disagree, the later round's rule is the
one built; the sections here have been brought into line with it. Reviewed
by Astra 6.3, R1 to R4. Copy approved by Paul on 2026-12-18 (copy review
e554ljhwj5xi3a7cbttsbnvzci): all 58 strings at 79872cae0, unchanged. Asked for by the one-platform plan's U5 (a private
store in a second region, bound to a named config environment, delivering its
real region in `<PREFIX>_REGION`).

## What changes for a person

- `carlos store create --region <r>` declares a store whose bucket is made in
  region `r`. `carlos store grant --region <r>` makes it there (operator).
  Both also take `--environment`, so a store can belong to one named bundle.
- `<PREFIX>_REGION` carries the bucket's real region, as it always has; now
  that can be something other than the console's own region.
- A region the deployment does not make stores in is refused with the list it
  does. Without `--region` a store in the deployment's own region works as
  before; a store in another region is named on every call (Round 3).
- The operator lists extra regions in `CARLOS_STORE_REGIONS` (comma
  separated) beside `CARLOS_STORE_REGION`.

## The invariant

Every backend call a walk makes for a store goes through the provisioner for
the region that store's bucket is in. Enforced in one place,
`objstore.storeProvisioner` (`internal/objstore/region.go`), called at the top
of every walk after it reads the record: grant (via `grantRegion`), rotate,
finish, converge-policy, converge-versioning, teardown, write-credential mint
and revoke. The versions and restore doors call it through
`objstore.StoreProvisioner` (`storeVersionerFor`). It checks the record first
with `objstore.CheckRecordedRegion`, the one validator of both recorded
region fields (Round 4).

Only a store granted outside the deployment's own region records a region
(`GrantBlock.Region`), and only such a store is routed. A store in the
deployment's own region is recorded byte for byte as before regions existed,
so every existing record, and every reader of one, is unchanged.

## Record shape (additive)

- `Declared.Region` (omitempty): the member's choice. A re-run of `create`
  naming no region on a store declared elsewhere is refused, not inherited
  (Round 3). Until the first grant nothing exists, so a `create` naming
  another region declares the store again there (Round 4, Paul's decision);
  naming the deployment's own region declares it again at home. Fixed once a
  grant exists (409), like the env prefix.
- `GrantBlock.Region` (omitempty): the region the first grant resolved to,
  when it is not the deployment's own. A re-run never re-chooses it.
  `release.PurgeApp` parses `grant` with its own struct and ignores unknown
  keys, so the purge guard is unaffected.

Resolution at the first grant: the declared region, else the deployment's
own. A door's grant must name it exactly (`GrantPlace.Named`,
`checkRegionNamed`): naming none for a store elsewhere is refused
(`ErrStoreRegionUnnamed`), naming another is refused
(`ErrStoreRegionConflict`; the operator does not overrule a member's
residency choice), and a re-grant naming any other region is refused
(`ErrStoreRegionFixed`). A first grant also needs the region listed. These
refusals come before any name claim, grant block or backend call. One
refusal comes later: a repair in a region that is no longer listed is
refused at the walk's bucket step (Round 4), after IAM servicing has run.

`EnsureBucket` answers the region it made the bucket in. For a regional grant
an answer other than the resolved region is refused before a key is minted.

## Backend

`objstore.RegionalProvisioner` is an optional interface (`In(region)` for
placement, `Regions()`, and `Serving(region)` for an existing store, Round
3); the `Provisioner` interface is unchanged, so the host-claim
console's guarded wrapper and the claim inventory tests are untouched. That
wrapper is not regional, so on a host-claim console a regional grant is
refused, and a walk over a regional record refuses before any backend call.

`NewAWSProvisionerRegions` keeps one S3 client per region, built on first
use from the home region's client and shared (no request is made until a
store is granted or served there), and shares the IAM client, boundary and
endpoint, since IAM is global. The `region-host` IAM grants are scoped by
bucket prefix and user path, not by region, so no infra change is needed. An
organisation SCP that restricts regions would still apply.

The console refuses to start with a malformed `CARLOS_STORE_REGIONS`, with one
set and no backend, or with one set beside `CARLOS_STORE_ENDPOINT` (an
S3-compatible endpoint is one place; a store "in" another region there would
be delivered a region its data is not in).

## Storage sweep and scan lister

The storage-size sweep and the scan lister build their S3 clients from
`Provisioned.Region`, so they reach a regional bucket where it is. Both check
the record with `objstore.CheckRecordedRegion` first (Round 4): the sweep
reports a record that fails as unswept and never sizes it, and the lister
refuses it.

## Browser uploads and conversion: refused (Round 3)

Their bucket settings client (`StoreBuckets`) is built once, in the
deployment's region (Astra R2 F). `mediaStoreCheck`, the one check the
uploads doors, the conversion door and dispatch share, answers a store
`objstore.ForeignRegion` names with `store_in_another_region` before any
S3 call; the uploads status door, which calls `Inspect` directly, refuses
the same way first. Supporting them needs a settings client per region.

## Scanning: refused outside the scanner's region

The scanner is built in the deployment's region and reads objects through a
client there. `objstore.ForeignRegion` names a store granted or declared
elsewhere, and these refuse it (409, one sentence): `scan request` (under the
record's own write), `scan grant`, `scan sweep`, the hourly scan pass (skips
and logs), the self-serve provision on a plan that requires scanning
(`storeScanPreflight`, before the walk) and `forceStoreScanning`. Environment
stores were already never scanned. Regional scanners do not exist yet.

## CLI against an older console

An older console ignores `region` and would make the bucket in its own region.
Every store reply from a new console carries `store_regions` (a list, `[]`
with no backend). With `--region`:

- `grant` reads status first and refuses, before the grant door, when
  `store_regions` is absent, or lacks the region and the store is not
  already granted there (`storeGrantRegionSupported`: a re-run of a store
  granted in a region since taken off the list goes through, Round 3);
- `create` refuses after the declaration's reply and before the provision
  door, on the same test or when the reply's `region` is not the one asked;
- both refuse a reply whose provisioned region is not the one asked.

## P9 (per-region secrets key, on main)

P9 seals an app's secrets with further envelopes for each keyed region its
instances manifest names (`chooseSealKey`, `internal/console/sealkey.go`).
`storeSealKey` uses `sealKeyFor(acct, app)`, so a store's credential is
sealed by the app's placement, whatever region its bucket is in: a store in
eu-west-2 for an app placed in uk opens with the uk key
(`TestRegionalStoreSealsToTheAppsPlacement`). The bucket's region and the
readers' region are separate facts; a UK bucket read by Dublin instances is
legal.

## Round 2 guarantees (Astra R1 on 9da00200a)

Each is held in the grant walk, against the record the walk itself read,
before any name claim or backend call, so no door's earlier read can be
raced past.

- **A granted store's bucket is fixed.** `grant --bucket` naming another
  bucket is refused (`ErrStoreBucketFixed`).
- **A store that must be, or asked to be, scanned is never an unscanned
  regional store.** `GrantPlace.ScanRequired` (the plan, on the operator
  grant and the self-serve provision alike) and a scanning block on the
  record refuse another region; a first grant there also needs
  `GrantPlace.Unscanned`, the caller's `--unscanned`. The create door
  refuses the same three cases up front.
- **An explicitly requested location or bucket fails closed.** `--region`
  and `--bucket` given empty are refused by flag presence; the doors decode
  `region` and `bucket` as present or absent (`storeField`), refuse null,
  empty or blank when present, and refuse unknown fields.
- **There is no withdrawn state** (Round 3, Paul's decision on item 3).
  `CARLOS_STORE_REGIONS` governs only where new stores are placed.
- **No regional adoption.** A store in another region always gets a minted
  bucket (`MintedBucketIn`: `d.BucketPrefix` + account + app [+ env]),
  inside the `${store_bucket_prefix}*` scope the region-host module gives
  the console's bucket actions and the store-user boundary
  (`infra/modules/region-host/main.tf`). The grant walk refuses a bucket for
  such a store (`ErrRegionalAdoption`) after reading the record and before
  any claim or backend call; the CLI refuses `grant --bucket` with a
  foreign `--region` before the grant door. The R2 HeadBucket preflight,
  `EnsureBucket`'s re-read and `--declare-only` are gone. Adoption at home
  is as on main.
- **The region is chosen at create, and every later call repeats it
  exactly.** (Round 4: a `create` may still declare it again before the
  first grant.) `GrantPlace.Named` (set by the grant and provision doors) holds
  the walk to `checkRegionNamed`: the region named must be the one the
  record names, its grant's or else its declaration's. None named is
  allowed only for a store in the deployment's own region
  (`ErrStoreRegionUnnamed`, whose refusal names the region to give); a
  foreign region on a home declaration, or any other mismatch, is refused
  (`ErrStoreRegionConflict`, `ErrStoreRegionFixed`). The create door
  refuses a re-run naming no region on a store elsewhere instead of
  inheriting it. Internal grants (plan storage, scanning, instance private
  stores) leave `Named` false and follow the record.
- **No withdrawn state.** `CARLOS_STORE_REGIONS` governs only placement:
  `RegionalProvisioner.In` answers listed regions, for create, a first
  grant and provision. An existing store is always served in its recorded
  region through `RegionalProvisioner.Serving`, listed or not: a grant
  re-run, rotate, finish, write-credential mint and revoke, plan storage
  enforcement (principal and writer policies), versioning, and teardown
  including emptying and deleting the bucket. `storeProvisioner` is the one
  place that picks it, and refuses a recorded region that is not a region
  code, naming the record to repair. The AWS provisioner keeps one S3
  client per region, shared and built on first use from the home region's
  (no request); IAM is one client for all. The R2 withdrawn-region wrapper
  and `Principals` are gone, so Astra R2 finding B cannot arise. The grant
  door checks only that a named region is a region code; the walk refuses
  an unlisted region for a first grant. An S3-compatible endpoint is one
  place, so behind one only the home region is served.

## Round 4 guarantees (Astra R3 on dd3183209)

- **A seed or import never takes over a regional declaration.** The shared
  seed eligibility check (`seedOwnsStore`, `instanceprivatestore.go`)
  refuses an environment whose store is declared in another region and not
  granted, both before the seed reserves its record (`seedStoreRefusal`)
  and again under the walk lock (`instanceStoreProvisionFor`). The record,
  claims, users and buckets are left as they are; the seeded create, import
  and file seed doors answer one sentence naming the region. A home or
  regionless declaration is taken over as before.
- **Only placement makes a bucket, and placement needs the region listed.**
  The grant walk's bucket step, the only `EnsureBucket` call and so the only
  `CreateBucket`, refuses a store in a region no longer listed
  (`ErrRegionUnlistedBucket`) before any bucket call, its versioning or a
  key: finishing an interrupted grant, or delivering a store's credentials
  again, whether or not the bucket exists. IAM servicing (`EnsureUser`, the
  writer's policy) and, for a provisioned versioned store, versioning
  convergence run before that step and are not refused. Rotate, revoke,
  reads and teardown never reach it. Plan storage enforcement and the scan
  regrant run the full grant walk: for a healthy store they stop before the
  bucket step, but for one whose delivery is incomplete they update both
  policies and then reach the refusal, and the enforcement's applied marker
  (`WritesDenyApplied`) is left for the next pass to retry.
- **A body is read one way or refused.** The create, grant and provision
  doors refuse a second occurrence of `region`, `bucket` or `unscanned`, in
  any letter case (`storeField`, `storeAck`), and anything after the body's
  JSON value (`readJSONStrictOne`).
- **One validator for the recorded region** (`CheckRecordedRegion`). A
  grant region must be a region code and a provisioned block beside it must
  name the same one. With no grant region, a provisioned block's region is
  the backend's own answer (every store from before regions, and an S3-compatible
  endpoint's configured region such as `auto`) and must be a DNS label.
  A provisioned block that is present must name its region in both shapes;
  only a grant interrupted before its bucket was made has no block.
  `storeProvisioner`, the storage sweep and the scan lister call it before
  building a client or delivering a region.

## Not in this slice

- Regional virus scanning.
- Moving a store between regions (destroy and re-create).
- Browser uploads and conversion for a store in another region.
- Adopting a bucket for a store in another region.
- Console UI: the Storage card shows the bucket's region already, from
  `provisioned`; no new UI.
