**Verdict: READY AFTER FIXES.** No P1, two P2s (both runbook/D6 text), seven P3s. Reviewed at f3d0afaef by reading code; I ran no tests and wrote nothing.

The branch moved while I read: da1870e23 (Task 2) landed and Task 2b edits are uncommitted in the worktree. Neither is reviewed here.

## Round-2 findings

| Finding | Status |
| --- | --- |
| Astra P1-1 console DNS set vs member set | removed by the cut |
| Astra P1-2 stale or partial home-map evidence | removed by the cut |
| Astra P1-3 regional stores, bootstrap checksum, launches in flight | resolved (D6 steps 2-3) |
| Astra P1-4 rollback after the trim | resolved (no trim) |
| Astra P2-1 D5 event-driven bound | resolved (stamp paths gone; read-through recorded) |
| Astra P2-2 Task 2b coalescing | resolved (drains `m.miss` per request) |
| Astra P2-3 early-stamper cache | removed by the cut |
| Astra P2-4 `domainsArm` diagnostics | removed by the cut |
| Astra P2-5 agent-start baseline | resolved (d7880d11 uses a trailing dot) |
| Astra P2-6 peer claims in Task 3 | resolved |
| Astra P2-7 witness known body | resolved |
| Fable P2-1 `domainsArm` key error | removed by the cut |
| Fable P2-2 rollback restores static parents | resolved (no trim) |
| Fable P2-3 member's own address | removed by the cut |

## P2

**P2-1. D6 step 3 does not say how the parameter is written or checked first.**
- **Problem:** "Seed with the fixed boxes' value" is a hand write, because `host-env seed` needs a whole host.env (`internal/hostenv/cli.go:125-146`, `hostenv.go:591`). Nothing validates a hand write until a member boots.
- **Evidence:**
  - The member door refuses upper case and a trailing dot (`hostenv.go:387-412`, `group.go:147`).
  - Fixed boxes tolerate both (`internal/edge/cookiescope.go:70`, `wildcard.go:1019`), and `wildcard.go:1078-1086` records a real `oncarlos.com.` value.
  - The group read decrypts every value and fails whole on one error (`awsssm.go:148`). `Seed` writes SecureString under the deployment key (`awsssm.go:101-113`).
- **Failure scenario:** a fixed-box value with a trailing dot, or a parameter under the wrong KMS key, passes the read-back. The next replacement then fails at `host-env write` (`group-init.sh.tftpl:332`) and the group runs one member short.
- **Fix:** step 3 names the exact write (SecureString, the deployment configuration key, no overwrite) and checks the value against the D1 rule before the put. Step 4 says: if the first replacement does not come up, delete the parameter and stop.
- **Family:** rollout keeps every replacement bootable and serving.

**P2-2. Task 4 has no standing rules for after the rollout.**
- **Problem:** two cases outlive the rollout and the runbook draft covers neither.
- **Evidence:** a bootstrap older than this branch refuses the key (`group.go:112`), and the bootstrap binary is what assembles host.env at boot. A group reads only its own AWS region's store (`awsssm.go:49`).
- **Failure scenario:**
  - A group later pinned back to an older bootstrap fails every boot while the shared parameter exists.
  - A group added later in a new AWS region boots cleanly without the parameter, and #1091 returns for that region with no error.
- **Fix:** two runbook sentences. Delete the parameter in that region before pinning any group to an older bootstrap. Seed the shared parameter as part of adding a group in a new AWS region.
- **Family:** rollout keeps every replacement bootable and serving.

## P3

- **D5 steering row:** `CARLOS_STEERING_ZONE_ID` is on the group allowlist (`hostenv.go` `Optional`), and with the apps domain a member carrying it arms the probe and the apex parent (`steeringprobe.go:69-84`, `wildcard.go:1087-1089`). Only the dev witness checks it is unset; add it to the D6 step 2 inventory for flagship.
- **Task 2b test:** an upper-case host never reaches `pendingHost`. `unknownHost` does not lower-case and `underPlatformDomain` refuses it (`edge.go:3967-3973`, `pending.go:213`). Assert the plain unknown-host answer and an empty `m.miss` for that case.
- **"Other switches" wording:** the 30 s wait on a member applies from day one to every account with no static entry, not only "after a later trim". Say so in the runbook.
- **Seed behaviour change:** `host-env seed --from` a file carrying the apps domain used to refuse the whole seed and now writes the shared parameter (`hostenv.go:594`, `:613`). A seed for another region between the release and the gate skips step 2 for that region. One runbook sentence.
- **Task 1 diff:** the maintenance door has only positive cases (`appsdomain_maintenance_test.go`), though the plan asks for the refusal table at every door. The value-leak check (`": "+c.value`) is weak.
- **D6 step 2:** say how an operator confirms the bootstrap object "names the release" (which values are compared).
- **Task 2 and 2b run lines:** confirm `TestDomainsTickConfig` and `HomeMapRunLooks` match existing tests, since a `-run` pattern that matches nothing passes.

## Checked and holding

- **Task 1 (d7880d11):** validation is in `Assemble`, `AssembleGroup` and `Seed`. Maintenance and agent start reach it through `AssembleGroup` (`group_maintenance_prepare.go:60`, `group_boot.go:150-155`). No other reader of `Optional` or `SharedKeys` changes behaviour, and the key selects no authority.
- **Task 2:** returning before `readPublicIP` skips the stamps, the early stamper, the edge-set fold and `repairPlatformAliases`. That is today's member state, since the loop is off without the apps domain (`agent.go:4224`). The housekeeper is already `never` on a member (`housekeeper.go:190`). `watchUnstamped` nudges with no reader, as it does today.
- **Task 2b:** `pendingHost` is the only `nudgeMiss` caller. The admission is set before `setPlatformDomains` (`edge.go:5727-5733`), and `GroupMember()` exists on the real admission and on test fakes.
- **D3 and D4:** provisioned routes publish platform-class (`edgesfile.go:805`). `deploymentHosts` feeds `parentsFor`, which adds the name parent from `account_namespaces`. Derived rows are written `pointing` by the alias pass, so they publish without a stamp. `DeploymentRoutes` excludes alias entries, so two members deriving the same name do not evict each other.
- **D5:** the alias pass reads the same claims with or without the apps domain, plus registry reads only. I found no new timer or bucket request on a member.
- **D6 forward order:** running members never re-read SSM, so the seed alone changes nothing on them. The group read's limits (20 pages, 100 values) are not at risk from one more key.
