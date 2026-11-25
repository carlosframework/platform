# Store write credential: design

Status: rev 4, 2026-11-25: option B, with the rollback P1 of round 3
answered by Paul's choice of a two-phase rollout (§10). No fourth design
round (Paul did not approve one); the code review checks §10 and the round
3 P2s explicitly. Asked for by Paul on 2026-11-25. Branch
`store-write-credential`.

Round history:
- Round 1, `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-design-R1.md`:
  NOT READY, 3 P1 and 4 P2. Accepted findings are marked **(astra 1.N)**.
- Round 2, `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-design-R2.md`:
  NOT READY. R1 1 and 3 to 7 resolved; 2 P1 and 2 P2 **(astra 2.N)**. Both
  P1s were in R1 2's family, "retiring a credential must also retire the
  sessions derived from it", so work stopped under stopping rule 2.
- Paul chose option B (rev 2 §12): mint through a per-store writer IAM user
  that never holds a lasting key, so the app's own key never gains STS.
  That removes the family rather than patching it. Paul also ruled that
  Service credentials may reach the door, and that a mint is not refused
  during a rotation unless the design shows a reason (it does not, §5).
- Round 3, `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-design-R3.md`:
  NOT READY. Every round 1 and 2 finding resolved or moot, except R2 3
  (partly). One new P1, rollback to a writer-unaware console, and two P2s.
  Paul chose a two-phase rollout enforced in code (§10, **astra 3.1**); the
  P2s are applied in §2.3 (**astra 3.2**) and §7 (**astra 3.3**).

## 1. What and why

Today an app has exactly one store credential (`CARLOS_STORE_ACCESS_KEY`
and `_SECRET_KEY`). It can read, overwrite and delete every object in the
store. An app that hands its store to a third party, such as LiveKit Cloud
Egress uploading a recording, has to hand over that whole credential
(`docs/site/live-streams-bring-your-own-livekit.md`, "Not yet supported").

This adds a second kind of credential, minted on request:

- **write only**: `s3:PutObject` (which also authorises
  CreateMultipartUpload, UploadPart and CompleteMultipartUpload),
  `s3:AbortMultipartUpload` and `s3:ListMultipartUploadParts`, nothing else;
- **under one key prefix** of the app's own store, named by the app;
- **temporary**: a lifetime the app chooses, 15 minutes to 24 hours;
- printed as access key, secret, session token, expiry, bucket and region,
  the fields LiveKit's `S3Upload` takes (`access_key`, `secret`,
  `session_token`, `region`, `bucket`).

No read, list, delete, tagging, ACL or bucket call. The store's Denys that
bear on a write still apply: the platform tag keys, the storage grace
write Deny, the history Denys.

## 2. Mechanism: GetFederationToken as the store's writer

Each store that uses write credentials gets a second IAM user, its
**writer**. The console mints a write credential with STS
`GetFederationToken` called as the writer, with an inline session policy
built by the core (§3).

AWS: "the session permissions are the intersection of the IAM user
policies and the session policies that you pass", and the user's
permissions boundary limits it too ("the intersection of all three policy
types"). So a write credential can never do more than:

1. the store user boundary, which the writer is created under
   (`infra/modules/region-host`, store buckets only);
2. the writer's inline policy (§2.2: write actions on its store's one
   bucket, the store's write-side Denys, `sts:GetFederationToken`);
3. the session policy (§3: one prefix, write only, explicit Denies on
   everything else).

Layers 1 and 2 already make the writer write-only on one bucket. A wrong
session policy can at worst let the third party write anywhere in that
one store. It can never read, list or delete, and never reach another
store or a deployment bucket.

The one other source of authority is a resource policy that names the
federated session's ARN **(astra 1.6)**. Store buckets carry no bucket
policy: the store user is denied `s3:PutBucketPolicy`
(`historyBucketDenies`), and no role in `infra/` is granted it. The session
policy's explicit Denies win over any resource policy anyway.

### 2.1 The writer user

- **Name:** `carlos-w-` followed by the store user's name without
  `carlos-store-`, so `carlos-w-<acct>-<app>[-<env>]`. It is shorter than
  the store user's name, so it always fits IAM's 64 characters, and it is
  unique exactly when store user names are. It belongs to one store by a
  name claim under the same `users/` namespace (`nameclaim.go`), taken by
  the first mint before anything else is written, and refused while a
  colliding store granted before claims exists. A store that does not hold
  the claim never mints through, rewrites or deletes the writer (code
  review round 1). No name on the store path starts `carlos-w-`.
- **Path and boundary:** the store user path (`UserPath`) and the store
  user boundary, through the same `EnsureUser`-style create that stamps
  the boundary. The console role's existing `iam:CreateUser` and
  `iam:PutUserPolicy` are conditioned on that boundary and scoped to that
  path, so they cover the writer.
- **Created** by the store's first mint, after the state object (§2.3) is
  written. A failure in between leaves a state object and no writer, and
  the next mint creates it.
- **Keys:** none that last. Only a mint makes a key for it, and the mint
  deletes it (§5). The app is never given a writer key.
- **Reaped with the store:** teardown deletes the writer (keys, inline
  policy, user) and gives its claim back, when this store holds the claim,
  then deletes the state object, before the record, which goes last as
  always. Each step treats "already gone" as done, so a re-run
  converges.

### 2.2 The writer's inline policy

One inline policy, named `carlos-store` as the store user's is, so
`DeleteUser` removes it unchanged. With `B` = `arn:aws:s3:::<bucket>`:

```json
{"Version": "2012-10-17", "Statement": [
  {"Effect": "Allow", "Action": ["s3:PutObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"], "Resource": "B/*"},
  {"Effect": "Allow", "Action": ["sts:GetFederationToken"], "Resource": "*"},
  {"Effect": "Deny", "Action": ["s3:PutObjectTagging", "s3:DeleteObjectTagging", "s3:PutObjectVersionTagging", "s3:DeleteObjectVersionTagging"], "Resource": "B/*"},
  {"Effect": "Deny", "Action": ["s3:PutObject"], "Resource": "B/*",
   "Condition": {"ForAnyValue:StringEquals": {"s3:RequestObjectTagKeys": ["carlos-scan", "carlos-scan-version", "carlos-scan-at"]}}},
  {"Effect": "Deny", "Action": ["s3:DeleteObjectVersion", "s3:PutObjectRetention", "s3:PutObjectLegalHold", "s3:BypassGovernanceRetention"], "Resource": "B/*"},
  // only while the store is past its storage grace (record writes_denied):
  {"Effect": "Deny", "Action": ["s3:PutObject"], "Resource": "B/*"},
  // only once revoked (§2.4):
  {"Effect": "Deny", "Action": ["*"], "Resource": "*",
   "Condition": {"DateLessThan": {"aws:TokenIssueTime": "<revoked_before>"}}}
]}
```

The Denys are the store policy's that apply to a write (the same lists,
from the same Go values). The infected-object read Deny and the bucket
Denys do not apply to a principal that can neither read nor reach the
bucket.

**The 2,048-character fit.** IAM caps a user's inline policies at 2,048
characters together. The writer has only this one, and at its largest (a
63-character bucket, the storage-grace Deny and a revocation) it is about
1,000. A test pins it under 2,048.

### 2.3 State, and keeping the writer's policy current

The state object, `apps/<acct>/<app>/write-credentials.json` (an
environment store: `write-credentials/<env>.json`), holds `{schema,
account, app, environment, at, by, revoked_before}`. Its presence says the
store has a writer. It is not in `store.json` because an older console
rewrites that record through a struct that would drop it **(astra 1.5)**.

The writer's policy depends on two inputs: the record's `writes_denied`
and the state's `revoked_before`. Three walks write it:

- the mint (§5);
- the revoke (§2.4);
- the grant walk, for a store that has a state object, right after it
  writes the store user's policy. That is how the storage-grace Deny
  reaches the writer when storage-limit convergence flips it.

**The lock discipline this rests on (astra 3.2).** One console process
per deployment, and these locks, which every caller holds:

- the mint and revoke doors: the account lock, then the store walk lock;
- the storage-limit and scan regrants: the account lock;
- the store grant door: the account lock, then the store walk lock;
- the instance private-store grant: the store walk lock, and the account
  lock when plans are on (`instanceprivatestore.go`, `plancaps.go`).

Every input that matters to a revocation's safety, `revoked_before`, is
written only by the revoke door, under both locks, and every other writer
of the writer's policy that could hold a stale copy of it takes the account
lock. So no two writers of the writer's policy run at once except a grant
walk without plans, which reads `revoked_before` and cannot change it.

On top of that, each write is **write-then-validate**:

1. Compute the policy from the record and the state object.
2. Write it.
3. Compute it again from fresh reads. If it differs, go to 2 with the new
   one, at most three times, then fail the walk.

This is retry assistance, not the safety proof: a validation read that
fails, a cancelled context or an exhausted retry can leave a stale write
last, and the walk then returns an error, so the door or the next pass
runs it again. A revocation writes the state object before the policy, so
a concurrent grant that read the state earlier sees the change in step 3
and writes again.

### 2.4 Revocation

`carlos store credential --revoke` sets `revoked_before` and writes the
writer's policy, so every write credential issued before it stops working
once IAM's change propagates ("it might take a few minutes for policy
updates to take effect"; the CLI says so).

**Rotation does not revoke, and does not need to.** The app's key is the
store user's and cannot call `GetFederationToken`: neither its inline
policy nor anything else grants it. A leaked app key therefore cannot mint
a session that outlives a rotation, and none of the rotation, reap or
grant-repair paths deletes a key a session was minted from. That is the
fault family of rounds 1 and 2, gone. A running recording also survives
the app rotating its key.

**Clocks (astra 1.4).** The Deny compares AWS's issue time with
`revoked_before`. The design assumes the console's clock is within
ε = 1 minute of AWS's (consoles run on EC2 with the Amazon Time Sync
Service; SigV4 refuses requests more than 15 minutes off).

- Only the console mints writer sessions, and mints and revokes take the
  same walk lock, so no session is being minted while a revocation is
  made. Every session issued before the revocation was issued at or
  before AWS's time at that moment.
- `revoked_before` = console now + ε, rounded up to the whole second,
  never earlier than one already set: it is at or after AWS's time while
  the console is up to ε behind. That closes R2 2's interval, which needed
  a key that could mint without the console **(astra 2.2)**.
- A mint is refused while console now < `revoked_before` + ε, which covers
  the console up to ε ahead.
- The exact check: the adapter reports AWS's issue time (`Expiration`
  minus the duration asked for), and a session issued less than a second
  after `revoked_before` is discarded and the mint refused, whatever the
  skew. No credential is handed out already revoked.

**Teardown and re-create (astra 2.4).** A store torn down and created
again reuses the writer's name. AWS does not say whether a federated
session survives its parent user being deleted and re-created with the
same name. If it did, a write credential from the old store could write
into the new one under its prefix, at most 24 hours from its mint. That is
the whole residual: writer sessions are only ever minted by the console,
write-only and prefix-scoped, and the app's key mints none.

## 3. The scope: the core's session policy

Built in `internal/objstore` (provider-neutral, no SDK), from the bucket
in the store's record and the validated prefix. With `R` =
`arn:aws:s3:::<bucket>/<prefix>*` and `W` = the three write actions:

```json
{"Version": "2012-10-17", "Statement": [
  {"Effect": "Allow", "Action": W, "Resource": R},
  {"Effect": "Deny", "Action": ["s3:*"], "NotResource": R},
  {"Effect": "Deny", "Action": ["s3:Get*", "s3:Delete*", "s3:Replicate*", "s3:Restore*", "s3:Bypass*",
     "s3:PutObjectV*", "s3:PutObjectR*", "s3:PutObjectL*", "s3:PutObjectT*"], "Resource": "arn:aws:s3:::*"},
  {"Effect": "Deny", "Action": ["s3:PutObject"], "Resource": "arn:aws:s3:::*",
   "Condition": {"Null": {"s3:RequestObjectTagKeys": "false"}}}
]}
```

The two scope Denies are what make the scope hold against a resource
policy **(astra 1.6)**: everything outside the prefix, and every object
action that is not a write, by family. The last Deny refuses any upload
that carries tags at all (`x-amz-tagging`), beside the writer's Deny on
the platform's own tag keys: AGENTS.md's "absence is not the property"
applied to the new credential. The MinIO contract runs this exact
document.

Why families and no `NotAction` (found by the MinIO contract in CI,
2026-11-25): MinIO's STS refuses a session policy with `NotAction`, since
it cannot marshal the empty action set that leaves, and it refuses any
action name it does not know, accepting a wildcard only when it matches
one it does. Each family above is accepted by both engines. Three AWS
object actions fit no such family and stay denied only by absence:
`s3:PutObjectAcl` (store buckets are made with ACLs disabled, so S3
refuses it anyway), `s3:ObjectOwnerOverrideToBucketOwner` and
`s3:InitiateReplication` (both need a replication configuration, which
the store's own policy denies setting). A test pins that list.

The prefix is validated before it goes near a policy:

- 1 to 200 bytes, ending in `/`;
- segments of `A-Z a-z 0-9 . _ -`, no empty, `.` or `..` segment, no
  leading `/`. This keeps IAM wildcards (`*`, `?`) and policy variables
  (`${...}`) out of the ARN;
- not `derived/` or under it: media conversion writes its outputs there,
  and a third party must not be able to plant files that look
  platform-made.

It can overwrite objects under its prefix (that is what `PutObject` is).
The docs say to give each third party a prefix of its own.

## 4. Lifetime

`ttl` is required, 15 minutes (STS's floor) to 24 hours, whole seconds.
LiveKit Cloud's longest egress is 12 hours (a track or segments; a file
output is 3 hours), and it uploads a file when the recording stops, so 24
hours covers the longest recording plus its upload. STS allows up to 36
hours; the lower cap shortens a leak.

## 5. The mint

Under `release.WithAppMutation` and, in the door, the account lock then
the store walk lock, so two mints of one store never overlap:

1. Refuse a bad prefix or lifetime, a store that is not provisioned, a
   store at an S3-compatible endpoint, and a revocation still settling.
2. First mint only: write the state object.
3. Ensure the writer exists and write its policy (§2.3).
4. `ListAccessKeys` on the writer and delete every key there. The writer
   is never given a key, and mints never overlap, so any key found is one
   a crashed mint left, whose secret died with that process.
5. `CreateAccessKey` on the writer.
6. `GetFederationToken` with that key, retried with backoff for about 30
   seconds while STS answers `InvalidClientTokenId` or `AccessDenied` (a
   new key and a just-written policy both take seconds to propagate).
7. `DeleteAccessKey`, always, also after 6 fails, on a context detached
   from the request's cancellation and bounded to 15 seconds. A failure is
   logged (the key id, never the secret) and the next mint's step 4
   deletes it.
8. The exact revocation check (§2.4), then the answer.

**No refusal during a rotation.** The two-key ceiling that forced it in
rev 2 was the store user's. The writer has its own two slots and holds no
key between mints, so a rotation of the app's key does not touch it.

The single-use key's secret lives only in the console process for the
seconds of steps 5 to 7. It is never logged, recorded or returned.

## 6. Provider boundary

- **Core** (`internal/objstore/writecred.go`): the prefix and lifetime
  rules, the session policy, the writer's name and policy, the state
  object, the walks. No SDK.
- **AWS adapter** (`internal/objstore/aws_writecred.go`): creating the
  writer, the single-use key and `GetFederationToken`. STS client from
  `internal/rootaws` (`LoadStaticConfig`, the bounded transport).
- **S3-compatible stores** (a record with an `endpoint`): refused with
  409 `write_credentials_unsupported`, saying a write credential needs AWS
  S3 and STS. The console also refuses to boot with both
  `CARLOS_STORE_WRITE_CREDENTIALS=1` and `CARLOS_STORE_ENDPOINT`, as store
  versioning does, and the AWS adapter refuses a mint when its S3 client
  has an endpoint. In this build IAM is always AWS's, so an AWS STS
  session would mean nothing at another endpoint. Nothing ever falls back
  to the full credential.
- **MinIO contract.** MinIO's STS `AssumeRole`, signed with a MinIO
  user's key, takes a session policy and grants the intersection of the
  user's policy and it. The CI step creates a MinIO user carrying the
  writer policy's shape and proves the core's session policy on a real
  policy engine. A future MinIO provisioner implements the same
  `MintSession` seam with that call.

The provisioner seam gains two methods:

```go
// EnsureWriter creates the writer user under the store boundary if absent
// and writes its inline policy (an overwrite).
EnsureWriter(ctx context.Context, name, path, policy string) error
// MintSession mints a temporary credential for user, narrowed by the IAM
// session policy policy, lasting ttl, through a single-use key.
MintSession(ctx context.Context, user, policy string, ttl time.Duration) (Session, error)
```

`DeleteUser` removes the writer as it removes a store user.

What a non-AWS deployment loses: write credentials. Its apps keep their
full credential.

## 7. Infra and IAM impact

`infra/modules/region-host`:

- variable `store_write_credentials` (bool, default false), precondition:
  needs `store_bucket_prefix`;
- when true, the store user boundary gains `Allow sts:GetFederationToken`
  on `arn:aws:sts::<account>:federated-user/carlos-write-*`, and the two
  multipart actions (today only under `store_conversion`) are included
  when either switch is on **(astra 1.3)**. Off, the boundary renders byte
  for byte as today;
- no change to the console role. `host_store` already grants every IAM
  call the walks make on users under the store path: `CreateUser` and
  `PutUserPolicy` (boundary-conditioned), `GetUser`, `CreateAccessKey`,
  `DeleteAccessKey`, `ListAccessKeys`, `DeleteUserPolicy`, `DeleteUser`.
  The STS call is made as the writer, not the role.

What the boundary change gives each principal under it **(astra 3.3)**:

- **store users** (app keys): no STS. Their inline policy, unchanged for
  every store, grants none. But with `store_conversion` off, turning
  `store_write_credentials` on adds `s3:AbortMultipartUpload` and
  `s3:ListMultipartUploadParts` to the boundary, and every store user's
  inline policy already asks for both, so existing app keys gain those two
  calls on their own bucket. Neither reads or writes object data; this is
  the state `store_conversion` already produces. A tofu test pins it;
- **managed fleet users**: nothing new; their inline policies grant
  neither STS nor the multipart calls on store buckets;
- **writers**: `GetFederationToken` for session names under
  `carlos-write-`, and the write actions.

## 8. Surface

Console doors, registered in `routedecls.go`, refused to linked accounts
(`linkedpolicy.go`), refused on a host-claim console:

```
POST /api/cli/apps/{account}/{app}/store/credentials[?environment=e]
{"access": "write", "prefix": "recordings/", "ttl_seconds": 14400}
-> 200 {"access_key", "secret", "session_token", "region", "bucket",
        "prefix", "expires_at"}      Cache-Control: no-store

POST /api/cli/apps/{account}/{app}/store/credentials/revoke[?environment=e]
-> 200 {"revoked_before"}
```

Roles: `svcrole.Allow(svcrole.Service)` (Paul, 2026-11-25: the app's
backend starts each recording), so Admin too. A member's CLI token reaches
them through membership as usual. Both doors take the account lock and
then the store walk lock, as the uploads door does.

CLI, named like `store rotate`:

```
carlos store credential --write --prefix recordings/ --ttl 4h --app shop [--environment e] [--json]
carlos store credential --revoke --app shop [--environment e]
```

`--write` is required, so a later kind has room. The default output leads
with the expiry and the scope, then the values; `--json` prints the door's
answer, whose names match LiveKit's `S3Upload`. The secret and token go to
stdout only; nothing logs them, console or CLI.

The doors need `CARLOS_STORE_WRITE_CREDENTIALS=1` on the console (the
operator applies the module switch first). Without it: 503
`write_credentials_not_configured`.

## 9. Census

`TestPlan14RootReadCensus` covers `internal/objstore` and the root package
(both in the root binary) and every file under `infra/`. The changed units
are the grant and teardown walks, the new files, the provisioner seam, the
CLI, the region-host module, and `adoptHost` with the console floor
(§10), which is the one new root read: the floor object, and a scan of the
staged bytes D2 already reads. The record-write census (`routeDecls`,
`linkedPolicies`) takes re-pinned entries for the two new doors.

## 10. Two-phase rollout and the console floor (Paul's option A)

Round 3's P1: a console that does not know writers, rolled back to after a
writer exists, purges a store without deleting its writer and leaves the
storage-grace Deny off it. Paul ruled a two-phase rollout, enforced in
code, so such a rollback cannot happen while a writer exists.

**Phase 1 (this branch).** The console knows writers: grant, teardown,
purge (through teardown) and storage-limit convergence (through the grant
walk) all cover the writer user and its state object. But the doors cannot
open: `writeCredentialsPhase = 1` in `internal/console`, and below 2 both
doors answer 503 `write_credentials_not_released` whatever
`CARLOS_STORE_WRITE_CREDENTIALS` says. The boot log says so when the
variable is set.

**Phase 2 (a later branch, after a phase-1 release is on every console).**
One line: `writeCredentialsPhase = 2`.

**The console floor, on the adopting box.** Two parts:

- Every console build from phase 1 on carries the capability marker
  `carlos-console-capability:store-writers.v1` in its bytes
  (`release.ConsoleStoreWritersCapability`, logged at boot so the linker
  keeps it). No earlier console carries it.
- The first mint writes `control/console-floors/store-writers.json` to
  the deployment bucket, create-only, before it writes the state object or
  creates any writer. It is never deleted, and storage enforces that: the
  deployment bucket's policy (`infra/modules/deployment-buckets`,
  `ConsoleFloorsAreCreateOnly`, `ConsoleFloorsAreNeverDeleted`) denies,
  to every principal, a delete or a replacement under
  `control/console-floors/`, as it already does for box evidence. No box
  credential can remove the floor (code review round 1).

`adoptHost` (`internal/release/adopt.go`), beside D2, refuses to point a
route live on a build whose Go program is the console
(`github.com/carlosframework/platform/cmd/console`, read from the staged
bytes as D2 reads it) when the floor object exists and the staged bytes
lack the marker. The box checks the floor's existence with a one-key
bounded listing and never reads its body, whose size a region host could
choose. The refusal prints why and points nothing live; the next pass asks
again. A floor read that fails also refuses for that pass. This
is where D2 and D3 already enforce console releases, on the box, so a
rollback by any route (a console door, a bucket-direct promote) meets it.

What it costs and why it is safe:

- It is a root-side read of a deployment-bucket object any region host
  can write. A forged floor object can only make a box refuse console
  builds that predate phase 1: a refusal, never an admission
  (`bucket-records-are-not-a-tenancy-boundary`). Census: a new kind of
  read in `adoptHost`, for the reviewer to approve.
- Boxes must run a carlos binary with the gate before phase 2; the phase-2
  release note says so.
- Once a deployment has had a writer, it can never roll a console back
  below phase 1. That is the floor.

## 11. Tests

- Unit, test-first: prefix and ttl; the session policy; the writer's
  name, policy and 2,048 fit; the state object; the mint and revoke walks
  on the in-memory provisioner (refusals, stray writer keys reaped, the
  single-use key always deleted, the retry, revocation's margin and the
  exact AWS-time check with the console ahead and behind, no refusal
  during a rotation); write-then-validate against a revocation racing a
  grant; teardown removing the writer and state; the AWS adapter against
  stub IAM and STS clients; the doors and the CLI.
- Policy evaluation: a small IAM evaluator in the tests, over the
  boundary, the writer's policy, the session policy and a resource policy
  naming the session, proving a write credential cannot read, list,
  delete, tag, write outside its prefix, write another store or a
  deployment bucket, and that a revocation cuts it off.
- MinIO contract (`.amadan/ci.d/30-minio-contract`): a real session from
  MinIO's STS narrowed by the core's session policy, against a user with
  the writer's policy: put and multipart under the prefix succeed; read,
  head, list, delete, tag, put outside the prefix, put tagged and put to
  another bucket are denied.
- `tofu test`: the boundary byte for byte without the switch, the
  statements with it (with and without `store_conversion`), the
  precondition.
- The phase gate: both doors refuse in phase 1. The floor: the first mint
  writes it before the writer; `adoptHost` refuses a console build without
  the marker while it exists, and admits one with it, or any build while
  it does not.

## 12. Stopped after code round 2: named-unit recovery and the floor

Code review round 2 (`docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-code-R2.md`)
found one P1 in the rollback family, its third round running (design round
3's P1, code round 1's floor deletion, now this): named-unit recovery
(`internal/host/namedrecovery.go`, `namedrecovery_active.go`, through
`release.StageSignedHead`) points a route live with `PointLive` and
restarts it before `adoptHost` runs, so it never meets the console floor.
After phase 2 has made a writer, a signed console release from before
writers could be installed that way. Under stopping rule 2 there is no
further fix on this branch. Round 2's P2 (a failed first mint's writer
claim) is fixed.

It matters only once a writer exists, which needs phase 2. This branch is
phase 1: neither door can make a writer, a state object or the floor, so
no deployment running it can reach the failure.

The choices, for Paul:

- **A. One admission for every repoint** (Astra's recommendation). Every
  `PointLive` of a route (ordinary adoption, both named-unit recovery
  paths, the signed-head stage) goes through one console-floor admission,
  with a guard test that no other call site repoints a route, and witnesses
  for each path with a floor and a pre-floor console.
- **B. Refuse up front.** Named-unit recovery refuses a console-program
  route while the floor exists; such a console moves only through ordinary
  adoption, which has the gate.
- **C. Land phase 1 now, phase 2 after A or B.** This branch ships the
  writer-aware console with its doors shut; phase 2's one-line change waits
  for A or B on a branch of its own.

The author recommends C, with A as the follow-up.

## 13. Phase 1 lands; two P1s deferred to phase 2 (Paul, 2026-11-25)

Paul chose to merge phase 1 as it is: both doors refuse, so it cannot make a
writer, a state object, a floor or a credential. Two P1s are deferred, by
his ruling, to the phase 2 branch, which gets a fresh review. **Phase 2
(`writeCredentialsReleasedPhase = 2`) must not switch on until both are
fixed and reviewed.**

1. **Named-unit recovery bypasses the console floor** (code round 2,
   `REVIEW-FINDINGS-store-write-credential-code-R2.md` P1). Fix: section
   12's option A. Every repoint of a route (ordinary adoption, both
   named-unit recovery paths, the signed-head stage) goes through one
   console-floor admission, with a guard test that no other call site
   repoints a route, and a witness per path.
2. **The session policy's deny families leave object actions open to a
   direct session grant** (code round 3,
   `REVIEW-FINDINGS-store-write-credential-code-R3.md` P1:
   `s3:ListObjectAnnotations`, `s3:PutObjectAnnotation`,
   `s3:UpdateObjectEncryption` and any future S3 action). Fix: Paul's option
   1. The AWS session policy denies `NotAction` the three write actions
   again. MinIO gets its own document and its own contract test, since its
   STS refuses `NotAction`. Section 3 changes to match.

Both are listed in `docs/superpowers/notes/store-write-credential-followups.md`.
