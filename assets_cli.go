// The `carlos assets` verb family (edge asset cache plan 1, task 10): purge
// the copies servers keep of an app's asset files, and read where a purge has
// reached. Signed-in only, like features: a purge is a console write with an
// audit row.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/clireg"
)

const assetsUsage = `usage: carlos assets <purge|status> [flags]

  purge  --app <a> [flags]
                  make every instance of the app forget the asset files it has
                  saved, so the next request for each goes to the app
  status --app <a> [flags]
                  each instance with the folders its release declares, whether
                  asset copying is on, and the generation the purge has reached

  --account    <a>       account (sqid or name; default: your only account)
  --account-id <id>      account sqid, matched as a sqid ONLY
  --console    <origin>  console to act through (default: the only logged-in one)

Signed-in only (carlos auth login).
`

const assetsPurgeUsage = `usage: carlos assets purge --app <a> [--account <a>] [--account-id <id>] [--console <origin>]
`

const assetsStatusUsageLine = `usage: carlos assets status --app <a> [--account <a>] [--account-id <id>] [--console <origin>]
`

// The approved copy of the status table (EAC-14): the column heads, a blank
// line, then the sentence that bounds how long a purge takes to show. It is
// one expression so the record's text is checked whole; the printer cuts it at
// the blank line and puts the rows between.
const assetsStatusText = "HOST\tFOLDERS\tASSETS\tGENERATION\tPUBLISHED GENERATION\tPUBLISHED AT\n\n" +
	"a purge is done once the published generation matches the generation. " +
	"servers that can reach the platform pick up a new generation within a minute. " +
	"a server that cannot stops serving the app's saved asset files within an hour."

// assetsCommand is `carlos assets`: purge and status, and
// log.Fatal(assetsUsage) bare or for any other word.
func assetsCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "assets",
		Audience: cust,
		Children: []*clireg.Node{
			raw("purge", cust, runAssetsPurge),
			raw("status", cust, runAssetsStatus),
		},
		Fallback: func(args, consumed []string) {
			log.Fatal(assetsUsage)
		},
	}
}

// requireAssetsAPISession refuses direct-bucket mode with assets' own
// message, requireFeaturesAPISession's pattern and reason.
func requireAssetsAPISession(consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal("carlos assets works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). A purge is a console write with an\n" +
			"audit row. Unset the store env and run: carlos auth login -console <url>.")
	}
	return sess
}

func runAssetsPurge(args []string) {
	fs := flag.NewFlagSet("assets purge", flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "app whose saved asset files to purge")
	consoleFlag := consoleOption(fs, "console to purge through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY, supersedes -account")
	fs.Parse(args)
	sess := requireAssetsAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, assetsPurgeUsage)
	message, merr := resolveMutationMessage(fs, messageFlags)
	if merr != nil {
		log.Fatalf("assets purge: %v", merr)
	}
	res, err := sess.assetsPurge(context.Background(), acct, app2, message)
	if err != nil {
		log.Fatalf("assets purge: %v", err)
	}
	if !printAssetsPurge(stdout, app2, res) {
		os.Exit(1)
	}
}

// printAssetsPurge says what the purge did and reports whether it finished.
// A purge that changed some instances and not others names the ones it left
// and what to run (EAC-13); a whole one says so (EAC-12).
func printAssetsPurge(w io.Writer, app string, res apiAssetsPurgeResult) (complete bool) {
	var left []string
	done := 0
	for _, in := range res.Instances {
		if in.OK {
			done++
			continue
		}
		left = append(left, in.Host)
	}
	if res.Complete && len(left) == 0 {
		fmt.Fprintln(w, fmt.Sprintf("purged the saved asset files of %s on %d instances. servers drop the old copies within a minute.", app, done))
		return true
	}
	fmt.Fprintln(w, fmt.Sprintf("the purge of %s changed %d of %d instances and left these unchanged: %s. run carlos assets purge --app %s again to finish it.",
		app, done, len(res.Instances), strings.Join(left, ", "), app))
	return false
}

func runAssetsStatus(args []string) {
	fs := flag.NewFlagSet("assets status", flag.ExitOnError)
	app := appFlag(fs, "app whose asset copying to show")
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY, supersedes -account")
	fs.Parse(args)
	sess := requireAssetsAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, assetsStatusUsageLine)
	st, err := sess.assetsStatus(context.Background(), acct, app2)
	if err != nil {
		log.Fatalf("assets status: %v", err)
	}
	printAssetsStatus(stdout, app2, st)
}

// assetsStatusImageHeads are the image columns' heads (IMG-25).
const assetsStatusImageHeads = "SIZES\tKEYS"

// assetsStatusUnknown is the approved copy row EAC-26: what the folders and
// published columns say when the console could not read what the home
// publishes. It is not "-", which says the home publishes nothing.
const assetsStatusUnknown = "unknown"

// printAssetsStatus prints the heads, a row per instance, a blank line and the
// bound sentence (EAC-14). An empty cell reads "-", and an instance with no
// image key "no key" (IMG-25). When the door could not
// read the edges files, the folders and published columns read EAC-26
// instead. When the door says it stopped listing, EAC-25 takes the bound
// sentence's place: matching generations in a partial list say nothing about
// the whole app.
func printAssetsStatus(w io.Writer, app string, st apiAssetsStatus) {
	heads, bound, _ := strings.Cut(assetsStatusText, "\n\n")
	dash := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	t := newTable(w)
	fmt.Fprintln(t, heads+"\t"+assetsStatusImageHeads)
	for _, in := range st.Instances {
		folders, pubGen, pubAt := dash(strings.Join(in.Paths, ",")), dash(in.PublishedGen), dash(in.PublishedAt)
		if in.PublishedUnknown {
			folders, pubGen, pubAt = assetsStatusUnknown, assetsStatusUnknown, assetsStatusUnknown
		}
		sizes, kids := assetsStatusUnknown, assetsStatusUnknown
		if in.Sizes != nil {
			sizes = dash(joinSizes(in.Sizes))
		}
		if in.ImageKids != nil {
			if kids = strings.Join(in.ImageKids, ","); kids == "" {
				kids = "no key"
			}
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", in.Host, folders, dash(in.Assets),
			dash(in.Gen), pubGen, pubAt, sizes, kids)
	}
	t.Flush()
	fmt.Fprintln(w)
	if st.Truncated {
		fmt.Fprintln(w, fmt.Sprintf("the list stops at %d instances, so it may not show every instance of %s. a purge is only known to be done once every instance is listed.", len(st.Instances), app))
		return
	}
	fmt.Fprintln(w, bound)
}
