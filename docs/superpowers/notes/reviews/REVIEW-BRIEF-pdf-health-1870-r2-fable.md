# Review brief: branch pdf-health-1870 (#1870), round 2 of 3 (Fable)

Repo carlos/platform, branch `pdf-health-1870`, the commit named in the
reviewer's prompt. Under review: the diff `origin/main..pdf-health-1870`
(base ef59b8396). Authorities: AGENTS.md; the PDF door as merged on main
(`internal/console/apipdf.go`, `pdflimit.go`, `planpdf.go`,
`pdfrenders.go`, `docs/site/pdfs.md`); discussion #1870 (the ask). This
is the branch's one whole-branch review (AGENTS.md "Stopping rules" 3),
and also the census review for the root envelope `.`
(`docs/superpowers/notes/census-proposal-pdf-health-1870.md`).

You are an independent reviewer. Read the diff, then the code it touches
and what it reaches, and check every claim against that code.

## What the branch does

1. `GET` and `POST /api/cli/apps/{account}/{app}/pdf/health`
   (`internal/console/apipdfhealth.go`, `routedecls.go`): Service role,
   then `apiAccountApp`, exactly as a render. It must spend no admission
   slot, no rate token, no plan allowance (`pdf_renders_month`), and write
   no `pdf_renders` row. Answers 200 JSON
   `{"door":"ok","engine":"ok"|"not_answering"|"not_configured"[,"error"]}`.
   The engine is asked through the existing `systemPDFEngineStatus`,
   shared and cached for 10 s (`pdfEngineCheck`, held on `pdfLimiter`),
   bounded at 3 s, detached from the caller's context.
2. Refused `pdf_renders` rows carry `reason` (new column, added by the
   `migratePDFRendersReason` step, `TEXT NOT NULL DEFAULT ''`), and an
   unknown-route refusal stores the requested route, cleaned and capped
   (`pdfRequestedRoute`).
3. `GET /api/cli/system/pdf` adds `refused_by_reason_24h` and
   `refused_by_app_24h` (top 10); `carlos system pdf status` prints them
   and gains `--json` (root package: `system.go`, `system_pdf_api.go`,
   `system_pdf_copy.go`).

## Fixed: do not re-argue

- All user-facing strings were approved verbatim by Paul's copy review
  (jnnd2v22rdqy67jnak72eyze3a). Report wrong behaviour, not wording.
- 200 even when the engine is down is deliberate: Tito Go's probe treats
  a JSON 404 as "door reachable", and the brief asks for compatibility.
- Auth refusals (401 role gate, 403, the byte-identical 404) are
  answered before the door and record no row, as on main. Do not ask
  for them to be recorded.

## What to check

1. Authentication parity: can any caller reach the health answer (or the
   engine) with less than a render needs? Linked apps, demo apps, an
   app-bound credential for another app, a token for another account.
   Does the more specific mux pattern leave any route-allowlist bypass in
   the `{route...}` door (escaped paths, `health/`, `%68ealth`)?
2. Cost: is there any path where the health check takes a limiter slot
   or token, calls `pdfPlanCheck`, or records a row? Can it be used to
   load the engine (concurrency, the cache, the 3 s bound, waiters on a
   cancelled context, a panic in the probe)?
3. `pdfEngineCheck`: races (run its test under `-race` if you can, the
   package only), stale or wrong answers (address changes, clock), a
   waiter that never wakes.
4. Reasons: every refusal path in `handleAPIPDF` sets the right reason,
   and no non-refused row keeps one (abort after a refusal, the
   ErrorHandler's too-large path, the watchdog).
5. Stored route: can caller-chosen text reach an operator's terminal
   with control characters, or grow rows without bound? Is anything else
   that reads `pdf_renders.route` confused by non-allowlisted values?
6. Migration: safe on a live console with existing rows; an older console
   rolled back to still inserts; the claims-mode store gate
   (`store_gate.go`) still accepts the INSERT; the breakdown queries'
   cost on 90 days of rows (indexes).
7. CLI: an older console (no breakdown fields) still prints as before;
   `--json` prints the console's answer.
8. Census, root envelope `.`: the root package change is CLI-only
   (`carlos system pdf status`). Give the verdict the card asks for. The
   record-write census re-pins `routeDecls` and `linkedPolicies`
   (`internal/provision/pdf_health_1870_census_test.go`); confirm no
   record write is added.

## Round 2 (Fable, the second reviewer)

Earlier rounds: Astra round 1, `ASTRA-FINDINGS-pdf-health-1870-r1.md`
(no P1; two P2s fixed, with Astra's scoped fix check confirming them;
census APPROVE, recorded on #280). This round is the whole-branch Fable
review the repo needs, beside Astra's, for a non-Paul approval. The
round number counts every earlier review of this change.

First give one line per round-1 P2: resolved, partly, or not. Then add
new findings. The verdict covers everything outstanding. Review the
diff `origin/main..pdf-health-1870` at the commit named in the prompt.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). Then the census verdict for envelope `.` (APPROVE or REJECT,
citing the lines read). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
