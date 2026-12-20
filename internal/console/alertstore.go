package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The alert engine's tables (fleet alerts spec §5, §6), kept here so the
// feature is one file to read: connectors and their subscriptions, rule
// settings, incidents, the flap history, the outbox, the action tokens the
// messages carry, snoozes, and a one-row marker table.
//
// Times are Unix seconds, and 0 is "never" except where a column is NULL
// for that. Connector, incident and outbox ids are AUTOINCREMENT, so a
// deleted connector's id is never handed to a new one: an old unsubscribe
// link or a queued row can only ever reach the connector it was made for.
func (s *Store) migrateAlerts() error {
	for _, stmt := range []string{
		// A destination owned by a scope ("fleet" or "account:<sqid>").
		// Email keeps its address in target_plain; Slack and webhook keep
		// their URL in target_sealed, sealed with the key file beside
		// console.db (alertseal.go), and target_hint is the part the page
		// may show. owner_address marks an operator's seeded personal
		// connector, rechecked against the operator list before each send.
		`CREATE TABLE IF NOT EXISTS alert_connectors (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  scope         TEXT NOT NULL,
  kind          TEXT NOT NULL,
  name          TEXT NOT NULL DEFAULT '',
  target_sealed BLOB,
  target_plain  TEXT,
  target_hint   TEXT NOT NULL DEFAULT '',
  owner_address TEXT,
  confirmed_at  INTEGER NOT NULL DEFAULT 0,
  failing_since INTEGER NOT NULL DEFAULT 0,
  suspended_at  INTEGER NOT NULL DEFAULT 0,
  needs_reentry INTEGER NOT NULL DEFAULT 0,
  created_by    TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL
);`,
		// One seeded personal connector per operator and scope, so seeding
		// twice can never send everything twice.
		`CREATE UNIQUE INDEX IF NOT EXISTS alert_connectors_owner ON alert_connectors (scope, owner_address) WHERE owner_address IS NOT NULL;`,
		// A rule's settings in a scope. No row: on, with the rule's default
		// threshold.
		`CREATE TABLE IF NOT EXISTS alert_rules (
  scope     TEXT NOT NULL,
  rule      TEXT NOT NULL,
  enabled   INTEGER NOT NULL DEFAULT 1,
  threshold REAL,
  PRIMARY KEY (scope, rule)
);`,
		`CREATE TABLE IF NOT EXISTS alert_subscriptions (
  scope        TEXT NOT NULL,
  rule         TEXT NOT NULL,
  connector_id INTEGER NOT NULL,
  PRIMARY KEY (scope, rule, connector_id)
);`,
		// One incident per (scope, rule) group (spec §6.2). closed_at is NULL
		// while it is open; members is a JSON array of subjects. notify_at is
		// opened_at + 5 min, and notified stays 0 until the first message is
		// queued.
		`CREATE TABLE IF NOT EXISTS alert_incidents (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  scope            TEXT NOT NULL,
  rule             TEXT NOT NULL,
  level            TEXT NOT NULL,
  opened_at        INTEGER NOT NULL,
  notify_at        INTEGER NOT NULL,
  last_seen_at     INTEGER NOT NULL,
  closed_at        INTEGER,
  close_reason     TEXT NOT NULL DEFAULT '',
  members          TEXT NOT NULL DEFAULT '[]',
  flapping         INTEGER NOT NULL DEFAULT 0,
  notified         INTEGER NOT NULL DEFAULT 0,
  last_reminder_at INTEGER NOT NULL DEFAULT 0,
  last_update_at   INTEGER NOT NULL DEFAULT 0
);`,
		`CREATE INDEX IF NOT EXISTS alert_incidents_open ON alert_incidents (scope, rule) WHERE closed_at IS NULL;`,
		// The flap history (spec §6.7): every fire per (scope, rule, subject),
		// kept an hour and independent of incidents, so fires across
		// incidents that opened and closed still count.
		`CREATE TABLE IF NOT EXISTS alert_fires (
  scope    TEXT NOT NULL,
  rule     TEXT NOT NULL,
  subject  TEXT NOT NULL,
  fired_at INTEGER NOT NULL
);`,
		`CREATE INDEX IF NOT EXISTS alert_fires_by_time ON alert_fires (fired_at);`,
		// Messages owed (spec §6.1). Written in the same transaction as the
		// incident change that owes them; sent_at stays NULL until a send
		// succeeds. body_json is the note without its links (ruling R-2):
		// the sender mints the snooze and unsubscribe tokens as it renders.
		// err_category is a URL-free category, never a raw error.
		`CREATE TABLE IF NOT EXISTS alert_outbox (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  delivery_id  TEXT NOT NULL UNIQUE,
  incident_id  INTEGER NOT NULL DEFAULT 0,
  connector_id INTEGER NOT NULL,
  kind         TEXT NOT NULL,
  body_json    BLOB NOT NULL,
  attempts     INTEGER NOT NULL DEFAULT 0,
  next_at      INTEGER NOT NULL DEFAULT 0,
  sent_at      INTEGER,
  err_category TEXT NOT NULL DEFAULT ''
);`,
		`CREATE INDEX IF NOT EXISTS alert_outbox_due ON alert_outbox (next_at) WHERE sent_at IS NULL;`,
		// Links in messages, stored as the SHA-256 of the raw token, each
		// bound to one action and its target.
		`CREATE TABLE IF NOT EXISTS alert_tokens (
  hash         TEXT PRIMARY KEY,
  action       TEXT NOT NULL,
  scope        TEXT NOT NULL,
  connector_id INTEGER,
  rule         TEXT,
  subject      TEXT,
  expires_at   INTEGER,
  used_at      INTEGER
);`,
		`CREATE TABLE IF NOT EXISTS alert_snoozes (
  scope   TEXT NOT NULL,
  rule    TEXT NOT NULL,
  subject TEXT NOT NULL,
  until   INTEGER NOT NULL,
  PRIMARY KEY (scope, rule, subject)
);`,
		// The hub that last listed each app copy (app alerts addendum §3.2):
		// the copy key, the incarnation listed and the hub's sample time,
		// in Unix NANOseconds (0 unknown), since the omission test compares
		// it with a later report's. Written in the heartbeat pass's step
		// commit; a row goes when its copy is judged gone, not with the
		// app (alertappstore.go).
		`CREATE TABLE IF NOT EXISTS alert_copy_listings (
  account     TEXT NOT NULL,
  app         TEXT NOT NULL,
  host        TEXT NOT NULL,
  fleet       TEXT NOT NULL,
  box         TEXT NOT NULL,
  incarnation TEXT NOT NULL DEFAULT '',
  hub         TEXT NOT NULL DEFAULT '',
  sampled_at  INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account, app, host, fleet, box)
);`,
		// One app's setting for a rule in a scope (addendum §5), account
		// being the sqid. No row: the scope's alert_rules setting applies; a
		// NULL threshold keeps the scope's threshold and only sets enabled.
		// Deleted with the app (forgetAppAlertRulesTx).
		`CREATE TABLE IF NOT EXISTS alert_app_rules (
  scope     TEXT NOT NULL,
  account   TEXT NOT NULL,
  app       TEXT NOT NULL,
  rule      TEXT NOT NULL,
  enabled   INTEGER NOT NULL,
  threshold REAL,
  PRIMARY KEY (scope, account, app, rule)
);`,
		// Markers; cutover_done is the watcher-to-engine cutover's, digest_day
		// the last day a digest was queued for.
		`CREATE TABLE IF NOT EXISTS alert_meta (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	// told: a fire, update or reminder row, or a digest listing the
	// incident, was queued for it at least once (insertAlertOutbox sets it in the same transaction). A copy
	// incident's clear is owed only then (app alerts addendum §5.1). Added,
	// not in the CREATE above, so an older database gains it; 0 on every
	// row it had, none of which is a copy incident.
	if _, err := s.db.ExecContext(context.Background(), `ALTER TABLE alert_incidents ADD COLUMN told INTEGER NOT NULL DEFAULT 0`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return s.migrateAlertEmailClock()
}

// migrateAlertEmailClock adds last_email_update_at, email's own update clock
// (alertengine.go). An incident already open starts from its last update,
// which email was sent too; one set with the reminder clock was a reminder.
func (s *Store) migrateAlertEmailClock() error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `ALTER TABLE alert_incidents ADD COLUMN last_email_update_at INTEGER NOT NULL DEFAULT 0`)
	if err != nil && strings.Contains(err.Error(), "duplicate column") {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE alert_incidents SET last_email_update_at = last_update_at WHERE last_update_at != last_reminder_at`); err != nil {
		return err
	}
	return tx.Commit()
}

// Connector kinds. SMS is not in this plan.
const (
	alertConnectorEmail   = "email"
	alertConnectorSlack   = "slack"
	alertConnectorWebhook = "webhook"
)

// alertOutboxKinds are the outbox row kinds. verify covers the email
// confirm link, the Slack test with its link and the signed webhook test:
// the only rows an unconfirmed connector may receive.
var alertOutboxKinds = map[string]bool{
	"fire": true, "clear": true, "update": true, "reminder": true, "verify": true, "suspended": true,
	alertKindDigest: true,
}

// Token actions.
const (
	alertTokenConfirm     = "confirm"
	alertTokenUnsubscribe = "unsubscribe"
	alertTokenSnooze      = "snooze"
)

// errAlertTokenInvalid is every refused token: unknown, for another
// action, expired, or a confirm already used. The three refusals of a token
// that does exist wrap it, so a door can say which (alertpages.go).
var (
	errAlertTokenInvalid = errors.New("alert token not valid")
	errAlertTokenAction  = fmt.Errorf("%w: minted for another action", errAlertTokenInvalid)
	errAlertTokenExpired = fmt.Errorf("%w: expired", errAlertTokenInvalid)
	errAlertTokenUsed    = fmt.Errorf("%w: already used", errAlertTokenInvalid)
)

// alertSuspendAfter is how long a connector fails before it is suspended
// (spec §5.3).
const alertSuspendAfter = 24 * time.Hour

// alertFlapWindow is how long the flap history is kept (spec §6.7).
const alertFlapWindow = time.Hour

// Outbox retries back off from a minute, doubling, to a 12-hour cap.
const (
	alertRetryFirst = time.Minute
	alertRetryCap   = 12 * time.Hour
)

// alertConnector is one alert_connectors row without its target, which
// only AlertConnectorTarget reads.
type alertConnector struct {
	ID                                          int64
	Scope, Kind, Name, TargetHint, OwnerAddress string
	Confirmed, Suspended, NeedsReentry          bool
	// Unsubscribed is a connector its recipient turned off from an
	// unsubscribe link (the alert_meta unsubscribed:<id> marker). Only a
	// confirm link it is sent afterwards turns it back on (ruling R-37).
	Unsubscribed              bool
	FailingSince, SuspendedAt time.Time
	// CreatedBy is the address that added it, for the page.
	CreatedBy string
}

// alertRuleSetting is a rule's settings in one scope. A nil Threshold is
// the rule's default.
type alertRuleSetting struct {
	Enabled      bool
	Threshold    *float64
	ConnectorIDs []int64
}

// alertIncident is one alert_incidents row. A zero ClosedAt is open. ID 0
// is an incident CommitAlertStep has not written yet. stepIncidents
// (alertengine.go) gives two fields a meaning of their own:
//
//   - Members is the subjects firing now, in join order. On a quiet
//     flapping incident it is the members that left and are not gone,
//     none if every one went gone (ruling R-39), and on a closed row the
//     members it had when it closed.
//   - LastSeenAt is zero while any member fires. On a flapping incident it
//     is the time it went quiet, and on a closed row when it stopped.
//
// LastReminderAt is the last fire or reminder, LastUpdateAt the last
// update or reminder. A reminder counts from the later of the two; an
// update waits 30 minutes after LastReminderAt and an hour after
// LastUpdateAt (ruling R-19). LastEmailUpdateAt is the last update email was
// owed.
type alertIncident struct {
	ID                                       int64
	Scope, Rule, Level                       string
	OpenedAt, NotifyAt, LastSeenAt, ClosedAt time.Time
	CloseReason                              string
	Members                                  []string
	Flapping, Notified                       bool
	LastReminderAt, LastUpdateAt             time.Time
	LastEmailUpdateAt                        time.Time
	// Told is the told column: a fire, update or reminder row, or a digest
	// listing it, was queued at least once. Read by AlertStepInputs and set only by
	// insertAlertOutbox, never by writeAlertIncident.
	Told bool
}

// quiet reports whether an open flapping incident is in its quiet hold: no
// member firing, held until an hour after LastSeenAt (spec §6.7).
func (in alertIncident) quiet() bool {
	return in.ClosedAt.IsZero() && in.Flapping && !in.LastSeenAt.IsZero()
}

// firingMembers is the subjects firing now: nil while quiet or closed.
func (in alertIncident) firingMembers() []string {
	if in.quiet() || !in.ClosedAt.IsZero() {
		return nil
	}
	return slices.Clone(in.Members)
}

// alertOutboxRow is one alert_outbox row. An empty DeliveryID is minted at
// insert; IncidentID 0 is a message tied to no incident (a cutover clear, a
// verify, a suspension notice, a digest). Tells, on a digest alone and not
// stored, is the incidents it lists.
type alertOutboxRow struct {
	ID                      int64
	DeliveryID              string
	IncidentID, ConnectorID int64
	Kind                    string
	Body                    []byte
	Attempts                int
	NextAt                  time.Time
	Tells                   []int64
}

// alertKey names one thing a rule fires on: a box, an app, a service.
type alertKey struct{ Scope, Rule, Subject string }

// alertFire is one entry in the flap history.
type alertFire struct {
	Key alertKey
	At  time.Time
}

// alertToken is one alert_tokens row. confirm and unsubscribe are bound to
// a connector; snooze to (scope, rule, subject). A zero ExpiresAt never
// expires.
type alertToken struct {
	Action, Scope     string
	ConnectorID       int64
	Rule, Subject     string
	ExpiresAt, UsedAt time.Time
}

func alertUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func alertTime(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0).UTC()
}

func alertNullUnix(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.Unix(), Valid: !t.IsZero()}
}

func alertNullTime(v sql.NullInt64) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return time.Unix(v.Int64, 0).UTC()
}

// ---- the step ----------------------------------------------------------------

// AlertStepInputs is what the incident step reads: every open incident, and
// the flap history inside the last hour by key, oldest first. Fires older
// than the hour are pruned here, the one place each pass passes now.
func (s *Store) AlertStepInputs(now time.Time) (open []alertIncident, recentFires map[alertKey][]time.Time, err error) {
	since := now.Add(-alertFlapWindow).Unix()
	if _, err := s.db.Exec(`DELETE FROM alert_fires WHERE fired_at < ?`, since); err != nil {
		return nil, nil, err
	}
	rows, err := s.db.Query(`SELECT id, scope, rule, level, opened_at, notify_at, last_seen_at, close_reason, members,
 flapping, notified, last_reminder_at, last_update_at, last_email_update_at, told FROM alert_incidents WHERE closed_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var in alertIncident
		var opened, notify, seen, reminder, update, emailUpdate int64
		var members string
		if err := rows.Scan(&in.ID, &in.Scope, &in.Rule, &in.Level, &opened, &notify, &seen, &in.CloseReason, &members,
			&in.Flapping, &in.Notified, &reminder, &update, &emailUpdate, &in.Told); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal([]byte(members), &in.Members); err != nil {
			return nil, nil, fmt.Errorf("alert incident %d members: %w", in.ID, err)
		}
		in.OpenedAt, in.NotifyAt, in.LastSeenAt = alertTime(opened), alertTime(notify), alertTime(seen)
		in.LastReminderAt, in.LastUpdateAt, in.LastEmailUpdateAt = alertTime(reminder), alertTime(update), alertTime(emailUpdate)
		open = append(open, in)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()

	recentFires = map[alertKey][]time.Time{}
	frows, err := s.db.Query(`SELECT scope, rule, subject, fired_at FROM alert_fires WHERE fired_at >= ? ORDER BY fired_at, rowid`, since)
	if err != nil {
		return nil, nil, err
	}
	defer frows.Close()
	for frows.Next() {
		var k alertKey
		var at int64
		if err := frows.Scan(&k.Scope, &k.Rule, &k.Subject, &at); err != nil {
			return nil, nil, err
		}
		recentFires[k] = append(recentFires[k], time.Unix(at, 0).UTC())
	}
	return open, recentFires, frows.Err()
}

// alertStepExtras is what a step commits beside its incidents: the copy
// listings it moved and the ones it dropped (app alerts addendum §3.2), and
// the day whose digest its outbox rows hold, "" for none (alertDigest).
type alertStepExtras struct {
	Listings     []copyListing
	DropListings []copyID
	DigestDay    string
}

// CommitAlertStep is CommitAlertStepWith with no extras.
func (s *Store) CommitAlertStep(changed []alertIncident, fires []alertFire, outbox []alertOutboxRow) error {
	return s.CommitAlertStepWith(context.Background(), changed, fires, outbox, alertStepExtras{})
}

// CommitAlertStepWith writes one pass's incident changes, fires, outbox rows
// and extras in one transaction (spec §6.1): either the transition and every
// message it owes are recorded, or none of it is, so a crash can lose no
// clear, and a copy listing never moves without the step that read it. An
// incident with ID 0 is inserted; any other is updated, and one that is not
// there refuses the whole step. A committed insert sets the ID of its entry
// in changed.
func (s *Store) CommitAlertStepWith(ctx context.Context, changed []alertIncident, fires []alertFire, outbox []alertOutboxRow, extras alertStepExtras) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, in := range changed {
		if err := writeAlertIncident(tx, in); err != nil {
			return err
		}
		if in.ID == 0 {
			// The caller's slice learns the new id: the dashboard's view of
			// what is firing names the incident (feedAlertsNow).
			if err := tx.QueryRowContext(ctx, `SELECT last_insert_rowid()`).Scan(&changed[i].ID); err != nil {
				return err
			}
		}
	}
	for _, f := range fires {
		if _, err := tx.ExecContext(ctx, `INSERT INTO alert_fires (scope, rule, subject, fired_at) VALUES (?, ?, ?, ?)`,
			f.Key.Scope, f.Key.Rule, f.Key.Subject, f.At.Unix()); err != nil {
			return err
		}
	}
	if extras.DigestDay != "" {
		if err := setAlertDigestDay(ctx, tx, extras.DigestDay); err != nil {
			return err
		}
	}
	for _, r := range outbox {
		if err := insertAlertOutbox(ctx, tx, r); err != nil {
			return err
		}
	}
	if err := upsertCopyListings(ctx, tx, extras.Listings); err != nil {
		return err
	}
	if err := deleteCopyListings(ctx, tx, extras.DropListings); err != nil {
		return err
	}
	return tx.Commit()
}

func writeAlertIncident(tx *sql.Tx, in alertIncident) error {
	members := in.Members
	if members == nil {
		members = []string{}
	}
	mj, err := json.Marshal(members)
	if err != nil {
		return err
	}
	args := []any{in.Scope, in.Rule, in.Level, alertUnix(in.OpenedAt), alertUnix(in.NotifyAt), alertUnix(in.LastSeenAt),
		alertNullUnix(in.ClosedAt), in.CloseReason, string(mj), in.Flapping, in.Notified,
		alertUnix(in.LastReminderAt), alertUnix(in.LastUpdateAt), alertUnix(in.LastEmailUpdateAt)}
	if in.ID == 0 {
		_, err := tx.Exec(`INSERT INTO alert_incidents (scope, rule, level, opened_at, notify_at, last_seen_at, closed_at,
 close_reason, members, flapping, notified, last_reminder_at, last_update_at, last_email_update_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
		return err
	}
	res, err := tx.Exec(`UPDATE alert_incidents SET scope = ?, rule = ?, level = ?, opened_at = ?, notify_at = ?, last_seen_at = ?,
 closed_at = ?, close_reason = ?, members = ?, flapping = ?, notified = ?, last_reminder_at = ?, last_update_at = ?, last_email_update_at = ? WHERE id = ?`,
		append(args, in.ID)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("alert incident %d: not found (%v)", in.ID, err)
	}
	return nil
}

// insertAlertOutbox queues r inside tx, minting a delivery id when r has
// none. A repeated delivery id is an error. AlertCutover's callback queues
// through it too.
func insertAlertOutbox(ctx context.Context, tx *sql.Tx, r alertOutboxRow) error {
	if !alertOutboxKinds[r.Kind] {
		return fmt.Errorf("alert outbox: unknown kind %q", r.Kind)
	}
	if r.DeliveryID == "" {
		id, err := newAlertDeliveryID()
		if err != nil {
			return err
		}
		r.DeliveryID = id
	}
	body := r.Body
	if body == nil {
		body = []byte{}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO alert_outbox (delivery_id, incident_id, connector_id, kind, body_json, attempts, next_at)
 VALUES (?, ?, ?, ?, ?, ?, ?)`, r.DeliveryID, r.IncidentID, r.ConnectorID, r.Kind, body, r.Attempts, alertUnix(r.NextAt)); err != nil {
		return err
	}
	// The incident's told flag, in the same transaction as the row: once
	// told, a clear is owed whatever later happens to the row.
	tells := r.Tells
	if alertToldKinds[r.Kind] && r.IncidentID != 0 {
		tells = []int64{r.IncidentID}
	}
	for _, id := range tells {
		if _, err := tx.ExecContext(ctx, `UPDATE alert_incidents SET told = 1 WHERE id = ? AND told = 0`, id); err != nil {
			return err
		}
	}
	return nil
}

// alertToldKinds are the outbox kinds that tell a connector their row's
// incident is open, and so set its told flag. A digest names its own (Tells).
var alertToldKinds = map[string]bool{alertKindFire: true, alertKindUpdate: true, alertKindReminder: true}

// AlertCutover runs f and records cutover_done in one transaction, only when
// the marker is absent: the watcher-to-engine cutover runs once, and a
// restart after it (or after it failed and rolled back) does the right
// thing. ran reports that f ran and committed.
func (s *Store) AlertCutover(f func(tx *sql.Tx) error) (ran bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM alert_meta WHERE k = 'cutover_done'`).Scan(&n); err != nil {
		return false, err
	}
	if n > 0 {
		return false, nil
	}
	if err := f(tx); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO alert_meta (k, v) VALUES ('cutover_done', ?)`, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// insertAlertIncidentTx inserts the new incident in (ID 0) inside tx and
// returns its id, for a caller that queues its rows in the same tx.
func insertAlertIncidentTx(tx *sql.Tx, in alertIncident) (int64, error) {
	if in.ID != 0 {
		return 0, fmt.Errorf("alert incident %d: already stored", in.ID)
	}
	if err := writeAlertIncident(tx, in); err != nil {
		return 0, err
	}
	var id int64
	err := tx.QueryRow(`SELECT last_insert_rowid()`).Scan(&id)
	return id, err
}

// alertSeenFiring is the watcher's delivery history the cutover imports:
// for each (box, rule), the addresses alert_seen says were last told it is
// firing. Only box alert rows: the claim-SQL receipt rows, geoip's per
// reason rows, demo notices and the no-mailbox stand-in are not box alerts.
func alertSeenFiring(tx *sql.Tx) (map[[2]string][]string, error) {
	rows, err := tx.Query(`SELECT box, rule, address FROM alert_seen WHERE firing != 0 ORDER BY box, rule, address`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]string][]string{}
	for rows.Next() {
		var box, rule, addr string
		if err := rows.Scan(&box, &rule, &addr); err != nil {
			return nil, err
		}
		if box == sqlReceiptAlertBox || box == demoAlertSeenBox || addr == noMailboxAddress || strings.Contains(rule, "@") {
			continue
		}
		k := [2]string{box, rule}
		out[k] = append(out[k], addr)
	}
	return out, rows.Err()
}

// seedOperatorAlertConnectors gives each operator in ops a personal email
// connector in scope fleet for their sign-in address, already confirmed
// (spec §5.2: signing in proved they own it), inside tx. Each address is
// seeded once ever (ruling R-24): an alert_meta row seeded:<address>,
// written with the connector, records it, so an operator who deletes their
// connector does not get it back. One that already has a connector keeps
// it: the (scope, owner_address) index makes the insert idempotent. The
// result is each operator's connector id, for those that have one.
func seedOperatorAlertConnectors(tx *sql.Tx, ops []string, now time.Time) (map[string]int64, error) {
	out := map[string]int64{}
	for _, addr := range ops {
		res, err := tx.Exec(`INSERT OR IGNORE INTO alert_meta (k, v) VALUES (?, ?)`, alertSeededMarker(addr), now.UTC().Format(time.RFC3339))
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n == 1 {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO alert_connectors (scope, kind, name, target_plain, target_hint, owner_address,
 confirmed_at, created_by, created_at) VALUES (?, ?, '', ?, ?, ?, ?, ?, ?)`,
				alertScopeFleet, alertConnectorEmail, addr, addr, addr, now.Unix(), addr, now.Unix()); err != nil {
				return nil, err
			}
		}
		var id int64
		err = tx.QueryRow(`SELECT id FROM alert_connectors WHERE scope = ? AND owner_address = ?`, alertScopeFleet, addr).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue // seeded before and since deleted
		}
		if err != nil {
			return nil, err
		}
		out[addr] = id
	}
	return out, nil
}

// alertSeededMarker is the alert_meta key recording that addr was seeded.
func alertSeededMarker(addr string) string {
	return "seeded:" + strings.ToLower(strings.TrimSpace(addr))
}

// SeedOperatorAlertConnectors is seedOperatorAlertConnectors in a
// transaction of its own, for a start after the cutover has run.
func (s *Store) SeedOperatorAlertConnectors(ops []string, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := seedOperatorAlertConnectors(tx, ops, now); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- the outbox --------------------------------------------------------------

// DueOutbox is up to limit unsent rows due at now, earliest first.
func (s *Store) DueOutbox(now time.Time, limit int) ([]alertOutboxRow, error) {
	rows, err := s.db.Query(`SELECT id, delivery_id, incident_id, connector_id, kind, body_json, attempts, next_at
 FROM alert_outbox WHERE sent_at IS NULL AND next_at <= ? ORDER BY next_at, id LIMIT ?`, now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alertOutboxRow
	for rows.Next() {
		var r alertOutboxRow
		var next int64
		if err := rows.Scan(&r.ID, &r.DeliveryID, &r.IncidentID, &r.ConnectorID, &r.Kind, &r.Body, &r.Attempts, &next); err != nil {
			return nil, err
		}
		r.NextAt = alertTime(next)
		out = append(out, r)
	}
	return out, rows.Err()
}

// FinishOutbox records one attempt at row id. ok marks it sent; otherwise
// the attempt is counted and the row is due again after 1 min·2^attempts
// (attempts before this one), capped at 12 hours. cat is a URL-free error
// category (alertdial.go), the only error the outbox keeps.
func (s *Store) FinishOutbox(id int64, cat string, ok bool, now time.Time) error {
	if ok {
		_, err := s.db.Exec(`UPDATE alert_outbox SET sent_at = ?, err_category = ? WHERE id = ?`, now.Unix(), cat, id)
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var attempts int
	err = tx.QueryRow(`SELECT attempts FROM alert_outbox WHERE id = ?`, id).Scan(&attempts)
	if err == sql.ErrNoRows {
		return nil // deleted since it was read (a revoked operator's row)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE alert_outbox SET attempts = ?, next_at = ?, err_category = ? WHERE id = ?`,
		attempts+1, now.Add(alertRetryBackoff(attempts)).Unix(), cat, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DropOutbox deletes unsent row id, one that can never be sent: its body
// does not decode, or its connector is gone.
func (s *Store) DropOutbox(id int64) error {
	_, err := s.db.Exec(`DELETE FROM alert_outbox WHERE id = ? AND sent_at IS NULL`, id)
	return err
}

// HoldConnectorOutbox moves connector id's unsent rows due before until to
// until, recording cat, without counting an attempt (ruling R-14): rows
// that may not go to it yet (suspended, unconfirmed, needing re-entry) wait
// in one statement instead of filling the head of the queue. verifyToo
// false leaves its verify rows due, which an unconfirmed connector may
// still receive.
func (s *Store) HoldConnectorOutbox(id int64, cat string, verifyToo bool, until time.Time) error {
	_, err := s.db.Exec(`UPDATE alert_outbox SET next_at = ?, err_category = ?
 WHERE connector_id = ? AND sent_at IS NULL AND next_at < ? AND (? OR kind != 'verify')`,
		until.Unix(), cat, id, until.Unix(), verifyToo)
	return err
}

// DeferConnectorOutbox moves connector id's other unsent rows due before
// failed row's retry time to that time, unsent and without counting an
// attempt: one dead endpoint costs one failed send a pass, not one per
// row queued for it.
func (s *Store) DeferConnectorOutbox(id, failed int64) error {
	_, err := s.db.Exec(`UPDATE alert_outbox SET next_at = (SELECT next_at FROM alert_outbox WHERE id = ?)
 WHERE connector_id = ? AND sent_at IS NULL AND id != ? AND next_at < (SELECT next_at FROM alert_outbox WHERE id = ?)`,
		failed, id, failed, failed)
	return err
}

func alertRetryBackoff(attempts int) time.Duration {
	d := alertRetryFirst
	for i := 0; i < attempts && d < alertRetryCap; i++ {
		d *= 2
	}
	return min(d, alertRetryCap)
}

// ---- connectors --------------------------------------------------------------

const alertConnectorColumns = `id, scope, kind, name, target_hint, COALESCE(owner_address, ''), confirmed_at,
 suspended_at, needs_reentry, failing_since, created_by,
 EXISTS (SELECT 1 FROM alert_meta WHERE k = 'unsubscribed:' || alert_connectors.id)`

func scanAlertConnector(row interface{ Scan(...any) error }) (alertConnector, error) {
	var c alertConnector
	var confirmed, suspended, failing int64
	if err := row.Scan(&c.ID, &c.Scope, &c.Kind, &c.Name, &c.TargetHint, &c.OwnerAddress, &confirmed,
		&suspended, &c.NeedsReentry, &failing, &c.CreatedBy, &c.Unsubscribed); err != nil {
		return alertConnector{}, err
	}
	c.Confirmed, c.Suspended, c.FailingSince, c.SuspendedAt = confirmed != 0, suspended != 0, alertTime(failing), alertTime(suspended)
	return c, nil
}

// AlertConnectors is every connector in scope, oldest first.
func (s *Store) AlertConnectors(scope string) ([]alertConnector, error) {
	rows, err := s.db.Query(`SELECT `+alertConnectorColumns+` FROM alert_connectors WHERE scope = ? ORDER BY id`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alertConnector
	for rows.Next() {
		c, err := scanAlertConnector(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AlertConnector is connector id, read fresh before each send.
// sql.ErrNoRows: it has been deleted.
func (s *Store) AlertConnector(id int64) (alertConnector, error) {
	return scanAlertConnector(s.db.QueryRow(`SELECT `+alertConnectorColumns+` FROM alert_connectors WHERE id = ?`, id))
}

// ResumeAlertConnector lifts connector id's suspension and clears its
// failing clock, after a test send got through (ruling R-11): the way back
// for a connector suspended because sending failed, short of deleting and
// re-adding it.
//
// A connector its recipient unsubscribed is left off (ruling R-37): an
// operator's test is not the recipient's consent. Only a confirm link the
// recipient opens turns it back on (ConfirmAlertConnectorByToken).
func (s *Store) ResumeAlertConnector(id int64) error {
	_, err := s.db.Exec(`UPDATE alert_connectors SET suspended_at = 0, failing_since = 0
 WHERE id = ? AND NOT EXISTS (SELECT 1 FROM alert_meta WHERE k = ?)`, id, alertUnsubscribedMarker(id))
	return err
}

// AlertUnsubscribes is when each connector carrying an unsubscribed:<id>
// marker was turned off from its link, by connector id.
func (s *Store) AlertUnsubscribes() (map[int64]time.Time, error) {
	rows, err := s.db.Query(`SELECT k, v FROM alert_meta WHERE k LIKE 'unsubscribed:%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]time.Time{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		var id int64
		if _, err := fmt.Sscanf(k, "unsubscribed:%d", &id); err != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return nil, fmt.Errorf("alert meta %s: %w", k, err)
		}
		out[id] = at.UTC()
	}
	return out, rows.Err()
}

// AddAlertConnector stores c with its target: sealed for Slack and webhook,
// plain for email, never both. c.Confirmed stores it already confirmed (an
// operator's seeded sign-in address). A second connector with the same
// scope and OwnerAddress is refused.
func (s *Store) AddAlertConnector(c alertConnector, sealed []byte, plain string) (int64, error) {
	return insertAlertConnector(s.db, c, sealed, plain, time.Now())
}

// AddAlertConnectorVerify is AddAlertConnector and the verify row owed to
// the new connector (its confirm link, or its Slack test with one), queued
// due at now, in one transaction: a connector is never left waiting for a
// confirmation nobody queued. verify is the row's note, as the drain reads
// it.
func (s *Store) AddAlertConnectorVerify(c alertConnector, sealed []byte, plain string, verify []byte, now time.Time) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := insertAlertConnector(tx, c, sealed, plain, now)
	if err != nil {
		return 0, err
	}
	if err := insertAlertOutbox(context.Background(), tx, alertOutboxRow{ConnectorID: id, Kind: "verify", Body: verify, NextAt: now}); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func insertAlertConnector(ex interface {
	Exec(string, ...any) (sql.Result, error)
}, c alertConnector, sealed []byte, plain string, at time.Time) (int64, error) {
	switch c.Kind {
	case alertConnectorEmail:
		if plain == "" || sealed != nil {
			return 0, errors.New("alert connector: email keeps a plain address and nothing sealed")
		}
	case alertConnectorSlack, alertConnectorWebhook:
		if len(sealed) == 0 || plain != "" {
			return 0, fmt.Errorf("alert connector: %s keeps a sealed target and nothing plain", c.Kind)
		}
	default:
		return 0, fmt.Errorf("alert connector: unknown kind %q", c.Kind)
	}
	if c.Scope == "" {
		return 0, errors.New("alert connector: no scope")
	}
	now := at.Unix()
	var confirmed int64
	if c.Confirmed {
		confirmed = now
	}
	res, err := ex.Exec(`INSERT INTO alert_connectors (scope, kind, name, target_sealed, target_plain, target_hint, owner_address,
 confirmed_at, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.Scope, c.Kind, c.Name, nullBytes(sealed), sql.NullString{String: plain, Valid: plain != ""}, c.TargetHint,
		sql.NullString{String: c.OwnerAddress, Valid: c.OwnerAddress != ""}, confirmed, c.CreatedBy, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// ConfirmAlertConnector marks id confirmed. Confirming twice keeps the first
// time.
func (s *Store) ConfirmAlertConnector(id int64) error {
	_, err := s.db.Exec(`UPDATE alert_connectors SET confirmed_at = ? WHERE id = ? AND confirmed_at = 0`, time.Now().Unix(), id)
	return err
}

// DeleteAlertConnector deletes connector id from scope, with its
// subscriptions, its unsent outbox rows and its tokens. sql.ErrNoRows: no
// such connector in that scope. A seeded connector's owner keeps their
// seeded marker, so it is not seeded again (ruling R-24).
func (s *Store) DeleteAlertConnector(scope string, id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteAlertConnectorTx(tx, scope, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteRevokedOperatorConnector is DeleteAlertConnector for a seeded
// connector whose owner is no longer an operator: it also deletes owner's
// seeded marker in the same transaction (ruling R-26), so an operator
// granted again is seeded again.
func (s *Store) DeleteRevokedOperatorConnector(scope string, id int64, owner string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteAlertConnectorTx(tx, scope, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM alert_meta WHERE k = ?`, alertSeededMarker(owner)); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteAlertConnectorTx(tx *sql.Tx, scope string, id int64) error {
	res, err := tx.Exec(`DELETE FROM alert_connectors WHERE scope = ? AND id = ?`, scope, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	for _, stmt := range []string{
		`DELETE FROM alert_subscriptions WHERE connector_id = ?`,
		`DELETE FROM alert_outbox WHERE connector_id = ? AND sent_at IS NULL`,
		`DELETE FROM alert_tokens WHERE connector_id = ?`,
	} {
		if _, err := tx.Exec(stmt, id); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DELETE FROM alert_meta WHERE k = ?`, alertUnsubscribedMarker(id))
	return err
}

// AlertConnectorTarget is connector id's stored target: sealed for Slack
// and webhook, plain for email.
func (s *Store) AlertConnectorTarget(id int64) (sealed []byte, plain string, err error) {
	var p sql.NullString
	err = s.db.QueryRow(`SELECT target_sealed, target_plain FROM alert_connectors WHERE id = ?`, id).Scan(&sealed, &p)
	return sealed, p.String, err
}

// SetConnectorHealth records a send's outcome. A success clears the failing
// clock; a failure starts it, and the failure that finds it 24 hours old
// suspends the connector (spec §5.3). suspendedNow is true for that one
// call only, so the scope's owners are told once.
func (s *Store) SetConnectorHealth(id int64, ok bool, now time.Time) (suspendedNow bool, err error) {
	if ok {
		_, err := s.db.Exec(`UPDATE alert_connectors SET failing_since = 0 WHERE id = ?`, id)
		return false, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var failing, suspended int64
	if err := tx.QueryRow(`SELECT failing_since, suspended_at FROM alert_connectors WHERE id = ?`, id).Scan(&failing, &suspended); err != nil {
		return false, err
	}
	switch {
	case failing == 0:
		_, err = tx.Exec(`UPDATE alert_connectors SET failing_since = ? WHERE id = ?`, now.Unix(), id)
	case suspended == 0 && now.Sub(time.Unix(failing, 0)) >= alertSuspendAfter:
		_, err = tx.Exec(`UPDATE alert_connectors SET suspended_at = ? WHERE id = ?`, now.Unix(), id)
		suspendedNow = true
	default:
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return suspendedNow, nil
}

// SealedAlertTargets is every sealed target not yet marked as needing
// re-entry, by connector id, for the engine's first pass to try with the
// key in use (ruling R-38). Email connectors have none: their addresses
// are not sealed.
func (s *Store) SealedAlertTargets() (map[int64][]byte, error) {
	rows, err := s.db.Query(`SELECT id, target_sealed FROM alert_connectors WHERE target_sealed IS NOT NULL AND needs_reentry = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]byte{}
	for rows.Next() {
		var id int64
		var sealed []byte
		if err := rows.Scan(&id, &sealed); err != nil {
			return nil, err
		}
		out[id] = sealed
	}
	return out, rows.Err()
}

// MarkConnectorNeedsReentry marks connector id as needing re-entry: the
// key in use cannot open its sealed target, so its URL must be entered
// again (ruling R-38). The mark persists, so seal_key fires and the page
// says so on every pass until it is re-entered. Only a connector with a
// sealed target is marked; marked is true when it was not already.
func (s *Store) MarkConnectorNeedsReentry(id int64) (marked bool, err error) {
	res, err := s.db.Exec(`UPDATE alert_connectors SET needs_reentry = 1 WHERE id = ? AND target_sealed IS NOT NULL AND needs_reentry = 0`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ---- rules -------------------------------------------------------------------

// AlertRuleSettings is every rule in scope with a settings row or a
// subscription. A rule absent from the map is on, with its default
// threshold and no subscriptions of its own.
func (s *Store) AlertRuleSettings(scope string) (map[string]alertRuleSetting, error) {
	out := map[string]alertRuleSetting{}
	rows, err := s.db.Query(`SELECT rule, enabled, threshold FROM alert_rules WHERE scope = ?`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rule string
		var st alertRuleSetting
		var th sql.NullFloat64
		if err := rows.Scan(&rule, &st.Enabled, &th); err != nil {
			return nil, err
		}
		if th.Valid {
			st.Threshold = &th.Float64
		}
		out[rule] = st
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	srows, err := s.db.Query(`SELECT rule, connector_id FROM alert_subscriptions WHERE scope = ? ORDER BY rule, connector_id`, scope)
	if err != nil {
		return nil, err
	}
	defer srows.Close()
	for srows.Next() {
		var rule string
		var id int64
		if err := srows.Scan(&rule, &id); err != nil {
			return nil, err
		}
		st, ok := out[rule]
		if !ok {
			st.Enabled = true
		}
		st.ConnectorIDs = append(st.ConnectorIDs, id)
		out[rule] = st
	}
	return out, srows.Err()
}

// SetAlertRule replaces rule's settings and subscriptions in scope. Every
// connector must belong to scope: one scope's alerts never reach another's
// connector. Switching a rule off also deletes its incidents' unsent rows,
// and takes it out of unsent digests, in the same transaction (ruling R-42): a rule that is off sends nothing,
// including a fire still waiting on a retry.
func (s *Store) SetAlertRule(scope, rule string, st alertRuleSetting) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var th sql.NullFloat64
	if st.Threshold != nil {
		th = sql.NullFloat64{Float64: *st.Threshold, Valid: true}
	}
	if _, err := tx.Exec(`INSERT INTO alert_rules (scope, rule, enabled, threshold) VALUES (?, ?, ?, ?)
ON CONFLICT(scope, rule) DO UPDATE SET enabled = excluded.enabled, threshold = excluded.threshold`, scope, rule, st.Enabled, th); err != nil {
		return err
	}
	// A rule admitted at its signals keeps its queued rows: they go out as
	// written (ruling P2-C), and the switch-off acts from the next pass.
	if !st.Enabled && !alertRulesAdmittedAtSignal[alertRuleKind(rule)] {
		if _, err := tx.Exec(`DELETE FROM alert_outbox WHERE sent_at IS NULL AND kind IN ('fire', 'clear', 'update', 'reminder')
 AND incident_id IN (SELECT id FROM alert_incidents WHERE scope = ? AND rule = ?)`, scope, rule); err != nil {
			return err
		}
		if err := dropAlertDigestRule(context.Background(), tx, scope, rule); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM alert_subscriptions WHERE scope = ? AND rule = ?`, scope, rule); err != nil {
		return err
	}
	for _, id := range st.ConnectorIDs {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM alert_connectors WHERE id = ? AND scope = ?`, id, scope).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("alert rule %s: connector %d is not in scope %s", rule, id, scope)
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO alert_subscriptions (scope, rule, connector_id) VALUES (?, ?, ?)`, scope, rule, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AlertIncidentRuleOff reports whether incident id's rule is switched off
// in its scope, for the drain's check before it sends (ruling R-42). A rule
// with no settings row is on; an incident no longer there is not off. A
// rule admitted at its signals (alertRulesAdmittedAtSignal) is never off
// here: what was queued for it goes out as written (ruling P2-C).
func (s *Store) AlertIncidentRuleOff(id int64) (bool, error) {
	var rule string
	var enabled sql.NullBool
	err := s.db.QueryRow(`SELECT i.rule, r.enabled FROM alert_incidents i
 LEFT JOIN alert_rules r ON r.scope = i.scope AND r.rule = i.rule WHERE i.id = ?`, id).Scan(&rule, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if alertRulesAdmittedAtSignal[alertRuleKind(rule)] {
		return false, nil
	}
	return enabled.Valid && !enabled.Bool, nil
}

// ---- snoozes -----------------------------------------------------------------

// Snooze silences (scope, rule, subject) until until. A later snooze
// replaces the earlier one and never adds to it.
func (s *Store) Snooze(scope, rule, subject string, until time.Time) error {
	_, err := s.db.Exec(`INSERT INTO alert_snoozes (scope, rule, subject, until) VALUES (?, ?, ?, ?)
ON CONFLICT(scope, rule, subject) DO UPDATE SET until = excluded.until`, scope, rule, subject, until.Unix())
	return err
}

// Snoozed reports whether (scope, rule, subject) is snoozed at now.
func (s *Store) Snoozed(scope, rule, subject string, now time.Time) (bool, error) {
	var until int64
	err := s.db.QueryRow(`SELECT until FROM alert_snoozes WHERE scope = ? AND rule = ? AND subject = ?`, scope, rule, subject).Scan(&until)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return now.Unix() < until, nil
}

// ---- tokens ------------------------------------------------------------------

// NewAlertToken stores t under a fresh token and returns the raw token for
// the link. Only its SHA-256 is kept. confirm and unsubscribe need a
// connector, snooze a rule.
func (s *Store) NewAlertToken(t alertToken) (raw string, err error) {
	switch t.Action {
	case alertTokenConfirm, alertTokenUnsubscribe:
		if t.ConnectorID == 0 {
			return "", fmt.Errorf("alert token: %s needs a connector", t.Action)
		}
	case alertTokenSnooze:
		if t.Rule == "" {
			return "", errors.New("alert token: snooze needs a rule")
		}
	default:
		return "", fmt.Errorf("alert token: unknown action %q", t.Action)
	}
	if t.Scope == "" {
		return "", errors.New("alert token: no scope")
	}
	raw, err = randomToken()
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec(`INSERT INTO alert_tokens (hash, action, scope, connector_id, rule, subject, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		hashToken(raw), t.Action, t.Scope, sql.NullInt64{Int64: t.ConnectorID, Valid: t.ConnectorID != 0},
		sql.NullString{String: t.Rule, Valid: t.Action == alertTokenSnooze},
		sql.NullString{String: t.Subject, Valid: t.Action == alertTokenSnooze}, alertNullUnix(t.ExpiresAt))
	if err != nil {
		return "", err
	}
	return raw, nil
}

// UseAlertToken redeems raw for action at now. It refuses (with
// errAlertTokenInvalid) an unknown token, one minted for another action,
// one at or past its expiry, and a confirm token already used: confirm is
// one use, and this marks it used in the same transaction. Unsubscribe
// (idempotent) and snooze (reusable) may be used again.
func (s *Store) UseAlertToken(raw, action string, now time.Time) (alertToken, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return alertToken{}, err
	}
	defer tx.Rollback()
	t, err := readAlertToken(tx, raw, action, now)
	if err != nil {
		return alertToken{}, err
	}
	if action == alertTokenConfirm {
		if t, err = spendAlertToken(tx, raw, t, now); err != nil {
			return alertToken{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return alertToken{}, err
	}
	return t, nil
}

// PeekAlertToken is UseAlertToken's verdict on raw without using it, for a
// door's GET, which shows a page and acts on nothing. A confirm token
// already used is refused with errAlertTokenUsed and returned as well, so
// the page can name its connector.
func (s *Store) PeekAlertToken(raw, action string, now time.Time) (alertToken, error) {
	return readAlertToken(s.db, raw, action, now)
}

// readAlertToken reads raw's row and refuses it as UseAlertToken does. On
// errAlertTokenUsed the token is returned too.
func readAlertToken(q interface {
	QueryRow(string, ...any) *sql.Row
}, raw, action string, now time.Time) (alertToken, error) {
	var t alertToken
	var conn, expires, used sql.NullInt64
	var rule, subject sql.NullString
	err := q.QueryRow(`SELECT action, scope, connector_id, rule, subject, expires_at, used_at FROM alert_tokens WHERE hash = ?`, hashToken(raw)).
		Scan(&t.Action, &t.Scope, &conn, &rule, &subject, &expires, &used)
	if err == sql.ErrNoRows {
		return alertToken{}, errAlertTokenInvalid
	}
	if err != nil {
		return alertToken{}, err
	}
	t.ConnectorID, t.Rule, t.Subject = conn.Int64, rule.String, subject.String
	t.ExpiresAt, t.UsedAt = alertNullTime(expires), alertNullTime(used)
	switch {
	case t.Action != action:
		return alertToken{}, errAlertTokenAction
	case !t.ExpiresAt.IsZero() && now.Unix() >= expires.Int64:
		return alertToken{}, errAlertTokenExpired
	case action == alertTokenConfirm && used.Valid:
		return t, errAlertTokenUsed
	}
	return t, nil
}

// spendAlertToken marks confirm token raw (t, as read) used inside tx. A
// row some other redemption marked first is refused: one use means one.
func spendAlertToken(tx *sql.Tx, raw string, t alertToken, now time.Time) (alertToken, error) {
	res, err := tx.Exec(`UPDATE alert_tokens SET used_at = ? WHERE hash = ? AND used_at IS NULL`, now.Unix(), hashToken(raw))
	if err != nil {
		return alertToken{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return alertToken{}, err
	} else if n != 1 {
		return t, errAlertTokenUsed
	}
	t.UsedAt = time.Unix(now.Unix(), 0).UTC()
	return t, nil
}

// ConfirmAlertConnectorByToken redeems confirm token raw and confirms the
// connector it is bound to in one transaction: either the token is spent
// and its connector confirmed, or neither, so no failure leaves a spent
// link on a connector still waiting. Refusals are UseAlertToken's;
// sql.ErrNoRows is a connector no longer there (its tokens go with it, so
// only a race reaches that), and leaves the token unspent.
//
// On a connector its recipient unsubscribed, the same transaction also
// lifts the suspension and clears the unsubscribed:<id> marker (ruling
// R-37): the recipient opening a link sent after they unsubscribed is the
// one thing that turns it back on. A connector suspended because sending
// failed stays suspended.
func (s *Store) ConfirmAlertConnectorByToken(raw string, now time.Time) (alertConnector, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return alertConnector{}, err
	}
	defer tx.Rollback()
	t, err := readAlertToken(tx, raw, alertTokenConfirm, now)
	if err != nil {
		return alertConnector{}, err
	}
	if t, err = spendAlertToken(tx, raw, t, now); err != nil {
		return alertConnector{}, err
	}
	if _, err := tx.Exec(`UPDATE alert_connectors SET confirmed_at = ? WHERE id = ? AND scope = ? AND confirmed_at = 0`,
		now.Unix(), t.ConnectorID, t.Scope); err != nil {
		return alertConnector{}, err
	}
	// A connector not in the token's scope fails the read below, and the
	// transaction with it.
	res, err := tx.Exec(`DELETE FROM alert_meta WHERE k = ?`, alertUnsubscribedMarker(t.ConnectorID))
	if err != nil {
		return alertConnector{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return alertConnector{}, err
	} else if n > 0 {
		if _, err := tx.Exec(`UPDATE alert_connectors SET suspended_at = 0, failing_since = 0 WHERE id = ?`, t.ConnectorID); err != nil {
			return alertConnector{}, err
		}
	}
	c, err := scanAlertConnector(tx.QueryRow(`SELECT `+alertConnectorColumns+` FROM alert_connectors WHERE id = ? AND scope = ?`,
		t.ConnectorID, t.Scope))
	if err != nil {
		return alertConnector{}, err
	}
	if err := tx.Commit(); err != nil {
		return alertConnector{}, err
	}
	return c, nil
}

// UnsubscribeAlertConnector redeems unsubscribe token raw and turns its
// connector off: suspended (spec §5.1), not deleted, so a seeded
// operator's connector keeps its seeded marker (ruling R-24). The
// unsubscribe is recorded as alert_meta unsubscribed:<id>, the first time
// kept. Using the link again changes nothing. sql.ErrNoRows: the connector
// is gone.
//
// It also clears the confirmation and drops the connector's unused confirm
// links (ruling R-37), so the recipient's consent is asked again: nothing
// but a confirm link sent from now on reaches it, and only opening that
// turns it back on. A test that gets through does not.
func (s *Store) UnsubscribeAlertConnector(raw string, now time.Time) (alertConnector, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return alertConnector{}, err
	}
	defer tx.Rollback()
	t, err := readAlertToken(tx, raw, alertTokenUnsubscribe, now)
	if err != nil {
		return alertConnector{}, err
	}
	res, err := tx.Exec(`UPDATE alert_connectors SET suspended_at = CASE WHEN suspended_at = 0 THEN ? ELSE suspended_at END,
 confirmed_at = 0 WHERE id = ? AND scope = ?`, now.Unix(), t.ConnectorID, t.Scope)
	if err != nil {
		return alertConnector{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return alertConnector{}, err
	} else if n == 0 {
		return alertConnector{}, sql.ErrNoRows
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO alert_meta (k, v) VALUES (?, ?)`,
		alertUnsubscribedMarker(t.ConnectorID), now.UTC().Format(time.RFC3339)); err != nil {
		return alertConnector{}, err
	}
	if _, err := tx.Exec(`DELETE FROM alert_tokens WHERE connector_id = ? AND action = ? AND used_at IS NULL`,
		t.ConnectorID, alertTokenConfirm); err != nil {
		return alertConnector{}, err
	}
	c, err := scanAlertConnector(tx.QueryRow(`SELECT `+alertConnectorColumns+` FROM alert_connectors WHERE id = ?`, t.ConnectorID))
	if err != nil {
		return alertConnector{}, err
	}
	if err := tx.Commit(); err != nil {
		return alertConnector{}, err
	}
	return c, nil
}

// alertUnsubscribedMarker is the alert_meta key recording that connector
// id was turned off from an unsubscribe link.
func alertUnsubscribedMarker(id int64) string {
	return fmt.Sprintf("unsubscribed:%d", id)
}

// ---- the pages ---------------------------------------------------------------

// OpenAlertIncidents is every open incident in scope, oldest first, with
// the LastSeenAt that says whether a flapping one is quiet.
func (s *Store) OpenAlertIncidents(ctx context.Context, scope string) ([]alertIncident, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, rule, level, opened_at, last_seen_at, members, flapping
 FROM alert_incidents WHERE scope = ? AND closed_at IS NULL ORDER BY id`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alertIncident
	for rows.Next() {
		in := alertIncident{Scope: scope}
		var opened, seen int64
		var members string
		if err := rows.Scan(&in.ID, &in.Rule, &in.Level, &opened, &seen, &members, &in.Flapping); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(members), &in.Members); err != nil {
			return nil, fmt.Errorf("alert incident %d members: %w", in.ID, err)
		}
		in.OpenedAt, in.LastSeenAt = alertTime(opened), alertTime(seen)
		out = append(out, in)
	}
	return out, rows.Err()
}

// RecentAlertIncidents is scope's newest limit incidents, open and closed,
// newest first, for the History page.
func (s *Store) RecentAlertIncidents(scope string, limit int) ([]alertIncident, error) {
	rows, err := s.db.Query(`SELECT id, rule, level, opened_at, closed_at, close_reason, members, flapping
 FROM alert_incidents WHERE scope = ? ORDER BY id DESC LIMIT ?`, scope, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alertIncident
	for rows.Next() {
		in, err := scanHistoryIncident(rows, scope)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// HistoryAlertIncident is incident id as History shows it, if it is
// scope's: a message's incident link names it, wherever it falls in the
// window RecentAlertIncidents reads. found is false for an id that is not
// there or is another scope's.
func (s *Store) HistoryAlertIncident(ctx context.Context, scope string, id int64) (in alertIncident, found bool, err error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, rule, level, opened_at, closed_at, close_reason, members, flapping
 FROM alert_incidents WHERE scope = ? AND id = ?`, scope, id)
	in, err = scanHistoryIncident(row, scope)
	if errors.Is(err, sql.ErrNoRows) {
		return alertIncident{}, false, nil
	}
	return in, err == nil, err
}

// scanHistoryIncident reads one row of History's columns.
func scanHistoryIncident(row interface{ Scan(...any) error }, scope string) (alertIncident, error) {
	in := alertIncident{Scope: scope}
	var opened int64
	var closed sql.NullInt64
	var members string
	if err := row.Scan(&in.ID, &in.Rule, &in.Level, &opened, &closed, &in.CloseReason, &members, &in.Flapping); err != nil {
		return alertIncident{}, err
	}
	if err := json.Unmarshal([]byte(members), &in.Members); err != nil {
		return alertIncident{}, fmt.Errorf("alert incident %d members: %w", in.ID, err)
	}
	in.OpenedAt, in.ClosedAt = alertTime(opened), alertNullTime(closed)
	return in, nil
}

// alertNoise is one rule's incidents opened since a time, and how many of
// them cleared within quick of opening (spec §6.6).
type alertNoise struct{ Fired, QuickClears int }

// AlertRuleNoise is each rule's alertNoise in scope since since. A rule
// with no incident in that time is absent.
func (s *Store) AlertRuleNoise(scope string, since time.Time, quick time.Duration) (map[string]alertNoise, error) {
	rows, err := s.db.Query(`SELECT rule, COUNT(*),
 SUM(CASE WHEN closed_at IS NOT NULL AND close_reason = ? AND closed_at - opened_at <= ? THEN 1 ELSE 0 END)
 FROM alert_incidents WHERE scope = ? AND opened_at >= ? GROUP BY rule`,
		alertCloseCleared, int64(quick/time.Second), scope, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]alertNoise{}
	for rows.Next() {
		var rule string
		var n alertNoise
		if err := rows.Scan(&rule, &n.Fired, &n.QuickClears); err != nil {
			return nil, err
		}
		out[rule] = n
	}
	return out, rows.Err()
}
