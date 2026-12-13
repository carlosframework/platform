# Review brief: edge image resize plan 1, Task 2 (image keys and URL signature), round 1 of 3

Repo carlos/platform, branch `design-edge-image-resize`, commit 312f8edffaf897edc3a5864744b9969fa603f6de.
Under review: the diff `f2774e63..312f8edf` (package `internal/imageurl`: `sign.go`, `sign_test.go`, `testdata/sign-vectors.json`, and a shared shape helper touched in `options.go`).
Review package (commit list, stat, full diff with context): `.superpowers/sdd/2026-11-10-edge-image-resize-plan-1-edge/review-f2774e63..312f8edf.diff` in the worktree `/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-edge-image-resize`.
Task requirements: `.superpowers/sdd/2026-11-10-edge-image-resize-plan-1-edge/task-2-brief.md`. Implementer's report: `.superpowers/sdd/2026-11-10-edge-image-resize-plan-1-edge/task-2-report.md` (unverified claims).

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5 (§3, §5) and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md` (Global Constraints, Task 2). Both live on this branch, not yet on main: Paul approved the spec on 2026-11-10 and asked for this build on this branch, so they ARE the authorities for this review. Do not raise their unmerged state as a finding.

You are an independent reviewer. Read the diff, then any code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings R1 to R3 (spec §0, §17). R2: unsigned declared sizes plus signed free options.
- The signature formula as the spec writes it: `s = <kid> "." base64url_nopad( HMAC-SHA256(key, "carlos-img-v1" 0x0A <options without s> 0x0A <source path> 0x0A <raw source query>)[:16] )`. Not bound to the hostname, no expiry, the kid outside the MAC (it only selects the key). A 128-bit truncated tag is the design.
- Key: 32 random bytes and a kid of 8 lowercase base32 chars (5 random bytes), both `crypto/rand`; value `CARLOS_IMAGE_KEY=<kid>.<base64url key>` without padding.

## What to check

1. The MAC input is byte-exact to the formula, the truncation is the first 16 bytes, and the encoding is base64url without padding; the vectors were computed independently (commit body records the Python command) and actually exercise the edge cases the brief lists (raw query with `&` and `%2F`, empty query, trailing-slash source, `h` only, `q=90,f=png`).
2. `Verify` is constant-time in the tag compare (`hmac.Equal`), refuses an unknown kid, a malformed `s` (non-canonical base64url, wrong length, padding), any field containing `\n`, a key whose secret is not 32 bytes, and cannot be tricked into accepting a signature made under a different key (duplicate kids, empty keys list, zero-value Key).
3. Field-boundary ambiguity: can two different (options, source, query) triples produce the same MAC input? (Newline refusal is the guard; check every field is covered, including the raw query.)
4. `NewKey`, `ValidKid`, `ParseKeyValue`: alphabet, lengths, refusal of whitespace, padding, extra dots, non-canonical base64url; no panic on any input; the secret never printed (`String`/`GoString`).
5. The shared `parseSig` change in `options.go` does not loosen Task 1's grammar.
6. Tests verify behaviour (a test that would pass with a broken implementation is a finding).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites (a focused `go test ./internal/imageurl/ -run X -count=1` is fine).
