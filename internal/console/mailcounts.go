// Per-tenant send, bounce and complaint counts, and the limits they enforce
// (tenant-email spec §9, §10).
//
// ENFORCEMENT IS REACTIVE. SES has no per-identity rate limit, so a cap can
// only be applied by counting what has already been sent and then stopping
// further sends. There are minutes of latency between the send and the
// event, which means a cap of 50 is a cap of "about 50". That is stated
// here rather than implied, because a caller who believes it is exact will
// eventually be surprised by a bill or a complaint.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
)

// MailCounts is one app's activity for one UTC day.
type MailCounts struct {
	Sends int
	// Bounces leaves out those that say nothing about the address list
	// (uncountedBounce).
	Bounces    int
	Complaints int
	Rejects    int
	// Deliveries is the denominator that makes a bounce count readable —
	// "12 bounces" means something different against 50 delivered than
	// against 50 sent and 12 delivered. Display-only, deliberately: see
	// BounceRate below and the migration's own note.
	Deliveries int
}

// BounceRate and ComplaintRate are zero on a day with no sends — not NaN.
// A NaN compares false against every threshold, so a divide-by-zero here
// would present as a limiter that silently never trips.
func (c MailCounts) BounceRate() float64 {
	if c.Sends == 0 {
		return 0
	}
	return float64(c.Bounces) / float64(c.Sends)
}

func (c MailCounts) ComplaintRate() float64 {
	if c.Sends == 0 {
		return 0
	}
	return float64(c.Complaints) / float64(c.Sends)
}

// The thresholds SES reviews an account on. Applied per tenant so one
// tenant's stale list cannot put every tenant under review.
const (
	BounceThreshold    = 0.05
	ComplaintThreshold = 0.001
	// MinSendsForRates stops a single bounce on a two-message day reading
	// as a 50% bounce rate and pausing a healthy tenant.
	MinSendsForRates = 50
	// MinBouncesForRate is how many bounces a day it takes before the rate
	// can pause a sender. A rate pause stays until an operator lifts it, so
	// a handful of bad addresses in a small send must not cause one.
	MinBouncesForRate = 20
	// MinComplaintsForRate is the same floor for complaints. One complaint
	// is over ComplaintThreshold for any sender under 1,000 emails a day.
	MinComplaintsForRate = 3
)

// uncountedBounce says a bounce is no sign of a bad address list, so it is
// logged but never counted: anything SES calls transient (an out-of-office
// reply, a full mailbox), and an address SES did not try because it is on
// our own suppression list. SES leaves both out of the bounce rate it
// reviews us on. A bounce with no type, or one SES could not determine,
// still counts.
func uncountedBounce(ev mail.Event) bool {
	return ev.Type == mail.EventBounce &&
		(ev.Detail.BounceType == "Transient" || ev.Detail.BounceSubType == "OnAccountSuppressionList")
}

// TierCap is the daily send cap for a tier.
//
// An untiered or unrecognised account gets the FREE cap, never an unlimited
// one. That default is what lets this ship before the billing work lands,
// and the direction matters: falling back to unlimited would hand every
// unknown account an uncapped estate.
func TierCap(tier string) int {
	switch tier {
	case "pro":
		return 10000
	case "starter":
		return 1000
	default:
		// The mailer caps a grant with no DailyCap at the same number
		// (platform mail submission plan, Task 5): one constant.
		return mailwire.DefaultDailyCap
	}
}

// mailCountColumn maps an mail.Event* type to the column RecordMailEvent
// increments. false means "not one of the four counted types" — the same
// tolerance mail.ParseEvent extends to a type it does not recognise: SES
// adds event types, and refusing one here would need to fail the whole
// ingest rather than just skip counting it.
func mailCountColumn(evType string) (string, bool) {
	switch evType {
	case mail.EventSend:
		return "sends", true
	case mail.EventBounce:
		return "bounces", true
	case mail.EventComplaint:
		return "complaints", true
	case mail.EventReject:
		return "rejects", true
	case mail.EventDelivery:
		return "deliveries", true
	default:
		return "", false
	}
}

// RecordMailEvent increments the one counter evType names for (acct, app,
// sender, day). An event type this function does not know is silently
// ignored — mirrored from mail.ParseEvent's own tolerance of unknown types,
// for the same reason: SES adding a type must never turn into a 500 that
// makes SNS retry forever.
//
// Writes mail_sender_counts alone. mail_counts stays on disk, unwritten,
// until DropLegacyMailCounts removes it a release later.
func (s *Store) RecordMailEvent(ctx context.Context, acct, app, sender, day, evType string) error {
	col, ok := mailCountColumn(evType)
	if !ok {
		return nil
	}
	if sender == "" {
		sender = mail.SenderAppID
	}
	q := fmt.Sprintf(`INSERT INTO mail_sender_counts (account, app, sender, day, %s)
VALUES (?, ?, ?, ?, 1)
ON CONFLICT(account, app, sender, day) DO UPDATE SET %s = %s + 1`, col, col, col)
	// A write of acct/app's row alone, under that app's permit
	// (claim_mail_sql.go).
	return s.withMailAppSQL(ctx, acct, app, "sql.RecordMailEvent", func(v *Store) error {
		_, err := v.db.ExecContext(ctx, q, acct, app, sender, day)
		return err
	})
}

// countMailEvent is RecordMailEvent less the bounces that are not counted.
func (s *Store) countMailEvent(ctx context.Context, acct, app, sender, day string, ev mail.Event) error {
	if uncountedBounce(ev) {
		return nil
	}
	return s.RecordMailEvent(ctx, acct, app, sender, day, ev.Type)
}

// mailHour is t's UTC hour as mail_hour_sends keys it.
func mailHour(t time.Time) string { return t.UTC().Format("2006-01-02T15") }

// RecordMailHourSend counts one Send event for (acct, app) in the UTC hour
// of at (#1076), and drops that app's rows older than two days: the hourly
// limit reads the current hour alone.
func (s *Store) RecordMailHourSend(ctx context.Context, acct, app string, at time.Time) error {
	return s.withMailAppSQL(ctx, acct, app, "sql.RecordMailHourSend", func(v *Store) error {
		if _, err := v.db.ExecContext(ctx, `INSERT INTO mail_hour_sends (account, app, hour, sends)
VALUES (?, ?, ?, 1)
ON CONFLICT(account, app, hour) DO UPDATE SET sends = sends + 1`, acct, app, mailHour(at)); err != nil {
			return err
		}
		_, err := v.db.ExecContext(ctx, `DELETE FROM mail_hour_sends WHERE account = ? AND app = ? AND hour < ?`,
			acct, app, mailHour(at.Add(-48*time.Hour)))
		return err
	})
}

// AccountHourSends is the account's sends in one UTC hour over every app:
// the figure a plan's hourly email limit reads (#1076).
func (s *Store) AccountHourSends(ctx context.Context, account string, at time.Time) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(sends), 0) FROM mail_hour_sends
 WHERE account = ? AND hour = ?`, account, mailHour(at)).Scan(&n)
	return n, err
}

// RecordMailCallerSend counts one Send event for (acct, app, day) under its
// caller class (mail.CallerClass). The class is computed by the caller of
// this function from the event's caller identity alone; this store method
// takes it as given and validates only that it is one of the three.
func (s *Store) RecordMailCallerSend(ctx context.Context, acct, app, day, class string) error {
	switch class {
	case mail.CallerClassMailer, mail.CallerClassAppUser, mail.CallerClassOther, mail.CallerClassUnrecorded:
	default:
		return fmt.Errorf("console: unknown mail caller class %q", class)
	}
	// A write of acct/app's row alone, under that app's permit
	// (claim_mail_sql.go), like RecordMailEvent.
	return s.withMailAppSQL(ctx, acct, app, "sql.RecordMailCallerSend", func(v *Store) error {
		_, err := v.db.ExecContext(ctx, `INSERT INTO mail_caller_sends (account, app, day, class, sends)
VALUES (?, ?, ?, ?, 1)
ON CONFLICT(account, app, day, class) DO UPDATE SET sends = sends + 1`, acct, app, day, class)
		return err
	})
}

// MailCallerSends sums an app's Send events by caller class over every UTC
// day on or after sinceDay (a YYYY-MM-DD string, compared as one). A class
// with no sends is absent from the map, and a quiet app is an empty map.
func (s *Store) MailCallerSends(ctx context.Context, acct, app, sinceDay string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT class, COALESCE(SUM(sends), 0) FROM mail_caller_sends
WHERE account = ? AND app = ? AND day >= ? GROUP BY class`, acct, app, sinceDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var class string
		var n int64
		if err := rows.Scan(&class, &n); err != nil {
			return nil, err
		}
		out[class] = n
	}
	return out, rows.Err()
}

// MailCounts returns one sender's counts for one UTC day. An EMPTY sender
// reads every sender the app has, which is what the status reply's
// unchanged top-level figures mean and what a roll-up of an app in
// per-instance mode needs. A day with no rows at all is a legitimate zero.
func (s *Store) MailCounts(ctx context.Context, acct, app, sender, day string) (MailCounts, error) {
	q := `SELECT COALESCE(SUM(sends), 0), COALESCE(SUM(bounces), 0), COALESCE(SUM(complaints), 0),
       COALESCE(SUM(rejects), 0), COALESCE(SUM(deliveries), 0)
FROM mail_sender_counts WHERE account = ? AND app = ? AND day = ?`
	args := []any{acct, app, day}
	if sender != "" {
		q += ` AND sender = ?`
		args = append(args, sender)
	}
	var c MailCounts
	// An aggregate always returns exactly one row, so there is no ErrNoRows
	// branch to get wrong and a quiet day reads as zeroes by construction.
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(
		&c.Sends, &c.Bounces, &c.Complaints, &c.Rejects, &c.Deliveries); err != nil {
		return MailCounts{}, err
	}
	return c, nil
}

// mailSeenColumns are what an operator's resume had already seen of a day's
// counts: the rate checks look only past them (RestartMailRates).
var mailSeenColumns = []string{
	`ALTER TABLE mail_sender_counts ADD COLUMN seen_sends INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE mail_sender_counts ADD COLUMN seen_bounces INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE mail_sender_counts ADD COLUMN seen_complaints INTEGER NOT NULL DEFAULT 0;`,
}

// RestartMailRates starts a sender's bounce and complaint checks again from
// here: what its days have counted so far no longer weighs against it. An
// operator's resume calls it, so the resume holds unless new mail goes
// wrong. Every day kept is marked, not only today's: a late bounce is
// judged with the day its message was sent. The counts themselves, and the
// daily cap that reads them, are untouched.
func (s *Store) RestartMailRates(ctx context.Context, acct, app, sender string) error {
	return s.withMailAppSQL(ctx, acct, app, "sql.RestartMailRates", func(v *Store) error {
		_, err := v.db.ExecContext(ctx, `UPDATE mail_sender_counts
SET seen_sends = sends, seen_bounces = bounces, seen_complaints = complaints
WHERE account = ? AND app = ? AND sender = ?`, acct, app, sender)
		return err
	})
}

// mailRateCounts is one sender's day as the rate checks read it: only what
// was counted since RestartMailRates.
func (s *Store) mailRateCounts(ctx context.Context, acct, app, sender, day string) (MailCounts, error) {
	var c MailCounts
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(sends - seen_sends), 0),
       COALESCE(SUM(bounces - seen_bounces), 0), COALESCE(SUM(complaints - seen_complaints), 0)
FROM mail_sender_counts WHERE account = ? AND app = ? AND sender = ? AND day = ?`,
		acct, app, sender, day).Scan(&c.Sends, &c.Bounces, &c.Complaints)
	return c, err
}

// mailRateBreach says how a day's counts are past either SES threshold, ""
// when they are not. The send floor is what stops one bounce on a
// two-message morning reading as a 50% bounce rate and pausing a healthy
// tenant.
func mailRateBreach(c MailCounts) string {
	switch {
	case c.Sends < MinSendsForRates:
		return ""
	case c.Bounces >= MinBouncesForRate && c.BounceRate() > BounceThreshold:
		return fmt.Sprintf("bounce rate %.1f%% over %.0f%% (%d of %d)",
			c.BounceRate()*100, BounceThreshold*100, c.Bounces, c.Sends)
	case c.Complaints >= MinComplaintsForRate && c.ComplaintRate() > ComplaintThreshold:
		return fmt.Sprintf("complaint rate %.2f%% over %.1f%% (%d of %d)",
			c.ComplaintRate()*100, ComplaintThreshold*100, c.Complaints, c.Sends)
	}
	return ""
}

// resumeStaleCapPause is the ONE place the day-roll resume check lives
// (R2, review follow-up). enforceMailLimits' only production caller is the
// SES event path (recordAndEnforceMail): a paused app's IAM key is
// deactivated, so it sends nothing, so no events ever arrive to run that
// check, so an app alone on its own domain saw its cap pause as permanent
// as before the cap/rate split — while the CLI now promises it clears
// automatically. The email-status READ path (handleAPIEmailStatus) is the
// other caller: a member running `carlos email status` is exactly the
// moment a rolled-over daily budget should clear, and it is a moment that
// happens without SES traffic.
//
// Both callers share this one function so they can never drift.
//
// Fail-safe by construction, matching "RATE AND MANUAL PAUSES NEVER
// AUTO-RESUME" below: resumes ONLY when sn is currently paused, the pause
// lifts at the day roll (a CAP or a PLAN pause, mailwire.Pause's
// LiftsAtDayRoll — a RATE pause, a PER-INSTANCE pause or a kind-less
// manual/pre-existing pause all fall through untouched) on a sender that is
// not PerInstance, and the pause was applied on a UTC day STRICTLY EARLIER
// than now — same-day resumes would make the cap meaningless. The pause is
// read through mail.EffectivePause (platform mail submission decision 8), so
// a record carrying it in its Pause field and a record from before that
// field, carrying it in Provisioned, read the same.
//
// Returns the freshly re-read sender when it resumes (sn's SetSenderPaused
// write moves the pause, so callers must not patch the in-memory copy by
// hand) and whether a resume happened; sn is passed straight back, and
// resumed is false, in every other case, including sn == nil or a sender
// that is not paused.
//
// It takes no time from its caller, and nor does anything else that weighs
// an account's allowance (planMailSpent): each reads s.now() as it decides,
// under the app lock where it writes. A caller's own time may be from
// before a long pass or a wait, in an hour that is over
// (TestMailDecisionsTakeNoTime).
func (s *Server) resumeStaleCapPause(ctx context.Context, acct, app, sender string, sn *mail.Sender) (*mail.Sender, bool, error) {
	// stale is the whole condition, asked first of sn and then again of the
	// sender as read inside the mutation: sn may be a stale listing, and a
	// pause taken since (manual, rate) must stay (Astra plans-4b finding 2).
	//
	// A RATE pause, a MANUAL pause and a PER-INSTANCE pause all fall through
	// untouched. The first two never auto-resume by design; the third must
	// not, because resuming reactivates every key including the standalones
	// and the app credential every instance still holds.
	stale := func(cur *mail.Sender) bool {
		now := s.now()
		pz := mail.EffectivePause(cur)
		if pz == nil || cur.PerInstance {
			return false
		}
		// A sender with nothing to send through keeps its pause: Undeclare
		// leaves one on an app whose credential it removed, SetSenderPaused
		// refuses such a sender, and this runs on the status read that
		// `carlos email enable` starts with. Enable mints the next key
		// paused, and the resume after that lifts it.
		if !mail.CanSend(cur) {
			return false
		}
		// A pause dated earlier TODAY (or a clock oddity puts it in the
		// future) is not a day roll yet; the plan's hourly pause (#1076)
		// lifts on the hour roll the same way.
		return (pz.LiftsAtDayRoll() && pz.At.UTC().Format("2006-01-02") < now.UTC().Format("2006-01-02")) ||
			(pz.LiftsAtHourRoll() && mailHour(pz.At) < mailHour(now))
	}
	if sn == nil || !stale(sn) {
		return sn, false, nil
	}
	// An hourly hold whose day is spent becomes the day's first; the check
	// inside the write below then sees the day's hold, and lifts nothing.
	if pz := mail.EffectivePause(sn); pz.Kind == mail.PauseKindPlan || pz.LiftsAtHourRoll() {
		if _, err := s.enforceAccountMail(ctx, acct); err != nil {
			return nil, false, err
		}
	}
	// No pause lifts while the day's or the current hour's allowance is
	// spent (planMailSpent; Paul, #1086 decision 6). This is every resume
	// path's one check, and it is asked under the app lock, where
	// enforceAccountMail decides too. A send counted before it keeps the
	// pause; one counted after it finds the sender resumed and pauses it.
	var spentErr error
	stillStale := func(cur *mail.Sender) bool {
		if !stale(cur) {
			return false
		}
		spent, err := s.planMailSpent(ctx, acct)
		spentErr = err
		return err == nil && !spent
	}
	if _, err := mail.SetSenderPausedIf(ctx, s.claimMailStore(), s.cfg.MailProvisioner, acct, app, sender, false, "", s.now(), stillStale); err != nil {
		if errors.Is(err, mail.ErrNotEligible) {
			return sn, false, spentErr
		}
		return nil, false, err
	}
	if a, err := s.store.AccountBySqid(acct); err != nil {
		log.Printf("console: mail resume audit: resolving account %s: %v", acct, err)
		jobFailed(ctx, fmt.Errorf("mail resume audit: resolving account %s: %w", acct, err))
	} else if a != nil {
		what := "daily cap pause cleared on the UTC day roll"
		if mail.EffectivePause(sn).LiftsAtHourRoll() {
			what = freeStorageCopy["mail.plan_hour.resumed"]
		}
		s.audit(a, app, "ses", "mail.resumed", fmt.Sprintf("%s: %s", mailAuditSubject(app, sender), what))
	}
	fresh, _, err := mail.GetSender(ctx, s.cfg.Releases, acct, app, sender)
	if err != nil {
		return nil, false, err
	}
	return fresh, true, nil
}

// enforceMailLimits pauses a sender that has exceeded its daily cap or is
// past either SES threshold, and reports why. The cap and the pause are the
// sender's own, so one sender's breach leaves its siblings sending.
//
// The rate thresholds are applied only once MinSendsForRates messages have
// gone out that day: without that floor, one bounce on a two-message morning
// is a 50% bounce rate and a healthy tenant is paused before it has sent
// anything real.
//
// A pause MUST be visible. It is written to the account's audit log with the
// counts that caused it and surfaced on the app page — a silent pause
// presents to the member as "email stopped working", which is the failure
// this whole mechanism is supposed to prevent someone else's tenant causing.
//
// sentAt is when the event's message was sent, which picks the day the
// sender's own checks read.
func (s *Server) enforceMailLimits(ctx context.Context, acct, app, sender string, sentAt time.Time) (bool, string, error) {
	// The account-wide plan pause (plans 4b) runs after the sender's own
	// checks, whatever they decided: one sender's event can carry the
	// account past twice its daily limit.
	// It measures TODAY, not the event's day: a delayed event for an
	// earlier day must not pause an account that has since resumed (Astra
	// plans-4b finding 3). The sender's own counters keep the event's day.
	defer func() {
		if _, err := s.enforceAccountMail(ctx, acct); err != nil {
			log.Printf("console: plan mail %s: %v", acct, err)
		}
	}()
	sn, _, err := mail.GetSender(ctx, s.cfg.Releases, acct, app, sender)
	if err != nil {
		return false, "", err
	}
	// Nothing can send as this sender: no credential and no switched app.
	if !mail.CanSend(sn) {
		return false, "", nil
	}
	if mail.EffectivePause(sn) != nil {
		// A late event says nothing about the allowance now, so it lifts
		// nothing. The hourly pass does.
		if mailHour(sentAt) != mailHour(s.now()) {
			return false, "", nil
		}
		fresh, resumed, err := s.resumeStaleCapPause(ctx, acct, app, sender, sn)
		if err != nil {
			return false, "", err
		}
		if !resumed {
			return false, "", nil
		}
		// Re-read via resumeStaleCapPause: SetSenderPaused just wrote a
		// fresh sender (the pause moved), and everything below reads sn
		// fresh rather than patching the in-memory copy by hand.
		sn = fresh
		if !mail.CanSend(sn) || mail.EffectivePause(sn) != nil {
			return false, "", nil
		}
	}
	day := sentAt.UTC().Format("2006-01-02")
	// The real sender, not "": MailCounts treats "" as every sender the app
	// has, and this cap belongs to ONE sender — summing every sibling's
	// traffic into it would let one sender's cap trip on another sender's
	// mail, which is exactly what keying the cap to the sender is meant to
	// stop.
	c, err := s.store.MailCounts(ctx, acct, app, sender, day)
	if err != nil {
		return false, "", err
	}
	rate, err := s.store.mailRateCounts(ctx, acct, app, sender, day)
	if err != nil {
		return false, "", err
	}
	cap := TierCap("")
	if sn.Grant != nil && sn.Grant.DailyCap > 0 {
		cap = sn.Grant.DailyCap
	}

	reason, kind := mailRateBreach(rate), mail.PauseKindRate
	if c.Sends >= cap {
		reason, kind = fmt.Sprintf("daily cap %d reached (%d sent)", cap, c.Sends), mail.PauseKindCap
	}
	if reason == "" {
		return false, "", nil
	}

	// Asked again of the sender as read inside the mutation: the read above
	// may be stale, and a pause taken since (a manual one, say) must not be
	// rewritten as this automatic one, whose kind could lift it at the day
	// roll. The same rule as the plan pause (planmail.go). The rates are
	// read again too: an operator may have resumed the sender since, on the
	// very counts read above.
	var rateErr error
	stillUnpaused := func(cur *mail.Sender) bool {
		if !mail.CanSend(cur) || mail.EffectivePause(cur) != nil {
			return false
		}
		if kind == mail.PauseKindCap {
			return true
		}
		rate, rateErr = s.store.mailRateCounts(ctx, acct, app, sender, day)
		reason = mailRateBreach(rate)
		return rateErr == nil && reason != ""
	}
	if _, err := mail.SetSenderPausedIf(ctx, s.claimMailStore(), s.cfg.MailProvisioner, acct, app, sender, true, kind, sentAt, stillUnpaused); err != nil {
		if errors.Is(err, mail.ErrNotEligible) {
			return false, "", rateErr
		}
		return false, "", err
	}
	// Audit AFTER the write it announces, and never before — a pause the
	// member cannot see is the failure §9 exists to prevent someone else's
	// tenant causing.
	if a, err := s.store.AccountBySqid(acct); err != nil {
		log.Printf("console: mail pause audit: resolving account %s: %v", acct, err)
	} else if a != nil {
		s.audit(a, app, "ses", "mail.paused", fmt.Sprintf("%s: %s", mailAuditSubject(app, sender), reason))
	}
	return true, reason, nil
}

// mailAuditSubject names what a pause or resume audit line is about. These
// lines render on the app overview page, so they are member-facing copy
// that never went through this repo's copy-review gate for the "/sender"
// form. Every app has exactly one sender today (the app sender, mail.
// SenderAppID), so naming it on that line would add "/app" for zero
// information a member could use, and would be an unreviewed copy change.
// Only a sender OTHER than the app sender earns the "/sender" suffix, which
// keeps every live app's audit line byte-identical to what it already
// prints.
func mailAuditSubject(app, sender string) string {
	if sender == mail.SenderAppID {
		return app
	}
	return app + "/" + sender
}

// RATE AND MANUAL PAUSES NEVER AUTO-RESUME. A RATE pause that lifted itself
// at midnight would let an abusive tenant breach SES's account-review
// thresholds again every day forever, which is not a limit — it is a
// schedule. A MANUAL (operator) pause is a human's deliberate decision,
// which only a human — through the door — gets to undo. Resume for either
// is a decision, taken through the door.
//
// A CAP pause is different (I3, review follow-up, amending the rule this
// comment used to state without exception): it is computed from PER-DAY
// counts, so "never auto-resumes" turned an ordinary tier limit into a
// permanent one — see the day-roll check above.

// AccountSends is the account's sends for one UTC day over every app and
// sender: the account-wide figure a plan's email cap reads (spec §5.6).
func (s *Store) AccountSends(ctx context.Context, account, day string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(sends), 0) FROM mail_sender_counts
 WHERE account = ? AND day = ?`, account, day).Scan(&n)
	return n, err
}
