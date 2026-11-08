package console

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/release"
)

func demoAlertDefaults(t *testing.T) DemoAlertConfig {
	t.Helper()
	c, err := LoadDemoAlertConfig(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDemoAlertConfig(t *testing.T) {
	c := demoAlertDefaults(t)
	if c.Enabled || !c.Digest || c.BudgetPercent != 80 || c.IPCount != 20 || c.FewIPs != 3 || c.PrefixCount != 30 || c.CreateWindow != time.Hour || c.RefusalCount != 30 || c.RefusalWindow != 10*time.Minute || c.ReportsPerHour != 5 {
		t.Fatalf("defaults: %+v", c)
	}
	env := map[string]string{"ENABLED": "true", "DIGEST": "false", "BUDGET_PERCENT": "90", "IP_COUNT": "25", "FEW_IPS": "2", "PREFIX_COUNT": "40", "CREATE_WINDOW": "2h", "REFUSAL_COUNT": "50", "REFUSAL_WINDOW": "5m", "REPORTS_PER_HOUR": "0"}
	c, err := LoadDemoAlertConfig(func(k string) string { return env[strings.TrimPrefix(k, "CONSOLE_DEMO_ALERT_")] })
	if err != nil || !c.Enabled || c.Digest || c.BudgetPercent != 90 || c.IPCount != 25 || c.FewIPs != 2 || c.PrefixCount != 40 || c.CreateWindow != 2*time.Hour || c.RefusalCount != 50 || c.RefusalWindow != 5*time.Minute || c.ReportsPerHour != 0 {
		t.Fatalf("settings: %+v %v", c, err)
	}
	for _, tt := range []struct{ k, v string }{{"ENABLED", "yes"}, {"DIGEST", "wat"}, {"BUDGET_PERCENT", "0"}, {"BUDGET_PERCENT", "101"}, {"IP_COUNT", "-1"}, {"FEW_IPS", "101"}, {"PREFIX_COUNT", "0"}, {"REFUSAL_COUNT", "1000001"}, {"REPORTS_PER_HOUR", "-1"}, {"CREATE_WINDOW", "1s"}, {"CREATE_WINDOW", "25h"}, {"REFUSAL_WINDOW", "90s"}, {"REFUSAL_WINDOW", "nope"}, {"IP_COUNT", "100000000000000000000000"}} {
		t.Run(tt.k+tt.v, func(t *testing.T) {
			_, err := LoadDemoAlertConfig(func(k string) string {
				if k == "CONSOLE_DEMO_ALERT_"+tt.k {
					return tt.v
				}
				return ""
			})
			if err == nil {
				t.Fatal("accepted invalid setting")
			}
		})
	}
}

var demoAlertTime = time.Date(2026, 11, 8, 12, 0, 30, 0, time.UTC)

func alertAttempt(t *testing.T, st *Store, at time.Time, ip, prefix byte) {
	t.Helper()
	a, b := make([]byte, 32), make([]byte, 32)
	a[0] = ip
	b[0] = prefix
	if _, err := st.db.Exec(`INSERT INTO demo_admissions(ip_hash,prefix_hash,attempted_at) VALUES(?,?,?)`, a, b, at.UnixNano()); err != nil {
		t.Fatal(err)
	}
}
func alertReport(t *testing.T, st *Store, at time.Time, id string) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO demo_reports(id,demo_id,host,category,details,created_at,ip_hash) VALUES(?, 'fixture', 'demo.example.test','other','private report detail',?,?)`, id, at.Unix(), make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
}
func signalNamed(t *testing.T, st *Store, c DemoAlertConfig, budget int, now time.Time, name string) demoAlertSignal {
	t.Helper()
	sigs, err := st.demoAlertSignals(t.Context(), c, budget, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sigs {
		if s.rule == name {
			return s
		}
	}
	t.Fatal("signal missing")
	return demoAlertSignal{}
}

func TestDemoAlertSignalThresholds(t *testing.T) {
	for _, rule := range []string{"budget", "ips", "prefix", "refusals", "reports"} {
		t.Run(rule, func(t *testing.T) {
			st, _ := demoTestStore(t)
			c := demoAlertDefaults(t)
			c.IPCount = 3
			c.FewIPs = 2
			c.PrefixCount = 3
			c.RefusalCount = 3
			c.ReportsPerHour = 2
			for i := 0; i < 4; i++ {
				if rule == "refusals" {
					if err := st.RecordDemoAdmissionRefusal(t.Context(), demoAlertTime); err != nil {
						t.Fatal(err)
					}
				} else if rule == "reports" {
					alertReport(t, st, demoAlertTime.Add(-time.Second), fmt.Sprint(i))
				} else {
					alertAttempt(t, st, demoAlertTime.Add(-time.Second), byte(i%2), 1)
				}
				s := signalNamed(t, st, c, 3, demoAlertTime, rule) // ceil(3 * 80%) = 3
				if s.firing != (i >= 2) {
					t.Fatalf("%s count=%d firing=%v", rule, i+1, s.firing)
				}
			}
		})
	}
}

func TestDemoAlertSignalWindowsAndConcentration(t *testing.T) {
	st, _ := demoTestStore(t)
	c := demoAlertDefaults(t)
	c.IPCount = 4
	c.FewIPs = 2
	c.PrefixCount = 4
	for i := 0; i < 4; i++ {
		alertAttempt(t, st, demoAlertTime.Add(-time.Second), byte(i), byte(i))
	}
	if signalNamed(t, st, c, 100, demoAlertTime, "ips").firing || signalNamed(t, st, c, 100, demoAlertTime, "prefix").firing {
		t.Fatal("dispersed traffic fired")
	}
	// Busy sources must still be found among unrelated background traffic.
	alertAttempt(t, st, demoAlertTime.Add(-time.Second), 0, 0)
	alertAttempt(t, st, demoAlertTime.Add(-time.Second), 1, 0)
	if !signalNamed(t, st, c, 100, demoAlertTime, "ips").firing {
		t.Fatal("top K missed busy sources")
	}
	alertAttempt(t, st, demoAlertTime.Add(-time.Second), 2, 0)
	if !signalNamed(t, st, c, 100, demoAlertTime, "prefix").firing {
		t.Fatal("shared prefix missed")
	}
	for _, stamp := range []time.Time{demoAlertTime.Add(-time.Hour), demoAlertTime.Add(time.Second)} {
		for i := 0; i < 10; i++ {
			alertAttempt(t, st, stamp, 9, 9)
			alertReport(t, st, stamp, fmt.Sprintf("%d-%d", stamp.Unix(), i))
		}
	}
	if s := signalNamed(t, st, c, 100, demoAlertTime, "ips"); s.count != 4 {
		t.Fatalf("boundary/future included: %+v", s)
	}
	if s := signalNamed(t, st, c, 100, demoAlertTime, "reports"); s.count != 0 {
		t.Fatalf("report boundary/future included: %+v", s)
	}
	c.RefusalWindow = 2 * time.Minute
	for _, at := range []time.Time{demoAlertTime.Add(-2 * time.Minute), demoAlertTime.Add(-time.Minute), demoAlertTime, demoAlertTime.Add(time.Minute)} {
		if err := st.RecordDemoAdmissionRefusal(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	if s := signalNamed(t, st, c, 100, demoAlertTime, "refusals"); s.count != 2 {
		t.Fatalf("refusal window: %+v", s)
	}
	if _, err := st.db.Exec(`INSERT INTO demo_admissions(ip_hash,attempted_at) VALUES(?,?)`, make([]byte, 32), demoAlertTime.UnixNano()); err != nil {
		t.Fatal(err)
	}
	if s := signalNamed(t, st, c, 100, demoAlertTime, "prefix"); s.count != 4 {
		t.Fatalf("legacy NULL prefix counted: %+v", s)
	}
}

type demoAlertMail struct {
	calls    []string
	fail     bool
	err      error
	attempts int
	onSend   func(context.Context)
}

func (m *demoAlertMail) Ready(context.Context) bool { panic("alert called readiness") }
func (m *demoAlertMail) Send(context.Context, string, string, string) error {
	panic("alert used uncached mail")
}
func (m *demoAlertMail) SendReady(ctx context.Context, to, subject, body string) error {
	m.attempts++
	if m.onSend != nil {
		m.onSend(ctx)
	}
	if m.err != nil {
		return m.err
	}
	if m.fail {
		return errors.New("offline")
	}
	m.calls = append(m.calls, to+"\n"+subject+"\n"+body)
	return nil
}
func demoAlertServer(t *testing.T) (*Server, *demoAlertMail, *time.Time) {
	t.Helper()
	st, _ := demoTestStore(t)
	now := demoAlertTime
	mailer := &demoAlertMail{}
	c := demoAlertDefaults(t)
	c.Enabled = true
	c.Digest = false
	s := &Server{store: st, cfg: Config{DemoAlerts: c, Demo: demo.Config{CreateGlobalDay: 1}, SystemOperators: []string{"ops@example.test"}}, consoleMail: mailer, alertClock: func() time.Time { return now }}
	return s, mailer, &now
}

func TestDemoAlertOffAndHostClaim(t *testing.T) {
	// No store at all proves these guards run before any SQL or sender access.
	s := &Server{}
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.cfg.DemoAlerts.Enabled = true
	s.cfg.HostClaim = true
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestDemoAlertDedupeRetryRestartAndRearm(t *testing.T) {
	s, m, now := demoAlertServer(t)
	alertAttempt(t, s.store, *now, 1, 1)
	m.fail = true
	if err := s.demoAlertPass(t.Context()); err == nil {
		t.Fatal("failure hidden")
	}
	seen, _, err := s.store.AlertSeen("demo-abuse", "budget", "ops@example.test")
	if err != nil || seen {
		t.Fatal("failed delivery marked sent")
	}
	m.fail = false
	for i := 0; i < 3; i++ {
		if err := s.demoAlertPass(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.calls) != 1 {
		t.Fatalf("duplicates: %v", m.calls)
	}
	// A replacement server starts with no in-memory firing state.
	other := &Server{store: s.store, cfg: s.cfg, consoleMail: m, alertClock: s.alertClock}
	if err := other.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 1 {
		t.Fatal("restart duplicated mail")
	}
	*now = now.Add(25 * time.Hour)
	if err := other.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	alertAttempt(t, s.store, *now, 1, 1)
	if err := other.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 2 {
		t.Fatal("quiet period did not rearm")
	}
	s.cfg.DemoAlerts.Enabled = false
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 2 {
		t.Fatal("disabled sent mail")
	}
}

func TestDemoAlertReportDigestAndImmediate(t *testing.T) {
	s, m, now := demoAlertServer(t)
	s.cfg.DemoAlerts.Digest = true
	s.cfg.DemoAlerts.ReportsPerHour = 1
	alertReport(t, s.store, now.Add(-time.Second), "a")
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 1 || !strings.Contains(m.calls[0], demoAlertDigestSubject) {
		t.Fatalf("first digest: %v", m.calls)
	}
	alertReport(t, s.store, *now, "b")
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 2 || !strings.Contains(m.calls[1], demoAlertSubject) {
		t.Fatalf("immediate reports: %v", m.calls)
	}
	*now = now.Add(time.Hour)
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 2 {
		t.Fatal("second digest same day")
	}
	*now = time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	m.fail = true
	if err := s.demoAlertPass(t.Context()); err == nil {
		t.Fatal("digest failure hidden")
	}
	m.fail = false
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 3 || !strings.Contains(m.calls[2], "1 abuse reports") {
		t.Fatalf("next digest lost same-second report or repeated prior reports: %v", m.calls)
	}
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 3 {
		t.Fatal("digest repeated")
	}
	alertReport(t, s.store, *now, "c")
	*now = now.Add(24 * time.Hour)
	s.cfg.DemoAlerts.Digest = false
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 3 {
		t.Fatal("disabled digest sent")
	}
	for _, msg := range m.calls {
		if strings.Contains(msg, "private report detail") || strings.Contains(msg, "demo.example.test") {
			t.Fatal("alert leaked report contents")
		}
	}
}

func TestDemoAlertRecipientsAndIndependentRetry(t *testing.T) {
	s, m, now := demoAlertServer(t)
	s.cfg.SystemOperators = []string{" OPS@example.test ", "ops@example.test"}
	if err := s.store.AddMember(OpsAccountID, "owner@example.test", RoleOwner, *now); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SetOperator("fleet@example.test", true); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SetGrantToken("owner@example.test", "owner-grant", *now); err != nil {
		t.Fatal(err)
	}
	fail := true
	grants := 0
	s.sendApp = func(_ context.Context, token, to, subject, body string) (string, error) {
		if token != "owner-grant" || to != "owner@example.test" {
			t.Fatal("wrong recipient grant")
		}
		if fail {
			return "", errors.New("offline")
		}
		grants++
		return "ok", nil
	}
	alertAttempt(t, s.store, *now, 1, 1)
	if err := s.demoAlertPass(t.Context()); err == nil {
		t.Fatal("grant failure hidden")
	}
	fail = false
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 1 || grants != 1 {
		t.Fatalf("per recipient retry failed: mail=%v grants=%d", m.calls, grants)
	}
	if _, err := s.store.db.Exec(`DELETE FROM memberships WHERE account_id=? AND address=?`, OpsAccountID, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	s.cfg.SystemOperators = nil
	if err := s.demoAlertPass(t.Context()); err == nil {
		t.Fatal("no recipients hidden")
	}
}

func TestDemoAlertEmailUsesVerifiedCacheOnly(t *testing.T) {
	ses := &fakeSES{}
	// Nil control-store/provisioner make any attempt to ensure or verify fail.
	m := newSESConsoleMailer("noreply@example.test", nil, nil, nil, testMailDeployment(), ses)
	if err := m.SendReady(t.Context(), "ops@example.test", "subject", "body"); !errors.Is(err, ErrConsoleMailNotReady) {
		t.Fatalf("cold: %v", err)
	}
	if len(ses.sent) != 0 {
		t.Fatal("cold sender sent")
	}
	m.verified = true
	m.configSet = "verified-config"
	if err := m.SendReady(t.Context(), "ops@example.test", "subject", "body"); err != nil {
		t.Fatal(err)
	}
	if len(ses.sent) != 1 {
		t.Fatal("verified sender did not send")
	}
	// An already verified persisted record is learned by the existing startup
	// ensure; no separate read is made on the alert path after a restart.
	st := release.NewDirStore(t.TempDir())
	prov := mail.NewMemProvisioner("1")
	prov.StatusOnEnsure = verifiedStatus
	warm := newSESConsoleMailer("noreply@example.test", st, prov, dnsrec.NewMemWriter(), testMailDeployment(), ses)
	if err := warm.Send(t.Context(), "ops@example.test", "subject", "body"); err != nil {
		t.Fatal(err)
	}
	restart := newSESConsoleMailer("noreply@example.test", st, prov, dnsrec.NewMemWriter(), testMailDeployment(), ses)
	if err := restart.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	restart.store = nil
	restart.prov = nil
	if err := restart.SendReady(t.Context(), "ops@example.test", "subject", "body"); err != nil {
		t.Fatal(err)
	}
}

func TestDemoAlertEngineRunsWithoutBucket(t *testing.T) {
	s, m, now := demoAlertServer(t)
	s.jobs = newJobRegistry(s.alertClock)
	alertAttempt(t, s.store, *now, 1, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.onSend = func(sendCtx context.Context) {
		status, ok := jobStatusOf(s, "StartAlertEngine")
		if !ok || status.Runs != 1 || status.State != JobOK {
			t.Errorf("demo delivery ran before fleet pass finished: %+v", status)
		}
		if _, ok := sendCtx.Deadline(); !ok {
			t.Error("unbounded demo send")
		}
		cancel()
	}
	s.StartAlertEngine(ctx)
	if len(m.calls) != 1 {
		t.Fatal("bucket-free loop did not send")
	}
	status, _ := jobStatusOf(s, "StartAlertEngine")
	if status.State != JobOK {
		t.Fatal("demo delivery changed fleet job status")
	}
}

func TestDemoAlertPassStopsOnTransportTimeout(t *testing.T) {
	for _, timeout := range []error{context.DeadlineExceeded, os.ErrDeadlineExceeded} {
		t.Run(timeout.Error(), func(t *testing.T) {
			s, m, now := demoAlertServer(t)
			s.cfg.SystemOperators = append(s.cfg.SystemOperators, "second@example.test")
			s.cfg.DemoAlerts.IPCount = 1
			s.cfg.DemoAlerts.PrefixCount = 1
			s.cfg.DemoAlerts.Digest = true
			alertAttempt(t, s.store, *now, 1, 1)
			alertReport(t, s.store, now.Add(-time.Second), "report")
			m.err = timeout
			if err := s.demoAlertPass(t.Context()); !errors.Is(err, timeout) {
				t.Fatalf("timeout lost: %v", err)
			}
			if m.attempts != 1 {
				t.Fatalf("continued sending after timeout: %d", m.attempts)
			}
		})
	}
}

func TestDemoAlertStateExcludedFromFleetCutover(t *testing.T) {
	st, _ := demoTestStore(t)
	for _, box := range []string{demoAlertSeenBox, "real-box"} {
		if err := st.SetAlertSeen(box, "budget", "ops@example.test", true); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := st.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	seen, err := alertSeenFiring(tx)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || len(seen[[2]string{"real-box", "budget"}]) != 1 {
		t.Fatalf("demo notice leaked into fleet migration: %v", seen)
	}
}

func TestDemoAlertDigestIncludesLateCommittedReports(t *testing.T) {
	s, m, now := demoAlertServer(t)
	s.cfg.DemoAlerts.Digest = true
	alertReport(t, s.store, now.Add(-time.Minute), "first")
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The HTTP handler captures created_at before reading the request body.
	// This request began before the digest, but committed after it was sent.
	alertReport(t, s.store, now.Add(-2*time.Second), "slow-request")
	*now = now.Add(24 * time.Hour)
	if err := s.demoAlertPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 2 || !strings.Contains(m.calls[1], "1 abuse reports") {
		t.Fatalf("late-committed report omitted: %v", m.calls)
	}
}

func TestDemoAlertEmailDiscardsRejectedCachedIdentity(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	prov := mail.NewMemProvisioner("1")
	prov.StatusOnEnsure = verifiedStatus
	ses := &fakeSES{}
	dep := testMailDeployment()
	original := newSESConsoleMailer("noreply@example.test", st, prov, dnsrec.NewMemWriter(), dep, ses)
	if err := original.Send(t.Context(), "ops@example.test", "subject", "body"); err != nil {
		t.Fatal(err)
	}
	restarted := newSESConsoleMailer("noreply@example.test", st, prov, dnsrec.NewMemWriter(), dep, ses)
	if err := restarted.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	prov.SetIdentityStatus(dep.Region, "example.test", mail.Status{DKIM: "PENDING", MailFrom: "PENDING", Sending: "PENDING"})
	if restarted.Ready(t.Context()) {
		t.Fatal("pending identity accepted")
	}
	if err := restarted.SendReady(t.Context(), "ops@example.test", "subject", "body"); !errors.Is(err, ErrConsoleMailNotReady) {
		t.Fatalf("known rejected identity still used: %v", err)
	}
}
