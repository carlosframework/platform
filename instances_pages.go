// `carlos instances set-pages <host> on|off` (edge page cache plan 1, task
// 12): the per-instance switch for page caching, built as set-pages is. It
// rides the instance PATCH door, so it is signed-in only.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"strings"
)

const instancesSetPagesUsage = `usage: carlos instances set-pages --app <a> [--account <a>] [--account-id <id>] [--console <origin>] <host> on|off
`

func runInstancesSetPages(args []string) {
	fs := flag.NewFlagSet("instances set-pages", flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "app the instance belongs to")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY, supersedes --account")
	fs.Usage = flagUsage(fs, instancesSetPagesUsage)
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
		log.Fatal(instancesSetPagesUsage)
	}
	// Records are keyed lowercase, so a host typed with capitals would miss
	// and read as a typo (#264).
	host := strings.ToLower(strings.TrimSpace(words[0]))
	on := words[1] == "on"
	sess := requireAPISession("set-pages", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesSetPagesUsage)
	message, merr := resolveMutationMessage(fs, messageFlags)
	if merr != nil {
		log.Fatalf("instances set-pages: %v", merr)
	}
	if _, err := sess.instanceSetPages(context.Background(), acct, app2, host, on, message); err != nil {
		log.Fatalf("instances set-pages: %v", err)
	}
	printSetPages(stdout, host, on)
}

// printSetPages is the result line of set-pages (EPC-3 for on, EPC-4 for
// off).
func printSetPages(w io.Writer, host string, on bool) {
	if on {
		fmt.Fprintln(w, fmt.Sprintf("%s will keep copies of the pages its app marks for caching. servers pick this up within a minute.", host))
		return
	}
	fmt.Fprintln(w, fmt.Sprintf("%s will keep no copies of its pages. servers pick this up within a minute.", host))
}
