# Team service: delegated work for CARLOS and Oficina

Status: independently reviewed implementation contract; ready for the local
prototype. Live use remains gated by the implementation plan.
Date: 2026-11-01.
Companion: [implementation plan](../plans/2026-11-01-team-service.md).
Evidence: [integration audit](2026-11-01-team-service-integration-audit.md) and
[independent review](2026-11-01-team-service-review.md).

## Outcome and scope

Build an integrated CARLOS capability that carries a request from a main
conversation to a verified result. Run orchestration as a separate service.
CARLOS supplies software operations; Oficina can later supply business
operations using the same job, authority and evidence contracts.

The first experiment accepts one bug in an explicitly selected repository,
reproduces it, prepares a change, obtains independent review, runs the
repository's checks and opens a reviewable change request. It stops there.
Automatic merge, deployment, production infrastructure changes, customer
messages and financial actions are outside the experiment's grant.

The first deliverable is this spec and its reviewed implementation plan.
It does not authorize deploying the service or enrolling machines/accounts.
Implementation starts with fake providers and local fixtures. A live pilot
needs a concrete target repository, credential connection and finite budget.

Product decisions from the conversation:

- One main conversation; optional focused job conversations. Session and
  context-window management are internal work.
- Keep anthropomorphism low. Use coordinator, capability, job, run and
  evidence. No invented staff biographies, personalities or staged dialogue.
- Integrate with the existing console login and accounts. The service is
  independently deployable; the edge does not depend on its availability.
- Preferences are inspectable, sourced and correctable. Inferred taste does
  not grant authority.
- Use supported CARLOS API/CLI operations. Missing functionality is a product
  gap to implement, never permission to use AWS, a box shell or a local DB.
- Autonomous improvement is a later trigger for the same job workflow, with
  explicit policy and measured outcomes.

## Components and ownership

Implement the first service in the platform Go module as `cmd/team` with
domain code under `internal/team`. It has its own process and application
database. Existing `cmd/console` and the `carlos` CLI are clients. These are
proposed paths, not commands or packages that exist today.

```mermaid
flowchart LR
    UI[CARLOS console and CLI] --> C[Coordinator and context selection]
    O[Future Oficina client] --> C
    C --> J[Durable jobs and scheduler]
    J --> B[Policy and action broker]
    J --> R[Isolated runners]
    B --> P[Provider adapters]
    B --> A[Amadan and forge APIs]
    B --> K[CARLOS APIs]
    R --> B
```

The coordinator proposes structured jobs and tool requests. Ordinary code
validates them, admits work and enforces limits. A model cannot mint grants,
raise a budget, edit enforcement policy or declare its own review sufficient.

The team database is authoritative for execution state, reservations, action
receipts and job events. Amadan is authoritative for its discussions, tasks,
dependencies and reviews. Store links and publish selected execution events
through an outbox; do not make two writable copies of the same state.
An Amadan task status is not an execution lock or an authorization decision.

Each job belongs to exactly one CARLOS account. An explicit binding maps it
to a repository and any app. Never infer a mapping from matching names or
email addresses. Cross-account programmes consist of separately authorized
child jobs. Their summaries remain account-labelled and access-filtered.

One personal conversation can navigate several accounts. Retrieval checks
current access before returning any account content, including titles,
counts, citations, summaries and cached context. A turn must select its
account before model context is assembled. A cross-account overview merges
only separately authorized summaries; it does not silently send all private
contexts to every worker.

Conversation events carry their own ID, sequence, owner, account/personal
scope and source references. Generated content inherits its sources' scope;
an account-derived summary cannot become personal memory. Build a turn only
from personal and selected-account events. Multi-account events require all
source grants and destination permissions, or are omitted. Provider state
follows the same boundary. The live pilot uses one account only.

## Records and invariants

Use SQLite transactions in the service's application database, following the
platform's single-writer app contract. The pilot proves process-crash recovery;
it does not claim HA or host-loss recovery. Deployment durability and restore
procedures are a separate release gate.

| Record | Required fields and constraints |
|---|---|
| Job | ID, account, requester, target binding, outcome, evidence requirements, policy version, state, revision, budget ID, parent ID, created/updated timestamps |
| Step | Job ID, capability/version, dependencies, state, expected input/artifact hashes; dependency graph must be acyclic |
| Attempt | Step ID, attempt number, runner ID, fence generation, lease deadline, provider/model/effort, usage, terminal result; one active attempt per step |
| Action | Account/job/step, logical action key, immutable canonical arguments hash, fence, grant reference, reservation, state, external receipt |
| Event | Job-local increasing sequence, type, actor, payload reference, source timestamp; appended in the same transaction as state changes |
| Artifact | Account/job, content hash, media type, byte limit, provenance, visibility, storage reference; no credentials |
| Memory | Subject, account or personal scope, assertion, explicit/inferred status, source references, version, expiry/deletion state |
| Grant | Issuer, actor, account, app/repo targets, allowed operations, provider/data destinations, budget, expiry, revocation/version; separate from memory |
| Outbox | Unique action/event key, destination, delivery state, last error, external receipt |

Job states: `queued`, `running`, `waiting`, `verifying`, `succeeded`, `failed`,
`cancelled`. Waiting has a typed reason such as approval, provider limit,
budget, dependency, runner unavailable or uncertain external outcome.
Only the scheduler writes state transitions. Every transition checks the
expected revision and appends an event atomically. Terminal jobs are immutable;
additional work is a linked new job. Late usage updates the separate ledger
and audit stream without changing a terminal job's outcome.

Success requires the configured evidence predicate. For a software fix that
includes a failing reproduction on the base, a passing reproduction on the
candidate, required checks, independent review and the exact published head.
A model's narrative or a successful provider exit code cannot satisfy this.
Any changed candidate invalidates the previous checks and review.
Freeze the reproduction artifact by content hash before implementation.
Verification obtains that exact artifact from the trusted artifact store,
outside the implementation workspace. A candidate cannot replace or weaken
it; an authorized reproduction change restarts reproduction and review.
Compile errors, skips, missing targets and zero matched tests count as neither
the expected base failure nor a candidate pass. Run the frozen artifact under
trusted base-revision check definitions and record the actual test count.

## Leases, external actions and cancellation

A runner claims a step transactionally. The initial lease is 60 seconds and
renews every 15 seconds. A successful new claim increments a monotonically
increasing fence. Every accepted event, artifact registration and broker
action carries that fence. Stale runners cannot publish accepted results or
begin new external actions. A runner stops work when renewal fails; the
broker independently enforces the deadline.
Renewal after the deadline is refused even to the previous holder. A fresh
claim is required; artifacts made during the gap cannot inherit its new fence.
A fresh claim creates a new Attempt and fresh workspace. Only previously
accepted, hash-verified checkpoints may be imported through the broker; do
not re-register files left by the expired worker. Enforce one active attempt
with a partial unique index. The short lease may consume an attempt during a
scheduler stall; tuning it later must preserve the same fencing semantics.

Lease expiry does not prove a process stopped and does not undo an external
request. Record an action intent and reserve its budget before dispatch.
Retries keep the logical action key and canonical arguments, even when the
attempt changes. A different payload under the same key is a conflict.

Adapters must classify operations as read-only, externally idempotent,
reconcilable by receipt/key, or unsafe to replay. Reconcile a lost response
before dispatching again. If the external system cannot prove whether an
operation happened, set `waiting/uncertain_external_outcome`; do not guess.
This applies to discussions, comments, change requests and paid inference.
The design promises controlled retries, not exactly-once external delivery.

Cancel first revokes further admission and increments the fence, then asks
the runner supervisor to terminate the attempt's whole containment unit
(a delegated cgroup or private PID namespace, including detached children).
A process-group kill alone is insufficient because a child can call setsid.
Persist the stop
request and its acknowledgement. Report cancellation complete only once the
runner is confirmed stopped or isolated; report outstanding external effects
and reservations separately. Do not declare an already-dispatched action
reversed. A replacement attempt cannot conflict with an unresolved prior
action or a worker whose resource use has not been contained.
Claim and cancel update the same step row under the same revision guard.
Cancel clears its holder, increments its fence and sets a non-claimable state;
a concurrent claim cannot revive a cancelled job. Observed grant revocation
triggers this cancel path, and renewal rechecks authority before extension.

Scheduler startup reconciles attempts, actions and reservations before
admitting replacements. Restoring a database backup starts in quarantine:
no replay or autonomous writes until current grants and outstanding external
effects have been reconciled. A restored local grant must never revive
authority revoked outside that backup.
All starts begin with admission paused and require fresh console validation
of each continuing job grant. Keep a writer-incarnation/clean-shutdown marker
outside the replicated application DB. A missing/mismatched marker or unclean
shutdown enters recovery quarantine; ordinary crash recovery can clear it
after online authority and action reconciliation. Uncertain effects remain
waiting. The CARLOS activator can restore a missing DB automatically, so a
restore test must exercise that path, not just an explicit import command.
If the console authority store itself is restored, invalidate outstanding
grants by rotating its authority epoch before enabling team admission. This
restore procedure is a production release gate, not a claim of existing code.

## Identity and enforcement

The console remains the authority for CARLOS membership. The browser uses
the existing same-origin console session and CSRF protection. The console
proxies team requests after account checks; it does not give its cookie or
session signing key to the team service. CLI requests follow the same gates.
Preserve byte-identical scope refusals and the existing owner/fresh-auth order.

Add an opaque, short-lived delegation and introspection contract to the
console. Bind the delegation to the team-service audience, actor, account,
target and permitted operation; store only its hash. The team service uses a
separate transport identity to introspect it. Introspection checks expiry,
revocation and current membership, and refuses on dependency failure. Do not
trust an account/actor header supplied by the browser or a worker.

Persistent job grants are separately recorded by an authorized person. They
bind the finite job policy and are rechecked with current account membership
at each broker admission. A normal user can grant only a subset of their own
authority. Account-wide settings and standing autonomous policies require
the account owner. Existing service roles must not silently gain team access.
The new contract needs explicit console/API tests before a live integration.
The console is the authoritative store for job grants and revocations; the
team DB holds references and audit snapshots only. Every action admission
revalidates online. Console failure pauses action admission and does not
affect app serving. Team browser/CLI doors are person-only initially: register
an empty `svcrole.Set{}` and add them to `closedDoors` in `svcroutes_test.go`.
The existing coverage test already supports this exact closed-door list.
Runner and service-introspection endpoints use their own audience-scoped
transport identities; an existing Admin service role is not sufficient.
Registration is only part of the gate: each person-only handler resolves the
person and checks current account membership explicitly. Extend the existing
route test's expected count and wildcard fixtures for new patterns.

The broker holds connector credentials in protected storage outside worker
filesystems. Workers receive an attempt-scoped broker handle, never a human's
CLI credentials, provider login tokens, production environment or admin keys.
The broker checks account, target, operation, current grant, fence and budget
on every call, including calls suggested by retrieved text.

Current CARLOS `instance` and `operate` roles are too broad for unattended
read-only diagnostics. Add an explicitly read-only scope/role with a tested
door catalogue, or a narrowly scoped delegation facility. Do not solve this
by handing a worker an existing broad role and relying on its prompt.

The pilot's allowlist permits repository reads, isolated edits/tests and
broker-mediated publication to its selected review branch. It refuses main
pushes, merge, deploy, credential creation, infrastructure, billing and
customer communication. For remote changes, validate the repository, ref and
candidate hash at the broker; disable untrusted git hooks and credential
helpers in worker checkouts. No unrestricted shell with host network access.
The broker's admitted/dispatching transition is the action's cancellation
boundary. Recheck the current fence and online grant immediately before it;
after that point cancellation reports an in-flight effect. A replacement
cannot redispatch an unresolved logical action under a new key. Persist the
step's intended logical operation identity before asking for execution.
Order admission as follows: introspect Authority outside the DB transaction;
receive its current grant version/epoch and an admission valid for at most
five seconds; then transactionally compare the stored step fence, revision,
locally observed grant version, job state and reservation before writing
dispatching. Expired admissions require fresh introspection. Record the
authority version used. A revocation concurrent with this sequence has a
bounded race window; do not promise instant revocation. Renewals and the next
admission observe it, with at most one lease period of continued local work.

## Runners and provider connections

Start with one trusted runner supervisor on one of docs-t1/tito-studio. Both
are possible later placements, not automatically enrolled. A worktree is an
edit boundary; use a tested sandbox to confine code and command execution.
The supervisor controls process lifetime, filesystem mounts, network egress
and CPU/memory/process/disk quotas. Workers cannot reach host HOME, other
jobs, local daemon sockets, metadata services or the supervisor's credentials.
Bind any local service to loopback or the explicitly selected Tailscale IP.

For the shared-machine pilot, select unprivileged bubblewrap with private
user/mount/PID/network namespaces. Mount only an attempt-scoped broker Unix
socket for permitted external operations; an empty network namespace prevents
direct egress. Verify actual namespace and resource-containment support before
enrolment. Bubblewrap 0.11.0 is installed on docs-t1 and the unprivileged-userns
setting is enabled; this is availability evidence, not an isolation test.
No sudo or new root-managed units are part of this plan. Review CARLOS's
existing isolated-exec implementation (`instancefs`, instance-control and
instance unit templates) for later hosted runners; it is not automatically
available to an unprivileged worker on these machines.

Use default shared Go build caches where permitted by machine policy; do not
create caches in `/tmp`. Repository code must not gain write access to a
trusted cross-job cache: the runner needs a validated cache-sharing policy or
an isolated writable layer. Scratch goes to disk and is cleaned after each
attempt. Missing isolation is a refusal, not a fallback to an ordinary shell.
Keep the machine's default Go cache unchanged. Expose a prevalidated cache
read-only with an attempt-local writable overlay if needed; any module fetch
uses a separately permitted broker path. Never share worker-writable cache
content as trusted input to another job.

Provider adapters implement start, streamed events, usage, cancel and resume
capability discovery. Record the actual model and effort; never silently
substitute another provider or send data to an unapproved destination.
Use separate credentials for inference and deployment authority.

Use officially supported provider authentication. Claude's unmodified CLI can
use its own user-completed sign-in; a custom Claude API integration uses the
user's API/cloud-provider credentials. Never collect subscription session
tokens into the team database. Codex has documented app-server integration;
confirm the chosen authentication mode's eligibility during implementation.
An existing CLI login is not blanket permission to build a hosted credential
relay. Open-weight models implement the same adapter and data-access contract.

Select the first live adapter only after a capability probe verifies event
format, cancellation, isolated tool execution, usage and authentication. Keep
the provider harness outside the untrusted code sandbox. If tool calls cannot
be intercepted and confined, that adapter is ineligible for autonomous runs.
Remote runners use the same protocol; E2B and EC2 are deferred backend choices.

The first live pilot uses metered API adapters, with per-request input/output
limits, a currency cap and explicit provider connections. CLI subscription
adapters remain a later capability: a harness that cannot bound its internal
calls cannot claim enforcement of these token/currency ceilings. The native
CLI accounts used to review this design do not authorize live pilot billing.
Each harness has an isolated attempt-specific home/config/session directory;
no user HOME or shared resume history. Credential delivery uses a supported
connection mechanism outside worker reach. Harness transcripts, caches,
provider-hosted session IDs and resume state are included in retention and
deletion. Never resume a provider session into another job/account.

## Budgets and context

Reserve capacity before every provider request, tool action and child job.
In one transaction, check both parent-job and account limits against spent
plus reserved use. Settled child usage is charged once to the common ledger.
Lost responses retain their reservation until reconciled. Retries, review,
retrieval, summaries and coordinator turns are included, not hidden overhead.
Reserve the request's maximum allowed usage before dispatch, then settle down
to measured usage. Conversation turns use bounded conversation jobs charged
to the same account ledger even before a software job exists. A restricted,
audited operator settlement can close irreconcilable reservations using a
conservative charge; it never turns unknown use into zero-cost retries.
Accept settlement against an open reservation even after its attempt is
cancelled or expired. Deduplicate settlements by provider receipt so late
usage cannot disappear or be charged twice.

Initial pilot ceilings, to be explicitly configured before live work:
two concurrent attempts; depth one; two attempts per step; 24 provider calls;
45 minutes per job and 20 per attempt; 200,000 total input tokens and 40,000
total generated tokens, including reasoning; 32,000 input and 4,000 generated
tokens per call. Reserve those per-call ceilings at the configured prices.
API billing additionally requires a finite currency cap and versioned rate
table. These numbers are proposed ceilings, not authorization to spend.

An adapter must enforce a bounded request or be refused. Subscription usage
is recorded as calls/tokens/time and reported separately from metered cost;
do not invent a dollar value. If provider accounting cannot establish a hard
financial bound, label the estimate and restrict the live pilot accordingly.
Local cancellation cannot guarantee a provider stopped billing remotely.

Persist original conversation events, then build each turn from a bounded
recent window, relevant decision records and scoped retrieval. Summaries
retain source references and can be regenerated. Immutable decisions and
grants are never reconstructed from model summaries. A full context window
creates a new bounded model turn, not a new conversation the user must manage.

Explicit preferences may be reused within their scope. Inferred preferences
remain tentative until confirmed and cannot widen access. Corrections and
deletions invalidate derived summaries and retrieval caches; deletion also
covers replicas/backups according to a documented retention policy. Until
that policy and encryption are implemented, the fixture pilot uses synthetic
data only. Keep secrets and raw customer-support content out of broad memory.
The live manifest classifies repository code and conversation content and
sets retention for artifacts, raw logs, harness state and provider retention.
Encryption and this policy must be verified before real data is connected.

## Amadan, verification and UI

Keep execution claims in the scheduler. Amadan discussion claims are visible
work ownership and do not replace fenced worker leases. Publish milestones
through an outbox and show delivery failure. Account/repo bindings and current
access are checked before every read and publication. A remote dependency
closure can make work eligible; it cannot approve an action or enlarge scope.
Outbox delivery uses the same action classification, reservation and
reconcile-before-redeliver path as broker actions. A separate retry loop must
not bypass replay safety or authority checks.

Start with the configured forge's existing review mechanism. The platform
checkout currently uses Amadan as `origin`; the infrastructure design repo
uses GitHub. Do not hard-code GitHub for every job. A GitHub-backed target
produces a PR; an Amadan-backed target uses its branch/review API. Repository
rules and required CI apply to the exact candidate SHA. No merge in the pilot.
Select Amadan as the first live forge; defer the GitHub adapter. This design
and implementation live in carlos/platform on Amadan, per Paul's direction.
Use a dedicated disclosed agent with writer reach limited to the
pilot repo and no owner grant. Verify effective reach; if available grants
cannot achieve it, add the upstream scope contract before live publication.
Keep that credential in the broker, whose fixed allowlist refuses merge and
default/protected refs. Record default-branch protections in the manifest.

Include logical operation IDs in published records for reconciliation, but
do not treat a text marker or an eventually consistent list as proof of
absence. Retry a missing result only with an upstream idempotency contract or
definitive outcome evidence; otherwise wait. Payload-rewrite operations such
as claim/attach/task-set need concurrency protection before automated use;
omit them in the first pilot if unavailable. Read-only tracking and creation
of verified review artifacts are sufficient.

The reviewer receives the brief, base/candidate diff and test evidence in a
fresh context, with read-only tools and a different provider family where
available. It cannot approve its own implementation. Provider unavailability
puts the job in waiting; a fallback needs an existing policy grant.

Verification executes trusted base-revision check definitions as well as the
candidate's required checks; changing CI configuration must not weaken the
acceptance gate. Record which checks ran, against which commit, and preserve
their exit status and bounded logs. An independent test of the reported
symptom is required, not only tests written alongside the proposed fix.
Publishing can itself trigger CI with broader credentials. The pilot repo
must run branch checks without production/deployment secrets or privileged
untrusted-code access. Freeze trusted CI definitions and review any changes
to CI/hooks before publication; a safe local worker alone does not make
remote CI safe.

The console view contains the main conversation, work list, job evidence,
cost/usage and decisions requiring attention. Specialists are capabilities;
models and runner controls are optional detail. Existing `team.html` manages
account members and must not be repurposed accidentally. Names and UI copy
remain provisional and go through the normal copy-review workflow when built.
Every shipped CLI verb is API-backed and documented in `docs/site/cli.md`.

## Later autonomy and acceptance

Later triggers can consume platform metrics and support signals. Aggregate
and deduplicate them in ordinary code. A standing policy specifies signal,
account/app scope, observation window, cooldown, objective, protected metrics,
budget and allowed action class. Untrusted messages/logs are evidence, never
policy. Recommendations, prepared changes and executable remedies are distinct
permissions. Failed experiments stop; they do not recursively create work.

Support replies, refunds and account changes need their own connectors and
grants. No existing mail/alert credential becomes customer-support authority.
Measure results against a baseline and include regressions and recurrence.
Automatic rollout requires an independently verified recovery procedure for
that action; data changes are not assumed reversible.

Accept the first slice only when a fixture bug reaches a correctly scoped
review artifact, and the failure tests in the plan pass. Then measure a small
live batch against the current manual workflow: accepted fixes, human minutes,
elapsed time, total usage/cost, rework and unauthorized-action attempts.
Do not claim savings from a single successful demonstration.

Before live enrolment, name the account owner who approves the manifest, the
service operator who rotates broker connections and clears quarantine, and
the machine owner responsible for runner limits/cleanup. These are operational
responsibilities; a model cannot assign itself any of them. The ordinary
CARLOS CLI remains available if the team service is unavailable.

## Evidence inspected

Local source snapshots: platform `b5b0a53a0da1d9c8c936729fa5c0553e5363f987`;
Amadan `2cb256bb1f0df560fe39245649a76b88d806d155`. These are inspection points,
not claims about deployed versions. Revalidate integration contracts before
implementation against the chosen base.

- Platform: `internal/console/svcprincipal.go`, `authcli.go`,
  `svcscope_test.go`, `alertwatch.go`; `internal/svcrole/svcrole.go`.
- Amadan: `internal/hub/discuss_claim.go`, `discuss_block.go`,
  `discuss_attach.go`; CLI help for task, branch review and handoff contracts.
- Private journal: original platform design and service-principal plan.
  Historical specs explain intent; current source determines actual reach.
- Provider contracts:
  [https://code.claude.com/docs/en/legal-and-compliance](https://code.claude.com/docs/en/legal-and-compliance),
  [https://developers.openai.com/siwc/token-sharing-open-source/codex-app-server](https://developers.openai.com/siwc/token-sharing-open-source/codex-app-server).

The linked audit and review record distinguish verified source findings,
accepted design corrections and gates for later live implementation.
