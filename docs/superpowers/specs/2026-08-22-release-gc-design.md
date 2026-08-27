# Release GC — ambient collection of the on-box version store

**Date:** 2026-08-22
**Issue:** #221 (adopt never garbage-collects /opt/carlos/versions — tito IE
box hit 97% disk and wedged)
**Status:** approved by Paul 2026-08-22 (brainstorming session)

## 1. Problem

Nothing has ever deleted a staged binary under `/opt/carlos/versions`. Every
version a box has ever adopted stays on its disk forever.

The tito IE box (`i-025a0b70f3d93304d`, 40 GB root) accumulated ~900 release
directories at ~40 MB each — ~35 GB, spanning console, titogo, vitogo and
keymail. Disk reached **97% / 1.4 GB free** and the box wedged twice: an SSM
document-worker crash (`ipc messaging received timeout signal`) on 2026-08-16
21:17Z, then on 2026-08-17 17:31Z a full userspace wedge with console, the
titogo edge (Tito production) and keymail all timing out while EC2 status
checks stayed green. No OOM in the kernel log; memory was fine and CPU credits
nearly full. A reboot at ~18:00Z recovered it, and a manual sweep (delete only
what `live/*` does not reference, older than 14 days) brought it back to
30.7 GB free — `disk` reading 0.267 in `status/boxes/betty-fossicking.json`.

The graveyard is the illness. The manual sweep is a bandage, and every
long-lived CARLOS box grows the same pile: the flagship box `annie-welding`
carries 8.7 GB used of 20 GB with only 1.5 GB of that under `/data`, so ~6.4 GB
sits outside it — `/opt/carlos` and journald.

**The existing retention feature does not help.** `internal/host/retention.go`
(issue #136) sweeps the *bucket*: it deletes `releases/` objects, is opt-in per
app via a retention record (`ret == nil` → skip), and never touches local
disk. The on-box store has no counterpart at all. The two are complementary,
not substitutes: pruning a version from the bucket does not reclaim the box
byte that is actually full.

Detection was not the gap. `DiskFrac` measures `statfs(dataDir())`, and on both
boxes `/data` sits on the root volume (`/dev/nvme0n1p1`), so the 97% *was*
visible to the 0.90 disk alert rule; `alerts/boxes/betty-fossicking.json` shows
`disk` not firing with `fired_at` zeroed, which is exactly what `Evaluate`
writes when a rule clears. The alert most likely fired and reached nobody.
Delivery is a separate question — see §11.

## 2. Shape of the feature

- A **local, ambient sweep** in the root `carlos adopt` full pass deletes
  staged binaries nothing references.
- The selector is a pure function over the filesystem and the registry. It
  needs **no bucket, no release key, no network** — so it still works on a box
  that has lost its credentials, which is a box especially likely to be full.
- An operator verb, `carlos ops gc [-dry-run]`, previews or forces one sweep.
- The safety set (§4) always wins: anything a `live/` symlink resolves to,
  anything the registry pins, and anything staged recently is never deleted.

## 3. Ruling — the version store is a cache

**Ruling (Paul, this session):** `/opt/carlos/versions` is a **disposable
cache of the bucket**, not a local rollback archive.

`ensureStaged` (`internal/release/adopt.go:932`) re-downloads any missing
version from the bucket and verifies its sha256 before staging, so a deleted
local copy costs a ~40 MB re-fetch, not a lost rollback. The bucket is the
source of truth for release history; retention policy for *history* is issue
#136's job and is expressed there in versions kept (`KeepFloor` 20). This
design deliberately does **not** mirror that number. On-box retention is
expressed as *referenced or recent*, which is a different question with a
different answer, and conflating them is what would leave 20 × 40 MB × N apps
on every box forever.

Accepted costs, recorded so they are not rediscovered as bugs:

- A rollback to a version older than the route's `PrevVersion` re-downloads
  before it cuts over — seconds, not minutes, and only on the first box.
- A cold wake during an S3 outage may miss a local copy it would otherwise
  have had. `PrevVersion` pinning (§4) keeps the two versions that matter.
- With #136's bucket retention active for an app, a rollback beyond the
  route's `PrevVersion` may find no copy in the BUCKET either — the local
  cache was collected here and the bucket object pruned there. The failure
  is clean (`ensureStaged` reports a download error; nothing is pointed
  live), but it is a consequence of running both retentions, recorded here
  so it is met as a known cost rather than discovered as a bug.

## 4. Selection engine

New file `internal/release/gc.go`, a deliberate sibling to `prune.go` so the
bucket-side and box-side selectors read as a pair and share a posture.

```go
// Collectable is one staged file the sweep may remove: its absolute path
// and the bytes it occupies, so a dry-run totals them without a second
// stat pass.
type Collectable struct {
        Path  string
        Bytes int64
}

// GCEligible returns the staged files under <opt>/versions safe to delete,
// oldest first — a deterministic order, so two dry-runs of an unchanged
// box print the same list.
func GCEligible(optDir string, routes []registry.Route, now time.Time,
        grace time.Duration) ([]Collectable, error)
```

### What is protected

1. **Everything `<opt>/live/*` resolves to.** Every entry in `live/` is read
   with `os.Readlink` (never `filepath.EvalSymlinks` — a dangling link must not
   error the sweep), resolved against `liveDir` if relative, cleaned, and
   pinned. This covers systemd-unit routes (`caps/render.go:23` bakes
   `ExecStart=/opt/carlos/live/%i`), exec-backed children
   (`activator/backend_exec.go:486` execs the same link), cold-wake
   materialization (`release/materialize.go:52`), and the alias links adoption
   mints that nothing ever execs (`adopt.go:506`).
2. **Registry pins.** For every route, `VersionPath(optDir, RouteAccount(rt),
   rt.Version, rt.App)` and the same for `rt.PrevVersion` — the identical
   construction `retentionPass` already builds for `PruneEligible`'s
   `alsoProtected`, so the box's two sweeps pin the same set by the same rule.
3. **The grace window** (default 24h): any file whose mtime falls inside it
   survives regardless of references. This is the race guard. `ensureStaged`
   writes the binary *before* the symlink is swapped, so a sweep landing in
   that gap would otherwise delete the version it is about to point at.

**The load-bearing assumption is verified by construction:** `StageArtifact`
has exactly one caller (`ensureStaged`, `adopt.go:984`), and all three
execution paths resolve `live/<host>`. Nothing in the tree execs a
`versions/` path directly.

### What is deleted

Leaf-scoped, always: the binary at `versions/<ver>/<app>` (ops account) or
`versions/<ver>/<acct>/<app>`, plus its `.manifest.json` sibling
(`versions.go:158`). **Never the `<ver>` directory wholesale** — version
strings are caller-chosen and two accounts can each hold a different `v1`
(`VersionPath`'s own doc). Empty `<acct>` and `<ver>` directories are then
removed with `os.Remove`, never `os.RemoveAll`, so a directory that still
holds another account's binary survives by construction rather than by a
check that could be wrong.

`/opt/carlos/carlos` — the platform binary itself — is not under `versions/`
and is never a candidate.

### Posture

**Fail closed, exactly like `prune.go`.** Any error listing `live/`, reading
the registry, or walking `versions/` aborts the whole selection and deletes
nothing. "Collect what we could see" is the bug this posture exists to
prevent: a `live/` that fails to list would otherwise read as "nothing is
referenced".

A dangling `live/` link protects nothing (its target is already gone) and is
logged — a broken route is worth naming, and this sweep is the one pass
positioned to notice.

## 5. Where it runs

Inside `RunAdopt`'s **full pass only** — so the hourly `carlos-adopt.timer`
and the `carlos-adopt.path` trigger — and **immediately BEFORE `release.Pass`**,
not after it.

The ordering is load-bearing, and the repo has already paid for the rule once:
`release.Pass` ends in `log.Fatalf`, so nothing after it runs on a box whose
adoption fails. `restartPass` sits before it for exactly this reason ("a box
with an unstageable release would otherwise never reach this line — and a
wedged instance is most worth cycling precisely on a box where something else
is already wrong"). GC inherits the argument in a stronger form: **a full disk
is itself a cause of staging failure**, so collecting after the pass would skip
the sweep precisely on the boxes that need it most — the failure mode this
whole design exists to end.

Running first also means the pass downloads into reclaimed space rather than
competing with the graveyard for it. Nothing is lost by the earlier registry
read: a version adoption is about to stage does not exist on disk yet, and one
staged by an earlier pass is already protected by `live/`, by a registry pin,
or by the grace window.

Explicitly **not** on `-stage-only` (agent-requested, sits on a cold wake's
critical path), `-config-only`, or `-restart-only`. Those flags exist because
a per-write path trigger must not run unrelated convergence work; a request to
cycle one app's processes must not sweep the disk either.

It must run as root. The sandboxed `carlos-edge.service` runs with
`ProtectSystem=strict` and `ReadWritePaths=/data /run/carlos`, so the agent
process cannot unlink under `/opt/carlos` — the same constraint that makes
release staging relay to `carlos-stage.path` (`agent.go:376`). This is why GC
cannot live beside `retentionPass`, which runs in that sandboxed process, even
though the two are conceptually siblings.

Per-error isolation follows `retentionPass`: a failure is logged and the sweep
continues; a partial sweep leaves the remainder for the next tick. GC never
fails the adoption pass — a box that cannot collect must still converge.

## 6. Operator verb

```
carlos ops gc [-dry-run] [-grace 24h] [-registry /data/registry.db]
```

Prints each eligible file with its size and a byte total, then deletes unless
`-dry-run`. It sits in the existing `ops` sub-verb structure beside
`litestream` and `restore-verify`, and stays off the top level deliberately:
that namespace is member vocabulary, and this is a box verb like `adopt`.

Like `-restart-only`, it needs **no release key and no store** — a box whose
credentials have rotted must still be collectable. `-dry-run` is what makes
the first fleet-wide rollout safe to watch (§10).

## 7. Invariants restated

- A version any `live/` symlink resolves to is never deleted.
- A version in any route's `Version` or `PrevVersion` is never deleted.
- A file staged within the grace window is never deleted.
- A `<ver>` or `<acct>` directory is removed only when already empty.
- Any error in selection deletes nothing at all.
- GC touches no bucket object and requires no key or network.
- GC never fails the adoption pass that hosts it.

## 8. Error handling summary

| Condition | Behaviour |
|---|---|
| `live/` unreadable | abort selection, delete nothing, log |
| registry unreadable | abort selection, delete nothing, log |
| dangling `live/` link | protects nothing, logged as a broken route |
| one unlink fails | log, continue with the rest, retry next tick |
| `versions/` absent | no-op, not an error (a box that never adopted) |
| GC fails entirely | logged; adoption pass still reports success |

## 9. Testing

TDD, table-driven, against a temp `optDir` — never `/opt`.
`internal/release/gc_test.go`:

- a `live/` symlink protects its target, in both path layouts
- `Version` and `PrevVersion` each protect
- grace protects a just-staged binary with no symlink yet (the `ensureStaged`
  race, the case most likely to cost a production route)
- the `.manifest.json` sibling is collected with its binary, never alone
- account A's `v1` collected leaves account B's `v1` intact
- empty `<ver>`/`<acct>` dirs removed; a dir holding another account's binary
  kept
- unreadable `live/` → error, nothing deleted
- dangling `live/` link → no crash, no protection, logged
- relative and absolute symlink targets both resolve
- byte total matches what was actually removed

Plus: an `internal/host` test that the full pass sweeps and the three
restricted modes do not, and a CLI test for `-dry-run` output listing without
deleting.

## 10. Rollout

1. Full gate green: `go build ./...`, `go vet ./...`, `go test ./... -count=1`,
   `gofmt -l` clean on touched files.
2. PR (never a local merge to `main`).
3. Deploy the platform binary to both boxes.
4. `carlos ops gc -dry-run` on tito **and** flagship, **immediately after
   each box's binary lands** — the ambient sweep arms the moment the
   platform binary rolls: the hourly `carlos-adopt.timer` and any
   serial-bump-driven `carlos-adopt.path` fire will sweep without waiting
   for anyone, so "read both lists before anything is deleted" is only
   achievable in the minutes between the roll and the first trigger. Run
   the dry-run as the next command after each deploy, before any promote
   (a promote bumps the serial and can fire the path unit). If a longer
   read window is wanted, `systemctl stop carlos-adopt.timer` for the
   duration — noting that the path trigger stays armed, so the window
   still closes on the first console-mediated write — and start it again
   after. Tito's list is the empirical check on §4's assumption, since its
   graveyard is already hand-swept and the remainder should be almost
   entirely pinned.
   **Tito pre-roll check — two registries.** `gcPass` reads only
   `/data/registry.db` (the platform registry), but the box also runs
   `/data/titogo/registry.db` (the titogo daemon's, mirrored by
   route-sync). Before the roll, confirm (a) route-sync mirrors the titogo
   routes' `Version`/`PrevVersion` into the registry GC reads, and (b) no
   second adopt pass sweeps the same `/opt/carlos` against a different pin
   set. A miss is bounded — live links still protect every running
   version, so only rollback locality (`PrevVersion` re-download) is lost —
   and the step-4 dry-run on tito is the empirical check: a titogo route's
   `PrevVersion` appearing in the eligible list is the tell.
5. Let the hourly timer take it from there; re-read `disk_free_bytes` in each
   box's status snapshot the next day.

Expected: flagship reclaims a share of the ~6.4 GB currently outside `/data`;
tito holds flat near 30 GB free instead of climbing back toward 97%.

## 11. Non-goals

- **Alert delivery.** The 0.90 disk rule appears to have fired into a void
  during the incident. That is configuration (is a webhook set, is anyone
  reading it), not code, and it is Paul's to check — but it is the reason a
  35 GB graveyard grew unremarked for months, so it should not be lost.
- **Making bucket retention opt-out.** #136's records are opt-in per app;
  tito's apps had none. Worth revisiting, separately.
- **A remote or member-facing `gc`.** The ambient sweep keeps disk flat
  without anyone typing anything; a console door and serial-bump plumbing for
  a box-housekeeping verb is not earned yet.
- **Version-store telemetry** in the box snapshot. `DiskFrac` already
  registered this incident. Another metric does not fix delivery.
