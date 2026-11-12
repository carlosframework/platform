**Verdict: READY AFTER FIXES.** I found no way for a held name to serve another account through any console door, the box derivation, the edge or the CLI. One mechanical blocker: main has moved since the merge.

## Must fix before merge (P2, no new review round)

**The branch is one commit behind main.** `178dcfe5` (member backups 2a, #898) landed after `862837ca` and touches four files this branch also changes:
- `internal/provision/plan9_b8_census_test.go`: main's write tip is now `memberBackups2aWriteCensusInventory`.
- `internal/provision/testdata/plan14-root-reads-chain.tsv`: main appended `plan14-root-reads-member-backups-2a.tsv`.
- `internal/host/agent.go` and `testdata/clireg-golden.jsonl`.

Merge main again, layer `accountSubdomainsWriteCensusInventory` on `memberBackups2a…`, re-propose the root-read overlay on the new chain, and re-record the golden file. The new seal needs a digest-only ruling from the other family.

## Fix before a flagship release (P2, not a merge blocker)

**`loadNamespaces` runs one bucket LIST per display request** (`internal/console/canonical.go:78`). That covers every app page, instance list and deploy-watch poll, even when no account has a name. This is the deferred Task 6 item; given the S3 request-cost rule, add the memo (reset in `subdomainWritten`) for display reads only. Doors must keep reading fresh.

## Follow-ups (P3)

- **Canonical URL can point at a different app.** `hostCanon.host` rewrites by label only. If the account hand-attaches `blog.harbour.<apps>` to another app (spec §4.4 allows it), the console, API and CLI still show that URL for `blog.<sqid>`. The same happens past the alias cap. Same account only, so not a boundary break.
- **Remove-then-reassign race.** A former holder's create that loaded its view before `remove` can land after `set` gives the name to another account, and the exact claim then wins on the box. Spec §4.2 says only the owner's own create can race; that is not quite true. The window is one request wide and `show` reports the result.
- **Hand-minted box routes are invisible** to the assignment walk, `show` and the inventory (the deliberate "no route fold"). On a self-hosted deployment, a pre-existing hand route `x.team.<apps>` for another account keeps serving after `team` is assigned, because real routes win. Add a `carlos routes` check to the Task 8 inventory step.
- **A reassigned name can briefly serve the old holder.** Its derived rows survive a startup pass, or a failed read of the new claim body, until the next good pass. The spec accepts this.
- **Set and remove leave only a log line**, no audit row.
- **A new canonical test dials a real host** (`c1.shop.bab.oncarlos.com:80`); the sandbox blocked it and the run still passed.
- **`ListAccountNamespaces` is not on the read-only worker allow-list.** This is harmless today because the edge reads its own registry handle.

## Trust boundary and identity

- **Console doors:** every claim and record writer is behind `createRefusal` or `namespaceCreateRefusal`: attach (both doors, pinned to the claim revision), first route, placements, catch-alls, capability changes and instance create (seed, import and restore included). Demo and sidecar creates only make hosts under the creator's own sqid, the demo domain or `.sidecar.internal`. Detach, paths and plan caps use the zero view and create nothing.
- **Boxes:** derivation needs both the route's account column and the host label to match the claim's sqid. Exact claims, local routes and deployment routes win. Names the rules refuse are ignored even if written straight to the bucket.
- **Edge:** a name parent is added only alongside a sqid parent from a real route host.
- **Identity:** probes, `watchOrigin`, matching, detail paths and forward rows stay on the sqid host; only printed and linked hosts change.

## Deferred minors

None of the deferred minors needs fixing before merge. The `loadNamespaces` memo is the only one to do before a flagship roll; the rest are follow-ups.

- **Darwin vet, `internal/edge`:** confirmed pre-existing. It fails on five untouched test files (`readerConn` undefined). I did not re-check `internal/host` vet.
- **Four `internal/host` lifecycle tests:** not re-checked; CI must confirm they fail the same way on main.

## Census ruling

**APPROVE** for the overlay as merged at `862837ca`, on content. The 15 units are registry reads, the `account_namespaces` table and one `PLATFORM_APPS_DOMAIN` read. None of them reads a tenant-writable path, and each matches the source I read.

- **Write census:** `TestPlan9B8RecordWriteCensus` passes with `accountSubdomainsWriteCensusInventory` on `memberBackups1WriteCensusInventory`. APPROVE, subject to the rewire above.
- **Root-read seal `8a98d030…`:** not verified here. `TestPlan14RootReadCensus` could not run in my sandbox (read-only Go cache), and the seal is replaced by the re-merge anyway.

## What I ran

- **Passed:** targeted tests in `internal/domains`, `internal/edge`, `internal/host`, `internal/registry` and `internal/console` (door, enforcement, canonical and claim-invariant selectors).
- **Not run:** the root-package CLI tests (`AccountsSubdomain`, approved copy, golden), for the same sandbox reason. CI must show them green.
