package main

// `carlos apps region` (Paul, 2026-10-26): show an app's region, or change
// it with --set. The region is only where the app's NEW instances start;
// existing instances never move. Console only, through GET and PUT
// /api/cli/apps/{account}/{app}/region (internal/console/appregionset.go).
// Any member may read it; an account owner or a deployment operator may
// change it.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/updatewords"
)

// The verb's strings (deck docs/superpowers/notes/copy-app-region-set.md;
// approved by delegation, Luna pass 2026-10-26).
const (
	// AR-30, AR-31
	appsRegionUsage   = "usage: carlos apps region --app <name> [--set <region>] [--account <sqid|name>] [--account-id <sqid>] [--console <origin>]"
	appsRegionFlagSet = "the region where this app's new instances start. existing instances stay where they are. only account owners and deployment operators can change it"
	// AR-32: app, label
	appsRegionShow = "%s's region is %s. for apps not using a pool, new instances start there; pooled apps start new instances in the home region"
	// AR-33: app, fleet name
	appsRegionShowFleet = "%s runs on your fleet %s, which decides where its instances run."
	// AR-34: app, old label, new label, new label
	appsRegionChanged = "%s's region changed from %s to %s. new instances start in %s. existing instances stay where they are."
	// AR-35: app, label
	appsRegionSame = "%s's region is already %s. nothing changed."
	// AR-36
	appsRegionDirectMode = "apps region works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). log in instead: carlos auth login --console <url>"
	// AR-37: app
	appsRegionOldConsole = "not found: either %s is not an app in this account, or this console is too old for carlos apps region (deploy a console built from current main)"
)

// apiAppRegion is the door's answer (the console's appRegionView).
type apiAppRegion struct {
	App           string `json:"app"`
	Region        string `json:"region"`
	Label         string `json:"label"`
	Source        string `json:"source"`
	Fleet         string `json:"fleet"`
	Previous      string `json:"previous"`
	PreviousLabel string `json:"previous_label"`
	Changed       bool   `json:"changed"`
}

// runAppsRegion is `carlos apps region`.
func runAppsRegion(args []string) {
	fs := flag.NewFlagSet("apps region", flag.ExitOnError)
	app := appFlag(fs, "app whose region to show or change")
	set := fs.String("set", "", appsRegionFlagSet)
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", updatewords.Text("settings.cli.flag-account-id"))
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, appsRegionUsage)
	fs.Parse(args)
	name := strings.TrimSpace(*app)
	if name == "" || fs.NArg() != 0 {
		log.Fatal(appsRegionUsage)
	}
	if err := validAppName(name); err != nil {
		log.Fatal(err)
	}
	setGiven := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "set" {
			setGiven = true
		}
	})
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal(appsRegionDirectMode)
	}
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	ctx := context.Background()
	if !setGiven {
		got, err := sess.appRegion(ctx, acct, name)
		if err != nil {
			log.Fatalf("apps region: %v", err)
		}
		printAppRegionShow(got)
		return
	}
	got, err := sess.setAppRegion(ctx, acct, name, strings.TrimSpace(*set))
	if err != nil {
		log.Fatalf("apps region: %v", err)
	}
	printAppRegionSet(got)
}

func printAppRegionShow(got apiAppRegion) {
	if got.Fleet != "" {
		fmt.Fprintf(stdout, appsRegionShowFleet+"\n", got.App, got.Fleet)
		return
	}
	fmt.Fprintf(stdout, appsRegionShow+"\n", got.App, got.Label)
}

func printAppRegionSet(got apiAppRegion) {
	if !got.Changed {
		fmt.Fprintf(stdout, appsRegionSame+"\n", got.App, got.Label)
		return
	}
	fmt.Fprintf(stdout, appsRegionChanged+"\n", got.App, got.PreviousLabel, got.Label, got.Label)
}

// appRegion is the door's GET.
func (s *apiSession) appRegion(ctx context.Context, a apiAcct, app string) (apiAppRegion, error) {
	a, err := s.policyAccount(ctx, a)
	if err != nil {
		return apiAppRegion{}, err
	}
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/region"))
	if err != nil {
		return apiAppRegion{}, err
	}
	return appRegionReply(app, status, body)
}

// setAppRegion is the door's PUT.
func (s *apiSession) setAppRegion(ctx context.Context, a apiAcct, app, region string) (apiAppRegion, error) {
	a, err := s.policyAccount(ctx, a)
	if err != nil {
		return apiAppRegion{}, err
	}
	status, body, err := s.sendJSON(ctx, http.MethodPut, apiPath(a, app, "/region"), map[string]string{"region": region})
	if err != nil {
		return apiAppRegion{}, err
	}
	return appRegionReply(app, status, body)
}

// appRegionReply reads the door's answer. A 404 with no JSON error is an
// unknown app, an account the caller cannot reach, or a console from
// before the door, and the message names them.
func appRegionReply(app string, status int, body []byte) (apiAppRegion, error) {
	switch {
	case status == http.StatusNotFound && !hasJSONError(body):
		return apiAppRegion{}, fmt.Errorf(appsRegionOldConsole, app)
	case status != http.StatusOK:
		return apiAppRegion{}, apiErrorFromBody(status, body)
	}
	var out apiAppRegion
	if err := json.Unmarshal(body, &out); err != nil {
		return apiAppRegion{}, fmt.Errorf("unreadable region reply: %w", err)
	}
	if out.App == "" {
		out.App = app
	}
	return out, nil
}
