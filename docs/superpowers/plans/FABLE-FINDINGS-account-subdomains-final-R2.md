### Finding Verdicts

- **P1 (Astra) remove-then-reassign race, one-hour cooldown** — ADDRESSED.
  - Remove retires and never deletes: `internal/console/apisubdomain.go:662`; `RetireAccountNamespace` at `internal/domains/namespace.go:248`.
  - Boxes stop deriving: `AccountNamespaces` skips `RetiredAt` at `internal/domains/namespace.go:392`. Its callers are the alias pass (`internal/domains/aliases.go:845`) and the console view; the edge reads only the `account_namespaces` table that pass writes.
  - Same account retakes at once (`UnretireAccountNamespace`); another account gets `retired_cooldown` from the view (`internal/console/subdomains.go:625`) and again from the fresh key read in `subdomainWrite`. `ReplaceRetiredAccountNamespace` re-checks the hour itself.
  - After the hour the occupancy walk and the post-write re-read still run on every write path.
  - A retired name is nobody's for creates: `labelOwner` at `internal/console/subdomains.go:83` answers no owner.
  - `TestSubdomainRetiredInterleaving` models Astra's ordering through the placements door with a paused body.
- **P2-2 (Astra) owner's namespace claim blocked its placements** — ADDRESSED. `ownNamespaceClaim` at `internal/console/apiplacements.go:921` passes only a schema-1 claim at that host that `AccountNamespaces` gives to the asking account. Foreign, retired, pending and unparseable refuse 409; a failed read refuses 503 (`TestPlacementsOverlapNamespaceClaim`).
- **P2-3 (Astra) rollback could delete a successor** — ADDRESSED. `subdomainRollBack` takes the ETag its own write answered and never re-reads one. The domain writers re-check that ETag and write conditionally (`namespaceAt`, `putNamespace`). `TestSubdomainRollbackSparesASuccessor` covers it.
- **P2-4 (Astra) check_host from platform routes** — ADDRESSED. `subdomainCheckRoute` at `internal/console/apisubdomain.go:273` is the fallback after records, with the same `derivesName` gate.
- **P2-5 (Astra) instance list q matches public_host** — ADDRESSED. `internal/console/apiinstances.go:1328` computes the row's value once and uses it for both the filter and the answer.
- **P2 (Fable) display memo** — ADDRESSED. `displayNamespaceView` at `internal/console/canonical.go:116` has a 5 s TTL and a generation guard, and `subdomainWritten` resets it. Only `hostCanon.host` and `accountSubdomainPane` read it; `doorNamespaces`, `subdomainRefusal`, the re-read, show, remove and the inventory still call `loadNamespaces`.
- **P2 (Fable) re-merge main, rewire census, re-propose overlay** — ADDRESSED. See the merge check and census ruling below.
- **P3 (Fable) hermetic canonical test** — ADDRESSED. `canonFixture` installs `instancesOnlyTransport` at the `newInstanceFetcher` seam (`internal/console/canonical_test.go`).

Checks I ran at `b1a185d4`:
- The report names the covering tests and commands but shows no raw output, so I ran focused ones.
- `go test ./internal/console -run` on the retire, rollback-successor, placements, display-memo, check-route and list-q tests: ok.
- `go test ./internal/domains -run 'Retire|Unretire|Replace|Restore|Namespace'`: ok.
- `go test ./internal/host -run TestGroupNameClassCensus`: ok.
- `go test ./internal/provision -run TestPlan9B8RecordWriteCensus`: PASS.
- `TestPlan14RootReadCensus` did not run: the sandbox's Go cache is read-only and the unsandboxed retry was denied. It is unverified by me.

### Merge check (32e90a94)

- `plan14-root-reads-chain.tsv`: both sides survive. Main's `member-backups-2a` line (`b130b2d6…`) is followed by `account-subdomains` (`165bf116…`) last.
- `plan9_b8_census_test.go`: the tip is still `accountSubdomainsWriteCensusInventory` (line 369), which now builds on `memberBackups2aWriteCensusInventory` (`account_subdomains_census_test.go:138`). The write census test passes, so main's 2a units and this branch's pins coexist.
- The overlay's only merge change is the `internal/host` coverage line. The card's seal line was updated to match.

### New Breakage in the Fix Diff

- **Minor** — `internal/provision/account_subdomains_census_test.go:5`: the header still says "layered on memberBackups1WriteCensusInventory", and there is no 2a merge note. The report says the header was updated; it was not.
- **Minor** — `internal/console/apisubdomain.go:517`: `unreadable(..., nil)` logs `%!v(<nil>)`.
- **Minor** — `internal/console/apisubdomain.go:584`: when the successor is another console's retire, the 500 says the name is "still held" and to run remove, which is then a no-op. It is harmless but inaccurate.
- **Minor** — `internal/console/apisubdomain.go:758`: a retired label counts as assigned, so a late write under it shows nowhere in the inventory. An operator sees it only through another account's `occupied` refusal.

No Critical or Important breakage.

### Out-of-Scope Observations

- `docs/site/cli.md:2312` does not mention the hour's cooldown. That is user-facing copy and is owed a copy review.
- The stale `.git/packed-refs.lock` the implementer reported is not theirs and needs its owner checked.

### Census ruling

1. **Write census — APPROVE.**
   - `AttachAccountNamespace` re-pin (`c405dc14…`): the same create-only Put at the claim key, now also returning its ETag. Stays nonrecord / sel:Put.
   - `putNamespace` (new, `4c78aa1d…`): the one Put for the four new writers, at `domains.ClaimKey` only. Every caller passes the ETag it read and judged, so it is never create-only or unconditional, and a lost CAS writes nothing. nonrecord / sel:Put is the right class.
   - `Server.handleAPIInstanceList` re-pin (`533e9bbe…`): filter only; the listing and the instances-literal sites are unchanged. Stays key-site / lit:instances.
   - `TestPlan9B8RecordWriteCensus` passes at the tip.
2. **Root-read overlay — APPROVE, on condition that `TestPlan14RootReadCensus` is green in CI.**
   - No `@legacy` or unit line changed in either diff, and the seal hashes only those lines (`rootReadLegacySeal`), so `b130b2d6… → 165bf116…` staying fixed across the fix wave is consistent.
   - `internal/host` envelope: moved by main's merge plus a test-only field pin. Nothing new is reachable by root.
   - `internal/domains` envelope (`71a6098d…`): the namespace writers are console-called, conditional Puts on a `domains/` claim key. `AccountNamespaces` now derives less (it skips retired claims), never more. No check is weakened.

### Implementer's concerns

- **Wall-time bound of the hour** — accepted, as spec rev 4 states it. The walk at replace time catches any write that has landed, whatever the hour. A late placement directly under the name is also refused outright by the fresh `*.P` read, since a retired claim refuses. Only a request held in flight for over an hour escapes, and console clock skew of minutes sits well inside the margin. No fix needed.
- **Same-second ETag ABA** — accepted. It needs the same account, the same operator address and the same second on two consoles; the bytes are then identical, so the undo removes a claim equal to the one the successor wrote. Negligible; a nonce in the claim would close it if it is ever wanted.

### Verdict

**Fix round:** All findings addressed, no new Critical/Important breakage.

**READY** for merge. The one condition is a green `TestPlan14RootReadCensus` on hosted CI, which I could not run here; the four Minor items can ride a follow-up.
