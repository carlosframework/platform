package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/domains"
)

// A domains pass that can't do all of its work (domains.Stopped) leaves the rest
// to the next one. That's harmless once. When it happens on every pass, that
// work is never done, and only the journal says so. domainsStops counts such
// passes in a row and pages an operator.
const (
	domainsStopsPageAt    = 3 // about 15 minutes of passes
	domainsStopsPageEvery = 24 * time.Hour
	domainsStopsPageLimit = 20 * time.Second
	domainsStopsMax       = 4 << 10
	domainsStopsMost      = 1_000_000 // nine years of passes: a higher count is damage
)

// copy: approved
const (
	domainsStopsSubjectText = "CARLOS: the domains pass on %s can't finish its work"
	domainsStopsBodyText    = "The pass that adds and removes platform addresses couldn't finish on %s, %d times in a row. " +
		"The last time, the problem was at %s: %s. Until that's put right, new apps may get no platform address, " +
		"and apps in the trash may stay up. The agent's log has a line for each time, starting \"domains:\". " +
		"This message comes once a day until a pass finishes."
)

// domainsStopsState is what the count needs to outlive the process.
type domainsStopsState struct {
	InARow int       `json:"in_a_row"`
	Paged  time.Time `json:"paged,omitzero"` // the last page that was sent
}

type domainsStops struct {
	path, box string // no path for a root-run agent: root reads nothing carlos can write
	now       func() time.Time
	page      func(ctx context.Context, level, subject, body string) error
	state     domainsStopsState
	due       bool // a page is wanted, and none has been sent since
	unreset   bool // a pass finished, and that isn't saved: Paged is from before it
}

// domainsStopsPath is in capitals because no hostname is: a claim refuses a
// shared file with its hostname anywhere in the path (hostbox's empty census).
func domainsStopsPath(dataDir string) string {
	return filepath.Join(dataDir, "monitor", "DOMAINS_PASS.json")
}

// newDomainsStops reads the count the last process left. The passes start again
// with every restart, so a count kept in memory alone might never get there. A
// file that's there and can't be read, or can't be right, counts as one stop
// short of a page.
func newDomainsStops(dataDir, box string) *domainsStops {
	d := &domainsStops{box: box, now: time.Now, page: alerting.PageDeliveredBounded}
	if !drillRecordsArmed(agentEuid()) {
		return d
	}
	d.path = domainsStopsPath(dataDir)
	body, err := boxself.ReadFile(d.path, domainsStopsMax)
	if err == nil {
		err = json.Unmarshal(body, &d.state)
	}
	if n := d.state.InARow; err == nil && (n < 0 || n > domainsStopsMost) {
		err = fmt.Errorf("%d in a row can't be right", n)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("agent: domains pass: its count of early stops: %v", err)
		d.state = domainsStopsState{InARow: domainsStopsPageAt - 1}
	}
	return d
}

// counted is pass with its result counted. What it returns is for the
// housekeeper to log: a stop is counted and already logged. Whatever happens
// here, the next pass runs.
func (d *domainsStops) counted(pass func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		err := pass(ctx)
		var stop *domains.Stopped
		stopped := errors.As(err, &stop)
		switch {
		case err != nil && !stopped:
			return err // it couldn't list something: neither a stop nor a pass that finished
		case ctx.Err() != nil:
			// This box is shutting down, or lost the housekeeper lease. Some
			// steps log a failed read and go on, so not even nil says much.
		case stopped:
			d.stopped(ctx, stop)
		case d.state.InARow > 0 || d.due || d.unreset:
			d.state.InARow, d.due, d.unreset = 0, false, true
			d.save()
		}
		return nil
	}
}

func (d *domainsStops) stopped(ctx context.Context, stop *domains.Stopped) {
	d.state.InARow = min(d.state.InARow+1, domainsStopsMost)
	// A count that can't be saved might never get to three. So it doesn't wait.
	if saved := d.save(); d.state.InARow >= domainsStopsPageAt || !saved {
		d.due = true
	}
	now := d.now()
	if since := now.Sub(d.state.Paged); !d.due || since >= 0 && since < domainsStopsPageEvery {
		d.due = false // the next stop decides again: only a page that failed is owed
		return
	}
	pctx, cancel := context.WithTimeout(ctx, domainsStopsPageLimit)
	defer cancel()
	err := d.page(pctx, alerting.LevelWarning, fmt.Sprintf(domainsStopsSubjectText, d.box),
		fmt.Sprintf(domainsStopsBodyText, d.box, d.state.InARow, stop.At, stop.Why))
	if err != nil && !errors.Is(err, alerting.ErrNoSink) { // which alerting has logged, once
		log.Printf("agent: domains pass: page: %v", err)
	}
	if err != nil && !errors.Is(err, alerting.ErrPartlyDelivered) {
		return // nobody has it; the next stop tries again
	}
	d.state.Paged, d.due, d.unreset = now, false, false
	d.save()
}

// save writes the count down. After a pass that finished, that's without the
// last page, which was about a problem that's over. Until a save like that
// lands the day still counts, since a stop that can't be saved pages at once.
func (d *domainsStops) save() bool {
	if d.path == "" {
		return false
	}
	state := d.state
	if d.unreset {
		state.Paged = time.Time{}
	}
	body, err := json.Marshal(state)
	if err == nil {
		err = boxself.WriteFile(d.path, body, domainsStopsMax)
	}
	if err != nil {
		log.Printf("agent: domains pass: saving its count of early stops: %v", err)
		return false
	}
	d.state, d.unreset = state, false
	return true
}
