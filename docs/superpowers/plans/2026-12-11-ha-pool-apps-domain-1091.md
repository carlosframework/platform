# HA pool members carry the apps domain (#1091 option B) Implementation Plan (rev 4)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A born-HA app created by any account on `CONSOLE_HA_POOL_ACCOUNTS`, not only the canary account, serves over valid HTTPS from every pool member. Adding an account to the allowlist stops needing a per-account `CARLOS_WILDCARD_DOMAINS` edit and a member replace.

**Architecture:** Group members get `PLATFORM_APPS_DOMAIN` through the same parameter path as every other host.env value (`/carlos/<dep>/shared/PLATFORM_APPS_DOMAIN`, in every AWS region a group of the deployment runs in). With it, the wildcard manager derives `<sqid>.<apps>` and `<name>.<apps>` parents and loads their PEMs from the mirrored disk cache, as fixed boxes already do. The domains loop never arms on a member, so members keep today's behaviour there (no DNS stamps, no bucket fold). A member adds no bucket request on any timer.

**Tech Stack:** Go (`internal/hostenv`, `internal/host`, `internal/edge`, `internal/domains`), Markdown runbook.

**Discussion:** #1091 (option B chosen by 8a3d302 on 2026-11-15; Paul's go to plan, build, merge and run the dev witness on 2026-12-11). Scope cut on 2026-12-11: discussion #1893, 8a3d302's go.

## Review history

- Plan round 1 at 7553a46f: Astra NOT READY (7 P1, 4 P2), Fable READY AFTER FIXES (4 P2). All taken in rev 2 (`docs/superpowers/reviews/ha-pool-apps-domain/ASTRA-PLAN-R1.md`, `FABLE-PLAN-R1.md`).
- Plan round 2 at a1748948: Fable READY AFTER FIXES (3 P2, 7 P3); Astra NOT READY (4 P1, 7 P2) (`ASTRA-PLAN-R2.md`, `FABLE-PLAN-R2.md`). Stopping rule 2 triggered in two families with P1s in both rounds: "a member's DNS comparison set" (R1 P1-2, R2 P1-1, P1-2) and "rollout keeps every replacement bootable and serving" (R1 P1-3, R2 P1-3, P1-4). Reported on #1893. 8a3d302 chose the cut (within Paul's "make any tweaks, then proceed"):
  - **Cut:** member DNS stamping. Members never arm the domains loop (Task 2). Needs-care (a) is resolved by skipping; needs-care (b), custom domains on HA apps homed on members, stays unsupported as today and is a follow-up with the DNS-set write-up. This removes R2 Astra P1-1, P1-2, P2-1 (stamp-driven costs), P2-3, P2-4 and Fable P2-1, P2-3.
  - **Refused up front:** the rollout gate (D6): per account and AWS region, every group on the release before the seed; seed and read back in each region's Parameter Store. No trim of `CARLOS_WILDCARD_DOMAINS` in this rollout, so rollback is "delete the parameter" with nothing lost (R2 Astra P1-3, P1-4, Fable P2-2).
  - Taken as fixes: Astra P2-2 (Task 2b test drains `m.miss` per request), P2-5 (agent-start red uses an invalid value; done in d7880d11), P2-6 (Task 3 serving test with peer alias publications and a conflicting control), P2-7 (witness deploys a known body); Astra P3 and Fable P3s on Task 2b's predicate and Task 3's fixed-box side.
  - Round 3 is the last.
- Plan round 3 at f3d0afae: Fable READY AFTER FIXES (2 P2, 7 P3); Astra NOT READY (4 P1, 5 P2, 1 P3) (`ASTRA-PLAN-R3.md`, `FABLE-PLAN-R3.md`). Astra: "The P1s have distinct causes. Up-front refusal can address unsafe pin transitions and rollbacks that would withdraw serving names. The alias-cap case can use the existing sqid-only scope cut. The peer-conflict test needs a precise winning claim." Rev 4 applies exactly those, with no fourth plan round (stopping rule 1; reported to 8a3d302); the branch review checks the code:
  - Astra P1-1 (launch spans the pin change): D6 step 2 now starts only after the release reached every group through the group roll verb, which owns launch exclusion, and refuses otherwise.
  - Astra P1-2 (rollback withdraws a serving held-name URL): D6 rollback is refused while any HA app serves on a URL that depends on the parameter; fix forward.
  - Astra P1-3 (refusal depends on the elected publication): Task 3's serving tests pin the elected-loser and elected-winner outcomes separately.
  - Astra P1-4 (held name beyond the alias cap): D4 limits held-name support to materialized aliases; past the cap a held-name URL of an HA app may answer 503 on the holder. Known limit, follow-up list.
  - P2s taken: Task 1 boundary cases at every door (Astra P2-1, Fable P3); Task 2b host spellings (Astra P2-2, Fable P3); D5 peer reads and fingerprints (Astra P2-3); witness checks the wildcard leaf (Astra P2-4); steering zone in the inventory for every group (Astra P2-5, Fable P3); D6 step 3 names the write and stops on a failed first replacement (Fable P2-1); standing runbook rules (Fable P2-2). P3s: timings, seed `--from`, run lines.
- Branch review round 1 at cdfd8e73b: Astra NOT READY (1 P1: an empty apps domain wrote an empty SecureString and left the seed half-done; 2 P2, 1 P3; census APPROVE for the unit and all three envelopes), Fable READY (5 P3). Taken: Seed writes no parameter for an empty apps domain; a providerless member TLS test for an apps-domain parent; D5 names the local sweep timer; empty and numeric rows at agent start; a numeric top-level label is refused; a member's route rows stay unmarked for DNS (no stamper there; custom names on members are #1894); one call arms both pending fields; the vacuous no-apps-domain assertion is gone. Not taken: Fable P3-3 (two member predicates agree for any rendered host.env; the agent refuses group mode on a hand-edited value).
- Branch review round 2 at 0460b5241: Fable READY (3 P3); Astra READY AFTER FIXES (1 P2, 1 P3; census APPROVE for both units and all three envelopes) (`ASTRA-CODE-R2.md`, `FABLE-CODE-R2.md`). No P1: the review stops here. Taken: a TLS case with the apps domain and no static parent (Astra P2); test fixtures clear `CARLOS_DEMO_DOMAIN` (Astra P3); the "other switches" sentence on `dns_pointing` (Fable P3-1). Follow-ups on the branch: an empty value for any other shared or regional key still reaches SSM at seed, as on main (Fable P3-2); the production `armPendingFromEnv` call and `domainsLoop`'s use of its predicate are pinned through helpers only (Fable P3-3, Astra R1).

## What changed since the 11-15 audit (checked at 96a2192f)

1. `PLATFORM_APPS_DOMAIN` is still not in `hostenv.Optional` (`internal/hostenv/hostenv.go:81-127`). `AssembleGroup` refuses any key outside `Required`/`Optional` except `AWS_REGION` and `CARLOS_POOLS` (`internal/hostenv/group.go:112`). Every member boot assembles from SSM; maintenance (`internal/host/group_maintenance_prepare.go:59`) and agent start (`internal/host/group_boot.go:150-155`) re-check the local host.env.
2. Pool records become local routes on a member, `HA: true`, `Provisioned` (`internal/provision/reconcile.go:667`), so `currentHosts` (`internal/edge/edge.go:1877`) includes them. A member's parents come from `deploymentHosts` (`edge.go:1895`), so it derives every account's parent in the deployment, as fixed boxes do. Fixed boxes hold no pool routes; they route HA hosts through the HA ingress map and their alias pass derives HA aliases into `AliasIngress` (`internal/domains/aliases.go:1030`, `namespacealiases.go:182`).
3. The domains loop arms on any box with the apps domain (`internal/host/agent.go:4224`). Its edge set is `edgesfile.EdgeIPs` (`agent.go:4249`), a bucket fold every pass. Members never run it today.
4. `/etc/carlos/group-ingress.json` `public_ips` (the region NLB's addresses) is root-written at boot from the SSM ingress key and bound to the boot identity (`infra/modules/region-host/group-init.sh.tftpl:268-285`), read with `hairpin.Load` (`internal/hairpin/snapshot.go:51`), already read by the agent (`agent.go:4140`, `awsaddr.go:77`). A member publishes its own public IPv4 as its edges-file `eip` (`awsaddr.go:77-95`), not the NLB's.
5. The interim per-account step was never written into any doc (grep across this repo, `platform-infrastructure`, `carloku-infrastructure`). It lives only in SSM (flagship US `CARLOS_WILDCARD_DOMAINS` v2) and on #1091.

## Decisions

**D1. The apps domain is a shared value, validated at every door.** `PLATFORM_APPS_DOMAIN` joins `Optional` and `SharedKeys`. `Assemble`, `AssembleGroup` and `Seed` refuse a value that is not empty and not a lower-case dotted host name of two or more labels (each 1-63 of `[a-z0-9-]`, no leading or trailing hyphen, total at most 253, no trailing dot), `ErrValue` naming the variable only. A trailing dot is refused, not trimmed (`wildcard.go:1078-1086` is why). It selects no box authority; members never issue (`housekeeper.go:190`).

**D2 (rev 3). Members never arm the domains loop.** `domainsLoop` returns before any IMDS or store call on a group member (`groupReferenced`, `internal/host/boxreference.go:38`), with one log line. That is today's behaviour: today a member has no apps domain, so the loop is off. So a member never stamps DNS or TLS health on its rows, never runs the bucket fold, and never runs the early stamper. Needs-care (a): skipped, as the 11-15 scope allowed ("or members skip the stamp for pool hosts"); HA app rows on members stay unstamped, exactly as today. Needs-care (b): a custom domain on an HA app homed on a member gets no member stamp, so the member does not publish it as pointing; that is today's state too, and the follow-up carries the design problem (which address set a member may judge against without a bucket read). Fixed boxes are unchanged.

**D3. The issuer derives member-only parents, pinned by tests.** Two rounds confirmed the path (publisher marks provisioned routes platform-class `edgesfile.go:805`; `homemap.go:1152`; `edge.go:1905`). Task 3 pins it.

**D4. Account-subdomain rows on members.** With the apps domain a member's alias pass writes `<app>.<name>.<apps>` rows for its local HA routes (written `pointing` by the pass itself, `namespacealiases.go:160-178`; no stamp involved), and fills `AliasIngress` for the same names. Every member holding the route publishes the derived alias. Task 3 pins at the edge that the name serves like its `<sqid>` host, with peer publications present, and how an elected conflicting publication refuses. Limit (Astra R3 P1-4): held-name URLs of HA apps are served only while the holder has materialized the alias row. The local derivation stops at the box's shared derived-name cap (`aliases.go:48`, `namespacealiases.go:155`) while the ingress projection continues (`:215`), so past the cap a holder answers the held-name URL 503 (`haingress.go:177`) while the `<sqid>` URL serves. No member is near the cap; it goes on the follow-up list, not into this plan.

**D5 (rev 3). Bucket requests per member.**

Timers (per 5-minute tick, idle deployment): **no new bucket timer.** One local one (branch review R1, Astra P2): a member with no static parents had no wildcard manager; with the apps domain it gets one, and its `w.run` schedules the local-cache sweep (`wildcard.go:1020`), which reads the on-disk cache only. A member already serving a static parent reuses its existing timer.

| Reader | Before | After | Why |
| --- | --- | --- | --- |
| Domains loop | not armed | not armed | Task 2 |
| Wildcard manager | static parents (none on most members: no manager) | more parents; a local sweep timer where there was no manager, 0 bucket | on-disk cache (`wildcard.go:406`) |
| Cert mirror | polls `control/certs/` | unchanged | copies every PEM already; parents bound only issuer backfill (`certsync.go:561`, `:707`) |
| Cert warm | stands down | unchanged | before any read on a non-issuer (`certwarm.go:482`) |
| Steering probe | off | off | needs `CARLOS_STEERING_ZONE_ID`; checked unset in the witness |
| Alias pass | runs | same reads | names derive from claims it already lists (`aliases.go:743`) |

Request-driven: the pending page's early home-map look (`pending.go:214`, `homemapmiss.go:64`) stays limited on a member to names under a static parent (Task 2b), so a stranger's unknown `x.<apps>` adds none. A newly materialized exact alias is eligible for the cert mirror's bounded challenge read-through (`certsync.go:2057`), request-driven as on fixed boxes.

Event-driven: when a member's alias pass first derives an `<app>.<name>` row, the edges file republishes once (a GET and a conditional PUT, `snapshot_loop.go:221`, and the change-index bump the edges scope makes, `changeindex.go:77`). Alias rows are not in the registry snapshot fingerprint's stamp fields; a derived row does move the registry fingerprint, which the scheduled snapshot write already covers. Each such write moves the `control/edges` generation, so every other box's next home-map poll lists the prefix and GETs each file (`homemap.go:557`, `:642`, `:665`), which it would skip on an unchanged generation; this coalesces with every other edges write. Fingerprints: `route_aliases` moves the edge reload fingerprint (`registry.go:4293`) but `SnapshotFingerprint` excludes the table (`:4486`), so an alias-only change triggers no registry backup. Steady state on an unchanged deployment adds nothing.

**D6 (rev 4). Rollout, refused up front.** `/carlos/<dep>/shared/` is a path inside one AWS region's Parameter Store; a group reads its own region's store (`group-init.sh.tftpl:332`, `internal/hostenv/awsssm.go:49`). The runbook's gate, per deployment:
1. Release with this branch.
2. The release reaches every group of the deployment through the group roll verb (`carlos system group roll`, the G5 release path), which owns launch exclusion during the pin change. D6 does not change pins itself. Then inventory every group: account, AWS region, group name; the bootstrap object and `boot/bootstrap-sha256` (`group-init.sh.tftpl:208`), the active launch template version's expected release (`infra/modules/region-host/group.tf:50`) and the channel artifact (`installchannel.go:338`) all name the release (the operator compares the release tag in each, and the bootstrap object's sha256 with the parameter); no instance is in `Pending` or a lifecycle hook; and `CARLOS_STEERING_ZONE_ID` is unset for the group (region and shared scope). Any group failing any check: stop, seed nothing. A group whose pins did not move through the roll verb is a failure.
3. In each AWS region of the inventory: check the value against D1's rule (lower case, no trailing dot) before writing; write it as `host-env seed` would, a SecureString under the deployment configuration key, create-only (no overwrite): `/carlos/<dep>/shared/PLATFORM_APPS_DOMAIN`; read it back decrypted.
4. Replace members one at a time, per group. Each new member's journal shows the wildcard line with the apps domain and the Task 2 line. If the first replacement in a region does not come up, delete that region's parameter and stop.
5. **No trim.** Leave `/carlos/<dep>/<region>/CARLOS_WILDCARD_DOMAINS`, including any `<sqid>.<apps>` entries, exactly as it is. The trim is a later step on its own go.

Rollback, refused up front (Astra R3 P1-2): before deleting the parameter, list every HA app's serving URLs on the members (`<app>.<sqid>.<apps>` and, for accounts holding a name, `<app>.<name>.<apps>`). Any URL whose parent is not in that region's static `CARLOS_WILDCARD_DOMAINS`, and every held-name URL (members derive those only with the apps domain), depends on the parameter: if any exist, do not roll back; fix forward. Otherwise delete the parameter in each region of the inventory, then replace members.

Standing rules (runbook, Fable R3 P2-2): delete the shared parameter in a region before pinning any group there to a bootstrap older than this release (an older bootstrap refuses the key, `group.go:112`); seed it as part of adding a group in a new AWS region. `host-env seed` from a file that carries the apps domain now writes the shared parameter (it used to refuse the whole seed): before the gate, seed from files without it.

`CARLOS_ACME_DELEGATION_ZONE` is not part of this rollout.

## Other switches the apps domain turns on for a member (no change needed)

Cookie scoping (`internal/edge/cookiescope.go:138`, a security gain); the pending page covers the apps domain (`pending.go:164`; nudge limited by Task 2b; so from day one, a new name of an account with no static entry reaching a member waits for the home map's 30 s poll instead of the early look, which can start at once and is spaced at least 5 s apart); the #344 config-sync guard (`internal/appconfig/syncexec.go:542`); tenant processes see the variable (`internal/moves/envreport.go:52` treats it as box-owned); members write `account_namespaces` (`aliases.go:504-510`); the edges-file publisher reads the apps domain (`internal/host/edgesfile.go:744`): on a fixed box a route host outside it carries the box's own DNS verdict; a member leaves its route rows unmarked, as before (no stamper runs there; branch review R1, custom names on members are #1894).

## Global constraints

- Tests: targeted only, `go test ./<pkg>/ -run 'TestX' -count=1`. CI on amadan runs the full gate. `GOCACHE` stays at its default. Socket-binding packages run with the sandbox off, `TMPDIR` set to a fresh `mktemp -d` under `$TMPDIR`, removed by exact path afterwards.
- Fixtures: account labels are `domains.Sqid(n)` values; a label with digits outside the sqid alphabet is only ever a negative control. Domains end in `.test`. No tenant names anywhere.
- Journal lines are not copy-gated. The runbook text (Task 4) goes through the copy-review skill first; the review link goes to 8a3d302 for Paul.
- Implementers never run `git worktree prune` and never create or remove worktrees.
- Commit subjects under 80 characters.
- Census: `internal/hostenv`, `internal/host` and `internal/edge` are in the root binary's scope. Task 5.

---

## Task 1: `PLATFORM_APPS_DOMAIN` in the host.env allowlist (built: d7880d11)

**Files:** `internal/hostenv/hostenv.go`, `internal/hostenv/group.go`; tests in `internal/hostenv/hostenv_test.go`, `group_test.go`, and `internal/host` (maintenance and agent-start tests: `grep -ln 'localConfiguration\|group_boot' internal/host/*_test.go`).

- [ ] **Step 1: Fix the count assumptions first.** `hostenv_test.go:88` and `:225` assert `len(SharedKeys)` shared writes. Change them to the fixture's actual counts (five shared, seven regional for `today()`), so they stay right when `SharedKeys` grows. Run; they pass on current code.
- [ ] **Step 2: Write the failing tests.**
  - `TestAppsDomainAllowedEveryDoor`: one valid value `apps.example.test` through `Assemble`, `AssembleGroup` (the existing valid group fixture, key in `shared`), `Seed` (a `today()`-plus fixture; assert it lands under `/carlos/<dep>/shared/` and the counts are six shared, seven regional), the maintenance path (`localConfiguration` fixture plus the key) and agent start (`group_boot.go:150-155` fixture plus the key). Each fails today with `ErrValue` naming the variable: that is the red.
  - `TestAppsDomainRefusedEveryDoor`: the table `"Apps.example.test"`, `"apps.example.test."`, `"example"`, `"-a.example.test"`, `"a-.example.test"`, `"a..example.test"`, `"a b.test"`, a 64-byte label, a 254-byte name; controls that pass: absent, `""`, a 63-byte label, exactly 253 bytes. Every door; `errors.Is(err, ErrValue)`; message names `PLATFORM_APPS_DOMAIN`, never the value; `Seed` makes zero `Set`/`SetNew` calls on refusal (the pattern of the generations-switch test, `hostenv_test.go:838`).
  - `TestAssembleGroupAppsDomainBothScopesConflicts`: shared and regional both set gives `ErrConflict`.
- [ ] **Step 3: Implement.** Add the key to `Optional` (alphabetical; it lands before `STATUS_*`) with a doc paragraph (the deployment's apps domain; a member derives per-account wildcard parents from it and serves their mirrored certificates; selects no authority; orders nothing on a member). Add to `SharedKeys`. `validateAppsDomain(env)` beside `validateGenerationsSwitch` in `Assemble`, `AssembleGroup` and `Seed`. Write the label check locally (no `provision` import).
- [ ] **Step 4: `go test ./internal/hostenv/ -count=1` and the two `internal/host` tests by name. All pass.**
- [ ] **Step 5: Commit** `hostenv: allow PLATFORM_APPS_DOMAIN on group members (#1091)`.
- [ ] **Step 6 (rev 4, Astra R3 P2-1): boundary cases at every door.** Add an explicitly present empty value and a 254-byte name whose labels are all legal (so only the total-length rule refuses it) to the table, and run the boundary rows (present-empty, 63-byte label, 64-byte label, 253 and 254 bytes, trailing dot, upper case) through maintenance and agent start as well as `Assemble`, `Seed` and `AssembleGroup`. The agent-start red is an invalid value (agent start projects only known keys, so a valid one passed before). Commit `hostenv: apps domain boundary cases at every door`.

## Task 2: members never arm the domains loop

**Files:** `internal/host/agent.go` (`domainsLoop`), test `internal/host/domainsmember_test.go`.

- [ ] **Step 1: Test.** `TestDomainsLoopArms`: `domainsLoopArms(getenv func(string) string) (bool, string)`. Apps domain unset: false, reason names `PLATFORM_APPS_DOMAIN` (today's line). Apps domain set on a fixed box: true. Apps domain set with `CARLOS_BOX_REFERENCE=group`: false, reason says group member. Red: the function does not exist.
- [ ] **Step 2: Implement.** `domainsLoop` calls `domainsLoopArms(os.Getenv)` first and returns with `log.Printf("agent: domains loop disabled: %s", reason)` when false, before `readPublicIP`, `domainsTickConfig` or `openDeployStore`. The member reason: `group member: DNS and TLS health stamps stay on fixed boxes; the apps domain only selects wildcard parents here`. The predicate uses `groupReferenced` (so a managed box, which never takes a group reference, keeps today's path). Everything after the gate is unchanged.
- [ ] **Step 3: Run** `go test ./internal/host/ -run 'TestDomainsLoopArms' -count=1 -v` (check the test name appears in the output). **Commit** `host: group members never arm the domains loop`.

## Task 2b: no early home-map look for apps-domain-only names on a member

**Files:** `internal/edge/pending.go`, the edge's construction where `setPlatformDomains` is called, test beside `TestPendingHostNudgesTheHomeMap` (`internal/edge/homemapmiss_test.go`).

- [ ] **Step 1: Test.** `TestPendingHostMemberNudgesOnlyStaticParents`, in the shape of `TestPendingHostNudgesTheHomeMap` (no run loop; drain `m.miss` after each request, so coalescing cannot hide a nudge). Static parents `[<s>.apps.example.test]`, apps domain `apps.example.test`. On an edge whose admission reports `GroupMember() == true`: a request for `x.<s>.apps.example.test` puts a value on `m.miss`; a request for `y.<t>.apps.example.test` (another `domains.Sqid`) answers the pending 503 and leaves `m.miss` empty; `x.<s>.apps.example.test:443` nudges like the bare name; `X.<s>...` (upper case) and `x.<s>.apps.example.test.` (trailing dot) get the plain unknown-host answer (404 with no fallback) and leave `m.miss` empty, as today. Through `unknownHost`, the handler's unknown-host path, with the fallback disabled. Control: the same edge with an admission that is not a member (or none) nudges for both.
- [ ] **Step 2: Implement.** Keep the static parents (`demoWildcardDomains(os.Getenv)`, normalized as `platformDomainsFromEnv` does) on the edge beside `platformDomains`. In `pendingHost`, call `nudgeMiss` unless the edge's admission is a group member (`GroupMember()`, the predicate `fleetArmAdmitted` already uses, `group_admission.go:20`) and the host is under no static parent.
- [ ] **Step 3: Run** `go test ./internal/edge/ -run 'Pending|TestHomeMapRunLooksOnAMiss' -count=1 -v` (check the names appear). **Commit** `edge: members look early only for names under static parents`.

## Task 3: pin the parent and name paths (needs-care c, D4)

**Files:** tests in `internal/host` (edges-file publisher), `internal/edge` (`wildcard_test.go`/`homemap_test.go`, `haingress_test.go`), `internal/domains/namespacealiases_test.go`. Production code only if a test fails, and then only after reporting to the controller.

- [ ] **Step 1: Tests.** `s := domains.Sqid(2)`, `name := "shopname"`.
  - `TestMemberEdgesFileMarksHAPoolRoutePlatform`: a member publisher fixture with a ready `a.<s>.apps.example.test`, `Provisioned, HA, Pool: "ha"`: published as a home entry with the platform-class mark.
  - `TestIssuerDerivesParentsForMemberOnlyHost`: a home map holding only that member's file, `self` another box; no local routes; `account_namespaces` `name -> s`. After `refresh()`, `currentParents()` holds `<s>.apps.example.test` and `shopname.apps.example.test`. Control: without the file, neither. Negative: the same with label `s1q2r3` (not a sqid) derives nothing.
  - `TestMemberDerivesParentFromLocalHAPoolRoute`: local HA pool route, no home map; apps domain set derives `<s>.apps.example.test`; apps domain empty derives nothing (#1091 pinned).
  - `TestNamespaceAliasForLocalHARoute`: `deriveNamespaceAliases` with a local `Provisioned, HA` route and held name writes the derived row on that route's host, `pointing`, and also records the name in `rep.AliasIngress`.
  - `TestMemberServesDerivedNameLikeSqidHost` (`internal/edge`, `routeHAIngress` `haingress.go:57-136`, the alias ownership decision `pathhop.go:183`, peer claims `homemap.go:1370`): two member edges A and B, each with the local HA route, the local derived alias row and the name in the ingress alias projection; each one's home map holds the other's edges file publishing the same derived alias (admission-aware, as `edgesfile.go:988` writes it). Through `ServeHTTP`, for both `<app>.<s>.apps.example.test` and `<app>.shopname.apps.example.test`, with A holding and then B holding: the holder serves from its backend; the non-holder forwards to the holder as for the `<sqid>` host; neither answers `ha-unavailable`. Alias claims are elected (`internal/edgesfile/nameauthority.go:128`, ordering `dial.go:24`), so pin both outcomes: an elected-LOSER publication with a different target or lifetime still delivers the known backend body; an elected-WINNER publication whose target or lifetime disagrees with the accepted HA ingress route answers `ha-unavailable` with zero backend deliveries. A comment says which publication wins and why.
  - `TestFixedBoxRoutesMemberPublishedDerivedName` (`internal/edge`): a fixed edge with no local route, the HA ingress map holding the route, and two member files publishing the derived alias: the request forwards to the holder; when the elected publication's lifetime disagrees with the ingress route it answers `ha-unavailable` (the existing rule, `haingress.go:113-131`), and a losing stale one does not change the answer; pinned so a change is visible.
- [ ] **Step 2: Run.** All are expected to pass on current code (rev-1 reviewers traced the paths). A failure stops the task: report to the controller with the failing assertion.
- [ ] **Step 3: Commit** `edge: pin wildcard parents and names for pool members' hosts`.

## Task 4: runbook (copy-reviewed)

**Files:** `docs/region-ha-runbook.md` ("Group members: regional SSM settings", `:42-54`).

- [ ] **Step 1: Draft** in a scratch file: D6's gate, steps and rollback; that once members carry the apps domain, adding an account to `CONSOLE_HA_POOL_ACCOUNTS` needs no member change and no `CARLOS_WILDCARD_DOMAINS` edit; that existing `<sqid>.<apps>` entries stay until a later trim; that members do not stamp DNS (custom domains on HA apps are not supported on members yet); how to check a member (the `edge: wildcard certs on (static ..., apps domain "<apps>", ...)` line and the Task 2 line).
- [ ] **Step 2: Copy review** with the copy-review skill; send the link to 8a3d302 for Paul; apply the result verbatim.
- [ ] **Step 3: Write it; commit** `docs: region HA runbook seeds the apps domain for members`.

## Task 5: census card

- [ ] `make census-card`; CLAIMS per changed unit (hostenv: one more accepted key and a refusal; host: the domains loop returns early on a group member, no read added; edge: a pending-nudge condition, no read added). `make census-propose NAME=ha-pool-apps-domain CLAIMS=<file>`. Astra reviews; verdict on #280.

## After merge (8a3d302 schedules; each live step on its own go)

1. Release (Paul's go).
2. Dev witness in a #421 window this session books, one at a time. Dev IE runs storage generations fast with sophie and leo out of `hapair`; never run `hapair.sh` for dev IE.
   - Read only named values, never a whole host.env (it holds `CARLOS_SECRETS_KEY`): on each IE member and fixed box, `PLATFORM_APPS_DOMAIN`, `CARLOS_WILDCARD_DOMAINS`, `CARLOS_STEERING_ZONE_ID` (and for every other dev group, its steering setting, D6 step 2); `/carlos/dev/ie/CARLOS_WILDCARD_DOMAINS` and the shared parameter's absence, with SSM versions; each box's reference and release.
   - D6 steps 2-4 for dev (every dev group in every AWS region, not only IE).
   - A non-canary dev account on the dev `CONSOLE_HA_POOL_ACCOUNTS`, holding a subdomain name, with no `<sqid>` entry in `CARLOS_WILDCARD_DOMAINS`. Create an HA app and deploy a build that answers a known body; wait for its HA route and a holder. Through the IE NLB: `https://<app>.<sqid>.<apps>` and `https://<app>.<name>.<apps>` give 200 with the known body and valid certificates. Neither witness parent (`<sqid>.<apps>`, `<name>.<apps>`) is in any static list. From each member, through its own ingress hairpin, for each name: a hostname-verifying TLS handshake whose leaf SAN is the wildcard `*.<sqid>.<apps>` or `*.<name>.<apps>` (not an exact-name certificate), and the known body over that same connection. Each member's journal has no `acme: not available here` for them.
3. Flagship: every step needs Paul's go through 8a3d302, in D6 order (inventory and gate, seed and read back per region, replace). No trim.
4. Later, on its own go: trim per-account `<sqid>.<apps>` entries from `CARLOS_WILDCARD_DOMAINS` (its rollback is "restore the recorded version first").
