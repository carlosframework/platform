**Verdict: READY AFTER FIXES.** No P1, one P2, four P3s.

Targeted tests pass at 87d833360: `./internal/console -run 'PDF|MeteredLimits'`, `./cmd/console -run PDF`, root `-run SystemPDF`, `./internal/provision -run Plan14`. The last two needed the sandbox off because the Go cache is read-only inside it.

## P2

**1. Ask item 2 (sizing guide) is missing, and the public limits page now states wrong facts.**
- **Evidence:** `docs/site/pdfs.md:117` still says "Up to 4 requests running at once per account". `docs/site/pdfs.md:145` lists the old `busy_account` sentence, which the door no longer sends. The table has no rows for `pdf.busy_app` or the three new engine errors (`internal/console/pdf_copy.go:13-20`). The commit touches no file under `docs/site/`, and nothing documents the fifth number or how to size against the engine's 6 Chromium conversions.
- **Failure scenario:** an owner with three apps reads "4 per account" while the door admits 4 per app and 8 per account. A client matching the documented 429 text never matches. An operator has no guide for choosing `total_inflight` or `account_inflight`.
- **Fix:** update the `pdfs.md` limits list and refusal table, and add the operator sizing note there or in `infra/modules/pdf-host/README.md`. Amend spec §6 and §6.1, which still say all limits are per account and name `per_account_inflight`. The wording can ride the open copy review; the facts must land with this branch.
- **Fault family:** the docs contract no longer matches the door's behaviour.

## P3

- **Parse accepts values that silently disable a limit** (`pdflimit.go:44-58`). `4,60,20,16,2` makes the app limit unreachable, and `account_inflight` above `total_inflight` is accepted too. A log line at startup would do.
- **One account can now hold half the deployment by default** (`pdflimit.go:26`). With 8 of 16, two accounts can push everyone else to 503, where it took four before. With the fifth number 0, one account-wide credential can fill all 16 across four apps. Worth a line in the sizing guide.
- **Engine 503 and the door's own busy 503 look the same to a client** (`apipdf.go:509-511`, `pdflimit.go:112`). Both carry `Retry-After: 2` and differ only in message text. The row does tell them apart (`engine_error` against `refused`). An engine timeout on a page that always times out invites a retry loop.
- **`pdf_copy.go:5-6` says the #1816 strings are approved**, while the commit message says they are a draft. The comment must be true at merge.

## Checks that passed

1. **Limiter concurrency:** every mutation is under `l.mu`, and `release` is guarded by `sync.Once`. App entries are deleted at zero (`pdflimit.go:144-146`). The sweep deletes only accounts with `inflight == 0`, so no release can outlive its entry or touch a newer one. A refusal stores nothing and spends no token.
2. **App identity:** `app` is the path value, refused for an app-bound credential naming another app (`apicli.go:82`). It is matched exactly against live apps in the authenticated account (`store.go:2240`). Limiter keys nest under `acct.Sqid`, so one account cannot spend another's slots or invent app names.
3. **Engine error rewrite:**
   - Only 400, 409 and 503 are rewritten; a 2xx or a streamed PDF cannot be.
   - The read is capped at 4 KiB and goes through `pdfResponseBody`, so the idle watchdog and client cancellation apply. The body is closed.
   - A read error falls to `ErrorHandler`, which answers 502 or 504 and overwrites the row outcome.
   - `pdfFilterResponseHeaders` has already dropped `Content-Length` and `Content-Encoding`; `Content-Disposition` is deleted and the length reset.
   - The row keeps `engine_error` with the engine's status, and the slot is released by the deferred `release`.
4. **Parse and settle:** every bad shape returns the same `errPDFLimits`, including three or six parts, an empty fifth, negatives, and zero in the first four. A zero `Config` gets the defaults. A four-number value admits exactly what it did before.
5. **Status door:** still behind `apiSystemStatusReader` (`apisystem.go:259`). `limits` is written only in `newPDFLimiter`, so the unlocked read is safe. `running` is read under the lock.

## Census verdict, envelope `.`: APPROVE

Lines read: `system.go:954-961` and `apimode.go:2173-2184`. The change adds two JSON-decoded fields of ints and three `Fprintf` calls that print them with `%d`. Root opens, runs, queries and follows nothing new, and no tenant, app or box-agent input reaches a path or command. No check is weakened. The seal is unchanged (`5adeede7…` to the same value), which matches 0 body and 0 sites, and `TestPlan14*` passes with the re-pinned coverage hash.
