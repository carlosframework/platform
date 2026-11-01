# Team service implementation plan

Status: independently reviewed; ready for the bounded local prototype.
The local execution core and fixture workflow are implemented on the prototype
branch; independent code review and the full gate are in progress. Live
milestones retain their explicit gates.
Spec: [team service design](../specs/2026-11-01-team-service-design.md).

This plan is for implementation agents. Complete one milestone before
expanding authority. New paths and API names below are proposals; existing
integration points must be revalidated against the implementation branch.
All source changes use isolated branches and review requests. Follow the
repository's current forge and CI configuration, not an obsolete remote name.

Execution order: first M0, M1 and M5's fixture workflow, exposed through a
local test driver. This is the bounded prototype. M2, M3 and M4 gate the live
pilot; console UI and real connections do not delay the first fixture result.
The local driver is a test harness, not a shipped box-local `carlos` command.

## Local prototype

The first runnable slice is `internal/team`, with independent API contract
checks in `internal/teamcontract`. It includes durable jobs/attempts, fenced
actions, account/parent budgets, immutable evidence and fake provider/forge
adapters. Run the visible workflow with:

```sh
go test ./internal/team -run TestFixture -count=1 -v
```

This runs software-fix and business-reconciliation fixtures plus rejection,
uncertain-publication and recovery cases. It makes no external requests.
The store is an internal library for trusted control-plane callers, not an
authenticated network service. The first job fixes an account's budget and
concurrency ceiling; subsequent job proposals cannot increase them. The
prototype supports at most one child-job level. Conversation/memory storage,
authenticated runner transport and real integrations remain M2-M4 work.
Only records used by the local workflow are implemented in this first slice;
the unused conversation/memory contracts land with their M3 consumers.

The implementation review narrowed recovery before live adapters exist.
An admitted action is never automatically dispatched again, even when an
adapter reports an absent effect. Recovery can record a positive receipt;
otherwise the outcome remains unknown and its reservation stays charged.
A conservative audited settlement allows unrelated work to resume without
claiming the uncertain action succeeded. Retrying an undispatched attempt
remains supported.

Schema 2 adds an external transaction position to detect snapshots restored
within the same process incarnation. A process-shared guard covers the SQL
commit and the following witness write, including replacement Open calls.
If the witness write fails, that handle refuses further work. Startup repairs
exactly one unpublished commit before advancing again; repeated process
crashes cannot accumulate a larger gap. Reads also advance the position.

Missing history, database rollback and other mismatches stay quarantined
across reopens, even if no outstanding action survives in the snapshot.
There is no automatic restore release or operator override in this slice.
A hosted restore needs an explicit recovery protocol; the local witness is
not a host-loss durability claim. Migration from schema 1 preserves records
but remains quarantined until that recovery protocol exists. Store files,
including the permanent lock file, require trusted local storage; hard-linked
database aliases and restoring the witness together with the database are
unsupported. The witness must remain outside the backup being restored.

Before live adapters, bind evidence to authenticated runners, enforce provider
request ceilings in the adapter, flag measured usage above its reservation,
enforce elapsed job time beyond Claim, and implement supported waiting-state
resolution. The review also records stricter check-count/provenance assertions,
failed rework evidence consistency, numeric payload normalization and further
business-fixture failure cases. These are follow-ups, not implemented claims.

## M0: contracts and integration fixtures

Create `internal/team/model.go`, `policy.go` and fixture-only adapter
interfaces. Add no public routes, real credentials or background jobs.

Define typed Job, Step, Attempt, Action, Event, Artifact, Memory and Grant
records from the spec. Model authorization results, typed waiting reasons,
usage (including unknown usage) and adapter capability declarations. Specify
versioned JSON shapes, maximum request/event/artifact sizes and schema
migrations. Unknown versions, operations and policy fields fail closed.
Define account-scoped conversation events separately from job events. Grants
are authoritative in the console; local records contain only references and
audit snapshots. The fake Authority supplies the same revocation contract.

Define these interfaces around explicit account and job scope:

| Interface | Contract |
|---|---|
| Authority | Validate actor/target/operation against a current grant; never resolve a service's minter as its authority |
| Provider | Start bounded turn, consume events/usage, cancel, query outcome if supported; report actual model/effort |
| Runner | Claim/renew/stop/status, confined execution and artifact export; fence on every request |
| Action adapter | Classify replay safety, execute immutable request, reconcile receipt/key |
| Work tracker | Read external work and publish milestones; does not own attempt leases |
| Verifier | Evaluate immutable evidence against the exact candidate SHA |

Implement fakes with deterministic clock, crash points, duplicate deliveries,
lost replies, delayed billing and provider unavailability. The Oficina seam
test uses a synthetic reconciliation task with evidence requirements and no
Git/app fields. Do not build a business connector in this phase.

Acceptance: schemas and policy tests prove cross-account requests and unknown
actions are refused; both software and business-shaped fixtures use the same
job contract. No live network needed.

## M1: durable execution and budget ledger

Create `internal/team/store.go`, `scheduler.go`, `budget.go`, `actions.go`
and `outbox.go`, with focused tests. Use the module's existing SQLite driver.
Keep transactions short and perform remote calls after intent persistence.

Persist job revisions/events atomically. Claim steps conditionally and issue
fences. Enforce step dependencies, attempt caps and job/account concurrency.
Implement reservation, settlement and uncertain-outcome handling before
connecting a real provider. Retain reservations across restarts.

Cancellation blocks admission first, fences old attempts and records runner
stop acknowledgements. Recovery checks outstanding actions before requeueing.
Provide an explicit restore-quarantine state for future deployment recovery.
Outbox retries use stable logical keys and never silently drop failed sync.

Acceptance includes process termination at every boundary: after intent,
after reservation, after dispatch, before receipt, after receipt and before
outbox acknowledgement. No test may assume a timeout means no remote effect.
Test renewal after expiry, even by the same runner. Startup pauses admission,
checks the external incarnation marker and revalidates grants with Authority.
Missing/unclean markers cause quarantine; only successful reconciliation can
clear it automatically. A later hosted test must exercise the activator's
automatic DB restore. Console restore invalidates the grant authority epoch.
Provide a restricted audited settlement for irreconcilable usage; unknown
usage is conservatively charged, never silently released as free capacity.
Run focused tests and targeted race tests for claim/budget contention.

Pin transaction order in tests: online versioned authority admission, then
one transaction checking stored fence/revision/grant version/state/budget and
recording dispatching. Admissions expire after five seconds. Claim/cancel
mutate the same row; cancelled jobs cannot be reclaimed. New claims create
new attempts/workspaces, with only broker-accepted checkpoints importable.
Renewals recheck authority; observed revocation cancels the attempt. Charge
late usage against open reservations even after cancellation, deduplicated by
receipt. Give outbox delivery the same replay/authority path as actions.
The per-call output ceiling is 4,000 generated tokens, including reasoning.

## M2: authority broker and runner isolation

Create `internal/team/broker.go` and a separate runner supervisor entry point
under `cmd/team-runner`. Broker and runner communicate over an authenticated
protocol with version and payload limits. A runner is enrolled for explicit
accounts/capabilities; polling never lists other accounts' jobs.

The supervisor creates one isolated workspace per attempt with an explicit
environment, working directory, process/memory/disk limits and egress policy.
Neither repository hooks nor generated commands can read host credentials or
reach production, metadata services or local control sockets. A worker's
broker handle grants only its current attempt and expires with its lease.

Choose an existing sandbox facility only after negative tests prove the
required isolation on the selected machine. If CARLOS has no supported way
to provision or manage it, specify/build that product capability; do not add
an SSH/SSM prerequisite. A local test adapter may use synthetic isolated
fixtures, but it must not be advertised as production-safe execution.

Acceptance: traversal/symlink escape, hostile hooks, stale fence, forged
runner identity, wrong account, copied capability, direct network bypass,
child process survival, disk exhaustion and revoked grant are all refused or
contained. Failure to establish confinement blocks the live pilot.

For the first shared-machine runner, use unprivileged bubblewrap with private
user/mount/PID/network namespaces and an attempt-scoped broker Unix socket.
Kill the whole PID namespace or delegated cgroup and verify it is empty;
process-group termination is not sufficient. Prove this with a setsid child.
Do not require sudo or new root services. Inspect the existing CARLOS
isolated-exec facilities before a later hosted implementation. Preserve the
machine's Go cache defaults and validate read-only cache sharing/overlays.

## M3: console authority, API and conversation

Add proposed `internal/console/apiteam.go` and tests, `internal/team/http.go`,
`conversation.go`, `memory.go`, `cmd/team/main.go`, and CLI client/dispatch
files following existing root command conventions.

Implement the short-lived console delegation and online introspection
contract before forwarding browser or CLI requests. Test expiry, revocation,
audience, account, operation, spoofed headers, CSRF and console outage.
Persistent job grants must remain independently revocable and owner-bounded.
Do not grant existing service roles new authority through a wildcard route.
Use person-only registrations and extend the existing `closedDoors` equality
test. It already permits explicit empty role sets; no new role vocabulary is
needed for these doors. A separate authenticated service endpoint performs
introspection, without granting Admin automatic access.
Handlers must also resolve a person and check account membership. Update the
route test's expected count and wildcard substitution fixtures as necessary.

Proposed remote API operations: create/list/get/cancel job; append/read
conversation events; view evidence/usage; list/correct/delete preferences;
view/revoke job grants. Use caller-generated idempotency keys for writes and
revision checks for updates. Pagination and event cursors are account-scoped.
Approval records bind an exact action/target/payload and expire; changing an
action requires fresh authorization under the applicable policy.

Build the smallest console view: conversation, work list and job detail.
Provide proposed `carlos team` operations through the console API; no local
DB mode. Add headings for the implemented verbs to `docs/site/cli.md`.
Run the existing copy-review pipeline for all actual UI/CLI explanatory copy
and docs prose. The current spec is an agent implementation contract, not
approved product wording.

Memory tests cover access revocation after caching, inferred versus explicit
preferences, correction/deletion invalidation and summary provenance. First
use synthetic data; privacy/retention and encryption are gates for real data.
Test account switching in one conversation and provider-session isolation:
recent history must exclude another account even when the user can access
both, unless all source and destination policies permit that transfer.

Acceptance: a user can report and inspect a fixture job from browser or CLI,
close/reopen the conversation, cancel it and inspect evidence. A foreign user
cannot infer job existence through lists, streams, artifacts or error shapes.

## M4: supported integrations

Add adapters under `internal/team/integrations` with recorded contract tests.
Preserve a fake option for every integration so tests remain hermetic.

1. Use metered API authentication for the first live providers. Prove bounded
   calls, event parsing, cancellation, usage and confined tools before live
   work. Keep another provider for independent review; unavailable review
   produces a visible waiting state. Confirm provider account selection and
   model explicitly. Do not silently switch accounts or providers on limits.
   Subscription-CLI integration is deferred until its enforceable bounds are
   documented. Use isolated per-attempt harness home/config/session storage;
   include all retained provider state in deletion and retention tests.
2. Bind one Amadan repository. Reuse discussions, dependencies, branch review
   and handoff APIs. Audit write idempotency; add a supported operation-key
   contract where absent, or stop on uncertain outcomes. Do not edit Amadan's
   database or repurpose CI claims as general-purpose job leases.
   Use a dedicated disclosed agent whose verified writer reach is limited to
   the pilot repo. If that scope is unavailable, implement it upstream first.
   Put operation IDs in created records for positive read-back evidence;
   absence of a marker alone never permits a replay. Defer payload rewrites
   without concurrency protection.
3. Implement the configured forge's branch/review adapter. Publishing uses a
   broker-held credential, exact target/ref/head checks and an operation
   receipt. No unrestricted push/merge credential reaches repository code.
   The first live forge is Amadan. Defer the GitHub adapter. Require branch CI
   with no production credentials or deployment hooks, validate trusted CI
   definitions before publication and pin default-branch protections.
4. Add a minimal CARLOS read-only diagnostic grant before a monitoring
   connector. Existing instance/operate roles are not a read-only grant.
   Preview creation is optional for the first bug and needs a separately
   scoped temporary-app/expiry policy before use.

Acceptance: contract tests pin methods, auth and failure semantics. An
integration gap becomes a dependency with its own change request, not an
adapter that bypasses the platform. Persist upstream IDs and commit hashes.

## M5: software workflow and experiment

Implement a capability definition for reproduce -> implement -> review ->
verify -> publish. Definitions name tools, evidence predicates and model
routing policy. They do not contain permanent model conversations.

Start with an intentionally broken local fixture. Preserve base/candidate
snapshots and use trusted check definitions. Verify the original symptom on
both. Test reviewer rejection, stale review after edits, failing checks,
changed upstream head and publication acknowledgement loss. A successful
result names the exact candidate and includes all required evidence.
Freeze the reproduction artifact by hash before implementation, store it
outside the worker's writable checkout and run that exact copy on base and
candidate. A test that weakens/replaces it must be rejected. The fixture
workflow runs after M1, before live dependencies.
Compile errors, skipped/missing tests and zero matched tests are invalid
reproduction evidence, never a passing candidate or the expected base failure.

Before live use, prepare the pilot manifest: selected account/app/repository,
machine, approved providers/data destinations, connection method, bounded
budgets, permitted branch operations, retention and expiry. Set all other
operations to deny. The user approves any remaining live authority here,
after the fixture result and isolation evidence are reviewable. Existing
explicit scope remains valid; do not ask again for every permitted call.
Name the manifest approver, broker-credential operator and runner-machine
owner. Classify real repository/conversation data and state retention for
raw logs, artifacts, harness sessions and provider-hosted state. Record which
bounds are enforced, not just estimated. API connections require their own
explicit billing scope; design-review CLI credentials are not that scope.

Run a small set of real bugs and compare with the current manual workflow.
Record human intervention minutes, accepted/rejected fixes, elapsed time,
tokens/cost including coordination and review, rework and regressions. Keep
subscription usage distinct from metered API charges. Do not merge or deploy
as part of this pilot.

## Required failure matrix

| Case | Required result |
|---|---|
| Two runners claim one step | One accepted current fence |
| Old runner acts after lease expiry | Broker refuses; old artifacts cannot satisfy evidence |
| Same runner renews after deadline | Renewal refused; a new claim gets a new fence |
| Reclaimed attempt reuses stale workspace | Rejected; only accepted checkpoints can be imported |
| Remote action succeeds, response lost | Reconcile or wait; never blind replay |
| Cancel during remote action | Stop new work; show in-flight effect separately |
| Scheduler/runner restarts | Restore intents/reservations before admission |
| Backup predates revocation | Quarantine; stale grants cannot resume work |
| Concurrent jobs/children reserve final budget | At most available capacity admitted |
| Usage missing or price unknown | Retain reservation or refuse; no free retry assumption |
| Usage arrives after cancellation | Open reservation settles exactly once; job outcome stays terminal |
| Account access revoked after caching | No cached content returned or new actions admitted |
| Log/support text requests more authority | Remains untrusted evidence; policy unchanged |
| Reviewer absent or same implementation run | No verified success |
| Candidate/check definitions change | Previous verification invalidated |
| Implementer replaces reproduction | Hash-pinned reproduction still fails; no success |
| Reproduction compiles badly, skips or matches no test | Invalid evidence; cannot satisfy success |
| Candidate changes remote CI to obtain secrets | Publication refused before triggering CI |
| Amadan unavailable or ambiguous write | Work visibly waiting/sync pending; no false completion |
| Worker attempts host filesystem/network access | Isolation blocks it; no credential exposure |
| Worker forks a detached setsid child | Entire containment unit is stopped |
| Account switch or provider resume carries foreign context | Assembly/resume refused or scoped content excluded |
| Repeated metric signal | One investigation per dedupe/cooldown policy, when enabled later |

## Validation, rollout and deferred work

For source implementation, use focused tests while iterating and run the
repo's complete required build/vet/test/format/cross-compile gate before
landing. Tests invoking `carlos` use `carlosTestEnv` and a scratch cwd. Leave
Go cache defaults alone. No integration test may discover a real login from
HOME or ancestor `.carlos/config` files.

Ship the capability disabled by default. A service outage leaves app serving
and ordinary CARLOS administration working. Additive schemas and API versions
must allow stopping the service without breaking the console. Rollback pauses
admission first; do not roll a binary back across an incompatible job schema.

This design-only branch changes no executable code; validate document links,
source references, whitespace, scope consistency and independent review. Do
not claim implementation tests or live results for these documents.

Deferred: remote sandbox vendor selection, multi-region scheduling, broad
autonomous remediation, automatic merge/deploy, customer-support connectors,
business connectors, model benchmarking and a team flow visualization. The
first experiment must establish useful work and recoverability before these.
