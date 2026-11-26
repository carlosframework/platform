# Review brief: DPA PDF (slice 2) branch, round 1 of 3

Repo carlos/platform, branch `dpa-pdf`, commit 0552118dc0ed3d01fdcd939b09122ae1ce04ddd4.
Under review: `cc6c77b2..0552118dc0ed3d01fdcd939b09122ae1ce04ddd4`, excluding docs/superpowers/{specs,reviews} and plans other
than the copy deck `docs/superpowers/plans/2026-11-26-dpa-pdf-copy.md`.
Authorities: spec `docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md` rev 5 §3.8
(and §3.3), plan `docs/superpowers/plans/2026-11-26-dpa-pdf.md`, AGENTS.md. Slice 1 is merged.

## Fixed: do not re-argue
- Paul approved the PDF's copy and an HTML mockup of it (2026-11-26).
- Controller rulings and deferred minors: `.superpowers/sdd/2026-11-26-dpa-pdf/progress.md` in
  the worktree (git-ignored). Say which deferred minors should be fixed before merge.

## What to check
1. The trust boundary into the PDF engine: the only raw HTML is the canonical-checked agreement
   body; the logo is a data-URI image of an allow-listed type; nothing in the three HTML files
   can fetch anything; the <base href> cannot be steered.
2. The route's gates and 404s, the acceptance's own ids, the Content-Disposition header, the
   engine client (no proxy, no redirects, deadline, cap, no URL or body in errors or logs).
3. The census and parity edits (an independent Opus reviewer already approved the record-write
   re-pin; confirm nothing else is weakened).
4. Anything that would fail CI.

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

Findings ranked with file:line, failure scenario, fix and fault family; then the deferred-minor
triage. End with READY, READY AFTER FIXES or NOT READY. Do not edit files, spawn reviewers or run
full suites (targeted `go test ./internal/console -run '<name>' -count=1` is fine).
