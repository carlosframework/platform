// `carlos routes` — what routes this app has, and what each one is bound
// to (issue #64).
//
// API MODE ONLY, and that is the point of the verb existing at all. The
// facts it prints live in a box's registry, and reading them used to mean
// sqlite3 on the box: `carlos route` is a setter, `carlos apps` answers
// from the console's app list, and `carlos instances list` answers for
// instance RECORDS — so a hand-added route had no reader anywhere. Since a
// route's ENVIRONMENT binding decides which sealed secrets it is
// delivered, "which routes is this credential going to" was a question
// only answerable with box access: the one step of titogo's whole secrets
// procedure that needed it.
//
// The box-side listing is `carlos instances` (cli.go), which carries the
// same columns for an operator already standing on the box. A second
// box-local verb answering the same question would be two commands to keep
// in step for no gain.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"
)

const routesUsage = `usage: carlos routes --app <a> [--account <sqid|name>] [--match <substr>] [--console <origin>]

Lists this app's routes on the console's deployment: where each one sends
traffic, which release channel it follows, and which named config
environment it is bound to — the binding that decides which secrets the
route's process is delivered (see carlos env, carlos secrets).

Signed-in only (carlos auth login). On a box, the local listing is
"carlos instances".`

func runRoutes(args []string) {
	fs := flag.NewFlagSet("routes", flag.ExitOnError)
	app := appFlag(fs, "app whose routes to list")
	match := fs.String("match", "", "only hosts containing this substring")
	consoleFlag := fs.String("console", "", "console to list through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, routesUsage)
	fs.Parse(args)
	sess := requireAPISession("routes", *consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, routesUsage)
	rows, err := sess.routeList(context.Background(), acct, app2)
	if err != nil {
		log.Fatalf("routes: %v", err)
	}
	shown := 0
	w := newTable(stdout)
	fmt.Fprintln(w, "HOST\tKIND\tUPSTREAM\tCHANNEL\tENVIRONMENT\tSTATUS\tHEALTH\tDB")
	for _, r := range rows {
		if *match != "" && !strings.Contains(r.Host, *match) {
			continue
		}
		shown++
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Host, dashIfEmpty(r.Kind), dashIfEmpty(r.Upstream), dashIfEmpty(r.Channel),
			// An empty ENVIRONMENT is a real answer — the route takes the
			// app's default bundle — so it prints as a dash rather than a
			// blank cell a reader would take for missing data.
			dashIfEmpty(r.Environment), dashIfEmpty(r.Status), dashIfEmpty(r.Health), dbCell(r.DBBytes))
	}
	w.Flush()
	if shown == 0 {
		mutedf(stdout, "no routes for %s on this deployment's box", app2)
	}
	// Said every time, not only when the list is empty: this console reads
	// its OWN box's registry, so on a multi-box fleet a short answer is not
	// a complete one and must not be read as one (internal/fleetapi, #145).
	mutedf(stdout, "(routes on this deployment's own box; other boxes in a fleet are not listed)")
}

// dashIfEmpty renders an empty cell as an em dash, so a column that is
// legitimately blank reads as an answer rather than as missing data.
func dashIfEmpty(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// dbCell renders a route's database size, a dash (this table's own em dash)
// when no box has measured it.
func dbCell(n *int64) string {
	if n == nil {
		return "—"
	}
	return humanBytes(n)
}
