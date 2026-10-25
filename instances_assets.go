// `carlos instances set-assets <host> on|off` (edge asset cache plan 1, task
// 10): the per-instance switch for asset copying. It rides the instance PATCH
// door like set-steering and gate, so it is signed-in only.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"strings"
)

const instancesSetAssetsUsage = `usage: carlos instances set-assets --app <a> [--account <a>] [--account-id <id>] [--console <origin>] <host> on|off
`

func runInstancesSetAssets(args []string) {
	fs := flag.NewFlagSet("instances set-assets", flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "app the instance belongs to")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY, supersedes --account")
	fs.Usage = flagUsage(fs, instancesSetAssetsUsage)
	// The host and the word are positional and may come before or after the
	// flags: parse, take the leading words, parse what is left.
	var words []string
	rest := args
	for {
		fs.Parse(rest)
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		words = append(words, rest[0])
		rest = rest[1:]
	}
	if len(words) != 2 || (words[1] != "on" && words[1] != "off") {
		log.Fatal(instancesSetAssetsUsage)
	}
	// Records are keyed lowercase, so a host typed with capitals would miss
	// and read as a typo (#264).
	host := strings.ToLower(strings.TrimSpace(words[0]))
	on := words[1] == "on"
	sess := requireAPISession("set-assets", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesSetAssetsUsage)
	message, merr := resolveMutationMessage(fs, messageFlags)
	if merr != nil {
		log.Fatalf("instances set-assets: %v", merr)
	}
	if _, err := sess.instanceSetAssets(context.Background(), acct, app2, host, on, message); err != nil {
		err = recordNotFound(context.Background(), sess, acct, app2, host, err, func(h string) string {
			return fmt.Sprintf("%s is a box route with no instance record, so the console has nothing to switch", h)
		})
		log.Fatalf("instances set-assets: %v", err)
	}
	printSetAssets(stdout, host, on)
}

// printSetAssets is the result line of set-assets (EAC-10 for on, EAC-11 for
// off).
func printSetAssets(w io.Writer, host string, on bool) {
	if on {
		fmt.Fprintln(w, fmt.Sprintf("%s will keep copies of the asset folders its release declares. servers pick this up within a minute.", host))
		return
	}
	fmt.Fprintln(w, fmt.Sprintf("%s will keep no copies of its asset files, so every request for them reaches the app. servers pick this up within a minute.", host))
}
