# Regional store grant — final Round 4

Reviewed local tip `81452c3cc8843d3bafbf47d80d0a4cb1d7f35a1f` on `one-platform-p14-regional-store`. The round diff is against parent `dd31832093c4629526f5b7d7f6548644ede7c5d5`. The full branch and copy comparison are against `e7d40b8fcb2ebaa6a3b516a3615fd88fe8ad93cd`.

**No P1 remains.** Both Round 3 blockers are closed. Two P2s need fixes without reopening review. Paul approved this final round and allowed an explicit region change until first grant.

Round 1 reviewed `9da00200a` in session. [Round 2](ASTRA-FINDINGS-regional-store-grant-R2.md) reviewed `f32bf6dc9` and led to the scope cuts. [Round 3](ASTRA-FINDINGS-regional-store-grant-R3.md) identified the seed takeover, bucket retry, JSON, recorded-region and documentation issues. This review is limited to those issues, Paul's decision and regressions introduced in this round.

## Round 3 dispositions

| Item | Verdict | What I verified |
| --- | --- | --- |
| P1-1 — seed takeover | Resolved | All three seed entry points use the shared predicate before record reservation and again under the store lock. A foreign declaration without a grant is protected even when the seed ID matches. |
| P1-2 — bucket creation after unlisting | Resolved | Every tenant store CreateBucket goes through the guarded call. An interrupted grant and a missing-bucket repair cannot create after unlisting. See P2 below for the distinction between bucket absence and missing config. |
| P2-3 — duplicate selectors and trailing JSON | Resolved | All three requests use the single-value decoder and presence-aware field types. A second occurrence fails before it can erase or replace the first. |
| P2-4 — consistent recorded region | Partly resolved | The intended clients and delivery paths now share validation, but an empty region in a present provisioned block passes. |
| Explicit redeclaration | Matches Paul's decision | A member can explicitly change region before the first grant. Omitting a foreign choice fails. A grant block fixes it even when provisioning failed. |
| P3-5 — design consistency | Partly resolved | The main record-shape and backend sections are updated. The older-console section and two ordering claims still need correction. |

## P2 findings

### 1. A present provisioned block can still deliver an empty region

**Same family as R3 P2-4.** A completed record must have a usable region matching its grant. Only an interrupted grant can lack the provisioned block.

At `internal/objstore/region.go:262–286`, the mismatch and label checks require `provisioned != ""`. A regional grant with a provisioned block whose region is empty or missing therefore passes. Round 3's `grantRegion` at `dd3183209:internal/objstore/region.go:300–303` rejected that mismatch on re-grant. A home provisioned block with an empty region also bypasses the label check.

The validator returns the grant region for the regional example, but callers discard that result. Rotation can mint and deliver the raw empty value at `internal/objstore/walk.go:651–676`. Write-credential mint returns it at `internal/objstore/writecred.go:532`. The sweep passes it to the SDK at `internal/console/economicspass.go:1250–1271,1312–1313` instead of recording a validation failure. I found no ordinary console grant that produces this malformed record. The test at `internal/objstore/region_test.go:539–546` only creates a provisioned block when its region is nonempty, so it cannot distinguish the two cases.

**Fix.** Check block presence. When `rec.Provisioned != nil`, require equality with a nonempty grant region or a valid nonempty home label. Preserve the interrupted grant with a nil block. Add explicit present-but-empty cases for both shapes, and verify rotation makes no IAM call and the sweep marks the store unswept.

### 2. A failed delivery repair can be reported as a missing bucket

**Same family as R3 P1-2.** An unlisted region must prevent creation while accurately reporting the condition that stopped repair.

For an intact bucket in an unlisted region, remove one delivered variable. `GrantHealthy` checks delivery and endpoint, not bucket existence (`internal/objstore/walk.go:152–160,417–436`). The walk correctly refuses to issue CreateBucket. The new response at `internal/console/apistore.go:438–441` says the bucket would have to be made and offers destruction. The bucket may still hold all the app's data. The same situation can follow an interruption after bucket creation but before the provisioned record was written. `docs/site/cli.md:2679–2685` describes only an interrupted creation or a missing bucket.

**Fix.** Keep the refusal. Explain that this repair would call CreateBucket and requires relisting, without asserting that the bucket is absent or directing someone to destroy it. Add a test with an intact nonempty bucket and missing config. Verify the refusal preserves its contents and makes zero CreateBucket calls.

## P3 follow-up

**R3 P3-5 — align the remaining spec claims with the implementation.** In `docs/superpowers/specs/2026-12-17-regional-store-grant-design.md:119–120`, the CLI still supposedly refuses every unlisted grant. `store_region.go:108–113` allows a matching recorded grant. Lines 59–60 say every region refusal precedes claims and backend calls. Lines 205–211 say policy enforcement never reaches the bucket step. The new unlisted refusal follows IAM servicing, and `internal/console/planstorage.go:144–150` invokes the full grant walk, which can reach that step when delivery is incomplete. In that case the policies have been updated but the applied marker is left for retry. Qualify both statements.

## Caller and regression checks

- **Seeds.** Preflight and locked calls are paired at `internal/console/apiinstanceseed.go:367,488`, `apiinstanceimport.go:189,244` and `seedfile.go:131,178`. The preflight reads the store at `apiinstanceseed.go:207–218`. The walk locks at `instanceprivatestore.go:229`, re-reads at 256 and checks at 263 before replacing the declaration. Both call `seedOwnsStore` at 457–465 and `seedRegionalDeclaration` at 469–476. A later write races the conditional put at 334 and cannot be silently overwritten. Regionless and explicit home declarations retain the previous takeover rule. I found no fourth seed takeover. The ordinary private-store call at 179 supplies no seed ID and cannot trigger the seed-only rewrite at 296–299. The tests in `seedregional_test.go:72–136` cover both timings for all three entry points.
- **Bucket creation.** The home provisioner is saved at `internal/objstore/walk.go:270`. Lines 432–436 gate the only store EnsureBucket call using that provisioner's placement list. The AWS implementation issues CreateBucket at `internal/objstore/aws.go:476–492`. The two console claim adapters forward calls (`claim_backends.go:200–204`, `claim_store_effects.go:65–66`). `internal/awsmanaged/storage.go:254–261` creates managed fleet storage separately. Versioning and restore do not create buckets (`internal/objstore/aws_versioning.go:155–190,320–341`). I found no alternate repair call. `TestAnUnlistedRegionMakesNoBucket` in `internal/console/apistore_region_test.go:713–778` checks both regional and home counters and retries after relisting.
- **Ordering.** IAM servicing runs first. For an already provisioned versioned store, lines 402–409 of `walk.go` can also inspect or update existing versioning before the new refusal. A missing versioned bucket can fail there with a backend error before the 409. This is not a CreateBucket bypass. New-bucket versioning at 455 and key creation at 479 follow the guard. The original intact-store test at `apistore_region_test.go:625–704` exercises both plan policies, rotation, re-grant and teardown.
- **JSON.** `internal/console/apistore.go:307–341,576–585,1161–1175` and `apistore_provision.go:50–57` use the same value types and `authcli.go:706–724`. The Set bit is checked before decoding, including null and case variants. A null acknowledgement is false. Unknown fields, extra tokens and invalid trailing syntax fail. Trailing whitespace is accepted. I found no other tenant-store request choosing a bucket or placement region. The similarly named fields in the credential and versioning handlers are response fields. The duplicate guarantee is specific to region, bucket and unscanned.
- **Recorded region.** `internal/objstore/region.go:292–293,324–339,350–363` covers the exported versioning adapter, existing grants and servicing. Direct callers include `walk.go:571,651,737,828`, `versioning.go:185` and `writecred.go:488,555`. Versions and restore share `internal/console/apistoreversioning.go:117–130`. Both economics sizers follow `economicspass.go:1250–1261`, with failures marked unswept at 306–311. The hourly and manual scan paths call `scanpass.go:266–274` at 214 and 315. I found no additional store S3 client constructed from a recorded region outside these paths. The media settings client is built from deployment configuration. The validator checks syntax and agreement, not whether an AWS region exists.
- **Redeclaration.** `internal/console/apistore.go:585–591,708–755` distinguishes omitted from explicit home and uses a conditional write. `internal/objstore/region.go:116–138` checks grant and provision against the record the walk read. The CLI section at `docs/site/cli.md:2641–2651` now matches Paul's decision.

## Census at 81452c3cc8843d3bafbf47d80d0a4cb1d7f35a1f

I recomputed the two envelopes independently from the Linux amd64 and arm64 build inputs with cgo disabled. I used whole-file SHA-256 digests and sorted path, NUL and hex digest rows separated by newlines, including go.mod, go.sum and staticcheck.conf for the root. Both match `internal/provision/testdata/plan14-root-reads-regional-store-grant.tsv:3–4`.

- **APPROVE internal/objstore** — 26 files, `89813241ad4a5e28bca5c26958e4e53bae4a7e704b273082961b50da61a04f87`. The round changes in `region.go:28–33,239–293,324–363`, `walk.go:267–274,425–436` and `memprovisioner.go:73–75,224–230` add validation, a refusal and a fake counter. No new root read, executable, tenant-selected path or weakened root input check. The malformed-record finding concerns console storage behaviour.
- **CONFIRM prior approval of .** — 189 files, `45abce6c60aba1d1339fca01420d6070e67add44f135167ca02a3af80c4e3ff0`, unchanged from Round 3. No changed census units or dispositions. The chain seal remains `9052f27762200dfe4825cf1cf0bca2724295629d08a3cb6aa745d97667e57c1e`.
- **Record-write inventory approved.** `internal/provision/regional_store_grant_census_test.go:16–31` layers one digest over P9 for Server.runFrom. `internal/console/apiinstanceseed.go:450,493–495` keeps the same abort write and changes how its reason is obtained. No new write site or classification.

## Test results

All requested tests passed with GOMAXPROCS=2, -p 1 and the default Go cache.

- `go test -p 1 ./internal/objstore` passed in 5.383s.
- `go test -p 1 ./internal/console -run 'Store|Region|Scan' -skip Submission` passed in 150.247s.
- The five selected tests in `internal/provision` passed in 32.797s. They were TestCensusRebaseCarriesDispositions, TestPlan9B8RecordWriteCensus, TestCensusScopeIsTheRootBinary, TestPlan14RootReadCensus and TestPlan14RootInputInventoryCoverage. J4 reported 41,861 reachable declarations and zero failures.
- `git diff --check e7d40b8fc HEAD` was clean. The P2 scenarios are code traces. I did not run live infrastructure tests, mutate the implementation or run packages outside the requested selection.

## Copy inventory against e7d40b8fc

This covers the whole branch at the reviewed tip. Changed help entries and the CLI documentation section appear in full. Formats retain their placeholders. The audit expressions show the optional fragments exactly as assembled. Repeated diagnostics are listed once. The API adds `region` and `store_regions` to store replies and optional `region` to the declaration and grant. Requests can carry `region` and `unscanned`. The regional media refusal code is included with its text.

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

### store create -h in testdata/clireg-golden.jsonl

```text
  --region <string>         make the store's bucket in this region (one the deployment makes stores in; default: its own)
  --unscanned               accept that a store in another region is not virus scanned (needed with --region for one)
```

### store grant -h in testdata/clireg-golden.jsonl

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

### Console responses in apistore.go:361–444,735,887,1185,1189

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
this store's bucket would have to be made in %s, and this console no longer makes stores there (it makes them in %s). no bucket was made. list %s in CARLOS_STORE_REGIONS again to finish the grant, or destroy the store
this store's region is not one this console makes stores in (it makes them in %s). nothing was created
could not read the account's plan. nothing was declared; try again
this store is already granted in %s. its region is fixed; destroy and re-create it to move it
could not read the account's plan. nothing was granted; try again
bucket is empty. name the bucket to adopt, or leave bucket out to make one
```

### Seed refusal in apiinstanceseed.go:159, also used by import and file seed

```text
environment %s has a store declared in %s. A seeded instance makes its store in this deployment's own region, so choose another host.
```

### JSON refusal in authcli.go:755 and existing responses reached by the stricter decoder at lines 751,758–763

```text
a field appears more than once in the body. send each field once
request body too large
json: unknown field %q — this door refuses a body it does not fully understand rather than acting on the part it does
malformed JSON body
```

### Scanner and media responses in scanpass.go:295, mediastore.go:23 and media_copy.go:27

```text
this store's bucket is in another region, and this deployment's virus scanner reads objects in its own region only. scanning is not available for it yet
store_in_another_region
browser uploads and conversion are not supported yet for a store in another region. this store is in %s
```

### Audit expressions in apistore.go:773,904,1238 and apistore_provision.go:103

```text
s.audit(acct, app, addr, "store-create", "declared a store with env prefix "+prefix+storeRegionSuffix(region)+storeEnvSuffix(env)+" (cli)")
return " in region " + region
s.audit(acct, app, addr, "store-grant", "granted a store in bucket "+storeBucketName(rec)+storeRegionSuffix(storeGrantRegion(rec))+storeEnvSuffix(env)+" (cli)")
s.audit(acct, app, actor, "store-provision", "provisioned a store in bucket "+storeBucketName(rec)+storeRegionSuffix(storeGrantRegion(rec))+storeEnvSuffix(env)+" (cli)")
```

### Startup errors in cmd/console/storeregions.go:29,35,45 and main.go:1280

```text
console: %v
CARLOS_STORE_REGIONS is set: also set CARLOS_STORE_BACKEND (there are no object stores on this deployment to place)
CARLOS_STORE_REGIONS is set with CARLOS_STORE_ENDPOINT: an S3-compatible endpoint is one place, so its stores cannot be in other regions. Unset one of them
CARLOS_STORE_REGIONS names %q, which is not a region code (e.g. eu-west-2)
```

### Operator logs and internal diagnostics in apistore.go:734,1184,1212, apistore_provision.go:89, scanpass.go:202,292 and authcli.go:730–731

```text
console: api store create %s/%s: plan limits: %v
console: api store grant %s/%s: plan limits: %v
console: api store grant %s/%s (region %q): %v
console: api store provision %s/%s: %v
console: scan pass: %s/%s: store is in %s, outside the scanner's region; not swept
console: store is outside the scanner's region
console: a field appears more than once in the body
console: more follows the body's JSON value
```

### Underlying errors and format fragments in internal/objstore, deduplicated

```text
%w: %s
%w: %q is not a region code
objstore: the home region's S3 client is not an *s3.Client
objstore: %q is not a region code
objstore: this deployment does not make stores in that region
objstore: the store's bucket would have to be made in a region this deployment no longer makes stores in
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
objstore: store record %s names region %q, which is not a region code; repair the record
objstore: store's bucket is in %s: %w
objstore: store record %s: its grant says region %s and its provisioned block %q; repair the record
%w: it has %s
objstore: backend made bucket %s in %q, the store's region is %q
```

### docs/site/cli.md:2618–2686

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

The region is chosen at `create`. Until the store is first granted nothing
has been made, so a `create` naming another region declares the store again
there. To declare it again in the deployment's own region, name that region.
Once the store is granted, its region is fixed.

Every later `create`, `grant` or provision names the store's region again.
Nothing is inherited. A call without `--region` on a store in another region
is refused, and the refusal names the region to give. A `grant` or provision
naming any other region is refused, and so is a `create` naming another
region once the store is granted. Without `--region`, a store in the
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
destroying the store all go on. Only a new bucket needs the region listed: a
`grant` that would have to make the bucket, because an earlier grant stopped
before making it or the bucket is gone, is refused until the region is
listed again.


## Final decision

No P1. The builder should address the two P2s without another round. The P3 is a documentation follow-up. This is the last approved review. No implementation edits, commits, pushes or external posts were made.

READY
