# Review brief: instance usage design, round 2 of 3

Repo carlos/platform, branch `design-instance-usage`, commit 61916be97a90bd8c3dd73a23bfed3bbf1c957776.
Under review: `docs/superpowers/specs/2026-11-29-instance-usage-design.md`.
Authorities: AGENTS.md; the merged code it names (internal/edge/usagemeter.go, internal/host/usage_loop.go, internal/usage/edge.go, internal/console/economicspass.go, planmeasure.go, usageattrib.go, routedecls.go, internal/svcrole, internal/provision/hostsused.go, internal/console/hostsused.go). The request is discussion 1519; the consumer is Patrix's plans v1 design (patrix/patrix branch plans-v1, docs/superpowers/specs/2026-11-29-plans-v1-design.md §6.3), which is context, not an authority.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- The consumer's requirement: bytes and requests attributed at count time to a never-reused instance identity and to the UTC hour the exchange completed, kept through delayed and retried flushes; unattributable bytes reported separately and never charged; a read-only role that can do nothing else.
- Dates proposed for review: dev 2026-12-09, flagship and patrix-home 2026-12-14, the consumer enforcing from January 2027; production steps need Paul's go.

## What to check

1. Identity: does the hostname history (hosts-used) really make rt.Host a never-reused identity for every instance kind that serves traffic, including restores, custom domains and far-edge cache deliveries; what is unattributed.
2. Hours and flushes: exactly-once per hour through retries, crashes and late flushes; the batch id and conditional writes; buckets older than 24 hours.
3. Compatibility: the new file family; the existing day files, the economics pass and readers unchanged; older binaries.
4. The route: scoping to one app, the role (outside Admin's union, owner-minted, app-bound), limits, 503 on unreadable files, complete_through and complete.
5. Census, stopping rules 5 and 6, and the switch.

## Round 2

Earlier round: round 1, docs/superpowers/reviews/CODEX-FINDINGS-instance-usage-spec-R1.md; the spec's §16 maps each finding to its fault family and fix. First give one line per round-1 P1 and P2: resolved, partly, or not. Carry unresolved ones forward, then new findings, especially in the completeness invariant (sealing on the box, the clean-exit record, reading seals before counts, which boxes may have served a date), the @from activation record and the route's refusal of earlier months, the `partial=1` exception, the memo key, the meter's explicit instance host, the shard sizes against the cache limits, and the new prefix outside economics discovery. Name the fault family of each finding; if the completeness family produces findings again, say so.

## Severity

- **P1**: unsafe, would not work. **P2**: wrong or missing, fixed without another round. **P3**: polish, follow-up list.

A P1 states its failure scenario and evidence (file:line).

## Output

Findings ranked P1, P2, P3, each with section, problem, evidence, failure scenario, fix and fault family. End with READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
