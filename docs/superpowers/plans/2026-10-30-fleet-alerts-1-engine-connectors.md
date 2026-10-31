# Fleet alerts Plan 1: engine, connectors, fleet rules — Implementation Plan (rev 4)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Operators get a grouped, low-noise Slack (or email, or signed webhook) message days before a disk fills, and manage connectors and fleet rules at `/fleet/alerts`.

**Architecture:**
- Each box adds a disk-full forecast rule to its existing `metrics.Evaluate`, and keeps only incident-level rules on its own sinks.
- A new console worker, the alert engine, replaces `alertPass`. It reads box alert state, heartbeats and the fleet summary, then folds them into incidents. Console-side one-off pages (`alerting.Page` callers) are out of Plan 1 (Paul, 2026-10-31, after R3).
- Incidents and their outbound messages are committed together in console.db under the spec's noise rules.
- A notifier drains that outbox through the subscribed connectors (Slack, webhook, email).

**Tech Stack:** Go, SQLite (console.db), `html/template`, `release.Store` and `GetIfChanged`, Ed25519, AES-256-GCM, `internal/rootstate`.

**Spec:** `docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md` (APPROVED 2026-10-30, amended after plan review R1). Read §2, §5, §6, §7.1, §7.2, §8, §9, §11.1 and §13 before any task.

**Review history:** Astra R1 on 84997183 was NOT READY, with 14 P1s and 6 P2s: `docs/superpowers/reviews/CODEX-FINDINGS-fleet-alerts-1-plan-R1.md`. Astra R2 on 5e17b11a was NOT READY, with 3 P1s and 5 P2s: `docs/superpowers/reviews/CODEX-FINDINGS-fleet-alerts-1-plan-R2.md`. Stopping rule 2 fired on two fault families (root traversal, buildable integration), and Paul chose the approach for both on 2026-10-31. Each finding's disposition is at the end of this plan. Astra R3 on a5504c1c was NOT READY, with 1 P1 (a wrong test expectation) and 2 P2s: `docs/superpowers/reviews/CODEX-FINDINGS-fleet-alerts-1-plan-R3.md`. Paul on 2026-10-31: fix and build, with no fourth round, and console one-off pages cut from Plan 1. This is rev 4, the build plan.

## Global Constraints

- Levels are exactly `alerting.LevelIncident` and `alerting.LevelWarning` (`internal/alerting/alerting.go:35-36`).
- **Disk forecast:**
  - 6 h window, one point a minute
  - at least 2 h of span and 30 points before any verdict
  - fires at ETA ≤ 72 h, held 2 h
  - clears at ETA > 108 h, or on a no-growth verdict
- **Noise rules** (spec §6, 1-8):
  - the first message waits until the incident is 5 min old and lists all members; fire and clear inside those 5 min sends nothing
  - updates are silent until the group is 30 min old, then at most one an hour
  - daily reminder after 24 h open
  - flapping is 3 fires in 1 h for one (scope, rule, subject), held until 1 h with no firing signal
- **Delivery is at least once:** each incident transition and its outbox rows commit in one SQLite transaction. Webhook bodies carry `delivery_id`.
- **Outbound HTTP** (Slack and webhook):
  - `Transport.Proxy = nil`
  - https on port 443 only, revalidated on every send
  - the dialled IP is checked in `Dialer.Control` after `Unmap()`
  - no redirects
  - read at most 1 KiB of the response
  - 5 s timeout
  - errors are reduced to URL-free categories before anything stores or logs them
  - Slack connectors accept only host `hooks.slack.com`
- **Webhook signature:** header `Carlos-Signature: t=<unix>,ed25519=<std b64>` over `"carlos-alert\n" + t + "\n" + body`. The key is the `keys` row `name = 'alert-sign'`. The body carries `"v":1`.
- **Connector health:**
  - retries back off from 1 min, doubling, to a 12 h cap
  - a connector failing for 24 h is suspended, and the scope's owners are told once
- **Consent:**
  - unconfirmed email connectors receive only their confirmation message
  - confirmation sends are limited to 5 per scope per hour and 20 per day
  - test sends are limited to 10 per connector per hour
- **Tokens:** 32 random bytes, base64url, stored as SHA-256 hashes, each bound to one action and its target (Task 10).
- **Request budget** (spec §9): no new bucket objects. Every engine read is a conditional GET from the engine's own etag cache, including heartbeats and `status/fleet.json`. LIST calls are limited to `alerts/boxes/` every pass and `status/boxes/` every 5th pass.
- The engine runs only on a console with `cfg.HostClaim == false` (spec §5.2, one console per deployment).
- No AWS SDK import in any new package. There is no SMS in this plan.
- Copy voice: no em dashes in user-facing text. Every user-facing string goes through Task 9 before it is final.
- Run only touched packages' tests locally (`go test ./internal/<pkg> -run X -count=1`). CI runs the full gate.
- **Census:**
  - `internal/host`, `internal/metrics`, `internal/alerting` and `internal/status` are inside the root-read census: run `make census-card` after Task 3.
  - The final proposal is in Task 11.
  - `NewServer`'s record-write census is re-pinned in Task 10.

## Review Focus

1. **DNS rebinding and environment proxies.** A Slack or webhook URL that resolves to a private address at send time, or a process started with `HTTPS_PROXY` set, must never reach a refused address. Covered in Task 5.
2. **Crash between steps.** A console that dies between committing an incident and sending, or between sending and recording, loses no clear and repeats at most one message. Covered in Tasks 4 and 8.
3. **A box that never fired anything and then goes silent.** It is still flagged. Covered in Task 8.
4. **A revoked operator.** They get nothing more, including retries already queued. Covered in Tasks 6 and 8.
5. **A missing or unreadable seal key.** Sealed connectors read as "needs re-entering" and one operator incident fires. Email connectors keep working because addresses aren't sealed. Covered in Tasks 4 and 8.

---

## File structure

| File | Responsibility |
|---|---|
| `internal/metrics/forecast.go` (new) | Pure disk trend verdict |
| `internal/metrics/alert.go` | `disk_eta` rule |
| `internal/host/disktrend.go` (new) | 6 h ring, fed each tick |
| `internal/host/probes.go` | New `readDiskBytes()`. `readDiskFrac` unchanged |
| `internal/host/metrics_loop.go` | Trend feed. Box sinks get incident rules only |
| `internal/host/enginebeat.go` (new) | Anchored, no-follow read of the engine beat |
| `internal/host/alertsink.go`, `internal/alerting/alerting.go` | Slack-shaped body, no redirects |
| `internal/status/snapshot.go` | `DiskFullETAHours`, `AlertDelivery.NotDelivered()` |
| `internal/console/alertstore.go` (new) | Tables, the transactional step commit, outbox, tokens, flap history |
| `internal/console/alertseal.go` (new) | Key file, seal and open |
| `internal/console/alertdial.go` (new) | Guarded client, error categories |
| `internal/console/alertsign.go` (new) | Signing key, signing |
| `internal/console/alertengine.go` (new) | Pure `stepIncidents` |
| `internal/console/alertsignals.go` (new) | Conditional loaders, signal collection |
| `internal/console/alertnotify.go` (new) | Senders, outbox drain |
| `internal/console/alertpages.go` (new) | `/fleet/alerts` and token doors |
| `internal/console/alertwatch.go` | `alertPass` and `StartAlertWatcher` removed. Shared helpers kept |

---

### Task 1: Disk forecast rule (pure)

**Files:**
- Create: `internal/metrics/forecast.go`, `internal/metrics/forecast_test.go`
- Modify: `internal/metrics/alert.go` (`Rules` :11, `DefaultRules` :25, `RulesFromEnv` :45, `Observation` :79, `Evaluate` :157)
- Test: `internal/metrics/alert_test.go`

**Interfaces:**
- Produces:
  - `type DiskPoint struct { At time.Time; UsedBytes, TotalBytes uint64 }`
  - `type TrendVerdict int`, with the constants `TrendUnknown`, `TrendNoGrowth` and `TrendGrowing`
  - `func DiskTrend(points []DiskPoint, now time.Time) (v TrendVerdict, etaHours float64)`
    - `TrendUnknown`: under 2 h of span or fewer than 30 points
    - `TrendNoGrowth`: the fitted slope is ≤ 0
    - otherwise `TrendGrowing` with the ETA
  - `Rules.DiskETAHours float64`, default 72, from `CARLOS_ALERT_DISK_ETA_HOURS`
  - `Rules.DiskETAHold time.Duration`, default 2 h
  - `Observation.DiskTrend *TrendVerdict` and `Observation.DiskETAHours float64`
  - Rule name `"disk_eta"`. Its `RuleState.Value` is the ETA in hours, or 0 on a no-growth clear. It never serializes infinity.

- [ ] **Step 1: Write failing tests.** In `forecast_test.go`:
  - `TestDiskTrendSteadyFill`: 360 points, +1 GiB/h on a 100 GiB disk, 50 GiB used now. Assert `TrendGrowing` and ETA 50 ±0.5.
  - `TestDiskTrendBurstThenFlat`: assert `TrendNoGrowth`, or an ETA over 108.
  - `TestDiskTrendTooShort`: assert `TrendUnknown`.
  - `TestDiskTrendShrinking`: assert `TrendNoGrowth`.

  In `alert_test.go`:
  - `TestEvaluateDiskETAHoldsThenFires`: one fire event at exactly 2 h.
  - `TestEvaluateDiskETAClearsOnHighETA`
  - `TestEvaluateDiskETAClearsOnNoGrowth`
  - `TestEvaluateDiskETAUnknownKeepsState`
- [ ] **Step 2: Run them, expect FAIL.** Run `go test ./internal/metrics -run 'DiskTrend|DiskETA' -count=1`.
- [ ] **Step 3: Implement.** `DiskTrend` is an ordinary least-squares fit of used bytes against minutes, over points at most 6 h old. ETA = (Total − fitted Used at now) / slope, in hours. `evalETA` fires when the ETA is ≤ threshold and has held for the hold. It clears on ETA > 1.5x threshold or on `TrendNoGrowth`. `TrendUnknown` and `nil` leave the state unchanged.
- [ ] **Step 4: Run them, expect PASS.**
- [ ] **Step 5: Commit.** `git commit -m "metrics: disk_eta forecast rule"`

### Task 2: Box feeds the forecast; sinks incident-only; heartbeat ETA

**Files:**
- Create: `internal/host/disktrend.go`, `internal/host/disktrend_test.go`
- Modify:
  - `internal/host/probes.go`: add `func readDiskBytes() (used, total uint64, ok bool)` beside `readDiskFrac` (:209), using `diskBytes(dataDir())` (`statfs_unix.go:15`). `readDiskFrac` and `sampleProbes.diskFrac` (`metrics_loop.go:34`) are unchanged.
  - `internal/host/metrics_loop.go` (`sampleProbes`: add `diskBytes func() (uint64, uint64, bool)`; `alertTick` :513; `metricsLoop` :805)
  - `internal/status/snapshot.go`: `BoxMetrics.DiskFullETAHours *float64 \`json:"disk_full_eta_hours,omitempty"\``
- Test: `internal/host/metrics_loop_test.go`

**Interfaces:**
- Consumes: Task 1
- Produces:
  - `type diskTrend struct`, with `add(p metrics.DiskPoint)` and `verdict(now time.Time) (metrics.TrendVerdict, float64)`. The ring holds 360 points and is safe for one writer and one reader.
  - `alertTick` gains a final parameter, `trend *diskTrend`. Every caller and test is updated.
  - `func boxSinkRule(rule string) bool` is true only for `"disk"` and `"engine_silent"`.

- [ ] **Step 1: Write failing tests.**
  - `TestDiskTrendRingKeeps360`
  - `TestAlertTickSinksIncidentOnly`: a `disk_eta` fire reaches the state file but not the sink. A `disk` fire reaches both.
  - `TestAlertTickDeletionClearsForecast` (R3 #1): on a 100 GiB disk, start at 46 GiB, grow 1 GiB/h through `alertTick` until it fires, then drop 4 GiB. Expect one clear within the next 2 h.
  - `TestAlertTickSustainedFlatClears`: after it fires, hold usage flat. Expect a clear once the 6 h window holds only flat points, and none before the fitted slope reaches ≤ 0.
  - `TestSnapshotCarriesDiskETA`
- [ ] **Step 2: Run them, expect FAIL.** Run `go test ./internal/host -run 'DiskTrend|AlertTick|SnapshotCarriesDiskETA' -count=1`.
- [ ] **Step 3: Implement.** `metricsLoop` owns one `diskTrend` and adds a point each tick from `probes.diskBytes`. `alertTick` sets the observation from `trend.verdict`. The sink loop (:531-535) skips any event where `!boxSinkRule(ev.Rule)`. The snapshot writer reads the trend's last ETA, and only when the verdict is `TrendGrowing`.
- [ ] **Step 4: Run them, expect PASS.**
- [ ] **Step 5: Commit.** `git commit -m "host: disk trend ring, disk_eta, box sinks incident-only"`

### Task 3: Slack sink body, no redirects, engine-silent backstop

**Files:**
- Create: `internal/host/enginebeat.go`, `internal/host/enginebeat_linux_test.go`
- Modify:
  - `internal/alerting/alerting.go` (`Sinks.Page` :115, `PostJSON` :224)
  - `internal/host/alertsink.go` (`deliver` :93)
  - `internal/host/metrics_loop.go`
  - `internal/status/snapshot.go` (`AlertDelivery`)
  - `cli.go:4163` (`alertsWord` uses the new method)
- Test: `internal/alerting/alerting_test.go`, `internal/host/alertsink_test.go`, `internal/status/snapshot_test.go`

**Interfaces:**
- Produces:
  - `func alerting.IsSlackWebhook(u string) bool`
  - `func alerting.SlackBody(subject, body string) []byte`, giving `{"text":"*<subject>*\n<body>"}`
  - `func (d *status.AlertDelivery) NotDelivered() bool`, which equals `alertsWord`'s test
  - **Root mode is refused up front** (Paul's ruling 2026-10-31, after R2 #1):
    - `func engineBeatArmed(getenv func(string) string, euid int) (path string, armed bool, why string)`
    - when `euid == 0` it returns `armed = false` with why `"agent runs as root"` before any path lookup
    - the status line and `carlos status --live` show `engine-beat=off (agent runs as root)`
    - a root-run agent never opens, stats or resolves the path
  - `type beatState int`, with the values `beatFresh`, `beatStale`, `beatMissing`, `beatNotRegular` and `beatFuture`
  - `func readEngineBeat(path string, now time.Time) (beatState, time.Duration)`
    - non-root only: `os.Lstat`, so a symlink reads as `beatNotRegular`
    - stale means over 10 min old
  - Box rule `"engine_silent"`, level incident:
    - armed when `engineBeatArmed` says so; the arming time is the agent's start
    - fires on `beatStale`
    - fires on `beatMissing`, `beatNotRegular` or `beatFuture` once the armed agent has run 10 minutes without a fresh read, whether or not a beat was ever seen (R2 #3)
    - an agent restart restarts that 10-minute grace
    - clears on `beatFresh`

- [ ] **Step 1: Write failing tests.**
  - `TestPageSlackBody`
  - `TestPageNonSlackUnchanged`
  - `TestBoxDeliverSlackBody`
  - `TestPostJSONRefusesRedirect`
  - `TestAlertDeliveryNotDelivered`
  - `TestEngineBeatRootRefusedBeforeLookup`: with `euid = 0`, a stat hook counts zero calls and the rule is absent.
  - `TestReadEngineBeatSymlinkNotRegular`
  - `TestReadEngineBeatFutureMtime`
  - `TestEngineSilentNeverCreatedBeatFires`: armed, the file never exists, and the rule fires at 10 min.
  - `TestEngineSilentRestartWhileMissing`: fires again 10 min after the restart.
  - `TestEngineSilentFiresThroughAlertTick`: an 11-min-old beat fires and reaches the sink. A fresh beat clears. With the env unset the rule is absent.
- [ ] **Step 2: Run them, expect FAIL.**
- [ ] **Step 3: Implement** to the interfaces above. `PostJSON` sets `CheckRedirect` to return `http.ErrUseLastResponse`.
- [ ] **Step 4: Run them, expect PASS.**
- [ ] **Step 5: Census and commit.** Run `make census-card` and save the output to `docs/superpowers/notes/census-card-fleet-alerts-1.txt`. The card should show no new root read, because root mode is refused before any lookup. Then `git commit -m "alerting: Slack body, no redirects; host: engine_silent backstop, refused for root agents"`.

### Task 4: Alert store: tables, transactional step, seal

**Files:**
- Create: `internal/console/alertstore.go`, `internal/console/alertseal.go`, plus tests
- Modify:
  - `internal/console/store.go` (call `s.migrateAlerts()` after the list, as `migrateOperatorPages` does, :605-655)
  - `internal/console/store_gate.go:190` (`claimSQLTables`: one `NonApp` entry per new table)

**Interfaces:**
- Tables:
  - `alert_connectors`:
    - `id PK, scope, kind, name, target_sealed BLOB NULL, target_plain TEXT NULL, target_hint, owner_address TEXT NULL, confirmed_at, failing_since, suspended_at, needs_reentry, created_by, created_at`
    - email keeps its address in `target_plain`. Slack and webhook use `target_sealed`.
    - `owner_address` is set for an operator's seeded personal connector.
  - `alert_rules`: `scope, rule, enabled, threshold REAL NULL, PK(scope, rule)`
  - `alert_subscriptions`: `scope, rule, connector_id, PK(...)`
  - `alert_incidents`: `id PK, scope, rule, level, opened_at, notify_at, last_seen_at, closed_at NULL, close_reason, members JSON, flapping, notified INTEGER, last_reminder_at, last_update_at`. `notify_at` is `opened_at + 5 min`. `notified` is 0 until the first message is queued.
  - `alert_fires`: `scope, rule, subject, fired_at`, pruned past 1 h. This is the flap history, independent of incidents.
  - `alert_outbox`: `id PK, delivery_id TEXT UNIQUE, incident_id, connector_id, kind, body_json, attempts, next_at, sent_at NULL, err_category TEXT`
  - `alert_tokens`: `hash PK, action, scope, connector_id NULL, rule NULL, subject NULL, expires_at NULL, used_at NULL`. The action is `confirm`, `unsubscribe` or `snooze`.
  - `alert_snoozes`: `scope, rule, subject, until, PK(...)`
  - `alert_meta`: `k TEXT PK, v TEXT`. Holds `cutover_done`.
- Produces:
  - `type alertConnector struct{ ID int64; Scope, Kind, Name, TargetHint, OwnerAddress string; Confirmed, Suspended, NeedsReentry bool; FailingSince time.Time }`
  - `type alertRuleSetting struct{ Enabled bool; Threshold *float64; ConnectorIDs []int64 }`
  - `type alertIncident struct{ ID int64; Scope, Rule, Level string; OpenedAt, NotifyAt, LastSeenAt, ClosedAt time.Time; CloseReason string; Members []string; Flapping, Notified bool; LastReminderAt, LastUpdateAt time.Time }`
  - `type alertOutboxRow struct{ ID int64; DeliveryID string; IncidentID, ConnectorID int64; Kind string; Body []byte; Attempts int; NextAt time.Time }`
  - `func (s *Store) CommitAlertStep(changed []alertIncident, fires []alertFire, outbox []alertOutboxRow) error`, one transaction
  - These value types are defined here in `alertstore.go`, and Tasks 7 and 8 use them:
    - `type alertKey struct{ Scope, Rule, Subject string }`
    - `type alertFire struct{ Key alertKey; At time.Time }`
  - `func (s *Store) AlertStepInputs(now time.Time) (open []alertIncident, recentFires map[alertKey][]time.Time, err error)`
  - `func (s *Store) AlertCutover(f func(tx *sql.Tx) error) (ran bool, err error)` runs `f` and sets `cutover_done` in one transaction, only when the marker is absent
  - `DueOutbox(now time.Time, limit int) ([]alertOutboxRow, error)`
  - `FinishOutbox(id int64, cat string, ok bool, now time.Time) error`, with backoff 1m·2^attempts capped at 12 h
  - Connector accessors:
    - `AlertConnectors(scope string) ([]alertConnector, error)`
    - `AddAlertConnector(c alertConnector, sealed []byte, plain string) (int64, error)`
    - `ConfirmAlertConnector(id int64) error`
    - `DeleteAlertConnector(scope string, id int64) error`
    - `AlertConnectorTarget(id int64) (sealed []byte, plain string, err error)`
    - `SetConnectorHealth(id int64, ok bool, now time.Time) (suspendedNow bool, err error)`
    - `MarkSealedConnectorsNeedReentry() (n int, err error)`
  - Rule accessors: `AlertRuleSettings(scope string) (map[string]alertRuleSetting, error)`, `SetAlertRule(scope, rule string, s alertRuleSetting) error`
  - Snooze accessors: `Snooze(scope, rule, subject string, until time.Time) error`, `Snoozed(scope, rule, subject string, now time.Time) (bool, error)`
  - Token accessors: `NewAlertToken(t alertToken) (raw string, err error)`, `UseAlertToken(raw, action string, now time.Time) (alertToken, error)`. `UseAlertToken` checks the action, the expiry and, for confirm, single use.
  - Seal:
    - `type connectorSeal struct`
    - `func openConnectorSeal(path string) (seal *connectorSeal, created bool, err error)`: creates a 32-byte key at 0600 only when the path is absent. An unreadable key is an error, never a fresh key.
    - `Seal(p []byte) ([]byte, error)` and `Open(c []byte) ([]byte, error)`, with output nonce‖ciphertext
    - The key path is `Config.AlertSealKeyPath`, defaulting to `filepath.Join(filepath.Dir(CONSOLE_DB), "alert-connectors.key")`

- [ ] **Step 1: Write failing tests.**
  - `TestAlertTablesMigrateTwice`
  - `TestCommitAlertStepAtomic`: a forced failure on the outbox insert (via a trigger in the test DB) leaves no incident change behind.
  - `TestCommitAlertStepSurvivesReopen`
  - `TestOutboxDeliveryIDUnique`
  - `TestFinishOutboxBackoff`
  - `TestConnectorSealRoundTrip`
  - `TestConnectorSealKeyMode0600`
  - `TestConnectorSealUnreadableKeyErrors`: an existing key file at 0000 returns an error and creates no key.
  - `TestMarkSealedNeedReentryLeavesEmail`
  - `TestAlertTokenActionBound`: a confirm token used as unsubscribe is refused.
  - `TestAlertTokenConfirmOneUse`
  - `TestAlertTokenExpired`
  - `TestSetConnectorHealthSuspendsOnce`
  - `TestSnoozeExpires`
  - `TestFlapHistoryPrunedAfterHour`
  - `TestClaimSQLTablesClassified`
- [ ] **Step 2: Run them, expect FAIL.**
- [ ] **Step 3: Implement.** Follow `move_pages` (store.go:376, :2584-2610) for accessor style. Every write in `CommitAlertStep` uses one `tx`.
- [ ] **Step 4: Run them, expect PASS.**
- [ ] **Step 5: Commit.** `git commit -m "console: alert store, transactional step, connector seal"`

### Task 5: Guarded outbound client and alert signing

**Files:**
- Create: `internal/console/alertdial.go`, `internal/console/alertsign.go`, plus tests
- Modify: `internal/console/store.go` (`AlertSigningKey()`, copying `MailEventsSigningKey` :140 with name `'alert-sign'`)

**Interfaces:**
- Produces:
  - `func validConnectorURL(kind, raw string) (*url.URL, error)`: https, no userinfo, port empty or 443, no IP-literal host. A `slack` URL needs host `hooks.slack.com`.
  - `func refusedAddr(ip netip.Addr) bool`
    - `Unmap()` first
    - refuses loopback, private (RFC 1918 and ULA), link-local, CGNAT 100.64/10, unspecified, multicast, 169.254.169.254, fd00:ec2::254, 0.0.0.0/8 and 192.0.0.0/24
  - `func newAlertHTTPClient(refused func(netip.Addr) bool) *http.Client`
    - `Transport: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 5s, Control: <parse addr, refuse>}).DialContext, TLSHandshakeTimeout: 5s, ForceAttemptHTTP2: true}`
    - `CheckRedirect` returns `http.ErrUseLastResponse`
    - `Timeout: 5 * time.Second`
    - Production passes `refusedAddr`. Tests may pass a wrapper that also allows loopback.
  - `type sendErr string`, with categories `"refused"`, `"timeout"`, `"connect"`, `"tls"`, `"status <N>"`, `"invalid"`
  - `func postAlert(ctx context.Context, c *http.Client, kind, raw string, body []byte, hdr map[string]string) sendErr`
    - calls `validConnectorURL` again on every send
    - reads at most 1 KiB of the response
    - returns `""` on 2xx
    - never returns or logs the `*url.Error` or the URL
  - `const alertSignatureLabel = "carlos-alert"`
  - `func signAlert(priv ed25519.PrivateKey, t time.Time, body []byte) string`
  - `func alertPublicKey(priv ed25519.PrivateKey) string`

- [ ] **Step 1: Write failing tests.**
  - `TestRefusedAddrTable`: every class, including `::ffff:10.0.0.1`, `::ffff:127.0.0.1`, `100.100.1.1` and `169.254.169.254`. Allowed: `1.1.1.1` and `2606:4700::1111`.
  - `TestValidConnectorURL`
  - `TestAlertClientRefusesRebind`: a dial hook resolves the public name to 127.0.0.1. Expect `"refused"`, and the local server sees no request.
  - `TestAlertClientIgnoresProxyEnv`: set `HTTPS_PROXY` to a recording proxy. The proxy sees nothing.
  - `TestAlertClientNoRedirect`
  - `TestPostAlertReadsAtMost1KiB`
  - `TestPostAlertErrorHasNoURL`: a timeout against a URL with the secret `sekrit-XYZ` returns a category without it.
  - `TestSignAlertVerifies`: a mail-event label fails.
- [ ] **Step 2: Run them, expect FAIL.**
- [ ] **Step 3: Implement** to the interfaces above.
- [ ] **Step 4: Run them, expect PASS.**
- [ ] **Step 5: Commit.** `git commit -m "console: guarded alert client, URL-free errors, alert signing"`

### Task 6: Senders and outbox drain

**Files:**
- Create: `internal/console/alertnotify.go`, `internal/console/alertnotify_test.go`

**Interfaces:**
- Consumes: Tasks 4 and 5, and `s.deliver` (`delivery.go:41`)
- Produces:
  - `type alertNote struct{ Scope, Rule, Level, Kind, Subject, What, HowLong, WhatToDo, IncidentURL, SnoozeURL, UnsubscribeURL string; Members []string; At time.Time; DeliveryID string }`. It is named to avoid the existing `func alertMessage`.
  - `func renderSlack(n alertNote) []byte` gives `{"text", "blocks"}`
  - `func renderWebhook(n alertNote) []byte` gives `{"v":1,"delivery_id","scope","rule","level","kind","subject","members","what","how_long","what_to_do","at","incident_url","snooze_url"}` (R2 #8)
  - `func renderEmail(n alertNote) (subject, body string)`, whose body always ends with the unsubscribe link
  - `func (s *Server) alertDrainOutbox(ctx context.Context) error`, at most 50 rows a pass. Before each send it checks:
    - the connector is not deleted, suspended or `needs_reentry`
    - the connector is confirmed, whatever its kind (R2 #7). Only outbox rows of kind `verify` (the email confirm link, the Slack test with its link, the signed webhook test) go to an unconfirmed connector. Rule subscriptions may name unconfirmed connectors, but nothing ordinary reaches them until they are confirmed.
    - a connector with `OwnerAddress` is still an operator (`s.store.IsOperator`). If not, the row and the connector are deleted (Review Focus 4).
  - Delivery:
    - email goes through `s.deliver(ctx, addr, subject, body, 12*time.Second)`
    - Slack and webhook go through `postAlert`
    - each row ends with `FinishOutbox`
    - on suspension, one "connector suspended" outbox row goes to the scope's other connectors, or to owner email when there are none
  - `func (s *Server) sendTestAlert(ctx context.Context, scope string, id int64) error`
    - refused for unconfirmed email
    - otherwise limited to 10 per connector per hour
    - for Slack, the test text carries a fresh one-use confirm link (a `confirm` token bound to the connector)
    - for a webhook, a 2xx test confirms it directly

- [ ] **Step 1: Write failing tests.**
  - `TestRenderSlack`
  - `TestRenderWebhookSignedV1`
  - `TestRenderEmailHasUnsubscribe`
  - `TestDrainRetriesThenSucceeds`
  - `TestDrainSuspendsAfter24hTellsOnce`
  - `TestDrainSkipsNeedsReentry`
  - `TestDrainSkipsRevokedOperatorQueued`: queue a row, revoke the operator, drain. There is no send, and the row and connector are gone.
  - `TestDrainUnconfirmedEmailGetsNothing`
  - `TestDrainUnconfirmedSlackSubscribedGetsNothing`: an explicit subscription and a queued retry both stay unsent until confirmed. A `verify` row is sent.
  - `TestRenderWebhookCarriesContent`: a signed delivery carries `what`, `how_long`, `what_to_do` and a `snooze_url` whose token is bound to the incident's key.
  - `TestTestSendRefusedForUnconfirmedEmail`
  - `TestTestSendRateLimited`: the 11th in an hour is refused.
  - `TestDrainErrorStoredHasNoSecret`: the `err_category` column and the captured log hold no `sekrit-XYZ`.
- [ ] **Step 2: Run them, expect FAIL.**
- [ ] **Step 3: Implement.** Text comes from the `alertCopy` map, the draft strings until Task 9 replaces them.
- [ ] **Step 4: Run them, expect PASS.**
- [ ] **Step 5: Commit.** `git commit -m "console: alert senders and outbox drain"`

### Task 7: Incident step (pure noise rules)

**Files:**
- Create: `internal/console/alertengine.go`, `internal/console/alertengine_test.go`

**Interfaces:**
- Produces:
  - Uses `alertKey` and `alertFire` from Task 4.
  - `type alertSignal struct{ Key alertKey; Level string; Firing bool; Value float64; At time.Time; Gone bool }`. `Gone` means the source vanished, which closes the incident with `close_reason "box gone"`.
  - `type alertEmit struct{ Incident alertIncident; Kind string }`. `Kind` is `fire`, `clear`, `update` or `reminder`.
  - `func stepIncidents(open []alertIncident, recentFires map[alertKey][]time.Time, signals []alertSignal, snoozed func(alertKey) bool, now time.Time) (changed []alertIncident, fires []alertFire, emits []alertEmit)`, implementing spec §6:
    - **Grouping:** signals with the same (scope, rule) that fire before an open incident's `NotifyAt` join its members.
    - **First message:** `fire` is emitted when `now ≥ NotifyAt` and the incident is still open. An incident closed before `NotifyAt` emits nothing.
    - **Clear:** every member not firing, or `Gone`. A clear is emitted only when the incident was `Notified`. A gone clear carries the reason "no further reports".
    - **Flapping:** 3 entries in `recentFires` for a key within 1 h set `Flapping`. The incident then stays open until 1 h with no firing signal.
    - **Reminder:** at most one per 24 h.
    - **Updates:** a member joining after `NotifyAt` and after 30 min gives at most one `update` an hour.
    - **Snooze:** a snoozed key emits nothing but is still tracked.

- [ ] **Step 1: Write the simulation tests**, each a scripted timeline:
  - `TestStepGroupsStaggeredFiveBoxes`: boxes join at minutes 0-4 across separate steps. One `fire` at minute 5 with 5 members.
  - `TestStepFireClearInsideWindowSilent`
  - `TestStepOneFireOneClear`
  - `TestStepLateMemberUpdateHourly`
  - `TestStepFlappingAcrossIncidents`: fire, clear, fire, clear, fire, with incidents closing in between. Flapping is set from `recentFires`.
  - `TestStepDailyReminder`
  - `TestStepGoneCloses`
  - `TestStepSnoozeSuppresses`
  - `TestStepRestartNoDuplicate`: replay `changed` as `open` with the same signals, and `emits` is empty.
- [ ] **Step 2: Run them, expect FAIL.**
- [ ] **Step 3: Implement `stepIncidents`.** It is pure: no store and no clock beyond `now`.
- [ ] **Step 4: Run them, expect PASS.**
- [ ] **Step 5: Commit.** `git commit -m "console: incident step with noise rules"`

### Task 8: Engine worker, signals, watcher retired

**Files:**
- Create: `internal/console/alertsignals.go`, `internal/console/alertengine_pass_test.go`
- Modify:
  - `internal/console/alertwatch.go`: delete `StartAlertWatcher` and `alertPass`. Keep `alertRecipients`, `grantRecipients`, `alertDue`, `recordAlertSeen`, `alertMessage` and `alertValueText`, which are used by `claim_runtime.go:328`, `storenotify.go:64` and the engine's message text.
  - `alertwatch_test.go`: delete the `alertPass` tests. Their behaviours (recipient set, unmailable operator, fire and clear text) move to `alertengine_pass_test.go`.
  - `alertnow_test.go`: drive `alertEnginePass` instead of `alertPass` (:64 and others).
  - `opdashboard_test.go:147` and `jobs_test.go:188`: drive `alertEnginePass`.
  - **Guard** (Paul's ruling 2026-10-31, after R2 #2): the step 4 check below must return nothing. The list above is the starting point, not the definition of done.
  - Registries:
    - `claim_workers.go:5-43`
    - `cmd/console/main.go:678`: start `StartAlertEngine` as the watcher was. The refusal lives in the worker itself: on `s.cfg.HostClaim` it records job status `"refused: host-claim console"` and returns before any read or write.
    - `jobs.go:278` (`"StartAlertEngine": "Alert engine"`)
    - `jobs_test.go:35`
    - `testdata/claim-routes.txt`
    - `claim_invariant_fixtures_test.go:2174`
    - `claim_invariant_probes_worker_test.go:104-125`: its world is HostClaim (`claim_invariant_world_test.go:521`), so the probe asserts the refusal: the job status says so, and the worker made no store calls and wrote no `alert_*` rows. This replaces the `alert_seen` assertion at :121. Successful incident creation is tested in a non-HostClaim fixture in `alertengine_pass_test.go`.
  - One-off callers (`nocapacity.go`, `egressfleet.go`, `hostsused.go`, `lifetimes_*.go`, `movesrecovery.go`, `claim_loss_pages.go`) are NOT changed. They keep calling `alerting.Page`, which is armed only on HostClaim consoles as today. Routing them through the engine is a later plan (Paul, 2026-10-31, after R3).

**Interfaces:**
- Consumes: Tasks 3, 4, 6, 7; `release.ConditionalGetter.GetIfChanged` (`internal/release/store.go:221`), with the `condGet` pattern from `internal/provision/recordview.go:387`
- Produces:
  - `type engineReads struct`: the engine's own etag cache, holding `map[key]{etag string; body []byte}`
    - `func (r *engineReads) get(ctx, store, key) (body []byte, changed bool, err error)`, always conditional after the first read
    - `func (r *engineReads) boxes(ctx, store) ([]status.Box, error)`: LIST `status/boxes/` plus a conditional GET per key, decoding as `status.LoadBoxes` does
    - `func (r *engineReads) fleet(ctx, store) (*status.Fleet, error)`: conditional GET of `status/fleet.json`
  - `aliasReadings` gains a sibling, `func aliasReadingsFrom(boxes []status.Box, now time.Time) map[string]status.AliasReading`, so the engine reuses the boxes it already decoded. `aliasReadings` calls it.
  - `func (s *Server) StartAlertEngine(ctx context.Context)`: a one-minute ticker running `s.jobs.Run(ctx, "StartAlertEngine", s.alertEnginePass)`
  - `func (s *Server) alertEnginePass(ctx context.Context) error`:
    1. **First run only:**
       - Open the seal. On error, report it in job status and treat sealed connectors as unusable. On a created key while sealed rows exist, call `MarkSealedConnectorsNeedReentry`. Each pass emits a `seal_key` signal (incident), firing while the key is unreadable or any connector needs re-entry, and clear otherwise.
       - Seed each operator a personal email connector (`owner_address` = their address, confirmed), idempotently.
       - **Cutover** (R2 #6) is a one-time migration inside `AlertCutover`, so it runs once in one transaction and never again after a restart. It reads the box alert state from step 2 and `alert_seen` per (box, rule, operator):
         - **Firing now, and at least one operator has `alert_seen` `firing = 1`:** open the incident with `Notified = true`. For each operator whose `alert_seen` is not `firing = 1`, queue a `fire` outbox row to that operator's seeded connector only.
         - **Firing now, with no legacy history** (a fresh database, or no operator was ever told): cutover does nothing. The rule enters the ordinary path: it is grouped, sent at `notify_at`, and goes to every subscribed connector, Slack included (R3 #3).
         - **Not firing now, but some operator has `alert_seen` `firing = 1`:** a clear is owed. Queue a `clear` row to each such operator's seeded connector, and open no incident.
         - Seeding happens in the same transaction, before these rows.
    2. **Box signals:** LIST `alerts/boxes/`, then `reads.get` for each key. A key that disappears gives `Gone` signals for that box's open incidents.
    3. **Every 5th pass, heartbeat signals** from `reads.boxes`:
       - `box_silent` (incident) for any box whose heartbeat is older than 15 min. Membership is every box with a `status/boxes/` object, so a box that never fired is included (Review Focus 3).
       - A box whose heartbeat object is gone gets `Gone`.
       - `alert_delivery_broken` (warning) from `Metrics.Alerts.NotDelivered()`.
       - `cert_expiring` (warning) at ≤ 14 days, from `aliasReadingsFrom`.
       - `service_down` (incident) from `reads.fleet().Services`.
    4. **Commit:** `AlertStepInputs`, then `stepIncidents`, then build outbox rows for each emit. The connectors come from the rule's subscriptions, or every confirmed fleet connector when the rule has none, and skip disabled rules. Then `CommitAlertStep`, all in one call.
    5. `alertDrainOutbox`.
    6. Feed `s.alertsNow` from open box-rule incidents, so `opdashboard.go:419` keeps working.
    7. Write `Config.AlertEngineBeatPath` (default `filepath.Join(filepath.Dir(CONSOLE_DB), "alert-engine.beat")`) by creating a temp file and renaming it over the beat, mode 0644.
  - **Unreachable operators:** once a day, an operator with no usable connector is named in the job status line (Review Focus 4).
  - **Rule IDs and levels** in scope `fleet`:

    | Rule | Level | Notes |
    |---|---|---|
    | `disk_eta` | warning | |
    | `disk` | incident | |
    | `mem` | warning | |
    | `cpu` | warning | |
    | `geoip` | warning | |
    | `box_silent` | incident | threshold minutes, editable |
    | `service_down` | incident | |
    | `cert_expiring` | warning | threshold days, editable |
    | `alert_delivery_broken` | warning | |
    | `seal_key` | incident | |

- [ ] **Step 1: Write failing tests.**
  - `TestEnginePassFiresSlackForDiskETA`: s3fake plus a TLS `httptest` server, with a client built with a loopback-permitting `refused`. The first pass sends nothing. The pass at minute 5 sends one POST.
  - `TestEnginePassFiveCycleRequests` (R2 #4): fixture with A = 3 alert objects and B = 4 heartbeat objects. A recording `release.Store` wrapper logs method, key and whether each GET was conditional. Over 5 idle passes after a warm-up, the exact request multiset is:
    - LISTs: 5× `alerts/boxes/`, 1× `status/boxes/`
    - GETs: 5A = 15 alert GETs, B = 4 heartbeat GETs, 1 `status/fleet.json` GET
    - every GET is conditional
    - no other request
  - `TestEnginePassCutoverMixedRecipients`: operator 1 was told the fire and operator 2 wasn't. Only operator 2 gets a fire.
  - `TestEnginePassCutoverPendingClear`: the rule has stopped firing and one operator was told the fire. That operator gets one clear.
  - `TestEnginePassCutoverSecondStartNoop`
  - `TestEnginePassCutoverFreshDatabaseOrdinaryPath`: no `alert_seen` rows and a confirmed Slack connector. Nothing is sent before `notify_at`, then one Slack fire is sent.
  - `TestEnginePassNeverAlertedBoxGoesSilent` (Review Focus 3)
  - `TestEnginePassBoxGoneCloses`
  - `TestEnginePassSeedsOperatorEmailOnce`
  - `TestEnginePassCutoverNoRefire`: `alert_seen` already records a fire, so no fire is sent and the later clear is.
  - `TestEnginePassCrashBetweenCommitAndSend`: commit, close the store, reopen, drain. One send.
  - `TestEnginePassSealKeyUnreadable` (Review Focus 5): connectors are skipped, a `seal_key` incident is emailed, and email connectors still deliver.
  - `TestEngineRefusesInHostClaim`: the job status says it refused, with zero store calls and no `alert_*` writes.
  - `TestEnginePassFeedsAlertsNow`
  - `TestEnginePassWritesBeat`
  - Registry tests (`TestClaimConsoleRouteCensus`, the jobs and probe tests) fail until they are renamed.
- [ ] **Step 2: Run them, expect FAIL.** Run `go test ./internal/console -run 'EnginePass|EngineRefuses|ClaimConsoleRouteCensus|Jobs' -count=1`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run them, expect PASS.** Also run `go test ./internal/console -run 'Alert|Dashboard|Claim|StoreNotify|Jobs' -count=1` and `go vet ./internal/console ./cmd/console`, which compiles every test file in the package.
- [ ] **Step 5: Guard.** Run `git grep -n -E '\balertPass\b|StartAlertWatcher' -- internal cmd`. Expected: no output. Any hit is a caller to migrate before commit.
- [ ] **Step 6: Commit.** `git commit -m "console: alert engine replaces the alert watcher"`

### Task 9: Copy deck

**Files:**
- Create: `docs/superpowers/notes/copy-fleet-alerts-1.md`

- [ ] **Step 1: Extract every user-facing string into the deck.**
  - Message text per rule ID in Task 8, for each of fire, clear, "no further reports", update and reminder. Each follows "what is wrong, how long you have, what to do".
  - The confirm email, the Slack test text with its confirm link, the "connector suspended" message, and the unsubscribe footer.
  - Every label, heading, button, empty state, read-only threshold note and error on `/fleet/alerts`, and the token door pages.
- [ ] **Step 2: Run the `copy-review` skill on the deck.** For a large deck use a Luna pass (memory: large copy decks delegated). Apply the result verbatim.
- [ ] **Step 3: Replace the `alertCopy` draft strings.** Run `go test ./internal/console -run 'Alert|Render' -count=1` and expect PASS.
- [ ] **Step 4: Commit.** `git commit -m "console: approved alert copy"`

### Task 10: `/fleet/alerts` pages and token doors

**Files:**
- Create: `internal/console/alertpages.go`, `templates/ops_alerts.html`, `templates/ops_alerts_history.html`, `templates/alert_door.html`, plus `alertpages_test.go`
- Modify:
  - `server.go` (routes near :1753)
  - `opshell.go:30`: `{Key: "alerts", Href: "/fleet/alerts", Label: "Alerts"}` after Metrics
  - `opshots_test.go:30`
  - `testdata/claim-routes.txt`
  - `claim_invariant_fixtures_test.go`
  - `claim_invariant_probes_read_test.go`
  - `testdata/perf-budgets.txt`
- Record-write census:
  - create `internal/provision/fleet_alerts_census_test.go` with `fleetAlertsWriteCensusInventory()`, layered on `fleetPublicRoutesWriteCensusInventory()` and re-pinning `NewServer` (copy `operator_people_detail_census_test.go`)
  - modify `internal/provision/plan9_b8_census_test.go:369` to select `fleetAlertsWriteCensusInventory()`

**Interfaces:**
- **Operator routes** (`operatorOnly`, `server.go:3742`; POSTs carry the console's existing CSRF form token):
  - `GET /fleet/alerts`: connectors, plus rules with editable thresholds for `box_silent` and `cert_expiring` and read-only `host.env` names for box rules
  - `POST /fleet/alerts/connectors`: add slack, webhook or email
    - Slack sends a test with a confirm link.
    - Webhook sends a signed test, and 2xx confirms it.
    - Email sends a confirm link, rate limited (copy `signinSend`, `emailsignin_limits.go:192`, onto new `keyedWindow`s in `s.limits`).
  - `POST /fleet/alerts/connectors/{id}/test`, rules as in `sendTestAlert`
  - `POST /fleet/alerts/connectors/{id}/delete`
  - `POST /fleet/alerts/rules/{rule}`
  - `GET /fleet/alerts/history`: last 200 incidents
- **Public doors.** Each GET shows a confirm page, and each POST acts, so link scanners don't act:
  - `GET|POST /alerts/confirm/{token}`: action `confirm`, bound to the connector, 7-day expiry, one use
  - `GET|POST /alerts/unsubscribe/{token}`: action `unsubscribe`, bound to the connector, no expiry, idempotent. It disables the connector.
  - `GET|POST /alerts/snooze/{token}?for=1h|1d|1w`: action `snooze`, bound to (scope, rule, subject), 30-day expiry, reusable. Each use sets the snooze to now + duration and never adds to it. Any other `for` is refused.
- `GET /alerts/signing-key`: text/plain.

- [ ] **Step 1: Write failing tests.**
  - `TestFleetAlertsNotOperator404`
  - `TestFleetAlertsAddSlackSendsTestWithConfirm`
  - `TestFleetAlertsAddSlackRefusesNonSlackHost`
  - `TestFleetAlertsSecretNeverRendered`
  - `TestFleetAlertsRepeatedTestOnUnconfirmedEmailRefused`
  - `TestFleetAlertsBoxRuleThresholdReadOnly`
  - `TestAlertDoorGetDoesNotAct`
  - `TestAlertDoorWrongActionRefused`
  - `TestAlertDoorSnoozeInvalidDuration`
  - `TestAlertDoorSnoozeNotCumulative`
  - `TestAlertsConfirmRateLimit`
  - `TestAlertsSigningKeyServed`
  - Registry and census tests fail until each entry is added.
- [ ] **Step 2: Run them, expect FAIL.**
- [ ] **Step 3: Implement.** Templates copy `ops_boxes.html`. Strings come from Task 9. Avoid a literal `NN%` (`TestAppPageOwnerMetricsBoundary`).
- [ ] **Step 4: Run them, expect PASS.** Run `go test ./internal/console -run 'FleetAlerts|AlertDoor|AlertsConfirm|AlertsSigning|ClaimConsoleRouteCensus|Perf|OpShots' -count=1` and `go test ./internal/provision -run TestPlan9B8RecordWriteCensus -count=1`.
- [ ] **Step 5: Commit.** `git commit -m "console: /fleet/alerts pages and token doors"`

### Task 11: Docs, roll notes, census, gate

**Files:**
- Modify: `README.md` (alerting, near :923-942)
- Create: `docs/superpowers/notes/roll-fleet-alerts-1.md`

- [ ] **Step 1: README.** Document:
  - `/fleet/alerts`
  - the connector kinds and how each is confirmed
  - `CARLOS_ALERT_DISK_ETA_HOURS`
  - `CARLOS_ALERT_ENGINE_BEAT`
  - that box sinks now carry incident rules only
  - Slack URLs in `CARLOS_ALERT_WEBHOOK`
  - the seal key file and replica-only restores
  - at-least-once delivery
- [ ] **Step 2: Roll notes.**
  - **Order:** dev first (memory `roll-order-dev-first`).
  - **host.env:** set `CARLOS_ALERT_ENGINE_BEAT=/data/console/alert-engine.beat` on each console box.
  - **Live witness, needs Paul's go** (production-infrastructure rule):
    1. On one named dev box, run a scratch file under `/data/tmp/fleet-alerts-witness` that grows 50 MiB every 10 min (a `systemd-run --on-unit-active=10min` timer), with `CARLOS_ALERT_DISK_ETA_HOURS=100000` on that box.
    2. Expect one Slack message about 4 h 5 min after the file starts growing: 2 h of warm-up, the 2 h hold, then the 5 min group window.
    3. Delete the file and the timer, then restore the env.
    4. Expect a clear about 2 h later.
  - **A quicker check:** the Slack test message and its confirm link.
- [ ] **Step 3: Commit.** Commit everything, including the notes. `git commit -m "docs: fleet alerts README and roll notes"`
- [ ] **Step 4: Census.** Run `make census-card` on the final tree, then `make census-propose NAME=fleet-alerts-1 CLAIMS=<file>`, then commit the overlay. The reviewer approves it on #280.
- [ ] **Step 5: Gate.** Push. Then run `amadan ci status carlos/platform -branch design-fleet-alerts` against the exact pushed tip until it is green.

---

## R1 dispositions (Astra, `CODEX-FINDINGS-fleet-alerts-1-plan-R1.md`)

| # | Sev | Disposition |
|---|---|---|
| 1 | P1 | Accepted. `Proxy: nil`, revalidation on every send, `Unmap()`, a proxy-env test (Task 5). The box-address list is dropped from the spec (public box addresses only reach the public edge). |
| 2 | P1 | Accepted. URL-free `sendErr` categories, and `err_category` is the only stored error. Tests on the DB and on logs (Tasks 5, 6). |
| 3 | P1 | Accepted. `rootstate.OpenTrustedFileFrom` plus `Fstat`. Refuses non-regular files, symlinks and future mtimes. Missing-file behaviour is defined (Task 3). |
| 4 | P1 | Accepted. `owner_address` on seeded connectors, and operator status is rechecked before each send, including queued rows (Task 6). |
| 5 | P1 | Accepted. Test sends are refused for unconfirmed email and limited to 10/h (Tasks 6, 10, with an HTTP-route test). |
| 6 | P1 | Accepted. `CommitAlertStep` writes the incident and outbox in one transaction. At-least-once with a `delivery_id` is now stated in spec §6.1 (Tasks 4, 8). |
| 7 | P1 | Accepted by refusing up front. The engine never runs on a HostClaim console. One console per deployment is the existing invariant every console worker relies on (spec §5.2). |
| 8 | P1 | Accepted. `TrendNoGrowth` is a clearing verdict (Tasks 1, 2), and spec §7.1 is amended. |
| 9 | P1 | Accepted. The `alert_fires` history is independent of incidents (Tasks 4, 7). |
| 10 | P1 | Accepted. `notify_at` is open + 5 min, and fire and clear inside it is silent (Task 7; spec §6.2). |
| 11 | P1 | Accepted. Membership comes from `status/boxes/`, and `Gone` comes from object removal (Task 8). |
| 12 | P1 | Accepted by cutting. Box-rule thresholds stay in `host.env` and are shown read-only. Only console-evaluated thresholds are editable (spec §5.2). |
| 13 | P1 | Accepted. New `readDiskBytes` and probe, `alertNote` renamed, and the watcher tests and worker probe migrated (Tasks 2, 6, 8). |
| 14 | P1 | Accepted. `plan9_b8_census_test.go:369` now selects the new inventory (Task 10). |
| 15 | P2 | Accepted. `engineReads` conditional loaders, `aliasReadingsFrom`, and a five-pass recording test (Task 8). |
| 16 | P2 | Accepted. Action-bound token records with expiry and replay rules, GET shows and POST acts, unsubscribe in every email (Tasks 4, 6, 10). |
| 17 | P2 | Accepted. Slack confirms through the link in its test message. Webhook confirms on a 2xx signed test (Tasks 6, 10). |
| 18 | P2 | Accepted. Typed `alertOneOff` with rule and subject at every call site, persisted before return, with no global server binding (Task 8). |
| 19 | P2 | Accepted. Unreadable or new key paths raise `seal_key`, email still works, and `alert_seen` is imported at cutover (Task 8). |
| 20 | P2 | Accepted. The live witness has controlled growth, real timings and Paul's go. Commit before push (Task 11). |

## R2 dispositions (Astra, `CODEX-FINDINGS-fleet-alerts-1-plan-R2.md`)

| # | Sev | Disposition |
|---|---|---|
| 1 | P1 | Paul's ruling (2026-10-31): refuse in root mode. `engineBeatArmed` returns unarmed when `euid == 0`, before any path lookup, and the status line says why. Non-root agents use `os.Lstat`. There is no root read and no rootstate dependency (Task 3). |
| 2 | P1 | Paul's ruling (2026-10-31): a guard check. Task 8 Step 5's `git grep` must be empty, `go vet` compiles every test file, `opdashboard_test.go:147` and `jobs_test.go:188` are named, and the HostClaim probe asserts the refusal. Incident creation is tested without HostClaim. |
| 3 | P1 | Accepted. A grace period starts at arming, whether or not a beat was ever seen. `beatState` distinguishes the five states. Tests cover a never-created beat and a restart while missing (Task 3). |
| 4 | P2 | Accepted. The test asserts the exact request multiset over 5 passes (Task 8). |
| 5 | P2 | Accepted. `alertOneOffRow` carries the ID and time. Details move to `alert_incidents.details` in the consuming transaction. There's a restart test (Tasks 4, 8). |
| 6 | P2 | Accepted. A one-time transactional cutover (`AlertCutover`, marker `cutover_done`) with per-recipient fire and clear rows. Tests cover mixed recipients, a pending clear and a second start (Tasks 4, 8). |
| 7 | P2 | Accepted. The drain requires confirmation for every kind, and only `verify` rows are exempt (Task 6). |
| 8 | P2 | Accepted. The webhook body carries what, how long, what to do and a snooze URL, with a signed-delivery test (Task 6). |

## R3 dispositions (Astra, `CODEX-FINDINGS-fleet-alerts-1-plan-R3.md`)

| # | Sev | Disposition |
|---|---|---|
| 1 | P1 | Accepted. The deletion test now deletes 4 GiB, and a separate test covers sustained flat usage (Task 2). It was a wrong witness, not a model fault. |
| 2 | P2 | Removed by cutting (Paul, 2026-10-31). Console one-off pages stay on `alerting.Page`, which is armed only on HostClaim consoles as today, so nothing that works now is lost. The durable-signal-identity family failed three rounds running, so it was cut rather than patched again. |
| 3 | P2 | Accepted. Only rules with legacy notification history are marked notified at cutover. Everything else takes the ordinary path, with a fresh-database test (Task 8). |
