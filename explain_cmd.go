// `carlos explain <code>`: what a reference code from a page the edge
// answered says (edge protection spec, Plan 2). API mode only. Its strings
// are rows EP-2 and EP-4 to EP-13 of the plan's copy record and await copy
// review.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/applog"
)

const explainUsage = `usage: carlos explain <code> --app <a> [flags]

What a reference code from a page the edge answered says: which protection rule fired, when, and the request it answered, while a record of it is kept. --json prints the console's answer as it is.`

// explainNotFound is what a 404 from the console says. The console answers
// the same 404 for a code that is malformed, forged or for another app, so
// the message does not say which.
const explainNotFound = "no reference code like that for this app. check the code, and that it came from one of this app's pages"

// apiEdgeRefResponse mirrors the console's answer for one code
// (internal/console/apiedgeref.go). The seal's fields are always there; Rule
// is left out when the console's catalogue has no rule of that hash.
type apiEdgeRefResponse struct {
	Code         string         `json:"code"`
	Sealed       bool           `json:"sealed"`
	Verified     bool           `json:"verified"`
	At           time.Time      `json:"at"`
	Tier         string         `json:"tier"`
	Rule         string         `json:"rule"`
	Group        string         `json:"group"`
	RuleHash     string         `json:"rule_hash"`
	RecordStatus string         `json:"record_status"`
	Record       *applog.Record `json:"record"`
}

func runExplain(args []string) {
	fs := flag.NewFlagSet("explain", flag.ExitOnError)
	app := appFlag(fs, "app whose credential asks")
	asJSON := fs.Bool("json", false, "print the console's answer as JSON")
	consoleFlag := consoleOption(fs, "console to ask (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY, and supersedes --account")
	fs.Usage = flagUsage(fs, explainUsage)
	// The code leads the line in the usage text, and Go's flag package stops
	// at the first non-flag, so it moves after the flags like geo's address.
	fs.Parse(ipLast(args))
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(2)
	}
	sess := requireAPISession("explain", *consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, explainUsage)
	st, body, err := sess.getJSON(context.Background(), explainPath(acct, app2, fs.Arg(0)))
	if err != nil {
		log.Fatalf("explain: %v", err)
	}
	if st == http.StatusNotFound {
		fmt.Fprintln(os.Stderr, explainNotFound)
		os.Exit(1)
	}
	if st != http.StatusOK {
		log.Fatalf("explain: %v", apiErrorFromBody(st, body))
	}
	if *asJSON {
		stdout.Write(body)
		fmt.Fprintln(stdout)
		return
	}
	var res apiEdgeRefResponse
	if err := json.Unmarshal(body, &res); err != nil {
		log.Fatalf("explain: unreadable response: %v", err)
	}
	printExplain(stdout, res)
}

// explainPath is the console path for one code. The code is user input, so
// it goes through url.PathEscape and cannot step out of its segment.
func explainPath(acct apiAcct, app, code string) string {
	return apiPath(acct, app, "/edge-refs/"+url.PathEscape(code))
}

// explainLine writes one line of the answer. The copy record's rows carry
// no trailing newline, so the line end lives here and not in each format.
func explainLine(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, format, args...)
	fmt.Fprintln(w)
}

func printExplain(w io.Writer, res apiEdgeRefResponse) {
	explainLine(w, "reference %s\nwhen      %s\ntier      %s", res.Code, res.At.UTC().Format("2006-01-02 15:04 UTC"), res.Tier)
	// What the checked line says follows from the seal alone. An unsealed
	// code proves nothing about who wrote it, and a sealed one the console
	// cannot check (no key) is no better, so both tell the owner to treat
	// the rest as unchecked.
	switch {
	case res.Verified:
		explainLine(w, "checked   yes. this deployment sealed the code")
	case res.Sealed:
		explainLine(w, "checked   no. the console has no key to check the seal with, so treat the rest as unchecked")
	default:
		explainLine(w, "checked   no. the code is not sealed, so anyone could have written it. treat the rest as unchecked")
	}
	if res.Rule != "" {
		explainLine(w, "rule      %s", res.Rule)
	} else {
		explainLine(w, "rule      not in this console's catalogue (hash %s)", res.RuleHash)
	}
	switch {
	case res.RecordStatus == "found" && res.Record != nil:
		f := res.Record.Fields
		explainLine(w, "request   %s %s on %s, answered %s", f["method"], f["path"], res.Record.Host, f["status"])
	case res.RecordStatus == "unavailable":
		explainLine(w, "request   the records could not be read just now. try again in a minute")
	default:
		// "absent", and a "found" that carries no record or a status this
		// binary does not know: none has a request to show.
		explainLine(w, "request   not kept. it was sampled away, or is older than 7 days")
	}
}
