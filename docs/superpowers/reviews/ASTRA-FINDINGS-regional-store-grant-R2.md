# Regional store grant review, Round 2 of 3

Reviewed by Codex. Branch `one-platform-p14-regional-store`, local tip `f32bf6dc9aaf7f8a51dbd7664b3aadc818f95710`. After `git fetch origin`, main is `e7d40b8fcb2ebaa6a3b516a3615fd88fe8ad93cd` and the merge base remains `fdd56a9fe4978f97ab6358dbabf3c095457a1b7b`. Round 1 was the session review of `9da00200a`. I reviewed the fixes against that commit and traced their callers on this tip.

## Round 1 disposition

- **P1.1 partly resolved.** A redirect naming a different region stops adoption. Access errors and missing location evidence can still pass. See A.
- **P1.2 partly resolved.** Declaration-only and conflicting nonempty bucket names work. An explicitly empty bucket still mints, and an absent bucket can be created during adoption. See A and D.
- **P1.3 resolved for first placement.** The grant walk checks the plan, scanning block and acknowledgement before claiming names. Later scan requests refuse the foreign record.
- **P2.4 partly resolved.** Blank strings and unknown fields are refused. JSON null still selects the default. See D.
- **P2.5 partly resolved.** Rotate, finish, write-credential revoke and teardown reach IAM. Storage plan enforcement still cannot change existing policies after withdrawal. See B.
- **P2.6 partly resolved.** Explicit regions bind the two CLI calls. An inherited region does not. An explicit home declaration also loses its constraint before operator grant. See C and E.
- **P3 partly resolved.** The shared identity predates the branch. The new reference to it is in a branch-added file. See G.

## P1

### A. Adoption continues without positive bucket evidence

**Same family as R1 P1.1 and P1.2.** An explicit adoption must establish the named bucket and its actual region before the grant becomes fixed.

`internal/objstore/aws.go:485–513` returns success for a 403 with a matching region header, a 200 without a region, or any other error carrying the matching region. A 404 returns false with no error before inspecting the header. Both `internal/objstore/region.go:161–167` and `internal/objstore/aws.go:470–474` discard that boolean. A provisioner without the locator also passes the preflight.

- A wrong-region 301 or 403 with a different region is refused. A 403 without a header also fails. A same-region 403 can leave name claims, a fixed grant and an IAM user before CreateBucket fails. The operator cannot retry with the right bucket because the grant is now fixed.
- A typo naming an absent bucket can create a new empty bucket during an explicit adoption. More seriously, if CreateBucket answers BucketAlreadyOwnedByYou and the follow-up HEAD returns 404, EnsureBucket still returns the configured region. A non-versioned walk can mint and deliver credentials for a bucket it just failed to find.
- See `internal/objstore/walk.go:293–305,335–355,383–386,427–440,470–482`. The real SDK fixture in `internal/objstore/region_guard_test.go:231–250,279–335` covers a redirect mismatch and a positive HEAD, not these outcomes.

**Ownership.** Account approval alone cannot adopt. The CLI stops at declaration and the grant handler requires a deployment operator (`store.go:306–314`, `internal/console/apistore.go:1057–1069`). An occupied name owned by a different AWS account returning BucketAlreadyExists fails at CreateBucket before key mint. A matching location header does not prove ownership. The preflight sends no ExpectedBucketOwner. Within the deployment's AWS account, the operator can assign an unclaimed bucket to a CARLOS account. The claim checks protect other recorded stores, not external tenant ownership (`internal/objstore/nameclaim.go:194–232`). I found no automatic successful grant of another AWS account's bucket from a 403 alone.

**Recommended decision.** Refuse explicit AWS adoption unless an owner-checked HEAD succeeds and reports the requested region. Keep absence as a creation case only for minted names. Require positive confirmation after AlreadyOwned and refuse unsupported verification before side effects. Add SDK cases for denied, missing, headerless and owner-mismatched responses and assert claims, grant, IAM and delivery stay untouched on preflight failure. S3 documents the distinction between location and permission at [https://docs.aws.amazon.com/AmazonS3/latest/API/API_HeadBucket.html](https://docs.aws.amazon.com/AmazonS3/latest/API/API_HeadBucket.html).

### B. Withdrawing placement blocks changes to existing write permissions

**Same family as R1 P2.5.** Withdrawal must preserve the ability to restrict existing principals.

An already provisioned store crosses its storage cap after withdrawal. `internal/console/planstorage.go:81–92,131–153` writes WritesDenied and calls GrantIn. That reaches `internal/objstore/region.go:361–368`, which requires a placed provisioner. The call fails before the principal and writer policy updates at `internal/objstore/walk.go:383–397`. Retries keep failing while the region stays withdrawn. Existing credentials can continue uploading despite the deny. The inverse transition also leaves an obsolete deny in place.

**Recommended decision.** Converge both existing IAM policies without invoking a placement walk. Preserve the applied marker only after both succeed. Test both transitions after withdrawal with a live writer and zero bucket calls. The existing policy-only helper at `internal/objstore/walk.go:547–576` updates only the main principal.

### C. An explicitly declared home region can be overridden

**Same family as R1 P2.6, binding a member's location choice.** A named region must survive until the first grant.

Declare only with an explicit home region. `internal/console/apistore.go:518–524,648–653,679–684` erases the home name before storing the declaration. An operator can then grant in another allowed region with the acknowledgement. `internal/objstore/region.go:370–391` treats the empty declaration as no preference. The grant can succeed in the other region without any redeclaration. This regresses the explicit home declaration from R1.

**Recommended decision.** Preserve explicitly named home on the declaration, while omitting it on the grant and preserving legacy bytes when the flag is absent. Alternatively refuse an explicit home choice if the record format must never distinguish it. Test explicit home followed by a foreign operator grant, alongside an omitted choice.

## P2

### D. Presence checks miss JSON null and an empty bucket flag

**Same families as R1 P2.4 and P1.2.** An invalid explicit selector must not turn into a default.

The three handlers decode region as a string pointer. JSON `{"region":null}` becomes nil and passes as omitted (`internal/console/apistore.go:310–317,509–518,1089–1101`, `internal/console/apistore_provision.go:50–60`). Strict unknown-field handling does not distinguish null. Likewise `--bucket=""` or whitespace is trimmed and omitted (`store.go:361–385`, `store_region.go:169–175`). The API also treats a blank bucket as a mint request (`internal/console/apistore.go:1086,1111–1116`).

Use presence-aware decoding for both selectors and reject null or blank when present. Check bucket flag presence before resolving a session. Preserve truly omitted fields.

### E. An inherited declaration can still move between calls

**Same family as R1 P2.6.** The location observed by create must bind provision.

Re-run create with `--unscanned` and no region on a pending foreign declaration. Another member changes that declaration to home before provision. `store.go:300–321` passes the original empty option, not the returned effective location. `store_region.go:91–108,204–208` skips the comparison and omits the region. `internal/console/apistore_provision.go:57–84` sets Bound false and `internal/objstore/region.go:106–109` skips the check. Provision succeeds at home. The explicit-flag path does bind correctly.

Bind provision and the final reply to the observed foreign region when inheriting it. Preserve the legacy ordinary home request. Test the interleaving without an explicit region.

### F. Browser upload settings still use the home S3 client

**Family: S3 operations must use the recorded bucket region.** The regional design's claim that browser uploads already route by Provisioned.Region does not hold for a regional default store.

`cmd/console/media.go:175–193` builds one settings client in the deployment region. `internal/console/mediastore.go:81–101` reads tags and inspects through that client before comparing the recorded region. `internal/mediaaws/buckets.go:66–87` stops inspection on a redirect. `internal/console/apistoreuploads.go:269,392–402,452` uses that same client for status and mutations. A regional default store can fail verification or send requests to the wrong endpoint. The named environment adoption path does not use this door.

Select an allowed regional settings client or explicitly refuse unsupported regional browser settings before any S3 call. The economics sweep separately uses the stored region directly (`internal/console/economicspass.go:1265,1307`), so the withdrawal wrapper does not prohibit every S3 read in the console.

## P3

### G. Shared fixture identity

**Same family as R1 P3.** `internal/console/apistore_region_test.go:76` repeats the shared fixture's non-example address. The fixture predates this work, but this assertion was added in R1. Follow up by obtaining the actor from the fixture or using an example-domain fixture.

## Verified paths and limits

- **Scanning.** `internal/objstore/walk.go:266–276,350–359` checks the record and uses its ETag to commit the grant. `internal/objstore/region.go:132–145,404–415` rejects a scan block even with acknowledgement. A later scan request checks foreign placement on each conditional write attempt (`internal/console/apiscan.go:194–218,286–317`). A winning concurrent scan write prevents the stale grant write. An intervening write after the initial read can still leave name claims before the CAS fails. No backend provisioning follows that failed CAS.
- **Withdrawal.** The wrapper at `internal/objstore/region.go:282–325` refuses create, empty and delete and exposes no versioner. Grant and versioning require placement. Teardown skips bucket operations, removes the principals and returns before deleting the store record (`internal/objstore/walk.go:824–828,866–879,913–951`). I found no path through this wrapper that creates or deletes a withdrawn bucket. Rotation, finish and write revocation continue. The wrapper also allows fresh writer sessions. The retained record is not a permanent retirement lock (`internal/objstore/writecred.go:482–522`).
- **Auditing.** Regional 409s return before success audits (`internal/console/apistore.go:359–379,661–707,1129–1157`, `internal/console/apistore_provision.go:87–103`). Grant and provision log the refusal, with no separate refused-action audit. A successful declaration can have its own audit before a later provision 409. No new audit field records the acknowledgement. A late mismatch from EnsureBucket may already have written the grant and IAM user despite no success audit.
- **Deployment.** The console and permissions boundary both depend on the configured bucket prefix (`infra/modules/region-host/main.tf:845–854,901–907`). I did not verify live permissions or bucket ownership. P9 on fetched main selects additional keys by app placement (`internal/console/sealkey.go:115–123,154–160` on main). This branch still uses the shared sealer. No integrated build with moved main was performed.

## Census at the reviewed tip

I independently enumerated Linux amd64 and arm64 build inputs with cgo disabled and hashed the sorted per-directory path, NUL and hex SHA-256 rows per `internal/provision/census_scope_test.go:182–235`. Both values match `internal/provision/testdata/plan14-root-reads-regional-store-grant.tsv:3–4`. No changed units or dispositions.

- **APPROVE `.`** — 189 inputs, `f0f780460692f57acfe33e0991f2c852433021e2e9589eab5b838c742354313e`. Reviewed `apimode.go:2402–2412,2445–2447`, `store.go:52–90,187–216,267–324,358–387`, `store_region.go:23–220`, `store_versioning.go:186–206`. Flag checks and API bodies add no tenant-selected local read or executable.
- **APPROVE `internal/objstore`** — 26 inputs, `2f4e8fd3ed2b5ced9415f0eb802889d4cd7d11f511fb0a0e9372368954f2a043`. Reviewed `aws.go:84–161,450–514`, `region.go:39–167,242–415`, `memprovisioner.go:94–278`, `walk.go:246–355,427–440,562–576,642–660,728–732,824–951,1187–1199`, and the R1 record, versioning and writer changes. The new HEAD uses a validated operator-supplied bucket via the console's configured client. I found no new root read selected by a tenant, app or agent. The production-storage verdict is separate.

Main's chain now ends at P9 with a different seal and root envelope. Reconcile the chain and recompute the integrated envelopes before landing. These approvals cover only the reviewed bytes.

## Tests

All requested tests passed with GOMAXPROCS=2, -p 1 and the default Go cache.

- `go test -p 1 ./internal/objstore` passed in 4.487s.
- `go test -p 1 ./internal/console -run 'Store|Region|Scan' -skip Submission` passed in 142.708s.
- `internal/provision` passed TestPlan9B8RecordWriteCensus, TestPlan14RootReadCensus, TestCensusScopeIsTheRootBinary, TestCensusRebaseCarriesDispositions and TestPlan14RootInputInventoryCoverage. J4 reported 41,786 reachable declarations and zero failures.

I read the root-package approved-account sequence at `store_region_e2e_test.go:94–136`. It uses a memory backend and a caller who is also an operator. The requested test selection excludes that package, so I did not run it. No live AWS calls or integration with moved main.

## Copy changes since Round 1

The following changed help entries and documentation section are reproduced in full. There are eight distinct new console responses, including two plan-read failures. The CLI adds a declaration-only confirmation. No wording evaluation.

### Command help in store.go, lines 52–65 and 80–90

```text
  create --app <a> [--env-prefix <PREFIX>] [--environment <e>] [--region <r> [--unscanned]] [--declare-only] [--versioning [--keep-days <n>]]
                          declare that this app wants object storage, under
                          an env prefix (default CARLOS_STORE). For an
                          approved account, this also provisions the store.
                          --environment declares a store belonging to one
                          named config bundle, with its own bucket and its
                          own credential, delivered into that bundle.
                          --region asks for the bucket in a region the
                          deployment makes stores in, other than its own;
                          fixed once the store is granted. A store in
                          another region is not virus scanned, and
                          --unscanned accepts that. --declare-only
                          declares and stops, so an operator can grant
                          it, adopting an existing bucket with --bucket.

  grant --app <a> [--bucket <name>] [--environment <e>] [--region <r>] [--unscanned]
                          provision the declared store and deliver its
                          credentials. Needs a deployment operator
                          (CARLOS_STORE_OPERATORS) — a 403 for anyone else,
                          member or not. --bucket adopts an existing bucket
                          instead of minting one; a granted store's bucket
                          is fixed. --region makes the bucket in that
                          region (default: the declared one, else the
                          deployment's own); fixed once granted.
                          --unscanned accepts that a store in another
                          region is not virus scanned.
```

### Usage in store.go, lines 197 and 370

```text
usage: carlos store create --app <a> [--env-prefix <PREFIX>] [--environment <e>] [--region <r> [--unscanned]] [--declare-only] [--versioning [--keep-days <n>]] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]
usage: carlos store grant --app <a> [--bucket <name>] [--environment <e>] [--region <r>] [--unscanned] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]
```

### Flag descriptions, empty region and declaration output in store_region.go:48,59 and store.go:189,311

```text
accept that a store in another region is not virus scanned (needed with --region for one)
declare the store and stop, making no bucket, so an operator can grant it (for example adopting an existing bucket with --bucket)
--region is empty. name a region code such as eu-west-2, or leave --region out for the deployment's own
  nothing provisioned (--declare-only). an operator grants it with carlos store grant
```

### Console responses in internal/console/apistore.go:316,339–341,372,374,666,1108

```text
region is empty. name a region code such as eu-west-2, or leave region out for the deployment's own
a store in another region is not virus scanned: this deployment's scanner reads objects in its own region only. run the command again with --unscanned to accept that
this account's plan requires its stores scanned, and a store in another region cannot be scanned. nothing was created
scanning was requested for this store, and a store in another region cannot be scanned. nothing was created
this store is already granted another bucket. its bucket is fixed; run carlos store status to see it, or destroy and re-create the store to adopt another
the bucket is not in this store's region, so no credentials were delivered. adopt a bucket in the store's region, or leave --bucket out to make one there
could not read the account's plan. nothing was declared; try again
could not read the account's plan. nothing was granted; try again
```

### Operator logs and underlying diagnostics, deduplicated

```text
console: api store create %s/%s: plan limits: %v
console: api store grant %s/%s: plan limits: %v
objstore: find bucket %q: %w
%w: bucket %s is in %s, not %s
objstore: the bucket is in another region
objstore: store already granted another bucket; its bucket is fixed
objstore: the account's plan requires scanning, and a store in another region cannot be scanned
objstore: the store asks for scanning, and a store in another region cannot be scanned
objstore: a store in another region is not scanned, and the grant did not acknowledge it
%w: declared %s, the caller checked %s
%w (%s)
objstore: store's bucket is in %s, which this deployment no longer makes stores in: %w
%w: it has %s
objstore: adopt bucket %s: %w
objstore: backend made bucket %s in %q, the store's region is %q: %w
objstore: %s/%s: credentials revoked; bucket %s is in %s, which this deployment no longer makes stores in. list it in CARLOS_STORE_REGIONS again and re-run to delete the bucket: %w
```

### docs/site/cli.md, lines 2599–2658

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
To adopt a bucket that already exists in that region instead, declare the
store with `--declare-only`, which makes nothing, and have an operator grant
it with `--bucket`:

```sh
carlos store create --app hello --environment uk --env-prefix HELLO_S3 --region eu-west-2 --unscanned --declare-only
carlos store grant --app hello --environment uk --region eu-west-2 --unscanned --bucket hello-uploads-uk
```

The adopted bucket must already be in the store's region. One elsewhere is
refused before anything is recorded. Once a store is granted its bucket is
fixed, so a later `grant --bucket` naming another bucket is refused rather
than ignored.

A region the deployment does not make stores in is refused, and the refusal
lists the ones it does. So is an empty `--region`. Without `--region` nothing
changes: `create` keeps the region already declared, and `grant` uses the
declared region, or the deployment's own if none was declared. A grant that
names a region other than the declared one is refused rather than overruling
it. `create` also checks, when it provisions, that the declaration still
names the region it was given.

The region is fixed once the store is granted, like the env prefix. A re-run
of `grant`, `create` or `rotate` acts on the bucket where it is. `--region`
naming another region is refused. To move a store, destroy it and create it
again.

A store that has to be scanned never goes to another region. On a plan that
requires scanning, `create` and `grant` refuse another region, and so do
they for a store that has asked for scanning. `carlos store scan` refuses a
store in another region.

An operator lists the extra regions in `CARLOS_STORE_REGIONS` on the console,
comma separated, beside `CARLOS_STORE_REGION`. The console refuses to start
with a malformed list, or with one set beside `CARLOS_STORE_ENDPOINT`: an
S3-compatible endpoint is one place, whatever region a request names.

To retire a region, destroy its stores first, then take it out of
`CARLOS_STORE_REGIONS`. Taking it out early stops new stores there, but the
stores already in it keep working for credentials: `rotate`, `rotate
--finish` and revoking write credentials all go on. Destroying one then
revokes its credentials and stops at the bucket, keeping the store's record,
and listing the region again lets the destroy finish.

## Stopping decision

Three P1s, three P2s and one P3. Under AGENTS.md rule 2 the recurring families stop here for Paul's choice. The alternatives are to gate unsupported cases before any durable work, cut adoption and early withdrawal from this slice, or enforce each invariant centrally with a guard test. I recommend the third option for placement and IAM servicing, with a positive preflight gate for adoption. No third fix or external post was made in this read-only review.

NOT READY
