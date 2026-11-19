// store_uploads.go is `carlos store uploads`: let browsers on the origins a
// member names upload straight to the app's store (media conversion spec
// §5.6). API mode only, like the rest of `store`. The console writes the
// bucket's CORS rule and multipart-cleanup rule and refuses any rule this
// platform did not write; this file only sends the request and prints the
// copy deck's lines (docs/superpowers/notes/media-conversion-copy-deck.md,
// `carlos store uploads`).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/clireg"
)

// storeUploadsCopy is this verb's text by copy deck key
// (docs/superpowers/notes/media-conversion-copy-deck.md, `carlos store
// uploads`), approved in Luna pass 3. Apply later edits through copy
// review, not by hand.
var storeUploadsCopy = map[string]string{
	"cli.uploads.usage":         "usage: carlos store uploads <enable|status|disable> --app <a> [flags]",
	"cli.uploads.usage_enable":  "  enable --app <a> [--origin <o>]...",
	"cli.uploads.usage_status":  "  status --app <a>",
	"cli.uploads.usage_disable": "  disable --app <a>",
	"cli.uploads.usage_verb":    "usage: carlos store uploads %s --app <a> [--account <sqid-or-name>] [--console <origin>]",
	"cli.uploads.flags":         "Flags: --account/--account-id to disambiguate, --console to pick a console.",
	"cli.uploads.flag_app":      "app whose store accepts browser uploads",
	"cli.uploads.flag_origin":   "origin for browser uploads: https:// followed by a host, or http://localhost:<port> (repeat up to 8 times)",
	"cli.uploads.unreadable":    "store uploads: unreadable response: %w",
	"cli.uploads.store_usage": "  uploads <enable|status|disable> --app <a> [--origin <o>]...\n" +
		"                          Lets browsers on the origins you name upload large\n" +
		"                          files in parts straight to the app's store. With no\n" +
		"                          --origin, it uses and prints the app's hostnames\n" +
		"                          today. disable removes the rules again.",
	// docs.cli.store_uploads, approved.
	"docs.cli.store_uploads": "Lets browsers on the origins you name upload large files in parts straight to the app's store. With no --origin, it uses and prints the app's hostnames today. disable removes the rules again.",
}

// storeUploadsText is the deck's row for key.
func storeUploadsText(key string) string { return storeUploadsCopy[key] }

// storeUploadsUsage is the uploads node's usage, from the deck's rows.
var storeUploadsUsage = storeUploadsText("cli.uploads.usage") + "\n\n" +
	storeUploadsText("cli.uploads.usage_enable") + "\n" +
	storeUploadsText("cli.uploads.usage_status") + "\n" +
	storeUploadsText("cli.uploads.usage_disable") + "\n\n" +
	storeUploadsText("docs.cli.store_uploads") + "\n\n" +
	storeUploadsText("cli.uploads.flags") + "\n"

// The deck's lines for `carlos store uploads` (cli.uploads.*).
const (
	cliUploadsOn             = "uploads  on"
	cliUploadsOff            = "uploads  off"
	cliUploadsOrigins        = "origins  %s"
	cliUploadsDefaultNote    = "note     these are the app's hostnames today. run enable again for new ones"
	cliUploadsRulesOK        = "rules    in place"
	cliUploadsRulesCORS      = "rules    changed: the CORS rule is not the one this platform wrote"
	cliUploadsRulesLifecycle = "rules    changed: the multipart cleanup rule is not the one this platform wrote"
)

// storeUploadsCommand is `carlos store uploads`: three raw leaves sharing
// runStoreUploads, which return their errors to main (failedAsIs). Bare
// or any other word is storeUploadsUsage on stderr, exit 1.
func storeUploadsCommand() *clireg.Node {
	const cust = clireg.Customer
	leaf := func(verb string) *clireg.Node {
		return rawErr(verb, cust, func(args []string) error { return runStoreUploads(args, verb) })
	}
	return &clireg.Node{
		Name:     "uploads",
		Audience: cust,
		Children: []*clireg.Node{leaf("enable"), leaf("status"), leaf("disable")},
		OnError:  failedAsIs,
		FallbackErr: func(args, consumed []string) error {
			fmt.Fprint(os.Stderr, storeUploadsUsage)
			return exitCode(1)
		},
	}
}

func runStoreUploads(args []string, verb string) error {
	fs := flag.NewFlagSet("store uploads "+verb, flag.ExitOnError)
	app := appFlag(fs, storeUploadsText("cli.uploads.flag_app"))
	var origins multiFlag
	if verb == "enable" {
		fs.Var(&origins, "origin", storeUploadsText("cli.uploads.flag_origin"))
	}
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to act through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)

	name := strings.TrimSpace(*app)
	usage := fmt.Sprintf(storeUploadsText("cli.uploads.usage_verb"), verb)
	if name != "" {
		if err := validAppName(name); err != nil {
			return fmt.Errorf("store uploads %s: %w", verb, err)
		}
	}
	sess := requireStoreAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name = resolvedApp(sess, acct, name, usage)
	if err := runStoreUploadsWith(context.Background(), sess, acct, name, verb, origins, stdout); err != nil {
		return fmt.Errorf("store uploads %s: %w", verb, err)
	}
	return nil
}

// runStoreUploadsWith calls the door for verb and prints its answer:
// enable and status the same block, disable `uploads  off`. What is printed
// is always the door's answer; a refused disable (a rule this platform did
// not write is on the bucket) is the door's error, and prints nothing.
func runStoreUploadsWith(ctx context.Context, s *apiSession, a apiAcct, app, verb string, origins []string, w io.Writer) error {
	var res apiUploadsReply
	var err error
	switch verb {
	case "enable":
		var given []string
		for _, o := range origins {
			given = append(given, strings.TrimSpace(o))
		}
		res, err = s.storeUploadsSet(ctx, a, app, true, given)
	case "disable":
		res, err = s.storeUploadsSet(ctx, a, app, false, nil)
	case "status":
		res, err = s.storeUploadsStatus(ctx, a, app)
	default:
		return fmt.Errorf("unknown verb %q", verb)
	}
	if err != nil {
		return err
	}
	printStoreUploads(w, res, verb == "enable" && len(origins) == 0)
	return nil
}

// printStoreUploads is the deck's block. note is enable with no --origin:
// the origins printed are the app's hostnames at this moment.
func printStoreUploads(w io.Writer, res apiUploadsReply, note bool) {
	if !res.Enabled {
		fmt.Fprintln(w, cliUploadsOff)
		// Off, but the bucket still holds rules no record names (a first
		// enable that failed partway, or a hand edit): say so.
		if !res.BucketMatches {
			printUploadsRules(w, res)
		}
		return
	}
	fmt.Fprintln(w, cliUploadsOn)
	fmt.Fprintf(w, cliUploadsOrigins+"\n", strings.Join(res.Origins, ", "))
	if note {
		fmt.Fprintln(w, cliUploadsDefaultNote)
	}
	printUploadsRules(w, res)
}

// printUploadsRules is the deck's rules line for res.
func printUploadsRules(w io.Writer, res apiUploadsReply) {
	switch {
	case res.BucketMatches:
		fmt.Fprintln(w, cliUploadsRulesOK)
	case res.Mismatch == "lifecycle":
		fmt.Fprintln(w, cliUploadsRulesLifecycle)
	default:
		fmt.Fprintln(w, cliUploadsRulesCORS)
	}
}
