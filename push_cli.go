package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/clireg"
)

// The copy of `carlos push` (platform push submission copy deck,
// docs/superpowers/plans/platform-push-submission-copy.json, approved by
// Luna 2026-11-20; ids in the comments).
const (
	// PPS-C1
	pushUsage = `usage: carlos push <status|pause|resume> --app <a> [flags]

  status --app <a>   whether the app's push notifications are on or paused,
                     and which boxes hosting it are set up to send push
                     notifications
  pause --app <a>    stop the app's push notifications (operator only)
  resume --app <a>   start them again (operator only)

Apps send push notifications through the platform, which holds the Apple
signing key: no instance holds it.`
	cliPushNotPaused = "Push: not paused"                                                                                        // PPS-C2
	cliPushPausedBy  = "Push: paused by %s at %s"                                                                                // PPS-C3
	cliPushBoxSetUp  = "%s  set up"                                                                                              // PPS-C4
	cliPushBoxNotUp  = "%s  not set up: push notifications from instances on this box fail until a platform operator sets it up" // PPS-C5
	cliPushNoBox     = "No box hosts this app yet"                                                                               // PPS-C6
	cliPushPaused    = "paused push notifications for %s"                                                                        // PPS-C7
	cliPushResumed   = "resumed push notifications for %s"                                                                       // PPS-C8
	cliPushNoGrants  = "Which Apple app identifiers this app may use is not shown here. A platform operator sets them."          // PPS-C12
)

// pushCommand is `carlos push`: an app's push status for its members, and
// an operator's pause and resume (platform push submission design,
// decision 6). Its verbs return their errors (AGENTS.md, "Writing Go
// here").
func pushCommand() *clireg.Node {
	const cust, op = clireg.Customer, clireg.Operator
	return &clireg.Node{
		Name:     "push",
		Audience: cust,
		Children: []*clireg.Node{
			rawErr("status", cust, runPushStatus),
			rawErr("pause", op, func(args []string) error { return runPushPause(args, true) }),
			rawErr("resume", op, func(args []string) error { return runPushPause(args, false) }),
		},
		OnError: failedAsIs,
		FallbackErr: func(args, _ []string) error {
			if len(args) > 0 {
				switch args[0] {
				case "-h", "--help", "help":
					fmt.Println(pushUsage)
					return nil
				}
			}
			fmt.Fprintln(os.Stderr, pushUsage)
			return exitCode(1)
		},
	}
}

// apiPushBox and apiPushStatus are the console's answer
// (internal/console/apipush.go).
type apiPushBox struct {
	Label string `json:"label"`
	Armed bool   `json:"armed"`
}

type apiPushStatus struct {
	Account string       `json:"account"`
	App     string       `json:"app"`
	Paused  bool         `json:"paused"`
	By      string       `json:"by"`
	At      string       `json:"at"`
	Boxes   []apiPushBox `json:"boxes"`
}

// pushSession parses the shared flags and resolves the session, account
// and app.
func pushSession(verb string, args []string) (*apiSession, apiAcct, string, error) {
	fs := flag.NewFlagSet("push "+verb, flag.ExitOnError)
	app := appFlag(fs, "app")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin (API mode only; default: the only logged-in one)")
	usage := fmt.Sprintf("usage: carlos push %s --app <a> [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]", verb)
	fs.Usage = flagUsage(fs, usage)
	if err := fs.Parse(args); err != nil {
		return nil, apiAcct{}, "", err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return nil, apiAcct{}, "", exitCode(2)
	}
	name := strings.TrimSpace(*app)
	if name != "" {
		if err := validAppName(name); err != nil {
			return nil, apiAcct{}, "", fmt.Errorf("push %s: %w", verb, err)
		}
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return nil, apiAcct{}, "", err
	}
	if sess == nil {
		return nil, apiAcct{}, "", errors.New("carlos push works through a console, and this shell is in direct bucket mode " +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). Unset the store env and run: carlos auth login --console <url>.")
	}
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	return sess, acct, resolvedApp(sess, acct, name, usage), nil
}

func runPushStatus(args []string) error {
	sess, acct, app, err := pushSession("status", args)
	if err != nil {
		return err
	}
	st, err := sess.pushStatus(context.Background(), acct, app)
	if err != nil {
		return fmt.Errorf("push status: %w", err)
	}
	printPushStatus(stdout, st)
	return nil
}

func runPushPause(args []string, paused bool) error {
	verb := "pause"
	if !paused {
		verb = "resume"
	}
	sess, acct, app, err := pushSession(verb, args)
	if err != nil {
		return err
	}
	st, err := sess.pushPause(context.Background(), acct, app, paused)
	if err != nil {
		return fmt.Errorf("push %s: %w", verb, err)
	}
	c := colorFor(stdout)
	if paused {
		fmt.Fprintln(stdout, c.ok(fmt.Sprintf(cliPushPaused, st.App)))
	} else {
		fmt.Fprintln(stdout, c.ok(fmt.Sprintf(cliPushResumed, st.App)))
	}
	return nil
}

// printPushStatus leads with the configured pause, then one line per box
// hosting the app, then the line saying grants are not shown (UX pass,
// plan Task 5 step 1).
func printPushStatus(w io.Writer, st apiPushStatus) {
	if st.Paused {
		fmt.Fprintf(w, cliPushPausedBy+"\n", st.By, st.At)
	} else {
		fmt.Fprintln(w, cliPushNotPaused)
	}
	fmt.Fprintln(w)
	if len(st.Boxes) == 0 {
		fmt.Fprintln(w, cliPushNoBox)
	}
	for _, b := range st.Boxes {
		if b.Armed {
			fmt.Fprintf(w, cliPushBoxSetUp+"\n", b.Label)
		} else {
			fmt.Fprintf(w, cliPushBoxNotUp+"\n", b.Label)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, cliPushNoGrants)
}

func (s *apiSession) pushStatus(ctx context.Context, a apiAcct, app string) (apiPushStatus, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/push"))
	if err != nil {
		return apiPushStatus{}, err
	}
	return decodePushStatus(status, body)
}

func (s *apiSession) pushPause(ctx context.Context, a apiAcct, app string, paused bool) (apiPushStatus, error) {
	in := struct {
		Paused bool `json:"paused"`
	}{paused}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/push/pause"), in)
	if err != nil {
		return apiPushStatus{}, err
	}
	return decodePushStatus(status, body)
}

func decodePushStatus(status int, body []byte) (apiPushStatus, error) {
	if status != http.StatusOK {
		return apiPushStatus{}, apiErrorFromBody(status, body)
	}
	var out apiPushStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return apiPushStatus{}, fmt.Errorf("unreadable response: %w", err)
	}
	return out, nil
}
