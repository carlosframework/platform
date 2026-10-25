package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

// carlos system lifetimes cutover (self-serve moves plan 1, Task 0): switch a
// claims-off console onto instance lifetimes, once. The console writes its
// cutover marker, stops taking legacy work, waits for the work it already
// took, and turns lifetimes on a minute after the last of it. Operators only.
// Run it after the old console process has stopped and the new one started.

const lifetimesCutoverDoor = "/api/cli/system/lifetimes/cutover"

// lifetimesCutoverPoll is how often the command asks again while the console
// is still switching. A variable so a test need not wait.
var lifetimesCutoverPoll = 5 * time.Second

// lifetimesCutoverRetries and lifetimesCutoverRetryFor bound how long the
// command keeps asking through failed polls: the door is idempotent, so a
// failed poll is asked again, until this many in a row or this long.
const (
	lifetimesCutoverRetries  = 5
	lifetimesCutoverRetryFor = 60 * time.Second
)

// lifetimesCutoverStatus is what the door answers.
type lifetimesCutoverStatus struct {
	State   string    `json:"state"`
	At      time.Time `json:"at"`
	Pending int       `json:"pending"`
}

// SystemLifetimesCutover asks the console to switch lifetimes on (or, once it
// has been asked, how far it has got). The door is idempotent.
func (s *apiSession) SystemLifetimesCutover(ctx context.Context) (lifetimesCutoverStatus, error) {
	return systemLifetimesCutover(ctx, s.postJSON)
}

func systemLifetimesCutover(ctx context.Context, post rolePost) (lifetimesCutoverStatus, error) {
	st, _, err := pollLifetimesCutover(ctx, post)
	return st, err
}

// pollLifetimesCutover is one door call. retry says whether a failure is
// worth asking again: no answer, or a 5xx. A refusal (404, 409) is final.
func pollLifetimesCutover(ctx context.Context, post rolePost) (st lifetimesCutoverStatus, retry bool, err error) {
	status, body, err := post(ctx, lifetimesCutoverDoor, map[string]string{})
	if err != nil {
		return lifetimesCutoverStatus{}, true, err
	}
	if status != http.StatusOK {
		return lifetimesCutoverStatus{}, status >= http.StatusInternalServerError, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &st); err != nil {
		return lifetimesCutoverStatus{}, true, fmt.Errorf("unreadable response: %w", err)
	}
	return st, false, nil
}

// lifetimesCutoverLine is the line the command prints for a status.
func lifetimesCutoverLine(st lifetimesCutoverStatus) string {
	if st.State == "on" {
		return fmt.Sprintf("instance lifetimes: on since %s", st.At.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("instance lifetimes: switching on; %d unit(s) of earlier work still finishing", st.Pending)
}

// waitLifetimesCutover calls the door, prints its line, and with wait asks
// again every lifetimesCutoverPoll until lifetimes are on, printing each line
// that differs from the last. A poll that got no answer or a 5xx is asked
// again (a refusal is final), up to
// lifetimesCutoverRetries in a row or lifetimesCutoverRetryFor of polling
// time, then the last error is returned. Polling time is counted in polls,
// not the wall clock, so a test's sleep need not wait.
func waitLifetimesCutover(ctx context.Context, post rolePost, w io.Writer, wait bool, sleep func(time.Duration)) error {
	last := ""
	failures := 0
	for {
		st, retry, err := pollLifetimesCutover(ctx, post)
		if err != nil {
			failures++
			if !retry || failures >= lifetimesCutoverRetries || time.Duration(failures)*lifetimesCutoverPoll >= lifetimesCutoverRetryFor {
				return err
			}
			sleep(lifetimesCutoverPoll)
			continue
		}
		failures = 0
		if line := lifetimesCutoverLine(st); line != last {
			fmt.Fprintln(w, line)
			last = line
		}
		if st.State == "on" || !wait {
			return nil
		}
		sleep(lifetimesCutoverPoll)
	}
}

// runSystemLifetimesVerb is `carlos system lifetimes cutover [--no-wait]`.
func runSystemLifetimesVerb(rest []string) {
	if len(rest) == 0 || rest[0] != "cutover" {
		systemUsage()
		os.Exit(2)
	}
	fs := flag.NewFlagSet("system lifetimes cutover", flag.ExitOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	noWait := fs.Bool("no-wait", false, "print the console's state once and return, rather than waiting until lifetimes are on")
	fs.Parse(rest[1:])
	if fs.NArg() != 0 {
		fs.Usage()
		os.Exit(2)
	}
	sess := requireDeployAPISession(*consoleFlag)
	printUsing(stdout, sess)
	if err := waitLifetimesCutover(context.Background(), sess.postJSON, stdout, !*noWait, time.Sleep); err != nil {
		log.Fatalf("carlos system lifetimes cutover: %v", err)
	}
}
