# Regional store grant, Round 3 of 3

Branch `one-platform-p14-regional-store`, tip `dd31832093c4629526f5b7d7f6548644ede7c5d5`. I compared the complete branch with `e7d40b8fcb2ebaa6a3b516a3615fd88fe8ad93cd` and the changes since Round 2 with `f32bf6dc9aaf7f8a51dbd7664b3aadc818f95710`. Parent `ae3019e0db84553f067ceda4aa692f76be0dbcd1` merges those two lines. Round 1 was the session review of `9da00200a`. Round 2 is in [the previous findings](ASTRA-FINDINGS-regional-store-grant-R2.md).

**Two blockers.** A seeded instance can replace a pending regional declaration with a home store. A retry can create a bucket for the first time after the region leaves the placement list. Both arise from the distinction between declaring a store, recording a grant and actually creating a bucket.

## Round 2 dispositions

| R2 | Disposition | Evidence |
| --- | --- | --- |
| A | Resolved by scope cut | `internal/objstore/walk.go:267–283,302–315,339` checks the named region and refuses foreign adoption before claims or IAM. A mismatched or omitted region can be refused first. Home adoption retains main's AWS behaviour. A different named home bucket on re-grant gets a conflict. |
| B | Resolved for policy enforcement | `internal/console/planstorage.go:131–153` now reaches both policy updates through `internal/objstore/region.go:293–310` and `walk.go:382–395`. The console test at `internal/console/apistore_region_test.go:625–704` exercises both principals, rotation, re-grant and teardown after unlisting. See blocker 2 for incomplete grants. |
| C | Resolved for operator grant, partial across all writers | `internal/objstore/region.go:109–130` equates omitted and explicit home, so an operator cannot grant a foreign region over either. See blocker 1. |
| D | Partial | Standalone null, empty and blank selectors fail. Omission retains legacy request encoding. Duplicate fields remain ambiguous. See finding 3. |
| E | Resolved for the two CLI calls | `store.go:299–321`, `internal/console/apistore.go:686–692`, `apistore_provision.go:50–57,82–85` and `internal/objstore/walk.go:267–274` require the same effective region on the walk's read. A moved declaration no longer silently changes the provision request. |
| F | Resolved for preventing bucket access | `internal/console/mediastore.go:78–104,157–173`, `apistoreuploads.go:229–230,273–277,398–410,455–460` and `apimedia.go:240–242` refuse before bucket settings calls. A versioned regional store can get the versioning refusal first at `mediastore.go:93–98`. |
| G | Resolved | `internal/console/apistore_region_test.go:78` derives the actor from the configured fixture. |

## P1

### 1. A seed or import can silently replace a regional declaration with home storage

**Family shared with R2 C and E and R1 P2.6.** The member's declared location must reach the first grant unchanged.

Consider an approved app with private storage enabled and an unused environment with a regional declaration but no grant. This state exists between the declaration and provision requests, after an interrupted create, or when approval follows declaration. A seeded create or import targeting that environment passes `internal/console/apiinstanceseed.go:204–225`. The shared ownership check explicitly accepts declaration-only stores (`internal/console/instanceprivatestore.go:451–455`). The caller reaches the shared walk from `apiinstanceseed.go:485`, `apiinstanceimport.go:244` or `seedfile.go:178`.

Under the lock, `instanceprivatestore.go:263–265,296–299,318–334` replaces the declaration with one that omits Region. Line 347 then invokes GrantInFor with the zero placement options (`internal/objstore/walk.go:1176–1180`). The grant sees a home record and can provision at home. No explicit location change was requested. The existing takeover test at `internal/console/instanceprivatestore_test.go:137–158` exercises this rewrite with a regionless declaration.

There is also a direct discrepancy with the once-at-create rule. `internal/console/apistore.go:681–695,721–728` permits explicit changes before a grant. `apistore_region_test.go:139–145` requires both changes to succeed, although `docs/site/cli.md:2641–2646` says a different region is refused. Even if explicit redeclaration is intended, the seed path silently discards the choice.

**Recommended cut.** Refuse takeover of an existing regional declaration in the shared seed eligibility check, both before reservation and under the walk lock. Preserve the record and leave claims, users and buckets untouched. Test the existing takeover fixture with a foreign region. Apply the once-at-create rule to explicit redeclarations as well, or document an explicit decision allowing them until grant.

### 2. A grant block can authorize first bucket creation after unlisting

**Family shared with R2 B and R1 P2.5.** Servicing existing storage must not enable new placement in an unlisted region.

1. Begin an allowed regional grant. `internal/objstore/walk.go:339–359` writes claims and the grant block before IAM and S3. Interrupt it after the grant write and before bucket creation. There is no provisioned block and no bucket.
2. Remove that region from the console list. Retry the operator grant naming the recorded region. `store_region.go:108–113,143–160` allows it, and `internal/console/apistore.go:1148,1178–1180` sends it through the grant path. `internal/objstore/region.go:293–310` treats the grant block alone as proof that servicing is appropriate. Serving accepts the unlisted code.
3. `GrantHealthy` returns false without a provisioned block (`walk.go:152–160`). Lines 416–430 reach EnsureBucket, which issues CreateBucket at `internal/objstore/aws.go:476–492`. This is the first physical creation in a region no longer allowed for placement.

An already provisioned, non-versioned store with a missing bucket and missing delivered variables can similarly get a replacement. Missing bucket alone with intact delivery instead takes the healthy shortcut, which does not check S3. The unlisting test at `internal/console/apistore_region_test.go:625–704` covers an intact grant and a declaration with no grant. It misses the intermediate state.

**Recommended cut.** Keep IAM servicing, rotation, revocation, reads and teardown available. Gate the operation that can actually create a bucket. For an unlisted region, refuse a repair requiring creation, or use a verified existing-bucket-only operation. Test interrupted first grants and missing-bucket repairs with a backend that counts CreateBucket calls. If the intended authorization point is the grant write itself, that decision would explicitly permit first physical creation after unlisting.

## P2

### 3. Repeated JSON fields can defeat the presence check

**Same family as R2 D and R1 P2.4.** A present null or ambiguous selector must fail closed.

`internal/console/apistore.go:305–319` sets Set unconditionally and returns on null without clearing Value. A body such as `{"region":"eu-west-2","region":null,"unscanned":true}` retains the first region. A home grant with `{"bucket":"shop-uploads","bucket":null}` retains the adoption request. A later string can also replace a prior null or a different string. Case variants can decode to the same field. `internal/console/authcli.go:684–697` rejects unknown fields but does a single Decode without checking for a second JSON value. This does not bypass the allow-list or the operator gate.

Reject a second occurrence in storeField before assigning it. Apply equivalent duplicate handling to the acknowledgement and require end of input on these doors. Include duplicate, case-variant, null-first, null-last and trailing-value cases. The single-field tests at `internal/console/apistore_region_test.go:526–556` do not cover these.

### 4. Recorded-region validation differs across readers

**Family shared with R1 P1.1.** The client, the delivered region and the measured bucket must agree on one validated location.

The exported StoreProvisioner correctly delegates to the common validator (`internal/objstore/region.go:234–236,266–283`). The versions and restore handlers use it at `internal/console/apistoreversioning.go:117–130,224,365,476,546,556,578`. That validator checks only a nonempty grant region. Only grantRegion checks a conflicting provisioned region, and only for a nonempty grant region (`region.go:293–303`).

A record with a valid grant region and a different or malformed provisioned region can route versioning by the former while rotation delivers the latter (`internal/objstore/walk.go:641–666`). Write-credential replies also use the latter (`internal/objstore/writecred.go:532`). The economics sweep passes Provisioned alone to both sizers without validating it (`internal/console/economicspass.go:288–306,1248–1265,1306–1307`). The client constructor passes it directly to the SDK (`internal/objstore/aws.go:252–259`). The scan lister has the same raw constructor at `internal/console/scanpass.go:268` after the foreign-store gate. This is a malformed-record case. I found no normal request that writes such a mismatch.

Validate the complete recorded pair before client construction or credential delivery, preserving the legacy home representation and compatible endpoints. Pass the record through validation before the economics sweep drops its grant. Report invalid records as unswept. Test malformed provisioned-only and conflicting regions in both sizers, rotation and versioning.

## P3

### 5. The design still describes superseded rules

**Family: operator documentation agrees with the shipped placement rules.** The opening record-shape and older-console sections in `docs/superpowers/specs/2026-12-17-regional-store-grant-design.md:1–5,33–49,95–110` still describe inheritance, grant choosing the region or blanket refusal of unlisted re-grants. Update those sections to agree with the final decision. This is a follow-up only.

## Other checks

- **Serving and provenance.** The normal API supplies a comparison value. First placement comes from the declaration, passes RegionAllowed and In, and is written by the console (`internal/objstore/region.go:312–326`, `walk.go:349–355`). I found no ordinary tenant request that sends an arbitrary unlisted region directly to Serving. The host-claim wrapper does not implement RegionalProvisioner (`internal/console/claim_backends.go:150–162`). For an existing grant, the record itself is trusted. ValidRegion checks syntax, not provenance or historical membership. An independently modified grant can name any syntactically valid code. The AWS cache builds a client under a mutex and shares IAM (`internal/objstore/aws.go:108–144`). Cache membership does not add a region to the placement list.
- **CLI agreement.** Grant status includes the grant and effective region (`internal/console/apistore.go:255–257,286–287`). The CLI and console both allow a matching recorded grant after unlisting and reject first placement there. This includes the incomplete grant in blocker 2. Create and provision still require listed placement (`apistore.go:558`, `apistore_provision.go:57`). A refusal returns before grant or provision success audits (`apistore.go:1184–1211`, `apistore_provision.go:88–103`).
- **Minted names.** `internal/objstore/walk.go:80–85` uses the deployment prefix, account, app and optional environment. The cut prevents selecting an arbitrary foreign bucket. It does not prove a deterministic name was unused. Main's EnsureBucket still accepts BucketAlreadyOwnedByYou. I did not reopen the home-adoption decision.
- **Scanning.** The first foreign grant still requires acknowledgement and refuses a required plan or scanning block (`internal/objstore/region.go:149–161`). A later scan request checks ForeignRegion against the record in its conditional update (`internal/console/apiscan.go:194–218,286–317`).
- **P9.** Yes, sealing follows app placement. `internal/console/apistore.go:983–984,1125,1247` and `apistore_provision.go:40–42` use the shared sealer. `sealkey.go:117–123,147–177` uses the fleet key for fleet placement, otherwise the deployment key plus keyed regions from the app manifest (`regionsecrets.go:381–409`). Both credential halves use that sealer before writing the default or named bundle (`internal/objstore/walk.go:1115–1161`). The bucket region supplies the environment variable, not the key selector. The test at `internal/console/apistore_region_test.go:580–616` opens the minted secret with the placed key and rejects the other key.

## Census at dd31832093c4629526f5b7d7f6548644ede7c5d5

I independently enumerated Linux amd64 and arm64 inputs with cgo disabled. I recomputed SHA-256 over sorted path, NUL and hex file-digest rows joined by newlines, including go.mod, go.sum and staticcheck.conf at root. Both match `internal/provision/testdata/plan14-root-reads-regional-store-grant.tsv:3–4`. No unit or disposition changes. The chain retains P9's seal `9052f27762200dfe4825cf1cf0bca2724295629d08a3cb6aa745d97667e57c1e`.

- **APPROVE `.`** — 189 inputs, `45abce6c60aba1d1339fca01420d6070e67add44f135167ca02a3af80c4e3ff0`. Reviewed `apimode.go:2019–2025,2073–2078,2394–2402,2437`, `store.go:52–92,189–216,267–321,359–386,679–684`, `store_region.go:23–250`, `store_versioning.go:187–205`. CLI metadata, validation and API requests introduce no tenant-selected root file, command or local input.
- **APPROVE `internal/objstore`** — 26 inputs, `04dd8d95e7e97b178b9f84eb8aca555ca5679798c9b8ebb84b56e9d632a9df0b`. Reviewed `aws.go:73–189`, `memprovisioner.go:76–196`, `objstore.go:37–42,73–77`, `region.go:26–351`, `walk.go:241–354,425–440,559–563,639–643,725–729,814–820,1176–1189`, `versioning.go:184–188`, `writecred.go:486–490,555–557`. These route console storage work through a configured backend. I found no new root-side read or weakened root input check. This approval is limited to the root-read census.

## Test results

All requested tests passed with GOMAXPROCS=2, -p 1 and the default Go cache.

- `go test -p 1 ./internal/objstore` passed in 4.871s.
- `go test -p 1 ./internal/console -run 'Store|Region|Scan' -skip Submission` passed in 151.296s.
- `internal/provision` passed TestCensusRebaseCarriesDispositions, TestPlan9B8RecordWriteCensus, TestCensusScopeIsTheRootBinary, TestPlan14RootReadCensus and TestPlan14RootInputInventoryCoverage in 24.368s. J4 reported 41,854 reachable declarations and zero failures.

The failure scenarios above are code traces. I did not edit the implementation, replay the builder's nine mutations, run root-package or cmd/console tests outside the requested selection, or exercise live infrastructure.

## Copy inventory against e7d40b8fc

Changed help entries and the new documentation section appear in full. Formats retain their placeholders. The audit entries show the exact source expressions so optional fragments remain visible. Repeated diagnostics are listed once. The new response fields are `region` and `store_regions`, with optional `region` on declared and grant blocks. The strict decoder can also surface the existing unknown-field message from `internal/console/authcli.go:720–723`.

```text
json: unknown field %q — this door refuses a body it does not fully understand rather than acting on the part it does
```

### Command help in store.go:52–65,80–92

```text
  create --app <a> [--env-prefix <PREFIX>] [--environment <e>] [--region <r> [--unscanned]] [--versioning [--keep-days <n>]]
                          declare that this app wants object storage, under
                          an env prefix (default CARLOS_STORE). For an
                          approved account, this also provisions the store.
                          --environment declares a store belonging to one
                          named config bundle, with its own bucket and its
                          own credential, delivered into that bundle.
                          --region asks for the bucket in a region the
                          deployment makes stores in, other than its own.
                          The region is chosen here: every later create
                          or grant names it again, and it is fixed once
                          the store is granted. A store in another region
                          is not virus scanned, and --unscanned accepts
                          that.

  grant --app <a> [--bucket <name>] [--environment <e>] [--region <r>] [--unscanned]
                          provision the declared store and deliver its
                          credentials. Needs a deployment operator
                          (CARLOS_STORE_OPERATORS) — a 403 for anyone else,
                          member or not. --bucket adopts an existing bucket
                          in the deployment's own region instead of
                          minting one; a granted store's bucket is fixed.
                          --region names the store's declared region, and
                          a store in another region needs it; any other
                          region is refused. A store in another region
                          always gets a new bucket. --unscanned accepts
                          that a store in another region is not virus
                          scanned.
```

### Usage in store.go:198,368

```text
usage: carlos store create --app <a> [--env-prefix <PREFIX>] [--environment <e>] [--region <r> [--unscanned]] [--versioning [--keep-days <n>]] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]
usage: carlos store grant --app <a> [--bucket <name>] [--environment <e>] [--region <r>] [--unscanned] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]
```

### store create | -h

```text
  --region <string>         make the store's bucket in this region (one the deployment makes stores in; default: its own)
  --unscanned               accept that a store in another region is not virus scanned (needed with --region for one)
```

### store grant | -h

```text
  --bucket <string>         adopt this existing bucket instead of minting one (the deployment's own region only)
  --region <string>         the store's declared region (needed for a store in another region)
  --unscanned               accept that a store in another region is not virus scanned (needed with --region for one)
```

### CLI refusals in store_region.go:51–134

```text
--region is empty. name a region code such as eu-west-2, or leave --region out for a store in the deployment's own region
--region %q is not a region code (e.g. eu-west-2)
--bucket is empty. name the bucket to adopt, or leave --bucket out to make one
a store in another region cannot adopt a bucket. CARLOS makes its bucket; leave --bucket out. nothing was granted
this console is older than regional object storage and would make the bucket in its own region. Upgrade the console, or drop --region
this deployment makes no object stores, so none can be made in %s
this deployment does not make object stores in %s. it makes them in %s
the console recorded this store in %s, not %s. nothing was provisioned
the console made bucket %s in %s, not %s. run carlos store status --app %s
```

### Status format and inserted fragment in store.go:679–684

```text
  declared: prefix %s%s, by %s at %s\n
", region "
```

### Console responses in apistore.go:338–417,708,860,1158,1162

```text
region is empty. name a region code such as eu-west-2, or leave region out for a store in the deployment's own region
invalid region %q. want a region code such as eu-west-2
this store is in %s. run the command again with --region %s
a store in another region cannot adopt a bucket. CARLOS makes its bucket; leave --bucket out. nothing was granted
a store in another region is not virus scanned: this deployment's scanner reads objects in its own region only. run the command again with --unscanned to accept that
this account's plan requires its stores scanned, and a store in another region cannot be scanned. nothing was created
scanning was requested for this store, and a store in another region cannot be scanned. nothing was created
this deployment makes no object stores, so none can be made in %s
this deployment does not make object stores in %s. it makes them in %s (CARLOS_STORE_REGIONS)
this store was declared in %s. run the command again with --region %s, or declare it again with carlos store create --region before it is granted
this store is already granted another bucket. its bucket is fixed; run carlos store status to see it, or destroy and re-create the store to adopt another
this store's region is not one this console makes stores in (it makes them in %s). nothing was created
could not read the account's plan. nothing was declared; try again
this store is already granted in %s. its region is fixed; destroy and re-create it to move it
could not read the account's plan. nothing was granted; try again
bucket is empty. name the bucket to adopt, or leave bucket out to make one
```

### Scanner and media responses in scanpass.go:289, mediastore.go:23 and media_copy.go:27

```text
this store's bucket is in another region, and this deployment's virus scanner reads objects in its own region only. scanning is not available for it yet
store_in_another_region
browser uploads and conversion are not supported yet for a store in another region. this store is in %s
```

### Audit expressions in apistore.go:746,877,1211 and apistore_provision.go:103

```text
s.audit(acct, app, addr, "store-create", "declared a store with env prefix "+prefix+storeRegionSuffix(region)+storeEnvSuffix(env)+" (cli)")
return " in region " + region
s.audit(acct, app, addr, "store-grant", "granted a store in bucket "+storeBucketName(rec)+storeRegionSuffix(storeGrantRegion(rec))+storeEnvSuffix(env)+" (cli)")
s.audit(acct, app, actor, "store-provision", "provisioned a store in bucket "+storeBucketName(rec)+storeRegionSuffix(storeGrantRegion(rec))+storeEnvSuffix(env)+" (cli)")
```

### Startup errors in cmd/console/storeregions.go:29,35,45 and main.go:1264

```text
console: %v
CARLOS_STORE_REGIONS is set: also set CARLOS_STORE_BACKEND (there are no object stores on this deployment to place)
CARLOS_STORE_REGIONS is set with CARLOS_STORE_ENDPOINT: an S3-compatible endpoint is one place, so its stores cannot be in other regions. Unset one of them
CARLOS_STORE_REGIONS names %q, which is not a region code (e.g. eu-west-2)
```

### Operator logs in apistore.go:707,1157,1185, apistore_provision.go:89 and scanpass.go:202,286

```text
console: api store create %s/%s: plan limits: %v
console: api store grant %s/%s: plan limits: %v
console: api store grant %s/%s (region %q): %v
console: api store provision %s/%s: %v
console: scan pass: %s/%s: store is in %s, outside the scanner's region; not swept
console: store is outside the scanner's region
```

### Underlying errors and format fragments in internal/objstore, deduplicated

```text
%w: %s
%w: %q is not a region code
objstore: the home region's S3 client is not an *s3.Client
objstore: %q is not a region code
objstore: this deployment does not make stores in that region
objstore: store already granted; its region is fixed
objstore: the grant's region is not the region the store was declared in
objstore: the store is in another region, and the grant did not name it
objstore: a store in another region cannot adopt a bucket
objstore: store already granted another bucket; its bucket is fixed
objstore: the account's plan requires scanning, and a store in another region cannot be scanned
objstore: the store asks for scanning, and a store in another region cannot be scanned
objstore: a store in another region is not scanned, and the grant did not acknowledge it
": it is in "
%w (%s)
objstore: store's bucket is in %s: %w
objstore: store record %s names region %q, which is not a region code; repair the record
objstore: store record %s: its grant says region %s and its provisioned block %q; repair the record
%w: it has %s
objstore: backend made bucket %s in %q, the store's region is %q
```

### docs/site/cli.md:2618–2678

#### A store in another region

A store's bucket is made in the deployment's own region unless you ask for
another. `--region` on `create` or `grant` asks for one of the other regions
the deployment makes stores in. The store's variables then carry that region,
so `<PREFIX>_REGION` is where the bucket really is.

Virus scanning runs in the deployment's own region only, so a store in another
region is not scanned. `--unscanned` says you accept that, and a store in
another region is not made without it:

```sh
carlos store create --app hello --environment uk --env-prefix HELLO_S3 --region eu-west-2 --unscanned
carlos store status --app hello --environment uk
```

On an account approved for object storage, `create` also makes the bucket.
Otherwise an operator grants it, naming the same region:

```sh
carlos store grant --app hello --environment uk --region eu-west-2 --unscanned
```

The region is chosen once, at `create`, and every later `create`, `grant`
or provision names it again. Nothing is inherited. A call without `--region`
on a store in another region is refused, and the refusal names the region to
give. A call naming any other region is refused too, whether the store was
declared at home or elsewhere. Without `--region`, a store in the
deployment's own region works as it always has.

A region the deployment does not make stores in is refused, and the refusal
lists the ones it does. So is an empty `--region`, and an empty `--bucket`.

A store in another region always gets a new bucket, named the way the
deployment names its buckets. `grant --bucket` adopts an existing bucket in
the deployment's own region only. For a store in another region it is
refused before anything is recorded or made.

The region is fixed once the store is granted, like the env prefix. A re-run
of `grant`, `create` or `rotate` acts on the bucket where it is. To move a
store, destroy it and create it again.

Browser uploads (`carlos store uploads`) and media conversion are not
supported yet for a store in another region. They are refused before the
bucket is read or changed.

A store that has to be scanned never goes to another region. On a plan that
requires scanning, `create` and `grant` refuse another region, and so do
they for a store that has asked for scanning. `carlos store scan` refuses a
store in another region.

An operator lists the extra regions in `CARLOS_STORE_REGIONS` on the console,
comma separated, beside `CARLOS_STORE_REGION`. The console refuses to start
with a malformed list, or with one set beside `CARLOS_STORE_ENDPOINT`: an
S3-compatible endpoint is one place, whatever region a request names.

Taking a region out of `CARLOS_STORE_REGIONS` stops new stores there. The
stores already in it keep working, served in their own region as before:
`grant`, `rotate`, write credentials, storage limits, versioning and
destroying the store all go on.


## Stopping decision

Round 3 ends with two P1s, two P2s and one P3. The blockers share a lifecycle distinction but occur at different boundaries. Refusing seed takeover of regional declarations and refusing creation-capable repair in unlisted regions would remove the two demonstrated failures without cutting ordinary servicing. The alternative is to cut those paths entirely or centralize the permitted transitions and test them against interrupted grants and concurrent declarations.

Round 1 found adoption, scanning and location-binding failures. Round 2 found inconclusive adoption evidence, blocked IAM enforcement and a lost home choice. The current review accepts Paul's scope cuts. A fourth round would check the seed and interrupted-grant transitions after a decision and needs Paul's explicit go. No branch post, implementation edits, commit or push were made.

NOT READY
