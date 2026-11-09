# Review brief: spec "Settings and secrets in the console", round 3 of 3 (the last)

Repo carlos/platform, branch `design-console-secrets`, commit: the commit
that adds this file. Under review:
`docs/superpowers/specs/2026-11-08-console-secrets-design.md`.
Authorities: main's code (internal/console apiconfig.go, apirestartscope.go,
apicli.go restart, browserrestart.go, appsettings.go, sealkey.go,
templates/app_settings.html; internal/appconfig/crypto.go; the CLI's
appconfig_cli.go).

Fixed, do not re-argue: Paul's decisions (one section in app settings;
immediate apply on save). The "secrets sealed in the browser" choice and
the builder-check calls are the author's: challenge them on correctness and
safety, not taste.

Check:
1. Secret confidentiality: can any path put a secret's plaintext on the
   console, in a log, or back on the page? Is browser sealing (WebCrypto
   ECDH P-256 + HKDF-SHA256 + AES-256-GCM, v1/v2 per the GET door, AAD
   binding, sealed_to) specified tightly enough to be byte-compatible with
   Go's Open, and safe against a tampered page (key substitution: where does
   the public key come from, and can an attacker who can't read secrets
   swap it)?
2. Parity: does the shared-validation call really give the browser door the
   same refusals as the CLI door, including size limits, name rules, fleet
   keys, bound sealing, CAS?
3. Restart: is environment-scoped restart via writeRestartScope correct for
   every route kind, including asleep, remote and stamped routes; the
   "saved, not restarted" path; no-route environments.
4. Auth: CSRF, membership, role parity with the CLI person-token path.
5. Anything that would not work or would add S3 reads per page view.

Severity P1/P2/P3; end with exactly one verdict: READY, READY AFTER FIXES,
NOT READY. Do not edit files. No subagents. No full test suites.

## Round 2

Round 1: `CODEX-FINDINGS-console-secrets.md` (P1 x3, P2 x6), all accepted.
The two restart P1s (default-bundle scope, double restart) and P2 5 are
answered by one rule ("How Save applies": host-scoped restarts only for the
routes the config write reports as awaiting an explicit restart). First one
line per round-1 finding: resolved, partly, or not; then new findings. Name
the fault family for each; if a family recurs from round 1, say so.

## Round 3

Round 2: `CODEX-FINDINGS-console-secrets-R2.md` (P1 x1, P2 x1, both
recurring families; stopping rule 2). Paul ruled: keep ONE "Save and
restart" button and build ONE shared delivery/restart classification with
guard tests (your recommendation). Rev 3 replaces "How Save applies" with
it: a per-shape authority table, `ClassifyWrite` (five buckets plus three
exceptions, `AwaitingRestart` becomes its projection, the CLI notice and
the page render one value), a sidecar arm for the narrowed restart (box
change, release-gated, with a no-box-change alternative), and guard tests.
"Unused" is removed as an outcome. New authorities to check: internal/host
restart.go (cycleWorkers, ~886), restartscope.go (scopedHosts,
execBounceable), rootrestart.go, internal/appconfig sync.go, stamped.go,
syncexec.go (inScope, execRouteBase), internal/console remoteinstances.go
(appFacts.host, pageBoxReports).

First one line per round-2 finding: resolved, partly, or not. Then say
explicitly whether the two recurring families ("restart scope must cover
the saved bundle's consumers"; "incomplete visibility must not become a
claim of absence") are closed. Then new findings, naming the family. This
is the last round: if NOT READY, say whether the P1s share one cause and
whether refusing up front or cutting (for example bucket 2 empty, sidecars
always "restart the app from the Running page") would remove them.
