package main

// `carlos apps` — the app-lifecycle verbs. One sub-verb today: create, the
// CLI door onto the same app-name claim the console's New app form makes
// (docs/superpowers/specs/2026-08-04-cli-app-create-design.md).
//
// API mode ONLY, deliberately: the claims table lives in the console's
// database, which direct bucket mode never opens. In direct mode an app
// comes into existence at its first ship (the reconciler derives the
// app→account linkage from the key path), or box-side via `console grant` —
// so a bucket-credentialed operator is refused here with those answers, not
// given a competing third path.

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
)

const appsUsage = `usage: carlos apps <sub>

  create -app <name> [-account <sqid|name>] [-account-id <sqid>]
         [-console <origin>]
                      claim a new app name in an account, through the
                      console API — the same claim the console's New app
                      form makes, so a name the form would refuse is
                      refused here too. Rate limited per address per day;
                      the console form is not, and is the fallback.
`

// RunApps dispatches the apps sub-verbs.
func RunApps(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, appsUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "create":
		runAppsCreate(args[1:])
	default:
		fmt.Fprint(os.Stderr, appsUsage)
		os.Exit(1)
	}
}

func runAppsCreate(args []string) {
	fs := flag.NewFlagSet("apps create", flag.ExitOnError)
	app := fs.String("app", "", "app name to claim (lowercase letters, digits, dashes)")
	// Not accountFlags: that helper also registers -registry for direct-mode
	// resolution, and this verb never resolves locally — the console resolves
	// the account against the caller's own memberships.
	acctRaw := fs.String("account", "ops", "account (sqid or name) to claim the app in")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes -account; this is the flag an ambiguity error tells you to use")
	consoleFlag := fs.String("console", "", "console to create it through (default: the only logged-in one)")
	fs.Parse(args)
	if strings.TrimSpace(*app) == "" {
		log.Fatal("usage: carlos apps create -app <name> [-account <sqid|name>] [-account-id <sqid>] [-console <origin>]")
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		// Direct mode. The claim lives in the console's database — there is
		// nothing in the bucket to write it to, and pretending otherwise
		// re-creates the ownerless-resource failure accounts create solved.
		log.Fatal("apps create works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). Direct mode needs no claim:\n" +
			"the first `carlos ship` brings the app into existence, and `console grant` is the\n" +
			"box-side way to hand a name to an address. To claim through a console instead,\n" +
			"unset the store env and run: carlos auth login -console <url>")
	}
	acct := apiAccount(acctRaw, acctIDRaw)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	res, err := sess.createApp(context.Background(), acct, strings.TrimSpace(*app))
	if err != nil {
		log.Fatalf("apps create: %v", err)
	}
	fmt.Fprintf(stdout, "created app %s in account %s — it's yours\n", res.App, res.Account)
	fmt.Fprintf(stdout, "  open: %s\n", res.URL)
	fmt.Fprintf(stdout, "  ship: carlos ship -account %s -app %s ...\n", res.Account, res.App)
}
