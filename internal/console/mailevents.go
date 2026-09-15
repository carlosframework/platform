package console

// The per-message email log: what happened to each message an app sent, to
// whom, and what the receiving server said. The counts in mailcounts.go are
// the abuse signal and stay exactly as they were; this sits beside them and
// is fed from the same verified SES notifications, one row per recipient
// per notification.

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/mail"
)

// mailEventsRetention is how long a row is kept. The log carries recipient
// addresses — somebody's guests, customers, users — so it is a window, not
// an archive: long enough to answer "did that email last week arrive", no
// longer.
const mailEventsRetention = 30 * 24 * time.Hour

// mailEventsPruneEvery bounds how often the prune runs. It is one indexed
// DELETE, but it would otherwise run once per notification, and an hour's
// slack on a thirty-day window changes nothing anybody can see.
const mailEventsPruneEvery = time.Hour

// MailEvent is one row of the log.
type MailEvent struct {
	MessageID  string    `json:"message_id"`
	Type       string    `json:"type"`
	Recipient  string    `json:"recipient"`
	Status     string    `json:"status,omitempty"`
	Diagnostic string    `json:"diagnostic,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	BySender   bool      `json:"by_sender"`
	At         time.Time `json:"at"`
}

// RecordMailMessageEvent keeps one notification for one app: a row per
// recipient it concerns. notice is SNS's MessageId for the notification,
// and a notification SNS delivers twice writes nothing the second time.
// bySender says whether SES itself named this app as the sender, rather
// than the app being one of several that share the sending domain.
func (s *Store) RecordMailMessageEvent(ctx context.Context, acct, app, notice string, ev mail.Event, bySender bool, now time.Time) error {
	at := ev.At
	if at.IsZero() {
		at = now
	}
	if notice == "" {
		// A notification with no SNS id of its own — nothing SNS sends, but
		// the recording path is also reachable directly. Key it on what it
		// says instead, so a repeat still collapses.
		notice = ev.MessageID + "/" + ev.Type + "/" + at.UTC().Format(time.RFC3339Nano)
	}
	sender := 0
	if bySender {
		sender = 1
	}
	detail := ev.Detail.Summary()
	for _, o := range ev.Recipients() {
		if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO mail_events
  (account, app, notice, recipient, message_id, type, status, diagnostic, detail, by_sender, at, received_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			acct, app, notice, o.Recipient, ev.MessageID, ev.Type, o.Status, o.Diagnostic, detail, sender,
			at.Unix(), now.Unix()); err != nil {
			return err
		}
	}
	return s.pruneMailEvents(ctx, now)
}

// pruneMailEvents trims the log to its retention window, at most once per
// mailEventsPruneEvery. The stamp is taken before the DELETE runs, so two
// notifications arriving together do not both prune.
func (s *Store) pruneMailEvents(ctx context.Context, now time.Time) error {
	last := s.mailEventsPruned.Load()
	if last != 0 && now.Unix()-last < int64(mailEventsPruneEvery/time.Second) {
		return nil
	}
	if !s.mailEventsPruned.CompareAndSwap(last, now.Unix()) {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM mail_events WHERE received_at < ?`, now.Add(-mailEventsRetention).Unix())
	return err
}

// MailEventQuery narrows a read of the log. The zero value is the newest
// mailEventsDefaultLimit rows of the whole window.
type MailEventQuery struct {
	Since     time.Time // only rows SES timestamped at or after this
	MessageID string    // only this message
	Recipient string    // only this address, case-insensitively
	Limit     int
}

const (
	mailEventsDefaultLimit = 100
	mailEventsMaxLimit     = 1000
)

// MailEvents reads one app's log, newest first. A row older than the
// retention window is never returned, whether or not the prune has reached
// it yet — what a member is told is kept for thirty days has to be what
// they can see.
func (s *Store) MailEvents(ctx context.Context, acct, app string, q MailEventQuery, now time.Time) ([]MailEvent, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = mailEventsDefaultLimit
	}
	if limit > mailEventsMaxLimit {
		limit = mailEventsMaxLimit
	}
	where := []string{"account = ?", "app = ?", "received_at >= ?"}
	args := []any{acct, app, now.Add(-mailEventsRetention).Unix()}
	if !q.Since.IsZero() {
		where = append(where, "at >= ?")
		args = append(args, q.Since.Unix())
	}
	if q.MessageID != "" {
		where = append(where, "message_id = ?")
		args = append(args, q.MessageID)
	}
	if q.Recipient != "" {
		where = append(where, "recipient = ? COLLATE NOCASE")
		args = append(args, q.Recipient)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT message_id, type, recipient, status, diagnostic, detail, by_sender, at
FROM mail_events WHERE `+strings.Join(where, " AND ")+`
ORDER BY at DESC, received_at DESC, recipient LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MailEvent
	for rows.Next() {
		var e MailEvent
		var at int64
		var sender int
		if err := rows.Scan(&e.MessageID, &e.Type, &e.Recipient, &e.Status, &e.Diagnostic, &e.Detail, &sender, &at); err != nil {
			return nil, err
		}
		e.BySender = sender == 1
		e.At = time.Unix(at, 0).UTC()
		out = append(out, e)
	}
	if err := rows.Err(); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return out, nil
}
