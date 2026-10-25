# Offline move trim T1: drop the staged replica in parallel

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The first wake after an offline move deletes the 270-305 staged keys under `moves/<host>/` with bounded parallelism instead of one `DeleteObject` at a time, still before the app starts.

**Architecture:** Only `(*ExecBackend).dropStagedReplica` in `internal/activator/backend_exec.go` changes. It keeps its signature and its one caller (`Restore`, after a clean restore of a copy promoted on this call). The loop becomes a fixed pool of workers fed the same keys; the function returns only when every delete has returned, so the wake still does nothing more until the drop is over.

**Tech Stack:** Go, `lease.MirrorStore`.

**Spec:** `docs/superpowers/notes/offline-move-pause-trim.md` §4, item "T1a"; row T1 of `docs/superpowers/plans/2026-10-25-claims-cleanup.md`.

## Global Constraints

- Same keys: exactly the keys of the `staged` map `promoteStagedReplica` returned, each deleted once with `b.Mirror.Delete(ctx, b.Cfg.Bucket, key)`. Today's code deletes by key, not by version id; that stays.
- Same failure semantics as the serial loop: best-effort. A failed delete is ignored, does not stop or cancel the other deletes, is not returned, and does not fail the wake. A leftover staged key is storage, not correctness (the existing comment), and the next landing or promotion owns it.
- Order: none. The serial loop ranges over a Go map, whose order is unspecified and randomised per run, so no caller can depend on it.
- Bound: the promotion's own worker count, `lease.DefaultMirrorWorkers` (8), or the store's `lease.MirrorConcurrency` answer (floored at 1), matching `lease.mirrorWorkers`. Never more workers than keys.
- Do not edit `internal/lease/mirror.go` (changed on self-serve-moves-2 and -3).
- No user-facing string changes.

## Review Focus

- A store whose `Delete` fails for one key: every other key is still deleted and the wake still succeeds (Task 1 test).
- A store that answers `MirrorWorkers() == 1`: strictly serial, as before (Task 1 test, bound assertion).
- The drop must finish before `Restore` returns, or the app could start with staging present and "staging wins" could put an old copy back after a crash (Task 1 test: no delete in flight once the call returns).
- An empty or nil `staged` map: no goroutines, no calls (caller already guards `len(promoted) > 0`; the function handles it anyway).
- A cancelled ctx: each key is still handed to `Delete` with that ctx, as the serial loop did.

---

### Task 1: Parallel drop with the promotion's bound

**Files:**
- Modify: `internal/activator/backend_exec.go` (`dropStagedReplica`)
- Test: `internal/activator/dropstaged_test.go` (new)

**Interfaces:**
- Consumes: `lease.MirrorStore`, `lease.MirrorConcurrency`, `lease.DefaultMirrorWorkers`.
- Produces: `func (b *ExecBackend) dropStagedReplica(ctx context.Context, staged map[string]lease.MirrorObject)` (unchanged signature) and `func dropWorkers(m lease.MirrorStore, n int) int`.

- [ ] **Step 1: Write the failing tests** in `dropstaged_test.go` with a counting store wrapping `fakeMirrorStore` (in-flight counter with max, a delay per delete, a key set that fails, a record of every key deleted):
  - `TestDropStagedReplicaDeletesEveryStagedKeyInParallel`: 300 staged keys plus one unrelated key under `instances/`; after the call every staged key is gone, each deleted exactly once, the unrelated key remains, max in flight is > 1 and <= `lease.DefaultMirrorWorkers`, and in-flight is 0 when the call returns.
  - `TestDropStagedReplicaHonoursTheStoresConcurrency`: a store answering `MirrorWorkers() == 1` sees max in flight 1; one answering 3 sees at most 3.
  - `TestDropStagedReplicaFailureIsBestEffort`: one key's delete fails; every other key is deleted, the failing key is attempted exactly once and stays, and the call returns normally.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/activator/ -run TestDropStagedReplica -count=1`. Expected: FAIL on the in-flight > 1 assertion (serial loop).
- [ ] **Step 3: Implement** `dropWorkers` (the `mirrorWorkers` rule, capped at n) and the worker pool in `dropStagedReplica`: collect keys, feed a channel, `sync.WaitGroup`, errors dropped, no cancellation.
- [ ] **Step 4: Run** the Step 2 command plus `-run 'Staged|Promot|Boomerang'`. Expected: PASS.
- [ ] **Step 5: Commit.**

### Task 2: Gates, census, push

**Files:** census overlay files only if `TestPlan14RootReadCensus` fails.

- [ ] **Step 1:** `go build ./...`, `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`, `go vet ./internal/activator/`, `gofmt -l internal/activator`, `nice -n 19 go test -race ./internal/activator/ -count=1`. Expected: all clean.
- [ ] **Step 2:** `nice -n 19 go test ./internal/provision/ -run TestPlan14RootReadCensus -count=1`. If it fails: `make census-card`; a CLAIMS file; `make census-propose NAME=offline-move-trim-t1 CLAIMS=<file>`. If the card shows a decision class (`reads`, `new`, `removed`, `other`), stop and report.
- [ ] **Step 3:** Commit, push to origin, `amadan ci status carlos/platform -branch offline-move-trim-t1`. No merge, no review request.
