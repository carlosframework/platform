**Verdict: READY AFTER FIXES** — no P1, four P2s, five P3s. I read the plan and the code it names at 7553a46fa; I ran no tests and wrote nothing.

## P2

**1. D2: the "why this set is right" is not established, and the witness skips case (b).**
- **Problem:** `steering.go:197` only shows pool routes get no per-host latency record. They then resolve through the apps wildcard, whose answer is operator DNS that nothing in the repo pins to the member's own region. Fixed boxes avoid the question by accepting any live edge's address (`internal/edgesfile/fold.go:47-90`).
- **Failure scenario:** in a region whose wildcard answers with another region's edge, the member stamps every app route `elsewhere`. Serving is unaffected, because names under the apps domain carry no mark (`internal/host/edgesfile.go:158-163`) and routes publish whatever their stamp (`:805-815`). But the console shows DNS guidance (`internal/console/view.go:281`), and instance catch-all aliases and custom aliases never publish (`edgesfile.go:951-954`). A customer A record aimed at another region's edge fails the same way.
- **Fix:**
  - State the precondition in D2 and the runbook: the wildcard and the custom-domain target must resolve, from the member, to that region's ingress.
  - Add a pre-seed step that resolves an HA host from a member and compares it with `public_ips`.
  - Add a custom domain on the HA app to the dev witness (stamp `pointing`, published with `dns_pointing`, certificate ordered).
  - Record the cross-region A record as a known limit.
- **Family:** a DNS verdict judged against a narrower edge set than the one that serves the name.

**2. D6: the seed is deployment-wide, and one line has the order backwards.**
- **Problem:** `/carlos/<dep>/shared/` is read by every group in every region (`internal/hostenv/group.go:153-173`), but D6 says "the group's bootstrap". "After merge" step 3 lists "seed, re-pin", contradicting D6. No rollback order is given.
- **Failure scenario:** a group still pinned below the release, or re-pinned back with the parameter present, refuses in `AssembleGroup` (`group.go:112`). Every replacement member then fails to boot.
- **Fix:**
  - Say "every group of the deployment is on the release" before the seed.
  - Correct step 3 to re-pin, then seed.
  - Add the rollback: delete the parameter and rewrite host.env or replace members before any pin below the release.
- **Family:** rollout ordering across a shared scope.

**3. Task 2: `TestDomainsTickConfigMemberSkipsPublicIP` has no seam.**
- **Problem:** `domainsLoop` opens the store and never returns (`internal/host/agent.go:4216-4295`), and Step 3 defines no function that makes the member-versus-fixed choice. A `readPublicIPFn` variable alone cannot be exercised.
- **Fix:** have Step 3 extract an arm function, for example `domainsArm(getenv, load, readIP) (cfg, envIPs, member)`, that `domainsLoop` calls, and test that.
- **Family:** a test that does not exercise its claim.

**4. D4: "the local row wins on the member" is asserted but not pinned.**
- **Problem:** the plan's only test is derivation. The new state is in `routeHAIngress` (`internal/edge/haingress.go:57-136`): a local alias upstream, the same name in the alias projection (`internal/host/haingress.go:36-46`), and N members publishing the same alias.
- **Failure scenario:** any mismatch in target, account, incarnation or serving seq, or a `NameHeld` result, answers `ha-unavailable` (`haingress.go:113-131`).
- **Fix:**
  - Add an edge test for a member with a local derived alias on an HA route and the ingress alias known: it serves locally, and a non-holding box forwards.
  - Make the `<app>.<name>` witness unconditional by giving the witness account a name.
- **Family:** name authority across boxes.

## P3

- **Architecture and D5 wording:** a member's parents come from `deploymentHosts` (`internal/edge/edge.go:1895-1912`), so it loads every account's wildcard in the deployment, not only those of its own pool routes. This matches fixed boxes and adds no bucket request.
- **Unlisted switches (brief item 6):** none breaks serving, but the plan should name them.
  - Cookie scoping turns on (`internal/edge/cookiescope.go:138`).
  - The pending page covers the apps domain (`internal/edge/pending.go:164`).
  - The #344 guard becomes active (`internal/appconfig/syncexec.go:542`).
  - Tenant processes gain the variable (`internal/moves/envreport.go:52` already treats it as box-owned).
  - Members start writing `account_namespaces` (`internal/domains/aliases.go:504-510`).
- **Steering:** "unset on members" is a claim about live config. Add a check for `CARLOS_STEERING_ZONE_ID` to the read-host.env step.
- **Empty edge set:**
  - `StampHealth` logs the stand-down on every tick and every 20 s early stamp (`internal/domains/reconcile.go:718`, `internal/host/stampwatch.go:159-176`), not once.
  - A load failure at arm lasts until restart; a per-pass re-read of the local file would be free.
- **Task 1 tests:**
  - `TestAssembleGroupRefusesBadAppsDomain` already passes before the change, because the key is refused as not allowed, so it is not a red test.
  - The agent-start door (`internal/host/group_boot.go:150-155`) gains the validation automatically through `Optional` but has no test.

## Checked and holding

- **D1:** the validation reaches `Assemble`, `AssembleGroup`, `Seed`, maintenance (`internal/host/group_maintenance_prepare.go:60`) and agent start. Nothing else reads `Optional` or `SharedKeys` in a way that changes.
- **D2 mechanics:**
  - The agent already reads `hairpin.Load` (`agent.go:4140`, `awsaddr.go:77`).
  - The file is world-readable and bound to the boot ID, so it survives in-place maintenance.
  - The empty-set stand-down holds (`reconcile.go:713-721`).
- **D3:** the publisher marks provisioned pool routes platform-class (`edgesfile.go:805`), and `Hosts`/`parentInput` keep them.
- **D5:** I found no new bucket request.
  - The member's housekeeper mode is `never` (`internal/host/housekeeper.go:190`).
  - Cert warm stands down before any read.
  - Backfill needs contention (`internal/edge/certsync.go:707`).
  - Stamp writes do not bump the registry serial.
