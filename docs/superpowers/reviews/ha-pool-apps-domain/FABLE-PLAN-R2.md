**Verdict: READY AFTER FIXES** — no P1, three P2s, seven P3s. I reviewed the plan at a1748948f against the code, ran no tests and wrote nothing.

The branch moved while I was reading: d7880d11f (the Task 1 implementation) landed at 15:34, on top of the commit under review. All evidence below is checked at a1748948f; that commit touches only `internal/hostenv` and new test files.

## Round-1 findings

| Finding | Status |
| --- | --- |
| Astra P1-1 pending nudge | resolved (Task 2b) |
| Astra P1-2 narrow DNS set | resolved (D2 rev 2, precondition, `TestStampHealthMemberSet`) |
| Astra P1-3 rollout pins | resolved (D6 steps 2 and 4) |
| Astra P1-4 secrets in evidence | resolved |
| Astra P1-5 sqid fixture | resolved |
| Astra P1-6 seed counts | resolved (`hostenv_test.go:88`, `:225` do use `len(SharedKeys)`) |
| Astra P1-7 selector signature | resolved, but see new P2-1 |
| Astra P2-1 event-driven costs | resolved |
| Astra P2-2 per-member TLS | resolved |
| Astra P2-3 delegation zone | resolved (dropped) |
| Astra P2-4 invalid table at every door | resolved |
| Fable P2-1 D2 precondition | resolved |
| Fable P2-2 seed scope and order | resolved for the forward order; rollback gap is new P2-2 |
| Fable P2-3 arm seam | resolved, but see new P2-1 |
| Fable P2-4 D4 pinned at the edge | resolved for a member edge; fixed-box side is a P3 |

## P2

**P2-1. Task 2: `domainsArm` drops the release-key error.**
- **Problem:** the written signature returns `(domains.Config, []string, bool)`. `domainsTickConfig` returns a third, advisory error that `domainsLoop` logs.
- **Evidence:** `internal/host/agent.go:4228`, `:4258-4262`, and the contract at `:3730-3736`.
- **Failure scenario:** on a fixed box with a mistyped `CARLOS_RELEASE_PUBKEY`, the loop logs "is not set" instead of the parse error, or the implementer departs from the signature the test pins.
- **Fix:** add the error as a fourth result and assert it in `TestDomainsArm` on both shapes.
- **Family:** fixed-box behaviour is unchanged.

**P2-2. D6 rollback: nothing restores the trimmed static parents.**
- **Problem:** the rollback is "delete the shared parameter, then replace members". After step 6 the regional `CARLOS_WILDCARD_DOMAINS` no longer holds any `<sqid>.<apps>` entry.
- **Evidence:** `parentsFor` derives account parents only with an apps domain (`internal/edge/wildcard.go:237`); `certFor` returns nil for an uncovered name (`:364-383`); members never issue (`internal/host/housekeeper.go:190`).
- **Failure scenario:** a rollback after the trim leaves members with no wildcard parent for any allowlisted account, the canary account included. That is the #1091 state, plus the one account that works today.
- **Fix:** make the first rollback step "restore the regional `CARLOS_WILDCARD_DOMAINS` to the SSM version recorded before step 6". Have the witness record that version.
- **Family:** rollout keeps every replacement bootable and serving.

**P2-3. D2 contradicts Task 2 on the member's own address.**
- **Problem:** D2 says the member never adds its own public address. `EdgeAddrs` is specified as every accepted file's `eip`, which includes the member's own file and every other member's.
- **Evidence:** `refreshHosts` keeps the own file (`internal/edge/homemap.go:659-692`, read back at `:791`, `:1114`); a member's `eip` is its own public IPv4 (`internal/host/awsaddr.go:94`).
- **Failure scenario:** the implementer picks one reading and `TestHomeMapEdgeAddrs` does not say which. The choice decides whether a name pointed at a member's ephemeral address stamps `pointing`.
- **Fix:** keep every file, which matches the fixed boxes' fold (`internal/edgesfile/fold.go:74-88`), and strike the sentence. Add an own-file case to the test. The stale exposure is bounded: a departed member's edges file is deleted by the departure flow (`internal/host/hadepartures_scan.go:762-774`), so the "known limit" applies to fixed boxes only; say so.
- **Family:** a member's DNS comparison set versus the set that serves the name.

## P3

- **Task 2b test:** the miss limiter is in the run loop, not in `nudgeMiss` (`internal/edge/homemapmiss.go:31`, `homemap.go:1561-1564`). With a counting change watch the "count stays 1" assertion is vacuous and the non-member control fails unless `homeMapMissEvery` is shortened. Counting sends on `m.miss` with no run loop is simpler.
- **`TestDomainsArm`:** assert `readIP` is not called when the apps domain is unset (the inert rule at `agent.go:4218-4226`). `fold` needs the store, so `openDeployStore` moves ahead of the arm; say so.
- **"Other switches" omits the edges-file publisher** (`internal/host/edgesfile.go:744`, `:815`, `:951`). With the apps domain, a member's custom aliases publish once stamped, and a route host outside the apps domain carries an explicit `dns_pointing: false` until its first stamp.
- **Task 2b limit:** after step 6, a new name under a derived parent that reaches a member waits for the 30 s home-map poll, not the 2 s early look. Put it in the runbook.
- **D6 step 3:** before the seed no member computes the D2 set. Say how the operator builds it: `public_ips` plus every `eip` under `control/edges/`.
- **Task 3:** the fixed-box side is not pinned. A fixed edge with no local route now sees N members' alias claims for a derived or custom name, and a lifetime mismatch answers `ha-unavailable` (`internal/edge/haingress.go:113-131`). The witness reaches it only if the NLB picks a fixed target.
- **Task 2b predicate:** the edge already knows a member through its admission's `GroupMember()` (`internal/edge/group_admission.go:20`). The env test differs from `groupReferenced` on a managed box (`internal/host/boxreference.go:38-43`). Pick one.

## Checked and holding

- **D1:** validation reaches `Assemble`, `AssembleGroup`, `Seed`, maintenance (`group_maintenance_prepare.go:60`) and agent start (`group_boot.go:150-155`). Nothing else reads `Optional` or `SharedKeys` in a way that changes.
- **D2 mechanics:** `hairpin.Load` re-verifies the boot identity on each read; the empty-set stand-down holds (`internal/domains/reconcile.go:713-721`); the early stamper caches only a non-empty set (`stampwatch.go:159-176`).
- **D3:** the publisher marks provisioned pool routes platform-class (`edgesfile.go:805`), the fold keeps the mark (`homemap.go:1152`), and `Hosts`/`deploymentHosts` feed `parentsFor`.
- **D4:** the derived name is free against non-alias routes only, both writes happen, and the local-serve branch matches on the primary's route (`haingress.go:133`).
- **D5:** I found no new timer or request-driven bucket read. The edge reads the apps domain in four places only (cookie scope, wildcard manager, pending page, steering probe); the alias pass lists the same claims with or without it (`internal/domains/aliases.go:742-743`); `Reconcile` stays behind a `never` housekeeper.
- **D6 forward order:** existing members keep their local host.env, so the seed alone breaks nothing.
