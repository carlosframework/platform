# The floor names a release: approved copy

approved by delegated Luna pass on Paul's standing rule, 2026-11-05 (gpt-6-luna, `codex exec -s read-only`). Pass 1: every string approved as drafted except the README's new paragraph, rewritten by Luna. Pass 2, after Astra r1 restricted raise-floor to the running console's release: C14 (now names SHA=<tag>, Astra r1 P2-3) approved; R3 and the README paragraph rewritten by Luna. R10 was removed. Pass 3, after Astra r2: R14 (a grafted checkout) rewritten by Luna. All applied verbatim. Placeholders are in angle brackets. Design: docs/superpowers/specs/2026-11-05-hosts-floor-names-a-release-design.md.

## Strings

C14 (`console hosts-used activate`, a console that isn't a release build, before anything is written):
This console isn't a release build, so the history's floor can't name a release. Build it from a release tag with make build-console SHA=<tag>, then run this again.

`console hosts-used raise-floor`:
R1  <name> isn't a release tag. Name one like v0.34.4.
R2  This console isn't a release build, so it can't vouch for a release. Run this with a release console.
R3  This console is <build>, not <release>. Run this with the <release> console. Its stamped commit identifies the commit for that release.
R4  The hostname history has no floor yet. Completing the history writes one.
R5  The floor already names a release, <version>.
R6  The floor doesn't name a full commit, so the checkout can't show that <release> contains it.
R7  The checkout has no tag <release>. Fetch the platform repo's tags, then run this again.
R8  The checkout doesn't have commit <commit>. Fetch the platform repo, then run this again.
R9  The checkout's tag <release> names <tag commit>, but this console was built from <commit>.
R11 <release> doesn't contain the floor's commit, <commit>. Name a later release.
R12 The floor changed while this ran. Run this again.
R13 The hostname history's floor is now <release> (<commit>). It was <old version> (<old commit>).
R14 The checkout has a grafts file, which changes Git's commit history. Ancestry checks in this checkout cannot be trusted. Use a fresh clone of the platform repository.

B11 (`carlos accounts migrate` against a floor that names only a commit):
the hostname history's floor, <floor version>, names a commit and not a release, so this carlos can't tell whether it is at or above it. give the floor a release with console hosts-used raise-floor, then run this again.

N9, appended to the console binary's usage line:
hosts-used raise-floor -release <vX.Y.Z> -checkout <dir>

README, "Releasing the platform" step 2, last sentence:
`console hosts-used activate` refuses a console that isn't a release build or doesn't name a full commit.

README, "The history's floor", replacing "Completing refuses a console that doesn't name its commit.":
Completing refuses a console that isn't a release build or doesn't name its commit.

README, "The history's floor", new paragraph (Luna's pass 2 rewrite):
A floor written by a console that wasn't a release names only a commit. `carlos accounts migrate` can't tell whether a release contains a commit, so it refuses every release. Give the floor a release: with the deployment bucket's credentials and the vX.Y.Z release console, run `console hosts-used raise-floor -release vX.Y.Z -checkout <checkout>` in a platform checkout with its tags fetched. It accepts only the running console's release. The console's stamped commit identifies its source commit, and the checkout's tag must agree; a local tag alone isn't trusted because it can be moved. It checks that this commit contains the floor's commit, then writes the release and commit as the floor. Builds older than that release are refused from then on, so roll it out to every console and box first.

## Luna's replies, whole

Pass 1:

```
C14 APPROVE
R1 APPROVE
R2 APPROVE
R3 APPROVE
R4 APPROVE
R5 APPROVE
R6 APPROVE
R7 APPROVE
R8 APPROVE
R9 APPROVE
R10 APPROVE
R11 APPROVE
R12 APPROVE
R13 APPROVE
B11 APPROVE
N9 APPROVE
README step 2 APPROVE
README floor sentence APPROVE
README new paragraph REWRITE: A floor written by a console that wasn't a release names only a commit. `carlos accounts migrate` can't tell whether a release contains a commit, so it refuses every release. Give the floor the oldest release that contains the commit. In a platform checkout with its tags fetched, `git tag --contains <commit>` lists tags that contain it; choose the oldest release by version. Then, with the deployment bucket's credentials and a release console at that release or later, run `console hosts-used raise-floor -release vX.Y.Z -checkout <checkout>`. It checks that the release contains the floor's commit and writes the release and its commit as the floor.
```

Pass 2:

```
C14 APPROVE
R3 REWRITE: This console is <build>, not <release>. Run this with the <release> console. Its stamped commit identifies the commit for that release.
README REWRITE: A floor written by a console that wasn't a release names only a commit. `carlos accounts migrate` can't tell whether a release contains a commit, so it refuses every release. Give the floor a release: with the deployment bucket's credentials and the vX.Y.Z release console, run `console hosts-used raise-floor -release vX.Y.Z -checkout <checkout>` in a platform checkout with its tags fetched. It accepts only the running console's release. The console's stamped commit identifies its source commit, and the checkout's tag must agree; a local tag alone isn't trusted because it can be moved. It checks that this commit contains the floor's commit, then writes the release and commit as the floor. Builds older than that release are refused from then on, so roll it out to every console and box first.
```

Pass 3:

```
R14 REWRITE: The checkout has a grafts file, which changes Git's commit history. Ancestry checks in this checkout cannot be trusted. Use a fresh clone of the platform repository.
```
