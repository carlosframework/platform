# Virus scanning for the object storage primitive

**Date:** 2026-09-01
**Status:** approved in principle (Paul, 2026-09-01). Tony raised the
question. Items marked **(ruling)** were decided in conversation; items marked
**(decision)** are this spec's reasoning and can be argued with.

**Revision history.** Draft 1 was reviewed and six blockers found. Draft 2
fixed them and was reviewed again, finding four more. Draft 3 (this one) fixes
those and carries a **direction change from Paul, 2026-09-01**: after the
25-bucket GuardDuty cap surfaced, **ClamAV becomes the primary engine and
GuardDuty an option**, and the feature is offered to self-hosters rather than
being a Carloku-only control. **(ruling)**

## 1. What is being asked, and what can honestly be claimed

Tony asked whether CARLOS can scan objects for viruses. Asked whose problem
that solves, the answer was a **compliance checkbox** — someone wants to know
whether stored files are scanned and the deployment needs a defensible yes.
Coverage and evidence matter; detection latency and enforcement strength do
not. **(ruling)**

So the question to answer is not "how fast did we catch it" but **"how many
objects lack a recorded verdict?"**, and the answer must be a number someone
can check.

**The two sentences the audit response may use, and no stronger ones:**

> As of the last completed sweep, which finished at time T, N objects in this
> bucket carried no recorded verdict.

> For apps that store encrypted objects, scanning is not applicable — see §2.1.

Three words in the first sentence are load-bearing. *Completed* — a sweep in
progress is not an answer, which is why §5 keeps the last complete one
separately. *Recorded* — an absent verdict has causes other than "unscanned"
(a tag ceiling, a permissions failure, an engine that could not read the
object), and the count must not silently assert otherwise. *T* — the window is
as wide as a sweep takes, so §7.1 gives it a budget rather than leaving it
open-ended.

This is a point-in-time reconciliation, not a continuous guarantee. It is
still worth more than a scan-on-upload pipeline, whose misses are invisible
while a reconciler's are counted.

### 1.1 Why a reconciler and not a pipeline

CARLOS never sees the PUT. `internal/objstore` is a control plane and says so:

> It never touches the data plane — apps talk to their bucket directly with
> the delivered credentials.

It mints a bucket, creates one IAM user per app whose inline policy is exactly
two statements (`s3:ListBucket` on the bucket; `s3:GetObject`, `s3:PutObject`,
`s3:DeleteObject` under it, no conditions — `aws.go:129-130`), seals the
secret into the app's config, and steps out. There is no request path to hook
because there is no request path.

The lever that survives is that **CARLOS writes the app's IAM policy**, so the
control plane can gate reads on a verdict without being in the data path. §8
cashes that in.

## 2. Scope, and who this is for

**The primary engine is ClamAV, running on the deployment's own
infrastructure.** It has no bucket cap, works against any S3-compatible store,
and is available to any deployment including self-hosted ones. **(ruling)**

**GuardDuty is an option for AWS deployments that prefer to buy it**, kept
behind the seam. It is not the default, for a reason worth recording: AWS caps
Malware Protection at **25 protected buckets per account per Region, not
adjustable**, and CARLOS mints one bucket per app (`MintedBucket`,
`walk.go:62`). A bucket-per-app platform hits that ceiling at 25 apps. §4.2
covers what the engine must therefore do.

### 2.1 Scanning ciphertext is meaningless, and this must be said out loud

CARLOS's stated family default is server-blindness — *"If the server is
compromised, the attacker learns nothing"* (`building-carlos-apps/SKILL.md`).
An app following that default stores encrypted objects.

**A virus scanner cannot scan ciphertext.** Every object in such a bucket
scans clean, forever, whatever it contains. Two consequences the design must
carry rather than let someone discover after enabling it:

- **`scan status` must never present a clean result for an encrypted store as
  though it meant something.** The compliance answer for those apps is the
  second sentence in §1, not the first.
- **The ClamAV engine reads tenant object bytes.** For a server-blind app that
  is both useless and a trust regression, and it is the strongest argument for
  the per-app opt-in already chosen in §6: the app owner is the only party who
  knows whether their objects are plaintext, and the right party to consent to
  the deployment reading them.

The platform cannot reliably detect encryption, so it does not try to guess.
`scan request` states plainly what the member is consenting to, and `scan
status` repeats it. **(decision)**

## 3. The Scanner seam

`Provisioner`'s doc comment already promises this move ("A Hetzner/R2/Minio
provisioner arrives here later without touching a walk"). Scanning mirrors it.

```go
// Scanner is the scanning-engine seam. Like Provisioner, every method is
// idempotent — "already enabled" and "already gone" are successes — because
// the sweep that drives one must be re-runnable after a half-failure.
type Scanner interface {
	EnsureEnabled(ctx context.Context, bucket string) error
	// EnsureDisabled releases whatever EnsureEnabled took. Teardown calls it
	// BEFORE deleting the bucket (§7.3).
	EnsureDisabled(ctx context.Context, bucket string) error
	// Verdict answers the recorded verdict for one object. No verdict is
	// (VerdictUnknown, nil) — a state, not an error.
	Verdict(ctx context.Context, bucket, key string) (Verdict, error)
	// Scan causes one object to be scanned and its verdict recorded. It may
	// return before a verdict exists; the next sweep reads the result.
	Scan(ctx context.Context, bucket, key string) error
	// Enforcement names the tag this engine writes, so the policy writer can
	// deny reads on it (§8). Engine-specific by necessity.
	Enforcement() DenyTag
	// Capacity reports buckets still protectable and the cap; (-1, -1) is
	// uncapped. ClamAV is uncapped; GuardDuty is not (§2).
	Capacity(ctx context.Context) (remaining, cap int, err error)
	// Provenance names what did the scanning — engine and signature version —
	// for the evidence record (§5).
	Provenance(ctx context.Context) (engine, version string, err error)
}

type Verdict string

const (
	VerdictUnknown  Verdict = ""         // no recorded verdict
	VerdictClean    Verdict = "clean"
	VerdictInfected Verdict = "infected"
	VerdictSkipped  Verdict = "skipped"  // too large, unsupported, unextractable
	VerdictDenied   Verdict = "denied"   // the engine could not read the object
	VerdictFailed   Verdict = "failed"   // the engine tried and failed
)

type DenyTag struct{ Key, Value string }
```

`Verdict` hides that each engine reads its own tag key, so the sweep never
branches on engine. `Enforcement` is where that difference must surface,
because a Deny statement names a literal key and value.

`Provenance` is new in draft 3 and exists for the audit answer: "scanned with
what?" deserves a reply. The sweep records the engine and its signature
database version, so a pass run against three-month-old signatures is visible
rather than indistinguishable from a current one.

## 4. The engines

### 4.1 `clamavScanner` — primary, shipped in v1

`EnsureEnabled`/`EnsureDisabled` are no-ops; there is nothing on the bucket to
configure. `Scan` fetches the object, streams it to `clamd`, and writes the
verdict as a `carlos-scan` object tag. `Verdict` reads it back. `Capacity` is
uncapped. `Provenance` returns the ClamAV engine and signature-database
version from clamd's `VERSION` command.

**The read path already exists in this codebase**, which is what makes this the
cheap option rather than the expensive one. `sizeProvisionedStore`
(`economicspass.go:990`) already lists a tenant's provisioned bucket directly
with `objstore.S3ClientFor` — region plus optional endpoint override, no IAM
involved — from a scheduled console pass. The sweep needs the same client with
`GetObject` added.

**Transport.** `clamd`'s INSTREAM protocol is unauthenticated, so it is not
exposed to a network. The console reaches clamd over a **unix socket** on the
same box (`CARLOS_CLAMD_SOCKET`, default `/run/clamav/clamd.ctl`). A TCP
option is deliberately not offered in v1: an unauthenticated scanning service
reachable over a network is a worse problem than the one being solved.
**(decision)**

**Size ceiling.** clamd's `StreamMaxLength` defaults to 25 MB and objects above
it cannot be streamed. Such objects record `VerdictSkipped` with the reason,
and `Sweep.Skipped` counts them — a skipped object is not a clean one and the
evidence must not blur them. The ceiling is configurable
(`CARLOS_CLAMD_MAX_BYTES`) and reported by `scan status`, because an auditor
told "12,000 clean" deserves to know 400 were too large to look at.

**Signature freshness.** `freshclam` keeps the database current and is the
operator's responsibility. §5 records the version per sweep so a stale
database is visible in the evidence rather than silently producing clean
results.

**Egress.** Every unscanned object is fetched once. Same-region reads are free
on AWS and on Hetzner; a cross-region deployment pays. `scan status` reports
bytes fetched per sweep.

### 4.2 `guarddutyScanner` — optional, AWS only

`EnsureEnabled` creates a Malware Protection plan with object tagging on;
`Verdict` reads `GuardDutyMalwareScanStatus`; `EnsureDisabled` deletes the
plan; `Capacity` reports against the 25-bucket cap.

**Three constraints, all of which the engine must surface rather than hide:**

- **The cap.** `scan grant` counts protected buckets first and refuses at the
  ceiling with the count and the quota named — "25 of 25 protected in
  eu-west-1; this is a non-adjustable AWS quota" — never a raw AWS error.
- **It scans new uploads only.** Objects already present when the plan is
  created are not scanned by it. `Scan` therefore calls
  `SendObjectMalwareScan`, the documented on-demand path. On-demand scans are
  excluded from the free tier, so the sweep pays per unknown object per pass;
  §7.1's budget bounds that.
- **Tagging must precede upload, and whether on-demand escapes that is
  UNVERIFIED.** AWS states: "You must enable this option before an object gets
  uploaded. If you enable tagging after an object gets uploaded … GuardDuty
  will not be able to add tags to the scanned object." Every object in an
  existing store predates the plan. **If on-demand scans of such objects are
  not tagged, `Verdict` never converges on any existing store and this engine
  needs an EventBridge consumer reading `statusReasons` instead of tags — a
  different architecture.** This must be measured against a real bucket before
  any GuardDuty implementation work starts. It is the first item in §11 and it
  is a gate, not a risk.

Priced per object evaluated plus per GB scanned ($0.09/GB in us-east-1 after
the 2025-02 reduction) plus tagging cost, on the deployment's account. Objects
over 100 GB are not scanned.

## 5. Evidence: a sidecar, not the store record

Two objects, two writers, no contention. **(decision — draft 2 put everything
in `store.json` and needed a page of CAS discipline to survive it.)**

**`store.json` gains a small `scanning` block, written only by the doors:**

```go
type ScanRequested struct {
	At time.Time `json:"at"`
	By string    `json:"by"` // the member
}

type ScanEnabled struct {
	Engine string    `json:"engine"` // "clamav" | "guardduty"
	At     time.Time `json:"at"`
	By     string    `json:"by"` // the operator
}

type ScanBlock struct {
	Requested *ScanRequested `json:"requested,omitempty"`
	Enabled   *ScanEnabled   `json:"enabled,omitempty"`
	// Enforce is the deny in force, nil when off. It holds the tag itself,
	// not a bool: Grant takes a Provisioner and has no Scanner to ask, so
	// the record must carry what the policy writer needs (§8).
	Enforce *DenyTag `json:"enforce,omitempty"`
}
```

**`apps/<acct>/<app>/scan.json` holds the rollups, written only by the sweep:**

```go
type ScanSidecar struct {
	Schema       int    `json:"schema"`
	App          string `json:"app"`
	Current      *Sweep `json:"current,omitempty"`       // in progress
	LastComplete *Sweep `json:"last_complete,omitempty"` // the audit answer
}

type Sweep struct {
	StartedAt time.Time `json:"started_at"`
	At        time.Time `json:"at"`
	Engine    string    `json:"engine"`
	Signature string    `json:"signature,omitempty"` // §3 Provenance
	Objects   int64     `json:"objects"`
	Scanned   int64     `json:"scanned"`
	Infected  int64     `json:"infected"`
	Skipped   int64     `json:"skipped"`
	Denied    int64     `json:"denied"`
	Failed    int64     `json:"failed"`
	Unscanned int64     `json:"unscanned"`
	Bytes     int64     `json:"bytes"`
	After     string    `json:"after,omitempty"` // resume key
}
```

**`Current` and `LastComplete` are separate, and this is the fix for draft 2's
worst bug.** There, one `*Sweep` served both and `After == ""` meant both
"complete" and "start fresh" — so the tick after a sweep finished overwrote the
completed counts with page-one partials, destroying the compliance artifact
every cycle. Now a sweep accumulates in `Current`; on its last page it moves to
`LastComplete` and `Current` clears. `scan status` reads `LastComplete` for the
audit line and mentions `Current` only as progress.

The separation also removes all of draft 2's CAS choreography. The sweep is
the only writer of `scan.json`, so a lost race means another sweep is running
and this one stands down — it does not merge blocks into a record three doors
are also writing. `Teardown` deletes the sidecar; the trash purge sweeps it.

**The PARSER LIST hazard, still live.** `objstore.go` records that
`release.PurgeApp` parses `grant` and `provisioned` with its own local struct
and refuses box-side auto-purge when either is present. Additive changes are
safe (`trash.go:213-216` ignores unknown keys), so `scanning` is fine, but
`grant` and `provisioned` must not move. §13 adds the subtest that asserts the
additive claim, which `TestPurgeGuardSeesOurRecord` does not currently cover.

## 6. Who turns it on

Three actors, mirroring the store's own shape. **(decision, accepted)**

- **The member requests** — `carlos store scan request`. Records the ask,
  spends nothing, and states what §2.1 says about plaintext and about the
  deployment reading their objects.
- **An operator grants** — `carlos store scan grant`. Calls the cloud account
  and starts a meter, so it sits behind `CARLOS_STORE_OPERATORS`, the same
  gate `apistore.go` applies to store grants for the same reason, checked
  **after** the member gate so a 403 never confirms which apps exist.

`CARLOS_STORE_SCANNER` unset means no engine is built at boot and the operator
doors 503 naming the variable. The **member's** request door still records —
following the store create door's deliberate precedent (`apistore.go:145-152`):
a member cannot see whether their deployment has a backend, and refusing them
teaches them nothing they can act on. `scan status` reports `engine: none`.

**Self-hosters** set `CARLOS_STORE_SCANNER=clamav` and run a clamd unit. That
is the whole opt-in: no AWS account, no cloud service, no per-GB meter.

## 7. The sweep

1. Read `store.json`. No `scanning.enabled` — return without touching the
   backend or the sidecar.
2. Read `scan.json`. Resume from `Current.After` when set, else start a fresh
   `Current` with zeroed counters.
3. List a page with `ListObjectsV2` using `StartAfter` — not a
   `ContinuationToken`, whose lifetime across processes is unspecified and, on
   Ceph, unmeasured. A key is a portable resume point.
4. For each key ask `Verdict`, count it, and call `Scan` when unknown.
5. Write the sidecar with `After` set to the last key of the page. On the final
   page, move `Current` to `LastComplete` and clear `Current`.

**Honest semantics.** A key added lexically before the resume point mid-sweep
is missed by that sweep and caught by the next. A key deleted after being
counted inflates `Objects` for that pass. Neither breaks a point-in-time
reconciliation, and §1's sentence is worded to survive both.

**Re-sweep interval.** A completed sweep does not immediately restart.
`CARLOS_STORE_SCAN_INTERVAL` (default 24h) is the floor, so `LastComplete`
stays stable long enough to be quoted.

### 7.1 The driver, and its budget

Its own goroutine on the `StartInfraPass` pattern (`infrapass.go:49`): run
once at boot, then hourly, ticking independently. **Not inside
`economicsPass`** — that pass runs census, statements and billing in one
goroutine and already worries about a slow step delaying the others.

Draft 2 claimed the scan pass could ride `storagePass`. That was wrong:
`storagePass` returns at `economicspass.go:138-140` once the day's object
exists, so it iterates once per UTC day, not hourly. The scan pass iterates
provisioned-and-enabled stores itself.

**Budget.** One page of 1,000 keys per app per tick would take 42 days for a
million-object bucket, which would make T in §1 a six-week window.
`CARLOS_STORE_SCAN_BUDGET` bounds work per app per tick by time (default 60s),
not by pages, so a fast store completes in one tick and a slow one still
progresses. `scan status` reports the projected completion when a sweep spans
more than one tick, because an audit answer six weeks stale should say so.

**Mutual exclusion.** The `scan sweep` verb and the ticker are two drivers of
one sidecar. The verb advances the sweep synchronously for one budget and
returns; the ticker skips any app whose `Current.At` is newer than the tick
started. A sweep is never run concurrently with itself.

### 7.2 Retry guard

If the sidecar write loses a CAS race, re-read and continue **only if**
`Current` still exists and its `After` matches the value this page started
from. Otherwise stand down: another driver is ahead.

The guard exists for a specific failure draft 2 would have shipped. A
conditional write against a key `Teardown` has just deleted is classified as
`ErrCASConflict` (`release/store.go:521-534`); a blind re-read returns nothing,
and a blind retry writes create-only — resurrecting a sidecar for an app that
no longer exists. A sidecar write for a torn-down app must fail, not retry.

### 7.3 Teardown disables first

`Teardown` (`walk.go:390-496`) empties the bucket, deletes it, deletes the
user, unsets config, then deletes the record. Nothing today disables a scanner,
so a GuardDuty plan and its managed EventBridge rule would outlive the bucket,
counting against the §2 cap, with the record naming them gone.

`Teardown` takes a `Scanner`, calls `EnsureDisabled` before `DeleteBucket`, and
deletes the sidecar. A nil scanner with an enabled record **refuses**, as a nil
provisioner already does (`walk.go:417`). The destroy door's pre-check
(`appsettings.go:828-833`) tests only `StoreProvisioner` today and needs the
matching scanner check, or the refusal surfaces as a generic "Could not
destroy" flash. Both destroy callers (`appsettings.go:845`,
`ownership.go:417`) update with the signature.

### 7.4 Engine drift

`scanning.enabled.engine` is stamped at grant and the deployment's engine can
change under it. Both cases refuse rather than guess:

- **Record names another engine.** The sweep refuses for that app. Verdicts in
  the bucket were written under a tag key the current engine does not read, and
  silently recounting them as unscanned would destroy the coverage history. An
  operator revokes and re-grants deliberately.
- **Engine is `guardduty` and `Deployment.Endpoint != ""`.** GuardDuty cannot
  protect a non-S3 bucket. Refused at boot, where it is one loud failure rather
  than a per-app mystery.

## 8. Enforcement

`ScanBlock.Enforce` — nil by default — adds a Deny statement to the app's
inline policy: deny `s3:GetObject` where `s3:ExistingObjectTag/<Key>` equals
`<Value>`. It stores the `DenyTag` itself rather than a bool because `Grant`
takes a `Provisioner` and has no `Scanner` to ask; the record carries what the
policy writer needs, and engine drift becomes visible in the record instead of
being silently recomputed.

**How the policy actually gets rewritten — the bug draft 1 and 2 both had.**
`PutUserPolicy` is reachable only through `EnsureUser` (`aws.go:302`), called
from exactly one line (`walk.go:184`), and `Grant` returns early before it for
any healthy store (`walk.go:169-177`). `Rotate` never writes a policy. So a
flag flip would have been permanently inert.

**This repo has already fixed this exact bug once, and the fix is the
precedent to follow.** `internal/mail/walk.go:654-670` (marked "C2 — review
follow-up") moved `EnsureUser` to run **unconditionally, before the idempotence
short-circuit**, with a comment explaining that the short-circuit had left the
policy naming only the first domain forever. The same move here:

- `EnsureUser` gains `deny *DenyTag` and stays the single policy writer.
- `Grant` calls it **before** the short-circuit, passing the record's current
  `Enforce`. The short-circuit continues to gate only the expensive mint and
  deliver, which is what it was for.
- `scan enforce on|off` writes the record and re-runs the grant walk. One
  convergence path, no second policy writer.
- **A nil scanner with `Enforce` set refuses the repair** rather than
  rewriting the policy without the deny. Dropping enforcement silently is the
  failure this section exists to prevent.

`MemProvisioner` mirrors the signature and gains policy state, which it lacks
today (`MemUser` is ARN plus keys), so §13's policy tests have something to
assert against.

**Anti-forgery.** AWS's documented tag-based access control uses a bucket
policy denying reads unless the tag says clean, plus a statement stopping a
caller retagging its own object. This design's identity-policy deny is a
weaker variant in a way a compliance reader must not be allowed to miss:
**AWS's blocks unscanned objects; this one blocks only known-infected ones.**
That is the right trade under §1's ruling, and it must be stated, not implied.
It is safe only because the app user has no `s3:PutObjectTagging`
(`aws.go:130`) and therefore cannot mark its own object clean — so
**`s3:PutObjectTagging` must never be added to the Allow statement.** §9 adds
`s3:GetObjectTagging` and nothing else.

## 9. Surface

| command | actor | effect |
|---|---|---|
| `carlos store scan request` | member | records the ask; states §2.1 |
| `carlos store scan status` | member | the §1 line, plus engine and signature |
| `carlos store scan grant` | operator | enables the engine on the bucket |
| `carlos store scan revoke` | operator | disables it; clears `Enforce` |
| `carlos store scan sweep` | operator | advances a sweep by one budget |
| `carlos store scan enforce on\|off` | operator | flips the §8 Deny |

`request`/`grant` mirrors `create`/`grant` on the store itself, so the actor is
readable from the verb. API mode only, like the rest of `store.go`.

`store status` gains the scan line. `docs/site/cli.md` gains the six verbs
under `### carlos store` (line 393) — the docsite gate reads only the dispatch
switch (`cliscan.go:22`), so this is a house-rule obligation, not one CI
catches.

## 10. The infra half (`tito/carlos-infrastructure`)

- **clamd.** A systemd unit per console box with `freshclam` on a timer, a
  unix socket the console can reach, and `StreamMaxLength` matched to
  `CARLOS_CLAMD_MAX_BYTES`. This is the primary path and the only one a
  self-hoster needs.
- **Console S3 permissions.** `GetObject` and `PutObjectTagging` on
  `arn:aws:s3:::<BucketPrefix>*`. It already lists those buckets
  (`sizeProvisionedStore`); scanning adds read and tag.
- **GuardDuty, only if used.** A scanning role GuardDuty assumes (EventBridge
  managed rule, `GetObject`, `PutObjectTagging`, KMS where encrypted), passed
  at plan creation, so the console needs `iam:PassRole` on it plus
  `guardduty:SendObjectMalwareScan`. Scope the role to
  `arn:aws:s3:::<BucketPrefix>*` so it needs no edit per app.

## 11. Gates and risks

**Gate — measure before building the GuardDuty engine.** Whether
`SendObjectMalwareScan` tags an object uploaded before tagging was enabled
(§4.2). If it does not, that engine needs an EventBridge consumer instead of
tags. This blocks GuardDuty work only; ClamAV is unaffected.

**Risks to verify during implementation:**

- **Hetzner object tagging.** `s3compat`'s quirks table exists because Ceph RGW
  already differed from S3 once in a way that broke every conditional write.
  Measure `PutObjectTagging`/`GetObjectTagging` before relying on them; the
  fallback is per-object verdicts in the sidecar keyed by object key and etag.
- **Verdict mapping.** Map every GuardDuty status — including `ACCESS_DENIED`
  and `UNSUPPORTED` — onto §3's set before writing the counters, and decide
  whether `Scan` is re-issued for `failed` and `unknown` on every pass, since
  on-demand calls are billed each time.
- **clamd throughput.** One connection per object with a 25 MB ceiling sets the
  real budget in §7.1. Measure before promising a completion window.

## 12. Out of scope

- Scanning the deployment's control-plane bucket, release artifacts, or
  instance replicas. App stores only.
- Quarantine as movement. Verdicts are tags; nothing is copied aside or
  deleted. Deleting a member's data on a scanner's say-so is a policy decision
  nobody has made.
- Scan-on-upload latency guarantees.
- Notifying members of an infected object. Visible in `scan status`; a push
  path can come later.

## 13. Testing

- **`Scanner` contract test** over `MemScanner` and each real engine:
  enable twice, disable twice, scan twice, verdict on an absent object. Note
  `contract_test.go` today is `TestDeliveredContractMinio`, a delivered-
  credential wire test — there is no `Provisioner` idempotence contract to sit
  beside, so this is a new file, not an addition to an existing pattern.
- **Sweep resumption** reaches the same rollup without double-counting; a
  fresh sweep resets counters.
- **`LastComplete` survives** the tick after completion — draft 2's bug,
  asserted.
- **Retry guard** stands down rather than resurrecting a sidecar for a
  torn-down app.
- **Purge guard, additive.** A record carrying `scanning` still makes
  `release.PurgeApp` refuse on `grant`/`provisioned` and ignore the new key.
- **Policy round-trip.** `EnsureUser` with `deny == nil` produces today's exact
  two-statement document byte for byte; with a `DenyTag`, three statements and
  no `PutObjectTagging`.
- **Enforcement converges.** Flipping `Enforce` on a healthy provisioned store
  changes the live policy — the regression drafts 1 and 2 would have shipped —
  and a nil scanner with `Enforce` set refuses.
- **Teardown disables first**, deletes the sidecar, and refuses on a nil
  scanner with scanning enabled.
- **Gate order and inert deployment.** Operator doors 503 with
  `CARLOS_STORE_SCANNER` unset; the member request door still records.
- **Skipped is not clean.** An object over the ceiling counts in `Skipped` and
  `scan status` shows it separately.
