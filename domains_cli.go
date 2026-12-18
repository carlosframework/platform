// The `carlos domains` verb family (Task 10, issue #151): attach a
// customer's own hostname to an app's route, detach it, or list what an app
// currently holds — the CLI front over internal/console/apidomains.go, the
// same instance-gated console door titogo's router speaks with its
// CARLOS_INSTANCE_TOKEN. API mode only, the same as `carlos instances
// create/list/delete`: a claim is a console-authorized write, and there is
// no store-mode equivalent.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
)

const domainsUsage = `usage: carlos domains <check|buy|transfer|attach|verify|detach|list|point|contacts|paths|placements> [flags]

` + domainsBuyHelp + domainsTransferHelp + `  attach --app <a> [--route <r>] [--wildcard] [--catchall] [--platform] [flags] <hostname>
                  claim a customer's hostname for the app, pointed at
                  --route (default: the app's single instance record, if it
                  has exactly one — otherwise --route is required).
                  --wildcard/--catchall are capability flips: naming either
                  one changes it, an unset flag leaves it as it was.
                  --platform attaches a hostname in this deployment's own
                  domains. Platform operators only.
                  Where the deployment requires proof of control, the
                  hostname is not served until you add the TXT record
                  attach prints.
  attach --app <a> '*.<parent>'
                  an instance catch-all: each of the app's instances also
                  answers at <label>.<parent>, where <label> is its host's
                  first label. <parent> must already be attached to an app
                  in this account. Signed-in people only; takes no other
                  flag. Detach it with: detach --app <a> '*.<parent>'.
  verify --app <a> [--channel <c>] [flags] <hostname>
                  check the TXT record and, once it is there, make the
                  hostname live. --channel is for a hostname that will be
                  the app's first route, when the app follows several.
  detach --app <a> [flags] <hostname>
                  release a hostname claim
` + domainsAccountHelp + `  paths  --app <a> [--set <prefix>=<hostname>]... [--file <path>] [--clear] [flags] <hostname>
                  without --set, --file or --clear, shows the leading path
                  segments this hostname's traffic is split by, as
                  PUBLISHED. With one of them, an account owner replaces
                  the whole map: --set flags build it, --file reads it
                  from a JSON object, --clear empties it.
  placements --app <a> [--set <region>=<instance>]... [--wildcard] [--catchall] [flags] <hostname>
                  without --set, shows which instance serves the hostname in
                  each region, whether it is ready, and the addresses to
                  point DNS at. with --set, makes the hostname a regional
                  domain. each region serves it from the instance named for
                  it, and a request is never sent to another region. give
                  the whole set every time. --wildcard and --catchall take
                  effect only when the domain is created.
` + domainsCertHelp + `
  --account    <a>       account (sqid or name; default "ops")
  --account-id <id>      account sqid, matched as a sqid ONLY
  --console    <origin>  console to act through (default: the only logged-in one)

Signed-in only (carlos auth login): a claim is a console-authorized write —
the console checks the hostname against the deploy's deny list, resolves the
route, and writes it. The hostname comes live on the box that owns the route
at its next domains pass.
`

const domainsAttachUsage = `usage: carlos domains attach --app <a> [--route <r>] [--wildcard] [--catchall] [--platform] [--account <a>] [--account-id <id>] [--console <origin>] <hostname>
`

const domainsVerifyUsage = `usage: carlos domains verify --app <a> [--channel <c>] [--account <a>] [--account-id <id>] [--console <origin>] <hostname>
`

const domainsDetachUsage = `usage: carlos domains detach --app <a> [--account <a>] [--account-id <id>] [--console <origin>] <hostname>
`

const domainsPathsUsage = `usage: carlos domains paths --app <a> [--set <prefix>=<hostname>]... [--file <path>] [--clear] [--account <a>] [--account-id <id>] [--console <origin>] <hostname>
`

const domainsPlacementsUsage = `usage: carlos domains placements --app <a> [--set <region>=<instance>]... [--wildcard] [--catchall] [--account <a>] [--account-id <id>] [--console <origin>] <hostname>
`

// runDomains runs `carlos domains` from its subtree; tests call it
// directly.
func runDomains(args []string) {
	clireg.Dispatch(domainsCommand(), args)
}

// domainsCommand is `carlos domains`: its sub-verbs, and
// log.Fatal(domainsUsage) bare or for any other word.
func domainsCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "domains",
		Audience: cust,
		Children: []*clireg.Node{
			raw("check", cust, runDomainsCheck),
			raw("buy", cust, runDomainsBuy),
			{Name: "transfer", Audience: cust, Run: clireg.RawArgsErr(runDomainsTransfer)},
			raw("attach", cust, runDomainsAttach),
			raw("verify", cust, runDomainsVerify),
			raw("detach", cust, runDomainsDetach),
			raw("list", cust, runDomainsList),
			{Name: "point", Audience: cust, Run: clireg.RawArgsErr(runDomainsPoint)},
			domainsContactsCommand(),
			raw("paths", cust, runDomainsPaths),
			raw("placements", cust, runDomainsPlacements),
			domainsCertCommand(),
		},
		Fallback: func(args, consumed []string) {
			domainsExit(errors.New(domainsUsage))
		},
		// The verbs that return their errors (point, contacts, cert) end here.
		OnError: func(path []string, err error) { domainsExit(err) },
	}
}

// domainsExit is the family's one way out: the error (or usage) on stderr
// and exit 1. -h has printed its usage already and exits 0.
func domainsExit(err error) {
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	log.Fatal(err)
}

func runDomainsAttach(args []string) {
	fs := flag.NewFlagSet("domains attach", flag.ExitOnError)
	app := appFlag(fs, "app the hostname belongs to")
	route := fs.String("route", "", "route hostname to attach to")
	wildcard := fs.Bool("wildcard", false, "enable a delegated wildcard cert for this hostname (needs a CNAME — see the 422 message if refused)")
	catchall := fs.Bool("catchall", false, "derive a *.<host> catch-all alias to the same route (needs --wildcard)")
	platform := fs.Bool("platform", false, "attach a hostname in this deployment's own domains (platform operators only)")
	consoleFlag := consoleOption(fs, "console to attach through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, domainsAttachUsage)
	fs.Parse(args)
	host := strings.TrimSpace(fs.Arg(0))
	if host == "" || fs.NArg() > 1 {
		log.Fatal(domainsAttachUsage)
	}
	// --wildcard/--catchall are tri-state, the same reason apps place's
	// --target is: an omitted flag must leave the claim's current capability
	// untouched, and the bool value alone cannot distinguish "not named"
	// from "named, false" (an explicit --catchall=false is a real request to
	// turn it off). fs.Visit reports only flags actually present on the
	// command line.
	var wildcardArg, catchallArg *bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "wildcard":
			v := *wildcard
			wildcardArg = &v
		case "catchall":
			v := *catchall
			catchallArg = &v
		}
	})
	sess := requireAPISession("attach", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, domainsAttachUsage)
	ctx := context.Background()
	res, err := sess.postDomainAttachFull(ctx, acct, app2, domainAttachIn{
		Host: host, Route: strings.TrimSpace(*route),
		Wildcard: wildcardArg, Catchall: catchallArg, Platform: *platform,
	})
	if err != nil {
		log.Fatalf("domains attach: %v", err)
	}
	created, resolvedRoute := res.Created, res.Route
	if !res.Verified {
		// Stored, not served (#215). Said first, before any "attached"
		// wording a member would read as "it's live".
		fmt.Fprintf(stdout, "%s %s -> %s, waiting for you to prove you control it\n", colorFor(stdout).warn("reserved"), host, resolvedRoute)
		if !printDomainDNSLine(ctx, sess, acct, app2, host) {
			printDomainVerifyHint(res.Verify, app2, host)
			return
		}
		printDomainVerifyHint(nil, app2, host)
		return
	}
	if strings.HasPrefix(host, "*.") {
		// An instance catch-all: no route of its own to report.
		resolvedRoute = "<label>." + strings.TrimPrefix(host, "*.") + " for each instance"
	}
	if created {
		fmt.Fprintf(stdout, "%s %s -> %s\n", colorFor(stdout).ok("attached"), host, resolvedRoute)
	} else {
		fmt.Fprintf(stdout, "%s %s -> %s\n", colorFor(stdout).ok("already attached"), host, resolvedRoute)
	}
	printDomainDNSLine(ctx, sess, acct, app2, host)
}

// printDomainDNSLine completes the job `carlos domains attach` promises
// (spec §5: "Attach output always ends with the DNS records to create and
// the current stamp — the command completes the job or says exactly what is
// left"): it re-fetches the domain list and prints the just-attached host's
// own DNS stamp, so the member never needs a second command (let alone a
// console visit) to learn whether the domain is live. Degrades quietly on a
// list failure or a missing row (an old console, or a claim the sweep has
// not reached yet with no readable answer) — the attach line above already
// reported the thing that matters (whether the write happened), so a DNS
// line this call cannot back up is skipped rather than guessed at.
//
// It reports whether it printed anything, so a caller with something it must
// not leave unsaid (the proof record) can say it itself when this could not.
func printDomainDNSLine(ctx context.Context, sess *apiSession, acct apiAcct, app, host string) bool {
	domains, err := sess.domainList(ctx, acct, app)
	if err != nil {
		return false
	}
	for _, d := range domains {
		if d.Host != host {
			continue
		}
		// The door's own derived state and sentence, so the attach line and
		// `carlos domains list` cannot describe the same hostname two ways.
		// Falls back to the pre-state wording for an older console.
		if d.State != "" {
			if d.Detail != "" {
				fmt.Fprintf(stdout, "STATE: %s — %s\n", d.State, d.Detail)
			} else {
				fmt.Fprintf(stdout, "STATE: %s\n", d.State)
			}
			printDomainRecords(d.Records)
			return true
		}
		if d.DNSStatus == "pointing" {
			fmt.Fprintln(stdout, "DNS: pointing")
			return true
		}
		dns := d.DNSStatus
		if dns == "" {
			dns = "pending"
		}
		if d.Guidance != "" {
			fmt.Fprintf(stdout, "DNS: %s — %s\n", dns, d.Guidance)
		} else {
			fmt.Fprintf(stdout, "DNS: %s\n", dns)
		}
		return true
	}
	return false
}

// printDomainVerifyHint says exactly which record proves control of host
// and what to run once it exists. A console that sent no record (it cannot
// happen with verified false, but an answer is not a promise) gets the
// command alone.
func printDomainVerifyHint(v *apiDomainDNSRecord, app, host string) {
	if v != nil && v.Name != "" {
		fmt.Fprintf(stdout, "Add:  TXT %s -> %s\n", v.Name, v.Value)
	}
	fmt.Fprintf(stdout, "Then: carlos domains verify --app %s %s\n", app, host)
}

// runDomainsVerify proves control of an attached hostname (#215). It is the
// attach door again rather than a door of its own: repeating an attach is
// what verifies a pending claim, because the door looks the TXT record up
// whenever the claim is still pending. This verb only works out WHICH
// attach to repeat — the claim's own route, or a first route for a claim
// that has none — so the member does not have to remember how it was made.
func runDomainsVerify(args []string) {
	fs := flag.NewFlagSet("domains verify", flag.ExitOnError)
	app := appFlag(fs, "app the hostname belongs to")
	channel := fs.String("channel", "", "channel a first-route hostname serves (only needed when the app follows several)")
	consoleFlag := consoleOption(fs, "console to verify through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, domainsVerifyUsage)
	fs.Parse(args)
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(fs.Arg(0)), "."))
	if host == "" || fs.NArg() > 1 {
		log.Fatal(domainsVerifyUsage)
	}
	sess := requireAPISession("verify", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, domainsVerifyUsage)
	ctx := context.Background()
	recs, err := sess.domainList(ctx, acct, app2)
	if err != nil {
		log.Fatalf("domains verify: %v", err)
	}
	var cur *apiDomainRecord
	for i := range recs {
		if recs[i].Host == host {
			cur = &recs[i]
		}
	}
	if cur == nil {
		log.Fatalf("domains verify: %s is not attached to %s — carlos domains attach it first", host, app2)
	}
	if domainVerified(*cur) {
		fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("verified"), host)
		printDomainDNSLine(ctx, sess, acct, app2, host)
		return
	}
	kind, route := "", cur.Route
	if route == "" || route == host {
		kind, route = "static", ""
	}
	res, err := sess.domainAttachFull(ctx, acct, app2, host, route, kind, strings.TrimSpace(*channel), nil, nil)
	if err != nil {
		log.Fatalf("domains verify: %v", err)
	}
	if !res.Verified {
		fmt.Fprintf(stdout, "%s %s: the TXT record is not there yet (DNS changes can take a few minutes to show)\n", colorFor(stdout).warn("not verified"), host)
		printDomainVerifyHint(res.Verify, app2, host)
		os.Exit(1)
	}
	fmt.Fprintf(stdout, "%s %s -> %s\n", colorFor(stdout).ok("verified"), host, res.Route)
	printDomainDNSLine(ctx, sess, acct, app2, host)
}

func runDomainsDetach(args []string) {
	fs := flag.NewFlagSet("domains detach", flag.ExitOnError)
	app := appFlag(fs, "app the hostname belongs to")
	consoleFlag := consoleOption(fs, "console to detach through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, domainsDetachUsage)
	fs.Parse(args)
	host := strings.TrimSpace(fs.Arg(0))
	if host == "" || fs.NArg() > 1 {
		log.Fatal(domainsDetachUsage)
	}
	sess := requireAPISession("detach", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, domainsDetachUsage)
	removed, err := sess.domainDetach(context.Background(), acct, app2, host)
	if err != nil {
		log.Fatalf("domains detach: %v", err)
	}
	if removed {
		fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("detached"), host)
	} else {
		fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("was not attached"), host)
	}
}

func runDomainsList(args []string) {
	fs := flag.NewFlagSet("domains list", flag.ExitOnError)
	app := appFlag(fs, "app whose hostname claims to list")
	all := fs.Bool("all", false, domainsAccountCopy["allFlag"])
	consoleFlag := consoleOption(fs, "console to list through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, domainsListUsage)
	fs.Parse(args)
	sess := requireAPISession("list", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	if err := domainsList(context.Background(), sess, acct, strings.TrimSpace(*app), *all); err != nil {
		log.Fatalf("domains list: %v", err)
	}
}

// domainsList is `domains list`. With --app, or with an app configured
// for this console (.carlos/config), it lists that app's claims. Otherwise,
// or with --all, it is the account's domains (Plan 2a, #2011): one block
// per domain, its addresses indented. An omitted --app is never guessed
// (the account's only app, the chooser, the several-apps refusal): a
// domain bought with --not-yet belongs to no app, so only the account's
// list can show it. A service credential (CARLOS_SERVICE_TOKEN) is the
// exception: the account's list is a person's door and refuses it, so it
// keeps the old resolution, and an app-scoped one lists its bound app.
func domainsList(ctx context.Context, sess *apiSession, acct apiAcct, app string, all bool) error {
	if all && app != "" {
		return errors.New(domainsListUsage)
	}
	if !all && app == "" {
		var err error
		if sess.address == serviceSessionLabel {
			app, err = sess.defaultApp(ctx, acct, true)
			var none *noAppsError
			if err != nil && !errors.As(err, &none) {
				return err
			}
		} else if app, err = sess.configuredApp(); err != nil {
			return err
		}
	}
	if app == "" {
		return domainsAccountList(ctx, sess, acct, stdout)
	}
	recs, err := sess.domainList(ctx, acct, app)
	if err != nil {
		return err
	}
	printDomainClaims(recs)
	return nil
}

// printDomainClaims is `domains list --app`'s table.
func printDomainClaims(recs []apiDomainRecord) {
	w := newTable(stdout)
	// WILDCARD/CATCHALL print "yes" or "" (the route table's --hibernate/HIB
	// convention, cli.go), never "no" — a blank cell reads as "not set"
	// without shouting it. DELEGATION is a tri-state the door itself never
	// fabricates: "-" covers both "no delegation zone configured" and
	// "wildcard is off", the two cases the door omits the field for.
	// GUIDANCE (last — it is the long free-text column) is the door's own
	// point-your-DNS-here instruction, "-" when the domain is pointing.
	// STATE is the door's derived lifecycle word (#299) and is the column to
	// read. The older STATUS only ever meant "some box reported something",
	// so it says "live" for a hostname pointing at the wrong place; it is
	// kept off the table entirely rather than shown beside a word that
	// contradicts it. A console that predates state sends "", and the row
	// falls back to that legacy status so an older deployment still prints
	// something true.
	fmt.Fprintln(w, "HOST\tROUTE\tSTATE\tDNS\tCERT-EXPIRES\tWILDCARD\tCATCHALL\tDELEGATION\tGUIDANCE")
	for _, r := range recs {
		state := r.State
		if state == "" {
			state = r.Status
		}
		dns := r.DNSStatus
		if dns == "" {
			dns = "-"
		}
		cert := "-"
		if r.CertExpiresAt > 0 {
			cert = time.Unix(r.CertExpiresAt, 0).UTC().Format("2006-01-02")
		}
		wildcard := ""
		if r.Wildcard {
			wildcard = "yes"
		}
		catchall := ""
		if r.Catchall {
			catchall = "yes"
		}
		// An instance catch-all has no single route: each instance serves
		// at <label>.<parent>. Its derived names follow it, marked with the
		// catch-all they came from.
		route := r.Route
		switch {
		case r.Instances:
			// Which labels it holds against other accounts: all of them once
			// the parent is proved in DNS, else only existing instances'.
			route, catchall = "per-instance", "instances"
			if r.Reserves != "" {
				catchall += "(reserves:" + r.Reserves + ")"
			}
		case r.Via != "":
			catchall = "via " + r.Via
		}
		delegation := r.DelegationStatus
		if delegation == "" {
			delegation = "-"
		}
		guidance := r.Guidance
		if guidance == "" {
			guidance = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Host, route, state, dns, cert, wildcard, catchall, delegation, guidance)
	}
	w.Flush()
}

// runDomainsPaths prints one hostname's PUBLISHED prefix map — the leading
// path segments its traffic is split by, and the route each is served by —
// and, with --set, --file or --clear, first replaces it.
//
// This is desired state, and the distinction from `carlos routes` is the whole
// reason the read exists. `carlos routes` prints the route_paths rows the
// console's box derived. Since path routes across boxes (#186, spec
// 2026-11-19 §5.1) every box derives a row for every prefix of every
// path-routed host, whether or not it serves the host or the target, except
// that the reconcile pass drops an entry whose target IS a route on that box
// but is not ready or belongs to another account. So a prefix that appears
// HERE and not there is a flip the platform published and the box refused —
// which is the state an operator debugs, and which no other surface shows. A
// row whose target lives on another box is not proof that it serves: the
// edge checks the target's published eligibility on each request (§5.3). The
// footer says so rather than leaving the reader to know it.
//
// The write is WHOLESALE, like the door it calls (#1722, Paul 2026-12-06):
// --set flags build the whole map, never merged into what is published;
// --file is the whole map; --clear is the empty one. A platform that
// regenerates the map from its own database publishes through the API; a
// person who keeps the map by hand keeps it in a file, and that file is
// the source of truth. There is deliberately no per-prefix add or remove:
// two ways to write the same state is two ways for it to drift.
func runDomainsPaths(args []string) {
	fs := flag.NewFlagSet("domains paths", flag.ExitOnError)
	app := appFlag(fs, "app the hostname belongs to")
	var set pathSet
	fs.Var(&set, "set", domainsPathsCopy.SetFlag)
	file := fs.String("file", "", domainsPathsCopy.FileFlag)
	clear := fs.Bool("clear", false, domainsPathsCopy.ClearFlag)
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, domainsPathsUsage)
	fs.Parse(args)
	host := strings.TrimSpace(fs.Arg(0))
	if host == "" || fs.NArg() > 1 {
		log.Fatal(domainsPathsUsage)
	}
	// Named, not non-empty: --file "" is a write with a bad path, never a
	// read, and counts against --set and --clear like any --file.
	fileNamed := false
	fs.Visit(func(f *flag.Flag) { fileNamed = fileNamed || f.Name == "file" })
	if err := domainsPaths(host, *app, *consoleFlag, acctRaw, acctIDRaw, set, *file, fileNamed, *clear); err != nil {
		log.Fatalf("domains paths: %v", err)
	}
}

// domainsPaths is runDomainsPaths past its flags: the write, when one was
// asked for, then the read-back. Errors go back to the command boundary.
func domainsPaths(host, app, consoleFlag string, acctRaw, acctIDRaw *string, set pathSet, file string, fileNamed, clear bool) error {
	writes := 0
	for _, named := range []bool{len(set.m) > 0, fileNamed, clear} {
		if named {
			writes++
		}
	}
	if writes > 1 {
		return errors.New(domainsPathsCopy.OneWrite)
	}
	var publish map[string]string
	switch {
	case len(set.m) > 0:
		publish = set.m
	case fileNamed:
		m, err := readPathsFile(file)
		if err != nil {
			return err
		}
		publish = m
	case clear:
		publish = map[string]string{}
	}
	sess := requireAPISession("paths", consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, app, domainsPathsUsage)
	ctx := context.Background()
	if publish != nil {
		res, err := sess.domainPutPaths(ctx, acct, app2, host, publish)
		if err != nil {
			return err
		}
		switch {
		case !res.Changed:
			fmt.Fprintln(stdout, pathsFill(domainsPathsCopy.Unchanged, "{host}", res.Host))
		case res.Prefixes == 0:
			fmt.Fprintln(stdout, pathsFill(domainsPathsCopy.Cleared, "{host}", res.Host))
		default:
			fmt.Fprintln(stdout, pathsFill(domainsPathsCopy.Published, "{host}", res.Host, "{n}", strconv.Itoa(res.Prefixes)))
		}
		host = res.Host
	}
	paths, err := sess.domainPaths(ctx, acct, app2, host)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		mutedf(stdout, "%s splits no traffic by path", host)
		return nil
	}
	// Sorted by prefix: a map has no order, and a listing that reshuffles
	// between calls is one nobody can diff.
	prefixes := make([]string, 0, len(paths))
	for p := range paths {
		prefixes = append(prefixes, p)
	}
	sort.Strings(prefixes)
	w := newTable(stdout)
	fmt.Fprintln(w, "PREFIX\tTARGET")
	for _, p := range prefixes {
		fmt.Fprintf(w, "/%s\t%s\n", p, paths[p])
	}
	w.Flush()
	mutedf(stdout, "(published desired state; \"carlos routes --app %s\" shows which of these a box accepted)", app2)
	return nil
}

// pathSet is --set: each value a prefix=hostname pair. The console judges
// the prefix and the target (its 422s name the bad entry), so the CLI only
// splits, and refuses what it alone can see: no "=", and a prefix given
// twice, which a map would otherwise settle silently by keeping the last.
type pathSet struct {
	m     map[string]string
	order []string
}

func (p *pathSet) String() string {
	if p == nil {
		return ""
	}
	pairs := make([]string, 0, len(p.order))
	for _, k := range p.order {
		pairs = append(pairs, k+"="+p.m[k])
	}
	return strings.Join(pairs, ",")
}

func (p *pathSet) Set(v string) error {
	prefix, target, ok := strings.Cut(v, "=")
	if !ok {
		return errors.New(domainsPathsCopy.SetShape)
	}
	if _, dup := p.m[prefix]; dup {
		return errors.New(pathsFill(domainsPathsCopy.SetTwice, "{prefix}", prefix))
	}
	if p.m == nil {
		p.m = map[string]string{}
	}
	p.m[prefix] = target
	p.order = append(p.order, prefix)
	return nil
}

// readPathsFile reads --file: one JSON object of prefix to hostname, the
// whole map. "-" is stdin. A duplicate key is refused rather than settled
// by encoding/json's last-wins, for --set's reason.
func readPathsFile(name string) (map[string]string, error) {
	var b []byte
	var err error
	if name == "-" {
		b, err = io.ReadAll(os.Stdin)
	} else {
		b, err = os.ReadFile(name)
	}
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New(pathsFill(domainsPathsCopy.FileShape, "{file}", name))
	}
	out := map[string]string{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, errors.New(pathsFill(domainsPathsCopy.FileShape, "{file}", name))
		}
		k := kt.(string)
		var v string
		if err := dec.Decode(&v); err != nil {
			return nil, errors.New(pathsFill(domainsPathsCopy.FileShape, "{file}", name))
		}
		if _, dup := out[k]; dup {
			return nil, errors.New(pathsFill(domainsPathsCopy.FileTwice, "{file}", name, "{prefix}", k))
		}
		out[k] = v
	}
	// The closing brace, then the end of the input and nothing else: More
	// is false before a stray ] or } too, so it cannot say the object was
	// the whole file (#1722 review R2 P1-6), and a destructive wholesale
	// write needs exactly one complete object.
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, errors.New(pathsFill(domainsPathsCopy.FileShape, "{file}", name))
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New(pathsFill(domainsPathsCopy.FileShape, "{file}", name))
	}
	return out, nil
}

// pathsFill fills a domainsPathsCopy template's {name} slots.
func pathsFill(s string, kv ...string) string { return strings.NewReplacer(kv...).Replace(s) }

// domainsPathsCopy is the human text `carlos domains paths` adds for its
// writer (#1722), in one place for the copy review.
var domainsPathsCopy = struct {
	SetFlag, FileFlag, ClearFlag  string
	OneWrite, SetShape, SetTwice  string
	FileShape, FileTwice          string
	Published, Cleared, Unchanged string
}{
	SetFlag:   "send one prefix and the hostname that serves it, as prefix=hostname. repeat it for each prefix. the flags you give replace the whole map",
	FileFlag:  "replace the whole map with the one in this JSON file, an object of prefix to hostname. - reads it from standard input",
	ClearFlag: "remove every prefix, so the hostname's own app serves all of its paths",
	OneWrite:  "use one of --set, --file or --clear, not more than one",
	SetShape:  "write each --set as prefix=hostname, like docs=docs.example.com",
	SetTwice:  "--set names the prefix {prefix} twice. give each prefix once",
	FileShape: "{file} is not a JSON object of prefix to hostname, like {\"docs\": \"docs.example.com\"}",
	FileTwice: "{file} names the prefix {prefix} twice. give each prefix once",
	Published: "{host} now splits its traffic by {n} path prefixes.",
	Cleared:   "{host} no longer splits its traffic by path.",
	Unchanged: "{host} already had this map. nothing changed.",
}

// runDomainsPlacements prints one hostname's placements (#447): per region,
// the instance that serves it, whether the region is ready, and the
// addresses of the boxes that count toward that, which are the addresses to
// point DNS at. With --set it first replaces the whole set (the PUT), and
// creates the regional domain if there is none, then prints the view the
// console answers with.
func runDomainsPlacements(args []string) {
	fs := flag.NewFlagSet("domains placements", flag.ExitOnError)
	app := appFlag(fs, "app the hostname belongs to")
	var set placementSet
	fs.Var(&set, "set", "give the region and the instance that serves the hostname there, as region=instance. repeat this for each region")
	wildcard := fs.Bool("wildcard", false, "use one wildcard certificate for the domain. set it only when the domain is created. it needs a CNAME. the message says which CNAME is missing")
	catchall := fs.Bool("catchall", false, "also serve every one-label name under the domain from the same instances. set it only when the domain is created. it requires --wildcard")
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, domainsPlacementsUsage)
	fs.Parse(args)
	host := strings.TrimSpace(fs.Arg(0))
	if host == "" || fs.NArg() > 1 {
		log.Fatal(domainsPlacementsUsage)
	}
	// Sent only when named, as attach sends them (fs.Visit sees only the
	// flags on the command line), so an explicit false is a real false.
	var wildcardArg, catchallArg *bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "wildcard":
			v := *wildcard
			wildcardArg = &v
		case "catchall":
			v := *catchall
			catchallArg = &v
		}
	})
	// The capabilities belong to the write; a read would ignore them.
	if len(set) == 0 && (wildcardArg != nil || catchallArg != nil) {
		log.Fatal(domainsPlacementsUsage)
	}
	sess := requireAPISession("placements", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, domainsPlacementsUsage)
	ctx := context.Background()
	if len(set) == 0 {
		pl, err := sess.domainPlacements(ctx, acct, app2, host)
		if err != nil {
			log.Fatalf("domains placements: %v", err)
		}
		printPlacements(pl)
		return
	}
	pl, err := sess.domainSetPlacements(ctx, acct, app2, host, set, wildcardArg, catchallArg)
	var proof *placementsProofError
	if errors.As(err, &proof) {
		// Nothing was written: the PUT never stores a claim unproven, so
		// the next step is this command again, not domains verify.
		fmt.Fprintln(stdout, proof.Error())
		if proof.Verify.Name != "" {
			fmt.Fprintf(stdout, "Add:  TXT %s -> %s\n", proof.Verify.Name, proof.Verify.Value)
		}
		os.Exit(1)
	}
	if err != nil {
		log.Fatalf("domains placements: %v", err)
	}
	fmt.Fprintln(stdout, fmt.Sprintf("%s now serves from one instance in each of %d regions.", pl.Host, len(pl.Placements)))
	printPlacements(pl)
}

// placementSet is --set: each value a region=instance pair, kept in the
// order given and exactly as typed. The console normalises and judges
// them (a region named twice is its refusal, RD-18), so the CLI only
// splits; a value with no "=" is a usage error.
type placementSet []apiPlacementIn

func (p *placementSet) String() string {
	if p == nil {
		return ""
	}
	pairs := make([]string, 0, len(*p))
	for _, b := range *p {
		pairs = append(pairs, b.Region+"="+b.Host)
	}
	return strings.Join(pairs, ",")
}

func (p *placementSet) Set(v string) error {
	region, host, ok := strings.Cut(v, "=")
	if !ok {
		// RD-42.
		return errors.New("write each --set as region=instance, like uk=shop-uk.example.net")
	}
	*p = append(*p, apiPlacementIn{Region: region, Host: host})
	return nil
}

// printPlacements prints the placements GET: the claim's mode line (RD-6 or
// RD-7), the table (RD-5), each region that is not ready with its reason
// (RD-9 to RD-14), then the DNS line (RD-8) when any region is ready.
func printPlacements(pl apiPlacements) {
	if pl.Mode == "regional" {
		fmt.Fprintln(stdout, fmt.Sprintf("%s is a regional domain. each region serves it from its own instance.", pl.Host))
	} else {
		fmt.Fprintln(stdout, fmt.Sprintf("%s is served from %s.", pl.Host, pl.Route))
	}
	w := newTable(stdout)
	fmt.Fprintln(w, "REGION\tINSTANCE\tREADY\tADDRESSES")
	anyReady := false
	for _, p := range pl.Placements {
		ready := "no"
		if p.Ready {
			ready, anyReady = "yes", true
		}
		// Only the boxes that count: a listed box that does not count is
		// not an address to point DNS at.
		var addrs []string
		for _, b := range p.Boxes {
			if b.Counted && b.EIP != "" {
				addrs = append(addrs, b.EIP)
			}
		}
		addresses := strings.Join(addrs, ",")
		if addresses == "" {
			addresses = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", orDash(p.Region), p.Target, ready, addresses)
	}
	w.Flush()
	for _, p := range pl.Placements {
		if p.Ready {
			continue
		}
		why := placementReason(p)
		if p.Region != "" {
			why = p.Region + ": " + why
		}
		fmt.Fprintln(stdout, why)
	}
	if anyReady {
		fmt.Fprintln(stdout, fmt.Sprintf("point DNS for %s at the addresses of the ready regions, with latency-based routing.", pl.Host))
	}
}

// placementReason is the sentence for a not-ready placement's reason. A
// reason this CLI does not know (a newer console) prints as the console
// sent it.
func placementReason(p apiPlacement) string {
	switch p.Reason {
	case "no-serving-box":
		return fmt.Sprintf("no server in this region serves %s yet.", p.Target)
	case "below-floor":
		return "the servers here run a release too old for regional domains."
	case "no-address":
		return "no fixed address is published for this region."
	case "evidence-incomplete":
		return "not every server has reported. try again in a few minutes."
	case "settling":
		return "the domain was just created. wait for every server to report. this takes up to five minutes."
	case "route-collision":
		return "another route already uses this hostname, so no region is ready."
	}
	return p.Reason
}

// printDomainRecords prints the records the member must create, grouped by
// alternative. Nothing is printed when the door sent none — a pointing
// hostname has nothing left to do, and an older console sends no records at
// all.
//
// The "or" between groups is the whole point of the set marker: with steering
// the platform offers a CNAME *or* a set of A records, and a member who
// created both would publish a CNAME beside A records for one name, which is
// illegal. Required records print separately because they are needed
// whichever alternative is chosen.
func printDomainRecords(recs []apiDomainDNSRecord) {
	if len(recs) == 0 {
		return
	}
	var order []string
	groups := map[string][]apiDomainDNSRecord{}
	var required []apiDomainDNSRecord
	for _, r := range recs {
		if r.Required {
			required = append(required, r)
			continue
		}
		if _, seen := groups[r.Set]; !seen {
			order = append(order, r.Set)
		}
		groups[r.Set] = append(groups[r.Set], r)
	}
	for i, set := range order {
		lead := "Create:"
		if i > 0 {
			lead = "    or:"
		}
		for j, r := range groups[set] {
			if j > 0 {
				lead = "       "
			}
			fmt.Fprintf(stdout, "%s %s %s -> %s (TTL %d)\n", lead, r.Type, r.Name, r.Value, r.TTL)
		}
	}
	for _, r := range required {
		fmt.Fprintf(stdout, "   Also: %s %s -> %s (TTL %d)\n", r.Type, r.Name, r.Value, r.TTL)
	}
}
