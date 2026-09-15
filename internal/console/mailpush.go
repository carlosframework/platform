package console

// Telling an app what happened to its email. An app that asks — `carlos
// email events push --app <a> --path /mail/events` — is POSTed each
// delivery, bounce, complaint, rejection and delay SES reports for a message
// it sent, signed by the console, at that path on its own platform host.
//
// WHAT CROSSES, AND TO WHOM. The payload names the recipient, and a
// recipient's address is the sending app's business and nobody else's. So
// only a notification SES attributed to the app itself (an identity CARLOS
// minted for it, a by_sender row in the log) is ever queued for it: an event that could only
// be attributed by a sending domain several apps share is kept in the log,
// where a member can read it, and is never pushed. A Send is not pushed
// either — the app learnt that one from SES directly, in the reply to the
// message it sent.
//
// WHERE IT GOES. Only ever https://<app>.<account>.<AppsDomain><path>: the
// host is built from names the platform validated, never from anything a
// request supplies, and the path passes schedule.ValidPath, the same check
// that keeps a schedule tick on the instance. Redirects are refused, so the
// far end cannot turn a delivery into a POST of somebody's address at a
// host of its choosing. The request travels the public edge like any other,
// which is why it wakes a hibernating app and why an app behind `carlos
// gate` cannot receive one.
//
// HOW AN APP KNOWS IT IS REAL. Every delivery is signed with an Ed25519 key
// the console keeps for this and nothing else (mailEventsSigningKey), and
// the public half is delivered to the app as CARLOS_MAIL_EVENTS_KEY when it
// asks for events. The signature covers a domain-separation label, the
// timestamp and the exact body:
//
//	Carlos-Signature: t=<unix seconds>,ed25519=<base64 signature>
//	signed bytes:     "carlos-mail-event\n" + t + "\n" + body
//
// An app refuses a bad signature, a timestamp more than a few minutes from
// its own clock, and a body whose account or app is not its own — the key is
// the deployment's, so the last check is what stops one app's event,
// replayed at another, from being believed there.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/mail"
)

// MailEventsKeyEnv is the variable an app finds the verifying key in.
const MailEventsKeyEnv = "CARLOS_MAIL_EVENTS_KEY"

// mailEventSignatureLabel separates this signature from anything else the
// key could conceivably be asked to sign.
const mailEventSignatureLabel = "carlos-mail-event"

const (
	// mailPushEvery is the queue's cadence. A delivery waits at most this
	// long for its first attempt; notifications themselves arrive seconds
	// after SES hears back from the receiving server.
	mailPushEvery = 15 * time.Second
	// mailPushTimeout bounds one POST. Long enough for the edge to wake a
	// hibernating app and for it to answer; short enough that one wedged
	// app does not hold up everyone else's deliveries for long.
	mailPushTimeout = 20 * time.Second
	// mailPushBatch and mailPushPassBudget bound one pass: so many rows,
	// and no new row started after the budget is spent.
	mailPushBatch      = 50
	mailPushPassBudget = time.Minute
	mailPushMaxBody    = 64 << 10
)

// mailPushBackoff is when each retry is due after a failed attempt, counted
// from that attempt. After the last, the delivery is given up on — a little
// under a day of trying, which is past any deploy an app could be halfway
// through and short of the retention window the payload is bound by.
var mailPushBackoff = []time.Duration{
	time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour,
}

// mailPushClient refuses redirects: see the file comment.
var mailPushClient = &http.Client{
	Timeout: mailPushTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// mailPushedTypes are the event types an app is told about.
var mailPushedTypes = map[string]bool{
	mail.EventDelivery: true, mail.EventBounce: true, mail.EventComplaint: true,
	mail.EventReject: true, mail.EventDeliveryDelay: true,
}

// ---- the key ------------------------------------------------------------------

// MailEventsSigningKey returns the Ed25519 key email-event deliveries are
// signed with, generating and persisting it on first use. It is its own key
// rather than SigningKey's: that one signs keymail envelopes, and a key
// that signs two kinds of thing is one whose signatures can be carried from
// one to the other.
func (s *Store) MailEventsSigningKey() (ed25519.PrivateKey, error) {
	load := func() (ed25519.PrivateKey, error) {
		var b64 string
		if err := s.db.QueryRow(`SELECT pkcs8 FROM keys WHERE name = 'mail-events-sign'`).Scan(&b64); err != nil {
			return nil, err
		}
		der, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("console: stored mail events key: %v", err)
		}
		key, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil {
			return nil, fmt.Errorf("console: stored mail events key: %v", err)
		}
		ed, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("console: stored mail events key is not Ed25519")
		}
		return ed, nil
	}
	if k, err := load(); err == nil {
		return k, nil
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	// INSERT OR IGNORE + re-load, as SigningKey: a racing opener's row wins
	// and everyone converges on it.
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO keys (name, pkcs8, created_at) VALUES ('mail-events-sign', ?, ?)`,
		base64.StdEncoding.EncodeToString(der), time.Now().Unix()); err != nil {
		return nil, err
	}
	return load()
}

// mailEventsPublicKey is the verifying half, as delivered to an app: the 32
// raw bytes, standard base64.
func mailEventsPublicKey(priv ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
}

// signMailEvent is the Carlos-Signature header value for body at t.
func signMailEvent(priv ed25519.PrivateKey, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	sig := ed25519.Sign(priv, mailEventSignedBytes(ts, body))
	return "t=" + ts + ",ed25519=" + base64.StdEncoding.EncodeToString(sig)
}

func mailEventSignedBytes(ts string, body []byte) []byte {
	msg := make([]byte, 0, len(mailEventSignatureLabel)+len(ts)+len(body)+2)
	msg = append(msg, mailEventSignatureLabel...)
	msg = append(msg, '\n')
	msg = append(msg, ts...)
	msg = append(msg, '\n')
	return append(msg, body...)
}

// VerifyMailEvent is what an app does with a delivery, in Go: check the
// signature header against the body with the delivered key, and refuse a
// timestamp further than skew from now. It is here so the scheme has one
// executable definition the tests hold both ends to; an app in any
// language does the same four steps.
func VerifyMailEvent(publicKeyB64, header string, body []byte, now time.Time, skew time.Duration) error {
	raw, err := base64.StdEncoding.DecodeString(publicKeyB64)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return errors.New("mail event: the key is not an Ed25519 public key")
	}
	var ts, sigB64 string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "ed25519":
			sigB64 = v
		}
	}
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("mail event: no timestamp in the signature")
	}
	if d := now.Sub(time.Unix(unix, 0)); d > skew || d < -skew {
		return errors.New("mail event: the timestamp is too far from now")
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("mail event: no signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(raw), mailEventSignedBytes(ts, body), sig) {
		return errors.New("mail event: the signature does not verify")
	}
	return nil
}

// ---- what an app is sent --------------------------------------------------------

// MailEventPayload is the body of one delivery.
type MailEventPayload struct {
	// ID is stable across retries of the same notification, so an app that
	// receives one twice — a retry after an answer that never arrived — can
	// tell.
	ID         string               `json:"id"`
	Account    string               `json:"account"`
	App        string               `json:"app"`
	Type       string               `json:"type"`
	MessageID  string               `json:"message_id"`
	At         time.Time            `json:"at"`
	Detail     string               `json:"detail,omitempty"`
	Recipients []MailEventRecipient `json:"recipients"`
}

// MailEventRecipient is one recipient's part in a delivery.
type MailEventRecipient struct {
	Address    string `json:"address"`
	Status     string `json:"status,omitempty"`
	Diagnostic string `json:"diagnostic,omitempty"`
}

func mailEventPayload(acct, app, notice string, ev mail.Event, now time.Time) MailEventPayload {
	at := ev.At
	if at.IsZero() {
		at = now
	}
	p := MailEventPayload{ID: notice, Account: acct, App: app, Type: ev.Type, MessageID: ev.MessageID,
		At: at.UTC(), Detail: ev.Detail.Summary(), Recipients: []MailEventRecipient{}}
	for _, o := range ev.Recipients() {
		if o.Recipient == "" {
			continue
		}
		p.Recipients = append(p.Recipients, MailEventRecipient{Address: o.Recipient, Status: o.Status, Diagnostic: o.Diagnostic})
	}
	return p
}

// ---- hooks ------------------------------------------------------------------------

// MailEventHook is where an app has asked to be told.
type MailEventHook struct {
	Path  string
	SetBy string
	SetAt time.Time
}

func (s *Store) SetMailEventHook(ctx context.Context, acct, app, path, by string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO mail_event_hooks (account, app, path, set_by, set_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(account, app) DO UPDATE SET path = excluded.path, set_by = excluded.set_by, set_at = excluded.set_at`,
		acct, app, path, by, now.Unix())
	return err
}

// MailEventHookFor answers nil when the app has not asked.
func (s *Store) MailEventHookFor(ctx context.Context, acct, app string) (*MailEventHook, error) {
	var h MailEventHook
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT path, set_by, set_at FROM mail_event_hooks WHERE account = ? AND app = ?`, acct, app).
		Scan(&h.Path, &h.SetBy, &at)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h.SetAt = time.Unix(at, 0).UTC()
	return &h, nil
}

// DeleteMailEventHook turns the push off, and gives up on everything still
// queued for it: an app that has stopped asking must not keep being sent
// addresses from a queue it has forgotten about.
func (s *Store) DeleteMailEventHook(ctx context.Context, acct, app string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM mail_event_hooks WHERE account = ? AND app = ?`, acct, app)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if _, err := s.db.ExecContext(ctx, `UPDATE mail_event_deliveries SET abandoned_at = ?, last_error = 'push turned off'
WHERE account = ? AND app = ? AND delivered_at = 0 AND abandoned_at = 0`, now.Unix(), acct, app); err != nil {
		return n > 0, err
	}
	return n > 0, nil
}

// ---- the queue --------------------------------------------------------------------

// EnqueueMailEventDelivery queues one notification for one app. A notice
// already queued for the app queues nothing.
func (s *Store) EnqueueMailEventDelivery(ctx context.Context, acct, app, notice string, payload []byte, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO mail_event_deliveries (account, app, notice, payload, next_at, created_at)
VALUES (?, ?, ?, ?, ?, ?)`, acct, app, notice, string(payload), now.Unix(), now.Unix())
	return err
}

type mailEventDelivery struct {
	ID       int64
	Account  string
	App      string
	Payload  []byte
	Attempts int
}

func (s *Store) dueMailEventDeliveries(ctx context.Context, now time.Time, limit int) ([]mailEventDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account, app, payload, attempts FROM mail_event_deliveries
WHERE delivered_at = 0 AND abandoned_at = 0 AND next_at <= ? ORDER BY next_at, id LIMIT ?`, now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []mailEventDelivery
	for rows.Next() {
		var d mailEventDelivery
		var payload string
		if err := rows.Scan(&d.ID, &d.Account, &d.App, &payload, &d.Attempts); err != nil {
			return nil, err
		}
		d.Payload = []byte(payload)
		out = append(out, d)
	}
	return out, rows.Err()
}

// recordMailEventAttempt writes one attempt's outcome: delivered, due again
// after the backoff, or given up on once the backoff is spent.
func (s *Store) recordMailEventAttempt(ctx context.Context, d mailEventDelivery, status int, failure string, now time.Time) error {
	attempts := d.Attempts + 1
	if failure == "" {
		_, err := s.db.ExecContext(ctx, `UPDATE mail_event_deliveries
SET attempts = ?, delivered_at = ?, last_attempt_at = ?, last_status = ?, last_error = '' WHERE id = ?`,
			attempts, now.Unix(), now.Unix(), status, d.ID)
		return err
	}
	if len(failure) > 300 {
		failure = failure[:300]
	}
	if attempts > len(mailPushBackoff) {
		_, err := s.db.ExecContext(ctx, `UPDATE mail_event_deliveries
SET attempts = ?, abandoned_at = ?, last_attempt_at = ?, last_status = ?, last_error = ? WHERE id = ?`,
			attempts, now.Unix(), now.Unix(), status, failure, d.ID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE mail_event_deliveries
SET attempts = ?, next_at = ?, last_attempt_at = ?, last_status = ?, last_error = ? WHERE id = ?`,
		attempts, now.Add(mailPushBackoff[attempts-1]).Unix(), now.Unix(), status, failure, d.ID)
	return err
}

// pruneMailEventDeliveries drops every queued row past the retention window,
// delivered or not: the payload is a copy of the log's addresses and lives
// no longer than they do.
func (s *Store) pruneMailEventDeliveries(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM mail_event_deliveries WHERE created_at < ?`, now.Add(-mailEventsRetention).Unix())
	return err
}

// MailEventPushStatus is what `carlos email events push` shows.
type MailEventPushStatus struct {
	Pending       int       `json:"pending"`
	Delivered     int       `json:"delivered"`
	Abandoned     int       `json:"abandoned"`
	LastDelivered time.Time `json:"last_delivered,omitempty"`
	LastFailedAt  time.Time `json:"last_failed_at,omitempty"`
	LastStatus    int       `json:"last_status,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
}

func (s *Store) MailEventPushStatusFor(ctx context.Context, acct, app string) (MailEventPushStatus, error) {
	var st MailEventPushStatus
	var lastDelivered sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT
  COALESCE(SUM(delivered_at = 0 AND abandoned_at = 0), 0),
  COALESCE(SUM(delivered_at > 0), 0),
  COALESCE(SUM(abandoned_at > 0), 0),
  MAX(NULLIF(delivered_at, 0))
FROM mail_event_deliveries WHERE account = ? AND app = ?`, acct, app).Scan(&st.Pending, &st.Delivered, &st.Abandoned, &lastDelivered); err != nil {
		return st, err
	}
	if lastDelivered.Valid {
		st.LastDelivered = time.Unix(lastDelivered.Int64, 0).UTC()
	}
	// The most recent attempt that did not land. The reader decides whether
	// it is news: one older than the last delivery has been recovered from.
	// A row given up on because the push was turned off was never attempted
	// and is not a failure of the app's.
	var failedAt int64
	err := s.db.QueryRowContext(ctx, `SELECT last_attempt_at, last_status, last_error FROM mail_event_deliveries
WHERE account = ? AND app = ? AND delivered_at = 0 AND last_attempt_at > 0
ORDER BY last_attempt_at DESC, id DESC LIMIT 1`, acct, app).
		Scan(&failedAt, &st.LastStatus, &st.LastError)
	switch {
	case err == sql.ErrNoRows:
	case err != nil:
		return st, err
	default:
		st.LastFailedAt = time.Unix(failedAt, 0).UTC()
	}
	return st, nil
}

// ---- producing and sending ----------------------------------------------------------

// queueMailEventPush is the ingest's half: queue ev for app if the app has
// asked and the event is one an app is told about. The caller has already
// established that SES named this app as the sender — see the file comment
// for why nothing else is ever queued. Best effort, like the rest of the
// ingest: a failure is logged and the notification still answers 200.
func (s *Server) queueMailEventPush(ctx context.Context, acct, app, notice string, ev mail.Event, now time.Time) {
	if !mailPushedTypes[ev.Type] {
		return
	}
	hook, err := s.store.MailEventHookFor(ctx, acct, app)
	if err != nil {
		log.Printf("console: mail push: reading the hook for %s/%s: %v", acct, app, err)
		return
	}
	if hook == nil {
		return
	}
	body, err := json.Marshal(mailEventPayload(acct, app, notice, ev, now))
	if err != nil {
		log.Printf("console: mail push: encoding %s for %s/%s: %v", ev.Type, acct, app, err)
		return
	}
	if err := s.store.EnqueueMailEventDelivery(ctx, acct, app, notice, body, now); err != nil {
		log.Printf("console: mail push: queueing %s for %s/%s: %v", ev.Type, acct, app, err)
	}
}

// mailPushURL is where a delivery for app goes.
func (s *Server) mailPushURL(acct, app, path string) (string, error) {
	if s.mailPushTarget != nil {
		return s.mailPushTarget(acct, app, path), nil
	}
	domain := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	if domain == "" {
		return "", errors.New("this deployment has no apps domain to deliver to")
	}
	return "https://" + app + "." + acct + "." + domain + path, nil
}

// StartMailEventPush runs the queue every mailPushEvery until ctx is done.
// Started from cmd/console like every other pass — never from NewServer,
// which tests construct by the dozen.
func (s *Server) StartMailEventPush(ctx context.Context) {
	t := time.NewTicker(mailPushEvery)
	defer t.Stop()
	for {
		if err := s.mailPushPass(ctx, time.Now); err != nil {
			log.Printf("console: mail push: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// mailPushPass sends what is due, one delivery at a time, and trims the
// queue. clock is read per delivery so a slow pass records honest times.
func (s *Server) mailPushPass(ctx context.Context, clock func() time.Time) error {
	start := clock()
	if err := s.store.pruneMailEventDeliveries(ctx, start); err != nil {
		return fmt.Errorf("pruning the queue: %w", err)
	}
	due, err := s.store.dueMailEventDeliveries(ctx, start, mailPushBatch)
	if err != nil {
		return fmt.Errorf("reading the queue: %w", err)
	}
	var key ed25519.PrivateKey
	for _, d := range due {
		if clock().Sub(start) > mailPushPassBudget || ctx.Err() != nil {
			break
		}
		if key == nil {
			if key, err = s.store.MailEventsSigningKey(); err != nil {
				return fmt.Errorf("reading the signing key: %w", err)
			}
		}
		status, failure := s.deliverMailEvent(ctx, d, key, clock)
		if err := s.store.recordMailEventAttempt(ctx, d, status, failure, clock()); err != nil {
			log.Printf("console: mail push: recording delivery %d for %s/%s: %v", d.ID, d.Account, d.App, err)
		}
	}
	return nil
}

// deliverMailEvent makes one attempt, and answers the HTTP status and what
// went wrong, "" when it landed.
func (s *Server) deliverMailEvent(ctx context.Context, d mailEventDelivery, key ed25519.PrivateKey, clock func() time.Time) (int, string) {
	hook, err := s.store.MailEventHookFor(ctx, d.Account, d.App)
	if err != nil {
		return 0, "could not read the hook: " + err.Error()
	}
	if hook == nil {
		// Turned off between queueing and sending. DeleteMailEventHook gives
		// up on the queue itself; this covers the race.
		return 0, "push turned off"
	}
	target, err := s.mailPushURL(d.Account, d.App, hook.Path)
	if err != nil {
		return 0, err.Error()
	}
	rctx, cancel := context.WithTimeout(ctx, mailPushTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, target, bytes.NewReader(d.Payload))
	if err != nil {
		return 0, "could not build the request: " + err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "carlos-mail-events/1")
	req.Header.Set("Carlos-Signature", signMailEvent(key, clock(), d.Payload))
	resp, err := mailPushClient.Do(req)
	if err != nil {
		// The URL is the app's own and not a secret, but the error can be
		// long; the reason is what a member needs.
		return 0, "no answer: " + strings.TrimPrefix(err.Error(), "Post \""+target+"\": ")
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, mailPushMaxBody))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, ""
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, "answered with a redirect, which is not followed — POST to the path itself"
	}
	return resp.StatusCode, fmt.Sprintf("answered %d", resp.StatusCode)
}
