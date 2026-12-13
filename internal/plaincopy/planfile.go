package plaincopy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/boxself"
)

// PlanFile is the agent's answer to whether each account's plan gives daily
// copies (spec §4.3), for the drill, which is another process and asks the
// bucket nothing. The agent's plans pass writes it and PlanAllows reads it.
// Every time in it is that of a read that succeeded, so an answer the agent
// can no longer check goes stale instead of standing.
type PlanFile struct {
	V int `json:"v"`
	// State is PlanOn when plans are on for this deployment, PlanOff when
	// the marker says off or there is none.
	State string `json:"state"`
	// StateAt is the last successful read of the marker.
	StateAt time.Time `json:"state_at"`
	// Accounts are the accounts this box serves whose limits have been
	// read since plans were on, by sqid.
	Accounts map[string]PlanAccount `json:"accounts"`
}

// PlanAccount is one account's plan as last read.
type PlanAccount struct {
	// HistoryDays is the plan's history_days limit, 0 for an account with
	// no limits record.
	HistoryDays int `json:"history_days"`
	// ReadAt is the last successful read of the account's limits.
	ReadAt time.Time `json:"read_at"`
}

// The plan file's states.
const (
	PlanOn  = "on"
	PlanOff = "off"
)

const (
	planVersion = 1
	// planMax bounds the file: about 90 bytes an account.
	planMax = 1 << 20
	// planFresh is how old a read may be and still decide a copy.
	planFresh = time.Hour
	// minHistoryDays is the history a plan must give for daily copies,
	// which are kept 7 days.
	minHistoryDays = 7
)

// PlanPath is the plan file under the box's data directory.
func PlanPath(dataDir string) string {
	return filepath.Join(dataDir, "monitor", "plan-copies.json")
}

// WritePlanFile replaces the plan file with f, as version 1 whatever f.V
// says. It refuses an f with another state or no StateAt.
func WritePlanFile(dataDir string, f PlanFile) error {
	if (f.State != PlanOn && f.State != PlanOff) || f.StateAt.IsZero() {
		return fmt.Errorf("plaincopy: a plan file with state %q read at %s", f.State, f.StateAt)
	}
	f.V = planVersion
	if f.Accounts == nil {
		f.Accounts = map[string]PlanAccount{}
	}
	body, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return boxself.WriteFile(PlanPath(dataDir), body, planMax)
}

// RemovePlanFile removes the plan file, if there is one: a box whose plan
// limits are switched off has no producer for it.
func RemovePlanFile(dataDir string) error {
	if err := boxself.RemoveFile(PlanPath(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// PlanAllows is OK when the plan file says the account with this sqid gets
// daily copies at now: plans are off, or its plan keeps at least 7 days of
// history. Anything else is Plan, a file that is missing, unreadable or
// incomplete and a read more than an hour old or in the future included.
//
// limitsOn is this box's switch, plans.LimitsSwitchOn of the caller's own
// environment. With it off no agent keeps the file true, so the answer is
// Plan without opening it: the agent removes the file too, but not when it
// runs as root, nor while it still waits for its group reference.
func PlanAllows(limitsOn bool, dataDir, sqid string, now time.Time) Reason {
	if !limitsOn {
		return Plan
	}
	body, err := boxself.ReadFile(PlanPath(dataDir), planMax)
	if err != nil {
		return Plan
	}
	var f PlanFile
	if err := json.Unmarshal(body, &f); err != nil || f.V != planVersion || f.Accounts == nil || !planReadFresh(f.StateAt, now) {
		return Plan
	}
	switch f.State {
	case PlanOff:
		return OK
	case PlanOn:
		if a, ok := f.Accounts[sqid]; ok && a.HistoryDays >= minHistoryDays && planReadFresh(a.ReadAt, now) {
			return OK
		}
	}
	return Plan
}

// planReadFresh is whether a read at at still decides a copy at now. The
// comparison is of times, not of their difference, which saturates.
func planReadFresh(at, now time.Time) bool {
	return !at.IsZero() && !at.After(now) && !at.Before(now.Add(-planFresh))
}
