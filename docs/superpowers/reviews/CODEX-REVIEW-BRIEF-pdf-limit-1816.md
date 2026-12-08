# Review brief: branch pdf-limit-1816 (#1816 PDF limiter per app), round 1 of 3

Repo carlos/platform, branch `pdf-limit-1816`, commit bac6b217d32385b5963d9f71c8ae99e71ccac909.
Under review: the diff `origin/main...pdf-limit-1816` (merge base e531ca1ea).
Authorities, MERGED on main: `docs/superpowers/specs/2026-11-02-pdf-service-design.md`
(sections 6.1 and 6.3), `docs/superpowers/plans/2026-11-03-pdf-service.md`,
discussion #1816 (quoted below). Do not review against unmerged branches.

You are an independent reviewer. Read the diff, then the code it touches
(`internal/console/pdflimit.go`, `apipdf.go`, `apisystem.go`,
`meteredlimits.go`, `pdf_copy.go`, root `system.go`, `apimode.go`), and
check every claim below against that code.

## The ask (#1816)

The console's PDF admission limiter defaulted to 4 renders in flight PER
ACCOUNT. An account running several apps got 4 in total across them, and
a 30 s burst produced 429s. Asked:
1. In-flight limits per APP, with an optional per-account cap.
2. The effective limits visible (CLI or console), and a sizing guide.
3. Engine 400/409 mapped to clear errors that say whose fault it is;
   429 + Retry-After kept for the console's own admission.

## What the branch does

- `CARLOS_PDF_LIMITS` = `app_inflight,per_minute,burst,total_inflight[,account_inflight]`.
  Default `4,60,20,16,8`. Five numbers: fifth 0 = no account cap. Four
  numbers (every value set before this change): the first number caps
  each app AND the account, so an existing operator setting admits
  exactly what it did before. Rate and burst stay per account.
- Refusal order: deployment total (503) -> app (429 busy_app) -> account
  (429 busy_account) -> rate (429). A refusal spends no slot or token.
- Engine 400/409/503: body replaced by the door's JSON error with the
  engine's reason (folded to one line, controls dropped, 500 chars);
  503 gains `Retry-After: 2`. Other statuses pass through unchanged.
- `GET /api/cli/system/pdf` gains `limits` and `running`; the CLI prints
  them when present (older consoles omit them).
- The census envelope `.` is re-pinned (root package `system.go`,
  `apimode.go`: CLI printing only). Card:
  `docs/superpowers/notes/census-proposal-pdf-limit-1816.md`.

Engine facts the design relies on (Gotenberg 8.39.0, the image pdf-host
pins; read from source at tag v8.39.0): Chromium runs 6 conversions at
once (`--chromium-max-concurrency` default 6) with an unbounded queue;
LibreOffice 1 at a time; 400 = bad input, 409 = the rendered page or its
resources failed (main page HTTP status, resource status, console
exceptions), 503 = Chromium crashed / queue full / restarting / timeout.

## Fixed: do not re-argue

- Rate stays per account (the plan cap and fair use are account budgets).
- The four-number compatibility rule above.
- Copy wording is under a separate human copy review; do not review prose.

## What to check

1. Limiter correctness under concurrency: counts never go negative or
   leak; `release` idempotent; a released app entry is removed; the idle
   sweep never deletes an account with requests in flight, and a release
   after a sweep cannot corrupt a newer entry for the same account.
2. App identity: is the `app` passed to `acquire` the authenticated app
   from `apiAccountApp`, scoped by account, so one account cannot
   consume another's slots or dodge its own limits by naming apps?
3. Engine error rewrite: reading the error body inside ModifyResponse
   (bounded? under the idle watchdog? body closed?), headers (no stale
   Content-Length/Content-Disposition), the row's outcome and status,
   the slot released. Could a 2xx or a streamed PDF ever be rewritten?
   Could a 503 from the engine be confused with the door's own 503?
4. Parse/settle: every invalid value refused at startup with the same
   error; zero Config gives defaults; no value an operator set today
   changes meaning.
5. The status door: operator-gated as before; `limits` read safely
   (the limiter's limits are immutable after construction?).
6. Census: the root-package change reaches nothing root reads; verdict
   on envelope `.` (approve/reject with the lines read).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). Then the census verdict for envelope `.`. End with exactly one
verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` on
`./internal/console` PDF tests is fine).
