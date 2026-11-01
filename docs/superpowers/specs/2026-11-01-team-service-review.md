# Team service independent review

Implementation-agent review record, 2026-11-01.

Integration audit: Sonnet, actual model `claude-sonnet-5-5`.
Architecture reviewer: Fable, actual model `claude-fable-5-1`, high effort.
Both ran through the unmodified Claude CLI with read-only source tools.
No reviewer could edit files, run shell commands or contact live services.
The requested Claude account was selected per process; the default login was
not changed. Credentials and account identifiers are not part of this record.

## Round 1

Fable accepted the local fake-provider prototype with plan corrections and
identified blockers for live access. It found no need to replace the overall
architecture. Disposition against the revised spec and plan:

| Finding | Resolution |
|---|---|
| Publication credentials and replay | Dedicated repo-limited agent identity; broker enforces refs/operations. Upstream scope gaps block live publication. Markers are positive evidence only; ambiguous outcomes wait. Payload rewrites need concurrency protection. |
| Shared-machine confinement | Select unprivileged bubblewrap with private namespaces and scoped Unix broker socket; prove isolation before live use. Terminate the whole PID namespace/cgroup, including setsid children. |
| Cross-account conversation history | Scope conversation events at write time; inherited source scopes govern summaries and retrieval. First live pilot is single-account. |
| Provider session state | Isolated attempt-specific harness state; retention includes caches, transcripts and provider resume IDs. |
| Subscription accounting mismatch | First live adapters use bounded metered API requests. Subscription CLI support is deferred until its actual enforceable bounds are specified. |
| Restore and revocation | Console owns grants/revocations. Every startup pauses admission; external markers detect uncertainty, online reconciliation precedes resume, console restore rotates authority epoch. |
| Slow fixture sequence | Execute M0, M1 and fixture-M5 first. Live integrations/UI are later gates. |
| Person-only doors | Reuse empty role sets and the existing `closedDoors` test. The review's claim that coverage forbids every empty set was disproved by `svcroutes_test.go:193-213`. No new role vocabulary is needed. |
| Mutable reproduction | Freeze the reproduction by hash outside the implementation workspace and verify that exact artifact. |
| Renewal after expiry | Refuse renewal; require a new claim/fence. |
| Reservation ceilings and stranded usage | Reserve the maximum admitted request; conservative audited settlement for irreconcilable usage. |
| Shared build caches | Preserve machine defaults. Validate read-only caches and attempt-local overlays; no trusted worker-writable cross-job cache. |
| Console runtime dependency | Explicit online authority checks; outages pause admission, not app serving. |
| Real data and retention | Require a live manifest classifying repository/conversation data and covering every retained copy. |
| Forge scope | Amadan is the first live integration; GitHub adapter deferred. Design-repo GitHub PR is a separate existing workflow. |
| Operational responsibility | Live manifest names approver, credential/quarantine operator and runner-machine owner. |

The coordinating review also added a publication check for remote CI:
branch publication must not run untrusted code with production credentials
or deploy hooks. Trusted check definitions and their hashes are evidence.

## Round 2

Fable returned **ACCEPT** for the design and plan for M0, M1 and the fixture
workflow in M5, and for the later gated milestones. Its exact verdict begins:

> **Verdict: ACCEPT** the design and plan for the bounded local prototype
> (M0, M1, M5 fixture workflow) and as the contract for the later gated
> milestones. No remaining finding blocks local coding.

It withdrew the closed-door coverage finding after reading the equality test.
It left transaction/type precision notes for implementation; these are now
also explicit in the spec and plan:

- Online authority check followed by a transaction over stored fence,
  revision, grant version, state and reservation. Admission expires after
  five seconds; record the bounded concurrent-revocation window.
- Claim and cancellation update the same step row; cancellation prevents a
  subsequent claim from reviving the job.
- A new claim has a new attempt and workspace. Only accepted, hash-verified
  checkpoints may cross attempts.
- Reserve a per-call generated-token maximum of 4,000, including reasoning.
- Settle late usage against an open reservation after cancellation or expiry,
  without changing the terminal job outcome or double-charging receipts.
- Outbox publication uses the same replay-safety and authority path as other
  broker actions.
- Observed revocation cancels the attempt; renewals also recheck authority.
- Skips, missing tests, compile errors and zero test matches are invalid
  reproduction evidence.
- The 60-second lease is a deliberate pilot tradeoff; later tuning preserves
  fencing. Handler person/membership checks and route-test wildcard/count
  updates remain explicit M3 work.

No live pilot or production operation is authorized by either review. The
review accepts an implementation contract, not an unbuilt system's security
or operational readiness.
