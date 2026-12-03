# Build brief: sqlite-integrity-safe

You implement a small, safe slice split out of the sqlite-integrity-1
design. Worktree: `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe`
(branch `sqlite-integrity-safe`, from origin/main 991bbe800). Work only
there. Read `AGENTS.md` first (Build & test, Stopping rules, Rules this
repo has paid for).

Design source (read from the other branch, do not check it out):
`git show origin/sqlite-integrity-1:docs/superpowers/specs/2026-12-03-sqlite-integrity-1-design.md`
(spec rev 2; §5.1's ltx part, §5.2-5.4, §7's "Box drill" wording) and the
review findings `git show origin/sqlite-integrity-1:docs/superpowers/reviews/CODEX-FINDINGS-sqlite-integrity-1-R1.md`
and `...-R2.md`. Paul's rulings: amadan discussion #1673.

## Build exactly this

1. **ltx: a truncated file can never panic, and premature end is
   classified in ONE place.** Today an LTX file cut within its last 8
   bytes panics `third_party/ltx/decoder.go` (~line 83, negative slice
   bound in Close) inside a restore goroutine, crashing the process
   (agent on wake, console on seed, drill). Fix it. Enforce the
   invariant "only the decoded zero-page terminator ends a page block
   normally; every other early end of input is `io.ErrUnexpectedEOF`;
   other errors (transport) are preserved unchanged" at the decoder's
   input boundary, so it covers the page header, page data, page index
   (R2 P1-5: a cut right after the index terminator, before the 8-byte
   index size), and trailer reads. Do not change the drill's
   classification (`internal/ops/hibernate_verify.go` restoreFailed vs
   restoreUnavailable): that is out of scope (moved to a follow-up).
   Keep the fork diff minimal; record the patch where the fork records
   its patches (see how commit 3085a0bf2 documented its two fixes).
   Test: a cut-at-every-byte sweep over a real multi-page LTX file,
   through both the decoder and `ltx.NewCompactor` (it returns
   `(*Compactor, error)`), asserting no panic and
   `errors.Is(err, io.ErrUnexpectedEOF)` for every strict prefix, and a
   reader that returns a non-EOF error mid-file keeps that error.
   Then one restore-path witness through the real lease restore code
   showing a truncated object returns an error rather than crashing.
2. **S2b: the box drill never counts unknown freshness as current.**
   `internal/ops/litestream.go` RestoreVerify and
   `internal/ops/freshness.go`, per spec §5.2-5.3: a lower counter on a
   recently written source is unknown ("behind a recent write"), not ok;
   WAL-mode sources (header bytes 18 and 19 both 2) with a level/ahead
   counter are unknown; rollback-journal level/ahead is current. Each
   line says restore result and freshness; the summary counts current
   and could-not-judge separately. Exit status unchanged (non-zero only
   on failed restore or STALE). Update the existing DELETE-journal
   recent-lag assertion in `internal/ops/ops_test.go` (~459-525) to
   unknown; keep the equal-counter assertion. Check the hibernate drill
   (`hibernate_verify.go` ~767-797) maps the new unknowns correctly.
3. **S2d:** rewrite RestoreVerify's stale PrivateTmp doc comment
   (scratch is on disk via `TMPDIR=%C/carlos-verify`; still one copy at a
   time because restored bytes are charged to the unit's memory as page
   cache).

Use the box-drill wording from spec §7 as placeholder text, and put
every new or changed output string in one list in your final report:
it goes through copy review before merge.

## Rules

- TDD. Tests go through the real code paths (production-wired), not
  re-implementations. Zero new S3 requests; say so with evidence.
- Commit per logical step, subject under 80 chars, trailer
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Check
  `git config user.email` is `claude~paul@keymail.dev` first. Push with
  `git push origin sqlite-integrity-safe` (no -u). A packed-refs.lock
  error after push is a known stale lock; verify with
  `git ls-remote origin refs/heads/sqlite-integrity-safe`.
- Verify: `gofmt -l` on changed files; `go vet` and targeted
  `go test -count=1` on `./third_party/ltx/... ./internal/ops/
  ./internal/lease/` (use -run where slow); cross-compile
  `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`,
  `GOOS=linux GOARCH=arm64 go build ./...`. Leave GOCACHE at its
  default. Go commands may need the sandbox off ("read-only file
  system" is the tell). Do not run the full suite.
- No AWS, no S3, no servers, no `pkill`, no glob deletes; scratch under
  `$TMPDIR`, removed after. Do not touch the main checkout or the
  sqlite-integrity-1 worktree. No codex or other model reviewers.

Final report: commits (sha + subject), test commands and results, the
string list, anything you could not do.
