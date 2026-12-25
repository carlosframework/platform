package console

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The emails an operator action owes (spec §5 and §7). They are written in
// the same commit as the action, so an agent's action always tells the ops
// owners, and sent from the table: at once by the door, and by a job of
// their own until each has gone out.

// The states of an operator_mail row beyond opMailQueued and opMailHeld.
// Stored; keep the strings.
const (
	opMailSent    = "sent"
	opMailDropped = "dropped"
	opMailFailed  = "failed" // given up on
)

const (
	opMailTimeout  = 30 * time.Second
	opMailLease    = 5 * time.Minute // a send in hand, before another may try
	opMailMaxWait  = time.Hour
	opMailAttempts = 72 // about three days, at opMailMaxWait
	opMailBatch    = 50
)

// actionMail is one row of operator_mail.
type actionMail struct {
	ID, ActionID    int64
	Kind, To, State string
	Attempts        int
	NextAt          time.Time
}

const actionMailColumns = `id, action_id, kind, address, state, attempts, next_at`

func (s *Store) actionMailWhere(ctx context.Context, where string, args ...any) ([]actionMail, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+actionMailColumns+` FROM operator_mail WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []actionMail
	for rows.Next() {
		var m actionMail
		var next int64
		if err := rows.Scan(&m.ID, &m.ActionID, &m.Kind, &m.To, &m.State, &m.Attempts, &next); err != nil {
			return nil, err
		}
		m.NextAt = time.Unix(next, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// takeActionMail claims m for one send, so two passes never send it twice
// at once. A console that stops in the middle leaves it to be tried again.
func (s *Store) takeActionMail(ctx context.Context, m actionMail, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE operator_mail SET next_at = ?, attempts = attempts + 1
 WHERE id = ? AND state = ? AND next_at = ? AND attempts = ?`, now.Add(opMailLease).Unix(), m.ID, opMailQueued, m.NextAt.Unix(), m.Attempts)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) settleActionMail(ctx context.Context, id int64, state string, next, sent time.Time) error {
	var at int64
	if !sent.IsZero() {
		at = sent.Unix()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE operator_mail SET state = ?, next_at = ?, sent_at = ? WHERE id = ?`, state, next.Unix(), at, id)
	return err
}

// decideNotice sends or drops an action's held owner notice; false when
// none is held.
func (s *Store) decideNotice(ctx context.Context, actionID int64, state string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE operator_mail SET state = ?, next_at = ? WHERE action_id = ? AND kind = ? AND state = ?`,
		state, now.Unix(), actionID, opMailOwner, opMailHeld)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// mailState is where an action's emails of one kind have got to: the state
// furthest from sent, "" when it owes none.
func mailState(rows []actionMail, kind string) string {
	worst := ""
	rank := map[string]int{opMailDropped: 1, opMailSent: 2, opMailQueued: 3, opMailFailed: 4, opMailHeld: 5}
	for _, m := range rows {
		if m.Kind == kind && rank[m.State] > rank[worst] {
			worst = m.State
		}
	}
	return worst
}

// canEmail reports whether the console has any way to send an email now.
func (s *Server) canEmail(ctx context.Context) bool {
	return s.sendFederated != nil || s.mailReady(ctx)
}

// actionMailRows is the emails a owes when it is taken. An agent's action
// tells every ops owner and holds the owner's notice; hold does that for a
// person. A platform's customer is told through the platform's owners.
func (s *Server) actionMailRows(ctx context.Context, a OperatorAction, hold bool) ([]operatorMailRow, error) {
	var out []operatorMailRow
	state := opMailQueued
	if a.Credential != "" {
		members, err := s.store.Members(OpsAccountID)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			if m.Role == RoleOwner {
				out = append(out, operatorMailRow{Kind: opMailOps, To: m.Name, State: opMailQueued})
			}
		}
		if len(out) == 0 || !s.canEmail(ctx) {
			return nil, errNoOpsEmail
		}
		state = opMailHeld
	}
	if hold {
		state = opMailHeld
	}
	owners := []string{a.Address}
	if a.Kind != actionPerson {
		acct, err := s.store.AccountByIDContext(ctx, a.AccountID)
		if err != nil {
			return nil, err
		}
		if acct == nil {
			return nil, fmt.Errorf("account %d: not found", a.AccountID)
		}
		if owners, _, err = s.planNoticeRecipients(ctx, acct); err != nil {
			return nil, err
		}
	}
	for _, to := range owners {
		out = append(out, operatorMailRow{Kind: opMailOwner, To: to, State: state})
	}
	return out, nil
}

// errNoOpsEmail refuses an agent's action that would tell nobody.
var errNoOpsEmail = errors.New("no ops owner can be emailed")

// StartOperatorEmails sends the emails operator actions owe, now and then
// every minute. It is not part of another pass: an email can take half a
// minute, and a person can be suspended on a console with no plans.
func (s *Server) StartOperatorEmails(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		_ = s.jobs.Run(ctx, "StartOperatorEmails", func(ctx context.Context) error { s.operatorMailPass(ctx); return nil })
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// operatorMailPass sends every email that is due.
func (s *Server) operatorMailPass(ctx context.Context) {
	fail := func(err error) {
		log.Printf("console: operator emails: %v", err)
		jobFailed(ctx, fmt.Errorf("operator emails: %w", err))
	}
	due, err := s.store.actionMailWhere(ctx, `state = ? AND next_at <= ? ORDER BY id LIMIT ?`, opMailQueued, s.now().Unix(), opMailBatch)
	if err != nil {
		fail(err)
		return
	}
	for _, m := range due {
		if ctx.Err() != nil {
			return
		}
		if err := s.sendActionMail(ctx, m); err != nil {
			fail(fmt.Errorf("action %d: %w", m.ActionID, err))
		}
	}
}

func (s *Server) sendActionMail(ctx context.Context, m actionMail) error {
	now := s.now() // not the pass's: the emails before this one may have been slow
	if ok, err := s.store.takeActionMail(ctx, m, now); err != nil || !ok {
		return err
	}
	a, err := s.store.OperatorActionByID(ctx, m.ActionID)
	if err != nil {
		return err
	}
	if a == nil || m.Kind == opMailOwner && !a.UndoneAt.IsZero() {
		// Nothing is stopped any more, so there is nothing to tell them.
		return s.store.settleActionMail(ctx, m.ID, opMailDropped, now, time.Time{})
	}
	n, err := s.actionNotice(ctx, *a, m.Kind)
	if err == nil {
		var text, html string
		if text, html, err = s.renderActionNotice(n); err == nil {
			sctx, cancel := context.WithTimeout(ctx, opMailTimeout)
			_, err = s.deliverHTML(sctx, m.To, n.Heading, text, html, opMailTimeout*3/5)
			cancel()
		}
	}
	if err == nil {
		return s.store.settleActionMail(ctx, m.ID, opMailSent, now, now)
	}
	state, wait := opMailQueued, min(time.Minute<<min(m.Attempts, 6), opMailMaxWait)
	if m.Attempts+1 >= opMailAttempts {
		state = opMailFailed
	}
	return errors.Join(err, s.store.settleActionMail(ctx, m.ID, state, now.Add(wait), time.Time{}))
}

// actionNotice is an email before it is written out.
type actionNotice struct {
	Heading  string
	Paras    []string
	Facts    []noticeLine
	Commands []noticeLine
}

type noticeLine struct{ Label, Text string }

// actionNotice is what a says to the ops owners, or to the people it stops,
// who are told neither the reason nor the evidence.
func (s *Server) actionNotice(ctx context.Context, a OperatorAction, kind string) (actionNotice, error) {
	fill := func(key string) string {
		app, address := a.App, a.Address
		if kind == opMailOps {
			app, address = unlinked(app), unlinked(address)
		}
		return strings.NewReplacer("{account}", a.Account, "{app}", app, "{address}", address,
			"{host}", OriginHost(s.cfg.Origin)).Replace(operatorCopy[key])
	}
	if kind == opMailOps {
		id := strconv.FormatInt(a.ID, 10)
		return actionNotice{
			Heading: fill("mail.ops.heading." + a.Kind),
			Paras:   []string{fill("mail.ops.intro")},
			Facts:   []noticeLine{{fill("mail.ops.reason"), unlinked(a.Reason)}, {fill("mail.ops.evidence"), unlinked(a.Evidence)}},
			Commands: []noticeLine{
				{fill("mail.ops.restore"), "carlos operator restore " + id + " --reason \"...\""},
				{fill("mail.ops.notice"), "carlos operator notice " + id + " send"},
			},
		}, nil
	}
	n := actionNotice{Heading: fill("mail.owner.heading." + a.Kind), Paras: []string{fill("mail.owner.body." + a.Kind), fill("mail.owner.kept"), fill("mail.owner.contact")}}
	return n, nil
}

var (
	noticeURL = regexp.MustCompile(`(?i)\bh(tt)(ps?:)`)
	noticeDot = regexp.MustCompile(`\.(\pL)`)
)

// unlinked is text somebody may have been given by the person being looked
// at, safe to put in an email: nothing in it becomes a link, not even the
// bare names an email program links by itself, and it has no control
// characters.
func unlinked(text string) string {
	text = strings.Map(func(r rune) rune {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, text)
	return noticeDot.ReplaceAllString(noticeURL.ReplaceAllString(text, "hxx$2"), "[.]$1")
}

//go:embed emails/operator_notice.html
var operatorNoticeHTML string

var operatorNoticeTemplate = template.Must(template.New("operator_notice").Parse(operatorNoticeHTML))

func (s *Server) renderActionNotice(n actionNotice) (text, html string, err error) {
	host := OriginHost(s.cfg.Origin)
	lines := []string{n.Heading}
	for _, p := range n.Paras {
		lines = append(lines, "", p)
	}
	for _, f := range n.Facts {
		lines = append(lines, "", f.Label, f.Text)
	}
	for _, c := range n.Commands {
		lines = append(lines, "", c.Label, "", "    "+c.Text)
	}
	lines = append(lines, "", host)
	var b bytes.Buffer
	err = operatorNoticeTemplate.Execute(&b, map[string]any{
		"Heading": n.Heading, "Paras": n.Paras, "Facts": n.Facts, "Commands": n.Commands, "Host": host})
	return strings.Join(lines, "\n") + "\n", b.String(), err
}
