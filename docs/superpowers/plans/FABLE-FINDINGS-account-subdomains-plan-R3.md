**Verdict: READY AFTER FIXES.** No P1. Five P2s, two of them carried from round 2. Nothing was edited and no tests were run; findings come from reading the plan, spec rev 3 and the code at 35394c39.

## Round 2 status

| Finding | Sev | Status |
|---|---|---|
| Astra 1, foreign declared instance missed | P1 | Resolved for the stated scenario (choice B plus the strict record walk). Pending allocations are still unseen; I rate that narrower case P2 (P2-3), not a carried P1. |
| Astra 2, key or host parser | P1 | Resolved. |
| Astra 3 / Fable P1-3, HA eligibility | P1 | Resolved. |
| Astra 4 / Fable P2-1, infrastructure descendants | P1/P2 | Resolved. |
| Astra 5, census | P1 | Resolved. The tip is `linkedDeploymentsSlice1WriteCensusInventory` (`plan9_b8_census_test.go:369`) and `make census-propose` exists. |
| Astra 6, parity | P1 | Resolved. |
| Astra 7, display inventory | P2 | Resolved (`view.go:809` and `deploy.go:647` match). |
| Astra 8, homelink | P2 | Resolved. |
| Fable P1-1, remote registry | P1 | Resolved. |
| Fable P1-2, `notFound` on fleet boxes | P1 | Resolved; the exception it added has a new gap (P2-2). |
| Fable P2-2, route read and `created=false` | P2 | Partly, carried as P2-3. |
| Fable P2-3, per-request view | P2 | Resolved. |
| Fable P2-4, DNS status of derived rows | P2 | Partly, carried as P2-1. |
| Fable P2-5, approved-copy test location | P2 | Resolved; a step-order problem remains (P2-5). |

## P2

**P2-1. Task 3 rule 8: the stamp pass will unpublish derived rows (carried, Fable P2-4).**
- **Problem:** "make the stamp pass keep it" names no mechanism. The seed only covers the first pass.
- **Evidence:**
  - `UpsertAlias` never rewrites `dns_status` after insert (`registry.go:3609-3611`).
  - `StampHealth` looks up every alias and stamps an authoritative not-found as `""` (`reconcile.go:536-543`).
  - The edges file withholds any alias that is not `pointing`, with no apps-domain exemption (`host/edgesfile.go:830`).
  - Routes publish whatever their DNS says (`edgesfile.go:726-733`), so the sqid twin is unaffected.
- **Failure:** while `*.harbour.<apps>` is issued or renewed, the `_acme-challenge.harbour` TXT makes `harbour.<apps>` an empty non-terminal (spec §4.7). A sweep in that window stamps every derived row `""`, and the canonical URL fails on every non-home edge until the next sweep.
- **Fix:** have `StampHealth` skip alias rows whose label under the apps domain is in `ListAccountNamespaces`, or exempt them from the publisher's pointing bound. Add a second-pass test with a not-found resolver.
- **Also:** the edges-file half of `TestDerivedRowPublishedAtOnce` cannot live in `internal/domains`, because the writer is in `internal/host`, which imports `domains`. Move it and add `go test ./internal/host -run …` to Step 2.
- **Fault family:** a name gets exactly what its sqid gets.

**P2-2. Task 3 rule 5: a reassigned name sticks on the old holder's fleet box.**
- **Problem:** a `notFound` drop keeps rows and marks the pass incomplete whenever the box holds a table row for that name.
- **Evidence:** the fleet store door answers 404 only for a missing, foreign or pending body (`storedoor.go:943-964`); real store errors go to `storeFailed`. So `notFound` is always a decision, never a failed read (`claimcache.go:139-143`).
- **Failure:** the operator removes `harbour` from `bdq` and gives it to `bcd` before `bdq`'s fleet box runs a pass (or while it is offline). That box then sees the key listed, the body 404 and its own table row. It keeps `shop.harbour…` pointing at `bdq` and reports incomplete on every pass, indefinitely.
- **Fix:** a `notFound` namespace body always drops its rows and table row. Only non-`notFound` drops keep them. Add the reassignment case to `TestForeignNamespaceOnFleetBoxIsComplete`.
- **Fault family:** a name never serves an account other than its holder.

**P2-3. Task 6: the re-read, `show` and DELETE do not use the Task 5 walk (carried, Fable P2-2).**
- **Problem:** Task 5 drops the route fold, but Task 6 still says "foreign claim or route" for the re-read and GET, and "claims or routes" for DELETE. It names no source for routes, no failure rule, no instance records and no one-label claim at `<name>.<apps>`.
- **Evidence:** the only route read the console has is permissive on failure (`apidomains.go:1795-1801`). Pending allocations are queried by exact host only (`lifetimes_store.go:402-409`), and recovery writes their record later without passing any door (`lifetimes_create.go:480-489`).
- **Failure:**
  - `bdq` holds a record but no claim or route under `harbour`. Remove succeeds, and the name's hosts are orphaned until the next set refuses.
  - A stuck allocation under the name has no record yet. Remove, then set to `bcd`, passes the walk. Recovery then writes `bdq`'s record and its route beats the derived alias.
  - Both need a store-mode manifest domain under the name, which is why this is P2.
- **Fix:** the re-read and `show` run `subdomainRefusal`'s walk again (claims including the apex, records, plus a new pending-allocation query by suffix), and any failure is `SubdomainUnreadable`. DELETE also refuses on the account's own records and pending allocations.
- **Fault family:** reads that fail refuse; one walk, every caller.

**P2-4. Task 5: three interfaces cannot do what their text says.**
- **Problem and evidence:**
  - `createRefusal(v, host, account)` has no context or store, yet must never refuse "a claim the account already holds". `namespaceView` carries names only. Each door needs a claim read, and the plan does not say where or what a failed read does.
  - `RecordHostDeclaredUnder` returns `[]string` but `subdomainRefusal` and the inventory need each host's account.
  - `loadNamespaces` returns an error, and the plan defines it only for display ("leaves hosts unchanged").
- **Failure:** at a door, an empty view still refuses multi-label creates, but `otherAccountsNamespace` then lets `bcd` attach the one-label `harbour.<apps>` while `bdq` holds the name (`domainpolicy.go:186-203` is the only guard on that host).
- **Fix:**
  - State that a `loadNamespaces` error refuses every attach or create under the apps domain with a retryable answer.
  - Return `(host, account)` pairs from the record walk.
  - Give `createRefusal` the existing-claim answer as an argument, read by the door, with a failed read refusing.
- **Fault family:** fail-closed namespace enforcement.

**P2-5. Task 6 Step 4 cannot pass: the copy test reads files Task 7 creates.**
- **Evidence:** `checkApprovedCopy` reads every entry's `File` and fails if it is missing (`approved_copy_test.go:113-116`). The record includes CLI strings in `accounts_subdomain.go`, which is created in Task 7.
- **Fix:** move `approved_account_subdomains_copy_test.go` and its selector to Task 7, or pin console IDs in Task 6 and extend the list in Task 7.
- **Fault family:** a test command must be able to pass at its own step.

## P3 (follow-up list)

1. **Capability door:** `setDomainCapabilities` (`apidomains.go:740-776`) is not in the Task 5 Step 1 list. Turning Catchall on over an existing claim serves new names under an unassigned label. It is not tenant-reachable, because enabling needs a delegation CNAME in the platform's zone (`apidomains.go:857-870`). Wire the predicate into the false-to-true transition anyway.
2. **Placements under a held name:** the holder is refused, because `regionalOverlapRefusal` refuses on any object at `domains/*.P.json` and the namespace claim is one (`apiplacements.go`, the §6.7 table). Say so, or exempt `AccountNamespace` claims.
3. **HA rule 3:** it applies `add`'s checks but not rule 2's `listed` check, so an exact claim on the derived name does not beat the HA derivation.
4. **Test placement:** `TestForeignNamespaceOnFleetBoxIsComplete` goes "through the fleet store door" from `internal/domains`, but the door is in `internal/edge`, which imports `domains`. Use a 404-ing store wrapper, or put it in `internal/edge`.
5. **Cap overflow:** past `maxInstanceAliases` (1000, `aliases.go:55`) the console still shows a name URL with no alias row behind it. Log it per account, or have `show` report it.
6. **Listing cost:** `loadNamespaces` adds one bucket LIST to every display request, including deploy-watch polls.
7. **Line reference:** `wildcardManager.refresh` is at `wildcard.go:244`; `:276` is the `parentsFor` call inside it.

## Checked and sound

- **Choice B doors:** every console record or claim creator goes through a door on the Step 1 list.
  - **Record creators:** `apiinstances.go:2593/2600`, the seed path inside the same handler, and `domainattach.go:282/704`.
  - **Demo doors:** the demo config refuses any overlap with the apps domain (`apidemo.go:99`), and demo claim targets must equal `apexHost`.
  - **Instance catch-alls:** already refused anywhere at or under the apps domain (`domaincatchall.go:71-73`).
- **Namespace claim is inert elsewhere:** the main alias loop and `deriveHAIngressAliases` skip it, and `ForeignInstanceCatchall` ignores it because `Instances` is false.
- **Store door:** returns the body only to its own account and keeps `account_namespace`.
- **Selectors and fixtures:** every `-run` regex matches its named tests, and the fixtures, guard tests, the `-record` flag and the parity files exist.
- **Line references:** `remote.go:298`, `routedecls.go:982` and `accounts.go:85-88` match.

**READY AFTER FIXES** (P2-1 to P2-5, fixed without another round).
