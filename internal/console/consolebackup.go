package console

import (
	"time"

	"github.com/carlosframework/platform/internal/consolebackup"
)

// The console's own database copy (internal/consolebackup) as operators see
// it: an alert when it stops, and a line on the backups page. A console that
// keeps no copy (Config.DatabaseBackup nil) has neither.

const consoleBackupRule = "console_backup"

// consoleBackupSignal fires consoleBackupRule while the copy needs a person.
func (s *Server) consoleBackupSignal(sig *alertSignals, now time.Time) {
	const subject = "console"
	if s.cfg.DatabaseBackup == nil {
		sig.cover(consoleBackupRule, nil)
		return
	}
	st := s.cfg.DatabaseBackup()
	if !st.Overdue(now) && st.LastGood.IsZero() {
		// Just started and not proven yet: an incident from before the
		// restart stands until a copy is.
		sig.cover(consoleBackupRule, map[string]bool{subject: true})
		return
	}
	sig.add(alertSignal{Key: alertKey{alertScopeFleet, consoleBackupRule, subject}, Level: alertRuleLevel(consoleBackupRule),
		Firing: st.Overdue(now), At: now})
	sig.cover(consoleBackupRule, nil)
}

// fleetBackupsConsole is the copy in the backups view. LastCopied is when
// every change so far was last known to be in the bucket, nil when that has
// not happened since the console started.
type fleetBackupsConsole struct {
	State      consolebackup.State `json:"state"`
	Overdue    bool                `json:"overdue"`
	LastCopied *time.Time          `json:"last_copied,omitempty"`
	Problem    string              `json:"problem,omitempty"`
	now        time.Time
}

func (s *Server) consoleBackupView(now time.Time) *fleetBackupsConsole {
	if s.cfg.DatabaseBackup == nil {
		return nil
	}
	st := s.cfg.DatabaseBackup()
	v := &fleetBackupsConsole{State: st.State, Overdue: st.Overdue(now), Problem: st.Problem, now: now}
	if !st.LastGood.IsZero() {
		at := st.LastGood.UTC()
		v.LastCopied = &at
	}
	return v
}

// fleetBackupsPageConsole is the page's line for it.
type fleetBackupsPageConsole struct {
	Label, State, Tone, Problem string
	Last, At                    string // the last copy's age, and its time
}

func fleetBackupsConsoleRow(v *fleetBackupsConsole) fleetBackupsPageConsole {
	row := fleetBackupsPageConsole{Label: fbCopy.ConsoleLabel}
	if v == nil {
		row.State = fbCopy.ConsoleOff
		return row
	}
	row.Problem = v.Problem
	if v.LastCopied != nil {
		row.Last, row.At = fleetBackupsAge(*v.LastCopied, v.now), v.LastCopied.Format(time.RFC3339)
	}
	switch {
	case v.Overdue:
		row.State, row.Tone = fbCopy.ConsoleStopped, "negative"
	case v.State == consolebackup.Copying:
		row.State, row.Tone = fbCopy.ConsoleCopied, "positive"
	case v.LastCopied != nil:
		row.State, row.Tone = fbCopy.ConsoleBehind, "warning"
	default:
		row.State = fbCopy.ConsoleStarting
	}
	return row
}
