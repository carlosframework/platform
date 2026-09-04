# Getting scanning onto real infrastructure

**Status:** draft 2 — closes a Fable review of draft 1, which found three
blockers and nineteen findings in total. Sequencing, not tasks.
**Covers:** the branch stack from where it stands to a scanner running against
real objects, twice.
**Plans it sequences:** `2026-09-01-object-storage-virus-scanning.md` (the
sweep, 14 tasks, all landed), `2026-09-01-carloku-scanning-rollout.md` (the
operational sequence), `2026-09-02-scan-on-demand.md` (17 tasks, 10 landed).

This is not a third implementation plan. It answers one question — *what is the
shortest honest path to something we can deploy and test* — and the answer
changes the order of work already planned.

**Draft 1's central argument was wrong and is gone.** It claimed three facts
could only be learned by deploying, and made that the reason to deploy the
sweep first. Two of the three have since been answered without deploying
anything, by a test that now runs on every push; the third never needed a
deployment either. What survives is a better reason, and one draft 1 did not
have at all.

---

## The state, stated correctly

Draft 1 measured against a **stale local `main`**. Corrected:

| | |
|---|---|
| `origin/main` | `6a59497` (#386, path-based routing) |
| local `main` | `97eb53f` — **24 commits behind** |
| `worktree-store-scan-on-demand` | **50 commits above `origin/main`** |
| `worktree-store-virus-scanning` | 25 of those; a strict ancestor |
| the sweep branch's pushed tip | `37d955d` — **local tip `e7236b7` is not pushed** |

The sweep layer is complete: 14 tasks, inert until three separate things are
true. The on-demand layer has tasks 11–17 outstanding.

### CI is green now, and was red for a week

`TestStoreVerbDispatchAndRefusals` asserted the `carlos store` usage block;
`scan` was added at `df947ec` and the assertion was not. Fixed at `3e0c990`;
`amadan ci status carlos/platform` passes.

It went unread because of a note — repeated into a second plan's global
constraints — saying *five root-package tests fail on this machine for an
environmental reason*. True, and exactly the camouflage a real failure needs.

The diagnosis is worse than the note. Locally the test binary **exits after 0.2
seconds** — a `log.Fatal` on the same root cause takes the process down, against
147 seconds in CI — so most of that package has never been run here at all. One
cause: `walkConfig` climbs from cwd to `/`, passes through `/home/paulca`, and
adopts the developer's own global config as an authoritative *project* pin. Any
checkout under a home directory gets it. Filed as **discussion #17**.

**A known-failing package cannot be a known-failing package.** The count was
what got read instead of the names.

---

## What has already been answered, without deploying anything

Draft 1 named three facts and scheduled them for a deployment. Here is where
they actually stand.

### The version question: answered, and pinned forever

`ScanObject.Version()` is `etag@RFC3339-lastmodified`. The sweep binds its tag
to the **listing's** version (`RunSweep` → `o.Version()`; it never calls
`HeadObject`, by design — the listing carries size, ETag and last-modified). The
status door does the opposite: `Status` heads the object to find its own
version, then compares the tag against it character for character.

So a gateway reporting those differently would put the two paths into a rescan
loop — not, as draft 1 claimed, invalidate every downstream seam. **The version
travels as an opaque string**; the queue, result object, status door and
callback body compare it and never parse it. The blast radius is one or two
functions, and draft 1's "the seam count that has to be revisited is every one
of them" was a sentence that sounded like a dependency analysis and was not one.

It is now a subtest of `TestDeliveredContractMinio`, which CI runs against a
real S3 server on every push (`.amadan/ci.d/30-minio-contract`). **They agree.**
Answered once by hand would have been worth less than answered on every push.

### The tagging question: answered, and it was a real hole

This one did not survive contact with a real server, and it is the reason draft
1 exists at all.

The anti-forgery property is that the console can write the `carlos-scan` tag
and the app cannot. `storePolicyJSON` said so in capitals; AGENTS.md carries it
as a standing rule; a purpose-built helper enforced it. **All true, and none of
it sufficient** — because there are two ways to tag an object, and leaving
`s3:PutObjectTagging` out of the Allow closes only the explicit call. The
`x-amz-tagging` header on `PutObject` names no action at all, so no search for
an action name could ever have found it.

Against MinIO, given the app policy verbatim, the pre-tagged upload **succeeded**.
An app could have marked its own malware clean, and the sweep — finding a
version-matching clean tag — would never have scanned it.

The obvious fix does not work: an explicit `Deny` on `s3:PutObjectTagging` left
the upload route wide open. Only denying `s3:PutObject` conditioned on
`s3:RequestObjectTagKeys` closed it. Fixed at `6fba2b3`, verified with the
policy the code generates against a live server, written up as **discussion
#18**.

Tito's app buckets are real AWS (`NewAWSProvisioner` builds IAM with no endpoint
override, deliberately — "IAM has no S3-compatible twin"), and AWS documents the
header as requiring `s3:PutObjectTagging`, so Tito was probably never exposed.
Self-hosters are in scope by decision, and the property has to hold on the
gateway rather than on the paperwork.

### The clamd question: never needed a deployment either

Resident-signature memory and the reload spike are properties of the ClamAV
database, measurable on any box with `clamav-daemon` installed. **Throughput** —
seconds per object at 1 KB, 1 MB and `MAX_BYTES` through INSTREAM — is the only
genuinely box-specific number, and it is the one that matters, because spec §1's
"well under a second" is scan-on-demand's entire premise and is currently a
guess. Draft 1 asked for `systemd-cgtop` and did not ask for throughput at all.

---

## The decision: split the stack, deploy twice

Still split. **On different reasons.**

### 1. A 50-commit branch carrying two features is not a reviewable diff

`origin/main` has moved 24 commits. AGENTS.md's stated purpose for the gate is
that the PR is "the one place the branch's diff is read as a single piece" — 50
commits spanning a sweep and an on-demand queue is not that, and every task
added makes it less so.

### 2. Tito's half has a lead time we do not control

`tito/carlos-infrastructure` **#6** — clamd unit, freshclam timer, cgroup limits,
the console's S3 permissions — is filed, detailed and **unanswered**. Nothing
past rollout step 2 moves without it. Starting that clock now overlaps someone
else's work with tasks 11–17 rather than queueing behind them.

### 3. The sweep is what ships the policy fix

New, and the strongest of the three. `6fba2b3` closes a hole in the app policy
that every store carries. It is on the on-demand branch; the sweep is what will
be deployed first and what writes those policies. **The fix must be cherry-picked
onto the sweep branch** (Phase 1), or the first deployment ships the sweep with
the pre-`6fba2b3` policy — the exact configuration a self-hosted gateway would
let an app forge against.

### What the split actually costs

Not "one rebase now versus the same rebase later" — both are conflict-free
today; that sentence was rhetoric. The real cost is **the migration seam**, and
draft 1 did not mention it. See Phase 4.

---

## Phase 0 — green, and honest about what red means

- [x] Fix the `carlos store` usage assertion (`3e0c990`).
- [x] CI green: `carlos/platform @ 6f166b3` passed — first pass on either scan
  branch in a week.
- [x] Diagnose the local failures properly; **discussion #17**.
- [ ] **Reconcile AGENTS.md with the actual topology.** AGENTS.md says PRs live
  on GitHub `origin`, land with `gh pr merge`, then push `main` to an `amadan`
  remote. This repo has **one** remote, `origin = https://amadan.net/carlos/platform`;
  there is no GitHub, no `amadan` remote, and `gh` cannot see it. Landing is
  `amadan branch describe` + `amadan branch merge`, gated by `amadan ci status`.
  Phase 1 cannot follow a document that describes a different repository.
- [ ] Zero known-failing tests, and a line in AGENTS.md that a known-failing
  test is a defect in its own right. This is the bullet that pays for the
  others.

## Phase 0.5 — the checks that never needed a deployment

**Runs now, in parallel with everything.** Draft 1 had these inside Phase 2,
which delayed them behind another team.

- [x] Head/List version agreement — a contract subtest, on every push.
- [x] The app cannot tag its own object, **by either route** — same test.
- [ ] `x-amz-tagging` against **real AWS**, once, to confirm the documented
  behaviour matches the deployment Tito actually has.
- [ ] The `enforce` Deny actually denies: an app-credential `GET` of an object
  tagged infected. Rollout step 6 exercises `enforce on`/`off` under engine
  removal and never once reads an infected object. If this fails the repair is
  a `storePolicyJSON` change — a rewrite of every existing store's policy on the
  next re-walk, which is itself a rollout event and must precede any member
  grant.
- [ ] clamd resident memory and reload spike, on any box with the package.

**How the app's credential is obtained** — draft 1 asked for these tests and
never said. Delivered credentials are sealed to the box's key (`writeEnv`), so
an operator cannot read them out of the bucket. Either run as an exec tenant we
own, from inside its own process, or mint a second key for
`carlos-store-<acct>-<app>` in IAM. Both are legitimate platform work; pick one
before writing the step.

## Phase 1 — land the sweep half

**Half a day. Order matters and draft 1 had it wrong.**

- [ ] **Push the sweep branch's local tip.** `e7236b7` is not on the hub;
  `37d955d` is. Any CI read before this tests the wrong commit.
- [ ] **Cherry-pick `3e0c990`** (the usage assertion) and **`6fba2b3`** (the
  anti-forgery policy fix) onto `worktree-store-virus-scanning`. The second is
  not optional — see decision reason 3.
- [ ] **Rebase the sweep branch onto `origin/main`.** Draft 1 rebased only the
  on-demand branch, *after* the merge, which would have landed code CI never ran
  against #386. Trial merges are conflict-free today, so this is cheap — but it
  is not free, and it was missing.
- [ ] Post-rebase, run the two places a textually clean merge can still be
  semantically short: `internal/docsite` (the heading gate) and
  `TestEveryClosedDoorRefusesAServiceCredential` (`closedDoors`). Both #385/#386
  and the scan branches touch `docs/site/cli.md` and
  `internal/console/authcli.go`.
- [ ] `amadan branch describe` — the description is the PR body, and carries
  what fourteen tasks and four review rounds decided, written for someone who
  has read none of it.
- [ ] Green on **that branch's pushed tip**, then merge.
- [ ] Rebase `worktree-store-scan-on-demand` onto the new `main`.

## Phase 2 — deploy the sweep to Tito, and test it

Executes `2026-09-01-carloku-scanning-rollout.md` steps 1–7 against **Tito
only**, with the rollout plan's **original** step 4 and Rollback section.

**Draft 1's "Amendment A" is deleted.** It said step 4 becomes
`CARLOS_CLAMD_ADDR` + `carlos system antivirus enable`, with `disable` as a
no-restart rollback. **None of that exists on the sweep branch** — the record,
the `system` verb, `apisystem.go`, the TCP dial and `CARLOS_CLAMD_ADDR` are all
on-demand commits. For this deployment, wiring is `CARLOS_STORE_SCANNER=clamav`
plus `CARLOS_CLAMD_SOCKET`, and rollback is unset-and-restart. Describing a
binary you are not deploying is how a rollback gets attempted with a verb that
is not there.

**Step 5a**, reduced to what genuinely needs this deployment:

- [ ] **clamd throughput** on the real box: seconds per object at 1 KB, 1 MB and
  `MAX_BYTES` through INSTREAM. This sets the per-app budget and task 12's
  per-tick drain cap. Draft 1 claimed `systemd-cgtop` would set
  `CARLOS_CLAMD_MAX_BYTES`; it does not — memory sets `MemoryMax`, `MAX_BYTES`
  mirrors `StreamMaxLength`, and throughput sets the budgets. Nothing in draft
  1 measured throughput.
- [ ] **Enumeration cost per tick** against the real endpoint, on an app with
  many objects. Spec §11 lists it as a risk to verify and nothing did.
- [ ] **EICAR end to end**: uploaded, swept, tagged infected, `carlos store scan
  status` saying so. The first time clamd runs outside a fake.
- [ ] **Overwrite a tagged-clean object** and confirm the fresh count rises.

**Step 6 gains the rollback that does not roll back.** Teardown refuses when a
record has scanning enabled and the scanner is nil (`walk.go:465`), so after
unset-and-restart **no scanning-enabled app can be destroyed** until scanning is
re-enabled or revoked. The rollout plan's Rollback names only the enforce Deny.
Destroy an enabled app during rollback, observe the refusal, confirm `scan
revoke` clears it with no engine.

**Blocked on:** discussion #6 for step 2, plus a **second, unnamed ask of Tito** —
the console unit's env change and restart for step 4 are also
`tito/carlos-infrastructure` work, and #6 covers only clamd.

## Phase 3 — scan-on-demand, tasks 11–17

Sequence 11 → 12 → 13 → (14 → 15) → 16 → 17, with two changes:

- **Task 11 opens with the deferred refactor.** `queuePermitted` still returns
  `(rec, permitted bool, err error)`; the door and the drain must not be able to
  answer the consent chain differently. §5.1.1.
- **Task 12 delivers `QueueIndex.Depth()`**, deferred out of task 10.

Phase 2's throughput numbers land in task 12's budget.

## Phase 4 — deploy on-demand, migration seam first

**This is what splitting actually costs, and draft 1 omitted it.**

Deploying the sweep first means Tito runs on `CARLOS_STORE_SCANNER`. On-demand
then upgrades under the §4.2.1 migration, whose seed fires **only on the first
tick while the deprecated variable is still set**. Swap the variable in the same
restart as the binary and scanning stops silently — warned per tick, but stopped.
This code path has only ever run in tests. So:

- [ ] Deploy on-demand with `CARLOS_STORE_SCANNER` **still set**.
- [ ] Confirm `carlos system antivirus status` reports the record seeded by
  migration.
- [ ] *Then* swap to `CARLOS_CLAMD_ADDR`, and only then.

Followed by: mint a Service credential, enqueue one object, watch it drain,
receive one signed callback, verify the signature app-side. Then the failures
only a deployment shows — a callback to a dead app, a redirect, a queue flooded
past the per-tick limit, a `disable` with items in flight. Then Carloku, per
rollout step 8. Then the skills repo, held to task 17 so the `carlos store scan`
section is not shipped twice.

---

## Not in this plan

- **The services box and Gotenberg.** Agreed in principle, unspecced. clamd goes
  on the Tito console box under #6's limits; moving it later is a change of
  address, which the client already supports deliberately (`f889f20`).
- **`rastrillo/rastrillo` discussion #11** (not `carlos/platform` #11) is theirs;
  scanning does not wait on it.
- **Anything on Carloku before Tito.**

## What would change this plan now

Not the timestamps — that is settled and pinned. The live ones:

- **`x-amz-tagging` on real AWS behaving like MinIO.** Then `6fba2b3` is not
  belt-and-braces but the only thing standing between an app and a forged clean
  verdict, and Phase 1's cherry-pick becomes the gating item for the whole
  rollout rather than a tidy-up.
- **The `enforce` Deny not denying.** A `storePolicyJSON` change rewrites every
  existing store's policy on the next re-walk — a rollout event that must land
  before the first member grant, not after it.
- **clamd throughput far off "well under a second".** Scan-on-demand's premise
  is a callback that arrives while the user is still there. If a 1 MB object
  takes ten seconds, task 12's budget is not a tuning parameter, it is a
  redesign — and that is worth knowing before task 11, which is the one argument
  draft 1 was reaching for and made about the wrong fact.
