# Demo abuse alert verification

Source tip: `4f0f08a3aec542f11e3782375befe6864f5d6979` on `demo-abuse-alerts`.
Later changes only record the review, costs and these results. Nothing was
pushed, merged, tagged, released or activated. No AWS account was accessed.

## Checks

- `nice -n 10 go test -json ./internal/console -run 'TestDemo|TestAlert|TestConsoleMailer|TestClaimSQLTableCensus|TestClaimSQLSeamCallers|TestClaimAuthoritySourceCensus' -count=1 -timeout=30m`
  passed in 861.136s: 416 top-level tests passed, two skipped; 1,105 cases
  passed when subtests are counted. This run used the b9f4b53a source, before
  the final delivery scheduling change. The first run hit the default 10m
  timeout in TestDemoClaimUXHeadless; no assertion had failed before timeout.
- `nice -n 10 go test ./internal/console -run '^TestDemoAlert|^TestAlertEngine|^TestClaimSQLTableCensus$|^TestDemoProtectionsSQLScopes$' -count=1`
  passed on the final source in 4.154s. The existing engine tests are named
  TestEngine rather than TestAlertEngine, so they were checked separately below.
- `nice -n 10 go test ./internal/console -run '^TestEngine|^TestDemoAlert' -count=1`
  passed on the final source in 12.765s. All 18 new test functions passed.
  New tests inject time and use no sleeps. The late-report and rejected-mail
  regressions were each observed failing before their respective fixes.
- `nice -n 10 go vet ./internal/console/ ./` passed on the final source.
- `nice -n 10 go build ./...` passed on the final source.
- `gofmt -l .` produced no output; `git diff --check` passed.

TestDemoClaimDevAcceptance skipped because it requires a designated live
sandbox and prebuilt host/instance-control witnesses. TestDemoReportBrowser
skipped because CARLOS_DEMO_BROWSER_TESTS was not enabled. The existing demo
claim headless tests ran and passed. The full Go suite was not run, as instructed.

Only console source, console tests and documentation changed. The linux amd64
and arm64 root dependency lists exclude internal/console; no root census
change, overlay or CLI cross-compile was needed. Go caches stayed at their
defaults. Both temporary test directories left by the timed-out runs were
removed by their exact paths after checking that no process referenced them.
Task-created logs and briefs were removed; unrelated scratch files were kept.

## Review

Opus round 1 found no P1 and two P2. Both were fixed. The bounded check of the
new digest storage and mail/scheduling behaviour returned READY, with no new
P1 or P2. Review is closed. The original findings and fix-check findings beside
this file retain the P3 follow-up lists. The reviewer also ran a wider targeted
SQL probe that hit its default 10m timeout; its subsequent focused alert and
SQL scope checks passed. That wider probe was not repeated.

Paul still needs to edit the draft copy, confirm recipients and thresholds,
and choose the flagship activation date. Settings use the brief's permitted
CONSOLE_DEMO_ALERT_* fallback and take effect after a console restart.

## Changed files

- `cmd/console/main.go`
- `docs/superpowers/notes/demo-abuse-alerts.md`
- `docs/superpowers/reviews/REVIEW-BRIEF-demo-abuse-alerts-R1.md`
- `docs/superpowers/reviews/REVIEW-CHECK-FINDINGS-demo-abuse-alerts-R1.md`
- `docs/superpowers/reviews/REVIEW-CHECK-demo-abuse-alerts-R1.md`
- `docs/superpowers/reviews/REVIEW-FINDINGS-demo-abuse-alerts-R1.md`
- `docs/superpowers/reviews/VERIFICATION-demo-abuse-alerts.md`
- `internal/console/alertengine_pass.go`
- `internal/console/alertstore.go`
- `internal/console/apidemo.go`
- `internal/console/consolemail.go`
- `internal/console/demo_alert_admission.go`
- `internal/console/demo_alert_admission_test.go`
- `internal/console/demo_alert_copy.go`
- `internal/console/demo_alerts.go`
- `internal/console/demo_alerts_test.go`
- `internal/console/demo_store.go`
- `internal/console/server.go`
- `internal/console/store_gate.go`
