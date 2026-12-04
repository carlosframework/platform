package main

// `carlos apps interactive <app>`: whether interactive sessions are on for
// the app, and who approves each one (interactive passkey gate spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
// §6.4). Any member of the app may read it, through the console's read door
// (GET /api/cli/apps/{account}/{app}/interactive, person only); there is no
// direct-bucket form, since the policy lives in the console's database.
// `carlos apps set` changes it and prints the same lines.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/updatewords"
)

// Reviewed copy (LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md), like the policy
// lines they sit beside (apps_swap.go); tests compare against the constants.
const (
	appsInteractiveUsage = "usage: carlos apps interactive <app> [--account <sqid|name>] [--account-id <sqid>] [--console <origin>]\n\n" +
		"whether interactive sessions are on for the app, who approves each session, and how long a session may last. any member of the app can read it; carlos apps set changes it."
	appsInteractiveDirectMode = "apps interactive works through a console, but this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). log in instead with carlos auth login --console <url>"
	// A 404 with no JSON error: the app.
	appsInteractiveNotFound   = "not found: either %s is not an app in this account, or this console predates carlos apps interactive (update the console, then run this again)"
	appsInteractiveError      = "apps interactive: %v"
	appsInteractiveUnreadable = "apps interactive: unreadable response: %w"
	// appsInteractiveUnreadable's reason: an answer with no interactive.
	appsInteractiveNoSetting = "no interactive setting in the answer"
	// The open sessions (#1678); a line's last field is
	// interactive.SinceText (LUNA-COPY-RESULT-INTERACTIVE-BUSY-SINCE.md).
	appsInteractiveSessionsNone = "%s: no interactive sessions are open"
	appsInteractiveSessionsHead = "%s: interactive sessions open now"
	appsInteractiveSessionLine  = "  %s  %s, since %s"
)

// appsInteractiveNow is the clock for how long ago a session opened; a
// test seam.
var appsInteractiveNow = time.Now

// runAppsInteractive is `carlos apps interactive <app>`. It returns its
// error (AGENTS.md "Writing Go here"), printed as it is, exit 1, as
// runAppsSet's are.
func runAppsInteractive(args []string) error {
	lead, args := leadingArg(args)
	fs := flag.NewFlagSet("apps interactive", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", updatewords.Text("settings.cli.flag-account-id"))
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, appsInteractiveUsage)
	fs.Parse(args)
	app := lead
	switch {
	case app == "" && fs.NArg() == 1:
		app = strings.TrimSpace(fs.Arg(0))
	case fs.NArg() != 0:
		return appsSetFailed(errors.New(appsInteractiveUsage))
	}
	if app == "" {
		return appsSetFailed(errors.New(appsInteractiveUsage))
	}
	if err := validAppName(app); err != nil {
		return appsSetFailed(fmt.Errorf(appsInteractiveError, err))
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return appsSetFailed(err)
	}
	if sess == nil {
		return appsSetFailed(errors.New(appsInteractiveDirectMode))
	}
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	got, err := sess.getInteractivePolicy(context.Background(), acct, app)
	if err != nil {
		return appsSetFailed(err)
	}
	printInteractiveState(app, got)
	return nil
}

// getInteractivePolicy reads the app's interactive setting and policy. A
// 404 with no JSON error is both "not your app" and "a console from before
// this door", as for the PUT.
func (s *apiSession) getInteractivePolicy(ctx context.Context, a apiAcct, app string) (apiInteractivePolicyResp, error) {
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/interactive"))
	if err != nil {
		return apiInteractivePolicyResp{}, fmt.Errorf(appsInteractiveError, err)
	}
	switch {
	case status == http.StatusOK:
		var out apiInteractivePolicyResp
		if err := json.Unmarshal(body, &out); err != nil {
			return apiInteractivePolicyResp{}, fmt.Errorf(appsInteractiveUnreadable, err)
		}
		if out.Interactive == nil {
			return apiInteractivePolicyResp{}, fmt.Errorf(appsInteractiveUnreadable, errors.New(appsInteractiveNoSetting))
		}
		return out, nil
	case status == http.StatusNotFound && !hasJSONError(body):
		return apiInteractivePolicyResp{}, fmt.Errorf(appsInteractiveNotFound, app)
	}
	return apiInteractivePolicyResp{}, fmt.Errorf(appsInteractiveError, apiErrorFromBody(status, body))
}

// printInteractiveState prints the read: whether interactive sessions are
// on, then the policy lines `carlos apps set` prints, and, while sessions
// are off, that the policy waits for them. A console with no policy (a
// host-claim console) answers interactive alone.
func printInteractiveState(app string, p apiInteractivePolicyResp) {
	if *p.Interactive {
		fmt.Fprintf(stdout, appsSetInteractiveOn+"\n", app)
	} else {
		fmt.Fprintf(stdout, appsSetInteractiveOff+"\n", app)
	}
	if p.Passkey == nil {
		return
	}
	printInteractivePolicy(stdout, app, p)
	if !*p.Interactive {
		mutedf(stdout, appsSetPolicyWhileOff)
	}
	printOpenSessions(app, p.Sessions)
}

// printOpenSessions lists the sessions open on app, or says none is. A
// console that does not list them (nil) prints nothing.
func printOpenSessions(app string, sessions *[]apiInteractiveSession) {
	switch {
	case sessions == nil:
		return
	case len(*sessions) == 0:
		fmt.Fprintf(stdout, appsInteractiveSessionsNone+"\n", app)
		return
	}
	fmt.Fprintf(stdout, appsInteractiveSessionsHead+"\n", app)
	now := appsInteractiveNow()
	for _, o := range *sessions {
		fmt.Fprintf(stdout, appsInteractiveSessionLine+"\n", o.Instance, o.By, interactive.SinceText(o.Since, now))
	}
}
