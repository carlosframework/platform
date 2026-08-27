// restart.go is `carlos restart`: cycle an app's processes with no version
// and no config change (issue #113). It is the member-facing answer to a
// wedged instance, which until now meant `systemctl` on a box — and every
// carlos command is designed for someone with no box access at all.
//
// Pull-based, like everything else here: the console touches one small object,
// every box serving the app notices within seconds and cycles its own routes.
// Nothing is pushed at a box, nothing wakes a sleeping instance, and no
// release ladder or bake window is involved — there is no new version for one
// to gate.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"
)

// runRestart is the verb. API mode ONLY, like deploy: the request is a console
// write, and the object it touches means nothing without a fleet reading it.
func runRestart(args []string) {
	fs := flag.NewFlagSet("restart", flag.ExitOnError)
	app := appFlag(fs, "app whose instances to cycle")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to restart through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	name := strings.TrimSpace(*app)
	usage := "usage: carlos restart --app <a> [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]"
	if name != "" {
		// Client-side gate before the server's, the same one `carlos apps create`
		// applies: a name the console is certain to refuse should cost a typo
		// nothing, and the shared write budget is spent per attempt.
		if err := validAppName(name); err != nil {
			log.Fatalf("restart: %v", err)
		}
	}

	sess := requireRestartAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name = resolvedApp(sess, acct, name, usage)
	res, err := sess.restart(context.Background(), acct, name)
	if err != nil {
		log.Fatalf("restart: %v", err)
	}
	// One line, and it says REQUESTED rather than restarted, because that is
	// what actually happened: the boxes converge on their own within seconds,
	// and this terminal is not watching them do it. Claiming a restart here
	// would be the same lie issue #110 was made of, told by the CLI instead of
	// a header.
	//
	// It also does not promise that everything is back up in seconds, because
	// that is not how the box behaves: long-running tenants are restarted
	// within seconds, while exec-backed instances are STOPPED within seconds
	// and respawn on their next request or scheduled run — which for an idle
	// app may be a while, and is the correct behaviour, not a delay to
	// apologise for.
	fmt.Fprintf(stdout, "%s for %s/%s — running instances stop within seconds; "+
		"long-running ones restart, on-demand ones respawn on their next request "+
		"(sleeping instances stay asleep and start fresh when next woken)\n",
		colorFor(stdout).ok("restart requested"), res.Account, res.App)
}

// requireRestartAPISession resolves signed-in mode for restart, refusing
// direct-bucket mode with restart's OWN message — the pattern
// requireDeployAPISession sets, and for its reason: a refusal that names
// another verb's advice sends people somewhere that cannot help them.
//
// There is deliberately no headless equivalent to fall back to. A bucket-mode
// operator asking for a restart already has the box (that is what bucket mode
// means), so the honest answer is the box's own systemctl — not a bucket write
// this CLI could make and no console would announce.
func requireRestartAPISession(consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal("carlos restart works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). restart is a member verb with no\n" +
			"direct-bucket equivalent — the request is a console write the fleet listens for. Unset the\n" +
			"store env and run: carlos auth login --console <url>.")
	}
	return sess
}
