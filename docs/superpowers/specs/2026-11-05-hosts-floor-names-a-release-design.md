# The hostname history's floor names a release

Status: approved by Paul 2026-11-05 ("Yes" to fixing the floor check, then a
patch release and roll). Branch `hosts-floor-release`. Amends the floor in
`2026-10-26-nearest-region-without-claims-design.md` §4.

## 1. The bug

`carlos accounts migrate --app rastrillo --to bfu --dry-run` on annie
(v0.34.3) refuses: "this carlos is older than the hostname history's floor,
50c0cb14." Flagship's floor, `control/hosts-used/@floor`, is
`{"version":"50c0cb14","commit":"50c0cb14b429…"}`. The console that completed
flagship's history was rolled by `roll-console.sh`, which stamps the short
sha as the version, so the floor names a commit and no release.
`buildMeetsFloor` accepts a build whose commit is the floor's, or a release at
or above a release floor. A release build is neither, so every release is
refused, though 50c0cb14 is in every release from v0.28.29 on. The v0.34.3
roll checked the console against the floor by hand, because `ship-app.sh`
does not.

A binary has no git history, so "is 50c0cb14 an ancestor of my commit" cannot
be answered at runtime. Only a checkout can answer it.

## 2. The floor checks today

| Check | Compares | Bare-commit floor | Release floor (with commit) |
|---|---|---|---|
| `carlos accounts migrate` (`checkMigrationFloor`) | release versions, or the floor's exact commit | refuses every release | works |
| `roll-console.sh` (carloku-infrastructure) | `merge-base --is-ancestor` in the checkout | works | works (refuses a release with no commit) |
| `ship-app.sh` (release console roll) | nothing | by hand | by hand |

A floor that names a release and the commit its tag names satisfies both
checks that exist. Dev's floor is already one (`v0.33.0`, 8294a520), so only
flagship's is affected.

## 3. Options

1. **Teach the CLI ancestry.** Impossible without a checkout or the forge; a
   network call in a safety check is a new failure mode, and a list of
   "known ancestors" compiled into the binary goes stale.
2. **Relax the CLI for bare-commit floors** (accept any release newer than
   some date, or than the release of the CLI that wrote the floor). Weakens
   the safety check on a guess.
3. **Make the floor name a release** (chosen): change the data, not the
   check. Two parts:
   - `console hosts-used activate` refuses a console that is not a release
     build, so a new floor always names a release and its commit. It cannot
     recur.
   - `console hosts-used raise-floor -release vX.Y.Z -checkout <dir>` gives
     an existing commit floor the release of the console running it, when
     the operator's checkout shows that release contains the commit.

## 4. raise-floor

It accepts only when all hold, and writes nothing otherwise:

- `-release` is a release tag, and it is the release of the console running
  the verb, which is a release build with a full stamped commit;
- the floor exists, names no release, and names a full commit;
- the checkout's `refs/tags/<release>` names (through an annotated tag)
  exactly this console's stamped commit;
- this console's commit contains the floor's commit (`git merge-base
  --is-ancestor`). The answer is the commits' own history (Astra r2): git
  runs with the caller's `GIT_*` environment dropped (`GIT_GRAFT_FILE`,
  `GIT_DIR`, object directories), replace refs off and no commit-graph, and
  a checkout with a grafts file is refused (R14). A commit is looked up
  only as an object name of the checkout's hash format (40 hex for SHA-1,
  64 for SHA-256) and must resolve to itself, so a ref named like one
  cannot stand in for it.

It writes `{"version": "<release>", "commit": "<this console's commit>"}`
with If-Match on the etag it read: a floor changed meanwhile is not
overwritten (the history's conditional-update discipline). It takes no serve
lock and no console database: only `activate` (under the lock) writes the
floor besides it. So it runs where the checkout is, with the deployment
bucket's credentials.

**Only this console's release.** Round 1 allowed an older release named by
the checkout's tag, which would keep the floor exactly where it was (for
flagship, v0.28.29, the oldest of the 31 releases that contain 50c0cb14).
Astra r1 P1-1: a local tag can be moved. With v0.28.28 moved onto 50c0cb14,
both ancestry checks pass and the floor names v0.28.28, which the published
v0.28.28 (without 50c0cb14) then meets. Only the binary's stamped commit
vouches for which commit its own release is, so the verb names that release
and no other. The cost: the floor rises to the release that runs it, and
builds between the commit and that release are refused from then on. Roll
the release everywhere first. Flagship's floor goes to the release carrying
this change, which every flagship box and console runs before it is raised.
A build genuinely older than the floor is still refused by every check.

## 5. The CLI's message

Against a floor that names no release, `carlos accounts migrate` still
refuses every build but the floor's commit, but says what is wrong (B11):
"the hostname history's floor, 50c0cb14, names a commit and not a release,
so this carlos can't tell whether it is at or above it. give the floor a
release with console hosts-used raise-floor, then run this again." B10
("older than the floor … update carlos") stays for a release floor.

## 6. Out of scope

`ship-app.sh` (carloku-infrastructure) still checks no floor; the release
recipe's console roll is the README's, and with a release floor the check is
one version comparison. Left as a follow-up for that repo, named in the
branch description.

## 7. Census and copy

The root binary changes in `accounts_hostsused.go` only (B11, one branch in
`checkMigrationFloor`): census card on the branch, Astra review. The console
package and binary are out of census scope. New strings C14, R1-R13 and B11:
`docs/superpowers/notes/copy/hosts-floor-names-a-release.md`, delegated Luna
pass.
