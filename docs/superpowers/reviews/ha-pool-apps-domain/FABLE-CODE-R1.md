**Verdict: READY.** No P1 or P2 findings. The code does what plan rev 4 says at each door; five P3s below.

## What I checked

- **Doors (D1):** `validateAppsDomain` runs in `Assemble` (so `Fetch`), `Seed` and `AssembleGroup` (so `FetchGroup`, agent start via `validateGroupEnvironment`, and maintenance via `localConfiguration`). Removing it from any one door turns `TestAppsDomainRefusedEveryDoor` red.
- **Non-members:** fixed boxes and the hub never pass through these validators, since `loadGroupConfiguration` returns before them without a marker. `domainsLoopArms` is the old check plus the member arm. `pendingNudges` returns true for a nil admission, an admission without `GroupMember`, and `group: false`, so nothing changes for them.
- **Bucket budget:** `pending.go:250` is the only `nudgeMiss` caller. A member reaches neither `readPublicIP`, `openDeployStore`, the `EdgeIPs` fold nor the early stamper. The cert warm stands down before any read on a non-issuer. I found no new timer, poll or request-driven read.
- **Tests run:** the new hostenv, host, domains and non-socket edge tests pass (`-run`, once). I did not run `haingress_pool_test.go` (socket-binding, needs the sandbox off); I read it only.

## Findings

**P3-1. The `staticParents` wiring is unpinned** (`internal/edge/edge.go:5738`). `TestPendingHostMemberNudgesOnlyStaticParents` sets `e.staticParents` by hand. Delete the production line and every test stays green, while a member stops looking early for names under its static parents (the canary account today) and waits for the 30 s poll. Setting both fields inside `setPlatformDomains`, or a test through the constructor, would close it.

**P3-2. The publisher's `dns_pointing` assumption is unpinned** (`internal/host/edgesfile.go:744`, `:815`). Before, a member had no apps domain, so every name it published carried no mark, which readers take as pointing. Now a ready route host outside the apps domain publishes `dns_pointing: false` permanently, because no stamper runs on a member. If only members home that name, it drops out of `ServedHosts` and the issuer's cert warm stops renewing it. The plan says a member's routes are all under the apps domain; I could not confirm that no served-pool row with a custom host can exist on a member, and no test or guard holds it.

**P3-3. Two member predicates.** The host gate uses `groupReferenced` (trims, excludes managed boxes; `internal/host/boxreference.go:38`). The edge gate uses `fixedAdmission.group`, an exact compare (`internal/host/group_admission.go:62`). They agree for any rendered host.env; a hand-edited value with whitespace would arm the domains loop while the agent refuses group mode anyway. Harmless, but the brief calls them the same predicate.

**P3-4. Weak assertions in Task 3 tests.**
- `internal/edge/wildcard_hapool_test.go:139-150`: the "no apps domain" arm asserts `parentsFor(nil, "", …)` is empty, which holds for any input, and its `if w != nil` body is unreachable since the manager is nil there. The nil manager is the real pin.
- `internal/host/domainsmember_test.go`: pins the predicate only. Nothing fails if `domainsLoop` stops consulting it before `readPublicIP`. That matches the file's "thin and untested" convention.
- `internal/edge/haingress_pool_test.go`: the "member" edges carry no admission object. That is fine today because `routeHAIngress` does not read `GroupMember`, but the test would not notice if it started to.

**P3-5. `validateAppsDomain` accepts all-numeric names** (`internal/hostenv/hostenv.go:387`): `10.0` or `192.0.2.1` pass as an apps domain. D1's rule as written allows it.

## Not a code finding

`Seed` from any host.env carrying the key now writes the shared parameter (`hostenv.go:610`, via `Split`), which arms every member in that AWS region at its next boot. The only guard is the D6 standing rule in a runbook that is not on the branch yet, so the code should not be released ahead of that text.

Census: skipped, per the brief (Astra only).
