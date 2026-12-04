# Review brief: branch fix/1682-fleet-door-walk, round 1 of 3

Repo carlos/platform, branch `fix/1682-fleet-door-walk`, commit 68019416886d4568c84c68e949512b4be90073a3.
Under review: the diff `origin/main..fix/1682-fleet-door-walk` (base 991bbe8000a078d41237b44931581dd87f86f983), plus the census card `docs/superpowers/notes/census-proposal-1682-fleet-door-walk.md`.
Authorities on main: `internal/edge/storedoor.go` (aclListScope, aclDir, serveListing: the door's listing contract), `internal/provision/reconcile.go` (listAppSubtree and its doc comment), `internal/provision/walkshare.go`, AGENTS.md ("The census", "Stopping rules").

You are an independent reviewer. Read the diff, then the code it names, and check every claim against that code.

## Context

Discussion #1682. Tito's fleet boxes (v0.43.11) take 55–80 s per serial pass: reconcile ~25 s and moves ~25 s. Diagnosis: a fleet box has no bucket and reads through the edge's store door (fleetapi). listAppSubtree walks per app only on a store that promises bucket-shaped ListDirs. The door doesn't (its ListDirs("apps/") is the account's APP dirs), so it listed apps/ whole. The door maps that to apps/<sqid>/, which on Tito's bucket is 315,087 keys, 308,617 of them logs, for 103 records. The change index is ignored on fleet boxes, so the moves pass walks too.

The change: an opt-in `release.AccountListDirs` shape that fleetapi declares; `listDoorApps` (one ListDirs("apps/"), shape-checked, then one List per app); WalkShare keys door listings per sub; the hostops and mail wrappers forward the shape as they forward BucketShapedListDirs.

## What to check

1. **No false absence.** Can the door walk return fewer records than the flat listing of the same account, in any reachable case, without reporting partial or an error? A silently short record set is read by reconcile as routes retired, and by the moves pass as hosts gone. Check doorAppDir's shape test, the empty-answer fallback, the unknown-account skip, and what the real door (serveListing + aclDir) can return for ListDirs("apps/"), including an old edge.
2. **Failure semantics** match listAppSubtree's documented two sizes: the top-level ListDirs failing is an error; one app's List failing is partial. Confirm every caller treats them as before (recordhost.go, rootrecord.go, seedrollback.go, recordview.go, walkshare.go).
3. **WalkShare.** With the door now per sub, is there any path where a listing made for one sub, or under one account set, is reused for another? And when listDoorApps falls back to the flat listing, is caching it under the sub id still correct?
4. **Shape plumbing.** Is there any store on a fleet box's reconcile, moves, sidecar or root-record path that wraps the fleetapi store without forwarding AccountScopedListDirs (so the fix silently doesn't apply), or any store that now claims the shape wrongly (so a bucket-shaped or DirStore store is walked as the door)? prefixStore deliberately doesn't forward it; say whether that is right. walkStore (record view) doesn't either; the record view is never armed on a fleet box (host/changeindex.go); say whether that holds.
5. **Census.** Envelopes re-pinned: internal/fleetapi, internal/hostops, internal/provision, internal/release; no unit changed class. Give a verdict per envelope per AGENTS.md "The census": does the change let root open, run, query or follow anything new from an input a tenant, an app or a box agent can create, write or name, or weaken a check root relies on?
6. **Tests bite.** applisting_door_test.go, internal/edge/fleetdoor_walk_e2e_test.go, fleetapi and wrapper tests: would each fail without the change? (The author checked the provision, walkshare and e2e tests by disabling the hook, the walkshare change and the fleetapi declaration in turn.)

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). Then the census verdict per envelope. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not run the full test suites.
