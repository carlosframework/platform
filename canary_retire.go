package main

// `carlos canary retire` (#1634): deleting a canary/<name> channel pointer
// that nothing follows, through a console.
// The console does every check (no follower by registry, record or box
// report; the app still for 15 minutes; the pointer unchanged since it was
// read) and deletes only the pointer, never a shipped release.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"
)

// Reviewed by Luna under delegation (2026-12-01, #1634).
const (
	textCanaryRetired        = "%s's pointer is gone. Its releases are kept"
	textCanaryRetireNeedName = "carlos canary retire: --name <n> is required"
	textRetireNeedsConsole   = "carlos %s works through a console, and this shell is in direct bucket mode. Unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then run carlos auth login --console <url>"
)

// canaryRetire asks the console to retire canary/<name> of app, and
// answers the channel it retired.
func (s *apiSession) canaryRetire(ctx context.Context, a apiAcct, app, name string) (string, error) {
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/canary/retire"), map[string]string{"name": name})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", apiErrorFromBody(status, body)
	}
	var out struct {
		Channel string `json:"channel"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Channel == "" {
		return "", errors.New("canary retire: unreadable response")
	}
	return out.Channel, nil
}

// runCanaryRetire is `carlos canary retire --app <a> --name <n>`: the
// console's Retire button, from the CLI. canary rm deletes the instance;
// this deletes the channel it followed, once nothing does.
func runCanaryRetire(args []string) error {
	fs := flag.NewFlagSet("canary retire", flag.ExitOnError)
	app := appFlag(fs, "app the canary belongs to")
	name := fs.String("name", "", "canary to retire")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console to retire through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, canaryUsage)
	fs.Parse(args)
	canary := strings.TrimSpace(*name)
	if canary == "" || fs.NArg() != 0 {
		return errors.New(textCanaryRetireNeedName + "\n\n" + canaryUsage)
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return err
	}
	if sess == nil {
		return fmt.Errorf(textRetireNeedsConsole, "canary retire")
	}
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, canaryUsage)
	channel, err := sess.canaryRetire(context.Background(), acct, app2, canary)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("retired"), channel)
	mutedf(stdout, textCanaryRetired, channel)
	return nil
}
