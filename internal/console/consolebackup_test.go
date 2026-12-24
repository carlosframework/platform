package console

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/consolebackup"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/release"
)

func TestConsoleBackupRuleRegistered(t *testing.T) {
	if !alertConsoleRules[consoleBackupRule] || alertRuleLevel(consoleBackupRule) != alerting.LevelIncident {
		t.Fatalf("console %v level %q", alertConsoleRules[consoleBackupRule], alertRuleLevel(consoleBackupRule))
	}
	for _, key := range []string{"title", "what", "what.none", "how_long", "what_to_do"} {
		if alertCopy["rule.console_backup."+key] == "" {
			t.Errorf("no rule.console_backup.%s", key)
		}
	}
	if alertPageCopy["rules.when.console_backup"] == "" {
		t.Error("no rules.when.console_backup")
	}
}

// The copy stops: one incident, once, and it clears when copying resumes.
func TestConsoleBackupAlert(t *testing.T) {
	st := consolebackup.Status{State: consolebackup.Copying, Started: alertT0, LastGood: alertT0}
	ef := newEngineFixture(t, func(c *Config) { c.DatabaseBackup = func() consolebackup.Status { return st } })
	ef.operator(t, opA)
	ef.passesTo(t, 0, 20*time.Minute)
	if got := ef.mailsTo(opA); len(got) != 0 {
		t.Fatalf("mailed inside the 20 minutes: %v", got)
	}
	st.State = consolebackup.Failing
	ef.passesTo(t, 21*time.Minute, 27*time.Minute)
	got := ef.mailsTo(opA)
	if len(got) != 1 || !strings.Contains(got[0], "The console has stopped copying") {
		t.Fatalf("got %v, want one alert", got)
	}
	const open = `SELECT COUNT(*) FROM alert_incidents WHERE rule = 'console_backup' AND closed_at IS NULL`
	st.State, st.LastGood = consolebackup.Copying, alertT0.Add(28*time.Minute)
	ef.passesTo(t, 28*time.Minute, 40*time.Minute)
	if n := ef.count(t, open); n != 0 {
		t.Errorf("%d incidents still open after copying resumed", n)
	}
	// Refused needs a person at once.
	st.State = consolebackup.Refused
	ef.passesTo(t, 41*time.Minute, 41*time.Minute)
	if n := ef.count(t, open); n != 1 {
		t.Errorf("%d open incidents while refused, want 1", n)
	}
	// A restart knows nothing yet. It neither clears the incident nor opens
	// another.
	st = consolebackup.Status{State: consolebackup.Starting, Started: alertT0.Add(41 * time.Minute)}
	ef.passesTo(t, 42*time.Minute, 52*time.Minute)
	if n := ef.count(t, open); n != 1 {
		t.Errorf("%d open incidents just after a restart, want the 1 from before", n)
	}
	// Switched off: nothing is left open.
	ef.srv.cfg.DatabaseBackup = nil
	ef.passesTo(t, 53*time.Minute, 63*time.Minute)
	if n := ef.count(t, open); n != 0 {
		t.Errorf("%d incidents still open with the copy switched off", n)
	}
}

func TestFleetBackupsConsoleRow(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	good := now.Add(-3 * time.Hour)
	for _, tc := range []struct {
		name        string
		st          *consolebackup.Status
		state, tone string
		last        string
	}{
		{"off", nil, fbCopy.ConsoleOff, "", ""},
		{"starting", &consolebackup.Status{State: consolebackup.Starting, Started: now}, fbCopy.ConsoleStarting, "", ""},
		{"copying", &consolebackup.Status{State: consolebackup.Copying, Started: good, LastGood: now}, fbCopy.ConsoleCopied, "positive", "within the hour"},
		{"behind", &consolebackup.Status{State: consolebackup.Failing, Started: good, LastGood: now.Add(-5 * time.Minute), Problem: "no route"}, fbCopy.ConsoleBehind, "warning", "within the hour"},
		{"stopped", &consolebackup.Status{State: consolebackup.Failing, Started: good, LastGood: good, Problem: "no route"}, fbCopy.ConsoleStopped, "negative", "3 hours ago"},
		{"refused", &consolebackup.Status{State: consolebackup.Refused, Started: now, Problem: "another's"}, fbCopy.ConsoleStopped, "negative", ""},
	} {
		fx.srv.cfg.DatabaseBackup = nil
		if tc.st != nil {
			fx.srv.cfg.DatabaseBackup = func() consolebackup.Status { return *tc.st }
		}
		row := fleetBackupsConsoleRow(fx.srv.consoleBackupView(now))
		if row.State != tc.state || row.Tone != tc.tone || row.Last != tc.last {
			t.Errorf("%s: %+v", tc.name, row)
		}
		if tc.st != nil && row.Problem != tc.st.Problem {
			t.Errorf("%s: problem %q", tc.name, row.Problem)
		}
	}
	// And on the page.
	c := signInOperator(t, fx)
	if _, _, body := get(t, c, fx.ts.URL+"/fleet/backups"); !strings.Contains(body, fbCopy.ConsoleLabel) || !strings.Contains(body, "another&#39;s") {
		t.Errorf("the page lacks the console's copy:\n%s", fbMainOf(t, body))
	}
	raw, err := json.Marshal(fleetBackupsView{Console: fx.srv.consoleBackupView(now)})
	if err != nil || !strings.Contains(string(raw), `"console_database":{"state":"refused","overdue":true,"problem":"another's"}`) {
		t.Errorf("JSON %s, %v", raw, err)
	}
}

// With the bucket out of reach the page has only its banner, and the console's
// own copy: that is when it matters most.
func TestFleetBackupsConsoleRowWhenTheRestFails(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.Releases = nil
	fx.srv.cfg.DatabaseBackup = func() consolebackup.Status {
		return consolebackup.Status{State: consolebackup.Failing, Started: time.Now(), Problem: "no route"}
	}
	c := signInOperator(t, fx)
	st, _, body := get(t, c, fx.ts.URL+"/fleet/backups")
	main := fbMainOf(t, body)
	if st != http.StatusBadGateway || !strings.Contains(main, fbBannerFailed) ||
		!strings.Contains(main, fbCopy.ConsoleLabel) || !strings.Contains(main, "no route") {
		t.Errorf("status %d, page:\n%s", st, main)
	}
}

// A console with host claims checks every table at its start. The copy's own
// tables must not stop it.
func TestClaimCensusAcceptsACopiedDatabase(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	t.Setenv("AWS_REGION", "eu-west-1")
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := OpenGated(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := release.NewS3Store(t.Context(), fx.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	r := consolebackup.New(consolebackup.Config{DB: path, Bucket: fx.Bucket, Store: st, Logf: t.Logf})
	r.Start()
	for end := time.Now().Add(20 * time.Second); r.Status().LastGood.IsZero(); <-time.After(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never copied: %+v", r.Status())
		}
	}
	if err := r.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = OpenGated(path); err != nil {
		t.Fatalf("reopen a copied database: %v", err)
	}
	s.Close()
	restored := filepath.Join(t.TempDir(), "restored.db")
	if err := consolebackup.Restore(t.Context(), consolebackup.Config{DB: restored, Bucket: fx.Bucket, Store: st}, consolebackup.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if s, err = OpenGated(restored); err != nil {
		t.Fatalf("open the restored copy: %v", err)
	}
	s.Close()
}

// A table that only has the name of one of the copy's own is checked like any
// other: with an app in it, it is no such table.
func TestClaimCensusChecksTheCopysTables(t *testing.T) {
	for _, name := range []string{"_litestream_seq", "_litestream_lock", consolebackup.MarkTable} {
		path := filepath.Join(t.TempDir(), "console.db")
		s, err := OpenGated(path)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE " + name + " (id INTEGER, app TEXT)"); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if s, err := OpenGated(path); !errors.Is(err, ErrClaimSQLCensus) {
			if err == nil {
				s.Close()
			}
			t.Errorf("%s with an app column: %v", name, err)
		}
	}
}
