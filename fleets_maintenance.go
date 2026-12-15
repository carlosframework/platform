package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
)

// `carlos fleets maintenance start|end` (#1900): take one box of a
// bring-your-own fleet out of service and put the same box back. The
// console does the work (internal/console/fleetmaintenance.go); start
// follows `carlos fleets show` until the box is empty.

// Copy approved by Paul in the copy review of #1900 (ids fm.*, record
// docs/superpowers/plans/2026-12-12-fleet-maintenance-copy.json).
const (
	fleetsMaintenanceUsage      = "usage: carlos fleets maintenance <start|end> [flags] <fleet> <label>"
	fleetsMaintenanceStartUsage = "usage: carlos fleets maintenance start [--account <sqid|name>] [--account-id <sqid>] [--console <origin>] <fleet> <label>"
	fleetsMaintenanceEndUsage   = "usage: carlos fleets maintenance end [--account <sqid|name>] [--account-id <sqid>] [--console <origin>] <fleet> <label>"

	msgMaintenanceStarted     = "%s/%s is in maintenance. its instances are moving to the fleet's other boxes and its copies are stopping one at a time"
	msgMaintenanceAlready     = "%s/%s is already in maintenance. following it"
	msgMaintenanceProgress    = "%s: %d instances to move, %d copies to stop"
	msgMaintenanceWaiting     = "  waiting for the other copies of %s to serve before stopping the copy here"
	msgMaintenanceEmpty       = "%s/%s is empty. you can stop, resize or reboot its machine now"
	msgMaintenanceNext        = "  once its machine reports again, put it back with carlos fleets maintenance end %s %s"
	msgMaintenanceInterrupted = "stopped following. %s/%s stays in maintenance. watch it with carlos fleets show %s"
	msgMaintenanceEnded       = "%s/%s is back in service. its instances are moving back and its copies are starting"
	msgMaintenanceEndPending  = "  the console finishes the rest within 5 minutes. carlos fleets show %s shows when it is done"

	msgMaintenanceStateEmptying = "maintenance: %d instances and %d copies left"
	msgMaintenanceStateEmpty    = "maintenance: empty"
	msgMaintenanceStateEnding   = "maintenance: ending, %d instances and %d copies to put back"
	msgMaintenanceStateUnknown  = "maintenance"
	msgMaintenanceLsStatus      = "maintenance"
)

// apiFleetMaintenance is the console's maintenanceProgress for a box.
type apiFleetMaintenance struct {
	State     string   `json:"state"`
	Instances int      `json:"instances"`
	Copies    int      `json:"copies"`
	Waiting   []string `json:"waiting,omitempty"`
	Since     string   `json:"since"`
}

// maintenanceState is the STATE cell of `carlos fleets show` for a box in
// maintenance.
func maintenanceState(m apiFleetMaintenance) string {
	switch m.State {
	case "emptying":
		return fmt.Sprintf(msgMaintenanceStateEmptying, m.Instances, m.Copies)
	case "empty":
		return msgMaintenanceStateEmpty
	case "ending":
		return fmt.Sprintf(msgMaintenanceStateEnding, m.Instances, m.Copies)
	default:
		return msgMaintenanceStateUnknown
	}
}

// fleetsMaintenanceCommand is `carlos fleets maintenance`: start and end.
func fleetsMaintenanceCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "maintenance",
		Audience: cust,
		Children: []*clireg.Node{
			rawErr("start", cust, runFleetsMaintenanceStart),
			rawErr("end", cust, runFleetsMaintenanceEnd),
		},
		FallbackErr: func(args, consumed []string) error {
			return &exitError{code: 1, err: errors.New(fleetsMaintenanceUsage)}
		},
	}
}

// fleetMaintenanceFollowEvery is how often start reads the fleet while it
// follows the box. A test shortens it.
var fleetMaintenanceFollowEvery = 5 * time.Second

// maintenanceArgs parses a maintenance verb's flags and its fleet and
// label.
func maintenanceArgs(name, usage string, args []string) (fleet, label string, acct apiAcct, sess *apiSession, err error) {
	fs := flag.NewFlagSet("fleets maintenance "+name, flag.ContinueOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid only. supersedes --account")
	consoleFlag := consoleOption(fs, "console to use (default: the only logged-in one)")
	accept := acceptUnsavedFlag(fs)
	fs.Usage = flagUsage(fs, usage)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", "", apiAcct{}, nil, exitCode(0)
		}
		return "", "", apiAcct{}, nil, exitCode(2)
	}
	if fs.NArg() != 2 {
		return "", "", apiAcct{}, nil, &exitError{code: 1, err: errors.New(usage)}
	}
	fleet, label = strings.TrimSpace(fs.Arg(0)), strings.TrimSpace(fs.Arg(1))
	if err := validFleetName(fleet); err != nil {
		return "", "", apiAcct{}, nil, &exitError{code: 1, err: fmt.Errorf("fleets maintenance %s: %v", name, err)}
	}
	if err := validBoxLabel(label); err != nil {
		return "", "", apiAcct{}, nil, &exitError{code: 1, err: fmt.Errorf("fleets maintenance %s: %v", name, err)}
	}
	if acct, err = apiAccountErr(acctRaw, acctIDRaw); err != nil {
		return "", "", apiAcct{}, nil, &exitError{code: 1, err: err}
	}
	if sess, err = fleetsSession(*consoleFlag); err != nil {
		return "", "", apiAcct{}, nil, &exitError{code: 1, err: err}
	}
	sess.acceptUnsaved = *accept
	printUsing(stdout, sess)
	if acct.Seg == "" {
		if acct, err = sess.defaultAccount(context.Background()); err != nil {
			return "", "", apiAcct{}, nil, &exitError{code: 1, err: err}
		}
	}
	return fleet, label, acct, sess, nil
}

func runFleetsMaintenanceStart(args []string) error {
	fleet, label, acct, sess, err := maintenanceArgs("start", fleetsMaintenanceStartUsage, args)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	already, err := sess.startFleetMaintenance(ctx, acct, fleet, label)
	if err != nil {
		return &exitError{code: 1, err: fmt.Errorf("fleets maintenance start: %v", err)}
	}
	if already {
		fmt.Fprintf(stdout, msgMaintenanceAlready+"\n", fleet, label)
	} else {
		fmt.Fprintf(stdout, msgMaintenanceStarted+"\n", fleet, label)
	}
	if err := sess.followFleetMaintenance(ctx, acct, fleet, label, stdout); err != nil {
		return &exitError{code: 1, err: fmt.Errorf("fleets maintenance start: %v", err)}
	}
	return nil
}

func runFleetsMaintenanceEnd(args []string) error {
	fleet, label, acct, sess, err := maintenanceArgs("end", fleetsMaintenanceEndUsage, args)
	if err != nil {
		return err
	}
	pending, err := sess.endFleetMaintenance(context.Background(), acct, fleet, label)
	if err != nil {
		return &exitError{code: 1, err: fmt.Errorf("fleets maintenance end: %v", err)}
	}
	fmt.Fprintf(stdout, msgMaintenanceEnded+"\n", fleet, label)
	if pending {
		fmt.Fprintf(stdout, msgMaintenanceEndPending+"\n", fleet)
	}
	return nil
}

func (s *apiSession) startFleetMaintenance(ctx context.Context, a apiAcct, fleet, label string) (already bool, err error) {
	var out struct {
		Already bool `json:"already"`
	}
	err = s.fleetMaintenanceCall(ctx, a, fleet, label, "start", &out)
	return out.Already, err
}

func (s *apiSession) endFleetMaintenance(ctx context.Context, a apiAcct, fleet, label string) (pending bool, err error) {
	var out struct {
		Pending bool `json:"pending"`
	}
	err = s.fleetMaintenanceCall(ctx, a, fleet, label, "end", &out)
	return out.Pending, err
}

func (s *apiSession) fleetMaintenanceCall(ctx context.Context, a apiAcct, fleet, label, verb string, out any) error {
	status, body, err := s.postAsking(ctx,
		fleetPath(a, "/"+url.PathEscape(fleet)+"/boxes/"+url.PathEscape(label)+"/maintenance/"+verb), struct{}{}, askMove)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("unreadable response: %w", err)
	}
	return nil
}

// followFleetMaintenance prints what is left on the box each time it
// changes, until the box is empty or no longer in maintenance. Ctrl-C (ctx)
// stops only the following.
func (s *apiSession) followFleetMaintenance(ctx context.Context, a apiAcct, fleet, label string, w io.Writer) error {
	var last *apiFleetMaintenance
	for {
		out, err := s.showFleet(ctx, a, fleet)
		if ctx.Err() != nil {
			fmt.Fprintf(w, msgMaintenanceInterrupted+"\n", fleet, label, fleet)
			return nil
		}
		if err != nil {
			return err
		}
		var m *apiFleetMaintenance
		for _, b := range out.Boxes {
			if b.Label == label {
				m = b.Maintenance
			}
		}
		if m == nil {
			return nil // ended, or detached, while followed
		}
		if m.State == "empty" {
			fmt.Fprintf(w, msgMaintenanceEmpty+"\n", fleet, label)
			fmt.Fprintf(w, msgMaintenanceNext+"\n", fleet, label)
			return nil
		}
		if m.State == "emptying" && (last == nil || last.Instances != m.Instances || last.Copies != m.Copies || !slices.Equal(last.Waiting, m.Waiting)) {
			fmt.Fprintf(w, msgMaintenanceProgress+"\n", label, m.Instances, m.Copies)
			for _, app := range m.Waiting {
				fmt.Fprintf(w, msgMaintenanceWaiting+"\n", app)
			}
			last = m
		}
		t := time.NewTimer(fleetMaintenanceFollowEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			fmt.Fprintf(w, msgMaintenanceInterrupted+"\n", fleet, label, fleet)
			return nil
		case <-t.C:
		}
	}
}
