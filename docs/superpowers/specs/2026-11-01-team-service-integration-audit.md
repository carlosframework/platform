# Team service integration audit

Implementation-agent evidence, 2026-11-01. Sonnet (`claude-sonnet-5-5`)
performed a read-only source audit; the coordinating agent checked the
authority, claim and retry findings against the named source files.

Inspection snapshots: platform `b5b0a53a0da1d9c8c936729fa5c0553e5363f987`;
Amadan `2cb256bb1f0df560fe39245649a76b88d806d155`. These checkouts are not a
statement of what is deployed or the latest remote main. Revalidate before
building adapters. Historical design comments can lag current behaviour.

| Integration | Existing evidence | Consequence for implementation |
|---|---|---|
| CARLOS principal resolution | `internal/console/svcprincipal.go:CLIPrincipal`, `NewServicePrincipal` | Reuse fixed account/app binding; never borrow the minter's memberships. Existing service tokens use revocation, with no automatic expiry. |
| Route authority | `internal/console/authcli.go:registerCLIRoutes`, `internal/svcrole/svcrole.go` | Closed role catalogue and person-only routes already exist. Register new routes explicitly and test exact reach. |
| Diagnostics | `authcli.go` registrations for logs, errors and analytics | `instance` and `operate` can read these but also perform writes. A read-only autonomous connector needs narrower authority. |
| Fleet metrics | `internal/console/metricsview.go`, `apistatusinstances.go` | Existing metric loading is behind the console; do not grant bucket credentials or use box-local state. Confirm an authorized API shape for any new metric feed. |
| Control-plane release protection | `internal/console/controlplane.go:refuseServiceControlPlane` | Existing service credentials cannot promote/rollback protected apps. Team integration must preserve that restriction. |
| Rate limits | `authcli.go` service create/write/ship limiters | Request-rate limits are not durable job/token/cost budgets. Implement the execution ledger separately. |
| Amadan identity | `internal/hub/cliauth.go`, `agents_api.go` | Use disclosed agent identity and supported grants. Audited agent grants are namespace-wide; workers must not receive these credentials. |
| Work ownership | `internal/hub/discuss_claim.go` | Claim fields identify a holder and time, with no expiry, heartbeat or fence. Keep scheduler leases separate. |
| Dependencies | `internal/hub/discuss_block.go` | Existing dependency and cycle semantics can inform scheduling. Closure is not action authorization. |
| Tasks/reviews/handoffs | `internal/hub/discuss_api.go`, `discuss_assign.go`, `discuss_attach.go` | Reuse published workflow records. Review verdicts are informational; enforce independent verification in the service. |
| Create/reply retry | `internal/hub/discuss_api.go` create/reply/task handlers | No caller operation key found in audited hub paths. A local outbox key alone cannot prevent duplicate remote creates after a lost response. |

## Findings that require further verification

The audit did not inspect every CLI path, the repository-instance update
implementation, provider harness isolation, or all temporary-app features.
It cannot establish global absence from a keyword search.

- Preview/temporary-app support must be inventoried against the selected
  implementation base. The pilot can omit previews; do not file a duplicate
  feature solely because a route containing the word `preview` was absent.
- Hub claim/handoff updates use read-modify-write. The audit did not establish
  whether the repository instance performs additional concurrency checks.
  Regardless, these records are not fenced execution leases.
- An Amadan agent namespace token is broader than one repository job. The
  broker needs a fixed mapping, a narrow tool surface and a documented
  credential blast radius; stronger upstream scopes remain a product gap.
- An independently reported review verdict is not a guarantee of separation
  of duties or approval of the exact candidate commit.

## Audit recommendations not adopted

The audit suggested temporarily using an app-scoped `instance` credential
for diagnostics and namespace tokens for workers. Those credentials carry
more authority than the pilot requires. The spec instead requires broker
handles and a read-only diagnostic grant before live monitoring.

The audit also suggested local idempotency keys as a sufficient first step
for remote creates. They are necessary for intent tracking but insufficient
for replay safety. The spec requires upstream idempotency, reconciliation
that proves the outcome, or a waiting state for uncertain results.

Next dependency work is defined in the
[implementation plan](../plans/2026-11-01-team-service.md). No credentials were
minted, no production operations performed and no source code changed by this
audit.
