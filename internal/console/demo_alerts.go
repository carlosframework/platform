package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const demoAlertSeenBox = "demo-abuse"

// DemoAlertConfig is independent of demo serving and admission limits.
type DemoAlertConfig struct {
	Enabled, Digest                             bool
	BudgetPercent, IPCount, FewIPs, PrefixCount int
	CreateWindow                                time.Duration
	RefusalCount                                int
	RefusalWindow                               time.Duration
	ReportsPerHour                              int
}

func LoadDemoAlertConfig(getenv func(string) string) (DemoAlertConfig, error) {
	c := DemoAlertConfig{Digest: true, BudgetPercent: 80, IPCount: 20, FewIPs: 3,
		PrefixCount: 30, CreateWindow: time.Hour, RefusalCount: 30, RefusalWindow: 10 * time.Minute, ReportsPerHour: 5}
	for key, dst := range map[string]*bool{"ENABLED": &c.Enabled, "DIGEST": &c.Digest} {
		key = "CONSOLE_DEMO_ALERT_" + key
		if raw := strings.TrimSpace(getenv(key)); raw != "" {
			v, err := strconv.ParseBool(raw)
			if err != nil {
				return c, fmt.Errorf(demoAlertConfigError, key)
			}
			*dst = v
		}
	}
	for key, dst := range map[string]*int{"BUDGET_PERCENT": &c.BudgetPercent, "IP_COUNT": &c.IPCount,
		"FEW_IPS": &c.FewIPs, "PREFIX_COUNT": &c.PrefixCount, "REFUSAL_COUNT": &c.RefusalCount, "REPORTS_PER_HOUR": &c.ReportsPerHour} {
		key = "CONSOLE_DEMO_ALERT_" + key
		if raw := strings.TrimSpace(getenv(key)); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil {
				return c, fmt.Errorf(demoAlertConfigError, key)
			}
			*dst = v
		}
	}
	for key, dst := range map[string]*time.Duration{"CREATE_WINDOW": &c.CreateWindow, "REFUSAL_WINDOW": &c.RefusalWindow} {
		key = "CONSOLE_DEMO_ALERT_" + key
		if raw := strings.TrimSpace(getenv(key)); raw != "" {
			v, err := time.ParseDuration(raw)
			if err != nil {
				return c, fmt.Errorf(demoAlertConfigError, key)
			}
			*dst = v
		}
	}
	return c, c.validate()
}

func (c DemoAlertConfig) validate() error {
	for _, p := range []struct {
		name            string
		value, min, max int
	}{
		{"BUDGET_PERCENT", c.BudgetPercent, 1, 100}, {"IP_COUNT", c.IPCount, 1, 1000000},
		{"FEW_IPS", c.FewIPs, 1, 100}, {"PREFIX_COUNT", c.PrefixCount, 1, 1000000},
		{"REFUSAL_COUNT", c.RefusalCount, 1, 1000000}, {"REPORTS_PER_HOUR", c.ReportsPerHour, 0, 1000000},
	} {
		if p.value < p.min || p.value > p.max {
			return fmt.Errorf(demoAlertConfigError, "CONSOLE_DEMO_ALERT_"+p.name)
		}
	}
	for key, v := range map[string]time.Duration{"CREATE_WINDOW": c.CreateWindow, "REFUSAL_WINDOW": c.RefusalWindow} {
		if v < time.Minute || v > 24*time.Hour || v%time.Minute != 0 {
			return fmt.Errorf(demoAlertConfigError, "CONSOLE_DEMO_ALERT_"+key)
		}
	}
	return nil
}

func (s *Store) migrateDemoAlerts() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS demo_alert_digests (
 address TEXT PRIMARY KEY, through_at INTEGER NOT NULL, sent_day INTEGER NOT NULL,
 report_ids TEXT NOT NULL DEFAULT '[]'
) WITHOUT ROWID`)
	return err
}

type demoAlertSignal struct {
	rule   string
	count  int64
	firing bool
	text   string
}

// A single transaction prunes expired inputs and reads a consistent snapshot.
func (s *Store) demoAlertSignals(ctx context.Context, c DemoAlertConfig, dailyBudget int, now time.Time) ([]demoAlertSignal, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := pruneDemoAlertAdmissions(ctx, tx, now); err != nil {
		return nil, err
	}
	var daily, ips, prefix, refusals, reports int64
	queries := []struct {
		dst   *int64
		query string
		args  []any
	}{
		{&daily, `SELECT count(*) FROM demo_admissions WHERE attempted_at>? AND attempted_at<=?`, []any{now.Add(-24 * time.Hour).UnixNano(), now.UnixNano()}},
		{&ips, `SELECT coalesce(sum(n),0) FROM (SELECT count(*) n FROM demo_admissions WHERE attempted_at>? AND attempted_at<=? GROUP BY ip_hash ORDER BY n DESC LIMIT ?)`, []any{now.Add(-c.CreateWindow).UnixNano(), now.UnixNano(), c.FewIPs}},
		{&prefix, `SELECT coalesce(max(n),0) FROM (SELECT count(*) n FROM demo_admissions WHERE attempted_at>? AND attempted_at<=? AND prefix_hash IS NOT NULL GROUP BY prefix_hash)`, []any{now.Add(-c.CreateWindow).UnixNano(), now.UnixNano()}},
		{&refusals, `SELECT coalesce(sum(refusals),0) FROM demo_admission_refusals WHERE minute>=? AND minute<=?`, []any{now.Truncate(time.Minute).Add(-c.RefusalWindow + time.Minute).Unix(), now.Truncate(time.Minute).Unix()}},
		{&reports, `SELECT count(*) FROM demo_reports WHERE created_at>? AND created_at<=?`, []any{now.Add(-time.Hour).Unix(), now.Unix()}},
	}
	for _, q := range queries {
		if err := tx.QueryRowContext(ctx, q.query, q.args...).Scan(q.dst); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// Compute the integer ceiling without multiplying an unbounded configured
	// budget, which also keeps 32-bit CLI builds out of this arithmetic.
	budget := int64(dailyBudget)
	threshold := (budget/100)*int64(c.BudgetPercent) + (budget%100*int64(c.BudgetPercent)+99)/100
	return []demoAlertSignal{
		{"budget", daily, budget > 0 && daily >= threshold, fmt.Sprintf(demoAlertText["budget"], daily, c.BudgetPercent, dailyBudget)},
		{"ips", ips, ips >= int64(c.IPCount), fmt.Sprintf(demoAlertText["ips"], ips, c.FewIPs, c.CreateWindow)},
		{"prefix", prefix, prefix >= int64(c.PrefixCount), fmt.Sprintf(demoAlertText["prefix"], prefix, c.CreateWindow)},
		{"refusals", refusals, refusals >= int64(c.RefusalCount), fmt.Sprintf(demoAlertText["refusals"], refusals, c.RefusalWindow)},
		{"reports", reports, reports > int64(c.ReportsPerHour), fmt.Sprintf(demoAlertText["reports"], reports, c.ReportsPerHour)},
	}, nil
}

// The recipient authority matches apiSystemRoller: configured system operators
// plus ops owners. Fleet-operator status alone does not receive demo mail.
func (s *Server) demoAlertRecipients() (*alertRun, error) {
	members, err := s.store.Members(OpsAccountID)
	if err != nil {
		return nil, err
	}
	// Configured entries are typed input, canonicalised as identityListed
	// does; stored owners are used exactly (grantRecipients skips one that is
	// not canonical).
	var addrs []string
	for _, entry := range s.cfg.SystemOperators {
		if c, ok := canonicalIdentity(entry); ok {
			addrs = append(addrs, c)
		}
	}
	for _, member := range members {
		if member.Role == RoleOwner {
			addrs = append(addrs, member.Name)
		}
	}
	return s.grantRecipients(addrs)
}

// Runs after the fleet engine's pass and heartbeat, on its existing minute
// cadence. The server mutex prevents overlapping passes; serve already holds
// the deployment's exclusive console database lock.
func (s *Server) demoAlertPass(ctx context.Context) error {
	c := s.cfg.DemoAlerts
	if !c.Enabled || s.cfg.HostClaim || s.store.claimGated() {
		return nil
	}
	if err := c.validate(); err != nil {
		return err
	}
	s.demoAlertMu.Lock()
	defer s.demoAlertMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, alertPassBudget)
	defer cancel()
	now := s.alertClockNow().UTC()
	signals, err := s.store.demoAlertSignals(ctx, c, s.cfg.Demo.CreateGlobalDay, now)
	if err != nil {
		return err
	}
	run, err := s.demoAlertRecipients()
	if err != nil {
		return err
	}
	if len(run.to)+len(run.missing) == 0 {
		return errors.New(demoAlertNoRecipients)
	}
	var failures []error
	for _, addr := range run.missing {
		run.to = append(run.to, operatorGrant{address: addr})
	}
	for _, recipient := range run.to {
		for _, signal := range signals {
			seen, _, err := s.store.AlertSeen(demoAlertSeenBox, signal.rule, recipient.address)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if !signal.firing {
				if seen {
					failures = append(failures, s.store.SetAlertSeen(demoAlertSeenBox, signal.rule, recipient.address, false))
				}
				continue
			}
			if seen {
				continue
			}
			body := fmt.Sprintf(demoAlertBody, signal.text, s.cfg.Origin)
			if err := s.sendDemoAlert(ctx, recipient, demoAlertSubject, body); err != nil {
				failures = append(failures, fmt.Errorf(demoAlertDeliveryError, recipient.address, err))
				if demoAlertTimedOut(ctx, err) {
					return errors.Join(failures...)
				}
				continue
			}
			failures = append(failures, s.store.SetAlertSeen(demoAlertSeenBox, signal.rule, recipient.address, true))
		}
		if c.Digest {
			err := s.demoReportDigest(ctx, recipient, now)
			failures = append(failures, err)
			if demoAlertTimedOut(ctx, err) {
				return errors.Join(failures...)
			}
		}
	}
	return errors.Join(failures...)
}

func demoAlertTimedOut(ctx context.Context, err error) bool {
	var timeout interface{ Timeout() bool }
	return ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || (errors.As(err, &timeout) && timeout.Timeout())
}

func (s *Server) sendDemoAlert(ctx context.Context, recipient operatorGrant, subject, body string) error {
	ctx, cancel := context.WithTimeout(ctx, alertEmailTimeout)
	defer cancel()
	if recipient.token != "" && s.sendApp != nil {
		_, err := s.sendApp(ctx, recipient.token, recipient.address, subject, body)
		return errors.Join(err, ctx.Err())
	}
	// Send would ensure/verify the identity on a cold cache, including S3
	// reads. This optional interface uses only an already verified identity.
	if sender, ok := s.consoleMail.(interface {
		SendReady(context.Context, string, string, string) error
	}); ok {
		err := sender.SendReady(ctx, recipient.address, subject, body)
		return errors.Join(err, ctx.Err())
	}
	return ErrConsoleMailNotReady
}

func (s *Server) demoReportDigest(ctx context.Context, recipient operatorGrant, now time.Time) error {
	var through, day int64
	var raw string
	err := s.store.db.QueryRowContext(ctx, `SELECT through_at,sent_day,report_ids FROM demo_alert_digests WHERE address=?`, recipient.address).Scan(&through, &day, &raw)
	first := errors.Is(err, sql.ErrNoRows)
	if err != nil && !first {
		return err
	}
	today := now.Truncate(24 * time.Hour).Unix()
	if day >= today {
		return nil
	}
	if first {
		through = now.Add(-24 * time.Hour).Unix()
	}
	var previous []string
	if !first {
		if err := json.Unmarshal([]byte(raw), &previous); err != nil {
			return err
		}
	}
	seen := make(map[string]bool, len(previous))
	for _, id := range previous {
		seen[id] = true
	}
	// Report timestamps are captured before the request body is read. A time
	// watermark alone can skip a late commit forever. Remember the IDs actually
	// observed instead. The report table is capped at 2,000 rows; each successful
	// digest replaces this snapshot, dropping IDs whose reports were pruned.
	rows, err := s.store.db.QueryContext(ctx, `SELECT id,created_at FROM demo_reports WHERE created_at<? ORDER BY id`, now.Unix())
	if err != nil {
		return err
	}
	var ids []string
	var count int64
	for rows.Next() {
		var id string
		var created int64
		if err := rows.Scan(&id, &created); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
		if !seen[id] && (!first || created >= through) {
			count++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if count == 0 {
		// Prune acknowledged IDs even on an empty day. Do not spend today's send.
		if !first {
			_, err = s.store.db.ExecContext(ctx, `UPDATE demo_alert_digests SET report_ids=? WHERE address=?`, string(encoded), recipient.address)
		}
		return err
	}
	body := fmt.Sprintf(demoAlertDigestBody, count, time.Unix(through, 0).UTC().Format(time.RFC3339), now.Format(time.RFC3339), s.cfg.Origin)
	if err := s.sendDemoAlert(ctx, recipient, demoAlertDigestSubject, body); err != nil {
		return fmt.Errorf(demoAlertDeliveryError, recipient.address, err)
	}
	_, err = s.store.db.ExecContext(ctx, `INSERT INTO demo_alert_digests(address,through_at,sent_day,report_ids) VALUES(?,?,?,?) ON CONFLICT(address) DO UPDATE SET through_at=excluded.through_at,sent_day=excluded.sent_day,report_ids=excluded.report_ids`, recipient.address, now.Unix(), today, string(encoded))
	return err
}
