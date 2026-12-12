# Brief: replica-hardening-1665 (#1685 fix + #1665 investigation)

Worktree `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/replica-hardening-1665`
(branch `replica-hardening-1665`, from origin/main 2552d7299). Work only
there. Read `AGENTS.md` first (Build & test, Stopping rules, census,
Rules this repo has paid for). Background: amadan discussions #1665,
#1685, #1680, #1443; the merged branch sqlite-integrity-safe (3fd2636,
in releases since v0.46.0); its review files
`docs/superpowers/reviews/CODEX-FINDINGS-sqlite-integrity-safe-R{1,2,3}.md`
and the cut design `git show origin/sqlite-integrity-1:docs/superpowers/specs/2026-12-03-sqlite-integrity-1-design.md` (§12, and its #1665 answer).

## Part A: fix #1685 (build it)

`third_party/ltx` `DecodePage` can return success when the input
returns a non-EOF error in the same Read as the last 4 bytes of a page's
LZ4 frame checksum: inputReader holds the error, LZ4 reports normal
frame EOF, `readLZ4Trailer` accepts it. Fix in ONE place: share
`readFull`'s held-error check with the successful LZ4 frame-completion
path. TDD: extend the guard in `internal/lease/ltxtruncate_test.go` with
a reader that returns a reset at the first page's indexed Offset+Size
and require `errors.Is(err, reset)` from that single `DecodePage` call;
plus a witness at litestream `lastPageMatch` (`third_party/litestream/db.go`
~1676) if reachable without S3. Record the patch where the fork records
patches (go.mod comment, `CARLOS patch` markers). Then `make census-card`
/ `make census-propose NAME=replica-hardening-1665 CLAIMS=<file under
$TMPDIR, deleted after>` and the census tests.

## Part B: investigate #1665 (do NOT build; write a note)

The box-wide replicator (`carlos-litestream.service`,
`/usr/local/bin/litestream`, provisioned at upstream 0.5.15 by
`internal/ops/litestream.go`; a 2026-10 audit found a hand-written
0.3.13 config on the flagship IE box) replicates registry.db, console.db
(every account), unit-backed tenants and route-claimed databases. It
carries neither the #1443 read-lock fix nor the ltx fixes.

Answer, with evidence (file:line in upstream source from the module
cache, `~/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.15` and
`@v0.3.13`, and a local reproduction if feasible without downloads,
servers bound beyond 127.0.0.1, or S3):
1. Exactly which databases it replicates on each kind of box, and which
   litestream version and LTX/WAL format each box actually runs (from
   code; say what only a live box could confirm).
2. Can a restart or stop of that unit while apps write lose frames from
   the replica (the #1443 class: the app's autocheckpoint restarting the
   WAL before litestream copies it)? Under what ordering? Does 0.5.15
   snapshot on startup when it finds a gap (making it safe) or resume
   incrementally?
3. Does the read-lock cancellation bug itself reach the daemon?
4. Options to close what is real, each with blast radius, request
   budget (S3 costs money: no new polling), rollout order (dev first),
   and what it needs from Paul: e.g. build the box-wide binary from our
   pinned fork; start protection (a full snapshot on every start);
   moving these databases onto the embedded writer; doing nothing.
   Recommend one.

Write it to `docs/superpowers/notes/1665-boxwide-litestream.md`, plain
words, under ~150 lines.

## Rules

- Commit per part, subject under 80 chars, trailer
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`; check
  `git config user.email` is `claude~paul@keymail.dev`. Push with
  `git push origin replica-hardening-1665` (no -u); verify with
  `git ls-remote`.
- Verify: gofmt, vet, targeted `go test -count=1` (internal/lease with
  -run for the ltx tests, other ltx consumers: dbdoor, genselect,
  hostbox, dbreads, sim/litestreamfacts), the three cross-builds.
  GOCACHE default. Go may need the sandbox off.
- No AWS, no S3, no live boxes, no `pkill`, no glob deletes; scratch
  under `$TMPDIR`, removed after. No codex or other model reviewers.

Final report: commits, test results, the census card units, and Part
B's answers in five lines plus the recommendation.
